#!/usr/bin/env bash
set -euo pipefail

skeleton=$PWD/$1
held=$2
checker=$PWD/bazel/go/check-go-work-sum.sh
work=$(mktemp -d "$TEST_TMPDIR/held-module.XXXXXX")
export GOPROXY=off GOSUMDB=off
mkdir -p "$work/$held" "$work/workspace" "$work/worker-drop"
cp -- "$held/go.mod" "$held/go.sum" "$work/$held/"
cd "$work"
printf 'go 1.27.3\n\nuse (\n\t./workspace\n\t./worker-drop\n)\n' > go.work
printf 'module example.com/workspace\n\ngo 1.27.3\n' > workspace/go.mod
printf 'module example.com/worker-drop\n\ngo 1.27.3\n' > worker-drop/go.mod
printf '%s\n' -dropuse=./worker-drop > worker-drops
touch go.work.sum

"$checker" "$skeleton" worker-drops "$held"
