package main

import (
	"context"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"xusb-recorder/lib/recorder"
)

type videoList []recorder.VideoSource

func (v *videoList) String() string {
	parts := make([]string, 0, len(*v))
	for _, source := range *v {
		parts = append(parts, source.Device)
	}
	return strings.Join(parts, ",")
}

func (v *videoList) Set(value string) error {
	source, err := parseVideoSource(value)
	if err != nil {
		return err
	}
	*v = append(*v, source)
	return nil
}

func main() {
	defaults := recorder.DefaultConfig()
	var videos videoList
	var printOnly bool
	var listOnly bool
	var apiOnly bool
	var apiAddr string

	config := defaults
	flags := flag.NewFlagSet(os.Args[0], flag.ExitOnError)
	flags.StringVar(&config.OutputPath, "output", "", "output MKV path")
	flags.StringVar(&config.OutputExists, "output-exists", defaults.OutputExists, "what to do if output exists: fail, overwrite, or append")
	flags.StringVar(&config.AudioBackend, "audio-backend", defaults.AudioBackend, "audio backend: alsa or pipewire")
	flags.StringVar(&config.AudioDevice, "audio-device", defaults.AudioDevice, "ALSA audio device, for example hw:XUSB or hw:2,0")
	flags.IntVar(&config.AudioChannels, "audio-channels", defaults.AudioChannels, "audio channel count")
	flags.IntVar(&config.AudioChannelOffset, "audio-channel-offset", defaults.AudioChannelOffset, "output channel offset, -1 for backend default")
	flags.StringVar(&config.AudioSampleFormat, "audio-sample-format", defaults.AudioSampleFormat, "audio sample format, for example s16, s24, s32")
	flags.IntVar(&config.SampleRate, "sample-rate", defaults.SampleRate, "audio sample rate")
	flags.StringVar(&config.AudioCodec, "audio-codec", defaults.AudioCodec, "audio codec, for example flac, pcm_s24le, aac, opus")
	flags.StringVar(&config.AudioBitrate, "audio-bitrate", defaults.AudioBitrate, "audio bitrate for lossy codecs, for example 512k")
	flags.StringVar(&config.VideoCodec, "video-codec", defaults.VideoCodec, "video codec used when video inputs are present")
	flags.StringVar(&config.VideoPreset, "video-preset", defaults.VideoPreset, "video encoder preset")
	flags.IntVar(&config.VideoCRF, "video-crf", defaults.VideoCRF, "video CRF, 0-51 for libx264/libx265")
	flags.StringVar(&config.FFmpegPath, "ffmpeg", defaults.FFmpegPath, "ffmpeg executable path")
	flags.Var(&videos, "video", "video source spec: device[,format=v4l2][,pixel_format=bgr3][,fps=30][,size=1920x1080]. Repeat for multiple sources")
	flags.BoolVar(&printOnly, "print", false, "print ffmpeg command without running it")
	flags.BoolVar(&listOnly, "list", false, "list available audio and video capture devices")
	flags.BoolVar(&apiOnly, "api", false, "run HTTP REST API instead of recording")
	flags.StringVar(&apiAddr, "api-addr", ":8080", "HTTP REST API listen address")

	if err := validateFlagPrefixes(os.Args[1:]); err != nil {
		fatal(err)
	}
	args, err := normalizeShortFlags(os.Args[1:])
	if err != nil {
		fatal(err)
	}
	if err := flags.Parse(args); err != nil {
		fatal(err)
	}

	if listOnly {
		if err := listDevices(); err != nil {
			fatal(err)
		}
		return
	}

	config.VideoSources = videos
	if apiOnly {
		if err := runAPI(apiAddr, config); err != nil {
			fatal(err)
		}
		return
	}

	rec, err := recorder.New(config)
	if err != nil {
		fatal(err)
	}

	if printOnly {
		if name, args, ok := rec.CaptureCommand(); ok {
			fmt.Printf("%s %s | %s %s\n", name, shellJoin(args), config.FFmpegPath, shellJoin(rec.Args()))
			return
		}
		fmt.Printf("%s %s\n", config.FFmpegPath, shellJoin(rec.Args()))
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), shutdownSignals()...)
	defer stop()

	if err := rec.Run(ctx, os.Stdout, os.Stderr); err != nil {
		fatal(err)
	}
}

func validateFlagPrefixes(args []string) error {
	for _, arg := range args {
		if arg == "--" {
			return nil
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			continue
		}
		if strings.HasPrefix(arg, "---") {
			return fmt.Errorf("invalid flag %q: use one dash for one-character flags and two dashes for longer flags", arg)
		}

		name := strings.TrimLeft(arg, "-")
		if key, _, ok := strings.Cut(name, "="); ok {
			name = key
		}
		if name == "" {
			continue
		}
		if strings.HasPrefix(arg, "--") && len(name) == 1 {
			return fmt.Errorf("invalid flag %q: one-character flags must use one dash, for example -%s", arg, name)
		}
		if strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && len(name) > 1 {
			return fmt.Errorf("invalid flag %q: multi-character flags must use two dashes, for example --%s", arg, name)
		}
	}

	return nil
}

func normalizeShortFlags(args []string) ([]string, error) {
	aliases := map[string]string{
		"a": "audio-device",
		"l": "list",
		"o": "output",
		"p": "print",
		"v": "video",
	}

	normalized := make([]string, 0, len(args))
	for _, arg := range args {
		if arg == "--" {
			normalized = append(normalized, arg)
			continue
		}
		if !strings.HasPrefix(arg, "-") || strings.HasPrefix(arg, "--") || arg == "-" {
			normalized = append(normalized, arg)
			continue
		}

		name := strings.TrimPrefix(arg, "-")
		value := ""
		if key, val, ok := strings.Cut(name, "="); ok {
			name = key
			value = "=" + val
		}

		longName, ok := aliases[name]
		if !ok {
			return nil, fmt.Errorf("unknown short flag %q", arg)
		}
		normalized = append(normalized, "--"+longName+value)
	}

	return normalized, nil
}

func listDevices() error {
	fmt.Println("Audio capture devices:")
	printCommandOutput("arecord", "-l")
	printCommandOutput("arecord", "-L")
	listAudioModes()
	listPipeWireAudioSources()

	fmt.Println("Video capture devices:")
	if !printCommandOutput("v4l2-ctl", "--list-devices") {
		paths, err := filepath.Glob("/dev/video*")
		if err != nil {
			return err
		}
		if len(paths) == 0 {
			fmt.Println("  no /dev/video* devices found")
			return nil
		}
		for _, path := range paths {
			if isDevice(path) {
				fmt.Printf("  %s\n", path)
				fmt.Printf("    recorder arg: --video %s\n", shellQuote(path))
			}
		}
	}
	listVideoModes()

	return nil
}

func listPipeWireAudioSources() {
	fmt.Println("PipeWire audio sources:")
	if output, ok := commandOutput("pactl", "list", "sources"); ok {
		printPipeWireSourceHints(output)
		return
	}
	if !printCommandOutput("pw-cli", "ls", "Node") {
		fmt.Println("  PipeWire source listing needs pactl or pw-cli")
	}
}

func listAudioModes() {
	device := recorder.DefaultConfig().AudioDevice
	fmt.Printf("Audio modes for %s:\n", device)
	if output, ok := commandOutput("arecord", "--device", device, "--dump-hw-params", "--duration", "0", "/dev/null"); ok {
		printIndented(output)
		printAudioArgHints(device, output)
		return
	}

	fmt.Printf("  direct ALSA query failed; %s may be busy\n", device)
	if !printAudioProcModes(device) {
		fmt.Println("  no read-only /proc/asound stream modes found")
	}
}

func printAudioProcModes(device string) bool {
	card, ok := audioProcCard(device)
	if !ok {
		return printAudioProcStreams(device, "/proc/asound/card*/stream*")
	}
	return printAudioProcStreams(device, filepath.Join("/proc/asound", "card"+card, "stream*"))
}

func audioProcCard(device string) (string, bool) {
	if !strings.HasPrefix(device, "hw:") {
		return "", false
	}

	name := strings.TrimPrefix(device, "hw:")
	if key, _, ok := strings.Cut(name, ","); ok {
		name = key
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return "", false
	}
	if isDigits(name) {
		return name, true
	}

	cards, err := os.ReadFile("/proc/asound/cards")
	if err != nil {
		return "", false
	}
	for _, line := range strings.Split(string(cards), "\n") {
		cardID, cardName, ok := parseProcCardLine(line)
		if ok && cardName == name {
			return cardID, true
		}
	}

	return "", false
}

func parseProcCardLine(line string) (string, string, bool) {
	line = strings.TrimSpace(line)
	if line == "" {
		return "", "", false
	}

	fields := strings.Fields(line)
	if len(fields) == 0 || !isDigits(fields[0]) {
		return "", "", false
	}

	start := strings.Index(line, "[")
	end := strings.Index(line, "]")
	if start == -1 || end == -1 || end <= start {
		return "", "", false
	}

	return fields[0], strings.TrimSpace(line[start+1 : end]), true
}

func printAudioProcStreams(device, pattern string) bool {
	paths, err := filepath.Glob(pattern)
	if err != nil || len(paths) == 0 {
		return false
	}
	sort.Strings(paths)

	printed := false
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil || len(data) == 0 {
			continue
		}
		printed = true
		fmt.Printf("  %s:\n", path)
		printIndented(string(data))
		printAudioArgHints(device, string(data))
	}

	return printed
}

func isDigits(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func listVideoModes() {
	paths, err := filepath.Glob("/dev/video*")
	if err != nil {
		fmt.Printf("  failed to find video devices: %v\n", err)
		return
	}
	sort.Strings(paths)

	found := false
	for _, path := range paths {
		if !isDevice(path) {
			continue
		}
		found = true
		fmt.Printf("Video modes for %s:\n", path)
		if output, ok := commandOutput("v4l2-ctl", "--device", path, "--list-formats-ext"); ok {
			printIndented(output)
			printVideoArgHints(path, output)
		} else {
			fmt.Printf("  unable to query %s; try v4l2-ctl --device %s --list-formats-ext\n", path, path)
		}
	}

	if !found {
		fmt.Println("Video modes:")
		fmt.Println("  no /dev/video* devices found")
	}
}

func printCommandOutput(name string, args ...string) bool {
	output, ok := commandOutput(name, args...)
	if ok {
		printIndented(output)
	}
	return ok
}

func commandOutput(name string, args ...string) (string, bool) {
	path, err := exec.LookPath(name)
	if err != nil {
		fmt.Printf("  %s not found\n", name)
		return "", false
	}

	cmd := exec.Command(path, args...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		fmt.Printf("  %s %s failed: %v\n", name, strings.Join(args, " "), err)
		if len(output) > 0 {
			printIndented(string(output))
		}
		return "", false
	}

	return string(output), true
}

func printAudioArgHints(device, output string) {
	hints := audioArgHints(device, output)
	if len(hints) == 0 {
		return
	}
	fmt.Println("  recorder args:")
	for _, hint := range hints {
		fmt.Printf("    %s\n", hint)
	}
}

func printPipeWireSourceHints(output string) {
	sources := parsePulseSources(output)
	if len(sources) == 0 {
		printIndented(output)
		return
	}

	for _, source := range sources {
		fmt.Printf("  %s\n", source.Name)
		if source.Description != "" {
			fmt.Printf("    description: %s\n", source.Description)
		}
		if source.Channels > 0 {
			fmt.Printf("    channels: %d\n", source.Channels)
		}
		if source.SampleRate > 0 {
			fmt.Printf("    sample rate: %d\n", source.SampleRate)
		}

		parts := []string{"--audio-backend", "pipewire", "--audio-device", shellQuote(source.Name)}
		if source.Channels > 0 {
			parts = append(parts, "--audio-channels", strconv.Itoa(source.Channels))
		}
		if source.SampleRate > 0 {
			parts = append(parts, "--sample-rate", strconv.Itoa(source.SampleRate))
		}
		fmt.Printf("    recorder arg: %s\n", strings.Join(parts, " "))
	}
}

type pulseSource struct {
	Name        string
	Description string
	Channels    int
	SampleRate  int
}

func parsePulseSources(output string) []pulseSource {
	var sources []pulseSource
	var current pulseSource
	flush := func() {
		if current.Name != "" {
			sources = append(sources, current)
		}
		current = pulseSource{}
	}

	for _, line := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "Source #") {
			flush()
			continue
		}
		if value, ok := strings.CutPrefix(trimmed, "Name:"); ok {
			current.Name = strings.TrimSpace(value)
			continue
		}
		if value, ok := strings.CutPrefix(trimmed, "Description:"); ok {
			current.Description = strings.TrimSpace(value)
			continue
		}
		if value, ok := strings.CutPrefix(trimmed, "Sample Specification:"); ok {
			current.Channels = parsePulseChannels(value)
			current.SampleRate = parsePulseSampleRate(value)
		}
	}
	flush()

	return sources
}

func parsePulseChannels(value string) int {
	matches := regexp.MustCompile(`\b(\d+)ch\b`).FindStringSubmatch(value)
	if len(matches) == 0 {
		return 0
	}
	channels, err := strconv.Atoi(matches[1])
	if err != nil {
		return 0
	}
	return channels
}

func parsePulseSampleRate(value string) int {
	matches := regexp.MustCompile(`\b(\d+)Hz\b`).FindStringSubmatch(value)
	if len(matches) == 0 {
		return 0
	}
	rate, err := strconv.Atoi(matches[1])
	if err != nil {
		return 0
	}
	return rate
}

func audioArgHints(device, output string) []string {
	channels := parseAudioValues(output, "CHANNELS", "Channels")
	rates := parseAudioValues(output, "RATE", "Rates")

	if len(channels) == 0 && len(rates) == 0 {
		return []string{fmt.Sprintf("--audio-device %s", shellQuote(device))}
	}
	if len(channels) == 0 {
		channels = []int{0}
	}
	if len(rates) == 0 {
		rates = []int{0}
	}

	hints := make([]string, 0, len(channels)*len(rates))
	for _, channel := range channels {
		for _, rate := range rates {
			parts := []string{"--audio-device", shellQuote(device)}
			if channel > 0 {
				parts = append(parts, "--audio-channels", strconv.Itoa(channel))
			}
			if rate > 0 {
				parts = append(parts, "--sample-rate", strconv.Itoa(rate))
			}
			hints = append(hints, strings.Join(parts, " "))
			if len(hints) >= 20 {
				return append(hints, "...more combinations available in the modes above")
			}
		}
	}

	return hints
}

func parseAudioValues(output string, keys ...string) []int {
	var values []int
	for _, line := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(line)
		for _, key := range keys {
			if strings.HasPrefix(trimmed, key+":") {
				values = append(values, integers(trimmed)...)
			}
		}
	}
	return uniqueSortedInts(values)
}

func printVideoArgHints(device, output string) {
	hints := videoArgHints(device, output)
	if len(hints) == 0 {
		return
	}
	fmt.Println("  recorder args:")
	for _, hint := range hints {
		fmt.Printf("    %s\n", hint)
	}
}

func videoArgHints(device, output string) []string {
	var hints []string
	currentPixelFormat := ""
	currentSize := ""
	for _, line := range strings.Split(output, "\n") {
		if pixelFormat, ok := parseVideoPixelFormat(line); ok {
			currentPixelFormat = pixelFormat
			currentSize = ""
			continue
		}
		if size, ok := parseVideoSize(line); ok {
			currentSize = size
			continue
		}
		if fps, ok := parseVideoFPS(line); ok && currentSize != "" {
			parts := []string{"--video", shellQuote(device)}
			if currentPixelFormat != "" {
				parts = append(parts, "pixel_format="+currentPixelFormat)
			}
			parts = append(parts, "size="+currentSize, "fps="+fps)
			hints = append(hints, strings.Join(parts[:2], " ")+","+strings.Join(parts[2:], ","))
			if len(hints) >= 40 {
				return append(uniqueStrings(hints), "...more modes available above")
			}
		}
	}
	return uniqueStrings(hints)
}

func parseVideoPixelFormat(line string) (string, bool) {
	pixelFormat, emulated, ok := parseVideoFormatLine(line)
	if !ok || !emulated {
		return "", false
	}
	return pixelFormat, true
}

func parseVideoSize(line string) (string, bool) {
	matches := regexp.MustCompile(`\b(\d+x\d+)\b`).FindStringSubmatch(line)
	if len(matches) == 0 || !strings.Contains(line, "Size:") {
		return "", false
	}
	return matches[1], true
}

func parseVideoFPS(line string) (string, bool) {
	if !strings.Contains(line, "fps") {
		return "", false
	}
	matches := regexp.MustCompile(`\((\d+(?:\.\d+)?)\s+fps\)`).FindStringSubmatch(line)
	if len(matches) == 0 {
		return "", false
	}
	return trimTrailingZeroFraction(matches[1]), true
}

func trimTrailingZeroFraction(value string) string {
	if !strings.Contains(value, ".") {
		return value
	}
	value = strings.TrimRight(value, "0")
	return strings.TrimRight(value, ".")
}

func integers(value string) []int {
	matches := regexp.MustCompile(`\d+`).FindAllString(value, -1)
	values := make([]int, 0, len(matches))
	for _, match := range matches {
		parsed, err := strconv.Atoi(match)
		if err == nil {
			values = append(values, parsed)
		}
	}
	return values
}

func uniqueSortedInts(values []int) []int {
	seen := make(map[int]bool, len(values))
	unique := make([]int, 0, len(values))
	for _, value := range values {
		if value <= 0 || seen[value] {
			continue
		}
		seen[value] = true
		unique = append(unique, value)
	}
	sort.Ints(unique)
	return unique
}

func uniqueStrings(values []string) []string {
	seen := make(map[string]bool, len(values))
	unique := make([]string, 0, len(values))
	for _, value := range values {
		if seen[value] {
			continue
		}
		seen[value] = true
		unique = append(unique, value)
	}
	return unique
}

func printIndented(output string) {
	output = strings.TrimRight(output, "\n")
	if output == "" {
		fmt.Println("  no output")
		return
	}
	for _, line := range strings.Split(output, "\n") {
		fmt.Printf("  %s\n", line)
	}
}

func isDevice(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return info.Mode().Type()&fs.ModeDevice != 0
}

func parseVideoSource(value string) (recorder.VideoSource, error) {
	parts := strings.Split(value, ",")
	if len(parts) == 0 || strings.TrimSpace(parts[0]) == "" {
		return recorder.VideoSource{}, fmt.Errorf("video device is required")
	}

	source := recorder.VideoSource{
		Device:      strings.TrimSpace(parts[0]),
		InputFormat: "v4l2",
	}

	for _, raw := range parts[1:] {
		key, val, ok := strings.Cut(strings.TrimSpace(raw), "=")
		if !ok || key == "" || val == "" {
			return recorder.VideoSource{}, fmt.Errorf("invalid video option %q", raw)
		}

		switch key {
		case "format":
			source.InputFormat = val
		case "pixel_format", "input_format":
			source.PixelFormat = val
		case "fps", "framerate":
			source.FrameRate = val
		case "size", "video_size":
			source.Size = val
		default:
			return recorder.VideoSource{}, fmt.Errorf("unknown video option %q", key)
		}
	}

	return withDefaultVideoMode(normalizeVideoSourceFormat(source)), nil
}

func withDefaultVideoMode(source recorder.VideoSource) recorder.VideoSource {
	if source.Device == "" {
		return source
	}
	output, ok := silentCommandOutput("v4l2-ctl", "--device", source.Device, "--list-formats-ext")
	if !ok {
		output = ""
	}
	return withDefaultVideoModeFromOutput(source, output, videoDeviceName(source.Device))
}

func withDefaultVideoModeFromOutput(source recorder.VideoSource, output, deviceName string) recorder.VideoSource {
	modes := defaultVideoModes(output, deviceName)
	if len(modes) == 0 {
		return source
	}
	mode := preferredVideoMode(modes)
	if source.PixelFormat == "" {
		source.PixelFormat = mode.PixelFormat
	}
	if source.Size == "" {
		source.Size = mode.Size
	}
	if source.FrameRate == "" {
		source.FrameRate = mode.FrameRate
	}
	return source
}

func defaultVideoModes(output, deviceName string) []videoMode {
	modes := parseVideoModes(output)
	if isUSBVideoName(deviceName) && !hasVideoPixelFormat(modes, "bgr3") {
		modes = append([]videoMode{{PixelFormat: "bgr3", Emulated: true}}, modes...)
	}
	return modes
}

type videoMode struct {
	PixelFormat string
	Size        string
	FrameRate   string
	Emulated    bool
}

func parseVideoModes(output string) []videoMode {
	var modes []videoMode
	currentFormat := ""
	currentEmulated := false
	currentSize := ""
	for _, line := range strings.Split(output, "\n") {
		if pixelFormat, emulated, ok := parseVideoFormatLine(line); ok {
			currentFormat = pixelFormat
			currentEmulated = emulated
			currentSize = ""
			continue
		}
		if size, ok := parseVideoSize(line); ok {
			currentSize = size
			continue
		}
		if fps, ok := parseVideoFPS(line); ok && currentFormat != "" && currentSize != "" {
			modes = append(modes, videoMode{PixelFormat: currentFormat, Size: currentSize, FrameRate: fps, Emulated: currentEmulated})
		}
	}
	return modes
}

func hasVideoPixelFormat(modes []videoMode, pixelFormat string) bool {
	for _, mode := range modes {
		if mode.PixelFormat == pixelFormat {
			return true
		}
	}
	return false
}

func preferredVideoMode(modes []videoMode) videoMode {
	for _, mode := range modes {
		if mode.Emulated && mode.PixelFormat == "bgr3" {
			return mode
		}
	}
	for _, mode := range modes {
		if mode.PixelFormat == "bgr3" {
			return mode
		}
	}
	return modes[0]
}

func parseVideoFormatLine(line string) (string, bool, bool) {
	matches := regexp.MustCompile(`'([^']+)'`).FindStringSubmatch(line)
	if len(matches) == 0 || !strings.Contains(line, "]:") {
		return "", false, false
	}
	return strings.ToLower(matches[1]), strings.Contains(strings.ToLower(line), "emulated"), true
}

func videoDeviceName(device string) string {
	output, ok := silentCommandOutput("v4l2-ctl", "--list-devices")
	if !ok {
		return ""
	}
	return parseVideoDeviceName(output, device)
}

func parseVideoDeviceName(output, device string) string {
	currentName := ""
	for _, line := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			currentName = ""
			continue
		}
		if !strings.HasPrefix(line, "\t") && strings.HasSuffix(trimmed, ":") {
			currentName = strings.TrimSuffix(trimmed, ":")
			continue
		}
		if trimmed == device {
			return currentName
		}
	}
	return ""
}

func isUSBVideoName(name string) bool {
	normalized := strings.ToLower(strings.Join(strings.Fields(name), " "))
	return strings.Contains(normalized, "usb video")
}

func shellJoin(args []string) string {
	quoted := make([]string, len(args))
	for i, arg := range args {
		quoted[i] = shellQuote(arg)
	}
	return strings.Join(quoted, " ")
}

func shellQuote(arg string) string {
	if arg == "" {
		return "''"
	}
	if strings.ContainsAny(arg, " \t\n'\"$`\\") {
		return "'" + strings.ReplaceAll(arg, "'", "'\\''") + "'"
	}
	return arg
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "xusb-recorder: %v\n", err)
	os.Exit(1)
}
