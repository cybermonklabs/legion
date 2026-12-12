#!/usr/bin/env bash
# Exercise setup-bazel's host go (host-go.sh) with a stand-in bazel and a stand-in Go SDK under a
# stand-in output base: the SDK of the version go.work names becomes the host go (GOTOOLCHAIN=local,
# the SDK's bin and the GOPATH bin on PATH, the version as the step output go-version), and each
# broken copy fails naming what it found: a missing SDK, a go of another version, a query that names
# no file or two, a query or an info that fails, a GOROOT whose go is another one, and a go.work
# with no version.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
host_go="$script_dir/host-go.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/../../scripts/test-lib.sh"

SDK_PATH=external/rules_go++go_sdk+main___download_0_linux_amd64/bin/go

# A stand-in bazel: cquery prints $STUB_FILES and exits $STUB_CQUERY_STATUS, and records its
# arguments and whether the OIDC request reached it; info prints $STUB_OUTPUT_BASE and exits
# $STUB_INFO_STATUS.
mkdir -p "$work/bin"
cat > "$work/bin/bazel" <<'SH'
#!/usr/bin/env bash
case "${1:-}" in
  cquery)
    printf '%s\n' "$*" >> "$STUB_CALLS"
    printf 'oidc=%s\n' "${ACTIONS_ID_TOKEN_REQUEST_TOKEN:-unset}" >> "$STUB_CALLS"
    [ -n "$STUB_FILES" ] && printf '%s\n' "$STUB_FILES"
    exit "${STUB_CQUERY_STATUS:-0}"
    ;;
  info)
    printf '%s\n' "$*" >> "$STUB_CALLS"
    printf '%s\n' "$STUB_OUTPUT_BASE"
    exit "${STUB_INFO_STATUS:-0}"
    ;;
esac
echo "stand-in bazel: unexpected $*" >&2
exit 2
SH
chmod +x "$work/bin/bazel"

# sdk <dir> <GOVERSION> [GOROOT]: a stand-in go at <dir>/$SDK_PATH that answers go env.
sdk() {
  local base=$1 version=$2 root=${3:-}
  local go="$base/$SDK_PATH"
  mkdir -p "${go%/*}"
  [ -n "$root" ] || root=${go%/bin/go}
  cat > "$go" <<SH
#!/usr/bin/env bash
[ "\${GOTOOLCHAIN:-}" = local ] || { echo "stand-in go: GOTOOLCHAIN is '\${GOTOOLCHAIN:-}', not local" >&2; exit 3; }
case "\$1 \$2" in
  "env GOVERSION") echo "$version" ;;
  "env GOROOT") echo "$root" ;;
  "env GOPATH") echo "$base/gopath" ;;
  *) echo "stand-in go: unexpected \$*" >&2; exit 2 ;;
esac
SH
  chmod +x "$go"
}

# run <case> <go.work text> [VAR=value ...]: host-go.sh in a fresh checkout and runner files, its
# output in $out and its status in $status.
run() {
  local name=$1 gowork=$2
  shift 2
  dir="$work/$name"
  mkdir -p "$dir/checkout"
  [ "$gowork" = none ] || printf '%s' "$gowork" > "$dir/checkout/go.work"
  : > "$dir/env" ; : > "$dir/path" ; : > "$dir/output" ; : > "$dir/calls"
  status=0
  out=$(env PATH="$work/bin:$PATH" GITHUB_WORKSPACE="$dir/checkout" GITHUB_ENV="$dir/env" \
    GITHUB_PATH="$dir/path" GITHUB_OUTPUT="$dir/output" STUB_CALLS="$dir/calls" \
    STUB_OUTPUT_BASE="$dir/base" STUB_FILES="$SDK_PATH" ACTIONS_ID_TOKEN_REQUEST_TOKEN=secret \
    ACTIONS_ID_TOKEN_REQUEST_URL=https://example.invalid "$@" bash "$host_go" 2>&1) || status=$?
}

GOWORK=$'go 1.27.3\n\nuse (\n\t./packages/daemon\n)\n'

echo "case: the SDK of go.work's version becomes the host go"
dir="$work/good"
sdk "$dir/base" go1.27.3
run good "$GOWORK"
check "it passes" "$(is "$status" 0)"
check "GOTOOLCHAIN=local is the job's" "$(is "$(cat "$dir/env")" GOTOOLCHAIN=local)"
check "the SDK's bin, then the GOPATH bin, go onto PATH" \
  "$(is "$(cat "$dir/path")" "$dir/base/${SDK_PATH%/go}"$'\n'"$dir/base/gopath/bin")"
check "the GOPATH bin exists" "$([ -d "$dir/base/gopath/bin" ] && echo true || echo false)"
check "its version is the output go-version, as setup-go gives it" "$(is "$(cat "$dir/output")" go-version=1.27.3)"
check "it queries rules_go's go_bin_for_host with --config=ci" \
  "$(contains "$(cat "$dir/calls")" '^cquery --config=ci --output=files @rules_go//go/tools/go_bin_runner:go_bin_for_host$')"
check "and reads the output base with --config=ci" "$(contains "$(cat "$dir/calls")" '^info --config=ci output_base$')"
check "no OIDC request reaches Bazel" "$(is "$(grep '^oidc=' "$dir/calls")" oidc=unset)"
check "it says which go it put on PATH" "$(contains "$out" "^setup-bazel: host go go1.27.3 from Bazel's Go SDK at $dir/base/")"

echo "case: go.work's toolchain line wins over its go line, as rules_go reads it"
dir="$work/toolchain"
sdk "$dir/base" go1.27.4
run toolchain $'go 1.27.0\n\ntoolchain go1.27.4\n'
check "it passes" "$(is "$status" 0)"
check "the output go-version is the toolchain's" "$(is "$(cat "$dir/output")" go-version=1.27.4)"

echo "case: a missing SDK fails, naming the go the query named"
run missing "$GOWORK"
dir="$work/missing"
check "it fails" "$(is "$status" 1)"
check "naming the path" "$(contains "$out" "^::error::setup-bazel host-go: Bazel's Go SDK names $dir/base/$SDK_PATH as its go, which is no executable go$")"
check "and writes nothing for the job" "$(is "$(cat "$dir/env" "$dir/path" "$dir/output")" '')"

echo "case: an SDK of another version fails, naming both versions"
dir="$work/wrong"
sdk "$dir/base" go1.26.7
run wrong "$GOWORK"
check "it fails" "$(is "$status" 1)"
check "naming the SDK's version and go.work's" "$(contains "$out" "^::error::setup-bazel host-go: Bazel's Go SDK at $dir/base/$SDK_PATH is go1.26.7, and go.work names go1.27.3$")"
check "and writes nothing for the job" "$(is "$(cat "$dir/env" "$dir/path" "$dir/output")" '')"

echo "case: a query that names no file fails, saying it named none"
run none "$GOWORK" STUB_FILES=
check "it fails" "$(is "$status" 1)"
check "naming no file" "$(contains "$out" "^::error::setup-bazel host-go: bazel cquery of @rules_go//go/tools/go_bin_runner:go_bin_for_host named no file, not the one go of Bazel's Go SDK$")"

echo "case: a query that names two files fails, naming both"
run two "$GOWORK" STUB_FILES=$'external/a/bin/go\nexternal/b/bin/go'
check "it fails" "$(is "$status" 1)"
check "naming both" "$(contains "$out" "named 2 files ('external/a/bin/go', 'external/b/bin/go'), not the one go")"

echo "case: a query that names a file other than a go fails, naming it"
dir="$work/notgo"
mkdir -p "$dir/base/external/a/bin" && printf '#!/bin/sh\n' > "$dir/base/external/a/bin/gofmt" && chmod +x "$dir/base/external/a/bin/gofmt"
run notgo "$GOWORK" STUB_FILES=external/a/bin/gofmt
check "it fails" "$(is "$status" 1)"
check "naming it" "$(contains "$out" "names $dir/base/external/a/bin/gofmt as its go, which is no executable go$")"

echo "case: a failed query fails the step"
dir="$work/cquery"
sdk "$dir/base" go1.27.3
run cquery "$GOWORK" STUB_CQUERY_STATUS=1
check "it fails" "$(is "$status" 1)"
check "naming the query" "$(contains "$out" '^::error::setup-bazel host-go: bazel cquery of @rules_go//go/tools/go_bin_runner:go_bin_for_host failed')"

echo "case: a failed info fails the step"
dir="$work/info"
sdk "$dir/base" go1.27.3
run info "$GOWORK" STUB_INFO_STATUS=1
check "it fails" "$(is "$status" 1)"
check "naming the info" "$(contains "$out" '^::error::setup-bazel host-go: bazel info output_base failed')"

echo "case: a go whose GOROOT holds another go fails"
dir="$work/goroot"
sdk "$dir/base" go1.27.3 "$work/elsewhere"
run goroot "$GOWORK"
check "it fails" "$(is "$status" 1)"
check "naming the GOROOT" "$(contains "$out" "env GOROOT is $work/elsewhere, whose bin/go is not $dir/base/$SDK_PATH$")"

echo "case: a go.work with no Go version fails before Bazel runs"
run noversion $'use ./packages/daemon\n'
check "it fails" "$(is "$status" 1)"
check "naming go.work" "$(contains "$out" '^::error::setup-bazel host-go: go.work names no Go version in a toolchain or go line$')"
check "Bazel never ran" "$(is "$(cat "$work/noversion/calls")" '')"

echo "case: a checkout with no go.work fails"
run nowork none
check "it fails" "$(is "$status" 1)"
check "naming the missing go.work" "$(contains "$out" "^::error::setup-bazel host-go: the checkout has no go.work")"

summary "setup-bazel's host go comes from Bazel's Go SDK of go.work's version, and each broken copy fails by name"
