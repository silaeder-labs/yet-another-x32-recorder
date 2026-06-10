package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"xusb-recorder/lib/recorder"
)

func TestParseProcCardLine(t *testing.T) {
	tests := []struct {
		name     string
		line     string
		wantID   string
		wantName string
		wantOK   bool
	}{
		{
			name:     "named card",
			line:     " 2 [XUSB           ]: USB-Audio - X-USB",
			wantID:   "2",
			wantName: "XUSB",
			wantOK:   true,
		},
		{
			name:   "detail line",
			line:   "                      BEHRINGER X-USB at usb-0000:00:14.0-4, high speed",
			wantOK: false,
		},
		{
			name:   "empty line",
			line:   "",
			wantOK: false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			gotID, gotName, gotOK := parseProcCardLine(test.line)
			if gotID != test.wantID || gotName != test.wantName || gotOK != test.wantOK {
				t.Fatalf("parseProcCardLine() = %q, %q, %v; want %q, %q, %v", gotID, gotName, gotOK, test.wantID, test.wantName, test.wantOK)
			}
		})
	}
}

func TestIsDigits(t *testing.T) {
	tests := []struct {
		value string
		want  bool
	}{
		{value: "0", want: true},
		{value: "23", want: true},
		{value: "XUSB", want: false},
		{value: "", want: false},
	}

	for _, test := range tests {
		if got := isDigits(test.value); got != test.want {
			t.Fatalf("isDigits(%q) = %v; want %v", test.value, got, test.want)
		}
	}
}

func TestAudioArgHints(t *testing.T) {
	output := `HW Params of device "hw:XUSB":
--------------------
CHANNELS: 2 4 8 16 32
RATE: [44100 48000]
--------------------`

	got := audioArgHints("hw:XUSB", output)
	want := []string{
		"--audio-device hw:XUSB --audio-channels 2 --sample-rate 44100",
		"--audio-device hw:XUSB --audio-channels 2 --sample-rate 48000",
		"--audio-device hw:XUSB --audio-channels 4 --sample-rate 44100",
		"--audio-device hw:XUSB --audio-channels 4 --sample-rate 48000",
		"--audio-device hw:XUSB --audio-channels 8 --sample-rate 44100",
		"--audio-device hw:XUSB --audio-channels 8 --sample-rate 48000",
		"--audio-device hw:XUSB --audio-channels 16 --sample-rate 44100",
		"--audio-device hw:XUSB --audio-channels 16 --sample-rate 48000",
		"--audio-device hw:XUSB --audio-channels 32 --sample-rate 44100",
		"--audio-device hw:XUSB --audio-channels 32 --sample-rate 48000",
	}

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("audioArgHints() = %#v; want %#v", got, want)
	}
}

func TestAudioArgHintsFallback(t *testing.T) {
	got := audioArgHints("hw:2,0", "no structured modes")
	want := []string{"--audio-device hw:2,0"}

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("audioArgHints() = %#v; want %#v", got, want)
	}
}

func TestParseARecordListDevices(t *testing.T) {
	output := `**** List of CAPTURE Hardware Devices ****
card 2: XUSB [X-USB], device 0: USB Audio [USB Audio]
  Subdevices: 1/1`

	got := parseARecordListDevices(output)
	if len(got) != 1 || got[0].Device != "hw:2,0" || got[0].Kind != "alsa" {
		t.Fatalf("parseARecordListDevices() = %#v", got)
	}
}

func TestParseARecordPCMDevices(t *testing.T) {
	output := `default
    Default ALSA Output
hw:CARD=XUSB,DEV=0
    X-USB, USB Audio
    Direct hardware device without any conversions`

	got := parseARecordPCMDevices(output)
	if !containsAudioDevice(got, "hw:CARD=XUSB,DEV=0") {
		t.Fatalf("parseARecordPCMDevices() = %#v", got)
	}
}

func containsAudioDevice(devices []audioDevice, device string) bool {
	for _, item := range devices {
		if item.Device == device {
			return true
		}
	}
	return false
}

func TestPreferredInt(t *testing.T) {
	if got := preferredInt([]int{2, 8, 32}, 32); got != 32 {
		t.Fatalf("preferredInt() = %d; want 32", got)
	}
	if got := preferredInt([]int{2, 8}, 32); got != 8 {
		t.Fatalf("preferredInt() = %d; want 8", got)
	}
}

func TestDefaultALSAAudioDevice(t *testing.T) {
	got := defaultALSAAudioDevice()
	if got.Kind != "alsa" || got.Device == "" || got.Channels == 0 || got.SampleRate == 0 || got.SampleFormat == "" {
		t.Fatalf("defaultALSAAudioDevice() = %#v", got)
	}
}

func TestParseVideoDevicePaths(t *testing.T) {
	output := `USB video: USB video:
	/dev/video2
	/dev/video3

Other Camera:
	/dev/video0`
	got := parseVideoDevicePaths(output)
	want := []string{"/dev/video2", "/dev/video3", "/dev/video0"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseVideoDevicePaths() = %#v; want %#v", got, want)
	}
}

func TestDevicesResponseUsesEmptyArrays(t *testing.T) {
	data, err := json.Marshal(devicesResponse{Audio: nonNilAudioDevices(nil), Video: nonNilVideoDevices(nil)})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"audio":[],"video":[]}`
	if string(data) != want {
		t.Fatalf("json = %s; want %s", data, want)
	}
}

func TestRecordDevicesResponseUsesEmptyArray(t *testing.T) {
	data, err := json.Marshal(nonNilVideoSources(nil))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `[]` {
		t.Fatalf("json = %s; want []", data)
	}
}

func TestLoadAPIConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(`audio_enabled: true
audio_backend: alsa
audio_device: hw:2,0
audio_channels: 16
sample_rate: 44100
video_sources:
  - device: /dev/video2
    inputFormat: v4l2
    pixelFormat: bgr3
    frameRate: "30"
    size: 1280x720
`), 0o644); err != nil {
		t.Fatal(err)
	}

	got := loadAPIConfig(recorder.DefaultConfig(), path)
	if !got.AudioEnabled || got.AudioDevice != "hw:2,0" || got.AudioChannels != 16 || len(got.VideoSources) != 1 || got.VideoSources[0].PixelFormat != "bgr3" {
		t.Fatalf("loadAPIConfig() = %#v", got)
	}
}

func TestSaveAPIConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "config.yaml")
	config := recorder.DefaultConfig()
	config.AudioDevice = "hw:2,0"
	config.VideoSources = []recorder.VideoSource{{Device: "/dev/video2", InputFormat: "v4l2", PixelFormat: "bgr3"}}
	server := &apiServer{config: config, path: path}

	if err := server.saveLocked(); err != nil {
		t.Fatal(err)
	}
	loaded := loadAPIConfig(recorder.DefaultConfig(), path)
	if loaded.AudioDevice != "hw:2,0" || len(loaded.VideoSources) != 1 {
		t.Fatalf("loaded config = %#v", loaded)
	}
}

func TestVideoArgHints(t *testing.T) {
	output := `ioctl: VIDIOC_ENUM_FMT
	Type: Video Capture

	[0]: 'MJPG' (Motion-JPEG, compressed)
		Size: Discrete 1920x1080
			Interval: Discrete 0.033s (30.000 fps)
			Interval: Discrete 0.040s (25.000 fps)
		Size: Discrete 1280x720
			Interval: Discrete 0.017s (60.000 fps)
	[1]: 'BGR3' (24-bit BGR 8-8-8, emulated)
		Size: Discrete 640x480
			Interval: Discrete 0.033s (30.000 fps)`

	got := videoArgHints("/dev/video0", output)
	want := []string{
		"--video /dev/video0,size=1920x1080,fps=30",
		"--video /dev/video0,size=1920x1080,fps=25",
		"--video /dev/video0,size=1280x720,fps=60",
		"--video /dev/video0,pixel_format=bgr3,size=640x480,fps=30",
	}

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("videoArgHints() = %#v; want %#v", got, want)
	}
}

func TestParseVideoSourceDefaultsVideo2ToBGR3(t *testing.T) {
	got := withDefaultVideoModeFromOutput(recorder.VideoSource{Device: "/dev/video2"}, videoModeOutput(), "")
	if got.PixelFormat != "bgr3" {
		t.Fatalf("PixelFormat = %q; want bgr3", got.PixelFormat)
	}
	if got.Size != "640x480" {
		t.Fatalf("Size = %q; want 640x480", got.Size)
	}
	if got.FrameRate != "30" {
		t.Fatalf("FrameRate = %q; want 30", got.FrameRate)
	}
}

func TestParseVideoSourceKeepsExplicitVideo2PixelFormat(t *testing.T) {
	got := withDefaultVideoModeFromOutput(recorder.VideoSource{Device: "/dev/video2", PixelFormat: "mjpeg"}, videoModeOutput(), "")
	if got.PixelFormat != "mjpeg" {
		t.Fatalf("PixelFormat = %q; want mjpeg", got.PixelFormat)
	}
	if got.Size != "640x480" {
		t.Fatalf("Size = %q; want 640x480", got.Size)
	}
}

func videoModeOutput() string {
	return `ioctl: VIDIOC_ENUM_FMT
	Type: Video Capture

	[0]: 'MJPG' (Motion-JPEG, compressed)
		Size: Discrete 1920x1080
			Interval: Discrete 0.033s (30.000 fps)
	[1]: 'BGR3' (24-bit BGR 8-8-8, emulated)
		Size: Discrete 640x480
			Interval: Discrete 0.033s (30.000 fps)`
}

func TestUSBVideoNameAddsBGR3Fallback(t *testing.T) {
	got := withDefaultVideoModeFromOutput(recorder.VideoSource{Device: "/dev/video2"}, `ioctl: VIDIOC_ENUM_FMT
	Type: Video Capture

	[0]: 'MJPG' (Motion-JPEG, compressed)
		Size: Discrete 1920x1080
			Interval: Discrete 0.033s (30.000 fps)`, "USB video")
	if got.PixelFormat != "bgr3" {
		t.Fatalf("PixelFormat = %q; want bgr3", got.PixelFormat)
	}
}

func TestParseVideoDeviceName(t *testing.T) {
	output := `USB video: USB video:
	/dev/video2
	/dev/video3

Other Camera:
	/dev/video0`
	if got := parseVideoDeviceName(output, "/dev/video2"); got != "USB video: USB video" {
		t.Fatalf("parseVideoDeviceName() = %q", got)
	}
}

func TestAppendUSBVideoBGR3Hint(t *testing.T) {
	got := appendUSBVideoBGR3Hint("/dev/video2", "USB video", nil)
	want := []string{"--video /dev/video2,pixel_format=bgr3"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("appendUSBVideoBGR3Hint() = %#v; want %#v", got, want)
	}
}

func TestSelectedVideoSourceAllowsDirectPreviewDevice(t *testing.T) {
	got, err := selectedVideoSource(nil, videoStreamRequest{Device: "/dev/video2", InputFormat: "v4l2", PixelFormat: "bgr3", FrameRate: "60", Size: "1920x1080"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Device != "/dev/video2" || got.PixelFormat != "bgr3" || got.FrameRate != "60" || got.Size != "1920x1080" {
		t.Fatalf("selectedVideoSource() = %#v", got)
	}
}

func TestNormalizeVideoSourceFormatMovesBGR3ToPixelFormat(t *testing.T) {
	got := normalizeVideoSourceFormat(recorder.VideoSource{Device: "/dev/video2", InputFormat: "bgr3"})
	if got.InputFormat != "v4l2" || got.PixelFormat != "bgr3" {
		t.Fatalf("normalizeVideoSourceFormat() = %#v", got)
	}
}

func TestParsePulseSources(t *testing.T) {
	output := `Source #42
	State: RUNNING
	Name: alsa_input.usb-BEHRINGER_X-USB-00.multichannel-input
	Description: X-USB Multichannel Input
	Sample Specification: s32le 32ch 48000Hz
	Channel Map: aux0,aux1
Source #43
	Name: alsa_input.pci-0000_00_1f.3.analog-stereo
	Description: Built-in Audio Analog Stereo
	Sample Specification: s16le 2ch 44100Hz`

	got := parsePulseSources(output)
	want := []pulseSource{
		{
			Name:        "alsa_input.usb-BEHRINGER_X-USB-00.multichannel-input",
			Description: "X-USB Multichannel Input",
			Channels:    32,
			SampleRate:  48000,
		},
		{
			Name:        "alsa_input.pci-0000_00_1f.3.analog-stereo",
			Description: "Built-in Audio Analog Stereo",
			Channels:    2,
			SampleRate:  44100,
		},
	}

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parsePulseSources() = %#v; want %#v", got, want)
	}
}
