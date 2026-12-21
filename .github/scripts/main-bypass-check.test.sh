#!/usr/bin/env bash
# Tests GitHub's skip markers and skip-checks trailer syntax in `main-bypass-check.sh`.
# Each message is handed to the live decision script with no merge-group run or ci-ok check,
# so only a recognized marker can suppress the dispatch. Non-trailers must still start it.
#
# Run from anywhere: .github/scripts/main-bypass-check.test.sh
# CI runs it as //.github/scripts:main_bypass_check_test, in a test leg of ci.yaml.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

bypassed=3f8a2b4c6d8e0f2a4b6c8d0e2f4a6b8c0d2e4f6a
# The tree the head names, which no run names, and the commit main pointed at before the push.
untested_tree=7e1d0c9b8a7f6e5d4c3b2a1f0e9d8c7b6a5f4e3d
untested_base=0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c

# main-bypass-check.sh refuses to run without TRAIN_RUN_FILE and TRAIN_HISTORY_LIMIT, and checks the
# limit's form and the file's content. No message here carries a Train-Run trailer, so the file holds
# null, as the workflow writes it for such a message, and the limit decides no case.
run_bypass() {
  jq -nc --arg sha "$1" --arg tree "$untested_tree" '[{sha: $sha, tree: $tree}]' > "$work/head-history.json"
  printf '[]\n' > "$work/tree-runs.json"
  printf '[]\n' > "$work/head-pulls.json"
  printf 'null\n' > "$work/train-run.json"
  set +e
  out=$(HEAD_SHA=$1 HEAD_MESSAGE=$2 RUNS='[]' CI_OK='[]' HEAD_TREE=$untested_tree \
    TREE_RUNS_FILE="$work/tree-runs.json" BASE_SHA=$untested_base HEAD_HISTORY_FILE="$work/head-history.json" \
    HEAD_PULLS_FILE="$work/head-pulls.json" TRAIN_RUN_FILE="$work/train-run.json" TRAIN_HISTORY_LIMIT=3200 \
    timeout 60 "$script_dir/main-bypass-check.sh" 2>"$work/err")
  set -e
  err=$(cat "$work/err")
}

echo "case: a head whose message carries a skip marker in its subject is passed over"
for marker in '[skip ci]' '[ci skip]' '[no ci]' '[skip actions]' '[actions skip]'; do
  # The marker is a bracket expression to grep -E, so it is escaped once and read twice below.
  escaped=$(sed 's/[][]/\\&/g' <<<"$marker")
  run_bypass "$bypassed" "chore(release): pi-legion 18.16.0 $marker"
  check "$marker in the subject starts nothing, though the head has no run and no ci-ok" \
    "$(is "$out" "")"
  check "  and the marker is named" \
    "$(contains "$err" "^commit $bypassed (chore(release): pi-legion 18.16.0 $escaped) carries the skip marker $escaped, so no run was ever expected for it: passed over\$")"
done

echo "case: a head whose message carries the skip-checks trailer is passed over"
for trailer in 'skip-checks:true' 'skip-checks: true'; do
  run_bypass "$bypassed" "$(printf 'docs: fold the changelog\n\n%s\n' "$trailer")"
  check "the trailer $trailer starts nothing" "$(is "$out" "")"
  check "  and the subject, not the trailer line, is what the reasoning quotes" \
    "$(contains "$err" "^commit $bypassed (docs: fold the changelog) carries the skip marker $trailer, so no run was ever expected for it: passed over\$")"
done
run_bypass "$bypassed" "docs: say what skip-checks: true does"
check "the trailer's words inside a subject line are no trailer" "$(is "$out" "dispatch $bypassed")"

echo "case: the skip-checks words on a line no trailer block holds are no trailer"
# GitHub reads skip-checks only as a trailer: at the end of the message, after two empty lines
# (docs.github.com, "Skipping workflow runs"). A head that quotes the words in the middle of its
# body got every workflow GitHub starts, so it reached main past the queue like any other commit
# and must be read here.
run_bypass "$bypassed" \
  "$(printf 'docs(ci): write the trailer down\n\nThe trailer is spelled\n\nskip-checks: true\n\nand GitHub reads it only where it is last. This paragraph comes after it.\n')"
check "the head is read rather than passed over" "$(is "$out" "dispatch $bypassed")"

echo "case: skip-checks last in a trailer block of its own is GitHub's trailer"
# A trailer block may hold other trailers above skip-checks, which GitHub asks to be last
# (docs.github.com, "Skipping workflow runs").
run_bypass "$bypassed" \
  "$(printf 'plan: record handoff\n\nCo-authored-by: a <a@example.com>\nskip-checks: true\n')"
check "a trailer block ending in skip-checks starts nothing" "$(is "$out" "")"

echo "case: the message shapes the skip-checks rule reads as a trailer, and those it does not"
# The rule: the words are the message's last non-empty line, that line ends the message's last
# block of non-empty lines, every line of the block is a trailer, and an empty line comes before
# the block (docs.github.com, "Skipping workflow runs": the trailers section is at the end of the
# message, preceded by two empty lines, and `skip-checks` is last of the trailers). Git's own
# parsing agrees on every shape below but the mixed block, which `git interpret-trailers --parse`
# reads as trailers only when one of them is git-generated; this rule reads it as none, which
# costs one dispatched run and misses no untested commit.
shape() {
  run_bypass "$bypassed" "$2"
  if [ "$3" = "passed over" ]; then
    check "$1: passed over" "$(is "$out" "")"
  else
    check "$1: read, and the run is started" "$(is "$out" "dispatch $bypassed")"
  fi
}
shape "a body paragraph, then a trailer block ending in skip-checks" \
  "$(printf 'plan: record the handoff\n\nA paragraph of body.\n\nOmp-Session: 0a1b2c\nskip-checks: true\n')" \
  'passed over'
shape "a trailer folded over two lines, then skip-checks" \
  "$(printf 'plan: record the handoff\n\nCo-authored-by: a\n <a@example.com>\nskip-checks: true\n')" \
  'passed over'
shape "the two empty lines the page asks for, which git's cleanup folds into one" \
  "$(printf 'plan: record the handoff\n\n\nOmp-Session: 0a1b2c\nskip-checks: true\n')" \
  'passed over'
shape "the carriage returns a Windows client sends" \
  "$(printf 'plan: record the handoff\r\n\r\nCo-authored-by: a <a@example.com>\r\nskip-checks: true\r\n')" \
  'passed over'
shape "empty lines after the trailer block" \
  "$(printf 'plan: record the handoff\n\nCo-authored-by: a <a@example.com>\nskip-checks: true\n\n\n')" \
  'passed over'
shape "a last block that mixes a line of prose with the words" \
  "$(printf 'docs: write the rule down\n\nSome prose here\nskip-checks: true\n')" read
shape "skip-checks above another trailer, where the page asks for it last" \
  "$(printf 'plan: record the handoff\n\nskip-checks: true\nCo-authored-by: a <a@example.com>\n')" read
shape "the words with no empty line above them" \
  "$(printf 'docs: fold the changelog\nskip-checks: true\n')" read
shape "the words as the whole message, which makes them its subject" 'skip-checks: true' read
shape "skip-checks: false, which is no marker of GitHub's" \
  "$(printf 'plan: record the handoff\n\nCo-authored-by: a <a@example.com>\nskip-checks: false\n')" read

summary "the main bypass check's skip markers"
