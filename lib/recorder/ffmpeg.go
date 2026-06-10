package recorder

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type Recorder struct {
	config Config
}

func New(config Config) (*Recorder, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	return &Recorder{config: config}, nil
}

func (r *Recorder) Args() []string {
	return BuildFFmpegArgs(r.config)
}

func (r *Recorder) Command(ctx context.Context) *exec.Cmd {
	return exec.Command(r.config.FFmpegPath, r.Args()...)
}

func (r *Recorder) CaptureCommand() (string, []string, bool) {
	return CaptureCommand(r.config)
}

func CaptureCommand(config Config) (string, []string, bool) {
	if !config.AudioEnabled {
		return "", nil, false
	}
	switch config.AudioBackend {
	case "alsa":
		return "arecord", []string{
			"-D", config.AudioDevice,
			"-f", alsaSampleFormat(config.AudioSampleFormat),
			"-r", strconv.Itoa(config.SampleRate),
			"-c", strconv.Itoa(config.AudioChannels),
			"-t", "raw",
		}, true
	case "pipewire":
		return "pw-cat", []string{
			"--record",
			"--raw",
			"--target", config.AudioDevice,
			"--format", config.AudioSampleFormat,
			"--rate", strconv.Itoa(config.SampleRate),
			"--channels", strconv.Itoa(config.AudioChannels),
			"--channel-map", pipeWireChannelMap(config.AudioChannels),
			"--properties", "stream.dont-remix=true",
			"-",
		}, true
	default:
		return "", nil, false
	}
}

func (r *Recorder) Run(ctx context.Context, stdout, stderr io.Writer) error {
	fmt.Fprintf(stderr, "ffmpeg args: %s\n", strings.Join(r.Args(), " "))
	if r.config.OutputExists == "append" {
		return r.runAppend(ctx, stdout, stderr)
	}
	if r.config.OutputExists == "fail" {
		if _, err := os.Stat(r.config.OutputPath); err == nil {
			return fmt.Errorf("output file already exists: %s", r.config.OutputPath)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if !r.config.AudioEnabled {
		cmd := r.Command(ctx)
		cmd.Stdout = stdout
		cmd.Stderr = stderr
		if err := runFFmpeg(ctx, cmd); err != nil {
			return fmt.Errorf("ffmpeg failed: %w", err)
		}
		return nil
	}
	if r.config.AudioBackend == "alsa" {
		return r.runALSA(ctx, stdout, stderr)
	}
	if r.config.AudioBackend == "pipewire" {
		return r.runPipeWire(ctx, stdout, stderr)
	}

	cmd := r.Command(ctx)
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	if err := runFFmpeg(ctx, cmd); err != nil {
		return fmt.Errorf("ffmpeg failed: %w", err)
	}

	return nil
}

func (r *Recorder) runALSA(ctx context.Context, stdout, stderr io.Writer) error {
	name, args, _ := CaptureCommand(r.config)
	arecord := exec.Command(name, args...)
	arecord.Stderr = stderr
	configureProcessGroup(arecord)

	ffmpeg := r.Command(ctx)
	ffmpeg.Stdout = stdout
	ffmpeg.Stderr = stderr

	return runCapturePipeline(ctx, arecord, ffmpeg, stderr, r.config)
}

func (r *Recorder) runPipeWire(ctx context.Context, stdout, stderr io.Writer) error {
	name, args, _ := CaptureCommand(r.config)
	pw := exec.Command(name, args...)
	pw.Stderr = stderr
	configureProcessGroup(pw)

	ffmpeg := r.Command(ctx)
	ffmpeg.Stdout = stdout
	ffmpeg.Stderr = stderr

	return runCapturePipeline(ctx, pw, ffmpeg, stderr, r.config)
}

func runCapturePipeline(ctx context.Context, capture, ffmpeg *exec.Cmd, stderr io.Writer, config Config) error {
	captureOut, err := capture.StdoutPipe()
	if err != nil {
		return err
	}
	ffmpegIn, err := ffmpeg.StdinPipe()
	if err != nil {
		return err
	}

	if err := capture.Start(); err != nil {
		return fmt.Errorf("capture failed: %w", err)
	}

	done := make(chan error, 1)
	go func() {
		done <- capture.Wait()
	}()
	meterDone := make(chan error, 1)
	go func() {
		meterDone <- copyCaptureWithMeter(ctx, captureOut, ffmpegIn, stderr, config)
	}()

	ffmpegDone := make(chan error, 1)
	go func() {
		ffmpegDone <- runFFmpegProcess(ctx, ffmpeg)
	}()

	select {
	case err := <-ffmpegDone:
		_ = stopProcessGroup(capture, gracefulStopSignal)
		<-done
		<-meterDone
		if err != nil {
			return fmt.Errorf("ffmpeg failed: %w", err)
		}
		return nil
	case <-ctx.Done():
		_ = stopProcessGroup(capture, gracefulStopSignal)
		_ = stopProcessGroup(ffmpeg, interruptStopSignal)
	}

	select {
	case <-done:
		<-meterDone
	case <-time.After(5 * time.Second):
		_ = stopProcessGroup(capture, immediateStopSignal)
		<-done
		<-meterDone
	}

	select {
	case err := <-ffmpegDone:
		if err != nil {
			return fmt.Errorf("ffmpeg failed: %w", err)
		}
		return nil
	case <-time.After(10 * time.Second):
		_ = stopProcessGroup(ffmpeg, gracefulStopSignal)
	}

	select {
	case err := <-ffmpegDone:
		if err != nil {
			return fmt.Errorf("ffmpeg failed: %w", err)
		}
		return nil
	case <-time.After(5 * time.Second):
		_ = stopProcessGroup(ffmpeg, immediateStopSignal)
		return ctx.Err()
	}
}

func (r *Recorder) runAppend(ctx context.Context, stdout, stderr io.Writer) error {
	if strings.ToLower(filepath.Ext(r.config.OutputPath)) != ".mkv" {
		return fmt.Errorf("append output behavior is only supported for .mkv files")
	}
	info, err := os.Stat(r.config.OutputPath)
	if errors.Is(err, os.ErrNotExist) || (err == nil && info.Size() == 0) {
		config := r.config
		config.OutputExists = "overwrite"
		return (&Recorder{config: config}).Run(ctx, stdout, stderr)
	} else if err != nil {
		return err
	}

	dir := filepath.Dir(r.config.OutputPath)
	tmpSegment, err := os.CreateTemp(dir, ".xusb-recorder-append-*.mkv")
	if err != nil {
		return err
	}
	tmpSegmentPath := tmpSegment.Name()
	if err := tmpSegment.Close(); err != nil {
		return err
	}
	defer os.Remove(tmpSegmentPath)

	recordConfig := r.config
	recordConfig.OutputPath = tmpSegmentPath
	recordConfig.OutputExists = "overwrite"
	if err := (&Recorder{config: recordConfig}).Run(ctx, stdout, stderr); err != nil {
		return err
	}

	concatList, err := os.CreateTemp(dir, ".xusb-recorder-concat-*.txt")
	if err != nil {
		return err
	}
	concatListPath := concatList.Name()
	defer os.Remove(concatListPath)

	writer := bufio.NewWriter(concatList)
	if _, err := fmt.Fprintf(writer, "file %s\nfile %s\n", ffmpegConcatPath(r.config.OutputPath), ffmpegConcatPath(tmpSegmentPath)); err != nil {
		concatList.Close()
		return err
	}
	if err := writer.Flush(); err != nil {
		concatList.Close()
		return err
	}
	if err := concatList.Close(); err != nil {
		return err
	}

	tmpOutput, err := os.CreateTemp(dir, ".xusb-recorder-output-*.mkv")
	if err != nil {
		return err
	}
	tmpOutputPath := tmpOutput.Name()
	if err := tmpOutput.Close(); err != nil {
		return err
	}
	defer os.Remove(tmpOutputPath)

	args := []string{
		"-hide_banner",
		"-y",
		"-f", "concat",
		"-safe", "0",
		"-i", concatListPath,
		"-c", "copy",
		tmpOutputPath,
	}
	cmd := exec.Command(r.config.FFmpegPath, args...)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := runFFmpeg(context.Background(), cmd); err != nil {
		return fmt.Errorf("ffmpeg append failed: %w", err)
	}

	return os.Rename(tmpOutputPath, r.config.OutputPath)
}

func copyCaptureWithMeter(ctx context.Context, src io.Reader, dst io.WriteCloser, out io.Writer, config Config) error {
	defer dst.Close()

	bytesPerSample := sampleBytes(config.AudioSampleFormat)
	frameSize := config.AudioChannels * bytesPerSample
	if frameSize <= 0 {
		_, err := io.Copy(dst, src)
		return err
	}

	buffer := make([]byte, frameSize*1024)
	peaks := make([]int32, config.AudioChannels)
	framesInWindow := 0
	offset := effectiveAudioChannelOffset(config)

	for {
		read, readErr := src.Read(buffer)
		if read > 0 {
			usable := read - read%frameSize
			if usable > 0 {
				updatePeaks(buffer[:usable], config.AudioChannels, bytesPerSample, peaks)
				framesInWindow += usable / frameSize
				for framesInWindow >= config.SampleRate {
					printPeaks(out, peaks, offset)
					clear(peaks)
					framesInWindow -= config.SampleRate
				}
			}

			if _, err := dst.Write(buffer[:read]); err != nil {
				return err
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) || ctx.Err() != nil {
				if framesInWindow > 0 {
					printPeaks(out, peaks, offset)
				}
				return nil
			}
			return readErr
		}
	}
}

func updatePeaks(data []byte, channels, bytesPerSample int, peaks []int32) {
	for frameStart := 0; frameStart < len(data); frameStart += channels * bytesPerSample {
		for channel := 0; channel < channels; channel++ {
			sample := sampleAsS32(data[frameStart+channel*bytesPerSample:], bytesPerSample)
			abs := absInt32(sample)
			if abs > peaks[channel] {
				peaks[channel] = abs
			}
		}
	}
}

func sampleAsS32(data []byte, bytesPerSample int) int32 {
	switch bytesPerSample {
	case 2:
		return int32(int16(binary.LittleEndian.Uint16(data))) << 16
	case 3:
		value := int32(data[0]) | int32(data[1])<<8 | int32(data[2])<<16
		if value&0x800000 != 0 {
			value |= ^0xffffff
		}
		return value << 8
	default:
		return int32(binary.LittleEndian.Uint32(data))
	}
}

func sampleBytes(format string) int {
	switch strings.ToLower(format) {
	case "s16", "s16le":
		return 2
	case "s24", "s24le":
		return 3
	default:
		return 4
	}
}

func absInt32(value int32) int32 {
	if value == math.MinInt32 {
		return math.MaxInt32
	}
	if value < 0 {
		return -value
	}
	return value
}

func printPeaks(out io.Writer, peaks []int32, offset int) {
	const thresholdDB = -90.0
	var parts []string
	for inputChannel, peak := range peaks {
		if peak == 0 {
			continue
		}
		db := 20 * math.Log10(float64(peak)/float64(math.MaxInt32))
		if db <= thresholdDB {
			continue
		}
		outputChannel := inputChannel + offset
		if outputChannel < 0 || outputChannel >= len(peaks) {
			continue
		}
		parts = append(parts, fmt.Sprintf("ch%02d=%.1fdB", outputChannel+1, db))
	}
	if len(parts) > 0 {
		fmt.Fprintf(out, "levels: %s\n", strings.Join(parts, " "))
	}
}

func ffmpegConcatPath(path string) string {
	return "'" + strings.ReplaceAll(path, "'", "'\\''") + "'"
}

func runFFmpeg(ctx context.Context, cmd *exec.Cmd) error {
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := runFFmpegProcessStart(cmd); err != nil {
		return err
	}

	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()

	select {
	case err := <-done:
		if ctx.Err() != nil {
			return nil
		}
		return err
	case <-ctx.Done():
		_, _ = io.WriteString(stdin, "q\n")
		_ = stdin.Close()
	}

	return waitFFmpegAfterStop(ctx, cmd, done)
}

func runFFmpegProcess(ctx context.Context, cmd *exec.Cmd) error {
	if err := runFFmpegProcessStart(cmd); err != nil {
		return err
	}

	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()

	select {
	case err := <-done:
		if ctx.Err() != nil {
			return nil
		}
		return err
	case <-ctx.Done():
	}

	return waitFFmpegAfterStop(ctx, cmd, done)
}

func runFFmpegProcessStart(cmd *exec.Cmd) error {
	configureProcessGroup(cmd)
	return cmd.Start()
}

func waitFFmpegAfterStop(ctx context.Context, cmd *exec.Cmd, done <-chan error) error {
	select {
	case err := <-done:
		if ctx.Err() != nil {
			return nil
		}
		return err
	case <-time.After(10 * time.Second):
		_ = stopProcessGroup(cmd, gracefulStopSignal)
	}

	select {
	case err := <-done:
		if ctx.Err() != nil {
			return nil
		}
		return err
	case <-time.After(5 * time.Second):
		_ = stopProcessGroup(cmd, immediateStopSignal)
		return ctx.Err()
	}
}

func pipeWireChannelMap(channels int) string {
	parts := make([]string, 0, channels)
	for i := 0; i < channels; i++ {
		parts = append(parts, fmt.Sprintf("AUX%d", i))
	}
	return strings.Join(parts, ",")
}

func alsaSampleFormat(format string) string {
	switch strings.ToLower(format) {
	case "s16", "s16le":
		return "S16_LE"
	case "s24", "s24le":
		return "S24_LE"
	case "s32", "s32le":
		return "S32_LE"
	default:
		return strings.ToUpper(format)
	}
}

func BuildFFmpegArgs(c Config) []string {
	overwriteFlag := "-y"
	if c.OutputExists == "fail" {
		overwriteFlag = "-n"
	}

	args := []string{
		"-hide_banner",
		overwriteFlag,
	}
	if c.AudioEnabled {
		audioInputFormat := rawFFmpegSampleFormat(c.AudioSampleFormat)
		audioInput := "pipe:0"
		args = append(args,
			"-thread_queue_size", "4096",
			"-f", audioInputFormat,
		)
		if c.AudioBackend == "pipewire" || c.AudioBackend == "alsa" {
			args = append(args,
				"-ar", strconv.Itoa(c.SampleRate),
				"-ac", strconv.Itoa(c.AudioChannels),
				"-i", audioInput,
			)
		} else {
			args = append(args,
				"-sample_format", c.AudioSampleFormat,
				"-channels", strconv.Itoa(c.AudioChannels),
				"-sample_rate", strconv.Itoa(c.SampleRate),
				"-i", audioInput,
			)
		}
	}

	for _, source := range c.VideoSources {
		source = normalizeVideoSourceFormat(source)
		args = append(args, "-thread_queue_size", "1024")
		if source.InputFormat != "" {
			args = append(args, "-f", source.InputFormat)
		}
		if source.PixelFormat != "" {
			args = append(args, "-input_format", ffmpegVideoPixelFormat(source.PixelFormat))
		}
		if source.FrameRate != "" {
			args = append(args, "-framerate", source.FrameRate)
		}
		if source.Size != "" {
			args = append(args, "-video_size", source.Size)
		}
		args = append(args, "-i", source.Device)
	}

	if c.AudioEnabled && shouldSplitFLAC(c) {
		args = append(args, "-filter_complex", audioSplitFilter(c.AudioChannels, effectiveAudioChannelOffset(c), c.SampleRate))
		for i := 0; i < c.AudioChannels; i++ {
			args = append(args, "-map", fmt.Sprintf("[a%d]", i))
		}
		args = append(args, "-c:a", c.AudioCodec)
	} else if c.AudioEnabled {
		args = append(args,
			"-map", "0:a:0",
			"-c:a", c.AudioCodec,
		)
		if c.AudioBitrate != "" {
			args = append(args, "-b:a", c.AudioBitrate)
		}
	}

	for i := range c.VideoSources {
		inputIndex := i
		if c.AudioEnabled {
			inputIndex++
		}
		args = append(args, "-map", fmt.Sprintf("%d:v:0", inputIndex))
	}

	if len(c.VideoSources) > 0 {
		args = append(args,
			"-c:v", c.VideoCodec,
			"-preset", c.VideoPreset,
			"-crf", strconv.Itoa(c.VideoCRF),
		)
	}

	args = append(args,
		"-f", "matroska",
		c.OutputPath,
	)

	return args
}

func ffmpegVideoPixelFormat(format string) string {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "bgr3":
		return "bgr24"
	default:
		return format
	}
}

func normalizeVideoSourceFormat(source VideoSource) VideoSource {
	format := strings.Trim(strings.ToLower(strings.TrimSpace(source.InputFormat)), "'")
	source.PixelFormat = strings.Trim(strings.ToLower(strings.TrimSpace(source.PixelFormat)), "'")
	source.InputFormat = format
	switch format {
	case "":
		source.InputFormat = "v4l2"
	case "v4l2":
	case "bgr3", "mjpg", "mjpeg", "yuyv", "yuyv422", "uyvy", "nv12":
		if source.PixelFormat == "" {
			source.PixelFormat = format
		}
		source.InputFormat = "v4l2"
	default:
		if source.PixelFormat == "" {
			source.PixelFormat = format
		}
		source.InputFormat = "v4l2"
	}
	return source
}

func rawFFmpegSampleFormat(format string) string {
	switch strings.ToLower(format) {
	case "s16":
		return "s16le"
	case "s24":
		return "s24le"
	case "s32":
		return "s32le"
	case "f32":
		return "f32le"
	case "f64":
		return "f64le"
	default:
		return strings.ToLower(format)
	}
}

func shouldSplitFLAC(c Config) bool {
	return strings.EqualFold(c.AudioCodec, "flac") && c.AudioChannels > 8
}

func effectiveAudioChannelOffset(c Config) int {
	if c.AudioChannelOffset >= 0 {
		return c.AudioChannelOffset % c.AudioChannels
	}
	return 0
}

func audioSplitFilter(channels, offset, sampleRate int) string {
	parts := make([]string, 0, channels)
	for outputChannel := 0; outputChannel < channels; outputChannel++ {
		inputChannel := outputChannel - offset
		if inputChannel < 0 || inputChannel >= channels {
			parts = append(parts, fmt.Sprintf("[0:a:0]pan=1c|c0=0*c0[a%d]", outputChannel))
			continue
		}
		parts = append(parts, fmt.Sprintf("[0:a:0]pan=1c|c0=c%d[a%d]", inputChannel, outputChannel))
	}
	return strings.Join(parts, ";")
}
