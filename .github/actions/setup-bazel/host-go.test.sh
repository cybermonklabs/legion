#!/usr/bin/env bash
# Exercise setup-bazel's host go (host-go.sh) with a stand-in bazel and a stand-in Go SDK under a
# stand-in output base, and the Go version the jobs' cache keys read (go-version.sh). The SDK that
# rules_go's go_host_compatible_sdk_label names exists only once the stand-in fetched it, and
# becomes the host go: GOTOOLCHAIN=local, GOROOT as its repository's path under the output base
# (also where that path is a link into a repository contents cache), and its bin and the GOPATH bin
# on PATH. Every Bazel command is a `mod`, `fetch` or `info`, which analyse no target, with no
# startup option of its own. Each broken copy fails naming what it found: a repository map that
# fails or names no repository it should, a fetch or an info that fails, a missing defs.bzl or one
# that names no SDK, a missing SDK, a go of another version, a GOROOT whose go is another one, and
# a go.work with no version or one with no patch number.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
host_go="$script_dir/host-go.sh"
go_version="$script_dir/go-version.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh disable=SC1091
source "$script_dir/../../scripts/test-lib.sh"

RULES_GO=rules_go+
LABEL_REPO=rules_go++go_sdk+go_host_compatible_sdk_label
SDK_NAME=main___download_0_linux_amd64
SDK_REPO=rules_go++go_sdk+main___download_0_linux_amd64

# A stand-in bazel. It records each call, all its words, and whether the OIDC request reached it.
# `mod ... dump_repo_mapping <repo>` prints the map that $STUB_MAP_<n> holds for the main
# repository (n=main), rules_go (n=rules_go) and the label repository (n=label), or fails where
# $STUB_MAP_FAIL names that n. `fetch --repo=@@<repo>` writes the label repository's defs.bzl
# ($STUB_DEFS; none where $STUB_DEFS is the word none), or moves the SDK that sdk() staged under
# $STUB_OUTPUT_BASE/staged into external/ (behind a link from a contents cache directory where
# $STUB_CONTENTS_CACHE is set), and fails where $STUB_FETCH_FAIL names <repo>. `info output_base`
# prints $STUB_OUTPUT_BASE and exits $STUB_INFO_STATUS.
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
    elif [ -d "$STUB_OUTPUT_BASE/staged/$repo" ]; then
      mkdir -p "$STUB_OUTPUT_BASE/external"
      if [ -n "${STUB_CONTENTS_CACHE:-}" ]; then
        mkdir -p "$STUB_CONTENTS_CACHE"
        mv "$STUB_OUTPUT_BASE/staged/$repo" "$STUB_CONTENTS_CACHE/entry"
        ln -s "$STUB_CONTENTS_CACHE/entry" "$STUB_OUTPUT_BASE/external/$repo"
      else
        mv "$STUB_OUTPUT_BASE/staged/$repo" "$STUB_OUTPUT_BASE/external/$repo"
      fi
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

# sdk <base> <GOVERSION> [GOROOT]: stage a stand-in Go SDK under <base>/staged/$SDK_REPO, which
# the stand-in bazel's fetch moves to <base>/external/$SDK_REPO. Its go answers go env; its GOROOT
# is the resolved directory of its own executable, as a real go's is, unless [GOROOT] names another.
sdk() {
  local base=$1 version=$2 root=${3:-}
  local go="$base/staged/$SDK_REPO/bin/go" answer
  mkdir -p "${go%/*}"
  # shellcheck disable=SC2016 # the generated go expands $self when it runs
  answer='echo "${self%/bin/go}"'
  [ -z "$root" ] || answer="echo '$root'"
  cat > "$go" <<SH
#!/usr/bin/env bash
[ "\${GOTOOLCHAIN:-}" = local ] || { echo "stand-in go: GOTOOLCHAIN is '\${GOTOOLCHAIN:-}', not local" >&2; exit 3; }
self=\$(readlink -f "\$0")
case "\$1 \$2" in
  "env GOVERSION") echo "$version" ;;
  "env GOROOT") $answer ;;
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
  : > "$dir/env" ; : > "$dir/path" ; : > "$dir/calls"
  status=0
  out=$(env PATH="$work/bin:$PATH" GITHUB_WORKSPACE="$dir/checkout" GITHUB_ENV="$dir/env" \
    GITHUB_PATH="$dir/path" STUB_CALLS="$dir/calls" \
    STUB_OUTPUT_BASE="$dir/base" STUB_MAP_main="$MAP_MAIN" STUB_MAP_rules_go="$MAP_RULES_GO" \
    STUB_MAP_label="$MAP_LABEL" STUB_DEFS="$DEFS" ACTIONS_ID_TOKEN_REQUEST_TOKEN=secret \
    ACTIONS_ID_TOKEN_REQUEST_URL=https://example.invalid "$@" bash "$host_go" 2>&1) || status=$?
}

GOWORK=$'go 1.27.3\n\nuse (\n\t./packages/daemon\n)\n'
calls() { grep -v '^oidc=' "$dir/calls"; }
written() { cat "$dir/env" "$dir/path"; }
# env_records: $dir/env's NAME<<delimiter records (.github/scripts/ci-file-command.sh) as NAME=value
# lines. A line outside a record prints as `unframed: <line>`, so a plain write fails each check.
env_records() {
  awk 'd == "" && /^[A-Za-z_][A-Za-z0-9_]*<<ghadelimiter_[0-9a-f]+$/ {
         i = index($0, "<<"); n = substr($0, 1, i - 1); d = substr($0, i + 2); v = ""; c = 0; next }
       d != "" && $0 == d { print n "=" v; d = ""; next }
       d != "" { v = c++ ? v "\n" $0 : $0; next }
       { print "unframed: " $0 }' "$dir/env"
}

echo "case: the fetched host-compatible SDK of go.work's version becomes the host go"
dir="$work/good"
sdk "$dir/base" go1.27.3
run good "$GOWORK"
check "it passes" "$(is "$status" 0)"
check "GOTOOLCHAIN=local and the SDK's repository path as GOROOT are the job's" \
  "$(is "$(env_records)" "GOTOOLCHAIN=local"$'\n'"GOROOT=$dir/base/external/$SDK_REPO")"
check "the SDK's bin, then the GOPATH bin, go onto PATH" \
  "$(is "$(cat "$dir/path")" "$dir/base/external/$SDK_REPO/bin"$'\n'"$dir/base/gopath/bin")"
check "the GOPATH bin exists" "$([ -d "$dir/base/gopath/bin" ] && echo true || echo false)"
check "it runs only mod, fetch and info, which analyse no target, with no startup option of its own" \
  "$(is "$(calls | grep -cvE '^(mod|fetch|info) ')" 0)"
check "no OIDC request reaches Bazel" "$(is "$(grep '^oidc=' "$dir/calls" | sort -u)" oidc=unset)"

echo "case: an SDK repository that links into a repository contents cache keeps its path as GOROOT"
dir="$work/contents"
sdk "$dir/base" go1.27.3
run contents "$GOWORK" STUB_CONTENTS_CACHE="$work/contents/cache"
check "it passes" "$(is "$status" 0)"
check "GOROOT is the repository's path under the output base, not the cache entry it resolves to" \
  "$(contains "$(env_records)" "^GOROOT=$dir/base/external/$SDK_REPO\$")"
check "and so is the PATH entry" "$(contains "$(cat "$dir/path")" "^$dir/base/external/$SDK_REPO/bin\$")"

echo "case: go.work's toolchain line wins over its go line, as rules_go reads it"
dir="$work/toolchain"
sdk "$dir/base" go1.27.4
run toolchain $'go 1.27.0\n\ntoolchain go1.27.4\n'
check "it passes with the toolchain's SDK" "$(is "$status" 0)"

echo "case: a repository map that fails fails the step, naming the repository"
dir="$work/mapfail"
sdk "$dir/base" go1.27.3
run mapfail "$GOWORK" STUB_MAP_FAIL=rules_go
check "it fails" "$(is "$status" 1)"
check "naming the map" "$(contains "$out" "^::error::setup-bazel host-go: bazel mod dump_repo_mapping '$RULES_GO' failed")"
check "and writes nothing for the job" "$(is "$(written)" '')"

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

echo "case: a fetch of the SDK that fails fails the step, naming the repository"
dir="$work/fetchfail"
sdk "$dir/base" go1.27.3
run fetchfail "$GOWORK" STUB_FETCH_FAIL="$SDK_REPO"
check "it fails" "$(is "$status" 1)"
check "naming the fetch" "$(contains "$out" "^::error::setup-bazel host-go: bazel fetch --repo=@@$SDK_REPO failed")"
check "and writes nothing for the job" "$(is "$(written)" '')"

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
check "and writes nothing for the job" "$(is "$(written)" '')"

echo "case: an SDK of another version fails, naming both versions"
dir="$work/wrong"
sdk "$dir/base" go1.26.7
run wrong "$GOWORK"
check "it fails" "$(is "$status" 1)"
check "naming the SDK's version and go.work's" "$(contains "$out" "^::error::setup-bazel host-go: Bazel's Go SDK at $dir/base/external/$SDK_REPO/bin/go is go1.26.7, and go.work names go1.27.3$")"
check "and writes nothing for the job" "$(is "$(written)" '')"

echo "case: a go whose GOROOT holds another go fails"
dir="$work/goroot"
sdk "$dir/base" go1.27.3 "$work/elsewhere"
run goroot "$GOWORK"
check "it fails" "$(is "$status" 1)"
check "naming the GOROOT" "$(contains "$out" "env GOROOT is $work/elsewhere, whose bin/go is not $dir/base/external/$SDK_REPO/bin/go$")"

echo "case: a go.work with no Go version fails before Bazel runs"
run noversion $'use ./packages/daemon\n'
check "it fails" "$(is "$status" 1)"
check "naming go.work" "$(contains "$out" "^::error::go-version: $work/noversion/checkout/go.work names no Go version in a toolchain or go line$")"
check "Bazel never ran" "$(is "$(cat "$work/noversion/calls")" '')"

echo "case: a checkout with no go.work fails"
run nowork none
check "it fails" "$(is "$status" 1)"
check "naming the missing go.work" "$(contains "$out" "^::error::go-version: there is no $work/nowork/checkout/go.work")"

# version <case> <go.work text>: go-version.sh --output in a fresh checkout, its output in $out,
# its status in $status and what it wrote to the step's outputs in $outputs.
version() {
  local name=$1 gowork=$2
  dir="$work/version-$name"
  mkdir -p "$dir/checkout"
  printf '%s' "$gowork" > "$dir/checkout/go.work"
  : > "$dir/output"
  status=0
  out=$(env GITHUB_WORKSPACE="$dir/checkout" GITHUB_OUTPUT="$dir/output" bash "$go_version" --output 2>&1) || status=$?
  outputs=$(cat "$dir/output")
}

echo "case: the keys' Go version is go.work's, in setup-go's go-version form"
version go "$GOWORK"
check "it passes" "$(is "$status" 0)"
check "the output go-version is 1.27.3, as setup-go gives it" "$(is "$outputs" go-version=1.27.3)"

echo "case: the keys' Go version takes go.work's toolchain line first"
version toolchain $'go 1.27.0\n\ntoolchain go1.27.4\n'
check "the output go-version is the toolchain's" "$(is "$outputs" go-version=1.27.4)"

echo "case: a go.work version with no patch number fails, writing no output"
version nopatch $'go 1.27\n'
check "it fails" "$(is "$status" 1)"
check "naming the version" "$(contains "$out" "^::error::go-version: $dir/checkout/go.work names Go 1.27, which has no patch number$")"
check "and writes no output" "$(is "$outputs" '')"

echo "case: a release candidate has no patch number either"
version rc $'go 1.28rc1\n'
check "it fails" "$(is "$status" 1)"
check "and writes no output" "$(is "$outputs" '')"

summary "setup-bazel's host go comes from rules_go's host-compatible Go SDK of go.work's version, with no analysis, the keys' Go version is go.work's, and each broken copy fails by name"
