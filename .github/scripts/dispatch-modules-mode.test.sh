#!/usr/bin/env bash
# Tests for `dispatch-modules-mode.sh`: the check that "Dispatch reaches Envoy through public
# packages" (//.github/scripts:dispatch_boundary) runs first, `check --exact` or `check`, for each
# event and each kind of change.
#
# The fixture origin's main: a root that holds the lint file (packages/envoy/.golangci-boundaries.yml,
# a rule written by hand and nothing between its markers, as it is committed), write's outputs (two
# lint package markers in packages/envoy/internal/dispatch/tables/lint-packages, and the baseline),
# two module notes, one with its claims in a block list and one with them on one line,
# packages/envoy/go.mod and the nested module packages/envoy/infra, a Go file in each directory of
# the code that makes write's outputs, and two Go packages; a commit that adds a marker, as main
# moves on under an open pull request; one that adds tools/moves/registry/registry_test.go; and a
# pushed commit that adds another marker.
# Each pull request's branch forks at the root, and the commit a run checks out for it is a merge
# commit onto main, its first parent main and its second the branch, as GitHub makes
# refs/pull/<n>/merge: so the diff from the second parent, or from the merge base, holds main's own
# edits of the markers, and only the diff from the first parent is the change. A merge-group entry is
# a commit on main, and a push's or a schedule's commit is main's tip. Each case makes the
# checkout CI makes: a clone of its ref one commit deep, as actions/checkout leaves a run's tree
# (over file://, so git honours --depth), and then .github/scripts/fetch-main-history.sh in it,
# the step every job of ci.yaml that reads history runs after its checkout, which leaves the
# checkout whole and the older files out of it. The script fetches nothing of its own: one case
# runs it with the checkout's origin gone, on a change to a module note whose older copy the
# checkout lacks, and reads the same answer. The last cases run it in a
# checkout the history step did not reach, one commit deep, where it refuses the pull request
# whose first parent it cannot read and answers every other event; at a commit that has no first
# parent; and with the no-base fact of a run outside CI, CI_COMPARISON_KIND=none, under which it
# chooses check, reads no event and reads no history.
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
# The no-base cases set the no-base fact themselves.
unset CI_COMPARISON_KIND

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
listed=$(commit 'main adds a marker under the open pull requests')
put "$registry_test" 'package registry_test'
registry=$(commit 'main merges the move registry and its test')
add_to_list
pushed=$(commit 'main adds another marker: the push')
git_fixture -C "$seed" push -q "$origin" "$pushed:refs/heads/main" "$root:refs/heads/root"

# pull_request <name> <main commit> <change>: a pull request's branch forked at the root, whose
# one commit makes <change>, and the merge commit a run checks out for it: <main commit>'s tree
# with <change> made, its first parent <main commit> and its second the branch. Pushes the merge
# commit to the origin as refs/heads/<name>; sets branch and merge.
pull_request() {
  local name=$1 base=$2 change=$3 tree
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

pull_request pr-list "$registry" add_to_list
list_merge=$merge
list_branch=$branch
pull_request pr-move "$registry" move_asks
move_merge=$merge
pull_request pr-swap "$listed" swap_markers
swap_merge=$merge
pull_request pr-neither "$registry" edit_go
neither_merge=$merge
pull_request pr-lint "$registry" edit_lint_file
lint_merge=$merge
# The pull requests onto main whose cases below only choose a check: name, then change.
declare -A merges=()
for pr in pr-claim:add_claim pr-inline-claim:add_inline_claim pr-note-deleted:delete_note \
  pr-depends:edit_depends pr-baseline:add_baseline_line pr-ignore-line:add_ignore_line \
  pr-nested-module:add_nested_module pr-tables-code:edit_tables_code pr-notes-code:edit_notes_code \
  pr-modules-code:edit_modules_code pr-generator-test:edit_generator_test pr-package:add_package \
  pr-empty-package:empty_package pr-test-package:add_test_package pr-added-file:add_file \
  pr-unloaded-packages:add_unloaded_packages; do
  pull_request "${pr%%:*}" "$registry" "${pr#*:}"
  merges[${pr%%:*}]=$merge
done

# The commit the queue builds for a group's one entry: pr-list's change on main.
git_fixture -C "$seed" checkout -q --detach "$registry"
add_to_list
entry=$(commit 'merge group entry: pr-list')
queue_ref="gh-readonly-queue/main/pr-1-$list_branch"
git_fixture -C "$seed" push -q "$origin" "$entry:refs/heads/$queue_ref"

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
# which leaves it whole and without the older files, as the lint job's checkout is when the step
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

# choose <dir> <event>: runs the script in <dir> as a run of <event> would; sets out (stdout),
# err (stderr) and status. Under `timeout`, so a git read that hung fails its case instead of the
# job.
# An empty <event> is a run with no event: the script reads ${GITHUB_EVENT_NAME:?}, which takes an
# empty value for an unset one.
choose() {
  set +e
  out=$(cd "$1" && GITHUB_EVENT_NAME=$2 timeout 60 "$script" 2> "$work/err")
  status=$?
  set -e
  err=$(cat "$work/err")
}

# holds <dir> <sha>: true when the commit is in the checkout, for the check to read.
holds() { git -C "$1" cat-file -e "$2^{commit}" 2> /dev/null && echo true || echo false; }

# changed <from> <to>: the files the origin's diff between two commits changes, one line each.
changed() { git_fixture -C "$origin" diff --name-only --no-renames "$1" "$2"; }

echo "fixture: only the diff from a merge's first parent is its change"
check "pr-neither's diff from its second parent changes a marker, which main added" \
  "$(contains "$(changed "$neither_merge^2" "$neither_merge")" "^$markers/")"
check "and so does its diff from its merge base with that parent" \
  "$(contains "$(changed "$(git_fixture -C "$origin" merge-base "$neither_merge^1" "$neither_merge^2")" "$neither_merge")" "^$markers/")"
check "its diff from its first parent changes the Go file alone" \
  "$(is "$(changed "$neither_merge^1" "$neither_merge")" "$asks")"

echo "case: a pull_request whose change adds a lint package marker runs check --exact"
dir=$(checkout pr-list)
check "the history step left the merge's first parent in the checkout" "$(holds "$dir" "$registry")"
check "and left the checkout whole" "$(is "$(git -C "$dir" rev-parse --is-shallow-repository)" false)"
choose "$dir" pull_request
check "it answers" "$(is "$status" 0)"
check "it prints check --exact" "$(is "$out" 'check --exact')"
check "it names the change and why" \
  "$(contains "$err" "^dispatch-modules mode: check --exact: this pull_request run's change from $registry, the first parent of $list_merge, changes $markers/going, and it adds no tools/moves/registry/<id>/manifest.json, so it is no move\$")"
check "it raises no error" "$(is "$(contains "$err" '::error')" false)"
check "it leaves the checkout whole: a fetch with a depth here would cut the history of every worktree of a clone" \
  "$(is "$(git -C "$dir" rev-parse --is-shallow-repository)" false)"

echo "case: the same change in a merge_group runs check"
dir=$(checkout "$queue_ref")
choose "$dir" merge_group
check "it answers" "$(is "$status" 0)"
check "it prints check" "$(is "$out" check)"
check "it names why" \
  "$(contains "$err" "^dispatch-modules mode: check: this merge_group run is no pull request, and only a pull request's change to an output is held to write's bytes\$")"

echo "case: the same change in a push to main runs check"
dir=$(checkout main)
choose "$dir" push
check "it answers" "$(is "$status" 0)"
check "it prints check" "$(is "$out" check)"
check "it names why" "$(contains "$err" "^dispatch-modules mode: check: this push run is no pull request, ")"

echo "case: a pull_request that adds a move map and edits a marker, at a head that holds $registry_test, runs check"
dir=$(checkout pr-move)
check "the change edits a marker" \
  "$(is "$(changed "$move_merge^1" "$move_merge" | grep -cxF -e "$markers/internal--dispatch--asks")" 1)"
# The step runs the script from packages/envoy; from the checkout's root (other cases) or there it reads the same paths.
choose "$dir/packages/envoy" pull_request
check "it answers" "$(is "$status" 0)"
check "it prints check" "$(is "$out" check)"
check "it names the move and why" \
  "$(contains "$err" "^dispatch-modules mode: check: this pull_request run's change from $registry, the first parent of $move_merge, is a move: it adds tools/moves/registry/asks-to-questions/manifest.json and the head holds $registry_test\$")"

echo "case: a pull_request that adds a manifest and swaps two markers' patterns, at a head that holds no $registry_test, runs check --exact"
dir=$(checkout pr-swap)
check "the head holds no $registry_test" "$(is "$(git -C "$dir" ls-tree --name-only HEAD -- "$registry_test")" "")"
choose "$dir" pull_request
check "it answers" "$(is "$status" 0)"
check "it prints check --exact: a manifest's name alone is no move" "$(is "$out" 'check --exact')"
check "it names the change and why" \
  "$(contains "$err" "^dispatch-modules mode: check --exact: this pull_request run's change from $listed, the first parent of $swap_merge, changes $markers/internal--dispatch--asks and $markers/internal--dispatch--issues, and it adds tools/moves/registry/swapped/manifest.json but the head holds no $registry_test, so it is no move\$")"

echo "case: a pull_request that changes no input of write's outputs runs check"
dir=$(checkout pr-neither)
choose "$dir" pull_request
check "it answers" "$(is "$status" 0)"
check "it prints check" "$(is "$out" check)"
check "it names why" \
  "$(contains "$err" "^dispatch-modules mode: check: this pull_request run's change from $registry, the first parent of $neither_merge, changes no input of write's outputs: no marker of $markers, not $baseline, no module note under .dispatch/architecture, no go.mod under packages/envoy, no non-test Go file of the code that makes write's outputs, and no package that it adds or empties\$")"

echo "case: a pull_request that changes only $config runs check: the lint file is no output of write"
dir=$(checkout pr-lint)
check "the change edits the lint file alone" "$(is "$(changed "$lint_merge^1" "$lint_merge")" "$config")"
choose "$dir" pull_request
check "it answers" "$(is "$status" 0)"
check "it prints check" "$(is "$out" check)"
check "it names why" \
  "$(contains "$err" "^dispatch-modules mode: check: this pull_request run's change from $registry, the first parent of $lint_merge, changes no input of write's outputs: ")"

# exact_case <branch> <what it does> <named>: a pull request whose change is an input of write's
# outputs runs check --exact and names that input.
exact_case() {
  local branch=$1 does=$2 named=$3
  echo "case: $branch, which $does, runs check --exact"
  dir=$(checkout "$branch")
  choose "$dir" pull_request
  check "it answers" "$(is "$status" 0)"
  check "it prints check --exact" "$(is "$out" 'check --exact')"
  check "it names the change and why" \
    "$(contains "$err" "^dispatch-modules mode: check --exact: this pull_request run's change from $registry, the first parent of ${merges[$branch]}, changes $named, and it adds no tools/moves/registry/<id>/manifest.json, so it is no move\$")"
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

# check_case <branch> <what it does>: a pull request whose change is no input of write's outputs
# runs check.
check_case() {
  local branch=$1 does=$2
  echo "case: $branch, which $does, runs check"
  dir=$(checkout "$branch")
  choose "$dir" pull_request
  check "it answers" "$(is "$status" 0)"
  check "it prints check" "$(is "$out" check)"
  check "it names why" \
    "$(contains "$err" "^dispatch-modules mode: check: this pull_request run's change from $registry, the first parent of ${merges[$branch]}, changes no input of write's outputs: ")"
}
check_case pr-test-package 'adds a directory of test files alone'
check_case pr-added-file 'adds a non-test Go file to a package that holds one'
check_case pr-generator-test 'changes a test file of internal/dispatch/tables'
check_case pr-unloaded-packages "adds and empties packages that go's ... wildcard does not load from packages/envoy"

echo "case: a workflow_dispatch and a schedule run check, in a checkout one commit deep: no event but a pull request reads history"
dir=$(shallow_checkout main)
for event in workflow_dispatch schedule; do
  choose "$dir" "$event"
  check "$event: it answers" "$(is "$status" 0)"
  check "$event: it prints check" "$(is "$out" check)"
  check "$event: it names why" "$(contains "$err" "^dispatch-modules mode: check: this $event run is no pull request, ")"
done
check "and neither leaves the checkout any deeper" "$(is "$(git -C "$dir" rev-list --count HEAD)" 1)"

echo "case: a pull_request in a checkout one commit deep, which the history step did not reach, is refused"
dir=$(shallow_checkout pr-list)
check "the checkout holds no first parent of the merge" "$(is "$(holds "$dir" "$registry")" false)"
choose "$dir" pull_request
check "it exits 2" "$(is "$status" 2)"
check "it prints no check" "$(is "$out" "")"
check "it names the commit whose first parent it cannot read, what is unknown, and the step that fetches the history" \
  "$(contains "$err" "^::error file=.github/scripts/dispatch-modules-mode.sh::$list_merge, the commit this pull_request run checked out, has no first parent this checkout can read, so whether the change is a move, or changes an input of write's outputs, is unknown: a job of ci.yaml runs .github/scripts/fetch-main-history.sh after its checkout, which fetches HEAD's whole history\$")"
check "it fetches nothing to settle it: the first parent is still not in the checkout" \
  "$(is "$(holds "$dir" "$registry")" false)"
check "and leaves the checkout one commit deep" "$(is "$(git -C "$dir" rev-list --count HEAD)" 1)"
dir=$(checkout root)
choose "$dir" pull_request
check "at a commit with no first parent it exits 2 too" "$(is "$status" 2)"
check "and prints no check" "$(is "$out" "")"
check "and names the commit" \
  "$(contains "$err" "^::error file=.github/scripts/dispatch-modules-mode.sh::$root, the commit this pull_request run checked out, has no first parent this checkout can read, ")"

echo "case: the script reads the checkout alone, with nothing of its origin, on a change to a module note"
dir=$(checkout pr-inline-claim)
git -C "$dir" remote set-url origin "file://$work/gone.git"
check "the checkout holds no copy of the note at the merge's first parent, which a read of the note's lines would fetch" \
  "$(is "$(git -C "$dir" cat-file -e "${merges[pr-inline-claim]}^1:$inline_note" 2> /dev/null && echo held)" "")"
choose "$dir" pull_request
check "it answers with its origin gone" "$(is "$status" 0)"
check "it prints check --exact, as it does with the origin in reach" "$(is "$out" 'check --exact')"
check "it raises no error" "$(is "$(contains "$err" '::error')" false)"

echo "case: a run with no base and no event runs check, on a change a pull request would hold to check --exact"
dir=$(shallow_checkout pr-list)
CI_COMPARISON_KIND=none choose "$dir" ''
check "it answers" "$(is "$status" 0)"
check "it prints check" "$(is "$out" check)"
check "it names why" \
  "$(contains "$err" "^dispatch-modules mode: check: this run has no base (CI_COMPARISON_KIND=none), so it reads no change against one and no event\$")"
check "it raises no error" "$(is "$(contains "$err" '::error')" false)"
check "it reads no history: the checkout the history step did not reach is one commit deep" \
  "$(is "$(git -C "$dir" rev-list --count HEAD)" 1)"

echo "case: with no base an event in the environment chooses nothing and fetches nothing"
dir=$(shallow_checkout pr-list)
git -C "$dir" remote set-url origin "file://$work/gone.git"
CI_COMPARISON_KIND=none choose "$dir" pull_request
check "it answers with its origin gone" "$(is "$status" 0)"
check "it prints check, not check --exact" "$(is "$out" check)"
check "the merge's first parent is still not in the checkout" "$(is "$(holds "$dir" "$registry")" false)"

echo "case: CI_COMPARISON_KIND of another value exits 2 and prints no check"
dir=$(shallow_checkout main)
for kind in commit '' NONE; do
  CI_COMPARISON_KIND=$kind choose "$dir" merge_group
  check "CI_COMPARISON_KIND='$kind': it exits 2" "$(is "$status" 2)"
  check "CI_COMPARISON_KIND='$kind': it prints no check" "$(is "$out" '')"
  check "CI_COMPARISON_KIND='$kind': it names the value" \
    "$(contains "$err" "^::error file=.github/scripts/dispatch-modules-mode.sh::CI_COMPARISON_KIND is '$kind': a run with no base passes none")"
done

echo "case: a run with neither an event nor the no-base fact still fails"
choose "$dir" ''
check "it does not answer" "$(is "$(is "$status" 0)" false)"
check "it prints no check" "$(is "$out" '')"

summary "the choice of check or check --exact for each event and change"
