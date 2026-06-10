package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"
	echoSwagger "github.com/swaggo/echo-swagger"
	"gopkg.in/yaml.v3"

	"xusb-recorder/lib/recorder"
)

type apiServer struct {
	mu      sync.Mutex
	config  recorder.Config
	path    string
	running bool
	cancel  context.CancelFunc
	done    chan error
	lastErr string
	started time.Time
	stderr  ringBuffer
	stdout  ringBuffer
}

type apiError struct {
	Error string `json:"error"`
}

type recordStatus struct {
	Running   bool      `json:"running"`
	StartedAt time.Time `json:"started_at,omitempty"`
	LastError string    `json:"last_error,omitempty"`
	Output    string    `json:"output,omitempty"`
	FFmpeg    []string  `json:"ffmpeg,omitempty"`
	Stderr    string    `json:"stderr,omitempty"`
	Stdout    string    `json:"stdout,omitempty"`
}

type devicesResponse struct {
	Audio []audioDevice `json:"audio"`
	Video []videoDevice `json:"video"`
}

type audioDevice struct {
	Kind         string   `json:"kind"`
	Name         string   `json:"name"`
	Device       string   `json:"device,omitempty"`
	Description  string   `json:"description,omitempty"`
	Channels     int      `json:"channels,omitempty"`
	SampleRate   int      `json:"sample_rate,omitempty"`
	SampleFormat string   `json:"sample_format,omitempty"`
	Hints        []string `json:"hints,omitempty"`
}

type recordAudioResponse struct {
	Enabled      bool   `json:"enabled"`
	Backend      string `json:"backend"`
	Device       string `json:"device"`
	Channels     int    `json:"channels"`
	SampleRate   int    `json:"sample_rate"`
	SampleFormat string `json:"sample_format"`
}

type setRecordAudioRequest struct {
	Backend      string `json:"backend"`
	Device       string `json:"device"`
	Channels     int    `json:"channels"`
	SampleRate   int    `json:"sample_rate"`
	SampleFormat string `json:"sample_format"`
}

type apiPersistedConfig struct {
	AudioEnabled      bool                   `yaml:"audio_enabled"`
	AudioBackend      string                 `yaml:"audio_backend"`
	AudioDevice       string                 `yaml:"audio_device"`
	AudioChannels     int                    `yaml:"audio_channels"`
	AudioSampleFormat string                 `yaml:"audio_sample_format"`
	SampleRate        int                    `yaml:"sample_rate"`
	VideoSources      []recorder.VideoSource `yaml:"video_sources"`
}

type videoDevice struct {
	Path  string   `json:"path"`
	Modes []string `json:"modes,omitempty"`
	Raw   string   `json:"raw,omitempty"`
}

type startRequest struct {
	OutputPath         string `json:"output_path"`
	OutputExists       string `json:"output_exists"`
	AudioBackend       string `json:"audio_backend"`
	AudioDevice        string `json:"audio_device"`
	AudioChannels      int    `json:"audio_channels"`
	AudioChannelOffset int    `json:"audio_channel_offset"`
	AudioSampleFormat  string `json:"audio_sample_format"`
	SampleRate         int    `json:"sample_rate"`
	AudioCodec         string `json:"audio_codec"`
	AudioBitrate       string `json:"audio_bitrate"`
	VideoCodec         string `json:"video_codec"`
	VideoPreset        string `json:"video_preset"`
	VideoCRF           int    `json:"video_crf"`
	FFmpegPath         string `json:"ffmpeg_path"`
}

type audioStreamRequest struct {
	Channels string `query:"channels"`
}

type videoStreamRequest struct {
	Device      string `query:"device"`
	Index       int    `query:"index"`
	InputFormat string `query:"input_format"`
	PixelFormat string `query:"pixel_format"`
	FrameRate   string `query:"frame_rate"`
	Size        string `query:"size"`
}

func runAPI(addr string, config recorder.Config) error {
	config.OutputPath = ""
	config.AudioEnabled = false
	config.VideoSources = nil
	configPath := apiConfigPath()
	config = loadAPIConfig(config, configPath)
	server := &apiServer{config: config, path: configPath}
	e := echo.New()
	e.HideBanner = true
	e.Use(middleware.Logger())
	e.Use(middleware.Recover())

	e.GET("/", serveAPIUI)
	e.GET("/ui", serveAPIUI)
	e.GET("/api/devices", server.getDevices)
	e.GET("/api/record/audio", server.getRecordAudio)
	e.POST("/api/record/audio", server.setRecordAudio)
	e.DELETE("/api/record/audio", server.removeRecordAudio)
	e.GET("/api/record/devices", server.getRecordDevices)
	e.POST("/api/record/devices", server.addRecordDevice)
	e.DELETE("/api/record/devices", server.removeRecordDevice)
	e.POST("/api/record/start", server.startRecord)
	e.POST("/api/record/stop", server.stopRecord)
	e.GET("/api/record/status", server.getRecordStatus)
	e.GET("/api/stream/audio", server.streamAudio)
	e.GET("/api/stream/video", server.streamVideo)
	e.GET("/swagger/doc.json", func(c echo.Context) error { return c.JSONBlob(http.StatusOK, []byte(openAPIDocument)) })
	e.GET("/swagger/*", echoSwagger.WrapHandler)

	return e.Start(addr)
}

func serveAPIUI(c echo.Context) error {
	return c.HTML(http.StatusOK, apiUIHTML)
}

func (s *apiServer) getDevices(c echo.Context) error {
	return c.JSON(http.StatusOK, devicesResponse{Audio: nonNilAudioDevices(listAPIAudioDevices()), Video: nonNilVideoDevices(listAPIVideoDevices())})
}

func (s *apiServer) getRecordAudio(c echo.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return c.JSON(http.StatusOK, recordAudioFromConfig(s.config))
}

func (s *apiServer) setRecordAudio(c echo.Context) error {
	var req setRecordAudioRequest
	if err := c.Bind(&req); err != nil {
		return jsonError(c, http.StatusBadRequest, err)
	}
	if req.Backend == "" {
		return jsonError(c, http.StatusBadRequest, errors.New("backend is required"))
	}
	if req.Device == "" {
		return jsonError(c, http.StatusBadRequest, errors.New("device is required"))
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return jsonError(c, http.StatusConflict, errors.New("recording is running"))
	}
	oldConfig := s.config
	s.config.AudioEnabled = true
	s.config.AudioBackend = req.Backend
	s.config.AudioDevice = req.Device
	if req.Channels > 0 {
		s.config.AudioChannels = req.Channels
	}
	if req.SampleRate > 0 {
		s.config.SampleRate = req.SampleRate
	}
	if req.SampleFormat != "" {
		s.config.AudioSampleFormat = req.SampleFormat
	}
	if err := validateRecordSetupConfig(s.config); err != nil {
		s.config = oldConfig
		return jsonError(c, http.StatusBadRequest, err)
	}
	if err := s.saveLocked(); err != nil {
		s.config = oldConfig
		return jsonError(c, http.StatusInternalServerError, err)
	}
	return c.JSON(http.StatusOK, recordAudioFromConfig(s.config))
}

func (s *apiServer) removeRecordAudio(c echo.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return jsonError(c, http.StatusConflict, errors.New("recording is running"))
	}
	s.config.AudioEnabled = false
	if err := validateRecordSetupConfig(s.config); err != nil {
		s.config.AudioEnabled = true
		return jsonError(c, http.StatusBadRequest, err)
	}
	if err := s.saveLocked(); err != nil {
		s.config.AudioEnabled = true
		return jsonError(c, http.StatusInternalServerError, err)
	}
	return c.JSON(http.StatusOK, recordAudioFromConfig(s.config))
}

func (s *apiServer) getRecordDevices(c echo.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return c.JSON(http.StatusOK, nonNilVideoSources(s.config.VideoSources))
}

func (s *apiServer) addRecordDevice(c echo.Context) error {
	var source recorder.VideoSource
	if err := c.Bind(&source); err != nil {
		return jsonError(c, http.StatusBadRequest, err)
	}
	if strings.TrimSpace(source.Device) == "" {
		return jsonError(c, http.StatusBadRequest, errors.New("device is required"))
	}
	if source.InputFormat == "" {
		source.InputFormat = "v4l2"
	}
	source = normalizeVideoSourceFormat(source)
	source = withDefaultVideoMode(source)
	source = normalizeVideoSourceFormat(source)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return jsonError(c, http.StatusConflict, errors.New("recording is running"))
	}
	for i, existing := range s.config.VideoSources {
		if existing.Device == source.Device {
			s.config.VideoSources[i] = source
			if err := s.saveLocked(); err != nil {
				return jsonError(c, http.StatusInternalServerError, err)
			}
			return c.JSON(http.StatusOK, nonNilVideoSources(s.config.VideoSources))
		}
	}
	s.config.VideoSources = append(s.config.VideoSources, source)
	if err := s.saveLocked(); err != nil {
		return jsonError(c, http.StatusInternalServerError, err)
	}
	return c.JSON(http.StatusCreated, nonNilVideoSources(s.config.VideoSources))
}

func (s *apiServer) removeRecordDevice(c echo.Context) error {
	device := strings.TrimSpace(c.QueryParam("device"))
	if device == "" {
		return jsonError(c, http.StatusBadRequest, errors.New("device query parameter is required"))
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return jsonError(c, http.StatusConflict, errors.New("recording is running"))
	}
	for i, source := range s.config.VideoSources {
		if source.Device == device {
			s.config.VideoSources = append(s.config.VideoSources[:i], s.config.VideoSources[i+1:]...)
			if err := s.saveLocked(); err != nil {
				return jsonError(c, http.StatusInternalServerError, err)
			}
			return c.JSON(http.StatusOK, nonNilVideoSources(s.config.VideoSources))
		}
	}
	return jsonError(c, http.StatusNotFound, fmt.Errorf("device %q is not configured", device))
}

func (s *apiServer) startRecord(c echo.Context) error {
	var req startRequest
	if c.Request().Body != nil {
		if err := c.Bind(&req); err != nil && !errors.Is(err, io.EOF) {
			return jsonError(c, http.StatusBadRequest, err)
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return jsonError(c, http.StatusConflict, errors.New("recording is already running"))
	}
	config := applyStartRequest(s.config, req)
	config.VideoSources = normalizeVideoSources(nonNilVideoSources(config.VideoSources))
	rec, err := recorder.New(config)
	if err != nil {
		return jsonError(c, http.StatusBadRequest, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	s.config = config
	if err := s.saveLocked(); err != nil {
		return jsonError(c, http.StatusInternalServerError, err)
	}
	s.cancel = cancel
	s.done = make(chan error, 1)
	s.running = true
	s.started = time.Now()
	s.lastErr = ""
	s.stderr.Reset()
	s.stdout.Reset()

	go func() {
		err := rec.Run(ctx, &s.stdout, &s.stderr)
		s.mu.Lock()
		defer s.mu.Unlock()
		s.running = false
		if err != nil && !errors.Is(err, context.Canceled) {
			s.lastErr = err.Error()
		}
		s.done <- err
	}()

	return c.JSON(http.StatusAccepted, s.statusLocked())
}

func (s *apiServer) stopRecord(c echo.Context) error {
	s.mu.Lock()
	if !s.running {
		status := s.statusLocked()
		s.mu.Unlock()
		return c.JSON(http.StatusOK, status)
	}
	cancel := s.cancel
	done := s.done
	s.mu.Unlock()

	cancel()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		return jsonError(c, http.StatusGatewayTimeout, errors.New("recording did not stop in time"))
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	return c.JSON(http.StatusOK, s.statusLocked())
}

func (s *apiServer) getRecordStatus(c echo.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return c.JSON(http.StatusOK, s.statusLocked())
}

func (s *apiServer) streamAudio(c echo.Context) error {
	var req audioStreamRequest
	if err := c.Bind(&req); err != nil {
		return jsonError(c, http.StatusBadRequest, err)
	}

	s.mu.Lock()
	config := s.config
	s.mu.Unlock()
	channels, err := parseSelectedChannels(req.Channels, config.AudioChannels)
	if err != nil {
		return jsonError(c, http.StatusBadRequest, err)
	}
	name, captureArgs, ok := recorder.CaptureCommand(config)
	if !ok {
		return jsonError(c, http.StatusBadRequest, fmt.Errorf("unsupported audio backend %q", config.AudioBackend))
	}

	capture := exec.CommandContext(c.Request().Context(), name, captureArgs...)
	ffmpeg := exec.CommandContext(c.Request().Context(), config.FFmpegPath, audioStreamFFmpegArgs(config, channels)...)
	return pipeCommands(c, capture, ffmpeg, "audio/wav")
}

func (s *apiServer) streamVideo(c echo.Context) error {
	var req videoStreamRequest
	if err := c.Bind(&req); err != nil {
		return jsonError(c, http.StatusBadRequest, err)
	}

	s.mu.Lock()
	sources := append([]recorder.VideoSource(nil), s.config.VideoSources...)
	ffmpegPath := s.config.FFmpegPath
	s.mu.Unlock()
	source, err := selectedVideoSource(sources, req)
	if err != nil {
		return jsonError(c, http.StatusBadRequest, err)
	}

	cmd := exec.CommandContext(c.Request().Context(), ffmpegPath, videoStreamFFmpegArgs(source)...)
	cmd.Stderr = os.Stderr
	c.Response().Header().Set(echo.HeaderContentType, "video/mp4")
	c.Response().WriteHeader(http.StatusOK)
	cmd.Stdout = c.Response()
	return cmd.Run()
}

func (s *apiServer) statusLocked() recordStatus {
	status := recordStatus{
		Running:   s.running,
		StartedAt: s.started,
		LastError: s.lastErr,
		Output:    s.config.OutputPath,
		FFmpeg:    recorder.BuildFFmpegArgs(s.config),
		Stderr:    s.stderr.String(),
		Stdout:    s.stdout.String(),
	}
	if !s.running {
		status.StartedAt = time.Time{}
	}
	return status
}

func applyStartRequest(config recorder.Config, req startRequest) recorder.Config {
	if req.OutputPath != "" {
		config.OutputPath = req.OutputPath
	}
	if req.OutputExists != "" {
		config.OutputExists = req.OutputExists
	}
	if req.AudioBackend != "" {
		config.AudioBackend = req.AudioBackend
	}
	if req.AudioDevice != "" {
		config.AudioDevice = req.AudioDevice
	}
	if req.AudioChannels > 0 {
		config.AudioChannels = req.AudioChannels
	}
	if req.AudioChannelOffset >= 0 {
		config.AudioChannelOffset = req.AudioChannelOffset
	}
	if req.AudioSampleFormat != "" {
		config.AudioSampleFormat = req.AudioSampleFormat
	}
	if req.SampleRate > 0 {
		config.SampleRate = req.SampleRate
	}
	if req.AudioCodec != "" {
		config.AudioCodec = req.AudioCodec
	}
	if req.AudioBitrate != "" {
		config.AudioBitrate = req.AudioBitrate
	}
	if req.VideoCodec != "" {
		config.VideoCodec = req.VideoCodec
	}
	if req.VideoPreset != "" {
		config.VideoPreset = req.VideoPreset
	}
	if req.VideoCRF > 0 {
		config.VideoCRF = req.VideoCRF
	}
	if req.FFmpegPath != "" {
		config.FFmpegPath = req.FFmpegPath
	}
	return config
}

func listAPIAudioDevices() []audioDevice {
	devices := make([]audioDevice, 0)
	devices = append(devices, listALSAAudioDevices()...)
	if len(devices) == 0 {
		devices = append(devices, defaultALSAAudioDevice())
	}
	if output, ok := silentCommandOutput("pactl", "list", "sources"); ok {
		for _, source := range parsePulseSources(output) {
			devices = append(devices, audioDevice{Kind: "pipewire", Name: source.Name, Device: source.Name, Description: source.Description, Channels: source.Channels, SampleRate: source.SampleRate})
		}
	}
	return devices
}

func listALSAAudioDevices() []audioDevice {
	devices := make([]audioDevice, 0)
	if output, ok := silentCommandOutput("arecord", "-l"); ok {
		devices = append(devices, parseARecordListDevices(output)...)
	}
	if output, ok := silentCommandOutput("arecord", "-L"); ok {
		devices = append(devices, parseARecordPCMDevices(output)...)
	}
	return withDefaultAudioParams(uniqueAudioDevices(devices))
}

func parseARecordListDevices(output string) []audioDevice {
	devices := make([]audioDevice, 0)
	cardRE := regexp.MustCompile(`card (\d+): ([^,\[]+)`)
	deviceRE := regexp.MustCompile(`device (\d+): ([^,\[]+)`)
	for _, line := range strings.Split(output, "\n") {
		cardMatches := cardRE.FindStringSubmatch(line)
		deviceMatches := deviceRE.FindStringSubmatch(line)
		if len(cardMatches) == 0 || len(deviceMatches) == 0 {
			continue
		}
		device := fmt.Sprintf("hw:%s,%s", cardMatches[1], deviceMatches[1])
		description := strings.TrimSpace(cardMatches[2] + " " + deviceMatches[2])
		devices = append(devices, audioDevice{Kind: "alsa", Name: device, Device: device, Description: description, Hints: []string{"--audio-device " + device}})
	}
	return devices
}

func parseARecordPCMDevices(output string) []audioDevice {
	devices := make([]audioDevice, 0)
	var current string
	for _, line := range strings.Split(output, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") {
			current = strings.TrimSpace(line)
			continue
		}
		if current == "" || strings.HasPrefix(current, "null") || strings.HasPrefix(current, "sysdefault") {
			continue
		}
		description := strings.TrimSpace(line)
		devices = append(devices, audioDevice{Kind: "alsa", Name: current, Device: current, Description: description, Hints: []string{"--audio-device " + current}})
		current = ""
	}
	return devices
}

func defaultALSAAudioDevice() audioDevice {
	defaults := recorder.DefaultConfig()
	return audioDevice{
		Kind:         "alsa",
		Name:         defaults.AudioDevice,
		Device:       defaults.AudioDevice,
		Description:  "default configured ALSA input",
		Channels:     defaults.AudioChannels,
		SampleRate:   defaults.SampleRate,
		SampleFormat: defaults.AudioSampleFormat,
		Hints:        []string{"--audio-device " + defaults.AudioDevice},
	}
}

func uniqueAudioDevices(devices []audioDevice) []audioDevice {
	seen := make(map[string]bool, len(devices))
	unique := make([]audioDevice, 0, len(devices))
	for _, device := range devices {
		key := device.Kind + "|" + device.Device
		if device.Device == "" || seen[key] {
			continue
		}
		seen[key] = true
		unique = append(unique, device)
	}
	return unique
}

func nonNilAudioDevices(devices []audioDevice) []audioDevice {
	if devices == nil {
		return []audioDevice{}
	}
	for i := range devices {
		if devices[i].Hints == nil {
			devices[i].Hints = []string{}
		}
	}
	return devices
}

func nonNilVideoDevices(devices []videoDevice) []videoDevice {
	if devices == nil {
		return []videoDevice{}
	}
	for i := range devices {
		if devices[i].Modes == nil {
			devices[i].Modes = []string{}
		}
	}
	return devices
}

func nonNilVideoSources(sources []recorder.VideoSource) []recorder.VideoSource {
	if sources == nil {
		return []recorder.VideoSource{}
	}
	return sources
}

func withDefaultAudioParams(devices []audioDevice) []audioDevice {
	for i := range devices {
		devices[i] = withDefaultAudioParam(devices[i])
	}
	return devices
}

func withDefaultAudioParam(device audioDevice) audioDevice {
	defaults := recorder.DefaultConfig()
	if device.SampleFormat == "" {
		device.SampleFormat = defaults.AudioSampleFormat
	}
	if device.Channels == 0 {
		device.Channels = defaults.AudioChannels
	}
	if device.SampleRate == 0 {
		device.SampleRate = defaults.SampleRate
	}
	return device
}

func preferredInt(values []int, preferred int) int {
	if len(values) == 0 {
		return preferred
	}
	for _, value := range values {
		if value == preferred {
			return value
		}
	}
	return values[len(values)-1]
}

func recordAudioFromConfig(config recorder.Config) recordAudioResponse {
	return recordAudioResponse{Enabled: config.AudioEnabled, Backend: config.AudioBackend, Device: config.AudioDevice, Channels: config.AudioChannels, SampleRate: config.SampleRate, SampleFormat: config.AudioSampleFormat}
}

func validateRecordSetupConfig(config recorder.Config) error {
	config.OutputPath = "record-setup-placeholder.mkv"
	return config.Validate()
}

func apiConfigPath() string {
	if path := strings.TrimSpace(os.Getenv("XUSB_RECORDER_CONFIG")); path != "" {
		return path
	}
	return "xusb-recorder.yaml"
}

func loadAPIConfig(config recorder.Config, path string) recorder.Config {
	data, err := os.ReadFile(path)
	if err != nil {
		return config
	}
	var persisted apiPersistedConfig
	if err := yaml.Unmarshal(data, &persisted); err != nil {
		return config
	}
	config.AudioEnabled = persisted.AudioEnabled
	if persisted.AudioBackend != "" {
		config.AudioBackend = persisted.AudioBackend
	}
	if persisted.AudioDevice != "" {
		config.AudioDevice = persisted.AudioDevice
	}
	if persisted.AudioChannels > 0 {
		config.AudioChannels = persisted.AudioChannels
	}
	if persisted.AudioSampleFormat != "" {
		config.AudioSampleFormat = persisted.AudioSampleFormat
	}
	if persisted.SampleRate > 0 {
		config.SampleRate = persisted.SampleRate
	}
	config.VideoSources = normalizeVideoSources(nonNilVideoSources(persisted.VideoSources))
	return config
}

func (s *apiServer) saveLocked() error {
	persisted := apiPersistedConfig{
		AudioEnabled:      s.config.AudioEnabled,
		AudioBackend:      s.config.AudioBackend,
		AudioDevice:       s.config.AudioDevice,
		AudioChannels:     s.config.AudioChannels,
		AudioSampleFormat: s.config.AudioSampleFormat,
		SampleRate:        s.config.SampleRate,
		VideoSources:      normalizeVideoSources(nonNilVideoSources(s.config.VideoSources)),
	}
	data, err := yaml.Marshal(persisted)
	if err != nil {
		return err
	}
	if dir := filepath.Dir(s.path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	return os.WriteFile(s.path, data, 0o644)
}

func normalizeVideoSources(sources []recorder.VideoSource) []recorder.VideoSource {
	for i := range sources {
		sources[i] = normalizeVideoSourceFormat(sources[i])
	}
	return sources
}

func listAPIVideoDevices() []videoDevice {
	paths := videoDevicePaths()
	devices := make([]videoDevice, 0, len(paths))
	for _, path := range paths {
		deviceName := videoDeviceName(path)
		device := videoDevice{Path: path}
		if output, ok := silentCommandOutput("v4l2-ctl", "--device", path, "--list-formats-ext"); ok {
			device.Raw = output
			device.Modes = videoArgHints(path, output)
		}
		device.Modes = appendUSBVideoBGR3Hint(path, deviceName, device.Modes)
		devices = append(devices, device)
	}
	return devices
}

func videoDevicePaths() []string {
	var paths []string
	if output, ok := silentCommandOutput("v4l2-ctl", "--list-devices"); ok {
		paths = append(paths, parseVideoDevicePaths(output)...)
	}
	globbed, err := filepath.Glob("/dev/video*")
	if err == nil {
		for _, path := range globbed {
			if isDevice(path) {
				paths = append(paths, path)
			}
		}
	}
	paths = uniqueStrings(paths)
	sort.Strings(paths)
	return paths
}

func parseVideoDevicePaths(output string) []string {
	var paths []string
	for _, line := range strings.Split(output, "\n") {
		path := strings.TrimSpace(line)
		if strings.HasPrefix(path, "/dev/video") {
			paths = append(paths, path)
		}
	}
	return paths
}

func appendUSBVideoBGR3Hint(path, deviceName string, hints []string) []string {
	if !isUSBVideoName(deviceName) {
		return hints
	}
	for _, hint := range hints {
		if strings.Contains(hint, "pixel_format=bgr3") {
			return hints
		}
	}
	return append(hints, fmt.Sprintf("--video %s,pixel_format=bgr3", shellQuote(path)))
}

func silentCommandOutput(name string, args ...string) (string, bool) {
	path, err := exec.LookPath(name)
	if err != nil {
		return "", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer cancel()
	output, err := exec.CommandContext(ctx, path, args...).CombinedOutput()
	return string(output), err == nil
}

func parseSelectedChannels(value string, total int) ([]int, error) {
	if strings.TrimSpace(value) == "" {
		return []int{0}, nil
	}
	parts := strings.Split(value, ",")
	channels := make([]int, 0, len(parts))
	for _, part := range parts {
		channel, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil || channel < 1 || channel > total {
			return nil, fmt.Errorf("channels must be 1-%d", total)
		}
		channels = append(channels, channel-1)
	}
	return channels, nil
}

func audioStreamFFmpegArgs(config recorder.Config, channels []int) []string {
	filterParts := make([]string, 0, len(channels))
	for i, channel := range channels {
		filterParts = append(filterParts, fmt.Sprintf("c%d=c%d", i, channel))
	}
	return []string{
		"-hide_banner", "-loglevel", "error",
		"-f", rawFFmpegSampleFormat(config.AudioSampleFormat),
		"-ar", strconv.Itoa(config.SampleRate),
		"-ac", strconv.Itoa(config.AudioChannels),
		"-i", "pipe:0",
		"-filter:a", fmt.Sprintf("pan=%dc|%s", len(channels), strings.Join(filterParts, "|")),
		"-f", "wav",
		"pipe:1",
	}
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

func selectedVideoSource(sources []recorder.VideoSource, req videoStreamRequest) (recorder.VideoSource, error) {
	if req.Device != "" {
		for _, source := range sources {
			if source.Device == req.Device {
				return source, nil
			}
		}
		source := recorder.VideoSource{
			Device:      req.Device,
			InputFormat: req.InputFormat,
			PixelFormat: req.PixelFormat,
			FrameRate:   req.FrameRate,
			Size:        req.Size,
		}
		if source.InputFormat == "" {
			source.InputFormat = "v4l2"
		}
		source = normalizeVideoSourceFormat(source)
		return withDefaultVideoMode(source), nil
	}
	if req.Index < 0 || req.Index >= len(sources) {
		return recorder.VideoSource{}, fmt.Errorf("index must be between 0 and %d", len(sources)-1)
	}
	return sources[req.Index], nil
}

func videoStreamFFmpegArgs(source recorder.VideoSource) []string {
	source = normalizeVideoSourceFormat(source)
	args := []string{"-hide_banner", "-loglevel", "error"}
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
	return append(args,
		"-i", source.Device,
		"-an", "-c:v", "libx264", "-preset", "veryfast", "-tune", "zerolatency",
		"-f", "mp4", "-movflags", "frag_keyframe+empty_moov+default_base_moof", "pipe:1",
	)
}

func ffmpegVideoPixelFormat(format string) string {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "bgr3":
		return "bgr24"
	default:
		return format
	}
}

func normalizeVideoSourceFormat(source recorder.VideoSource) recorder.VideoSource {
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

func pipeCommands(c echo.Context, capture, ffmpeg *exec.Cmd, contentType string) error {
	capture.Stderr = os.Stderr
	ffmpeg.Stderr = os.Stderr
	pipe, err := capture.StdoutPipe()
	if err != nil {
		return err
	}
	ffmpeg.Stdin = pipe
	ffmpeg.Stdout = c.Response()
	c.Response().Header().Set(echo.HeaderContentType, contentType)
	c.Response().WriteHeader(http.StatusOK)
	if err := capture.Start(); err != nil {
		return err
	}
	if err := ffmpeg.Start(); err != nil {
		_ = capture.Process.Kill()
		return err
	}
	err = ffmpeg.Wait()
	_ = capture.Process.Kill()
	_ = capture.Wait()
	return err
}

func jsonError(c echo.Context, status int, err error) error {
	return c.JSON(status, apiError{Error: err.Error()})
}

type ringBuffer struct {
	mu   sync.Mutex
	data []byte
}

func (b *ringBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.data = append(b.data, p...)
	if len(b.data) > 8192 {
		b.data = b.data[len(b.data)-8192:]
	}
	return len(p), nil
}

func (b *ringBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.data)
}

func (b *ringBuffer) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.data = nil
}

const openAPIDocument = `{
  "openapi": "3.0.3",
  "info": {"title": "xusb-recorder API", "version": "1.0.0"},
  "paths": {
    "/": {"get": {"summary": "Open simple API test UI", "responses": {"200": {"description": "HTML UI"}}}},
    "/ui": {"get": {"summary": "Open simple API test UI", "responses": {"200": {"description": "HTML UI"}}}},
    "/api/devices": {"get": {"summary": "Get available audio and video devices", "responses": {"200": {"description": "Device list"}}}},
    "/api/record/audio": {
      "get": {"summary": "Get audio source selected for recording", "responses": {"200": {"description": "Recording audio config"}}},
      "post": {"summary": "Add sound input to record", "requestBody": {"required": true, "content": {"application/json": {"schema": {"$ref": "#/components/schemas/RecordAudio"}}}}, "responses": {"200": {"description": "Recording audio config"}}},
      "delete": {"summary": "Remove sound input from record", "responses": {"200": {"description": "Recording audio config"}}}
    },
    "/api/record/devices": {
      "get": {"summary": "List devices added to record", "responses": {"200": {"description": "Configured video devices"}}},
      "post": {"summary": "Add or replace a video device to record", "requestBody": {"required": true, "content": {"application/json": {"schema": {"$ref": "#/components/schemas/VideoSource"}}}}, "responses": {"201": {"description": "Device added"}, "200": {"description": "Device replaced"}}},
      "delete": {"summary": "Remove a video device from records", "parameters": [{"name": "device", "in": "query", "required": true, "schema": {"type": "string"}}], "responses": {"200": {"description": "Device removed"}}}
    },
    "/api/record/start": {"post": {"summary": "Start record", "requestBody": {"content": {"application/json": {"schema": {"$ref": "#/components/schemas/StartRequest"}}}}, "responses": {"202": {"description": "Recording started"}}}},
    "/api/record/stop": {"post": {"summary": "Stop record", "responses": {"200": {"description": "Recording stopped"}}}},
    "/api/record/status": {"get": {"summary": "Get recording status", "responses": {"200": {"description": "Recording status"}}}},
    "/api/stream/audio": {"get": {"summary": "Get sound from selected channels as WAV stream", "parameters": [{"name": "channels", "in": "query", "schema": {"type": "string", "example": "1,2"}}], "responses": {"200": {"description": "WAV stream", "content": {"audio/wav": {}}}}}},
    "/api/stream/video": {"get": {"summary": "Get video from selected camera as fragmented MP4 stream", "parameters": [{"name": "device", "in": "query", "schema": {"type": "string"}}, {"name": "index", "in": "query", "schema": {"type": "integer", "default": 0}}], "responses": {"200": {"description": "MP4 stream", "content": {"video/mp4": {}}}}}}
  },
  "components": {"schemas": {
    "VideoSource": {"type": "object", "required": ["device"], "properties": {"device": {"type": "string", "example": "/dev/video0"}, "inputFormat": {"type": "string", "example": "v4l2"}, "pixelFormat": {"type": "string", "example": "bgr3"}, "frameRate": {"type": "string", "example": "30"}, "size": {"type": "string", "example": "1920x1080"}}},
    "RecordAudio": {"type": "object", "required": ["backend", "device"], "properties": {"backend": {"type": "string", "enum": ["alsa", "pipewire"]}, "device": {"type": "string", "example": "hw:2,0"}, "channels": {"type": "integer", "example": 32}, "sample_rate": {"type": "integer", "example": 48000}, "sample_format": {"type": "string", "example": "s32"}}},
    "StartRequest": {"type": "object", "properties": {"output_path": {"type": "string", "example": "session.mkv"}, "output_exists": {"type": "string", "enum": ["fail", "overwrite", "append"]}, "audio_backend": {"type": "string", "enum": ["alsa", "pipewire"]}, "audio_device": {"type": "string"}, "audio_channels": {"type": "integer"}, "audio_sample_format": {"type": "string"}, "sample_rate": {"type": "integer"}, "audio_codec": {"type": "string"}, "video_codec": {"type": "string"}, "video_preset": {"type": "string"}, "video_crf": {"type": "integer"}, "ffmpeg_path": {"type": "string"}}}
  }}
}`

const apiUIHTML = `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>xusb-recorder API Test UI</title>
  <style>
    :root { color-scheme: dark; font-family: Inter, ui-sans-serif, system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif; background: #111827; color: #e5e7eb; }
    body { margin: 0; padding: 24px; }
    main { max-width: 1180px; margin: 0 auto; display: grid; gap: 18px; }
    h1 { margin: 0; font-size: clamp(28px, 5vw, 44px); letter-spacing: -0.04em; }
    h2 { margin: 0 0 12px; font-size: 18px; }
    .top { display: flex; align-items: end; justify-content: space-between; gap: 16px; flex-wrap: wrap; }
    .grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 18px; }
    .card { background: linear-gradient(145deg, #172033, #0f172a); border: 1px solid #25324a; border-radius: 18px; padding: 18px; box-shadow: 0 20px 60px rgb(0 0 0 / 0.25); }
    .wide { grid-column: 1 / -1; }
    button, input, select { border: 1px solid #334155; background: #0b1220; color: #e5e7eb; border-radius: 10px; padding: 10px 12px; font: inherit; }
    button { cursor: pointer; background: #2563eb; border-color: #3b82f6; font-weight: 700; }
    button.secondary { background: #1f2937; border-color: #374151; }
    button.danger { background: #be123c; border-color: #e11d48; }
    button:disabled { opacity: 0.55; cursor: not-allowed; }
    label { display: grid; gap: 6px; font-size: 13px; color: #b6c1d5; }
    .form { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 12px; align-items: end; }
    .row { display: flex; gap: 10px; flex-wrap: wrap; align-items: center; }
    pre { overflow: auto; max-height: 260px; background: #050816; border: 1px solid #1e293b; border-radius: 12px; padding: 12px; color: #cbd5e1; }
    table { width: 100%; max-width: 100%; border-collapse: collapse; table-layout: fixed; }
    th, td { border-bottom: 1px solid #25324a; padding: 7px 5px; text-align: left; vertical-align: top; overflow-wrap: anywhere; word-break: break-word; }
    th { color: #93c5fd; font-size: 12px; text-transform: uppercase; letter-spacing: 0.06em; }
    td.actions, th.actions { width: 150px; }
    .table-wrap { max-width: 100%; overflow-x: auto; }
    .pill { display: inline-flex; align-items: center; border-radius: 999px; padding: 4px 9px; background: #064e3b; color: #a7f3d0; font-size: 12px; }
    .pill.blue { background: #1e3a8a; color: #bfdbfe; }
    .device-card { border: 1px solid #25324a; background: #0b1220; border-radius: 14px; padding: 12px; margin-top: 12px; }
    .device-title { display: flex; align-items: center; justify-content: space-between; gap: 10px; margin-bottom: 10px; flex-wrap: wrap; }
    .mode-list { display: grid; gap: 8px; }
    .mode { display: grid; grid-template-columns: 1fr auto; gap: 10px; align-items: center; border: 1px solid #1e293b; border-radius: 12px; padding: 10px; background: #07101f; }
    .mode small { color: #94a3b8; display: block; margin-top: 4px; }
    .notice { margin-top: 10px; padding: 10px 12px; border: 1px solid #334155; border-radius: 12px; background: #0b1220; color: #bfdbfe; }
    .muted { color: #94a3b8; }
    audio, video { width: 100%; border-radius: 12px; background: #020617; }
    video { min-height: 260px; }
    @media (max-width: 760px) { body { padding: 14px; } .grid, .form { grid-template-columns: 1fr; } td.actions, th.actions { width: 110px; } button { padding: 8px 9px; } }
  </style>
</head>
<body>
<main>
  <section class="top">
    <div>
      <h1>xusb-recorder API Test UI</h1>
      <p class="muted">Use this page to test device discovery, configured record cameras, recording control, and streams.</p>
    </div>
    <div class="row">
      <a class="muted" href="/swagger/index.html">Swagger</a>
      <button onclick="refreshAll()">Refresh</button>
    </div>
  </section>

  <section class="grid">
    <div class="card">
      <h2>Available Devices</h2>
      <div class="row"><button onclick="loadDevices()">Load Devices</button></div>
      <div id="devicesOut" class="muted">No devices loaded.</div>
    </div>

    <div class="card">
      <h2>Configured Sound Input</h2>
      <div class="row"><button onclick="loadRecordAudio()">Load Configured</button></div>
      <div id="recordAudioOut" class="muted">No configured sound input loaded.</div>
    </div>

    <div class="card">
      <h2>Configured Cameras</h2>
      <div class="row"><button onclick="loadRecordDevices()">Load Configured</button></div>
      <div id="recordDevicesOut" class="muted">No configured cameras loaded.</div>
    </div>

    <div class="card wide">
      <h2>Add Sound Input To Record</h2>
      <div class="form">
        <label>Backend
          <select id="audioBackend"><option>alsa</option><option>pipewire</option></select>
        </label>
        <label>Device <input id="audioDevice" placeholder="pick a sound input below or type hw:2,0"></label>
        <label>Channels <input id="recordAudioChannels" value="32"></label>
        <label>Sample Rate <input id="recordSampleRate" value="48000"></label>
        <label>Sample Format <input id="recordSampleFormat" value="s32"></label>
        <div class="row">
          <button onclick="addSoundInputFromForm()">Add / Replace</button>
          <button class="danger" onclick="removeSoundInput()">Remove</button>
        </div>
      </div>
    </div>

    <div class="card wide">
      <h2>Add Camera To Record</h2>
      <div class="form">
        <label>Device <input id="videoDevice" placeholder="pick a camera below or type /dev/video2"></label>
        <label>Input Format <input id="inputFormat" value="v4l2"></label>
        <label>Pixel Format <input id="pixelFormat" placeholder="auto, e.g. bgr3"></label>
        <label>Frame Rate <input id="frameRate" placeholder="auto, e.g. 30"></label>
        <label>Size <input id="videoSize" placeholder="auto, e.g. 1920x1080"></label>
        <div class="row">
          <button onclick="addCamera()">Add / Replace</button>
          <button class="danger" onclick="removeCamera()">Remove</button>
        </div>
      </div>
      <p class="muted">Leave pixel format, frame rate, and size empty to let the API auto-fill from V4L2 modes. USB video falls back to bgr3.</p>
    </div>

    <div class="card">
      <h2>Recording</h2>
      <div class="form">
        <label>Output Path <input id="outputPath" value="session.mkv"></label>
        <label>Output Exists
          <select id="outputExists"><option>overwrite</option><option>fail</option><option>append</option></select>
        </label>
        <div class="row">
          <button onclick="startRecord()">Start</button>
          <button class="danger" onclick="stopRecord()">Stop</button>
        </div>
      </div>
      <pre id="statusOut">No status loaded.</pre>
    </div>

    <div class="card">
      <h2>Audio Stream</h2>
      <div class="row">
        <label>Channels <input id="audioChannels" value="1,2"></label>
        <button onclick="playAudio()">Play Audio</button>
        <button class="secondary" onclick="stopAudio()">Stop</button>
      </div>
      <audio id="audioPreview" controls></audio>
    </div>

    <div class="card wide">
      <h2>Video Stream</h2>
      <div class="row">
        <label>Camera Index <input id="videoIndex" value="0"></label>
        <label>Device Override <input id="videoStreamDevice" placeholder="optional, e.g. /dev/video2"></label>
        <button onclick="playVideo()">Play Video</button>
        <button class="secondary" onclick="stopVideo()">Stop</button>
      </div>
      <video id="videoPreview" controls autoplay muted playsinline></video>
    </div>
  </section>
</main>

<script>
const j = (id) => document.getElementById(id);
const state = { devices: null, recordDevices: [], recordAudio: null };

async function api(path, options = {}) {
  const res = await fetch(path, options);
  const text = await res.text();
  let data = text;
  try { data = text ? JSON.parse(text) : null; } catch (_) {}
  if (!res.ok) throw new Error(typeof data === 'object' && data && data.error ? data.error : text || res.statusText);
  return data;
}

function show(id, value) {
  j(id).textContent = typeof value === 'string' ? value : JSON.stringify(value, null, 2);
}

function cameraPayload() {
  const payload = {
    device: j('videoDevice').value.trim(),
    inputFormat: j('inputFormat').value.trim() || 'v4l2'
  };
  if (j('pixelFormat').value.trim()) payload.pixelFormat = j('pixelFormat').value.trim();
  if (j('frameRate').value.trim()) payload.frameRate = j('frameRate').value.trim();
  if (j('videoSize').value.trim()) payload.size = j('videoSize').value.trim();
  return payload;
}

async function loadDevices() {
  try {
    state.devices = await api('/api/devices');
    renderDevices(state.devices);
  } catch (err) { j('devicesOut').textContent = err.message; }
}

function renderDevices(data) {
  const audio = (data && data.audio) || [];
  const video = (data && data.video) || [];
  const sections = [];
  sections.push('<div class="notice">Found ' + audio.length + ' audio source(s) and ' + video.length + ' video device(s).</div>');
  if (video.length > 0) {
    sections.push('<h3>Video devices</h3>' + video.map(renderVideoDevice).join(''));
  }
  if (audio.length > 0) {
    sections.push('<h3>Audio sources</h3><div class="table-wrap"><table><thead><tr><th>Kind</th><th>Device</th><th>Description</th><th>Channels</th><th>Rate</th><th>Format</th><th class="actions"></th></tr></thead><tbody>' + audio.map(a =>
      '<tr><td>' + esc(a.kind || '') + '</td><td>' + esc(a.device || a.name || '') + '</td><td>' + esc(a.description || '') + '</td><td>' + esc(a.channels || '') + '</td><td>' + esc(a.sample_rate || '') + '</td><td>' + esc(a.sample_format || '') + '</td><td class="actions"><div class="row"><button class="secondary" onclick="prefillSoundInput(' + escAttr(JSON.stringify(a)) + ')">Prefill</button><button onclick="addSoundInput(' + escAttr(JSON.stringify(a)) + ')">Add</button></div></td></tr>'
    ).join('') + '</tbody></table></div>');
  }
  j('devicesOut').innerHTML = sections.join('') || '<span class="muted">No devices found.</span>';
}

function renderVideoDevice(device) {
  const modes = parsedModesForDevice(device);
  const modesHTML = modes.length > 0 ? modes.map((mode, index) => renderVideoMode(mode, index)).join('') : '<div class="muted">No parsed modes. Use the manual form below.</div>';
  return '<div class="device-card"><div class="device-title"><strong>' + esc(device.path || '') + '</strong><button class="secondary" onclick="prefillCamera(' + escAttr(JSON.stringify({ device: device.path || '', inputFormat: 'v4l2' })) + ')">Prefill</button></div><div class="mode-list">' + modesHTML + '</div></div>';
}

function renderVideoMode(mode, index) {
  const labelParts = [];
  if (mode.pixelFormat) labelParts.push('<span class="pill">' + esc(mode.pixelFormat) + '</span>');
  if (mode.size) labelParts.push('<span class="pill blue">' + esc(mode.size) + '</span>');
  if (mode.frameRate) labelParts.push('<span class="pill blue">' + esc(mode.frameRate) + ' fps</span>');
  const payload = JSON.stringify(mode);
  return '<div class="mode"><div><div>' + labelParts.join(' ') + '</div><small>' + esc(mode.device) + ' mode #' + (index + 1) + '</small></div><div class="row"><button class="secondary" onclick="previewVideoSource(' + escAttr(payload) + ')">Preview</button><button class="secondary" onclick="prefillCamera(' + escAttr(payload) + ')">Prefill</button><button onclick="addDiscoveredCamera(' + escAttr(payload) + ')">Add to record</button></div></div>';
}

function parsedModesForDevice(device) {
  const modes = [];
  for (const hint of device.modes || []) {
    const parsed = parseVideoHint(hint);
    if (parsed) modes.push(parsed);
  }
  if (modes.length === 0 && device.path) {
    modes.push({ device: device.path, inputFormat: 'v4l2' });
  }
  return uniqueModes(modes);
}

function parseVideoHint(hint) {
  const match = /^--video\s+([^,\s]+)(?:,(.*))?$/.exec(String(hint).trim());
  if (!match) return null;
  const mode = { device: match[1], inputFormat: 'v4l2' };
  for (const part of (match[2] || '').split(',')) {
    if (!part) continue;
    const eq = part.indexOf('=');
    if (eq === -1) continue;
    const key = part.slice(0, eq);
    const value = part.slice(eq + 1);
    if (key === 'pixel_format' || key === 'input_format') mode.pixelFormat = value;
    if (key === 'format') mode.inputFormat = value;
    if (key === 'fps' || key === 'framerate') mode.frameRate = value;
    if (key === 'size' || key === 'video_size') mode.size = value;
  }
  return mode;
}

function uniqueModes(modes) {
  const seen = new Set();
  return modes.filter(mode => {
    const key = [mode.device, mode.inputFormat, mode.pixelFormat, mode.frameRate, mode.size].join('|');
    if (seen.has(key)) return false;
    seen.add(key);
    return true;
  });
}

async function loadRecordDevices() {
  try {
    const devices = await api('/api/record/devices');
    state.recordDevices = devices || [];
    if (!devices || devices.length === 0) {
      j('recordDevicesOut').innerHTML = '<span class="muted">No configured cameras.</span>';
      return;
    }
    j('recordDevicesOut').innerHTML = '<div class="table-wrap"><table><thead><tr><th>Device</th><th>Format</th><th>Pixel</th><th>FPS</th><th>Size</th><th class="actions"></th></tr></thead><tbody>' + devices.map(d =>
      '<tr><td>' + esc(d.device || '') + '</td><td>' + esc(d.inputFormat || '') + '</td><td><span class="pill">' + esc(d.pixelFormat || 'auto') + '</span></td><td>' + esc(d.frameRate || '') + '</td><td>' + esc(d.size || '') + '</td><td class="actions"><div class="row"><button class="secondary" onclick="previewVideoSource(' + escAttr(JSON.stringify(d)) + ')">Preview</button><button class="danger" onclick="removeCameraByDevice(' + escAttr(d.device || '') + ')">Remove</button></div></td></tr>'
    ).join('') + '</tbody></table></div>';
  } catch (err) { j('recordDevicesOut').textContent = err.message; }
}

async function loadRecordAudio() {
  try {
    state.recordAudio = await api('/api/record/audio');
    renderRecordAudio();
  } catch (err) {}
}

function renderRecordAudio() {
  const audio = state.recordAudio;
  if (!audio) return;
  if (!audio.enabled) {
    j('recordAudioOut').innerHTML = '<span class="muted">No sound input added to record.</span>';
    return;
  }
  j('recordAudioOut').innerHTML = '<div class="table-wrap"><table><thead><tr><th>Backend</th><th>Device</th><th>Channels</th><th>Rate</th><th>Format</th><th class="actions"></th></tr></thead><tbody><tr><td>' + esc(audio.backend) + '</td><td>' + esc(audio.device) + '</td><td>' + esc(audio.channels) + '</td><td>' + esc(audio.sample_rate) + '</td><td><span class="pill">' + esc(audio.sample_format) + '</span></td><td class="actions"><button class="danger" onclick="removeSoundInput()">Remove</button></td></tr></tbody></table></div>';
}

function audioPayloadFromSource(source) {
  source = parseModeArg(source);
  return {
    backend: source.kind || 'alsa',
    device: source.device || source.name,
    channels: source.channels || 32,
    sample_rate: source.sample_rate || 48000,
    sample_format: source.sample_format || 's32'
  };
}

function audioPayloadFromForm() {
  return {
    backend: j('audioBackend').value,
    device: j('audioDevice').value.trim(),
    channels: parseInt(j('recordAudioChannels').value, 10) || 32,
    sample_rate: parseInt(j('recordSampleRate').value, 10) || 48000,
    sample_format: j('recordSampleFormat').value.trim() || 's32'
  };
}

function prefillSoundInput(source) {
  const payload = audioPayloadFromSource(source);
  j('audioBackend').value = payload.backend;
  j('audioDevice').value = payload.device || '';
  j('recordAudioChannels').value = payload.channels || 32;
  j('recordSampleRate').value = payload.sample_rate || 48000;
  j('recordSampleFormat').value = payload.sample_format || 's32';
}

async function addSoundInput(source) {
  const payload = audioPayloadFromSource(source);
  prefillSoundInput(payload);
  await setSoundInput(payload);
}

async function addSoundInputFromForm() {
  await setSoundInput(audioPayloadFromForm());
}

async function setSoundInput(payload) {
  try {
    state.recordAudio = await api('/api/record/audio', { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify(payload) });
    renderRecordAudio();
    await loadStatus();
  } catch (err) { alert(err.message); }
}

async function removeSoundInput() {
  try {
    state.recordAudio = await api('/api/record/audio', { method: 'DELETE' });
    renderRecordAudio();
    await loadStatus();
  } catch (err) { alert(err.message); }
}

function prefillCamera(mode) {
	mode = parseModeArg(mode);
  j('videoDevice').value = mode.device || '';
  j('inputFormat').value = mode.inputFormat || 'v4l2';
  j('pixelFormat').value = mode.pixelFormat || '';
  j('frameRate').value = mode.frameRate || '';
  j('videoSize').value = mode.size || '';
}

async function addDiscoveredCamera(mode) {
	mode = parseModeArg(mode);
  prefillCamera(mode);
  await addCamera();
}

function previewVideoSource(mode) {
  mode = parseModeArg(mode);
  prefillCamera(mode);
  j('videoStreamDevice').value = mode.device || '';
  playVideo(mode);
}

function parseModeArg(mode) {
  if (typeof mode !== 'string') return mode || {};
  try { return JSON.parse(mode); } catch (_) { return {}; }
}

async function addCamera() {
  try {
    const devices = await api('/api/record/devices', { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify(cameraPayload()) });
    state.recordDevices = devices || [];
    await loadRecordDevices();
  } catch (err) { alert(err.message); }
}

async function removeCamera() {
  const device = j('videoDevice').value.trim();
  if (!device) return alert('Device is required');
  await removeCameraByDevice(device);
}

async function removeCameraByDevice(device) {
  try {
    await api('/api/record/devices?device=' + encodeURIComponent(device), { method: 'DELETE' });
    await loadRecordDevices();
  } catch (err) { alert(err.message); }
}

async function startRecord() {
  try {
    const status = await api('/api/record/start', {
      method: 'POST', headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ output_path: j('outputPath').value.trim(), output_exists: j('outputExists').value })
    });
    show('statusOut', status);
  } catch (err) { show('statusOut', err.message); }
}

async function stopRecord() {
  try { show('statusOut', await api('/api/record/stop', { method: 'POST' })); } catch (err) { show('statusOut', err.message); }
}

async function loadStatus() {
  try { show('statusOut', await api('/api/record/status')); } catch (err) { show('statusOut', err.message); }
}

function playAudio() {
  stopAudio();
  const channels = j('audioChannels').value.trim();
  j('audioPreview').src = '/api/stream/audio?channels=' + encodeURIComponent(channels);
  j('audioPreview').play().catch(() => {});
}

function stopAudio() {
  j('audioPreview').pause();
  j('audioPreview').removeAttribute('src');
  j('audioPreview').load();
}

function playVideo(mode = null) {
  stopVideo();
  mode = parseModeArg(mode);
  const device = mode.device || j('videoStreamDevice').value.trim();
  const index = j('videoIndex').value.trim() || '0';
  const params = new URLSearchParams();
  if (device) {
    params.set('device', device);
    if (mode.inputFormat) params.set('input_format', mode.inputFormat);
    if (mode.pixelFormat) params.set('pixel_format', mode.pixelFormat);
    if (mode.frameRate) params.set('frame_rate', mode.frameRate);
    if (mode.size) params.set('size', mode.size);
  } else {
    params.set('index', index);
  }
  const query = params.toString();
  j('videoPreview').src = '/api/stream/video?' + query;
  j('videoPreview').play().catch(() => {});
}

function stopVideo() {
  j('videoPreview').pause();
  j('videoPreview').removeAttribute('src');
  j('videoPreview').load();
}

async function refreshAll() {
  await Promise.allSettled([loadDevices(), loadRecordDevices(), loadRecordAudio(), loadStatus()]);
}

function esc(value) {
  return String(value).replace(/[&<>'"]/g, (ch) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', "'": '&#39;', '"': '&quot;' }[ch]));
}

function escAttr(value) {
  return "'" + esc(value) + "'";
}

refreshAll();
setInterval(loadStatus, 3000);
</script>
</body>
</html>`
