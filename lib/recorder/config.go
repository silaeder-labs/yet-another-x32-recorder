package recorder

import (
	"errors"
	"fmt"
	"strings"
)

type VideoSource struct {
	Device      string `json:"device" yaml:"device"`
	InputFormat string `json:"inputFormat" yaml:"inputFormat"`
	PixelFormat string `json:"pixelFormat" yaml:"pixelFormat"`
	FrameRate   string `json:"frameRate" yaml:"frameRate"`
	Size        string `json:"size" yaml:"size"`
}

type Config struct {
	OutputPath         string
	OutputExists       string
	AudioEnabled       bool
	AudioBackend       string
	AudioDevice        string
	AudioChannels      int
	AudioChannelOffset int
	AudioSampleFormat  string
	SampleRate         int
	AudioCodec         string
	AudioBitrate       string
	VideoSources       []VideoSource
	VideoCodec         string
	VideoPreset        string
	VideoCRF           int
	FFmpegPath         string
}

func DefaultConfig() Config {
	return Config{
		OutputExists:       "overwrite",
		AudioEnabled:       true,
		AudioBackend:       "alsa",
		AudioDevice:        "hw:XUSB",
		AudioChannels:      32,
		AudioChannelOffset: -1,
		AudioSampleFormat:  "s32",
		SampleRate:         48000,
		AudioCodec:         "flac",
		VideoCodec:         "libx264",
		VideoPreset:        "veryfast",
		VideoCRF:           23,
		FFmpegPath:         "ffmpeg",
	}
}

func (c Config) Validate() error {
	var errs []error

	if strings.TrimSpace(c.OutputPath) == "" {
		errs = append(errs, errors.New("output path is required"))
	}
	switch strings.TrimSpace(c.OutputExists) {
	case "fail", "overwrite", "append":
	case "":
		errs = append(errs, errors.New("output exists behavior is required"))
	default:
		errs = append(errs, fmt.Errorf("unsupported output exists behavior %q", c.OutputExists))
	}
	if !c.AudioEnabled {
		if len(c.VideoSources) == 0 {
			errs = append(errs, errors.New("audio or video source is required"))
		}
		if strings.TrimSpace(c.FFmpegPath) == "" {
			errs = append(errs, errors.New("ffmpeg path is required"))
		}
		return errors.Join(errs...)
	}
	if strings.TrimSpace(c.AudioDevice) == "" {
		errs = append(errs, errors.New("audio device is required"))
	}
	switch strings.TrimSpace(c.AudioBackend) {
	case "alsa", "pipewire":
	case "":
		errs = append(errs, errors.New("audio backend is required"))
	default:
		errs = append(errs, fmt.Errorf("unsupported audio backend %q", c.AudioBackend))
	}
	if c.AudioChannels <= 0 {
		errs = append(errs, fmt.Errorf("audio channels must be positive, got %d", c.AudioChannels))
	}
	if c.AudioChannelOffset < -1 {
		errs = append(errs, fmt.Errorf("audio channel offset must be -1 or greater, got %d", c.AudioChannelOffset))
	}
	if strings.TrimSpace(c.AudioSampleFormat) == "" {
		errs = append(errs, errors.New("audio sample format is required"))
	}
	if c.SampleRate <= 0 {
		errs = append(errs, fmt.Errorf("sample rate must be positive, got %d", c.SampleRate))
	}
	if strings.TrimSpace(c.AudioCodec) == "" {
		errs = append(errs, errors.New("audio codec is required"))
	}
	if strings.TrimSpace(c.VideoCodec) == "" && len(c.VideoSources) > 0 {
		errs = append(errs, errors.New("video codec is required when video sources are configured"))
	}
	if c.VideoCRF < 0 || c.VideoCRF > 51 {
		errs = append(errs, fmt.Errorf("video CRF must be between 0 and 51, got %d", c.VideoCRF))
	}
	if strings.TrimSpace(c.FFmpegPath) == "" {
		errs = append(errs, errors.New("ffmpeg path is required"))
	}

	for i, source := range c.VideoSources {
		if strings.TrimSpace(source.Device) == "" {
			errs = append(errs, fmt.Errorf("video source %d device is required", i))
		}
	}

	return errors.Join(errs...)
}
