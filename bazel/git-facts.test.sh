#!/usr/bin/env bash
# Harness for the readers of bazel/git_facts.bzl beside change-base.sh, and the copy a git_facts
# test makes of them, over scratch repositories:
# - git-index.sh: each path the index holds with its mode, a link's text and a submodule's commit,
#   or those below a scope; an unmerged path, an index that holds no path (or none below the
#   scope) and a directory that is no checkout refused.
# - git-facts-checkout.sh (bazel/tools): a copy of the declared files made the checkout's git
#   repository from those facts: its tracked paths, modes and links are the checkout's, its diff
#   of the base and HEAD is the checkout's, a base file the facts hold reads as the base holds it,
#   and one they do not hold fails to read rather than reading empty; no base, or the no-base fact,
#   names its state alone. A tracked file the copy does not hold, a malformed or cut index record, a
#   path that leaves the copy, base facts of state base without a listing, a base file whose bytes
#   are not the object the listing names, and two facts of different states each fail.
# - git-range.sh: unchanged where the README is the base's; one change where the run does not
#   split, with the base's tree; a merged range split along the first parent, each entry against
#   the one below it, with the trees only the entries that edit the README and more compare, and
#   none for an entry that edits the README alone; a base the checkout lacks refused.
#
# Run from anywhere: bash bazel/git-facts.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/.." && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$repo_root/.github/scripts/test-lib.sh"
index_reader=$script_dir/git-index.sh
base_reader=$script_dir/change-base.sh
range_reader=$script_dir/git-range.sh
checkout_maker=$script_dir/tools/git-facts-checkout.sh

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
unset "${!GIT_@}"
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1

# commit <repository> <message>: commits everything the working tree holds, and prints the id.
commit() {
  git -C "$1" add -A
  git -C "$1" -c user.name=fixture -c user.email=fixture@example.invalid commit -q -m "$2"
  git -C "$1" rev-parse HEAD
}

# run <command>...: the command, its status in $status, its stdout in $out and its stderr in $err.
run() {
  status=0
  "$@" > "$work/stdout" 2> "$work/stderr" || status=$?
  out=$(cat "$work/stdout")
  err=$(cat "$work/stderr")
}

# The checkout: a base with a file of each kind and the class rules, and a head that edits a file,
# adds a shell file and deletes another.
checkout=$work/checkout
mkdir -p "$checkout/dir" "$checkout/gone"
printf '*.sh quality-class=shell\n' > "$checkout/.gitattributes"
printf 'top\n' > "$checkout/top.txt"
printf '#!/bin/sh\n' > "$checkout/run.sh"
chmod +x "$checkout/run.sh"
printf 'inside\n' > "$checkout/dir/inside.txt"
printf 'gone\n' > "$checkout/gone/gone.txt"
ln -s top.txt "$checkout/link"
git -C "$checkout" init -q -b main
base=$(commit "$checkout" base)
printf 'edited\n' > "$checkout/dir/inside.txt"
printf '#!/bin/sh\necho added\n' > "$checkout/dir/added.sh"
rm -r "$checkout/gone"
commit "$checkout" head > /dev/null

echo "case: git-index.sh"
facts=$work/facts
run bash "$index_reader" "$checkout" "$facts/index"
check "it exits 0" "$(is "$status" 0)"
oid() { git -C "$checkout" rev-parse ":$1"; }
check "it holds each path with its mode, object id, a link's text and nothing for a file" \
  "$(is "$(tr '\0' '|' < "$facts/index/index.z")" "100644|$(oid .gitattributes)|.gitattributes||100644|$(oid dir/added.sh)|dir/added.sh||100644|$(oid dir/inside.txt)|dir/inside.txt||120000|$(oid link)|link|top.txt|100755|$(oid run.sh)|run.sh||100644|$(oid top.txt)|top.txt||")"
run bash "$index_reader" "$checkout" "$work/index-scoped" dir
check "a scope: it holds the paths below it alone" \
  "$(is "$(tr '\0' '|' < "$work/index-scoped/index.z")" "100644|$(oid dir/added.sh)|dir/added.sh||100644|$(oid dir/inside.txt)|dir/inside.txt||")"
run bash "$index_reader" "$checkout" "$work/index-glob" ':(glob)**/*.sh'
check "a glob pathspec: it holds the paths it matches alone" \
  "$(is "$(tr '\0' '\n' < "$work/index-glob/index.z" | awk 'NR % 4 == 3' | paste -sd ' ')" "dir/added.sh run.sh")"
run bash "$index_reader" "$checkout" "$work/index-empty" missing
check "a scope that holds no path: it exits 1" "$(is "$status" 1)"
check "it says the index holds no path" "$(contains "$err" "holds no path")"
check "it leaves no facts that read as an empty index" "$(is "$(find "$work/index-empty" -type f 2> /dev/null | wc -l)" 0)"
conflicted=$work/conflicted
git clone -q "$checkout" "$conflicted"
printf 'one\n' > "$conflicted/top.txt"
git -C "$conflicted" -c user.name=f -c user.email=f@example.invalid commit -q -am one
git -C "$conflicted" checkout -q -b other HEAD~1
printf 'two\n' > "$conflicted/top.txt"
git -C "$conflicted" -c user.name=f -c user.email=f@example.invalid commit -q -am two
git -C "$conflicted" -c user.name=f -c user.email=f@example.invalid merge -q main > /dev/null 2>&1 || true
run bash "$index_reader" "$conflicted" "$work/index-conflicted"
check "an unmerged path: it exits 1" "$(is "$status" 1)"
check "it names the path" "$(contains "$err" "the index holds top.txt unmerged")"
mkdir -p "$work/plain"
run bash "$index_reader" "$work/plain" "$work/index-plain"
check "a directory that is no checkout: it exits 1" "$(is "$status" 1)"

# The facts a git_facts test holds: the index, the base's listing, the base's bytes of dir/, and the
# base's dir/ and link as an archive, each a repository below $work/repos, and a runfiles tree of
# links to their files, as Bazel lays runfiles out (a reader that skips links reads nothing there).
repos=$work/repos
runfiles=$work/runfiles
mkdir -p "$repos/idx" "$runfiles"
cp "$facts/index/index.z" "$repos/idx/index.z"
bash "$base_reader" --tree "$checkout" "$base" "$repos/bt"
printf 'base\n' > "$repos/bt/state"
bash "$base_reader" "$checkout" "$base" "$repos/files" dir/
printf 'base\n' > "$repos/files/state"
bash "$base_reader" --archive=dir --archive=link "$checkout" "$base" "$repos/arch"
printf 'base\n' > "$repos/arch/state"
for repo in idx bt files arch; do
  cp -rs "$repos/$repo" "$runfiles/$repo"
done
check "the runfiles are links, as Bazel's are" "$(is "$(find "$runfiles" -type f | wc -l),$([ -L "$runfiles/files/files/dir/inside.txt" ] && echo link)" "0,link")"

# copy <name>: a copy of the checkout's working tree as a test declares it, links dereferenced.
copy() {
  local tree=$work/$1
  mkdir -p "$tree"
  (cd "$checkout" && git ls-files -z | xargs -0 cp -L --parents -t "$tree")
  printf '%s' "$tree"
}

# make <tree> [<variable>=<value>]...: git-facts-checkout.sh over the tree with those facts.
make() {
  local tree=$1
  shift
  run env TEST_SRCDIR="$runfiles" LEGION_GIT_INDEX=idx/index.z "$@" bash "$checkout_maker" "$tree"
}

echo "case: git-facts-checkout.sh with a base"
tree=$(copy copy-base)
make "$tree" LEGION_GIT_BASE_TREE=bt/state LEGION_GIT_BASE_FILES="files/state arch/state" TEST_BINARY=dir/the_test
check "it exits 0" "$(is "$status" 0)"
check "it names the base's state" "$(contains "$out" 'LEGION_GIT_BASE_STATE=base')"
facts_base=$(sed -n 's/^LEGION_GIT_BASE=//p' <<< "$out")
check "the copy's tracked paths are the checkout's" "$(is "$(git -C "$tree" ls-files -s | cut -c1-6,49- | paste -sd ' ')" "$(git -C "$checkout" ls-files -s | cut -c1-6,49- | paste -sd ' ')")"
check "a link is the link it is" "$(is "$(readlink "$tree/link")" top.txt)"
check "a file's object is the checkout's index's" "$(is "$(git -C "$tree" rev-parse HEAD:dir/inside.txt)" "$(git -C "$checkout" rev-parse HEAD:dir/inside.txt)")"
status=0
git -C "$tree" cat-file blob HEAD:dir/inside.txt > /dev/null 2>&1 || status=$?
check "with no head blobs named, a read of a blob at HEAD fails, and never reads empty" "$(is "$([ "$status" -ne 0 ] && echo failed)" failed)"
check "the working tree's bytes are the declared files', which git grep reads" "$(is "$(git -C "$tree" grep -l edited -- dir)" dir/inside.txt)"
check "the diff of the base and HEAD is the checkout's" \
  "$(is "$(git -C "$tree" diff --name-status --no-renames "$facts_base" HEAD | paste -sd ' ')" "$(git -C "$checkout" diff --name-status --no-renames "$base" HEAD | paste -sd ' ')")"
check "the attributes are the checkout's" \
  "$(is "$(git -C "$tree" diff --name-only "$facts_base" HEAD -- ':(attr:quality-class=shell)')" dir/added.sh)"
check "HEAD's parent is the base" "$(is "$(git -C "$tree" rev-parse HEAD~1)" "$facts_base")"
check "a base file the facts hold reads as the base holds it" "$(is "$(git -C "$tree" show "$facts_base:dir/inside.txt")" inside)"
check "it says how many base files it held, through the runfile links" "$(contains "$err" "the base holds 3 files of the facts files/state arch/state")"
check "a base link from an archive reads as the base's link" "$(is "$(git -C "$tree" cat-file -p "$facts_base:link")" top.txt)"
status=0
git -C "$tree" show "$facts_base:gone/gone.txt" > "$work/unheld" 2>&1 || status=$?
check "a base file the facts do not hold fails to read, and never reads empty" "$(is "$([ "$status" -ne 0 ] && echo failed)" failed)"
check "the working tree is clean" "$(is "$(git -C "$tree" status --porcelain)" "")"

echo "case: git-facts-checkout.sh with no base, and with the no-base fact"
mkdir -p "$runfiles/unset" "$runfiles/none"
printf 'unset\n' > "$runfiles/unset/state"
printf 'none\n' > "$runfiles/none/state"
for state in unset none; do
  tree=$(copy "copy-$state")
  make "$tree" LEGION_GIT_BASE_TREE="$state/state"
  check "$state: it exits 0" "$(is "$status" 0)"
  check "$state: it names the state and no base" "$(is "$out" "LEGION_GIT_BASE_STATE=$state")"
  check "$state: HEAD has no parent" "$(is "$(git -C "$tree" rev-list --count HEAD)" 1)"
done

echo "case: git-facts-checkout.sh refuses facts and copies it cannot make the checkout of"
tree=$(copy copy-undeclared)
rm "$tree/dir/inside.txt"
make "$tree"
check "a tracked file the copy does not hold: it exits 2" "$(is "$status" 2)"
check "it names the file" "$(contains "$err" "the index tracks dir/inside.txt, which the test's declared files do not hold as a file")"
printf '100600\0%s\0top.txt\0\0' "$(oid top.txt)" > "$runfiles/idx/bad-mode.z"
tree=$(copy copy-bad-mode)
make "$tree" LEGION_GIT_INDEX=idx/bad-mode.z
check "a mode git has no other kind of: it exits 2" "$(is "$status" 2)"
check "it names the mode" "$(contains "$err" "with mode 100600")"
cp "$runfiles/idx/index.z" "$runfiles/idx/cut.z"
printf '100644\0%s\0top.txt\0' "$(oid top.txt)" >> "$runfiles/idx/cut.z"
tree=$(copy copy-cut)
make "$tree" LEGION_GIT_INDEX=idx/cut.z
check "a record cut short: it exits 2" "$(is "$status" 2)"
check "it says the fields are no whole records" "$(contains "$err" "which are not")"
printf '100644\0%s\0../escape\0\0' "$(oid top.txt)" > "$runfiles/idx/escape.z"
tree=$(copy copy-escape)
make "$tree" LEGION_GIT_INDEX=idx/escape.z
check "a path that leaves the copy: it exits 2" "$(is "$status" 2)"
check "it names the path" "$(contains "$err" "the path '../escape'")"
printf '100644\0not-an-object\0top.txt\0\0' > "$runfiles/idx/no-object.z"
tree=$(copy copy-no-object)
make "$tree" LEGION_GIT_INDEX=idx/no-object.z
check "an object id that is none: it exits 2" "$(is "$status" 2)"
check "it names the field" "$(contains "$err" "with the object 'not-an-object'")"
printf '120000\0%s\0link\0elsewhere.txt\0' "$(oid link)" > "$runfiles/idx/link.z"
tree=$(copy copy-link)
make "$tree" LEGION_GIT_INDEX=idx/link.z
check "a link whose text is not the object the facts name: it exits 2" "$(is "$status" 2)"
check "it names the link" "$(contains "$err" "the index facts hold the link link as object")"

echo "case: git-facts-checkout.sh writes the head blobs it is told to"
tree=$(copy copy-head-blobs)
printf 'not staged\n' > "$tree/top.txt"
make "$tree" LEGION_GIT_HEAD_BLOBS="dir :(glob)*.txt"
check "it exits 0" "$(is "$status" 0)"
check "a named blob reads as the index holds it" "$(is "$(git -C "$tree" show HEAD:dir/inside.txt)" edited)"
check "it counts what it wrote and the declared file that differs from the index" \
  "$(is "$(grep -c -F 'HEAD holds 2 blobs of dir :(glob)*.txt; 1 declared files differ from the index' <<< "$err")" 1)"
check "it writes no warning into the check's git output" "$(is "$(grep -c -i warning <<< "$err" || true)" 0)"
status=0
git -C "$tree" cat-file blob HEAD:top.txt > /dev/null 2>&1 || status=$?
check "a declared file that differs from the index writes no blob of the index's: its read at HEAD fails" "$(is "$([ "$status" -ne 0 ] && echo failed)" failed)"
status=0
git -C "$tree" cat-file blob HEAD:run.sh > /dev/null 2>&1 || status=$?
check "a blob no pathspec names is not written" "$(is "$([ "$status" -ne 0 ] && echo failed)" failed)"
tree=$(copy copy-head-none)
make "$tree" LEGION_GIT_HEAD_BLOBS="missing"
check "head blobs whose pathspecs match no file: it exits 2" "$(is "$status" 2)"
check "it names them" "$(contains "$err" "the index holds no file of missing")"

echo "case: git-facts-checkout.sh with no worktree"
tree=$work/copy-no-worktree
mkdir -p "$tree"
make "$tree" LEGION_GIT_NO_WORKTREE=1
check "a copy that declares none of the index's files: it exits 0" "$(is "$status" 0)"
check "HEAD's tree is the index's" "$(is "$(git -C "$tree" ls-tree -r --name-only HEAD | paste -sd ' ')" "$(git -C "$checkout" ls-files | paste -sd ' ')")"
check "it makes no file of the index's, no link among them" "$(is "$(find "$tree" -mindepth 1 -maxdepth 1 ! -name .git | wc -l)" 0)"
tree=$work/copy-no-worktree-blobs
mkdir -p "$tree"
make "$tree" LEGION_GIT_NO_WORKTREE=1 LEGION_GIT_HEAD_BLOBS=dir
check "no worktree and head blobs: it exits 2" "$(is "$status" 2)"
check "it names both" "$(contains "$err" "LEGION_GIT_NO_WORKTREE=1 declares none")"
tree=$work/copy-no-worktree-bad
mkdir -p "$tree"
make "$tree" LEGION_GIT_NO_WORKTREE=yes
check "a value of no-worktree that is neither 0 nor 1: it exits 2" "$(is "$status" 2)"
mkdir -p "$runfiles/no-listing"
printf 'base\n' > "$runfiles/no-listing/state"
tree=$(copy copy-no-listing)
make "$tree" LEGION_GIT_BASE_TREE=no-listing/state
check "base facts of state base with no listing: it exits 2" "$(is "$status" 2)"
check "it says the listing is missing" "$(contains "$err" "holds no listing")"
mkdir -p "$runfiles/wrong/files/dir"
printf 'base\n' > "$runfiles/wrong/state"
printf 'not the base bytes\n' > "$runfiles/wrong/files/dir/inside.txt"
tree=$(copy copy-wrong)
make "$tree" LEGION_GIT_BASE_TREE=bt/state LEGION_GIT_BASE_FILES=wrong/state
check "a base file whose bytes are not the listing's object: it exits 2" "$(is "$status" 2)"
check "it names the file" "$(contains "$err" "holds dir/inside.txt as object")"
tree=$(copy copy-states)
make "$tree" LEGION_GIT_BASE_TREE=bt/state LEGION_GIT_BASE_FILES=none/state
check "two facts of different states: it exits 2" "$(is "$status" 2)"
check "it names both" "$(contains "$err" "holds the state 'none' and bt/state 'base'")"
rm -f "$runfiles/idx/empty.z" && : > "$runfiles/idx/empty.z"
tree=$(copy copy-empty)
make "$tree" LEGION_GIT_INDEX=idx/empty.z
check "empty index facts: it exits 2, and never makes an empty index" "$(is "$status" 2)"

echo "case: git-range.sh"
history=$work/history
readme=packages/envoy/cmd/dispatch/README.md
mkdir -p "$history/packages/envoy/cmd/dispatch"
printf 'README\n' > "$history/$readme"
printf 'go 1.27\n' > "$history/go.work"
printf 'routes\n' > "$history/packages/envoy/routes.txt"
git -C "$history" init -q -b main
range_base=$(commit "$history" base)
range() { # range <name> <mode>: git-range.sh over the history into $work/range-<name>
  run bash "$range_reader" --archive=go.work --archive=packages/envoy --module=go.work --module=missing.mod \
    "$history" "$range_base" "$work/range-$1" "$2" "$readme"
}
steps() { tr '\0' '|' < "$work/range-$1/steps"; }
trees() { (cd "$work/range-$1" && find trees -mindepth 1 -maxdepth 1 2> /dev/null | sort | paste -sd ' '); }
# member <name> <label> <path>: the bytes of path in the tree of label.
member() { tar -x -O -f "$work/range-$1/trees/$2.tar" "./$3"; }
range unchanged merged-range
check "the README is the base's: it exits 0" "$(is "$status" 0)"
check "it says unchanged and holds no step" "$(is "$(cat "$work/range-unchanged/state"),$([ -e "$work/range-unchanged/steps" ] && echo steps)" "unchanged,")"
printf 'a route\n' >> "$history/packages/envoy/routes.txt"
entry1=$(commit "$history" "entry 1: add a route")
printf 'Edited README.\n' > "$history/$readme"
entry2=$(commit "$history" "entry 2: edit the README")
range whole head
check "a run that does not split: one change, the working tree against the base" "$(is "$(steps whole)" "||base|head|1|0|")"
check "with the base's tree" "$(is "$(trees whole)" trees/base.tar)"
check "the tree holds the archive's paths" "$(is "$(member whole base go.work),$(member whole base packages/envoy/routes.txt)" "go 1.27,routes")"
check "and the revision's module files, and nothing for a module path it lacks" \
  "$(is "$(cat "$work/range-whole/modules/base/go.work"),$([ -e "$work/range-whole/modules/base/missing.mod" ] && echo written)" "go 1.27,")"
range split merged-range
check "a merged range: each entry against the one below it" \
  "$(is "$(steps split)" "$entry1|entry 1: add a route|base|entry-1|0|0|$entry2|entry 2: edit the README|entry-1|head|1|1|")"
check "an entry that edits the README alone builds nothing" "$(is "$(trees split)" "")"
printf 'a setting\n' > "$history/packages/envoy/setting.txt"
printf 'Edited again.\n' > "$history/$readme"
entry3=$(commit "$history" "entry 3: edit the README beside a setting")
range beside merged-range
check "an entry that edits the README and more" \
  "$(is "$(steps beside | cut -d'|' -f13-)" "$entry3|entry 3: edit the README beside a setting|entry-2|head|1|0|")"
check "takes the tree of the entry below it, and the head none" "$(is "$(trees beside)" trees/entry-2.tar)"
check "whose files are that entry's" "$(is "$(member beside entry-2 packages/envoy/routes.txt)" "$(git -C "$history" show "$entry2:packages/envoy/routes.txt")")"
check "and that tree holds no commit id" "$(is "$(grep -c -a -F "$entry2" "$work/range-beside/trees/entry-2.tar" || true)" 0)"
range beside-again merged-range
check "the same revision makes the same tree, byte for byte" \
  "$(cmp -s "$work/range-beside/trees/entry-2.tar" "$work/range-beside-again/trees/entry-2.tar" && echo true || echo false)"
run bash "$range_reader" --archive=go.work "$history" 0123456789abcdef0123456789abcdef01234567 "$work/range-absent" head "$readme"
check "a base the checkout lacks: it exits 1" "$(is "$status" 1)"
check "it names the history step" "$(contains "$err" "fetch-main-history.sh")"
check "it writes no state that reads as a judgment" "$(is "$([ -e "$work/range-absent/state" ] && echo state)" "")"

summary "the git facts readers write what the checkout and its base hold, the copy is the checkout's repository, and each refuses facts it cannot read"
