#!/usr/bin/env bash
# Prints the tag of the image an image target builds: <image name>:<digest>, where the digest is the
# sha256 of the sorted sha256sum lines of the target's declared inputs. Those are the source files of
# this repository in its data, which check-image-trigger-paths.sh holds to every file the build's
# context keeps, less the Bazel pins; a source of an external repository (@...) is in the data only
# as Bazel's own test runtime, which no build context copies. A job passes the tag with --test_env,
# so it is in the key of every target the job runs, and it changes when a declared input of the
# image does: a change that reaches no input leaves those keys as they were.
# Usage: image-input-tag.sh <image name> <image target>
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
