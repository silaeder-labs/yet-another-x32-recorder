#!/usr/bin/env bash
set -euo pipefail

if ! command -v ffmpeg >/dev/null 2>&1; then
  printf 'Error: ffmpeg is not installed or not in PATH\n' >&2
  exit 1
fi

if ! command -v ffprobe >/dev/null 2>&1; then
  printf 'Error: ffprobe is not installed or not in PATH\n' >&2
  exit 1
fi

if [ "$#" -eq 0 ]; then
  set -- ./*.mkv
fi

for input in "$@"; do
  if [ ! -f "$input" ]; then
    printf 'Skip: %s is not a file\n' "$input" >&2
    continue
  fi

  dir=$(dirname -- "$input")
  file=$(basename -- "$input")
  base=${file%.*}
  out_dir="$dir/${base}_split"

  mkdir -p -- "$out_dir"

  video_count=$(ffprobe -v error -select_streams v -show_entries stream=index -of csv=p=0 -- "$input" | wc -l)
  audio_stream_count=$(ffprobe -v error -select_streams a -show_entries stream=index -of csv=p=0 -- "$input" | wc -l)

  if [ "$video_count" -gt 0 ]; then
    ffmpeg -y -i "$input" -map 0:v -c copy -an "$out_dir/${base}_video_no_audio.mkv"
  else
    printf 'Skip video: %s has no video streams\n' "$input" >&2
  fi

  if [ "$audio_stream_count" -eq 0 ]; then
    printf 'Skip audio: %s has no audio streams\n' "$input" >&2
    continue
  fi

  mono_number=1

  for ((stream = 0; stream < audio_stream_count; stream++)); do
    audio_channel_count=$(ffprobe -v error -select_streams "a:$stream" -show_entries stream=channels -of csv=p=0 -- "$input" | tr -d '[:space:]')

    if [ -z "$audio_channel_count" ] || [ "$audio_channel_count" -lt 1 ]; then
      printf 'Skip audio stream %d: cannot detect channel count for %s\n' "$stream" "$input" >&2
      continue
    fi

    if [ "$audio_channel_count" -eq 1 ]; then
      ffmpeg -y -i "$input" \
        -map "0:a:$stream" \
        -c copy \
        "$out_dir/${base}_ch$(printf '%02d' "$mono_number").flac"
      mono_number=$((mono_number + 1))
      continue
    fi

    for ((channel = 0; channel < audio_channel_count; channel++)); do
      ffmpeg -y -i "$input" \
        -map "0:a:$stream" \
        -af "pan=mono|c0=c${channel}" \
        -c:a flac \
        "$out_dir/${base}_ch$(printf '%02d' "$mono_number").flac"
      mono_number=$((mono_number + 1))
    done
  done

  printf 'Done: %s -> %s\n' "$input" "$out_dir"
done
