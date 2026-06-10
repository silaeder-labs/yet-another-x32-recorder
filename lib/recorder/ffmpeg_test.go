package recorder

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestBuildFFmpegArgsAudioOnly(t *testing.T) {
	config := DefaultConfig()
	config.OutputPath = "take.mkv"

	got := BuildFFmpegArgs(config)
	want := []string{
		"-hide_banner", "-y", "-thread_queue_size", "4096",
		"-f", "s32le", "-ar", "48000", "-ac", "32", "-i", "pipe:0",
	}
	want = append(want, wantMonoFLACSplitArgs(32, 0, 48000)...)
	want = append(want, "-f", "matroska", "take.mkv")

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("args mismatch\ngot:  %#v\nwant: %#v", got, want)
	}
}

func TestCaptureCommandALSA(t *testing.T) {
	config := DefaultConfig()
	name, got, ok := CaptureCommand(config)
	want := []string{"-D", "hw:XUSB", "-f", "S32_LE", "-r", "48000", "-c", "32", "-t", "raw"}

	if !ok {
		t.Fatal("CaptureCommand() ok = false")
	}
	if name != "arecord" {
		t.Fatalf("CaptureCommand() name = %q; want arecord", name)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("CaptureCommand() args = %#v; want %#v", got, want)
	}
}

func TestBuildFFmpegArgsPipeWireAudio(t *testing.T) {
	config := DefaultConfig()
	config.OutputPath = "take.mkv"
	config.AudioBackend = "pipewire"
	config.AudioDevice = "alsa_input.usb-BEHRINGER_X-USB-00.multichannel-input"

	got := BuildFFmpegArgs(config)
	want := []string{
		"-hide_banner", "-y", "-thread_queue_size", "4096",
		"-f", "s32le", "-ar", "48000", "-ac", "32", "-i", "pipe:0",
	}
	want = append(want, wantMonoFLACSplitArgs(32, 0, 48000)...)
	want = append(want, "-f", "matroska", "take.mkv")

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("args mismatch\ngot:  %#v\nwant: %#v", got, want)
	}
}

func TestBuildFFmpegArgsOutputExistsFail(t *testing.T) {
	config := DefaultConfig()
	config.OutputPath = "take.mkv"
	config.OutputExists = "fail"

	got := BuildFFmpegArgs(config)
	if got[1] != "-n" {
		t.Fatalf("overwrite flag = %q; want -n", got[1])
	}
}

func TestBuildFFmpegArgsWithVideoSources(t *testing.T) {
	config := DefaultConfig()
	config.OutputPath = "take.mkv"
	config.VideoSources = []VideoSource{
		{Device: "/dev/video0", InputFormat: "v4l2", PixelFormat: "bgr3", FrameRate: "30", Size: "1920x1080"},
		{Device: "/dev/video2", InputFormat: "v4l2"},
	}

	got := BuildFFmpegArgs(config)
	want := []string{
		"-hide_banner", "-y", "-thread_queue_size", "4096",
		"-f", "s32le", "-ar", "48000", "-ac", "32", "-i", "pipe:0",
		"-thread_queue_size", "1024", "-f", "v4l2", "-input_format", "bgr24", "-framerate", "30", "-video_size", "1920x1080", "-i", "/dev/video0",
		"-thread_queue_size", "1024", "-f", "v4l2", "-i", "/dev/video2",
	}
	want = append(want, wantMonoFLACSplitArgs(32, 0, 48000)...)
	want = append(want,
		"-map", "1:v:0", "-map", "2:v:0",
		"-c:v", "libx264", "-preset", "veryfast", "-crf", "23",
		"-f", "matroska", "take.mkv",
	)

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("args mismatch\ngot:  %#v\nwant: %#v", got, want)
	}
}

func wantMonoFLACSplitArgs(channels, offset, sampleRate int) []string {
	filters := make([]string, 0, channels)
	args := make([]string, 0, 2+channels*2+2)
	for outputChannel := 0; outputChannel < channels; outputChannel++ {
		inputChannel := outputChannel - offset
		if inputChannel < 0 || inputChannel >= channels {
			filters = append(filters, fmt.Sprintf("[0:a:0]pan=1c|c0=0*c0[a%d]", outputChannel))
			continue
		}
		filters = append(filters, fmt.Sprintf("[0:a:0]pan=1c|c0=c%d[a%d]", inputChannel, outputChannel))
	}
	args = append(args, "-filter_complex", strings.Join(filters, ";"))
	for channel := 0; channel < channels; channel++ {
		args = append(args, "-map", fmt.Sprintf("[a%d]", channel))
	}
	return append(args, "-c:a", "flac")
}

func TestBuildFFmpegArgsSmallFLACStreamIsNotSplit(t *testing.T) {
	config := DefaultConfig()
	config.OutputPath = "take.mkv"
	config.AudioChannels = 8

	got := BuildFFmpegArgs(config)
	want := []string{
		"-hide_banner", "-y", "-thread_queue_size", "4096",
		"-f", "s32le", "-ar", "48000", "-ac", "8", "-i", "pipe:0",
		"-map", "0:a:0", "-c:a", "flac",
		"-f", "matroska", "take.mkv",
	}

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("args mismatch\ngot:  %#v\nwant: %#v", got, want)
	}
}

func TestBuildFFmpegArgsVideoOnly(t *testing.T) {
	config := DefaultConfig()
	config.OutputPath = "take.mkv"
	config.AudioEnabled = false
	config.VideoSources = []VideoSource{{Device: "/dev/video2", InputFormat: "v4l2", PixelFormat: "bgr3"}}

	got := BuildFFmpegArgs(config)
	want := []string{
		"-hide_banner", "-y",
		"-thread_queue_size", "1024", "-f", "v4l2", "-input_format", "bgr24", "-i", "/dev/video2",
		"-map", "0:v:0",
		"-c:v", "libx264", "-preset", "veryfast", "-crf", "23",
		"-f", "matroska", "take.mkv",
	}

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("args mismatch\ngot:  %#v\nwant: %#v", got, want)
	}
}

func TestBuildFFmpegArgsNormalizesPixelFormatInputFormat(t *testing.T) {
	config := DefaultConfig()
	config.OutputPath = "take.mkv"
	config.AudioEnabled = false
	config.VideoSources = []VideoSource{{Device: "/dev/video2", InputFormat: "bgr3"}}

	got := BuildFFmpegArgs(config)
	want := []string{
		"-hide_banner", "-y",
		"-thread_queue_size", "1024", "-f", "v4l2", "-input_format", "bgr24", "-i", "/dev/video2",
		"-map", "0:v:0",
		"-c:v", "libx264", "-preset", "veryfast", "-crf", "23",
		"-f", "matroska", "take.mkv",
	}

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("args mismatch\ngot:  %#v\nwant: %#v", got, want)
	}
}

func TestBuildFFmpegArgsNormalizesUnknownCameraFormatAsPixelFormat(t *testing.T) {
	config := DefaultConfig()
	config.OutputPath = "take.mkv"
	config.AudioEnabled = false
	config.VideoSources = []VideoSource{{Device: "/dev/video2", InputFormat: " BGR3 "}}

	got := BuildFFmpegArgs(config)
	want := []string{
		"-hide_banner", "-y",
		"-thread_queue_size", "1024", "-f", "v4l2", "-input_format", "bgr24", "-i", "/dev/video2",
		"-map", "0:v:0",
		"-c:v", "libx264", "-preset", "veryfast", "-crf", "23",
		"-f", "matroska", "take.mkv",
	}

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("args mismatch\ngot:  %#v\nwant: %#v", got, want)
	}
}
