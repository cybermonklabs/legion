#!/usr/bin/env bash
set -euo pipefail
[ "$#" -eq 2 ] || { echo "usage: $0 <image name> <image target>" >&2; exit 2; }
name=$1
target=$2
labels=$(bazel query --output=label "kind('source file', deps(labels(data, $target))) except kind('source file', deps(//:bazel_pins))")
paths=$(awk '/^@/ { next }
  /^\/\/[^:]*:./ { path = substr($0, 3); sub(/:/, "/", path); sub(/^\//, "", path); print path; next }
  { print "::error::bazel query printed " $0 ", which is no source file label" > "/dev/stderr"; exit 1 }' <<<"$labels" | LC_ALL=C sort)
[ -n "$paths" ] || { echo "::error::$target declares no input of its image in its data" >&2; exit 1; }
digest=$(xargs -d '\n' sha256sum -- <<<"$paths" | sha256sum | cut -c1-64)
printf '%s:%s\n' "$name" "$digest"
