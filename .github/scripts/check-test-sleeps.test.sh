#!/usr/bin/env bash
# Tests for check-test-sleeps.sh's first seed in a merged range: which census bounds seed.txt
# when the base holds #6934's list and no seed.
#
# Each case builds a fixture repository of the four modules the rule reads, whose base holds
# #6934's list, and lands member pull requests on it as the merge bot does: each a branch of the
# base, merged onto main with a merge commit, one first-parent entry each. One member adds a test
# file with two real-clock sleeps; #10564's member adds seed.txt and this form of the list. The
# script runs at main's tip against the base, with REGISTRY_MODE=merged-range (a merge group, the
# merge bot's group route), where the first seed is judged against the census of the commit that
# the seed's entry was merged onto, and without it, where it is judged against the census of the
# base. sleeplist is the one Bazel built (SLEEPLIST, a path of the runfiles), and the script hands
# it a data directory that holds each module's go.mod, as a Bazel test's runfiles do; a run by hand
# builds sleeplist with the host go.
#
# Run from anywhere: .github/scripts/check-test-sleeps.test.sh
# CI runs it as //.github/scripts:check_test_sleeps_test, in a test leg of ci.yaml.
set -euo pipefail
shopt -s inherit_errexit

while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)
unset CI_COMPARISON_KIND REGISTRY_MODE TEST_SLEEPS_BASE TEST_SLEEPS_CHECK TEST_SRCDIR

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

modules=(packages/daemon packages/envoy packages/envoy/infra tools)
testsleep=packages/envoy/internal/lint/testsleep
member_file=packages/daemon/internal/member/member_test.go
held_file=packages/envoy/internal/dispatch/held_test.go

data=$work/srcdir/_main
mkdir -p "$data"
if [ -n "${SLEEPLIST:-}" ]; then
  cp "$script_dir/../../$SLEEPLIST" "$data/sleeplist"
else
  (cd "$script_dir/../../packages/envoy" && go build -o "$data/sleeplist" ./internal/lint/testsleep/sleeplist)
fi
for module in "${modules[@]}"; do
  mkdir -p "$data/$module"
  printf 'module example.com/%s\n' "$module" >"$data/$module/go.mod"
done

git_fixture() {
  GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git -c user.name='CI test' \
    -c user.email=ci-test@example.com -c init.defaultBranch=main "$@"
}

# sleepy <file> <count>: a test file, in the fixture at the working directory, with count real-clock
# sleeps.
sleepy() {
  local file=$1 count=$2 dir i
  dir=$(dirname "$file")
  mkdir -p "$dir"
  {
    printf 'package %s\n\nimport (\n\t"testing"\n\t"time"\n)\n\nfunc TestIt(t *testing.T) {\n' "$(basename "$dir")"
    for ((i = 0; i < count; i++)); do
      printf '\ttime.Sleep(time.Millisecond)\n'
    done
    printf '}\n'
  } >"$file"
}

# repo <name>: a fixture repository whose base, tagged base, holds go.work's four modules, each with
# a test file, #6934's list and the one file it lists; prints its directory.
repo() {
  local dir=$work/$1 module
  git_fixture init -q "$dir"
  (
    cd "$dir"
    printf 'go 1.25\n\nuse (\n' >go.work
    for module in "${modules[@]}"; do
      mkdir -p "$module"
      printf 'module example.com/%s\n\ngo 1.25\n' "$module" >"$module/go.mod"
      printf '\t./%s\n' "$module" >>go.work
    done
    printf ')\n' >>go.work
    sleepy packages/daemon/plain_test.go 0
    sleepy packages/envoy/infra/plain_test.go 0
    sleepy tools/plain_test.go 0
    sleepy "$held_file" 1
    mkdir -p "$testsleep"
    printf 'internal/dispatch/held_test.go 1\n' >"$testsleep/sleeps.txt"
    git_fixture add -A
    git_fixture commit -q -m base
    git_fixture tag base
    mkdir -p .github/scripts
    cp "$script_dir/check-test-sleeps.sh" .github/scripts/
  )
  echo "$dir"
}

# member <dir>: the member pull request, a branch of the base that adds a test file with two
# real-clock sleeps.
member() {
  git_fixture -C "$1" checkout -q -b member base
  (cd "$1" && sleepy "$member_file" 2)
  git_fixture -C "$1" add "$member_file"
  git_fixture -C "$1" commit -q -m member
}

# seeding <dir> <count>: #10564's pull request, a branch of the base whose seed.txt seeds the
# member's file with count and #6934's file with 1, and whose list allows each its sleeps.
seeding() {
  git_fixture -C "$1" checkout -q -b seeding base
  printf '%s %s\n%s 1\n' "$member_file" "$2" "$held_file" >"$1/$testsleep/seed.txt"
  printf '%s 2 pending\n%s 1 pending\n' "$member_file" "$held_file" >"$1/$testsleep/sleeps.txt"
  git_fixture -C "$1" add "$testsleep"
  git_fixture -C "$1" commit -q -m seeding
}

# land <dir> <branch>...: merges each branch onto main in order, one first-parent entry each.
land() {
  local dir=$1 branch
  shift
  git_fixture -C "$dir" checkout -q main
  for branch in "$@"; do
    git_fixture -C "$dir" merge -q --no-ff --no-edit -m "land $branch" "$branch"
  done
}

# run <dir> <base> [<REGISTRY_MODE>]: runs the script at main's tip against base, with
# REGISTRY_MODE where it is given, capturing its output and exit code, and prints the output.
run() {
  local dir=$1 base=$2 mode=${3:-} line
  set +e
  out=$(cd "$dir" && env ${mode:+REGISTRY_MODE="$mode"} TEST_SLEEPS_BASE="$base" TEST_SRCDIR="$work/srcdir" \
    TEST_SLEEPS_CHECK=sleeplist GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 .github/scripts/check-test-sleeps.sh 2>&1)
  status=$?
  set -e
  printf '    | REGISTRY_MODE=%s exit %s\n' "$mode" "$status"
  while IFS= read -r line; do
    printf '    | %s\n' "$line"
  done <<<"$out"
}

first_seed="the first seed is the census of the base, and no more"

echo "case: the window, a member's sleeps and then the seed that counts them"
dir=$(repo window)
member "$dir"
seeding "$dir" 2
land "$dir" member seeding
base=$(git_fixture -C "$dir" rev-parse base)
run "$dir" "$base" merged-range
check "a merged range passes" "$(is "$status" 0)"
check "it says each sleep is on the list" "$(contains "$out" 'sleeplist: 2 files hold 3 real-clock sleeps, each on the list')"
for mode in "" head; do
  run "$dir" "$base" "$mode"
  check "with REGISTRY_MODE '$mode' the range is one change and fails" "$(is "$status" 1)"
  check "with REGISTRY_MODE '$mode' the seed is judged against the base's census of 0" \
    "$(contains "$out" "seeds $member_file with 2, and the census of the base $base gives it 0: $first_seed")"
done

echo "control: the seed counts 3 for the file whose census under its entry is 2"
dir=$(repo count)
member "$dir"
seeding "$dir" 3
land "$dir" member seeding
under=$(git_fixture -C "$dir" rev-parse main^1)
run "$dir" "$(git_fixture -C "$dir" rev-parse base)" merged-range
check "a merged range fails" "$(is "$status" 1)"
check "the seed is judged against the census of the commit its entry was merged onto" \
  "$(contains "$out" "seeds $member_file with 3, and the census of the base $under gives it 2: $first_seed")"
check "that is the one finding" "$(contains "$out" 'sleeplist: 1 findings')"

echo "control: the member lands after the seed that counts its sleeps"
dir=$(repo order)
member "$dir"
seeding "$dir" 2
land "$dir" seeding member
base=$(git_fixture -C "$dir" rev-parse base)
run "$dir" "$base" merged-range
check "a merged range fails" "$(is "$status" 1)"
check "the seed is judged against the census of the base, which its entry was merged onto" \
  "$(contains "$out" "seeds $member_file with 2, and the census of the base $base gives it 0: $first_seed")"

echo "control: the seed's entry drops a member's sleep, and a later member puts it back with seed and list rows"
dir=$(repo regrow)
regrow_file=packages/daemon/internal/regrow/regrow_test.go
git_fixture -C "$dir" checkout -q -b first base
(cd "$dir" && sleepy "$regrow_file" 1)
git_fixture -C "$dir" add "$regrow_file"
git_fixture -C "$dir" commit -q -m first
land "$dir" first
git_fixture -C "$dir" checkout -q -b seeding main
(cd "$dir" && sleepy "$regrow_file" 0)
printf '%s 1\n' "$held_file" >"$dir/$testsleep/seed.txt"
printf '%s 1 pending\n' "$held_file" >"$dir/$testsleep/sleeps.txt"
git_fixture -C "$dir" add -A packages
git_fixture -C "$dir" commit -q -m seeding
land "$dir" seeding
entry=$(git_fixture -C "$dir" rev-parse main)
git_fixture -C "$dir" checkout -q -b later main
(cd "$dir" && sleepy "$regrow_file" 1)
printf '%s 1\n%s 1\n' "$regrow_file" "$held_file" >"$dir/$testsleep/seed.txt"
printf '%s 1 pending\n%s 1 pending\n' "$regrow_file" "$held_file" >"$dir/$testsleep/sleeps.txt"
git_fixture -C "$dir" add -A packages
git_fixture -C "$dir" commit -q -m later
land "$dir" later
run "$dir" "$(git_fixture -C "$dir" rev-parse base)" merged-range
check "a merged range fails" "$(is "$status" 1)"
check "the head's seed is judged against the seed its entry added" \
  "$(contains "$out" "seeds $regrow_file with 1, and the seed at the base $entry gives it 0: the seed only gets shorter")"
check "the head's list is judged against the list its entry added" \
  "$(contains "$out" "$regrow_file is not on the list at the base $entry, and a file joins the list only with the seed")"

echo "case: a later member renames the seeded file with git and moves its lines"
dir=$(repo renamed)
member "$dir"
seeding "$dir" 2
land "$dir" member seeding
renamed_file=packages/daemon/internal/member/renamed_test.go
git_fixture -C "$dir" checkout -q -b rename main
git_fixture -C "$dir" mv "$member_file" "$renamed_file"
printf '%s 2\n%s 1\n' "$renamed_file" "$held_file" >"$dir/$testsleep/seed.txt"
printf '%s 2 pending\n%s 1 pending\n' "$renamed_file" "$held_file" >"$dir/$testsleep/sleeps.txt"
git_fixture -C "$dir" add -A packages
git_fixture -C "$dir" commit -q -m rename
land "$dir" rename
run "$dir" "$(git_fixture -C "$dir" rev-parse base)" merged-range
check "a merged range passes: the rename since the seed's entry carries its lines" "$(is "$status" 0)"

echo "control: the seed's entry seeds over the census, and a later entry takes out the seed and the sleeps"
dir=$(repo dropped)
member "$dir"
seeding "$dir" 3
land "$dir" member seeding
under=$(git_fixture -C "$dir" rev-parse main^1)
git_fixture -C "$dir" checkout -q -b drop main
(cd "$dir" && sleepy "$member_file" 0)
git_fixture -C "$dir" rm -q "$testsleep/seed.txt"
printf '%s 1 timing-as-subject the test measures the pause itself and asserts how long it took\n' "$held_file" \
  >"$dir/$testsleep/sleeps.txt"
git_fixture -C "$dir" add -A packages
git_fixture -C "$dir" commit -q -m drop
land "$dir" drop
run "$dir" "$(git_fixture -C "$dir" rev-parse base)" merged-range
check "a merged range fails" "$(is "$status" 1)"
check "the seed's entry is judged though the head holds no seed" \
  "$(contains "$out" "seeds $member_file with 3, and the census of the base $under gives it 2: $first_seed")"

echo "case: a base that holds the seed already"
dir=$(repo seeded)
member "$dir"
seeding "$dir" 2
land "$dir" member seeding
seeded=$(git_fixture -C "$dir" rev-parse main)
git_fixture -C "$dir" checkout -q -b plain "$seeded"
(cd "$dir" && sleepy packages/daemon/internal/plain/plain_test.go 0)
git_fixture -C "$dir" add -A packages
git_fixture -C "$dir" commit -q -m plain
land "$dir" plain
run "$dir" "$seeded" merged-range
check "a merged range passes" "$(is "$status" 0)"
check "it judges no first seed" "$(is "$(contains "$out" 'census')" false)"

summary "check-test-sleeps.sh's first seed in a merged range"
