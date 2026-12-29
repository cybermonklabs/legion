#!/usr/bin/env bash
set -euo pipefail

skeleton=$PWD/$1
held=$2
shift 2
manifests=("$@")
checker=$PWD/bazel/go/check-go-work-sum.sh
downloader=$PWD/bazel/go/module-proxy.sh
pinned=$PWD/bazel/tools/go-module-pinned.sh
go_command=$(go env GOROOT)/bin/go
work=$(mktemp -d "$TEST_TMPDIR/held-module.XXXXXX")
export GOPROXY=off GOSUMDB=off

# The graph proxy reads the module_files manifests alone, before the import skeleton reaches
# tidy, so that tree holds every go.mod a replacement of a held module names (module_proxy.bzl).
for manifest in "${manifests[@]}"; do
  mkdir -p "$work/graph/${manifest%/*}"
  cp -- "$manifest" "$work/graph/$manifest"
done
bash "$downloader" "$go_command" "$pinned" "$work/graph" "$work/graph-proxy" \
  check_go_work_sum_held_module graph "$skeleton" ''

mkdir -p "$work/$held" "$work/workspace" "$work/worker-drop"
cp -- "$held/go.mod" "$held/go.sum" "$work/$held/"
cd "$work"
printf 'go 1.27.3\n\nuse (\n\t./workspace\n\t./worker-drop\n)\n' > go.work
printf 'module example.com/workspace\n\ngo 1.27.3\n' > workspace/go.mod
printf 'module example.com/worker-drop\n\ngo 1.27.3\n' > worker-drop/go.mod
printf '%s\n' -dropuse=./worker-drop > worker-drops
touch go.work.sum

"$checker" "$skeleton" worker-drops "$held"
