#!/usr/bin/env bash
# gazelle-tools.sh: the key names each thing that Gazelle's programs are built from, `keep` leaves their
# entry alone in Bazel's repo contents cache, and the action restores what the workflow saves.
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
setup=$script_dir/../actions/setup-bazel
work=$(mktemp -d)
trap 'chmod -R u+w "$work"; rm -rf "$work"' EXIT

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../bazel/sh/test-lib.sh"

export GITHUB_WORKSPACE="$work/checkout"
mkdir -p "$GITHUB_WORKSPACE/bazel/patches"
write() {
  printf 'bazel_dep(name = "rules_go", version = "1.0.0")\nbazel_dep(name = "gazelle", version = "0.5.0")\n' > "$GITHUB_WORKSPACE/MODULE.bazel"
  printf 'go 1.27.0\n\ntoolchain go1.27.5\n' > "$GITHUB_WORKSPACE/go.work"
  printf '8.9.0\n' > "$GITHUB_WORKSPACE/.bazelversion"
  printf 'a patch\n' > "$GITHUB_WORKSPACE/bazel/patches/gazelle-order.patch"
}
key() { bash "$setup/gazelle-tools.sh" key; }
# changes <description> <true|false> <file> <sed expression>: whether that edit changes the key.
changes() {
  local before changed=false
  write
  before=$(key)
  sed "$4" "$GITHUB_WORKSPACE/$3" > "$work/edited"
  cmp -s "$work/edited" "$GITHUB_WORKSPACE/$3" && check "the edit for $1 changes $3" false
  cp "$work/edited" "$GITHUB_WORKSPACE/$3"
  [[ $(key) == "$before" ]] || changed=true
  check "$1: the key changes: $2" "$(is "$changed" "$2")"
}
write
check "the key names the versions" "$(contains "$(key)" '^0\.5\.0-[0-9a-f]\{12\}-go1\.27\.5-bazel8\.9\.0$')"
changes "another Gazelle" true MODULE.bazel 's/0\.5\.0/0.5.1/'
changes "another patch of Gazelle" true bazel/patches/gazelle-order.patch 's/a patch/another patch/'
changes "another Go" true go.work 's/1\.27\.5/1.27.6/'
changes "another Bazel" true .bazelversion 's/8\.9\.0/8.9.1/'
changes "another module" false MODULE.bazel 's/1\.0\.0/1.0.1/'
write
printf 'module(name = "legion")\n' > "$GITHUB_WORKSPACE/MODULE.bazel"
status=0
key > "$work/out" 2>&1 || status=$?
check "no version of Gazelle is an error" "$(is "$status" 1)"

# This bazel fetches the repository into the cache, as Bazel does: the output base links to the entry.
mkdir -p "$work/bin" "$work/base/external"
cat > "$work/bin/bazel" << 'SH'
#!/usr/bin/env bash
set -euo pipefail
case $1 in
  mod) echo '{"rules_go":"rules_go+","bazel_gazelle_go_repository_tools":"gazelle++tools"}' ;;
  fetch)
    [[ ${!#} == --repo=@@gazelle++tools ]] || exit 2
    mkdir -p "$FETCHED_INTO/hash/id/bin"
    touch "$FETCHED_INTO/hash/id.recorded_inputs" "$FETCHED_INTO/hash/id/bin/gazelle"
    ln -sfn "$FETCHED_INTO/hash/id" "$OUTPUT_BASE/external/gazelle++tools"
    ;;
  info) echo "$OUTPUT_BASE" ;;
  *) exit 2 ;;
esac
SH
chmod +x "$work/bin/bazel"
export PATH="$work/bin:$PATH" OUTPUT_BASE="$work/base" LEGION_REPO_CONTENTS_CACHE="$work/contents"
mkdir -p "$work/contents/other/id/read-only" "$work/contents/_trash"
touch "$work/contents/other/id/read-only/file"
chmod -R a-w "$work/contents/other/id/read-only"
FETCHED_INTO="$work/contents" bash "$setup/gazelle-tools.sh" keep > "$work/out" 2>&1
check "keep leaves the entry alone" "$(is "$(cd "$work/contents" && find . -type f | sort | tr '\n' ' ')" "./hash/id.recorded_inputs ./hash/id/bin/gazelle ")"
check "keep removes every other directory" "$(is "$(ls "$work/contents")" hash)"
status=0
FETCHED_INTO="$work/elsewhere" bash "$setup/gazelle-tools.sh" keep > "$work/out" 2>&1 || status=$?
check "an entry outside the cache is an error" "$(is "$status" 1)"
check "and the cache stays" "$(is "$(ls "$work/contents")" hash)"

# GitHub finds an entry by its path and its key, so a restore that differs in either finds nothing.
place() { grep -A 1 -E '^ +path: .*/contents$' "$1" | sed -E 's/^ +//; s/&[a-z_]+ //' | head -n 2; }
saved=$(place "$script_dir/../workflows/repository-cache.yaml")
check "the workflow names the entry's path and key" "$(contains "$saved" '^key: bazel-gazelle-tools-')"
check "the action restores the path and key that the workflow saves" "$(is "$(place "$setup/action.yml")" "$saved")"

summary "Gazelle's built programs"
