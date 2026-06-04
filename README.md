# xusb-recorder

Go wrapper module and CLI for recording a Behringer X-USB 32-channel ALSA source plus any number of video inputs into a compressed Matroska (`.mkv`) file.

The recorder delegates capture, compression, synchronization, and MKV muxing to `ffmpeg`. The Go library builds and runs the command so it can later be reused from a TUI or another module.

## Requirements

- Linux with ALSA
- `ffmpeg` with ALSA, raw PCM, V4L2, Matroska, FLAC, and H.264 encoder support
- `pw-cat` for PipeWire recording, plus `pactl` for listing PipeWire sources
- Behringer X-USB visible as an ALSA capture device

Check audio devices:

```sh
arecord -l
arecord -L
```

Or use the built-in list command:

```sh
./xusb-recorder --list
```

The default ALSA device is `hw:XUSB`. If that name does not exist, use the card/device shown by ALSA, for example `hw:2,0`.

For PipeWire sources, `xusb-recorder` uses `pw-cat` to capture raw multichannel PCM and pipes it into `ffmpeg`. This avoids PulseAudio/PipeWire remixing and preserves the source channel order. Use `./xusb-recorder --list` to print available PipeWire source names and copyable recorder arguments.

## Build

```sh
go build ./cmd/xusb-recorder
```

## Download Release Binary

Prebuilt static binaries are published on the rolling `latest` release page:

```text
https://github.com/silaeder-labs/yet-another-x32-recorder/releases/tag/latest
```

Download the archive matching your OS and CPU architecture, then extract it and run `xusb-recorder` from the extracted directory.

Linux x86_64 example:

```sh
curl -LO https://github.com/silaeder-labs/yet-another-x32-recorder/releases/download/latest/xusb-recorder-linux-amd64.tar.gz
curl -LO https://github.com/silaeder-labs/yet-another-x32-recorder/releases/download/latest/SHA256SUMS
sha256sum -c --ignore-missing SHA256SUMS
tar -xzf xusb-recorder-linux-amd64.tar.gz
./xusb-recorder-linux-amd64/xusb-recorder --list
```

Windows x86_64 example from PowerShell:

```powershell
Invoke-WebRequest -Uri https://github.com/silaeder-labs/yet-another-x32-recorder/releases/download/latest/xusb-recorder-windows-amd64.zip -OutFile xusb-recorder-windows-amd64.zip
Expand-Archive .\xusb-recorder-windows-amd64.zip .
.\xusb-recorder-windows-amd64\xusb-recorder.exe --help
```

Release asset names use this format:

```text
xusb-recorder-<os>-<arch>.tar.gz
xusb-recorder-windows-<arch>.zip
```

Examples include `xusb-recorder-linux-amd64.tar.gz`, `xusb-recorder-linux-arm64.tar.gz`, `xusb-recorder-darwin-arm64.tar.gz`, and `xusb-recorder-windows-amd64.zip`.

## Flag Style

- One-character flags use one dash, for example `-o`, `-a`, `-v`, `-l`.
- Multi-character flags use two dashes, for example `--output`, `--audio-device`, `--video`, `--list`.
- Invalid forms like `-output` or `--o` are rejected.

## Examples

Record 32 audio channels only, compressed losslessly with FLAC into MKV:

```sh
./xusb-recorder --output session.mkv --audio-device hw:XUSB
```

Record X-USB plus one V4L2 camera:

```sh
./xusb-recorder \
  --output session.mkv \
  --audio-device hw:XUSB \
  --video /dev/video0,fps=30,size=1920x1080
```

Record X-USB plus multiple cameras:

```sh
./xusb-recorder \
  --output session.mkv \
  --audio-device hw:XUSB \
  --video /dev/video0,fps=30,size=1920x1080 \
  --video /dev/video2,fps=25,size=1280x720
```

Record multichannel audio from a PipeWire source:

```sh
./xusb-recorder \
  --output session.mkv \
  --audio-backend pipewire \
  --audio-device alsa_input.usb-BEHRINGER_X-USB-00.multichannel-input \
  --audio-channels 32 \
  --sample-rate 48000
```

Record PipeWire audio plus one V4L2 camera:

```sh
./xusb-recorder \
  --output session.mkv \
  --audio-backend pipewire \
  --audio-device alsa_input.usb-BEHRINGER_X-USB-00.multichannel-input \
  --audio-channels 32 \
  --sample-rate 48000 \
  --video /dev/video0,fps=30,size=1920x1080
```

The same command with short aliases:

```sh
./xusb-recorder \
  -o session.mkv \
  -a hw:XUSB \
  -v /dev/video0,fps=30,size=1920x1080 \
  -v /dev/video2,fps=25,size=1280x720
```

Print the generated `ffmpeg` command without running it:

```sh
./xusb-recorder --output session.mkv --video /dev/video0 --print
```

Fail instead of replacing an existing output file:

```sh
./xusb-recorder --output session.mkv --output-exists fail
```

Append a new recording segment to an existing MKV:

```sh
./xusb-recorder --output session.mkv --output-exists append
```

Append mode records a temporary MKV segment first, then concatenates the existing file and the new segment into the requested output path. It is only supported for `.mkv` output files.

## Notes

- Audio defaults to 32 channels at 48 kHz with FLAC compression.
- Audio sample format defaults to `s32`, matching X-USB multichannel capture. Use `--audio-sample-format` to override it.
- Audio defaults to the ALSA backend. Use `--audio-backend pipewire` for PipeWire/Pulse sources.
- Audio channel mapping is 1:1 by default. Use `--audio-channel-offset N` only when you explicitly want to shift recorded track numbers.
- FFmpeg's FLAC encoder supports up to 8 channels per stream, so FLAC input above 8 channels is automatically split into one mono FLAC audio track per input channel.
- Existing output files are overwritten by default. Use `--output-exists fail` to refuse overwrites or `--output-exists append` to append a new MKV segment.
- Video defaults to `libx264` with `--video-preset veryfast --video-crf 23`.
- Each `--video` / `-v` flag creates a separate video track in the MKV.
- Stop recording with `Ctrl+C`; the CLI forwards cancellation to `ffmpeg`.
