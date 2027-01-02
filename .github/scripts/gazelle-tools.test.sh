#!/usr/bin/env bash
# gazelle-tools.sh: the key names each thing that Gazelle's programs are built from, `pack` copies their
# entry out of Bazel's repo contents cache and `take` moves it into one, and the action restores what the
# workflow saves and takes it only when the restore was complete.
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
action=$script_dir/../actions/gazelle-tools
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
key() { bash "$action/gazelle-tools.sh" key; }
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
rm "$GITHUB_WORKSPACE/bazel/patches/gazelle-order.patch"
check "without a patch of Gazelle there is a key too" "$(contains "$(key)" '^0\.5\.0-e3b0c44298fc-go1\.27\.5-bazel8\.9\.0$')"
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
    chmod -R a-w "$FETCHED_INTO/hash/id"
    ln -sfn "$FETCHED_INTO/hash/id" "$OUTPUT_BASE/external/gazelle++tools"
    ;;
  info) echo "$OUTPUT_BASE" ;;
  *) exit 2 ;;
esac
SH
chmod +x "$work/bin/bazel"
export PATH="$work/bin:$PATH" OUTPUT_BASE="$work/base"
export LEGION_REPO_CONTENTS_CACHE="$work/contents" LEGION_GAZELLE_TOOLS="$work/aside"
files() { (cd "$1" && find . -type f | sort | tr '\n' ' '); }
entry="./hash/id.recorded_inputs ./hash/id/bin/gazelle "
mkdir -p "$work/contents/other/id"
touch "$work/contents/other/id.recorded_inputs"
FETCHED_INTO="$work/contents" bash "$action/gazelle-tools.sh" pack > "$work/out" 2>&1
check "pack copies the one entry" "$(is "$(files "$work/aside")" "$entry")"
check "pack leaves Bazel's cache as it is" "$(is "$(files "$work/contents")" "$entry./other/id.recorded_inputs ")"
status=0
FETCHED_INTO="$work/elsewhere" LEGION_GAZELLE_TOOLS="$work/none" bash "$action/gazelle-tools.sh" pack > "$work/out" 2>&1 || status=$?
check "an entry outside the cache is an error" "$(is "$status" 1)"
check "and nothing is packed" "$([[ ! -e $work/none ]] && echo true || echo false)"

# take <contents cache>: on a copy of the packed entry, as a job restores it.
take() {
  rm -rf "$work/restored"
  cp -a "$work/aside" "$work/restored"
  LEGION_GAZELLE_TOOLS="$work/restored" LEGION_REPO_CONTENTS_CACHE="$1" bash "$action/gazelle-tools.sh" take > "$work/out" 2>&1
}
take "$work/new/contents"
check "take gives the entry to Bazel's cache" "$(is "$(files "$work/new/contents")" "$entry")"
mkdir -p "$work/built/hash/own"
touch "$work/built/hash/own.recorded_inputs"
take "$work/built"
check "take leaves an entry that Bazel has built" "$(is "$(files "$work/built")" "./hash/own.recorded_inputs ")"
check "and says so" "$(contains "$(cat "$work/out")" '^::notice::The kept programs')"
status=0
mkdir "$work/empty"
LEGION_GAZELLE_TOOLS="$work/empty" bash "$action/gazelle-tools.sh" take > "$work/out" 2>&1 || status=$?
check "nothing to take is an error" "$(is "$status" 1)"

# caches <file>: what each of its steps does that uses actions/cache on the entry, with the path and the key.
# GitHub finds an entry by both, so a restore that differs in either finds nothing.
caches() {
  awk '
    /uses:/ { step = match($0, /actions\/cache\/[a-z]+/) ? substr($0, RSTART + 14, RLENGTH - 14) : "" }
    step && $1 == "path:" { path = $2 }
    step && $1 == "key:" {
      sub(/^ *key: /, "")
      if (sub(/^&/, "")) { name = $1; sub(/^[^ ]+ /, ""); anchors[name] = $0 }
      else if (sub(/^\*/, "")) $0 = anchors[$0]
      sub(/steps\.[a-z-]+\.outputs/, "steps.<id>.outputs")
      if (path ~ /gazelle-tools$/) print step, path, $0
      step = ""
    }' "$1"
}
# shellcheck disable=SC2016 # the expressions are GitHub's
place='/tmp/legion-bazel/gazelle-tools bazel-gazelle-tools-${{ runner.os }}-${{ runner.arch }}-${{ steps.<id>.outputs.key }}'
check "the workflow looks up and saves one path and key" \
  "$(is "$(caches "$script_dir/../workflows/repository-cache.yaml")" "restore $place"$'\n'"save $place")"
check "the action restores that path and key" "$(is "$(caches "$action/action.yml")" "restore $place")"
check "the script uses that path" "$(contains "$(cat "$action/gazelle-tools.sh")" "^aside=.*:-${place%% *}}\$")"
check "the action takes the entry only after a complete restore" \
  "$(is "$(grep -B 2 'gazelle-tools.sh" take' "$action/action.yml" | head -n 1 | sed 's/^ *//')" "if: steps.restore.outputs.cache-hit == 'true'")"

summary "Gazelle's built programs"
