#!/usr/bin/env bash
# gofmt-check.sh <path>...: the check of the Go code's formatting, as a script its Bazel targets
# run: `gofmt -l` over the paths, each a directory gofmt walks or a Go file, failing when it lists
# a file. gofmt -l exits 0 whatever it lists, so the listing decides.
#
# One target a Go module or a group of standalone Go files the check formats, each in the sandbox
# over its own files, from its runfiles: //packages/daemon:gofmt (packages/daemon), //tools:gofmt
# (tools), //packages/pi-legion:gofmt_skill_scenarios (the skill-scenario rig's standalone Go
# files), //scripts/e2e/lib:gofmt (the e2e libraries' standalone Go file),
# //.github/actions/setup-bazel:gofmt (the action's Go test files, which their scripts run outside
# every module) and //.github/actions:gofmt (every Go file under .github/actions, those two among
# them). The gofmt is the first on PATH: each target's declared gofmt tool, the SDK's that go.work
# selects (bazel/tools/defs.bzl), so a new Go release runs them again.
#
# Exits 1 naming each file gofmt would change, and 2 when no gofmt is on PATH, a path is missing,
# or the paths hold no Go file, since a run that read nothing proves nothing.
#
# Run from the repository's root: .github/scripts/gofmt-check.sh packages/daemon tools
set -euo pipefail

[ "$#" -gt 0 ] || { echo "usage: gofmt-check.sh <path>..." >&2; exit 2; }
command -v gofmt > /dev/null || { echo "::error::gofmt-check: no gofmt on PATH; the target names the gofmt tool (bazel/tools/defs.bzl), which puts the SDK's first on it" >&2; exit 2; }
for path in "$@"; do
  [ -e "$path" ] || { echo "::error::gofmt-check: $path does not exist under $PWD" >&2; exit 2; }
done
files=$(find -L "$@" -name '*.go' -type f -print | wc -l)
[ "$files" -gt 0 ] || { echo "::error::gofmt-check: $* hold no Go file, so gofmt would read nothing" >&2; exit 2; }

unformatted=$(gofmt -l "$@")
if [ -n "$unformatted" ]; then
  echo "::error::gofmt -l lists files that are not gofmt-formatted; run gofmt -w on them:"
  echo "$unformatted"
  exit 1
fi
echo "gofmt -l lists none of the $files Go files under $*"
