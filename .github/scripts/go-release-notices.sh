#!/usr/bin/env bash
# Writes the THIRD_PARTY_NOTICES of every Go release archive this repository ships, and
# cross-builds the commands no other pull-request job builds for each of their targets, into the
# directory it is given; it prints the line count of each file it wrote.
#
# //.github/scripts:go_release_notices, a target of the lint configuration, runs it into its
# undeclared outputs; the remote cache serves the result where the target's inputs (the release
# commands' Go closures, the target lists, the scripts and the module files) are a run's that
# passed.
#
# What it covers, per release target: `legion` (release.yaml's legion_build job), over
# `release-push.sh legion-targets`; the listener and the agent-secrets pair
# (release-envoy-listener.yaml), over the envoy list of .github/go-release-targets.json; the
# agent-secrets client, over
# .github/agent-secrets-client-targets.json; and every envoy-infra command
# (release-envoy-infra.yaml), over .github/envoy-infra-targets.json. Each build uses that
# release build's own GOOS and GOARCH, and its CGO_ENABLED wherever the release sets one, so the
# notices are the ones the release ships, and a module whose license cannot be determined fails
# the pull request before a release does. The listener's release build sets none, so its notices
# here are written with the default of the runner this script runs on, which on
# ubuntu-24.04-arm is not the release's (the loop below says why that leaves them the same).
# Writing notices loads packages without type-checking them, so the darwin agent-secrets client and
# every envoy-infra command are compiled here as well, each with its release build's CGO_ENABLED (0)
# and -buildvcs, and `legion`, for each of its release targets, is built and linked through
# release-build-legion.sh's link mode, with the release build's environment, -buildvcs and -X list
# (placeholder values): a compile error on one platform, or an -X the linker refuses, fails the pull
# request rather than the release after the merge. Every go command here takes -trimpath as well
# (the export below says why), which of the release builds only envoy-infra's takes too: it changes
# the paths a build records, not which files it compiles or which -X the linker takes.
#
# Run from anywhere: .github/scripts/go-release-notices.sh <directory to write the notices into>
set -euo pipefail
shopt -s inherit_errexit

notices=${1:-}
[ -n "$notices" ] ||
  { echo "::error::go-release-notices.sh needs the directory to write the notices into" >&2; exit 1; }
# Resolved before the cd, so a relative directory is the caller's, and the go commands below run
# from the repository root whatever directory the caller started this in.
mkdir -p "$notices"
notices=$(cd "$notices" && pwd)
cd "$(dirname "$0")/../.."

# Every go command below takes -trimpath, through GOFLAGS: these lines', those of
# release-build-legion.sh's link mode, and those of scripts/go-third-party-notices.sh, its
# go-licenses build (which puts -mod=readonly after it) and the `go list` go-licenses loads the
# packages through. Without it, Go writes the absolute directory of each package outside GOROOT
# into that package's action ID (cmd/go/internal/work/exec.go of go1.27.3, buildActionID), so a
# build cache filled at other paths holds no compile this script can use: ci-caches.yaml's notices
# job builds in ~/go/pkg/mod and the runner's checkout, and lint's
# //.github/scripts:go_release_notices in setup-bazel's GOMODCACHE and the target's runfiles. With
# it, the action ID names each package's module and version instead of its directory. The release
# builds keep their own flags.
export GOFLAGS="${GOFLAGS:+$GOFLAGS }-trimpath"

# Under NOTICES_PROFILE_LOG, which only ci-caches.yaml's notices diagnostic passes (with
# --test_env), each release build and notices script below runs through notices-profile.sh beside
# this script, which appends its time and outcome to that file, and go runs each compiler, assembler
# and linker through it too, as -toolexec, after -trimpath; notices-profile.sh says what it keeps
# unchanged. Without the variable, `profiled` runs its command as it is and GOFLAGS gains nothing.
# profiled <family> <operation> <subject> <command>...: <family> is the release workflow's loop
# below, <subject> the archive whose notices a script writes or the packages a build compiles.
profiled() {
  if [ -n "${NOTICES_PROFILE_LOG:-}" ]; then
    "$NOTICES_PROFILER" --step "$@"
  else
    "${@:4}"
  fi
}
if [ -n "${NOTICES_PROFILE_LOG:-}" ]; then
  export NOTICES_PROFILER="$PWD/.github/scripts/notices-profile.sh"
  export GOFLAGS="$GOFLAGS -toolexec=$NOTICES_PROFILER"
fi

# One subshell per release target, rather than one around each command: the GOOS, GOARCH and
# CGO_ENABLED it exports, and the cd below, end with it, so no target's build reaches the next.
# Those three are exported rather than written in front of the command, and each go command names
# its module with `go -C` rather than being run from inside it, so that every one of these lines
# is a bare go command a reader can follow after `profiled`'s three words, with no name choosing
# the files go compiles and no cd-ing subshell. The legion build
# is release-build-legion.sh's link mode. The
# notices script is the one command still run from inside its module: it reads the module of the
# directory it runs in (`go list -m`, and go-licenses over the packages it is given), and takes
# no -C.
legion=$(.github/scripts/release-push.sh legion-targets)
mapfile -t legion <<<"$legion"
for target in "${legion[@]}"; do
  (
    export CGO_ENABLED=0 GOOS="${target%/*}" GOARCH="${target#*/}"
    profiled legion build ./cmd/legion .github/scripts/release-build-legion.sh link "$target"
    cd packages/daemon
    profiled legion notices "legion-${target%/*}-${target#*/}" \
      ../../scripts/go-third-party-notices.sh "$notices/legion-${target%/*}-${target#*/}" ./cmd/legion
  )
done
arches=$(jq -r '.envoy[]' .github/go-release-targets.json) ||
  { echo "::error::go-release-notices.sh: could not read targets from .github/go-release-targets.json (.envoy)" >&2; exit 1; }
for arch in $arches; do
  (
    export GOOS=linux GOARCH="$arch"
    cd packages/envoy
    # The listener's release build sets no CGO_ENABLED, so its notices are written with the
    # default; the agent-secrets pair's sets 0, which is exported after it rather than before.
    # The default is the runner's: cgo on for the native architecture and off for the other one,
    # so on ubuntu-24.04-arm it is the reverse of the release's on ubuntu-24.04. The notices do not
    # change with it: the one package cgo adds is the standard library's runtime/cgo, and
    # measured on 2026-11-17 at go1.27.3 the listener's notices are byte for byte the same with
    # CGO_ENABLED 0 and 1 for each of amd64 and arm64, while amd64's and arm64's differ. The
    # listener itself is compiled in the release's own mode by ci.yaml's envoy-go-build, which
    # runs on ubuntu-24.04 for that reason.
    profiled envoy notices "legion-envoy-$arch" ../../scripts/go-third-party-notices.sh "$notices/legion-envoy-$arch" ./cmd/listener
    export CGO_ENABLED=0
    profiled envoy notices "agent-secrets-$arch" \
      ../../scripts/go-third-party-notices.sh "$notices/agent-secrets-$arch" ./cmd/cipher ./cmd/cipher-helper
  )
done
client_targets=$(jq -r '.["agent-secrets-client"][]' .github/agent-secrets-client-targets.json) ||
  { echo "::error::go-release-notices.sh: could not read targets from .github/agent-secrets-client-targets.json" >&2; exit 1; }
for target in $client_targets; do
  (
    export CGO_ENABLED=0 GOOS="${target%/*}" GOARCH="${target#*/}"
    profiled agent-secrets-client build ./cmd/cipher go -C packages/envoy build -buildvcs=false -o /dev/null ./cmd/cipher
    cd packages/envoy
    profiled agent-secrets-client notices "agent-secrets-${target%/*}-${target#*/}" \
      ../../scripts/go-third-party-notices.sh "$notices/agent-secrets-${target%/*}-${target#*/}" ./cmd/cipher
  )
done
infra_targets=$(jq -r '.["envoy-infra"][]' .github/envoy-infra-targets.json) ||
  { echo "::error::go-release-notices.sh: could not read targets from .github/envoy-infra-targets.json" >&2; exit 1; }
for target in $infra_targets; do
  (
    export CGO_ENABLED=0 GOOS="${target%/*}" GOARCH="${target#*/}"
    profiled envoy-infra build ./cmd/... go -C packages/envoy/infra build -buildvcs=false -o /dev/null ./cmd/...
    cd packages/envoy/infra
    profiled envoy-infra notices "pulumi-resource-envoy-infra-${target%/*}-${target#*/}" \
      ../../../scripts/go-third-party-notices.sh "$notices/pulumi-resource-envoy-infra-${target%/*}-${target#*/}" ./cmd/pulumi-resource-envoy-infra
    profiled envoy-infra notices "envoy-infra-${target%/*}-${target#*/}" \
      ../../../scripts/go-third-party-notices.sh "$notices/envoy-infra-${target%/*}-${target#*/}" ./cmd/envoy-infra
  )
done
wc -l "$notices"/*
