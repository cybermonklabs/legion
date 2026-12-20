#!/usr/bin/env bash
# go-install-archive.sh <go.mod>: installs the Go that go.mod names (its `toolchain` line, else its
# `go` line, as actions/setup-go's go-version-file reads it) from go.dev's archive for this machine,
# puts its bin directory first on PATH for the job's later steps and sets GOTOOLCHAIN=local for
# them: what actions/setup-go does with `go-download-base-url: https://go.dev/dl`, `token: ''` and
# `cache: false`, from the same source.
#
# Its callers are the Kubernetes Job that tools/models/internal/buildjob writes (job.go's script)
# and scripts/e2e/dispatch-browser-timing/job-build.sh: each runs with no actions/setup-go, points
# GITHUB_ENV and GITHUB_PATH at files of its scratch directory and RUNNER_TEMP at that directory,
# and reads the two files back before it builds with this Go.
#
# GOTOOLCHAIN=local is written first, before anything can fail, as setup-go writes it: a failed
# install then leaves the job either no go at all or the image's own go, which refuses the version
# go.mod names rather than fetching it, and in both the go commands after it fail. The PATH entry
# is written only once the toolchain
# runs.
#
# The archive is downloaded to a file and checked against the sha256 go.dev lists for that file
# (https://go.dev/dl/?mode=json&include=all, the listing setup-go reads its versions from) before
# it is unpacked. That catches a cut or corrupted download, which tar would otherwise unpack in part.
# Each fetch is bounded: curl starts the file again on a retry, gives a try at most --max-time, and
# starts no retry once --retry-max-time has passed, so the listing takes at most about 45 s and the
# archive 105 s, a small part of the 1,800 s the Job's activeDeadlineSeconds allows beyond the
# model's own budget (the Manifest function of tools/models/internal/buildjob/job.go).
. "$(dirname "${BASH_SOURCE[0]}")/ci-log-command.sh" || exit "$?"
set -euo pipefail

# Its callers source the env file as shell, so it gets a plain line, not a ci_file_env record.
echo "GOTOOLCHAIN=local" >>"${GITHUB_ENV:?GITHUB_ENV must name the env file of the runner}"
gomod=${1:?usage: go-install-archive.sh <go.mod>}
version=$(sed -n 's/^toolchain go\([0-9][0-9.a-z]*\)$/\1/p' "$gomod")
[ -n "$version" ] || version=$(sed -n 's/^go \([0-9][0-9.a-z]*\)$/\1/p' "$gomod")
if [ -z "$version" ]; then
  { printf '%s' 'names no Go version in a toolchain or go line' | ci_log_command error "file=$gomod" || exit "$?"; }
  exit 1
fi
case $(uname -m) in
  x86_64) arch=amd64 ;;
  aarch64 | arm64) arch=arm64 ;;
  *) { printf '%s' "no Go archive for machine $(uname -m)" | ci_log_command error || exit "$?"; }; exit 1 ;;
esac
file=go$version.linux-$arch.tar.gz
temp=${RUNNER_TEMP:?RUNNER_TEMP must name the temporary directory of the runner}
dest=$temp/go$version
# fetch <url> <file> <seconds a try may take> <seconds after which no retry starts>
fetch() { curl -fsSL --retry 3 --connect-timeout 10 --max-time "$3" --retry-max-time "$4" -o "$2" "$1"; }

fetch "https://go.dev/dl/?mode=json&include=all" "$temp/go-releases.json" 15 30
want=$(jq -r --arg f "$file" 'first(.[].files[] | select(.filename == $f) | .sha256) // ""' "$temp/go-releases.json")
if ! [[ $want =~ ^[0-9a-f]{64}$ ]]; then
  { printf '%s' "go.dev lists no sha256 for $file" | ci_log_command error || exit "$?"; }
  exit 1
fi
fetch "https://go.dev/dl/$file" "$temp/$file" 45 60
got=$(sha256sum "$temp/$file" | cut -d' ' -f1)
if [ "$got" != "$want" ]; then
  { printf '%s' "$file downloaded with sha256 $got, and go.dev lists $want" | ci_log_command error || exit "$?"; }
  exit 1
fi
rm -rf "$dest"
mkdir -p "$dest"
tar -xzf "$temp/$file" -C "$dest"
rm -f "$temp/$file" "$temp/go-releases.json"
"$dest/go/bin/go" version
# Its callers, not a runner, read the path file: one plain line they put first on PATH.
echo "$dest/go/bin" >>"${GITHUB_PATH:?GITHUB_PATH must name the path file of the runner}"
