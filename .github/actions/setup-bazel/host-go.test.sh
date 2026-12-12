#!/usr/bin/env bash
# Exercise setup-bazel's host go (host-go.sh) with a stand-in bazel and a stand-in Go SDK under a
# stand-in output base: the SDK that rules_go's go_host_compatible_sdk_label names, of the version
# go.work names, becomes the host go (GOTOOLCHAIN=local, the SDK's bin and the GOPATH bin on PATH,
# the version as the step output go-version), every Bazel command is a `mod`, `fetch` or `info`,
# which analyse no target, with no startup option of its own (setup-bazel's ~/.bazelrc gives the
# job's), and each broken copy fails naming what it found: a repository map that fails or names no
# repository it should, a fetch or an info that fails, a missing defs.bzl or one that names no SDK,
# a missing SDK, a go of another version, a GOROOT whose go is another one, and a go.work with no
# version.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
host_go="$script_dir/host-go.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/../../scripts/test-lib.sh"

RULES_GO=rules_go+
LABEL_REPO=rules_go++go_sdk+go_host_compatible_sdk_label
SDK_NAME=main___download_0_linux_amd64
SDK_REPO=rules_go++go_sdk+main___download_0_linux_amd64

# A stand-in bazel. It records each call, all its words, and whether the OIDC
# request reached it. `mod ... dump_repo_mapping <repo>` prints the map that $STUB_MAP_<n> holds
# for the main repository (n=main), rules_go (n=rules_go) and the label repository (n=label), or
# fails where $STUB_MAP_FAIL names that n. `fetch --repo=@@<repo>` writes the label repository's
# defs.bzl ($STUB_DEFS; none where $STUB_DEFS is the word none) or leaves the SDK repository as
# the case made it, and fails where $STUB_FETCH_FAIL names <repo>. `info output_base` prints
# $STUB_OUTPUT_BASE and exits $STUB_INFO_STATUS.
mkdir -p "$work/bin"
cat > "$work/bin/bazel" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$STUB_CALLS"
printf 'oidc=%s\n' "${ACTIONS_ID_TOKEN_REQUEST_TOKEN:-unset}" >> "$STUB_CALLS"
while [ $# -gt 0 ] && [[ $1 == --* ]]; do shift; done
command=${1:-}
shift || true
case "$command" in
  mod)
    repo=${*: -1}
    case "$repo" in
      '') n=main ;;
      rules_go+) n=rules_go ;;
      rules_go++go_sdk+go_host_compatible_sdk_label) n=label ;;
      *) echo "stand-in bazel: no map for '$repo'" >&2; exit 2 ;;
    esac
    [ "${STUB_MAP_FAIL:-}" != "$n" ] || { echo "ERROR: stand-in mod fails for $n" >&2; exit 2; }
    var="STUB_MAP_$n"
    printf '%s\n' "${!var}"
    ;;
  fetch)
    repo=
    for argument; do [[ $argument == --repo=@@* ]] && repo=${argument#--repo=@@}; done
    [ "${STUB_FETCH_FAIL:-}" != "$repo" ] || { echo "ERROR: stand-in fetch fails for $repo" >&2; exit 1; }
    if [ "$repo" = rules_go++go_sdk+go_host_compatible_sdk_label ] && [ "$STUB_DEFS" != none ]; then
      mkdir -p "$STUB_OUTPUT_BASE/external/$repo"
      printf '%s\n' "$STUB_DEFS" > "$STUB_OUTPUT_BASE/external/$repo/defs.bzl"
    fi
    ;;
  info)
    printf '%s\n' "$STUB_OUTPUT_BASE"
    exit "${STUB_INFO_STATUS:-0}"
    ;;
  *)
    echo "stand-in bazel: unexpected command $command" >&2
    exit 2
    ;;
esac
SH
chmod +x "$work/bin/bazel"

# sdk <base> <GOVERSION> [GOROOT]: a stand-in go at <base>/external/$SDK_REPO/bin/go that answers
# go env.
sdk() {
  local base=$1 version=$2 root=${3:-}
  local go="$base/external/$SDK_REPO/bin/go"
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

MAP_MAIN='{"bazel_tools":"bazel_tools","rules_go":"rules_go+","gazelle":"gazelle+"}'
MAP_RULES_GO='{"go_default_sdk":"rules_go++go_sdk+go_default_sdk","go_host_compatible_sdk_label":"rules_go++go_sdk+go_host_compatible_sdk_label"}'
MAP_LABEL='{"go_default_sdk":"rules_go++go_sdk+go_default_sdk","main___download_0_linux_amd64":"rules_go++go_sdk+main___download_0_linux_amd64"}'
DEFS=$'\nHOST_COMPATIBLE_SDK = Label("@main___download_0_linux_amd64//:host_compatible_root_file")'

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
    STUB_OUTPUT_BASE="$dir/base" STUB_MAP_main="$MAP_MAIN" STUB_MAP_rules_go="$MAP_RULES_GO" \
    STUB_MAP_label="$MAP_LABEL" STUB_DEFS="$DEFS" ACTIONS_ID_TOKEN_REQUEST_TOKEN=secret \
    ACTIONS_ID_TOKEN_REQUEST_URL=https://example.invalid "$@" bash "$host_go" 2>&1) || status=$?
}

GOWORK=$'go 1.27.3\n\nuse (\n\t./packages/daemon\n)\n'
calls() { grep -v '^oidc=' "$dir/calls"; }

echo "case: the host-compatible SDK of go.work's version becomes the host go"
dir="$work/good"
sdk "$dir/base" go1.27.3
run good "$GOWORK"
check "it passes" "$(is "$status" 0)"
check "GOTOOLCHAIN=local is the job's" "$(is "$(cat "$dir/env")" GOTOOLCHAIN=local)"
check "the SDK's bin, then the GOPATH bin, go onto PATH" \
  "$(is "$(cat "$dir/path")" "$dir/base/external/$SDK_REPO/bin"$'\n'"$dir/base/gopath/bin")"
check "the GOPATH bin exists" "$([ -d "$dir/base/gopath/bin" ] && echo true || echo false)"
check "its version is the output go-version, as setup-go gives it" "$(is "$(cat "$dir/output")" go-version=1.27.3)"
check "it maps rules_go, then its label repository, then the SDK's name" \
  "$(is "$(calls | grep ' dump_repo_mapping')" "mod --lockfile_mode=error dump_repo_mapping "$'\n'"mod --lockfile_mode=error dump_repo_mapping $RULES_GO"$'\n'"mod --lockfile_mode=error dump_repo_mapping $LABEL_REPO")"
check "it fetches the label repository and the SDK, with --config=ci" \
  "$(is "$(calls | grep '^fetch')" "fetch --config=ci --repo=@@$LABEL_REPO"$'\n'"fetch --config=ci --repo=@@$SDK_REPO")"
check "and reads the output base with --config=ci" "$(contains "$(calls)" '^info --config=ci output_base$')"
check "it runs only mod, fetch and info, which analyse no target, with no startup option of its own" \
  "$(is "$(calls | grep -cvE '^(mod|fetch|info) ')" 0)"
check "no OIDC request reaches Bazel" "$(is "$(grep '^oidc=' "$dir/calls" | sort -u)" oidc=unset)"
check "it says which go it put on PATH" "$(contains "$out" "^setup-bazel: host go go1.27.3 from Bazel's Go SDK at $dir/base/external/$SDK_REPO, in ")"

echo "case: go.work's toolchain line wins over its go line, as rules_go reads it"
dir="$work/toolchain"
sdk "$dir/base" go1.27.4
run toolchain $'go 1.27.0\n\ntoolchain go1.27.4\n'
check "it passes" "$(is "$status" 0)"
check "the output go-version is the toolchain's" "$(is "$(cat "$dir/output")" go-version=1.27.4)"

echo "case: a repository map that fails fails the step, naming the repository"
dir="$work/mapfail"
sdk "$dir/base" go1.27.3
run mapfail "$GOWORK" STUB_MAP_FAIL=rules_go
check "it fails" "$(is "$status" 1)"
check "naming the map" "$(contains "$out" "^::error::setup-bazel host-go: bazel mod dump_repo_mapping '$RULES_GO' failed")"
check "and writes nothing for the job" "$(is "$(cat "$dir/env" "$dir/path" "$dir/output")" '')"

echo "case: a main repository that maps no rules_go fails"
dir="$work/norulesgo"
run norulesgo "$GOWORK" STUB_MAP_main='{"bazel_tools":"bazel_tools"}'
check "it fails" "$(is "$status" 1)"
check "naming rules_go" "$(contains "$out" "^::error::setup-bazel host-go: the repository map of 'the main repository' names no rules_go$")"

echo "case: a rules_go that maps no label repository fails"
dir="$work/nolabel"
run nolabel "$GOWORK" STUB_MAP_rules_go='{"go_default_sdk":"rules_go++go_sdk+go_default_sdk"}'
check "it fails" "$(is "$status" 1)"
check "naming go_host_compatible_sdk_label" "$(contains "$out" "names no go_host_compatible_sdk_label$")"

echo "case: a fetch that fails fails the step, naming the repository"
dir="$work/fetchfail"
sdk "$dir/base" go1.27.3
run fetchfail "$GOWORK" STUB_FETCH_FAIL="$SDK_REPO"
check "it fails" "$(is "$status" 1)"
check "naming the fetch" "$(contains "$out" "^::error::setup-bazel host-go: bazel fetch --repo=@@$SDK_REPO failed")"

echo "case: a failed info fails the step"
dir="$work/info"
sdk "$dir/base" go1.27.3
run info "$GOWORK" STUB_INFO_STATUS=1
check "it fails" "$(is "$status" 1)"
check "naming the info" "$(contains "$out" '^::error::setup-bazel host-go: bazel info output_base failed')"

echo "case: a defs.bzl that names no SDK fails, naming the file"
dir="$work/nodefs"
run nodefs "$GOWORK" STUB_DEFS='HOST_COMPATIBLE_SDK = None'
check "it fails" "$(is "$status" 1)"
check "naming defs.bzl" "$(contains "$out" "^::error::setup-bazel host-go: $dir/base/external/$LABEL_REPO/defs.bzl names no host-compatible Go SDK$")"

echo "case: a fetch that leaves no defs.bzl fails, naming the file"
dir="$work/nodefsfile"
run nodefsfile "$GOWORK" STUB_DEFS=none
check "it fails" "$(is "$status" 1)"
check "naming the missing defs.bzl" "$(contains "$out" "^::error::setup-bazel host-go: bazel fetch --repo=@@$LABEL_REPO left no $dir/base/external/$LABEL_REPO/defs.bzl$")"

echo "case: a label repository whose map lacks the SDK it names fails"
dir="$work/nosdkmap"
run nosdkmap "$GOWORK" STUB_MAP_label='{"go_default_sdk":"rules_go++go_sdk+go_default_sdk"}'
check "it fails" "$(is "$status" 1)"
check "naming the SDK" "$(contains "$out" "names no $SDK_NAME$")"

echo "case: a missing SDK fails, naming the go it looked for"
run missing "$GOWORK"
dir="$work/missing"
check "it fails" "$(is "$status" 1)"
check "naming the path" "$(contains "$out" "^::error::setup-bazel host-go: Bazel's Go SDK $SDK_REPO holds no executable bin/go at $dir/base/external/$SDK_REPO/bin/go$")"
check "and writes nothing for the job" "$(is "$(cat "$dir/env" "$dir/path" "$dir/output")" '')"

echo "case: an SDK of another version fails, naming both versions"
dir="$work/wrong"
sdk "$dir/base" go1.26.7
run wrong "$GOWORK"
check "it fails" "$(is "$status" 1)"
check "naming the SDK's version and go.work's" "$(contains "$out" "^::error::setup-bazel host-go: Bazel's Go SDK at $dir/base/external/$SDK_REPO/bin/go is go1.26.7, and go.work names go1.27.3$")"
check "and writes nothing for the job" "$(is "$(cat "$dir/env" "$dir/path" "$dir/output")" '')"

echo "case: a go whose GOROOT holds another go fails"
dir="$work/goroot"
sdk "$dir/base" go1.27.3 "$work/elsewhere"
run goroot "$GOWORK"
check "it fails" "$(is "$status" 1)"
check "naming the GOROOT" "$(contains "$out" "env GOROOT is $work/elsewhere, whose bin/go is not $dir/base/external/$SDK_REPO/bin/go$")"

echo "case: a go.work with no Go version fails before Bazel runs"
run noversion $'use ./packages/daemon\n'
check "it fails" "$(is "$status" 1)"
check "naming go.work" "$(contains "$out" '^::error::setup-bazel host-go: go.work names no Go version in a toolchain or go line$')"
check "Bazel never ran" "$(is "$(cat "$work/noversion/calls")" '')"

echo "case: a checkout with no go.work fails"
run nowork none
check "it fails" "$(is "$status" 1)"
check "naming the missing go.work" "$(contains "$out" "^::error::setup-bazel host-go: the checkout has no go.work")"

summary "setup-bazel's host go comes from rules_go's host-compatible Go SDK of go.work's version, with no analysis, and each broken copy fails by name"
