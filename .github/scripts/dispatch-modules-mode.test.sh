#!/usr/bin/env bash
# Tests for `dispatch-modules-mode.sh`: the check that "Dispatch reaches Envoy through public
# packages" (//.github/scripts:dispatch_boundary) runs first, `check --exact` or `check`, for each
# kind of change from the run's base, DISPATCH_MODULES_BASE, to HEAD, whatever the event.
#
# The fixture origin's root holds the lint file with empty generated sections, two lint package
# markers, a baseline, two module notes, packages/envoy/go.mod and a nested module, the code that
# makes write's outputs, and two Go packages. Main adds a marker, adds the move registry test,
# then adds another marker in a pushed commit.
#
# A merge group has two entries on the registry commit, its base. Its change from the base holds
# both entries, while its head's diff from its first parent holds only the last. A merge onto main
# has that main commit as its base; a diff from its second parent or merge base also holds main's
# own marker. Each case makes a shallow checkout and, except where a case tests the shallow
# checkout itself, runs fetch-main-history.sh as CI does.
#
# The script reads no event and fetches nothing of its own. Cases cover different events, an
# unreachable origin and a missing older note blob, the with-legion-base.sh wrapper, missing or
# invalid bases, and the no-base fact CI_COMPARISON_KIND=none alone or beside a base.
#
# Run from anywhere: .github/scripts/dispatch-modules-mode.test.sh
# CI runs it as //.github/scripts:dispatch_modules_mode_test, in a test leg of ci.yaml.
set -euo pipefail
shopt -s inherit_errexit

# The fixtures are judged on git's defaults wherever the harness runs, so every git variable the
# environment sets goes before any git runs, and every git runs with no configuration file of the
# machine or of the user: a Legion pod sets configuration through GIT_CONFIG_COUNT, and GIT_DIR
# would point every case at another repository.
while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
# Each case sets the base, the no-base fact and the event it runs with itself.
unset CI_COMPARISON_KIND DISPATCH_MODULES_BASE LEGION_BASE_SHA GITHUB_EVENT_NAME

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script="$script_dir/dispatch-modules-mode.sh"

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# No case may find a repository above its directory.
export GIT_CEILING_DIRECTORIES=$work

# git_fixture <args>: git with an identity for the fixture's commits.
git_fixture() { git -c user.name='CI test' -c user.email=ci-test@example.com "$@"; }

config=packages/envoy/.golangci-boundaries.yml
markers=packages/envoy/internal/dispatch/tables/lint-packages
registry_test=tools/moves/registry/registry_test.go
asks=packages/envoy/internal/dispatch/asks/asks.go

# The origin. GitHub serves any commit reachable from a ref by its sha; a bare repository serves
# only its tips unless told otherwise.
origin="$work/origin.git"
git_fixture init -q --bare -b main "$origin"
git_fixture -C "$origin" config uploadpack.allowReachableSHA1InWant true
git_fixture -C "$origin" config uploadpack.allowFilter true
seed="$work/seed"
git_fixture init -q -b main "$seed"

# put <path> <line>...: writes the lines to <path> in the seed's tree.
put() {
  local path=$1
  shift
  mkdir -p "$(dirname "$seed/$path")"
  printf '%s\n' "$@" > "$seed/$path"
}

# lint_file [<line>]: the lint file, with a rule written by hand, <line> after it if given, and
# nothing between its markers.
lint_file() {
  put "$config" 'version: "2"' 'linters:' '  settings:' '    depguard:' '      rules:' \
    '        dispatch-reaches-envoy-through-public-packages:' '          files:' \
    '            - "**/internal/dispatch/**"' "$@" \
    '        # Module rules begin: filled in a copy by go run ./cmd/dispatch-modules lint; committed empty.' \
    '        # Module rules end: filled in a copy by go run ./cmd/dispatch-modules lint; committed empty.'
}

# commit <message>: commits the seed's whole tree; prints the commit.
commit() {
  git_fixture -C "$seed" add -A
  git_fixture -C "$seed" commit -q -m "$1"
  git_fixture -C "$seed" rev-parse HEAD
}

# The changes, each made on the seed's tree as it stands.
add_to_list() { put "$markers/going" ./going/...; }
edit_go() { printf '%s\n' '' 'func Asked() {}' >> "$seed/$asks"; }
# rename_in <path>: a rename map's substitution of the package's path in one file.
rename_in() {
  local text
  text=$(< "$seed/$1")
  printf '%s\n' "${text//internal\/dispatch\/asks/internal/dispatch/questions}" > "$seed/$1"
}
move_asks() {
  put tools/moves/registry/asks-to-questions/manifest.json '{"moves": [{"kind": "file_rename"}]}'
  mkdir -p "$seed/packages/envoy/internal/dispatch/questions"
  mv "$seed/$asks" "$seed/packages/envoy/internal/dispatch/questions/asks.go"
  rename_in "$markers/internal--dispatch--asks"
}
swap_markers() {
  put tools/moves/registry/swapped/manifest.json '{"moves": []}'
  put "$markers/internal--dispatch--asks" ./internal/dispatch/issues/...
  put "$markers/internal--dispatch--issues" ./internal/dispatch/asks/...
}
edit_lint_file() { lint_file '            - "**/cmd/dispatch/**"'; }
note=.dispatch/architecture/dispatch-asks.md
inline_note=.dispatch/architecture/dispatch-issues.md
baseline=packages/envoy/cmd/dispatch-modules/baseline.txt
envoy_mod=packages/envoy/go.mod
tables_code=packages/envoy/internal/dispatch/tables/modules.go
notes_code=packages/envoy/internal/dispatch/architecture/notes/parse.go
modules_code=packages/envoy/cmd/dispatch-modules/write.go
issues=packages/envoy/internal/dispatch/issues/issues.go
# asks_note <depends_on> <claim>...: the module note of asks, its claims a block list.
asks_note() {
  local depends=$1
  shift
  put "$note" '---' 'parent: dispatch-server' "depends_on: [$depends]" 'paths:' "${@/#/  - }" '---'
}
# issues_note <claims>: the module note of issues, its claims a list on one line.
issues_note() { put "$inline_note" '---' 'parent: dispatch-server' 'depends_on: [dispatch-lib]' "paths: [$1]" '---'; }
add_claim() { asks_note dispatch-lib packages/envoy/internal/dispatch/asks packages/envoy/internal/dispatch/feed; }
add_inline_claim() { issues_note 'packages/envoy/internal/dispatch/issues, packages/envoy/internal/dispatch/feed'; }
delete_note() { rm "$seed/$inline_note"; }
edit_depends() { asks_note 'dispatch-lib, dispatch-graph' packages/envoy/internal/dispatch/asks; }
add_baseline_line() { printf '%s\n' 'internal/dispatch/issues internal/dispatch/model dispatch-module-order-issues INFRA-2' >> "$seed/$baseline"; }
add_ignore_line() { printf '%s\n' 'ignore ./internal/dispatch/issues' >> "$seed/$envoy_mod"; }
add_nested_module() { put packages/envoy/tools/scratch/go.mod 'module example.com/scratch'; }
# edit_code <file>: a new function in the Go file.
edit_code() { printf '%s\n' '' 'func Added() {}' >> "$seed/$1"; }
edit_tables_code() { edit_code "$tables_code"; }
edit_notes_code() { edit_code "$notes_code"; }
edit_modules_code() { edit_code "$modules_code"; }
edit_generator_test() { edit_code packages/envoy/internal/dispatch/tables/modules_test.go; }
add_package() { put packages/envoy/internal/dispatch/feed/feed.go 'package feed'; }
empty_package() { rm "$seed/$issues"; }
add_test_package() { put packages/envoy/internal/dispatch/feedtest/feed_test.go 'package feedtest'; }
add_file() { put packages/envoy/internal/dispatch/asks/more.go 'package asks'; }
# add_unloaded_packages: a package in each kind of directory that go's ... wildcard does not load
# from packages/envoy: under testdata, under a directory whose name starts with _ or ., under a
# vendor directory that is not the last element, and in the nested module packages/envoy/infra,
# where it also empties one.
add_unloaded_packages() {
  put packages/envoy/internal/dispatch/asks/testdata/fixture/fixture.go 'package fixture'
  put packages/envoy/internal/dispatch/_scratch/scratch.go 'package scratch'
  put packages/envoy/internal/dispatch/.hidden/hidden.go 'package hidden'
  put packages/envoy/internal/dispatch/vendor/lib/lib.go 'package lib'
  put packages/envoy/infra/buckets/buckets.go 'package buckets'
  rm "$seed/packages/envoy/infra/old/old.go"
}

lint_file
put "$markers/internal--dispatch--asks" ./internal/dispatch/asks/...
put "$markers/internal--dispatch--issues" ./internal/dispatch/issues/...
asks_note dispatch-lib packages/envoy/internal/dispatch/asks
issues_note packages/envoy/internal/dispatch/issues
put "$baseline" 'internal/dispatch/asks internal/dispatch/model dispatch-module-order-asks INFRA-1'
put "$envoy_mod" 'module github.com/sjawhar/envoy' '' 'go 1.26.0'
put packages/envoy/infra/go.mod 'module github.com/sjawhar/envoy/infra'
put packages/envoy/infra/old/old.go 'package old'
put "$asks" 'package asks'
put "$issues" 'package issues'
put "$tables_code" 'package tables'
put packages/envoy/internal/dispatch/tables/modules_test.go 'package tables'
put "$notes_code" 'package notes'
put "$modules_code" 'package main'
root=$(commit 'the root: the outputs, the notes, the modules, the generator and two packages')
put "$markers/internal--dispatch--notes" ./internal/dispatch/notes/...
listed=$(commit 'main adds a marker under the open branches')
put "$registry_test" 'package registry_test'
registry=$(commit 'main merges the move registry and its test')
add_to_list
pushed=$(commit 'main adds another marker: the push')
git_fixture -C "$seed" push -q "$origin" "$pushed:refs/heads/main" "$root:refs/heads/root"

# merge_onto <name> <main commit> <change>: a branch forked at the root, whose one commit makes
# <change>, and its merge onto <main commit>: that commit's tree with <change> made, its first
# parent <main commit> and its second the branch. Its base is <main commit>. Pushes the merge
# commit to the origin as refs/heads/<name>; sets merge.
merge_onto() {
  local name=$1 base=$2 change=$3 branch tree
  git_fixture -C "$seed" checkout -q --detach "$root"
  "$change"
  branch=$(commit "$name: the change")
  git_fixture -C "$seed" checkout -q --detach "$base"
  "$change"
  git_fixture -C "$seed" add -A
  tree=$(git_fixture -C "$seed" write-tree)
  merge=$(git_fixture -C "$seed" commit-tree "$tree" -p "$base" -p "$branch" -m "Merge $name into main")
  git_fixture -C "$seed" reset -q --hard
  git_fixture -C "$seed" push -q "$origin" "$merge:refs/heads/$name"
}

merge_onto list "$registry" add_to_list
list_merge=$merge
merge_onto move "$registry" move_asks
move_merge=$merge
merge_onto swap "$listed" swap_markers
swap_merge=$merge
merge_onto neither "$registry" edit_go
neither_merge=$merge
merge_onto pr-lint "$registry" edit_lint_file
lint_merge=$merge
# The merges onto main whose cases below only choose a check: name, then change.
declare -A merges=()
for pr in pr-claim:add_claim pr-inline-claim:add_inline_claim pr-note-deleted:delete_note \
  pr-depends:edit_depends pr-baseline:add_baseline_line pr-ignore-line:add_ignore_line \
  pr-nested-module:add_nested_module pr-tables-code:edit_tables_code pr-notes-code:edit_notes_code \
  pr-modules-code:edit_modules_code pr-generator-test:edit_generator_test pr-package:add_package \
  pr-empty-package:empty_package pr-test-package:add_test_package pr-added-file:add_file \
  pr-unloaded-packages:add_unloaded_packages; do
  merge_onto "${pr%%:*}" "$registry" "${pr#*:}"
  merges[${pr%%:*}]=$merge
done

# group <name> <change> <change>: a merge group of two entries on the registry commit, its base:
# the first entry makes the first change, and the second, built on the first, the second. Pushes
# the second entry, the group's head, to the origin as refs/heads/gh-readonly-queue/main/<name>,
# as the queue does; sets first, head and queue_ref.
group() {
  git_fixture -C "$seed" checkout -q --detach "$registry"
  "$2"
  first=$(commit "$1: entry 1")
  "$3"
  head=$(commit "$1: entry 2")
  queue_ref="gh-readonly-queue/main/$1"
  git_fixture -C "$seed" push -q "$origin" "$head:refs/heads/$queue_ref"
}

group pr-1-pr-2-late edit_go add_to_list
late_first=$first
late_head=$head
late_ref=$queue_ref
group pr-3-pr-4-early add_to_list edit_go
early_first=$first
early_head=$head
early_ref=$queue_ref

# fetch-main-history.sh kills every git and git-remote-http process of the runner between its
# attempts, which on a shared machine would be the harness's own. These stand-ins kill nothing
# and find no process, so an attempt that does not complete still cleans up here.
stubs="$work/stubs"
mkdir -p "$stubs"
for tool in pkill pgrep; do
  printf '#!/usr/bin/env bash\nexit 1\n' > "$stubs/$tool"
  chmod +x "$stubs/$tool"
done

# shallow_checkout <branch>: the tree actions/checkout leaves for a run on <branch>, one commit
# deep, in a directory of its own; prints the directory.
shallow_checkout() {
  local dir
  dir=$(mktemp -d "$work/checkout.XXXXXX")
  git_fixture clone -q --depth=1 --no-tags --single-branch --branch "$1" "file://$origin" "$dir"
  echo "$dir"
}

# checkout <branch>: that checkout after the history step, .github/scripts/fetch-main-history.sh,
# which leaves it whole and without the older files, as a test leg's checkout is when the step
# that runs the script runs; prints the directory. A history step that fails leaves no fixture
# a case could pass or fail on its own merits, so it stops the harness with git's output.
checkout() {
  local dir
  dir=$(shallow_checkout "$1")
  if ! (cd "$dir" && PATH="$stubs:$PATH" "$script_dir/fetch-main-history.sh") > "$work/history.log" 2>&1; then
    echo "FAIL: the fixture: the history step failed in the checkout of $1"
    cat "$work/history.log"
    exit 1
  fi
  echo "$dir"
}

# run <dir> <command>...: runs the command in <dir>; sets out (stdout), err (stderr) and status.
# Under `timeout`, so a git read that hung fails its case instead of the job.
run() {
  local dir=$1
  shift
  set +e
  out=$(cd "$dir" && timeout 60 "$@" 2> "$work/err")
  status=$?
  set -e
  err=$(cat "$work/err")
}

# choose <dir> [<base>]: runs the script in <dir> with DISPATCH_MODULES_BASE=<base>, as
# with-legion-base.sh sets it, or with no DISPATCH_MODULES_BASE where no <base> is given.
choose() {
  local dir=$1
  shift
  run "$dir" env ${1:+"DISPATCH_MODULES_BASE=$1"} "$script"
}

# holds <dir> <sha>: true when the commit is in the checkout, for the check to read.
holds() { git -C "$1" cat-file -e "$2^{commit}" 2> /dev/null && echo true || echo false; }

# changed <from> <to>: the files the origin's diff between two commits changes, one line each.
changed() { git_fixture -C "$origin" diff --name-only --no-renames "$1" "$2"; }

echo "fixture: a merge group's change from its base holds every entry, and its head's diff from its first parent the last alone"
check "the late group's first entry changes the Go file alone" "$(is "$(changed "$registry" "$late_first")" "$asks")"
check "its head's diff from the first entry adds the marker" "$(is "$(changed "$late_first" "$late_head")" "$markers/going")"
check "the early group's head's diff from its first entry changes the Go file alone" \
  "$(is "$(changed "$early_first" "$early_head")" "$asks")"
check "and its change from the base adds the marker too" \
  "$(contains "$(changed "$registry" "$early_head")" "^$markers/going\$")"

echo "fixture: a merge's change from its base is its diff from its first parent alone"
check "the neither merge's diff from its second parent changes a marker, which main added" \
  "$(contains "$(changed "$neither_merge^2" "$neither_merge")" "^$markers/")"
check "and so does its diff from its merge base with that parent" \
  "$(contains "$(changed "$(git_fixture -C "$origin" merge-base "$neither_merge^1" "$neither_merge^2")" "$neither_merge")" "^$markers/")"
check "its diff from its first parent, its base, changes the Go file alone" \
  "$(is "$(changed "$neither_merge^1" "$neither_merge")" "$asks")"

echo "case: a merge group whose second entry alone adds a lint package marker runs check --exact"
dir=$(checkout "$late_ref")
check "the history step left the base in the checkout" "$(holds "$dir" "$registry")"
check "and left the checkout whole" "$(is "$(git -C "$dir" rev-parse --is-shallow-repository)" false)"
choose "$dir" "$registry"
check "it answers" "$(is "$status" 0)"
check "it prints check --exact" "$(is "$out" 'check --exact')"
check "it names the change and why" \
  "$(contains "$err" "^dispatch-modules mode: check --exact: the change from $registry, the base, to $late_head changes $markers/going, and it adds no tools/moves/registry/<id>/manifest.json, so it is no move\$")"
check "it raises no error" "$(is "$(contains "$err" '::error')" false)"
check "it leaves the checkout whole: a fetch with a depth here would cut the history of every worktree of a clone" \
  "$(is "$(git -C "$dir" rev-parse --is-shallow-repository)" false)"

echo "case: the same change in a merge_group runs check --exact from the given base"
run "$dir" env GITHUB_EVENT_NAME=merge_group "DISPATCH_MODULES_BASE=$registry" "$script"
check "it answers" "$(is "$status" 0)"
check "it prints check --exact" "$(is "$out" 'check --exact')"
check "it names the change" \
  "$(contains "$err" "^dispatch-modules mode: check --exact: the change from $registry, the base, to $late_head changes $markers/going, ")"

echo "case: the script reads no event: it answers the same for each"
for event in merge_group workflow_dispatch push pull_request; do
  run "$dir" env "GITHUB_EVENT_NAME=$event" "DISPATCH_MODULES_BASE=$registry" "$script"
  check "$event: it prints check --exact" "$(is "$status:$out" '0:check --exact')"
done

echo "case: a merge group whose first entry alone adds a lint package marker runs check --exact at the group's head"
dir=$(checkout "$early_ref")
choose "$dir" "$registry"
check "it answers" "$(is "$status" 0)"
check "it prints check --exact: the base, not the head's first parent, starts the change" "$(is "$out" 'check --exact')"
check "it names the change and why" \
  "$(contains "$err" "^dispatch-modules mode: check --exact: the change from $registry, the base, to $early_head changes $markers/going, and it adds no tools/moves/registry/<id>/manifest.json, so it is no move\$")"

echo "case: a merge that adds a lint package marker (pr-list) runs check --exact"
dir=$(checkout list)
choose "$dir" "$registry"
check "it answers" "$(is "$status" 0)"
check "it prints check --exact" "$(is "$out" 'check --exact')"
check "it names the change and why" \
  "$(contains "$err" "^dispatch-modules mode: check --exact: the change from $registry, the base, to $list_merge changes $markers/going, and it adds no tools/moves/registry/<id>/manifest.json, so it is no move\$")"

echo "case: a merge that adds a move map and edits a marker (pr-move), at a head that holds $registry_test, runs check"
dir=$(checkout move)
check "the change edits a marker" \
  "$(is "$(changed "$registry" "$move_merge" | grep -cxF -e "$markers/internal--dispatch--asks")" 1)"
# The target runs the script from packages/envoy; from the checkout's root or there it reads the same paths.
choose "$dir/packages/envoy" "$registry"
check "it answers" "$(is "$status" 0)"
check "it prints check" "$(is "$out" check)"
check "it names the move and why" \
  "$(contains "$err" "^dispatch-modules mode: check: the change from $registry, the base, to $move_merge is a move: it adds tools/moves/registry/asks-to-questions/manifest.json and the head holds $registry_test\$")"

echo "case: a merge that adds a manifest and swaps two markers' patterns (pr-swap), at a head that holds no $registry_test, runs check --exact"
dir=$(checkout swap)
check "the head holds no $registry_test" "$(is "$(git -C "$dir" ls-tree --name-only HEAD -- "$registry_test")" "")"
choose "$dir" "$listed"
check "it answers" "$(is "$status" 0)"
check "it prints check --exact: a manifest's name alone is no move" "$(is "$out" 'check --exact')"
check "it names the change and why" \
  "$(contains "$err" "^dispatch-modules mode: check --exact: the change from $listed, the base, to $swap_merge changes $markers/internal--dispatch--asks and $markers/internal--dispatch--issues, and it adds tools/moves/registry/swapped/manifest.json but the head holds no $registry_test, so it is no move\$")"

echo "case: a merge that changes no input of write's outputs (pr-neither) runs check"
dir=$(checkout neither)
choose "$dir" "$registry"
check "it answers" "$(is "$status" 0)"
check "it prints check" "$(is "$out" check)"
check "it names the change it read" \
  "$(contains "$err" "^dispatch-modules mode: check: the change from $registry, the base, to $neither_merge changes no marker of $markers, ")"

echo "case: a merge that changes only $config (pr-lint) runs check: the lint file is no output of write"
dir=$(checkout pr-lint)
check "the change edits the lint file alone" "$(is "$(changed "$registry" "$lint_merge")" "$config")"
choose "$dir" "$registry"
check "it answers" "$(is "$status" 0)"
check "it prints check" "$(is "$out" check)"
check "it names the change it read" \
  "$(contains "$err" "^dispatch-modules mode: check: the change from $registry, the base, to $lint_merge ")"

# exact_case <branch> <what it does> <named>: a merge whose change is an input of write's
# outputs runs check --exact and names that input.
exact_case() {
  local branch=$1 does=$2 named=$3
  echo "case: $branch, which $does, runs check --exact"
  dir=$(checkout "$branch")
  choose "$dir" "$registry"
  check "it answers" "$(is "$status" 0)"
  check "it prints check --exact" "$(is "$out" 'check --exact')"
  check "it names the change and the paths that chose it" \
    "$(contains "$err" "^dispatch-modules mode: check --exact: the change from $registry, the base, to ${merges[$branch]} changes $named, and ")"
}
exact_case pr-claim 'adds a claim to a block list of a module note' "$note"
exact_case pr-inline-claim 'adds a claim to a module note whose list is on one line' "$inline_note"
exact_case pr-note-deleted 'deletes a module note' "$inline_note"
exact_case pr-depends "changes a module note's depends_on and no claim" "$note"
exact_case pr-baseline 'adds a line to the baseline' "$baseline"
exact_case pr-ignore-line 'adds an ignore line to packages/envoy/go.mod' "$envoy_mod"
exact_case pr-nested-module 'adds a go.mod, a module of its own, under packages/envoy' packages/envoy/tools/scratch/go.mod
exact_case pr-tables-code 'changes a non-test Go file of internal/dispatch/tables' "$tables_code"
exact_case pr-notes-code 'changes a non-test Go file of the notes parser' "$notes_code"
exact_case pr-modules-code 'changes a non-test Go file of cmd/dispatch-modules' "$modules_code"
exact_case pr-package 'adds a package' 'packages/envoy/internal/dispatch/feed (a package it adds)'
exact_case pr-empty-package 'empties a package' 'packages/envoy/internal/dispatch/issues (a package it empties)'

# check_case <branch> <what it does>: a merge whose change is no input of write's outputs
# runs check.
check_case() {
  local branch=$1 does=$2
  echo "case: $branch, which $does, runs check"
  dir=$(checkout "$branch")
  choose "$dir" "$registry"
  check "it answers" "$(is "$status" 0)"
  check "it prints check" "$(is "$out" check)"
  check "it names the change it read" \
    "$(contains "$err" "^dispatch-modules mode: check: the change from $registry, the base, to ${merges[$branch]} ")"
}
check_case pr-test-package 'adds a directory of test files alone'
check_case pr-added-file 'adds a non-test Go file to a package that holds one'
check_case pr-generator-test 'changes a test file of internal/dispatch/tables'
check_case pr-unloaded-packages "adds and empties packages that go's ... wildcard does not load from packages/envoy"

echo "case: the same merge read from the root, its merge base, runs check --exact: the choice reads the base it is given"
dir=$(checkout neither)
choose "$dir" "$root"
check "it answers" "$(is "$status" 0)"
check "it prints check --exact: main's own marker is in that change" "$(is "$out" 'check --exact')"
check "it names the base" \
  "$(contains "$err" "^dispatch-modules mode: check --exact: the change from $root, the base, to $neither_merge changes $markers/internal--dispatch--notes, ")"

echo "case: the same change in a push to main runs check --exact from the given base"
dir=$(checkout main)
run "$dir" env GITHUB_EVENT_NAME=push "DISPATCH_MODULES_BASE=$registry" "$script"
check "it answers" "$(is "$status" 0)"
check "it prints check --exact" "$(is "$out" 'check --exact')"
check "it names the change" \
  "$(contains "$err" "^dispatch-modules mode: check --exact: the change from $registry, the base, to $pushed changes $markers/going, ")"

echo "case: workflow_dispatch and schedule run check in a checkout one commit deep when its head is the base"
dir=$(shallow_checkout main)
for event in workflow_dispatch schedule; do
  run "$dir" env "GITHUB_EVENT_NAME=$event" "DISPATCH_MODULES_BASE=$pushed" "$script"
  check "$event: it answers" "$(is "$status" 0)"
  check "$event: it prints check" "$(is "$out" check)"
  check "$event: it names the change" \
    "$(contains "$err" "^dispatch-modules mode: check: the change from $pushed, the base, to $pushed ")"
done
check "and neither leaves the checkout any deeper" "$(is "$(git -C "$dir" rev-list --count HEAD)" 1)"

echo "case: a root commit with no first parent runs check when it is the given base"
dir=$(checkout root)
choose "$dir" "$root"
check "it answers" "$(is "$status" 0)"
check "it prints check" "$(is "$out" check)"
check "it names the base and head" \
  "$(contains "$err" "^dispatch-modules mode: check: the change from $root, the base, to $root ")"

echo "case: the script reads the checkout alone, with nothing of its origin"
dir=$(checkout "$late_ref")
git -C "$dir" remote set-url origin "file://$work/gone.git"
choose "$dir" "$registry"
check "it answers with its origin gone" "$(is "$status" 0)"
check "it prints check --exact, as it does with the origin in reach" "$(is "$out" 'check --exact')"
check "it raises no error" "$(is "$(contains "$err" '::error')" false)"

echo "case: the script reads the checkout alone, with nothing of its origin, on a change to a module note"
dir=$(checkout pr-inline-claim)
git -C "$dir" remote set-url origin "file://$work/gone.git"
check "the checkout holds no copy of the note at the merge's base, which a read of the note's lines would fetch" \
  "$(is "$(git -C "$dir" cat-file -e "$registry:$inline_note" 2> /dev/null && echo held)" "")"
choose "$dir" "$registry"
check "it answers with its origin gone" "$(is "$status" 0)"
check "it prints check --exact, as it does with the origin in reach" "$(is "$out" 'check --exact')"
check "it raises no error" "$(is "$(contains "$err" '::error')" false)"

echo "case: through with-legion-base.sh, as //.github/scripts:dispatch_boundary runs it, the base in LEGION_BASE_SHA"
dir=$(checkout "$late_ref")
# The wrapper runs its command from the root of the checkout it is in.
mkdir -p "$dir/.github/scripts"
cp "$script_dir/with-legion-base.sh" "$dir/.github/scripts/"
run "$dir" env "LEGION_BASE_SHA=$registry" "$dir/.github/scripts/with-legion-base.sh" DISPATCH_MODULES_BASE "$script"
check "it answers" "$(is "$status" 0)"
check "it prints check --exact" "$(is "$out" 'check --exact')"
check "it reads the base the wrapper set" \
  "$(contains "$err" "^dispatch-modules mode: check --exact: the change from $registry, the base, to $late_head changes $markers/going, ")"
run "$dir" env CI_COMPARISON_KIND=none "$dir/.github/scripts/with-legion-base.sh" DISPATCH_MODULES_BASE "$script"
check "with the no-base fact it answers" "$(is "$status" 0)"
check "and prints check" "$(is "$out" check)"
check "and names the no-base fact as why" \
  "$(contains "$err" "^dispatch-modules mode: check: this run has no base (CI_COMPARISON_KIND=none), so it reads no change against one\$")"

echo "case: a base the checkout does not hold, in a checkout one commit deep that the history step did not reach, is refused"
dir=$(shallow_checkout "$late_ref")
check "the checkout does not hold the base" "$(is "$(holds "$dir" "$registry")" false)"
choose "$dir" "$registry"
check "it exits 2" "$(is "$status" 2)"
check "it prints no check" "$(is "$out" "")"
check "it names the base, what is unknown, and the step that fetches the history" \
  "$(contains "$err" "^::error file=.github/scripts/dispatch-modules-mode.sh::DISPATCH_MODULES_BASE ($registry) names no commit this checkout holds, so whether the change is a move, or changes an input of write's outputs, is unknown: a job of ci.yaml runs .github/scripts/fetch-main-history.sh after its checkout, which fetches HEAD's and main's whole history\$")"
check "it fetches nothing to settle it: the base is still not in the checkout" \
  "$(is "$(holds "$dir" "$registry")" false)"
check "and leaves the checkout one commit deep" "$(is "$(git -C "$dir" rev-list --count HEAD)" 1)"

echo "case: a pull_request in a checkout one commit deep is refused when its given base is missing"
dir=$(shallow_checkout list)
check "the checkout holds no base of the merge" "$(is "$(holds "$dir" "$registry")" false)"
run "$dir" env GITHUB_EVENT_NAME=pull_request "DISPATCH_MODULES_BASE=$registry" "$script"
check "it exits 2" "$(is "$status" 2)"
check "it prints no check" "$(is "$out" "")"
check "it names the base, what is unknown, and the history step" \
  "$(contains "$err" "^::error file=.github/scripts/dispatch-modules-mode.sh::DISPATCH_MODULES_BASE ($registry) names no commit this checkout holds, so whether the change is a move, or changes an input of write's outputs, is unknown: a job of ci.yaml runs .github/scripts/fetch-main-history.sh after its checkout, which fetches HEAD's and main's whole history\$")"
check "it fetches nothing to settle it: the base is still not in the checkout" \
  "$(is "$(holds "$dir" "$registry")" false)"
check "and leaves the checkout one commit deep" "$(is "$(git -C "$dir" rev-list --count HEAD)" 1)"

echo "case: a base that names no commit is refused"
dir=$(checkout "$late_ref")
for base in "$(git_fixture -C "$origin" rev-parse "$registry^{tree}")" 0000000000000000000000000000000000000000 --help; do
  choose "$dir" "$base"
  check "'$base': it exits 2" "$(is "$status" 2)"
  check "'$base': it prints no check" "$(is "$out" "")"
  check "'$base': it names the base" \
    "$(contains "$err" "^::error file=.github/scripts/dispatch-modules-mode.sh::DISPATCH_MODULES_BASE ($base) names no commit this checkout holds, ")"
done

echo "case: a run with no base, the no-base fact CI_COMPARISON_KIND=none, runs check, on a change from main held to check --exact"
dir=$(shallow_checkout "$late_ref")
git -C "$dir" remote set-url origin "file://$work/gone.git"
CI_COMPARISON_KIND=none choose "$dir"
check "it answers with its origin gone" "$(is "$status" 0)"
check "it prints check" "$(is "$out" check)"
check "it names why" \
  "$(contains "$err" "^dispatch-modules mode: check: this run has no base (CI_COMPARISON_KIND=none), so it reads no change against one\$")"
check "it raises no error" "$(is "$(contains "$err" '::error')" false)"
check "it reads no history: the checkout the history step did not reach is one commit deep" \
  "$(is "$(git -C "$dir" rev-list --count HEAD)" 1)"

echo "case: with no base an event in the environment chooses nothing and fetches nothing"
run "$dir" env CI_COMPARISON_KIND=none GITHUB_EVENT_NAME=pull_request "$script"
check "it answers with its origin gone" "$(is "$status" 0)"
check "it prints check, not check --exact" "$(is "$out" check)"
check "the base is still not in the checkout" "$(is "$(holds "$dir" "$registry")" false)"

echo "case: CI_COMPARISON_KIND of another value exits 2 and prints no check"
for kind in commit '' NONE; do
  CI_COMPARISON_KIND=$kind choose "$dir"
  check "CI_COMPARISON_KIND='$kind': it exits 2" "$(is "$status" 2)"
  check "CI_COMPARISON_KIND='$kind': it prints no check" "$(is "$out" '')"
  check "CI_COMPARISON_KIND='$kind': it names the value" \
    "$(contains "$err" "^::error file=.github/scripts/dispatch-modules-mode.sh::CI_COMPARISON_KIND is '$kind' and DISPATCH_MODULES_BASE is '': a run with no base carries CI_COMPARISON_KIND=none")"
done

echo "case: the no-base fact beside a base exits 2 and prints no check"
CI_COMPARISON_KIND=none choose "$dir" "$registry"
check "it exits 2" "$(is "$status" 2)"
check "it prints no check" "$(is "$out" '')"
check "it names both" \
  "$(contains "$err" "^::error file=.github/scripts/dispatch-modules-mode.sh::CI_COMPARISON_KIND is 'none' and DISPATCH_MODULES_BASE is '$registry': a run with no base carries CI_COMPARISON_KIND=none and no base, and a run with a base carries no CI_COMPARISON_KIND\$")"

echo "case: a run with neither a base nor the no-base fact exits 2 and prints no check"
choose "$dir"
check "it exits 2" "$(is "$status" 2)"
check "it prints no check" "$(is "$out" '')"
check "it names the variable and the wrapper that sets it" \
  "$(contains "$err" "^::error file=.github/scripts/dispatch-modules-mode.sh::DISPATCH_MODULES_BASE is not set, so this run has no base to read the change from: //.github/scripts:dispatch_boundary runs dispatch-boundary.sh through .github/scripts/with-legion-base.sh, which sets it to LEGION_BASE_SHA")"
run "$dir" env DISPATCH_MODULES_BASE= "$script"
check "an empty DISPATCH_MODULES_BASE exits 2 too" "$(is "$status" 2)"
check "and prints no check" "$(is "$out" '')"

summary "the choice of check or check --exact for each change from the run's base"
