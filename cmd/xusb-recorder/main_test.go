package main

import (
	"reflect"
	"testing"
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

func TestVideoArgHints(t *testing.T) {
	output := `ioctl: VIDIOC_ENUM_FMT
	Type: Video Capture

	[0]: 'MJPG' (Motion-JPEG, compressed)
		Size: Discrete 1920x1080
			Interval: Discrete 0.033s (30.000 fps)
			Interval: Discrete 0.040s (25.000 fps)
		Size: Discrete 1280x720
			Interval: Discrete 0.017s (60.000 fps)`

	got := videoArgHints("/dev/video0", output)
	want := []string{
		"--video /dev/video0,size=1920x1080,fps=30",
		"--video /dev/video0,size=1920x1080,fps=25",
		"--video /dev/video0,size=1280x720,fps=60",
	}

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("videoArgHints() = %#v; want %#v", got, want)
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
