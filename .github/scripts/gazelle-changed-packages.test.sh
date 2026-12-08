#!/usr/bin/env bash
# Tests for `gazelle-changed-packages.sh`: a pull request's changed Go packages are held to the
# BUILD.bazel files Gazelle writes for them, and nothing else is.
#
# The fixture origin has main and, for each case, a pull request branch and the merge commit
# GitHub would build the run on (refs/pull/<n>/merge, first parent main). Each case checks that
# merge commit out as lint's checkout leaves it, one commit deep, and fetches its first parent one
# commit deep without blobs, as lint's step "Fetch the base commits the daemon API contract check,
# ShellCheck and the quality report read" does, so the script reads what CI gives it. Bazel is a
# stand-in (BAZEL): `run --config=ci //:gazelle` writes, for each directory holding a .go file, a
# BUILD.bazel listing those files, as Gazelle writes one per Go package, and records each call. A
# prepared pull request commits what the stand-in writes, as a developer commits what Gazelle
# writes. main holds pkg/a and pkg/gone prepared, and pkg/stale with a BUILD.bazel the stand-in
# rewrites, the drift a pull request that does not touch the package is not blamed for. The root
# BUILD.bazel excludes tools, packages/envoy/infra, testdata Go files and node_modules; excluded-only
# changes run no Bazel, including when an excluded file is deleted or moved.
#
# Run from anywhere: .github/scripts/gazelle-changed-packages.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

# The fixtures are judged on git's defaults wherever the harness runs, so every git variable the
# environment sets goes before any git runs, and every git runs with no configuration file of the
# machine or of the user (GIT_CONFIG_GLOBAL, GIT_CONFIG_NOSYSTEM): a Legion pod sets configuration
# through GIT_CONFIG_COUNT, and GIT_DIR would point every case at another repository.
while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
unset BAZEL

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script="$script_dir/gazelle-changed-packages.sh"

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# No case may find a repository above its directory: the script's git must read the fixture
# checkout, never the checkout this harness runs in.
export GIT_CEILING_DIRECTORIES=$work

git_fixture() { git -c user.name='CI test' -c user.email=ci-test@example.com "$@"; }

fake="$work/bin/bazel"
mkdir -p "$work/bin"
cat > "$fake" <<'SH'
#!/usr/bin/env bash
# The Bazel stand-in. Every call is recorded in $FAKE_BAZEL_CALLS; any command but
# `run --config=ci //:gazelle` is refused, and FAKE_GAZELLE_STATUS makes that one fail.
set -euo pipefail
printf '%s\n' "$*" >> "$FAKE_BAZEL_CALLS"
if [ "$*" != "run --config=ci //:gazelle" ]; then
  echo "the stand-in bazel runs run --config=ci //:gazelle alone, not: $*" >&2
  exit 2
fi
if [ -n "${FAKE_GAZELLE_STATUS:-}" ]; then
  echo "gazelle: the stand-in fails as the case asks" >&2
  exit "$FAKE_GAZELLE_STATUS"
fi
find . -path ./.git -prune -o -type f -name '*.go' -print | sed 's|/[^/]*$||' | sort -u |
  while IFS= read -r dir; do
    {
      echo "# The Gazelle stand-in's rule for this package."
      for file in "$dir"/*.go; do echo "go_file(\"${file##*/}\")"; done
    } > "$dir/BUILD.bazel"
  done
SH
chmod +x "$fake"

# gazelle <dir>: runs the stand-in in <dir>, as a developer runs Gazelle before a commit.
gazelle() { (cd "$1" && FAKE_BAZEL_CALLS=/dev/null "$fake" run --config=ci //:gazelle); }

origin="$work/origin.git"
git_fixture init -q --bare -b main "$origin"
# GitHub serves any commit reachable from a ref by its sha, and a fetch without blobs.
git_fixture -C "$origin" config uploadpack.allowReachableSHA1InWant true
git_fixture -C "$origin" config uploadpack.allowFilter true
seed="$work/seed"
git_fixture init -q -b main "$seed"
mkdir -p "$seed/pkg/a/testdata" "$seed/pkg/gone" "$seed/pkg/stale" "$seed/tools" "$seed/web/node_modules/dep"
echo 'package a' > "$seed/pkg/a/a.go"
echo 'package gone' > "$seed/pkg/gone/gone.go"
echo 'package stale' > "$seed/pkg/stale/stale.go"
echo 'package source' > "$seed/tools/source.go"
echo 'package fixture' > "$seed/pkg/a/testdata/source.go"
echo 'package dependency' > "$seed/web/node_modules/dep/source.go"
printf '%s\n' '# gazelle:exclude tools' '# gazelle:exclude packages/envoy/infra' \
  '# gazelle:exclude **/testdata/**/*.go' '# gazelle:exclude **/node_modules' > "$seed/BUILD.bazel"
echo '# A fixture.' > "$seed/README.md"
gazelle "$seed"
echo '# A BUILD.bazel no Gazelle wrote.' > "$seed/pkg/stale/BUILD.bazel"
git_fixture -C "$seed" add -A
git_fixture -C "$seed" commit -q -m 'main: pkg/a and pkg/gone prepared, pkg/stale stale'
git_fixture -C "$seed" push -q "$origin" main
# A second commit, so main's tip has the one parent a commit pushed to a branch has.
echo '# The fixture of gazelle-changed-packages.test.sh.' >> "$seed/README.md"
git_fixture -C "$seed" commit -q -am 'main: README edited'
git_fixture -C "$seed" push -q "$origin" main

# pull <n> <change>: commits <change>, a function run in the seed, on a branch from main, and
# pushes the merge commit GitHub would build pull request <n>'s run on, first parent main, as
# refs/pull/<n>/merge; prints its sha.
pull() {
  git_fixture -C "$seed" switch -q -c "pull-$1" main
  (cd "$seed" && "$2")
  git_fixture -C "$seed" add -A
  git_fixture -C "$seed" commit -q --allow-empty -m "pull request $1"
  git_fixture -C "$seed" switch -q --detach main
  git_fixture -C "$seed" merge -q --no-ff -m "Merge pull request $1 into main" "pull-$1"
  git_fixture -C "$seed" push -q "$origin" "HEAD:refs/pull/$1/merge"
  git -C "$seed" rev-parse HEAD
  git_fixture -C "$seed" switch -q main
}

# checkout <name> <sha>: the commit checked out one commit deep, as actions/checkout leaves a run's
# tree, and its first parent, where it has one, fetched one commit deep without blobs, as lint's
# base-commits step fetches it; prints the directory.
checkout() {
  local dir="$work/checkout-$1" parent
  git_fixture init -q "$dir"
  git_fixture -C "$dir" remote add origin "file://$origin"
  git_fixture -C "$dir" fetch -q --no-tags --depth=1 origin "$2"
  git_fixture -C "$dir" checkout -q --detach FETCH_HEAD
  parent=$(git -C "$dir" cat-file commit HEAD | sed -n '2s/^parent //p')
  if [ -n "$parent" ]; then
    git_fixture -C "$dir" fetch -q --no-tags --depth=1 --filter=blob:none origin "$parent"
  fi
  echo "$dir"
}

# run_check <dir> <name> [<argument>...]: runs the script in <dir> with the stand-in as BAZEL,
# recording its calls in $work/calls-<name>; sets out (stdout and stderr), status and calls.
run_check() {
  local dir=$1 name=$2
  shift 2
  set +e
  out=$(cd "$dir" && BAZEL="$fake" FAKE_BAZEL_CALLS="$work/calls-$name" timeout 60 "$script" "$@" 2>&1)
  status=$?
  set -e
  calls=$(cat "$work/calls-$name" 2> /dev/null || true)
}

# check_excluded <dir> <name>: both modes must succeed without invoking even a failing Bazel.
check_excluded() {
  FAKE_GAZELLE_STATUS=3 run_check "$1" "$2"
  check "it exits 0 even when Bazel would fail" "$(is "$status" 0)"
  check "it calls no Bazel" "$(is "$calls" '')"
  FAKE_GAZELLE_STATUS=3 run_check "$1" "$2-list" --list
  check "--list exits 0" "$(is "$status" 0)"
  check "and lists no package" "$(is "$out" '')"
  check "--list calls no Bazel" "$(is "$calls" '')"
}

# shellcheck disable=SC2016 # the script's message, backticks and all; nothing runs them
fix='run `bazel run //:gazelle` from the repository root and commit the BUILD.bazel files it writes'

prepared_add() {
  mkdir -p pkg/new
  echo 'package new' > pkg/new/new.go
  echo 'package a' > pkg/a/b.go
  gazelle .
  git checkout -q -- pkg/stale/BUILD.bazel
}
echo "case: a pull request that adds Go files and commits what Gazelle writes passes"
sha=$(pull 1 prepared_add)
dir=$(checkout prepared "$sha")
check "the checkout is one commit deep" "$(is "$(git -C "$dir" rev-parse --is-shallow-repository)" true)"
run_check "$dir" prepared
check "it exits 0" "$(is "$status" 0)"
check "it names both changed packages" "$(contains "$out" '^  pkg/a$')"
check "  pkg/new among them" "$(contains "$out" '^  pkg/new$')"
check "it says each BUILD.bazel is Gazelle's" "$(contains "$out" "^Each changed Go package's BUILD.bazel is the one Gazelle writes$")"
check "it runs Gazelle once, through BAZEL, with the ci configuration" "$(is "$calls" 'run --config=ci //:gazelle')"
check "and Gazelle rewrote main's stale package, which the check reads no further" \
  "$(is "$(git -C "$dir" status --porcelain)" ' M pkg/stale/BUILD.bazel')"

unprepared_add() { echo 'package a' > pkg/a/c.go; }
echo "case: a Go file added to a package whose BUILD.bazel the pull request leaves fails"
sha=$(pull 2 unprepared_add)
dir=$(checkout unprepared "$sha")
run_check "$dir" unprepared
check "it exits 1" "$(is "$status" 1)"
check "it lists the BUILD.bazel Gazelle changed" "$(contains "$out" '^ M pkg/a/BUILD.bazel$')"
check "it prints the line Gazelle added" "$(contains "$out" '^+go_file("c.go")$')"
check "it prints the one command that fixes it" "$(contains "$out" "$fix")"
check "and the error names the script" "$(contains "$out" '^::error file=.github/scripts/gazelle-changed-packages.sh::')"

new_package() {
  mkdir -p pkg/fresh
  echo 'package fresh' > pkg/fresh/fresh.go
}
echo "case: a new Go package with no BUILD.bazel fails"
sha=$(pull 3 new_package)
dir=$(checkout new-package "$sha")
run_check "$dir" new-package
check "it exits 1" "$(is "$status" 1)"
check "it lists the BUILD.bazel Gazelle wrote as untracked" "$(contains "$out" '^?? pkg/fresh/BUILD.bazel$')"
check "it prints that new file whole" \
  "$(contains "$out" '^--- pkg/fresh/BUILD.bazel, a file Gazelle wrote where the pull request has none:$')"
check "  with its rule" "$(contains "$out" '^go_file("fresh.go")$')"
check "it prints the one command that fixes it" "$(contains "$out" "$fix")"

beside_stale() {
  echo 'package a // edited' > pkg/a/a.go
  gazelle .
  git checkout -q -- pkg/stale/BUILD.bazel
}
echo "case: a prepared pull request passes while a package it does not touch is stale"
beside=$(pull 4 beside_stale)
dir=$(checkout beside-stale "$beside")
run_check "$dir" beside-stale
check "it exits 0" "$(is "$status" 0)"
check "it checks pkg/a alone" "$(contains "$out" '^Gazelle checks the BUILD.bazel of 1 Go package(s)')"
check "and Gazelle did rewrite the stale package, which is not this pull request's" \
  "$(contains "$(git -C "$dir" status --porcelain)" '^ M pkg/stale/BUILD.bazel$')"

echo "case: a Gazelle that exits non-zero fails the check"
# The prepared pull request of the case above, so only Gazelle's own status can fail it.
dir=$(checkout gazelle-fails "$beside")
FAKE_GAZELLE_STATUS=3 run_check "$dir" gazelle-fails
check "it exits 1" "$(is "$status" 1)"
check "it names the Gazelle run that failed" \
  "$(contains "$out" '^::error file=.github/scripts/gazelle-changed-packages.sh::bazel run --config=ci //:gazelle failed')"
check "it prints Gazelle's own message" "$(contains "$out" '^gazelle: the stand-in fails as the case asks$')"
check "it does not read the tree as clean" "$(is "$(contains "$out" 'is the one Gazelle writes')" false)"
check "it ran Gazelle once" "$(is "$calls" 'run --config=ci //:gazelle')"

no_go() { echo '# Edited.' >> README.md; }
echo "case: a pull request that changes no Go file exits 0 and runs no Bazel"
sha=$(pull 5 no_go)
dir=$(checkout no-go "$sha")
run_check "$dir" no-go
check "it exits 0" "$(is "$status" 0)"
check "it calls no Bazel" "$(is "$calls" '')"
run_check "$dir" no-go-list --list
check "--list exits 0" "$(is "$status" 0)"
check "  and prints nothing" "$(is "$out" '')"

moves() {
  git mv pkg/a/a.go pkg/moved.go
  git rm -q -r pkg/gone
  echo 'package root' > root.go
}
echo "case: --list names each package a move, a deletion or a root file touches that still exists"
sha=$(pull 6 moves)
dir=$(checkout moves "$sha")
run_check "$dir" moves --list
check "it exits 0" "$(is "$status" 0)"
check "it prints the root, pkg and pkg/a, sorted, and not the deleted pkg/gone" "$(is "$out" "$(printf '.\npkg\npkg/a')")"
check "it calls no Bazel" "$(is "$calls" '')"

tools_only() {
  mkdir -p tools/probe
  echo 'package tools' > tools/p.go
  echo 'package probe' > tools/probe/p.go
}
echo "case: tools-only Go changes are excluded before listing or running Bazel"
sha=$(pull 7 tools_only)
dir=$(checkout tools-only "$sha")
FAKE_GAZELLE_STATUS=3 run_check "$dir" tools-only
check "it exits 0 even when Bazel would fail" "$(is "$status" 0)"
check "it calls no Bazel" "$(is "$calls" '')"
FAKE_GAZELLE_STATUS=3 run_check "$dir" tools-only-list --list
check "--list exits 0" "$(is "$status" 0)"
check "and lists no package" "$(is "$out" '')"
check "--list calls no Bazel" "$(is "$calls" '')"

infra_only() {
  mkdir -p packages/envoy/infra/probe
  echo 'package infra' > packages/envoy/infra/p.go
  echo 'package probe' > packages/envoy/infra/probe/p.go
}
echo "case: infra-only Go changes are excluded before listing or running Bazel"
sha=$(pull 8 infra_only)
dir=$(checkout infra-only "$sha")
FAKE_GAZELLE_STATUS=3 run_check "$dir" infra-only
check "it exits 0 even when Bazel would fail" "$(is "$status" 0)"
check "it calls no Bazel" "$(is "$calls" '')"
FAKE_GAZELLE_STATUS=3 run_check "$dir" infra-only-list --list
check "--list exits 0" "$(is "$status" 0)"
check "and lists no package" "$(is "$out" '')"
check "--list calls no Bazel" "$(is "$calls" '')"

nearby_names() {
  mkdir -p toolsx packages/envoy/infrax
  echo 'package toolsx' > toolsx/p.go
  echo 'package infrax' > packages/envoy/infrax/p.go
}
echo "case: nearby toolsx and infrax names are covered, not excluded by a string prefix"
sha=$(pull 9 nearby_names)
dir=$(checkout nearby-names "$sha")
run_check "$dir" nearby-names-list --list
check "--list exits 0" "$(is "$status" 0)"
check "it lists both nearby names" "$(is "$out" "$(printf 'packages/envoy/infrax\ntoolsx')")"
check "--list calls no Bazel" "$(is "$calls" '')"
FAKE_GAZELLE_STATUS=3 run_check "$dir" nearby-names
check "the Bazel sentinel fails the check" "$(is "$status" 1)"
check "both packages are checked" "$(contains "$out" '^Gazelle checks the BUILD.bazel of 2 Go package(s)')"
check "it invokes the sentinel once" "$(is "$calls" 'run --config=ci //:gazelle')"

mixed_change() {
  echo 'package a' > pkg/a/mixed.go
  echo 'package tools' > tools/mixed.go
}
echo "case: a mixed covered and tools change lists and checks only the covered package"
sha=$(pull 10 mixed_change)
dir=$(checkout mixed-change "$sha")
run_check "$dir" mixed-change-list --list
check "--list exits 0" "$(is "$status" 0)"
check "it lists only pkg/a" "$(is "$out" 'pkg/a')"
check "--list calls no Bazel" "$(is "$calls" '')"
FAKE_GAZELLE_STATUS=3 run_check "$dir" mixed-change
check "the Bazel sentinel fails the check" "$(is "$status" 1)"
check "only one package is checked" "$(contains "$out" '^Gazelle checks the BUILD.bazel of 1 Go package(s)')"
check "it invokes the sentinel once" "$(is "$calls" 'run --config=ci //:gazelle')"

move_from_excluded() {
  mkdir -p pkg/from-excluded
  git mv tools/source.go pkg/from-excluded/source.go
}
echo "case: a move from excluded tools checks only its covered destination"
sha=$(pull 11 move_from_excluded)
dir=$(checkout move-from-excluded "$sha")
run_check "$dir" move-from-excluded-list --list
check "--list exits 0" "$(is "$status" 0)"
check "it lists only the covered destination" "$(is "$out" 'pkg/from-excluded')"
check "--list calls no Bazel" "$(is "$calls" '')"
FAKE_GAZELLE_STATUS=3 run_check "$dir" move-from-excluded
check "the Bazel sentinel fails the check" "$(is "$status" 1)"
check "only the destination is checked" "$(contains "$out" '^Gazelle checks the BUILD.bazel of 1 Go package(s)')"
check "it invokes the sentinel once" "$(is "$calls" 'run --config=ci //:gazelle')"

move_to_excluded() { git mv pkg/a/a.go tools/moved.go; }
echo "case: a move into excluded tools checks only its covered source"
sha=$(pull 12 move_to_excluded)
dir=$(checkout move-to-excluded "$sha")
run_check "$dir" move-to-excluded-list --list
check "--list exits 0" "$(is "$status" 0)"
check "it lists only the covered source" "$(is "$out" 'pkg/a')"
check "--list calls no Bazel" "$(is "$calls" '')"
FAKE_GAZELLE_STATUS=3 run_check "$dir" move-to-excluded
check "the Bazel sentinel fails the check" "$(is "$status" 1)"
check "only the source is checked" "$(contains "$out" '^Gazelle checks the BUILD.bazel of 1 Go package(s)')"
check "it invokes the sentinel once" "$(is "$calls" 'run --config=ci //:gazelle')"

direct_testdata() { echo 'package fixture' > pkg/a/testdata/direct.go; }
echo "case: a Go file directly under testdata is excluded before listing or running Bazel"
sha=$(pull 13 direct_testdata)
dir=$(checkout direct-testdata "$sha")
check_excluded "$dir" direct-testdata

nested_testdata() {
  mkdir -p pkg/a/testdata/deep/nested
  echo 'package fixture' > pkg/a/testdata/deep/nested/nested.go
}
echo "case: a Go file nested under testdata is excluded before listing or running Bazel"
sha=$(pull 14 nested_testdata)
dir=$(checkout nested-testdata "$sha")
check_excluded "$dir" nested-testdata

root_testdata() {
  mkdir -p testdata
  echo 'package fixture' > testdata/root.go
}
echo "case: a root testdata Go file is excluded when both doublestars match zero directories"
sha=$(pull 15 root_testdata)
dir=$(checkout root-testdata "$sha")
check_excluded "$dir" root-testdata

node_modules_only() {
  mkdir -p web/node_modules/dep/nested node_modules/dep
  echo 'package dependency' > web/node_modules/dep/nested/p.go
  echo 'package dependency' > node_modules/dep/p.go
}
echo "case: Go files below nested and root node_modules directories are excluded before Bazel"
sha=$(pull 16 node_modules_only)
dir=$(checkout node-modules-only "$sha")
check_excluded "$dir" node-modules-only

mixed_glob_change() {
  echo 'package a // edited' > pkg/a/a.go
  echo 'package fixture // edited' > pkg/a/testdata/source.go
  echo 'package dependency // edited' > web/node_modules/dep/source.go
}
echo "case: a mixed covered and glob-excluded edit lists and checks only the covered package"
sha=$(pull 17 mixed_glob_change)
dir=$(checkout mixed-glob-change "$sha")
run_check "$dir" mixed-glob-change-list --list
check "--list exits 0" "$(is "$status" 0)"
check "it lists only pkg/a" "$(is "$out" 'pkg/a')"
check "--list calls no Bazel" "$(is "$calls" '')"
FAKE_GAZELLE_STATUS=3 run_check "$dir" mixed-glob-change
check "the Bazel sentinel fails the check" "$(is "$status" 1)"
check "only one package is checked" "$(contains "$out" '^Gazelle checks the BUILD.bazel of 1 Go package(s)')"
check "it invokes the sentinel once" "$(is "$calls" 'run --config=ci //:gazelle')"

delete_glob_excluded() {
  git rm -q pkg/a/testdata/source.go web/node_modules/dep/source.go
}
echo "case: deleted glob-excluded Go files run no Bazel even when their directories remain"
sha=$(pull 18 delete_glob_excluded)
dir=$(checkout delete-glob-excluded "$sha")
check_excluded "$dir" delete-glob-excluded

move_glob_excluded() {
  git mv pkg/a/testdata/source.go web/node_modules/dep/from-testdata.go
  git mv web/node_modules/dep/source.go pkg/a/testdata/from-node-modules.go
}
echo "case: moves between testdata and node_modules keep both excluded sides out of Bazel"
sha=$(pull 19 move_glob_excluded)
dir=$(checkout move-glob-excluded "$sha")
check_excluded "$dir" move-glob-excluded

move_from_glob_excluded() {
  mkdir -p pkg/from-testdata pkg/from-node-modules
  git mv pkg/a/testdata/source.go pkg/from-testdata/source.go
  git mv web/node_modules/dep/source.go pkg/from-node-modules/source.go
}
echo "case: moves from glob-excluded directories check only their covered destinations"
sha=$(pull 20 move_from_glob_excluded)
dir=$(checkout move-from-glob-excluded "$sha")
run_check "$dir" move-from-glob-excluded-list --list
check "--list exits 0" "$(is "$status" 0)"
check "it lists only the covered destinations" "$(is "$out" "$(printf 'pkg/from-node-modules\npkg/from-testdata')")"
check "--list calls no Bazel" "$(is "$calls" '')"
FAKE_GAZELLE_STATUS=3 run_check "$dir" move-from-glob-excluded
check "the Bazel sentinel fails the check" "$(is "$status" 1)"
check "only the two destinations are checked" "$(contains "$out" '^Gazelle checks the BUILD.bazel of 2 Go package(s)')"
check "it invokes the sentinel once" "$(is "$calls" 'run --config=ci //:gazelle')"

move_to_glob_excluded() {
  git mv pkg/a/a.go pkg/a/testdata/from-covered.go
  git mv pkg/gone/gone.go web/node_modules/dep/from-covered.go
}
echo "case: moves into glob-excluded directories check only their covered sources"
sha=$(pull 21 move_to_glob_excluded)
dir=$(checkout move-to-glob-excluded "$sha")
run_check "$dir" move-to-glob-excluded-list --list
check "--list exits 0" "$(is "$status" 0)"
check "it lists only the covered sources" "$(is "$out" "$(printf 'pkg/a\npkg/gone')")"
check "--list calls no Bazel" "$(is "$calls" '')"
FAKE_GAZELLE_STATUS=3 run_check "$dir" move-to-glob-excluded
check "the Bazel sentinel fails the check" "$(is "$status" 1)"
check "only the two sources are checked" "$(contains "$out" '^Gazelle checks the BUILD.bazel of 2 Go package(s)')"
check "it invokes the sentinel once" "$(is "$calls" 'run --config=ci //:gazelle')"

echo "case: a HEAD with one parent is no merge ref and fails"
dir=$(checkout one-parent "$(git -C "$seed" rev-parse main)")
run_check "$dir" one-parent
check "it exits 1" "$(is "$status" 1)"
check "it names the parents HEAD has" \
  "$(contains "$out" "^::error file=.github/scripts/gazelle-changed-packages.sh::HEAD names 1 parent(s), so it is not the merge ref")"
check "it calls no Bazel" "$(is "$calls" '')"
run_check "$dir" one-parent-list --list
check "--list fails the same way" "$(is "$status" 1)"

echo "case: an argument it does not know is refused"
run_check "$work/checkout-no-go" unknown --check
check "it exits 2" "$(is "$status" 2)"
check "it names the usage" "$(contains "$out" 'usage: .github/scripts/gazelle-changed-packages.sh \[--list\]')"

summary "the Gazelle check of a pull request's changed Go packages"
