#!/usr/bin/env bash
# Writes the THIRD_PARTY_NOTICES of every Go release archive this repository ships, and
# cross-builds the commands no other pull-request job builds for each of their targets, into the
# directory it is given; it prints the line count of each file it wrote.
#
# Two jobs run it, and that is why it is one script: ci.yaml's lint job (its notices step), on
# every pull request and merge group the go_notices filter selects, and
# .github/workflows/ci-caches.yaml's notices job, on a push to main, to fill the go-notices cache
# entry lint restores. The fill must build exactly what lint builds, or the entry warms nothing
# and lint rebuilds it cold on every run with nothing failing, which is what two copies of these
# loops drift into the moment a target list or a command changes.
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
# release-build-legion.sh's `link` mode, with the release build's environment, -buildvcs and -X list
# (placeholder values): a compile error on one platform, or an -X the linker refuses, fails the pull
# request rather than the release after the merge.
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

# One subshell per release target, rather than one around each command: the GOOS, GOARCH and
# CGO_ENABLED it exports, and the cd below, end with it, so no target's build reaches the next.
# Those three are exported rather than written in front of the command, and each go command names
# its module with `go -C` rather than being run from inside it, so that every one of these lines
# is a bare go command .github/scripts/check-ci-filters.sh can read: it reduces neither a line
# that sets a name choosing the files go compiles nor one wrapped in a cd-ing subshell, and an
# unreduced line would count as reading every Go file of the repository. The Run pinning each line
# in .github/scripts/ci_job_reads.py declares that target's three names instead. The legion build
# is release-build-legion.sh's `link` mode, whose go line ci_job_reads.py pins in that script. The
# notices script is the one command still run from inside its module: it reads the module of the
# directory it runs in (`go list -m`, and go-licenses over the packages it is given), and takes
# no -C.
legion=$(.github/scripts/release-push.sh legion-targets)
mapfile -t legion <<<"$legion"
for target in "${legion[@]}"; do
  (
    export CGO_ENABLED=0 GOOS="${target%/*}" GOARCH="${target#*/}"
    .github/scripts/release-build-legion.sh link "$target"
    cd packages/daemon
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
    ../../scripts/go-third-party-notices.sh "$notices/legion-envoy-$arch" ./cmd/listener
    export CGO_ENABLED=0
    ../../scripts/go-third-party-notices.sh "$notices/agent-secrets-$arch" ./cmd/cipher ./cmd/cipher-helper
  )
done
client_targets=$(jq -r '.["agent-secrets-client"][]' .github/agent-secrets-client-targets.json) ||
  { echo "::error::go-release-notices.sh: could not read targets from .github/agent-secrets-client-targets.json" >&2; exit 1; }
for target in $client_targets; do
  (
    export CGO_ENABLED=0 GOOS="${target%/*}" GOARCH="${target#*/}"
    go -C packages/envoy build -buildvcs=false -o /dev/null ./cmd/cipher
    cd packages/envoy
    ../../scripts/go-third-party-notices.sh "$notices/agent-secrets-${target%/*}-${target#*/}" ./cmd/cipher
  )
done
infra_targets=$(jq -r '.["envoy-infra"][]' .github/envoy-infra-targets.json) ||
  { echo "::error::go-release-notices.sh: could not read targets from .github/envoy-infra-targets.json" >&2; exit 1; }
for target in $infra_targets; do
  (
    export CGO_ENABLED=0 GOOS="${target%/*}" GOARCH="${target#*/}"
    go -C packages/envoy/infra build -buildvcs=false -o /dev/null ./cmd/...
    cd packages/envoy/infra
    ../../../scripts/go-third-party-notices.sh "$notices/pulumi-resource-envoy-infra-${target%/*}-${target#*/}" ./cmd/pulumi-resource-envoy-infra
    ../../../scripts/go-third-party-notices.sh "$notices/envoy-infra-${target%/*}-${target#*/}" ./cmd/envoy-infra
  )
done
wc -l "$notices"/*
