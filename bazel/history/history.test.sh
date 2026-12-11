#!/usr/bin/env bash
# Real Git and jj fixtures. No command opens or writes the enclosing checkout's repository.
set -euo pipefail
shopt -s inherit_errexit
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$script_dir/../.." && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$root/.github/scripts/test-lib.sh"
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:?Set TMPDIR outside any checkout}}/history-test.XXXXXX")
trap 'rm -rf "$work"' EXIT
for name in "${!GIT_@}" "${!JJ_@}"; do unset "$name"; done
export HOME=$work/home XDG_CONFIG_HOME=$work/home/config XDG_STATE_HOME=$work/home/state
export XDG_CACHE_HOME=$work/home/cache
mkdir -p "$HOME" "$XDG_CONFIG_HOME" "$XDG_STATE_HOME" "$work/tmp"
export TMPDIR=$work/tmp
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_ATTR_NOSYSTEM=1 GIT_NO_REPLACE_OBJECTS=1
export GIT_AUTHOR_NAME='history test' GIT_AUTHOR_EMAIL=history@example.invalid
export GIT_COMMITTER_NAME='history test' GIT_COMMITTER_EMAIL=history@example.invalid
export GIT_AUTHOR_DATE='2000-01-01T00:00:00Z' GIT_COMMITTER_DATE='2000-01-01T00:00:00Z'
export JJ_CONFIG=$work/jj.toml
export LEGION_HISTORY_HEAD='' LEGION_HISTORY_BASE='' LEGION_HISTORY_GIT_DIR='' LEGION_HISTORY_SHALLOW=''
printf '[user]\nname = "history test"\nemail = "history@example.invalid"\n' > "$JJ_CONFIG"
printf 'packages/p\n' > "$work/packages"
command -v jj >/dev/null || { echo 'history.test.sh: jj is required for the two workspace cases' >&2; exit 1; }

g() { local dir=$1; shift; git -C "$dir" "$@"; }
j() { local dir=$1; shift; (cd "$dir" && jj --color=never --no-pager "$@"); }
resolve() { (cd "$1" && "$script_dir/names.sh" "${@:2}"); }
export_names() {
  local output name value
  output=$(resolve "$@")
  while IFS='=' read -r name value; do export "$name=$value"; done <<< "$output"
}
init_repo() {
  local dir=$1
  mkdir -p "$dir"
  g "$dir" init -q --template= -b main
  mkdir -p "$dir/packages/p/.changes/unreleased" "$dir/tools/moves/registry/old" "$dir/outside"
  printf 'changesDir: .changes\nunreleasedDir: unreleased\n' > "$dir/packages/p/.changie.yaml"
  printf 'kind: Fixed\nbody: a real fragment\n' > "$dir/packages/p/.changes/unreleased/f.yaml"
  printf '{"id":"old"}\n' > "$dir/tools/moves/registry/old/manifest.json"
  printf 'payload not read without a move\n' > "$dir/outside/source.txt"
  g "$dir" add -A
  g "$dir" commit -q -m base
}
generate() {
  local output=$1 mode=${2:-moves}
  (cd "$work" && python3 "$script_dir/pack.py" --mode "$mode" --packages "$work/packages" --output "$output")
}
materialize() { (cd "$work" && python3 "$script_dir/materialize.py" "$1/facts.json" "$2"); }
has_object() { g "$1" cat-file -e "$2" 2>/dev/null && echo true || echo false; }
pack_digest() { (cd "$1" && sha256sum facts.json pack-*.idx pack-*.pack); }
commit_tree() {
  local dir=$1 message=$2 tree=$3
  shift 3
  printf '%s\n' "$message" | g "$dir" commit-tree "$tree" "$@"
}

plain=$work/plain
init_repo "$plain"
base=$(g "$plain" rev-parse HEAD)
g "$plain" update-ref refs/remotes/origin/main "$base"
mkdir -p "$plain/outside/nested"
printf 'unrelated branch edit\n' > "$plain/outside/nested/unrelated.txt"
g "$plain" add -A
g "$plain" commit -q -m unrelated
head=$(g "$plain" rev-parse HEAD)
store=$(g "$plain" rev-parse --absolute-git-dir)

echo 'case: plain git names the real checkout, not inherited pod Git settings'
export_names "$plain"
check 'HEAD is git rev-parse HEAD' "$(is "$LEGION_HISTORY_HEAD" "$head")"
check 'base is refs/remotes/origin/main' "$(is "$LEGION_HISTORY_BASE" "$base")"
check 'store is git --absolute-git-dir' "$(is "$LEGION_HISTORY_GIT_DIR" "$store")"
check 'no shallow file has the fixed key' "$(is "$LEGION_HISTORY_SHALLOW" none)"
poisoned=$(cd "$plain" && GIT_DIR="$work/no-store" GIT_WORK_TREE="$work/no-tree" GIT_INDEX_FILE="$work/no-index" \
  GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=core.bare GIT_CONFIG_VALUE_0=true "$script_dir/names.sh")
check 'pointing and injected configuration do not change names' "$(is "$poisoned" "$(resolve "$plain")")"
export_names "$plain" --head-only
check 'head-only leaves base empty' "$(is "$LEGION_HISTORY_BASE" '')"
export_names "$plain"

echo 'case: jj names its single @- in colocated and non-colocated workspaces'
for mode in colocate no-colocate; do
  dir=$work/jj-$mode
  mkdir -p "$dir"
  j "$dir" git init "--$mode" .
  printf 'committed jj bytes\n' > "$dir/tracked.txt"
  j "$dir" describe -m committed
  j "$dir" new
  expected=$(j "$dir" log --no-graph -r @- -T 'commit_id')
  expected_store=$(j "$dir" git root)
  expected_store=$(realpath "$expected_store")
  if [ "$mode" = colocate ]; then colocated_head=$expected; fi
  export_names "$dir"
  check "$mode HEAD is jj @-" "$(is "$LEGION_HISTORY_HEAD" "$expected")"
  check "$mode store is jj git root" "$(is "$LEGION_HISTORY_GIT_DIR" "$expected_store")"
  check "$mode has no invented origin/main" "$(is "$LEGION_HISTORY_BASE" '')"
  printf 'uncommitted worktree bytes\n' > "$dir/tracked.txt"
  export_names "$dir"
  check "$mode worktree edits do not change the named parent" "$(is "$LEGION_HISTORY_HEAD" "$expected")"
done

echo 'case: checkout selection matches the innermost git or jj checkout'
inner=$work/jj-colocate/inner
g "$work/jj-colocate" worktree add -q --detach "$inner" "$colocated_head"
g "$inner" commit -q --allow-empty -m inner-git
expected=$(g "$inner" rev-parse HEAD)
export_names "$inner"
check 'a git worktree inside jj uses git HEAD' "$(is "$LEGION_HISTORY_HEAD" "$expected")"
mkdir -p "$plain/inner-jj"
j "$plain/inner-jj" git init --no-colocate .
printf 'inner jj\n' > "$plain/inner-jj/inner.txt"
j "$plain/inner-jj" describe -m inner-jj
j "$plain/inner-jj" new
expected=$(j "$plain/inner-jj" log --no-graph -r @- -T 'commit_id')
export_names "$plain/inner-jj"
check 'a jj workspace inside git uses jj @-' "$(is "$LEGION_HISTORY_HEAD" "$expected")"
check 'the nested jj store is jj git root' "$(is "$LEGION_HISTORY_GIT_DIR" "$(realpath "$(j "$plain/inner-jj" git root)")")"

echo 'case: no registry change packs path closure, not unrelated blobs'
export_names "$plain"
generate "$work/no-change"
materialize "$work/no-change" "$work/no-change-repo"
check 'the exact commit id survives' "$(is "$(g "$work/no-change-repo" rev-parse HEAD)" "$head")"
check 'the checker can diff unrelated nested directories without their blobs' \
  "$(is "$(g "$work/no-change-repo" diff-tree -r --no-renames --name-only "$base" HEAD)" "$(g "$plain" diff-tree -r --no-renames --name-only "$base" "$head")")"
check 'registry blobs are readable' "$(is "$(g "$work/no-change-repo" show HEAD:tools/moves/registry/old/manifest.json)" '{"id":"old"}')"
outside=$(g "$plain" rev-parse "$head:outside/source.txt")
nested_blob=$(g "$plain" rev-parse "$head:outside/nested/unrelated.txt")
check 'the nested edit needs tree objects, not its blob' "$(is "$(has_object "$work/no-change-repo" "$nested_blob")" false)"
check 'an unrelated blob is omitted' "$(is "$(has_object "$work/no-change-repo" "$outside")" false)"
check 'the raw commit is unchanged' "$(is "$(g "$work/no-change-repo" cat-file commit "$head")" "$(g "$plain" cat-file commit "$head")")"

echo 'case: the same named ids generate identical bytes despite live ref and worktree edits'
g "$plain" update-ref refs/remotes/origin/main "$head"
printf 'worktree-only bytes\n' > "$plain/packages/p/.changes/unreleased/f.yaml"
generate "$work/repeat"
check 'facts, pack and index have identical sha256 values' "$(is "$(pack_digest "$work/no-change")" "$(pack_digest "$work/repeat")")"
g "$plain" update-ref refs/remotes/origin/main "$base"
leaked=false
if grep -RFq -- "$store" "$work/no-change"; then leaked=true; fi
check 'generated files contain no source Git directory' "$(is "$leaked" false)"

echo 'case: changelog closure holds the committed config and fragments alone'
generate "$work/changelog" changelog
materialize "$work/changelog" "$work/changelog-repo"
check 'committed fragment, not worktree bytes, is readable' \
  "$(is "$(g "$work/changelog-repo" show HEAD:packages/p/.changes/unreleased/f.yaml)" $'kind: Fixed\nbody: a real fragment')"
check 'the config is readable' "$(is "$(g "$work/changelog-repo" show HEAD:packages/p/.changie.yaml)" $'changesDir: .changes\nunreleasedDir: unreleased')"
check 'the unrelated registry blob is omitted' \
  "$(is "$(has_object "$work/changelog-repo" "$(g "$plain" rev-parse HEAD:tools/moves/registry/old/manifest.json)")" false)"

echo 'case: an omitted tree makes the unchanged fold checker fail before rendering'
victim=$(g "$plain" rev-parse HEAD:packages/p/.changes)
# Repack the real generated objects minus one required tree. No Git command is replaced.
python3 - "$work/changelog" "$work/broken" "$work/changelog-repo" "$victim" <<'PY'
import json
from pathlib import Path
import subprocess
import sys
source, destination, repo, victim = sys.argv[1:]
destination = Path(destination)
destination.mkdir()
facts = json.loads((Path(source) / "facts.json").read_text())
objects = subprocess.check_output(["git", "-C", repo, "cat-file", "--batch-all-objects", "--batch-check=%(objectname)"]).decode().split()
objects = "".join(oid + "\n" for oid in sorted(objects) if oid != victim).encode()
pack = subprocess.check_output(["git", "-C", repo, "pack-objects", "--no-reuse-object", "--no-reuse-delta", "--window=0", "--threads=1", str(destination / "pack")], input=objects).decode().strip()
facts["pack"] = "pack-" + pack + ".pack"
(destination / "facts.json").write_text(json.dumps(facts) + "\n")
PY
mkdir -p "$work/runfiles/_main/bazel/history" "$work/runfiles/_main/.github" "$work/bin" "$work/consumer-tmp"
cp "$script_dir/materialize.py" "$work/runfiles/_main/bazel/history/materialize.py"
cp "$work/packages" "$work/runfiles/_main/.github/changelog-packages"
# fold-check probes for changie before reading Git. This poison executable must never run:
# the missing tree must stop the real checker before it can ask changie to render anything.
cat > "$work/bin/changie" <<'SH'
#!/usr/bin/env bash
echo 'history harness: unexpected changie invocation' >&2
exit 99
SH
chmod +x "$work/bin/changie"
status=0
out=$(cd "$work" && PATH="$work/bin:$PATH" TEST_TMPDIR="$work/consumer-tmp" TEST_SRCDIR="$work/runfiles" \
  "$script_dir/with-history.sh" "$work/broken/facts.json" -- "$root/.github/scripts/release-push.sh" \
  fold-check @.github/changelog-packages 2>&1) || status=$?
check 'the consumer fails' "$(is "$status" 1)"
check 'the unchanged checker reports a failed fragment listing' "$(contains "$out" 'listing the fragments of packages/p at HEAD failed')"
check 'the missing object did not reach rendering' "$(is "$(contains "$out" 'unexpected changie invocation')" false)"

echo 'case: unset names produce absent facts and a test-time refusal naming names.sh'
(cd "$work" && env -u LEGION_HISTORY_HEAD -u LEGION_HISTORY_BASE -u LEGION_HISTORY_GIT_DIR -u LEGION_HISTORY_SHALLOW \
  python3 "$script_dir/pack.py" --mode moves --output "$work/absent")
absent=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["absent"])' "$work/absent/facts.json")
check 'facts mark the history absent' "$(is "$absent" True)"
status=0
out=$(materialize "$work/absent" "$work/absent-repo" 2>&1) || status=$?
check 'absent facts fail at consumer time' "$(is "$status" 1)"
check 'the refusal names the local resolver' "$(contains "$out" 'bazel/history/names.sh')"

echo 'case: a present-empty shallow file remains present'
empty=$work/empty-shallow
init_repo "$empty"
: > "$empty/.git/shallow"
export_names "$empty"
generate "$work/empty-shallow-facts"
materialize "$work/empty-shallow-facts" "$work/empty-shallow-repo"
check 'the empty shallow file is preserved' "$(is "$([ -f "$work/empty-shallow-repo/.git/shallow" ] && echo true || echo false)" true)"
check 'source and consumer report the same shallow state' \
  "$(is "$(g "$empty" rev-parse --is-shallow-repository)" "$(g "$work/empty-shallow-repo" rev-parse --is-shallow-repository)")"

echo 'case: a shallow store keeps its exact boundaries and disconnected-history answer'
shallow=$work/shallow
(cd "$work" && git clone -q --no-local --depth=1 "file://$plain" "$shallow")
g "$shallow" fetch -q --depth=1 "$plain" "$base"
g "$shallow" update-ref refs/remotes/origin/main "$base"
export_names "$shallow"
expected=$(sha256sum < "$shallow/.git/shallow")
check 'the shallow key hashes the actual file bytes' "$(is "$LEGION_HISTORY_SHALLOW" "${expected%% *}")"
generate "$work/shallow-facts"
materialize "$work/shallow-facts" "$work/shallow-repo"
check 'the consumer remains shallow' "$(is "$(g "$work/shallow-repo" rev-parse --is-shallow-repository)" true)"
check 'source and consumer traverse identical commits' \
  "$(is "$(g "$shallow" rev-list HEAD origin/main | sort)" "$(g "$work/shallow-repo" rev-list HEAD origin/main | sort)")"
check 'source and consumer have identical shallow commits' \
  "$(is "$(sort "$shallow/.git/shallow")" "$(sort "$work/shallow-repo/.git/shallow")")"
status=0
g "$work/shallow-repo" merge-base HEAD origin/main > "$work/merge-base" || status=$?
check 'no merge base remains a refusal, not a manufactured boundary' "$(is "$status" 1)"
g "$shallow" fetch -q --unshallow "$plain"
status=0
out=$(generate "$work/stale-shallow" 2>&1) || status=$?
check 'a changed shallow file refuses the old key' "$(is "$status" 1)"
check 'the refusal asks for new resolved names' "$(contains "$out" 'shallow file changed')"

echo 'case: criss-cross history preserves every merge base'
export_names "$plain"
tree=$(g "$plain" rev-parse "$base^{tree}")
a=$(commit_tree "$plain" a "$tree" -p "$base")
b=$(commit_tree "$plain" b "$tree" -p "$base")
a2=$(commit_tree "$plain" a2 "$tree" -p "$a" -p "$b")
b2=$(commit_tree "$plain" b2 "$tree" -p "$b" -p "$a")
export LEGION_HISTORY_HEAD=$a2 LEGION_HISTORY_BASE=$b2
generate "$work/criss-cross"
materialize "$work/criss-cross" "$work/criss-cross-repo"
check 'both merge bases survive unchanged' \
  "$(is "$(g "$work/criss-cross-repo" merge-base --all HEAD origin/main | sort)" "$(printf '%s\n%s\n' "$a" "$b" | sort)")"

echo 'case: a side branch below the merge base keeps its parents'
side=$(commit_tree "$plain" side "$tree" -p "$base")
merge=$(commit_tree "$plain" merge "$tree" -p "$head" -p "$side")
export LEGION_HISTORY_HEAD=$merge LEGION_HISTORY_BASE=$head
generate "$work/side-branch"
materialize "$work/side-branch" "$work/side-branch-repo"
check 'the main merge base stays singular' "$(is "$(g "$work/side-branch-repo" merge-base --all HEAD origin/main)" "$head")"
check 'the side branch still joins below that base' \
  "$(is "$(g "$work/side-branch-repo" merge-base HEAD^2 origin/main)" "$base")"
check 'all reachable parents remain readable' \
  "$(is "$(g "$plain" rev-list "$merge" "$head" | sort)" "$(g "$work/side-branch-repo" rev-list HEAD origin/main | sort)")"

echo 'case: a registry-changing range includes the full required snapshots'
# Restore the worktree's fragment before making the move commit.
printf 'kind: Fixed\nbody: a real fragment\n' > "$plain/packages/p/.changes/unreleased/f.yaml"
mkdir -p "$plain/tools/moves/registry/20000101000000-rename"
printf '{"id":"20000101000000-rename","kind":"file_rename","sources":["outside/source.txt"],"destinations":["outside/moved.txt"],"reads":["outside"],"writes":["outside"]}\n' \
  > "$plain/tools/moves/registry/20000101000000-rename/manifest.json"
mv "$plain/outside/source.txt" "$plain/outside/moved.txt"
# Do not add the independent nested jj fixture to this Git fixture.
g "$plain" add outside tools/moves/registry packages/p
g "$plain" commit -q -m move
move=$(g "$plain" rev-parse HEAD)
printf 'after the move\n' > "$plain/outside/after.txt"
g "$plain" add outside
g "$plain" commit -q -m after
export_names "$plain"
generate "$work/changed"
materialize "$work/changed" "$work/changed-repo"
check 'the unrelated base blob is present when a transform needs full trees' "$(has_object "$work/changed-repo" "$outside")"
for snapshot in "$base" "$head" "$move" "$LEGION_HISTORY_HEAD"; do
  expected=$(g "$plain" ls-tree -r "$snapshot")
  actual=$(g "$work/changed-repo" ls-tree -r "$snapshot")
  check "snapshot $snapshot keeps its complete tree" "$(is "$actual" "$expected")"
  g "$work/changed-repo" read-tree "$snapshot"
  check "snapshot $snapshot has the blobs write-tree needs" \
    "$(is "$(g "$work/changed-repo" write-tree)" "$(g "$plain" rev-parse "$snapshot^{tree}")")"
done

echo 'case: a registry file edit without a new map packs the changed pair, not full snapshots'
edit=$work/registry-edit
init_repo "$edit"
g "$edit" update-ref refs/remotes/origin/main "$(g "$edit" rev-parse HEAD)"
printf 'package registry_test\n' > "$edit/tools/moves/registry/extra_test.go"
mkdir -p "$edit/outside/nested"
printf 'edited beside the registry file\n' > "$edit/outside/nested/beside.txt"
g "$edit" add -A
g "$edit" commit -q -m 'registry file edit'
export_names "$edit"
generate "$work/registry-edit-facts"
materialize "$work/registry-edit-facts" "$work/registry-edit-repo"
check 'the changed pair diffs as in the source' \
  "$(is "$(g "$work/registry-edit-repo" diff-tree -r --no-renames --name-only HEAD^1 HEAD)" "$(g "$edit" diff-tree -r --no-renames --name-only HEAD^1 HEAD)")"
check 'the edited registry file is readable' "$(is "$(g "$work/registry-edit-repo" show HEAD:tools/moves/registry/extra_test.go)" 'package registry_test')"
check 'a blob beside the edit is not packed without a new map' \
  "$(is "$(has_object "$work/registry-edit-repo" "$(g "$edit" rev-parse HEAD:outside/nested/beside.txt)")" false)"
check 'an untouched blob is not packed without a new map' \
  "$(is "$(has_object "$work/registry-edit-repo" "$(g "$edit" rev-parse HEAD:outside/source.txt)")" false)"

echo 'case: a missing source object is an error, never an empty result'
missing=$work/missing
init_repo "$missing"
export_names "$missing"
victim=$(g "$missing" rev-parse HEAD:packages/p/.changes/unreleased/f.yaml)
rm -- "$missing/.git/objects/${victim:0:2}/${victim:2}"
status=0
out=$(generate "$work/missing-facts" changelog 2>&1) || status=$?
check 'packing refuses a missing blob' "$(is "$status" 1)"
check 'the failure names the missing object' "$(contains "$out" "$victim")"

summary 'history names, deterministic object closure, scratch consumers, and missing-history refusals'
