#!/usr/bin/env bash
# Writes the THIRD_PARTY_NOTICES of every Go release archive this repository ships, and
# cross-builds the commands no other pull-request job builds for each of their targets, into the
# directory it is given; it prints the line count of each file it wrote.
#
# Its builds and notices fall in four parts, and the second argument names the part a run runs:
# legion-linux, the build and notices of each linux target of legion, the listener's and the
# agent-secrets pair's notices for each envoy architecture, and the agent-secrets client's builds
# and notices; legion-darwin, the build and notices of each darwin target of legion; and
# envoy-infra-linux and envoy-infra-darwin, the builds and notices of envoy-infra's linux and
# darwin targets. `all` runs every one of them. A part runs its commands in the order `all` does.
# Each part is a test target of the shard configuration x86-64-go-release-notices, which runs it
# into its undeclared outputs (//.github/scripts:go_release_notices_legion_linux, _legion_darwin,
# _envoy_infra_linux and _envoy_infra_darwin), so no one test holds every cross build
# (.github/ci-notes/ci.md#the-shard-browser-and-lint-jobs-run-the-plans-entries); the remote cache
# serves a part's result where the target's inputs (the release commands' Go closures, the target
# lists, the scripts and the module files) are a run's that passed. ci-caches.yaml's notices job
# runs one part per independent cold diagnostic job on this scratch ref. A release target whose
# platform no part takes is refused, and so is a part the target lists give no release target, so
# a platform a list gains fails every run until a part takes it, and no part checks nothing.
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
# Run from anywhere: .github/scripts/go-release-notices.sh <directory to write the notices into> <part>
# where <part> is legion-linux, legion-darwin, envoy-infra-linux, envoy-infra-darwin or all.
set -euo pipefail
shopt -s inherit_errexit

parts='legion-linux, legion-darwin, envoy-infra-linux, envoy-infra-darwin or all'
notices=${1:-}
part=${2:-}
[ -n "$notices" ] ||
  { echo "::error::go-release-notices.sh needs the directory to write the notices into" >&2; exit 1; }
case $part in
  legion-linux | legion-darwin | envoy-infra-linux | envoy-infra-darwin | all) ;;
  '') echo "::error::go-release-notices.sh needs the part to run after the directory: $parts" >&2; exit 1 ;;
  *) echo "::error::go-release-notices.sh: the part \"$part\" is none of $parts" >&2; exit 1 ;;
esac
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
# job builds in ~/go/pkg/mod and the runner's checkout, and each go_release_notices_* target of
# .github/scripts in setup-bazel's GOMODCACHE and its runfiles. With it, the action ID names each
# package's module and version instead of its directory. The release builds keep their own flags.
export GOFLAGS="${GOFLAGS:+$GOFLAGS }-trimpath"

# Only the scratch diagnostic passes NOTICES_PROFILE_LOG. The successful whole-target diagnostic's
# timer also acts as Go's -toolexec; without the variable, commands run without a wrapper or extra
# GOFLAGS. The production part selection below remains the only selection of commands.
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

# runs <family> <target>: whether this run runs the commands of that release target, an
# <os>/<arch>, or an architecture of the envoy list. A target's part is legion-<os> for legion's,
# envoy-infra-<os> for envoy-infra's, and legion-linux for the listener's, the agent-secrets
# pair's and the client's, whose notices and builds take seconds where a legion or envoy-infra
# build takes minutes. It counts each target it runs, and stops the script at a target of no part.
ran=0
runs() {
  local of
  case $1/$2 in
    legion/linux/* | legion/darwin/*) of=legion-${2%/*} ;;
    envoy-infra/linux/* | envoy-infra/darwin/*) of=envoy-infra-${2%/*} ;;
    envoy/* | agent-secrets-client/*) of=legion-linux ;;
    *) echo "::error::go-release-notices.sh: no part runs the $1 target $2; give its platform a part in this script's runs" >&2; exit 1 ;;
  esac
  [ "$part" = all ] || [ "$part" = "$of" ] || return 1
  ran=$((ran + 1))
}

# One subshell per release target, rather than one around each command: the GOOS, GOARCH and
# CGO_ENABLED it exports, and the cd below, end with it, so no target's build reaches the next.
# Those three are exported rather than written in front of the command, and each go command names
# its module with `go -C` rather than being run from inside it, so that every one of these lines
# is a bare go command a reader can follow, with no name choosing the files go compiles and no
# cd-ing subshell. The legion build
# is release-build-legion.sh's link mode. The
# notices script is the one command still run from inside its module: it reads the module of the
# directory it runs in (`go list -m`, and go-licenses over the packages it is given), and takes
# no -C. Each loop skips, in this shell, a release target of another part than the one this run
# runs (runs, above), so a part's commands run in the order of the loops.
legion=$(.github/scripts/release-push.sh legion-targets)
mapfile -t legion <<<"$legion"
for target in "${legion[@]}"; do
  runs legion "$target" || continue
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
  runs envoy "$arch" || continue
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
  runs agent-secrets-client "$target" || continue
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
  runs envoy-infra "$target" || continue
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
[ "$ran" -gt 0 ] ||
  { echo "::error::go-release-notices.sh: the target lists give the part $part no release target, so it would check nothing" >&2; exit 1; }
wc -l "$notices"/*
