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

# The graph proxy builds its module cache from the module_files manifests alone, before the
# import skeleton reaches tidy, so that tree holds every go.mod a replacement of a held module
# names (module_proxy.bzl). The check then reads that cache, as the go_module_graph tool gives
# the production check_go_work_sum one (bazel/tools/defs.bzl, with-tools.sh).
for manifest in "${manifests[@]}"; do
  mkdir -p "$work/graph/${manifest%/*}"
  cp -- "$manifest" "$work/graph/$manifest"
done
bash "$downloader" "$go_command" "$pinned" "$work/graph" "$work/module-cache" \
  check_go_work_sum_held_module graph "$skeleton" ''

export LEGION_GO_PROXY=$work/module-cache GOMODCACHE=$work/modcache GOPROXY=off GOSUMDB=off

mkdir -p "$work/$held" "$work/workspace" "$work/worker-drop"
cp -- "$held/go.mod" "$held/go.sum" "$work/$held/"
cd "$work"
printf 'go 1.27.3\n\nuse (\n\t./workspace\n\t./worker-drop\n)\n' > go.work
printf 'module example.com/workspace\n\ngo 1.27.3\n' > workspace/go.mod
printf 'module example.com/worker-drop\n\ngo 1.27.3\n' > worker-drop/go.mod
printf '%s\n' -dropuse=./worker-drop > worker-drops
touch go.work.sum

"$checker" "$skeleton" worker-drops "$held"
