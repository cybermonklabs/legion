#!/usr/bin/env bash
set -euo pipefail
echo 'check_go_work_sum_held_module_test runs the checksum check on a held module outside the three workspace source trees and verifies that tidy keeps the requirement used by its source.'

skeleton=$PWD/$1
held=$2
shift 2
manifests=("$@")
checker=$PWD/bazel/go/check-go-work-sum.sh
downloader=$PWD/bazel/go/module-proxy.sh
pinned=$PWD/bazel/tools/go-module-pinned.sh
go_command=$(go env GOROOT)/bin/go
work=$(mktemp -d "$TEST_TMPDIR/held-module.XXXXXX")

# The graph action reads the workspace files and the module_files manifests alone, before the
# import skeleton reaches tidy, so that tree holds every go.mod a replacement of a held module
# names (module_proxy.bzl). The check then compares the action's results with the committed
# files, as the production check_go_work_sum compares @go_module_proxy_graph//:proxy.
tree=$work/tree
for manifest in "${manifests[@]}"; do
  mkdir -p "$tree/${manifest%/*}"
  cp -- "$manifest" "$tree/$manifest"
done
mkdir -p "$tree/workspace" "$tree/worker-drop"
printf 'go 1.27.3\n\nuse (\n\t./workspace\n\t./worker-drop\n)\n' > "$tree/go.work"
printf 'module example.com/workspace\n\ngo 1.27.3\n' > "$tree/workspace/go.mod"
printf 'module example.com/worker-drop\n\ngo 1.27.3\n' > "$tree/worker-drop/go.mod"
touch "$tree/go.work.sum"
printf '%s\n' -dropuse=./worker-drop > "$work/worker-drops"

bash "$downloader" "$go_command" "$pinned" "$tree" "$work/results" \
  check_go_work_sum_held_module graph "$skeleton" "$work/worker-drops"

cd "$tree"
"$checker" "$work/results" "$work/worker-drops" "$held"
