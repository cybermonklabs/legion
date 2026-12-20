#!/usr/bin/env bash
# Writes the THIRD_PARTY_NOTICES of every Go release archive this repository ships into the
# directory it is given, after it checks that the release binaries Bazel cross-built for the test are
# the ones the target lists and release-build-legion.sh name; it prints the SHA-256 of each binary
# and the line count of each file it wrote.
#
# //.github/scripts:go_release_notices runs it with LEGION_NOTICES_BAZEL=1 and the runfile path
# of each binary record (families/release.bzl): <command>_<os>_<arch> holding the binary's SHA-256.
# In that mode it writes the notices, and go-licenses' build cache, under TEST_TMPDIR, and refuses a
# run whose copy lacks a command source the watched list LEGION_NOTICES_MANIFEST names
# (bazel/tools/notices_commands.bzl). It also sets CC, to a program that fails: go's default
# CGO_ENABLED, which the listener's notices are written with, is on for the machine's own GOOS and
# GOARCH where go finds a C compiler (CC, else gcc on PATH) and off where it finds none. CI's runners
# hold gcc, so the default there is on, and a CC that is set gives that default whatever the
# machine holds. No go command here compiles C (go list and go-licenses read the files alone), and
# one that did would fail by name.
#
# What it covers, per release target: `legion` (release.yaml's legion_build job), over
# `release-push.sh legion-targets`; the listener and the agent-secrets pair
# (release-envoy-listener.yaml), over the envoy list of .github/go-release-targets.json; the
# agent-secrets client, over .github/agent-secrets-client-targets.json; and every envoy-infra
# command (release-envoy-infra.yaml), over .github/envoy-infra-targets.json. Each notices file is
# written with that release build's own GOOS and GOARCH, and its CGO_ENABLED wherever the release
# sets one, so the notices are the ones the release ships, and a module whose license cannot be
# determined fails the pull request before a release does. The listener's release build sets none,
# so its notices here are written with the default of the runner this script runs on, which on
# ubuntu-24.04-arm is not the release's (the loop below says why that leaves them the same).
#
# Writing notices loads packages without type-checking them, so the commands no other target
# compiles for every release target are compiled too, by Bazel before the test starts: `legion` for
# each of its targets, linked with the release's -X list, the darwin agent-secrets client, and every
# command of packages/envoy/infra/cmd for each envoy-infra target, each with cgo off, as their release
# builds set CGO_ENABLED=0. A compile error on one platform, or an -X the linker refuses, fails the
# pull request rather than the release after the merge. This script fails when a target list names a
# binary that was not built, or a binary was built that no list names, and when the go command that
# release-build-legion.sh's link mode runs is not the one legion was built as: CGO_ENABLED=0, the
# target's GOOS and GOARCH, and the -X list LEGION_RELEASE_LDFLAGS holds, which the target sets from
# the x_defs it links legion with.
#
# Run from anywhere:
#   LEGION_RELEASE_LDFLAGS=<-X list> .github/scripts/go-release-notices.sh <notices directory> <record>...
set -euo pipefail
shopt -s inherit_errexit

fail() {
  echo "::error::go-release-notices.sh: $1" >&2
  exit 1
}

if [ "${LEGION_NOTICES_BAZEL:-}" = 1 ]; then
  : "${TEST_TMPDIR:?Bazel sets TEST_TMPDIR}" "${TEST_SRCDIR:?Bazel sets TEST_SRCDIR}"
  export XDG_CACHE_HOME="$TEST_TMPDIR/notices-cache"
  mkdir -p "$TEST_TMPDIR/bin"
  printf '#!/bin/sh\necho "go-release-notices.sh: a go command ran the C compiler, and the notices compile no C" >&2\nexit 1\n' \
    > "$TEST_TMPDIR/bin/no-c-compiler"
  chmod +x "$TEST_TMPDIR/bin/no-c-compiler"
  export CC="$TEST_TMPDIR/bin/no-c-compiler"
  set -- "$TEST_TMPDIR/notices" "$@"
fi

notices=${1:-}
[ -n "$notices" ] || fail "needs the directory to write the notices into"
shift
# The directory and the records are resolved before the cd, so a relative path is the caller's, and
# the go commands below run from the repository root whatever directory the caller started this in.
mkdir -p "$notices"
notices=$(cd "$notices" && pwd)
declare -A built=()
for record in "$@"; do
  if [ "${LEGION_NOTICES_BAZEL:-}" = 1 ]; then record="$TEST_SRCDIR/$record"; fi
  [ -s "$record" ] || fail "no record of a built binary at $record"
  built[${record##*/}]=$(<"$record")
done
cd "$(dirname "$0")/../.."

if [ "${LEGION_NOTICES_BAZEL:-}" = 1 ]; then
  manifest="$TEST_SRCDIR/${LEGION_NOTICES_MANIFEST:?Bazel supplies the infra command manifest}"
  [ -s "$manifest" ] || fail "the infra command source manifest is missing or empty: $manifest"
  while IFS= read -r source; do
    [ -f "$source" ] || fail "infra command source $source is missing from the declared test inputs"
  done < "$manifest"
fi

legion=$(.github/scripts/release-push.sh legion-targets)
mapfile -t legion <<<"$legion"
arches=$(jq -r '.envoy[]' .github/go-release-targets.json) ||
  fail "could not read targets from .github/go-release-targets.json (.envoy)"
client_targets=$(jq -r '.["agent-secrets-client"][]' .github/agent-secrets-client-targets.json) ||
  fail "could not read targets from .github/agent-secrets-client-targets.json"
infra_targets=$(jq -r '.["envoy-infra"][]' .github/envoy-infra-targets.json) ||
  fail "could not read targets from .github/envoy-infra-targets.json"
infra_commands=
if [ -n "$infra_targets" ]; then
  infra_commands=$(go -C packages/envoy/infra list ./cmd/...)
fi

# The binaries the lists name, against the ones Bazel built.
expected=()
for target in "${legion[@]}"; do expected+=("legion_${target/\//_}"); done
for target in $client_targets; do expected+=("cipher_${target/\//_}"); done
for command in $infra_commands; do
  for target in $infra_targets; do expected+=("${command##*/}_${target/\//_}"); done
done
listed=$(printf '%s\n' "${expected[@]}" | LC_ALL=C sort -u)
have=$(printf '%s\n' "${!built[@]}" | sed '/^$/d' | LC_ALL=C sort -u)
missing=$(LC_ALL=C comm -23 <(printf '%s\n' "$listed") <(printf '%s\n' "$have") | sed '/^$/d')
unlisted=$(LC_ALL=C comm -13 <(printf '%s\n' "$listed") <(printf '%s\n' "$have") | sed '/^$/d')
if [ -n "$missing$unlisted" ]; then
  {
    echo "::error::go-release-notices.sh: the release binaries the target lists name and the ones built differ;" \
      "each needs its entry in .github/scripts/families/release.bzl (_LEGION_RELEASE_TARGETS," \
      "_AGENT_SECRETS_CLIENT_TARGETS, _ENVOY_INFRA_TARGETS and _RELEASE_BINARIES)"
    if [ -n "$missing" ]; then
      echo "listed, not built:"
      sed 's/^/  /' <<<"$missing"
    fi
    if [ -n "$unlisted" ]; then
      echo "built, listed nowhere:"
      sed 's/^/  /' <<<"$unlisted"
    fi
  } >&2
  exit 1
fi

# The go command release-build-legion.sh's link mode runs for each legion target, read by running
# the mode with a go of this script's own first on PATH, which records its environment and words, one
# a line, and builds nothing. Each must be the build of the binary Bazel linked for that target.
[ -n "${LEGION_RELEASE_LDFLAGS:-}" ] ||
  fail "LEGION_RELEASE_LDFLAGS is unset or empty: set it to the -X list legion's release binaries are linked with"
recorder=$(mktemp -d)
trap 'rm -rf "$recorder"' EXIT
cat > "$recorder/go" <<'GO'
#!/usr/bin/env bash
printf '%s\n' "CGO_ENABLED=${CGO_ENABLED-}" "GOOS=${GOOS-}" "GOARCH=${GOARCH-}" go "$@" > "$GO_RECORD"
GO
chmod +x "$recorder/go"
for target in "${legion[@]}"; do
  GO_RECORD=$recorder/command PATH="$recorder:$PATH" .github/scripts/release-build-legion.sh link "$target"
  runs=$(<"$recorder/command")
  built_as=$(printf '%s\n' CGO_ENABLED=0 "GOOS=${target%/*}" "GOARCH=${target#*/}" go -C packages/daemon build \
    -buildvcs=false -ldflags "$LEGION_RELEASE_LDFLAGS" -o /dev/null ./cmd/legion)
  if [ "$runs" != "$built_as" ]; then
    {
      echo "::error::go-release-notices.sh: release-build-legion.sh link $target runs a go command that" \
        "legion_${target/\//_} is not built as; change legion_release, _LEGION_RELEASE_X_DEFS or the" \
        "release targets in .github/scripts/families/release.bzl to build what the release builds"
      echo "release-build-legion.sh link $target runs, one word a line:"
      sed 's/^/  /' <<<"$runs"
      echo "legion_${target/\//_} is built as:"
      sed 's/^/  /' <<<"$built_as"
    } >&2
    exit 1
  fi
done

# One subshell per release target: the GOOS, GOARCH and CGO_ENABLED it exports, and the cd below,
# end with it, so no target's environment reaches the next. The notices script is run from inside
# its module: it reads the module of the directory it runs in (`go list -m`, and go-licenses over
# the packages it is given), and takes no -C.
for target in "${legion[@]}"; do
  (
    export CGO_ENABLED=0 GOOS="${target%/*}" GOARCH="${target#*/}"
    cd packages/daemon
    ../../scripts/go-third-party-notices.sh "$notices/legion-${target%/*}-${target#*/}" ./cmd/legion
  )
done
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
    # listener itself is compiled in the release's own mode by //packages/envoy:pack_envoy_binaries,
    # which runs on an x86_64 runner for that reason.
    ../../scripts/go-third-party-notices.sh "$notices/legion-envoy-$arch" ./cmd/listener
    export CGO_ENABLED=0
    ../../scripts/go-third-party-notices.sh "$notices/agent-secrets-$arch" ./cmd/cipher ./cmd/cipher-helper
  )
done
for target in $client_targets; do
  (
    export CGO_ENABLED=0 GOOS="${target%/*}" GOARCH="${target#*/}"
    cd packages/envoy
    ../../scripts/go-third-party-notices.sh "$notices/agent-secrets-${target%/*}-${target#*/}" ./cmd/cipher
  )
done
for target in $infra_targets; do
  (
    export CGO_ENABLED=0 GOOS="${target%/*}" GOARCH="${target#*/}"
    cd packages/envoy/infra
    ../../../scripts/go-third-party-notices.sh "$notices/pulumi-resource-envoy-infra-${target%/*}-${target#*/}" ./cmd/pulumi-resource-envoy-infra
    ../../../scripts/go-third-party-notices.sh "$notices/envoy-infra-${target%/*}-${target#*/}" ./cmd/envoy-infra
  )
done
for name in $have; do echo "$name sha256:${built[$name]}"; done
wc -l "$notices"/*
