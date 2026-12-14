#!/usr/bin/env bash
# Tests for `main-bypass-check.sh`: whether the head of a push to main reached it untested, and
# whether the bypass check must start a run of ci.yaml for it.
#
# main-bypass-check.sh reads only its environment, so each case hands it the head `github.event`
# would carry for a push of its own — its sha and its whole message — the merge-group runs
# `gh run list` would give at that head, the ci-ok check runs the check-runs read would give, the
# tree the head names, and the ci.yaml runs of that tree the workflow's runs list would give, each
# with the ci-ok check runs of its own check suite. The fixtures carry the real shapes:
# 40-character shas, whole commit messages with their bodies, and the fields of each read; the
# merge-train cases carry the runs, heads and trees of real landings. The script under test is the
# file CI runs, and every case runs it under `timeout`, so a decision that hung would fail its case
# instead of hanging the job.
#
# The contract these cases pin is the head's alone: no case hands the decision another commit of
# the push, because it reads none.
#
# Run from anywhere: .github/scripts/main-bypass-check.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# A head the queue landed, a head that reached main past it, and a commit that is neither.
queued=1dc54c7e8a9b0f2d3c4e5a6b7c8d9e0f1a2b3c4d
bypassed=3f8a2b4c6d8e0f2a4b6c8d0e2f4a6b8c0d2e4f6a
elsewhere=5b0c4d6e8f0a2b4c6d8e0f2a4b6c8d0e2f4a6b8c
# The tree a case's head names unless it says otherwise: one no run of these fixtures names.
untested_tree=7e1d0c9b8a7f6e5d4c3b2a1f0e9d8c7b6a5f4e3d

# The merge train's landing of group 77 on 2026-12-14: its group run 49311924628 on
# force-march/gM77 passed at the group's head, and the last of the landing's squash merges on main
# is another commit that names the same tree. The release run 49331652496 that
# release-envoy-listener.yaml dispatched at the tag legion-envoy-v38.4.2 ran the two-build job
# alone at that main commit, and the bypass check's own run 49324509626 ran on main.
landed=e8f2b35d9f30d1b906a20011495d9c377b013102
landed_subject="test(listener): the listener's test rigs hold their routes' bounds (#9497)"
landed_tree=3b9907140e05e524bcb3bf5314e5bfb0fc00c196
group_head=124de6d17e928541c342f36e2dc0636b872df3f5
# The landing of group 31 on 2026-12-12, whose group run 48953717222 on force-march/gM31 at the
# group's head failed, with its ci-ok.
failed_landed=43928698342277ea5c06069c2241f43becdad700
failed_tree=1ee6aa83c348caa13b6574d8647b64b4cb30550e
failed_group_head=584e8ef3b30871489ec7623c38026601d9e745f1

list() { printf '%s\n' "$@" | jq -s '.'; }

# mg_run <head sha> <conclusion>: one row of
# `gh run list --workflow ci.yaml --event merge_group --json conclusion,headSha,workflowName`.
# An empty conclusion is null, as gh gives it for a run that has not completed.
mg_run() {
  jq -n --arg head "$1" --arg conclusion "$2" \
    '{conclusion: (if $conclusion == "" then null else $conclusion end),
      headSha: $head,
      workflowName: "CI"}'
}

ci_ok_run() {
  jq -n --arg conclusion "$1" \
    '{name: "ci-ok", conclusion: (if $conclusion == "" then null else $conclusion end)}'
}

# dispatch_ci_ok <conclusion>: one ci-ok check run of a dispatch of a branch, as the workflow
# reads it from a run's own check suite.
dispatch_ci_ok() {
  jq -n --arg conclusion "$1" \
    '{name: "ci-ok (dispatch)", conclusion: (if $conclusion == "" then null else $conclusion end)}'
}

# tree_run <id> <event> <branch> <head sha> <tree> <conclusion> <its ci-ok check runs>: one run
# of TREE_RUNS, as the workflow builds it from the runs list of ci.yaml and that run's ci-ok.
tree_run() {
  jq -n --argjson id "$1" --arg event "$2" --arg branch "$3" --arg head "$4" --arg tree "$5" \
    --arg conclusion "$6" --argjson ci_ok "$7" \
    '{id: $id, event: $event, headBranch: $branch, headSha: $head, treeId: $tree,
      conclusion: (if $conclusion == "" then null else $conclusion end), ciOk: $ci_ok}'
}

# gm77_run <conclusion> <its ci-ok check runs>: the group 77 run, with the conclusion and ci-ok a
# case gives it.
gm77_run() {
  tree_run 49311924628 workflow_dispatch force-march/gM77 "$group_head" "$landed_tree" "$1" "$2"
}

# run_bypass <head sha> <message> <RUNS> <CI_OK> [<HEAD_TREE> [<TREE_RUNS>]]: the tree defaults to
# one no run names, and the runs of it to none.
run_bypass() {
  set +e
  out=$(HEAD_SHA=$1 HEAD_MESSAGE=$2 RUNS=$3 CI_OK=$4 HEAD_TREE=${5-$untested_tree} TREE_RUNS=${6-[]} \
    timeout 60 "$script_dir/main-bypass-check.sh" 2>"$work/err")
  status=$?
  set -e
  err=$(cat "$work/err")
}

# landing <TREE_RUNS>: the push of the group 77 landing's last commit, which no merge-group run
# has at its head, with the runs of its tree a case gives.
landing() {
  run_bypass "$landed" "$landed_subject" '[]' '[]' "$landed_tree" "$1"
}

# not_counted <run> <what the reasoning says of it>: the landing with that one run of its tree
# starts a run, and the reasoning names why the run does not count.
not_counted() {
  landing "$(list "$1")"
  check "  starts a run" "$(is "$out" "dispatch $landed")"
  check "  and says why the run does not count" \
    "$(contains "$err" "1 ci[.]yaml run(s) were read: $2: not tested\$")"
}

# What the reasoning says of the default tree, which no run names.
no_tree_run="no ci[.]yaml run was read for its tree $untested_tree"

echo "case: a head with no ci.yaml merge-group run at all starts a run"
run_bypass "$bypassed" "fix(ci): an admin merge, pushed past the queue" '[]' '[]'
check "decides" "$(is "$status" 0)"
check "names the head" "$(is "$out" "dispatch $bypassed")"
check "says what is missing" \
  "$(contains "$err" "^commit $bypassed (fix(ci): an admin merge, pushed past the queue): it is the head of no ci.yaml merge-group run and it carries no ci-ok check run; $no_tree_run: not tested\$")"
check "says what the one run it starts tests" \
  "$(contains "$err" "^commit $bypassed reached this branch untested, so ci.yaml is started on this branch by workflow_dispatch: that run tests the branch's tip, which contains it[.]\$")"

echo "case: a head whose merge-group run posted a failing ci-ok starts a run"
run_bypass "$bypassed" "fix(daemon): the rescue test reads the pod's workspace" \
  "$(list "$(mg_run "$bypassed" failure)")" \
  "$(list "$(ci_ok_run failure)")"
check "decides" "$(is "$status" 0)"
check "the head is not tested" "$(is "$out" "dispatch $bypassed")"
check "says both readings" \
  "$(contains "$err" "^commit $bypassed (fix(daemon): the rescue test reads the pod's workspace): it is the head of 1 ci.yaml merge-group run(s) (CI failure) and its 1 ci-ok check run(s) concluded failure; $no_tree_run: not tested\$")"

echo "case: a head whose only passing ci-ok came from the check's own dispatched run starts a run"
# What a run of this very check leaves behind: the ci.yaml run it dispatches posts a passing
# ci-ok on a commit the merge queue never built a group for, so the head is the head of no
# merge-group run and that ci-ok answers for nothing.
run_bypass "$bypassed" "fix(ci): an admin merge, pushed past the queue" \
  '[]' \
  "$(list "$(ci_ok_run success)")"
check "the head is not tested" "$(is "$out" "dispatch $bypassed")"
check "says the ci-ok is there and the merge-group run is not" \
  "$(contains "$err" "^commit $bypassed (fix(ci): an admin merge, pushed past the queue): it is the head of no ci.yaml merge-group run and its 1 ci-ok check run(s) concluded success; $no_tree_run: not tested\$")"

echo "case: a head that is the head of a merge-group run with a passing ci-ok starts nothing"
# The negative control of the three above: the shape every push from the queue has.
run_bypass "$queued" "feat(daemon): the keeper retries the claim" \
  "$(list "$(mg_run "$queued" success)")" \
  "$(list "$(ci_ok_run success)")"
check "decides" "$(is "$status" 0)"
check "starts nothing" "$(is "$out" "")"
check "says what it read of the head" \
  "$(contains "$err" "^commit $queued (feat(daemon): the keeper retries the claim): it is the head of 1 ci.yaml merge-group run(s) (CI success) and its 1 ci-ok check run(s) concluded success; $no_tree_run: tested\$")"
check "says the push needs no run" \
  "$(contains "$err" "^this push's head was tested on the merge queue: no run is started\$")"

echo "case: a head whose message carries a skip marker in its subject is passed over"
for marker in '[skip ci]' '[ci skip]' '[no ci]' '[skip actions]' '[actions skip]'; do
  # The marker is a bracket expression to grep -E, so it is escaped once and read twice below.
  escaped=$(sed 's/[][]/\\&/g' <<<"$marker")
  run_bypass "$bypassed" "chore(release): pi-legion 18.16.0 $marker" '[]' '[]'
  check "$marker in the subject starts nothing, though the head has no run and no ci-ok" \
    "$(is "$out" "")"
  check "  and the marker is named" \
    "$(contains "$err" "^commit $bypassed (chore(release): pi-legion 18.16.0 $escaped) carries the skip marker $escaped, so no run was ever expected for it: passed over\$")"
done

echo "case: a head whose message carries the skip-checks trailer is passed over"
for trailer in 'skip-checks:true' 'skip-checks: true'; do
  run_bypass "$bypassed" "$(printf 'docs: fold the changelog\n\n%s\n' "$trailer")" '[]' '[]'
  check "the trailer $trailer starts nothing" "$(is "$out" "")"
  check "  and the subject, not the trailer line, is what the reasoning quotes" \
    "$(contains "$err" "^commit $bypassed (docs: fold the changelog) carries the skip marker $trailer, so no run was ever expected for it: passed over\$")"
done
run_bypass "$bypassed" "docs: say what skip-checks: true does" '[]' '[]'
check "the trailer's words inside a subject line are no trailer" "$(is "$out" "dispatch $bypassed")"

echo "case: of two ci-ok check runs on one head, the passing one is what counts"
# `filter=all` is what returns both: the failing one the run whose job failed posted, and the
# passing one a later run of the same group posted.
run_bypass "$queued" "feat(daemon): the keeper retries the claim" \
  "$(list "$(mg_run "$queued" failure)" "$(mg_run "$queued" success)")" \
  "$(list "$(ci_ok_run failure)" "$(ci_ok_run success)")"
check "the head is tested" "$(is "$out" "")"
check "and both check runs are in the reasoning" \
  "$(contains "$err" "its 2 ci-ok check run(s) concluded failure, success; $no_tree_run: tested\$")"

echo "case: a merge-group run of another commit is no run of this head"
run_bypass "$bypassed" "fix(ci): an admin merge, pushed past the queue" \
  "$(list "$(mg_run "$elsewhere" success)")" \
  "$(list "$(ci_ok_run success)")"
check "the head is not tested" "$(is "$out" "dispatch $bypassed")"
check "says it is the head of no merge-group run" \
  "$(contains "$err" "it is the head of no ci.yaml merge-group run and its 1 ci-ok check run(s) concluded success; $no_tree_run: not tested\$")"

echo "case: a run that has not finished carries no conclusion, and is read as it comes"
run_bypass "$bypassed" "fix(ci): an admin merge, pushed past the queue" \
  "$(list "$(mg_run "$bypassed" "")")" \
  "$(list "$(ci_ok_run "")")"
check "the head is not tested" "$(is "$out" "dispatch $bypassed")"
check "and the reasoning says neither finished" \
  "$(contains "$err" "it is the head of 1 ci.yaml merge-group run(s) (CI not finished) and its 1 ci-ok check run(s) concluded not finished; $no_tree_run: not tested\$")"

echo "case: a push payload that carried no head message is read, not passed over"
# `github.event.head_commit` is what the message comes from, and a payload carrying none leaves
# HEAD_MESSAGE empty. No message holds no marker, so the head is read by its runs and checks —
# the side that starts the run.
run_bypass "$bypassed" "" '[]' '[]'
check "decides" "$(is "$status" 0)"
check "the head is read rather than passed over" "$(is "$out" "dispatch $bypassed")"
check "and the reasoning says there was no message to quote" \
  "$(contains "$err" "^commit $bypassed (no commit message in the push payload): it is the head of no ci.yaml merge-group run and it carries no ci-ok check run; $no_tree_run: not tested\$")"

echo "case: a bad input is named and nothing is decided"
run_bypass '' 'feat: one' '[]' '[]'
check "no HEAD_SHA fails" "$(is "$status" 1)"
check "names it" \
  "$(contains "$err" '^::error::main-bypass-check.sh needs HEAD_SHA in its environment$')"
run_bypass "$queued" 'feat: one' '' '[]'
check "no RUNS fails" "$(is "$status" 1)"
check "names it" \
  "$(contains "$err" '^::error::main-bypass-check.sh needs RUNS in its environment$')"
run_bypass 'refs/heads/main' 'feat: one' '[]' '[]'
check "a head that is no commit sha fails" "$(is "$status" 1)"
check "names it" "$(contains "$err" '^::error::HEAD_SHA is no commit sha: refs/heads/main$')"
run_bypass "$queued" 'feat: one' '{"a": 1}' '[]'
check "a RUNS that is no array fails" "$(is "$status" 1)"
check "names it" \
  "$(contains "$err" "^::error::RUNS is not a JSON array of what was read at the push's head")"
run_bypass "$queued" 'feat: one' '[]' '["ci-ok"]'
check "a CI_OK holding something other than a check run fails" "$(is "$status" 1)"
check "names it" \
  "$(contains "$err" "^::error::CI_OK is not a JSON array of what was read at the push's head")"
run_bypass "$landed" 'feat: one' '[]' '[]' ''
check "no HEAD_TREE fails" "$(is "$status" 1)"
check "names it" \
  "$(contains "$err" '^::error::main-bypass-check.sh needs HEAD_TREE in its environment$')"
run_bypass "$landed" 'feat: one' '[]' '[]' "${landed_tree:0:12}"
check "a HEAD_TREE that is no whole tree id fails" "$(is "$status" 1)"
check "names it" "$(contains "$err" "^::error::HEAD_TREE is no whole tree id: ${landed_tree:0:12}\$")"
run_bypass "$landed" 'feat: one' '[]' '[]' "$landed_tree" '{"workflow_runs": []}'
check "a TREE_RUNS that is no array fails" "$(is "$status" 1)"
check "names it" \
  "$(contains "$err" "^::error::TREE_RUNS is not a JSON array of what was read at the push's head")"

echo "case: the skip-checks words on a line no trailer block holds are no trailer"
# GitHub reads skip-checks only as a trailer: at the end of the message, after two empty lines
# (docs.github.com, "Skipping workflow runs"). A head that quotes the words in the middle of its
# body got every workflow GitHub starts, so it reached main past the queue like any other commit
# and must be read here.
run_bypass "$bypassed" \
  "$(printf 'docs(ci): write the trailer down\n\nThe trailer is spelled\n\nskip-checks: true\n\nand GitHub reads it only where it is last. This paragraph comes after it.\n')" \
  '[]' '[]'
check "the head is read rather than passed over" "$(is "$out" "dispatch $bypassed")"

echo "case: the workflow step that gathers the head's readings runs under a shell with pipefail"
# GitHub runs a `run:` step that names no shell as `bash -e {0}`, which has no `pipefail`, and
# `shell: bash` as `bash --noprofile --norc -eo pipefail {0}` (docs.github.com, "Workflow syntax
# for GitHub Actions", the default shell table). A `gh` that answers 502 at the head of a
# pipeline must end the step: the alternative is a decision handed an empty reading, going green
# having started nothing — the one outcome this backstop exists to prevent.
bypass_workflow="$script_dir/../workflows/main-bypass-check.yaml"
bypass_default_shell=$(yq -r '.defaults.run.shell // ""' "$bypass_workflow" 2>/dev/null)
# The names are filled in over the collected array (`.[] |=`), never as a `|` stage of the
# selection itself: yq reads a literal as a node of its own, so `… | (.name // "x")` over a
# selection that matched nothing still yields "x", and this case would report a step the
# workflow does not have and fail on every run.
no_pipefail=$(SHELL_DEFAULT="$bypass_default_shell" yq -r '
  [.jobs[].steps[]
   | select(has("run"))
   | select((.shell // strenv(SHELL_DEFAULT)) != "bash")]
  | .[] |= (.name // "an unnamed step") | join(", ")' "$bypass_workflow" 2>/dev/null)
check "no run: step of main-bypass-check.yaml runs under a shell without pipefail" \
  "$(is "$no_pipefail" "")"

echo "case: the workflow hands the decision the push's head and reads no other commit of it"
head_env=$(yq -r '[.jobs[].steps[]
  | select(has("run"))
  | (.env // {})
  | to_entries[]
  | select(.key == "HEAD_SHA" or .key == "HEAD_MESSAGE")
  | "\(.key)=\(.value)"] | join(" ")' "$bypass_workflow")
# shellcheck disable=SC2016 # ${{ … }} is GitHub's expression syntax, not a shell expansion
check "the step takes the head and its message from the push payload" \
  "$(is "$head_env" 'HEAD_SHA=${{ github.event.after }} HEAD_MESSAGE=${{ github.event.head_commit.message }}')"
walked=$(yq -r '.jobs[].steps[] | select(has("run")) | .run' "$bypass_workflow" |
  grep -c 'event\.commits\|/compare/' || true)
check "and no run: step walks the push's commits or reads the compare API" "$(is "$walked" 0)"

echo "case: skip-checks last in a trailer block of its own is GitHub's trailer"
# GitHub: "If you already have other trailers in your commit message, `skip-checks` should be
# last" (docs.github.com, "Skipping workflow runs"). The rule here asks for an empty line
# immediately before the trailer, which forbids every other trailer above it, so a commit GitHub
# skipped every workflow for is read as untested and starts a full ci.yaml run of every job on
# main — the most expensive run in this repository, for a commit that asked for none.
run_bypass "$bypassed" \
  "$(printf 'plan: record handoff\n\nCo-authored-by: a <a@example.com>\nskip-checks: true\n')" \
  '[]' '[]'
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
  run_bypass "$bypassed" "$2" '[]' '[]'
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

echo "case: a landing whose last commit names the tree a passing merge-train group run tested starts nothing"
# Group 77's landing: no merge-group run has the commit at its head, and the group run of its
# tree, at another commit, passed with its ci-ok. Before this rule, that push started a whole
# ci.yaml run on main (run 49324509626, 792 runner-minutes) of a tree that had just passed.
landing "$(list "$(gm77_run success "$(list "$(dispatch_ci_ok success)")")")"
check "decides" "$(is "$status" 0)"
check "starts nothing" "$(is "$out" "")"
check "says what it read of the head and of its tree" \
  "$(contains "$err" "^commit $landed ($landed_subject): it is the head of no ci.yaml merge-group run and it carries no ci-ok check run; for its tree $landed_tree, 1 ci[.]yaml run(s) were read: run 49311924628 on force-march/gM77 passed, and so did its ci-ok: tested\$")"
check "says the push needs no run" \
  "$(contains "$err" "^this push's head names the tree a merge-train group run passed: no run is started\$")"

echo "case: a landing whose group run failed starts a run"
# Group 31's landing: the group run of its tree failed, and so did its ci-ok. The workflow's read
# lists only runs that concluded success, so it hands the decision none; the decision refuses the
# failed run too, should a read hand it one.
failed_subject="fix(daemon): read a typed block attribute that Dispatch serves as a JSON number (#9125)"
run_bypass "$failed_landed" "$failed_subject" '[]' '[]' "$failed_tree" '[]'
check "with no run of its tree read, starts a run" "$(is "$out" "dispatch $failed_landed")"
check "  and says no run of its tree was read" \
  "$(contains "$err" "^commit $failed_landed ($failed_subject): it is the head of no ci.yaml merge-group run and it carries no ci-ok check run; no ci[.]yaml run was read for its tree $failed_tree: not tested\$")"
run_bypass "$failed_landed" "$failed_subject" '[]' '[]' "$failed_tree" \
  "$(list "$(tree_run 48953717222 workflow_dispatch force-march/gM31 "$failed_group_head" "$failed_tree" failure "$(list "$(dispatch_ci_ok failure)")")")"
check "with the failed group run read, starts a run" "$(is "$out" "dispatch $failed_landed")"
check "  and says the group run failed" \
  "$(contains "$err" "run 48953717222 on force-march/gM31 concluded failure: not tested\$")"

echo "case: a group run whose last attempt failed does not count, though an earlier attempt's ci-ok passed"
# The ci-ok read takes every attempt's check run in the run's suite; the run's conclusion is its
# last attempt's.
not_counted "$(gm77_run failure "$(list "$(dispatch_ci_ok success)" "$(dispatch_ci_ok failure)")")" \
  "run 49311924628 on force-march/gM77 concluded failure"

echo "case: a group run that concluded success does not count when its ci-ok did not pass"
not_counted "$(gm77_run success "$(list "$(dispatch_ci_ok failure)")")" \
  "run 49311924628 on force-march/gM77 has ci-ok concluded failure"
not_counted "$(gm77_run success '[]')" \
  "run 49311924628 on force-march/gM77 carries no ci-ok of its own"
not_counted "$(gm77_run success "$(list "$(dispatch_ci_ok "")")")" \
  "run 49311924628 on force-march/gM77 has ci-ok concluded not finished"

echo "case: a group run that has not finished does not count"
not_counted "$(gm77_run "" "$(list "$(dispatch_ci_ok "")")")" \
  "run 49311924628 on force-march/gM77 concluded nothing yet"

echo "case: a passing dispatch of the tree at a release tag does not count"
# The two-build run release-envoy-listener.yaml started at legion-envoy-v38.4.2, on group 77's
# landed commit: it ran the two-build job alone, and its record shows no input that says so.
not_counted "$(tree_run 49331652496 workflow_dispatch legion-envoy-v38.4.2 "$landed" "$landed_tree" success "$(list "$(dispatch_ci_ok success)")")" \
  "run 49331652496 on legion-envoy-v38.4.2 is on no merge-train group branch"

echo "case: the bypass check's own passing run on main does not count"
not_counted "$(tree_run 49324509626 workflow_dispatch main "$landed" "$landed_tree" success "$(list "$(ci_ok_run success)")")" \
  "run 49324509626 on main is on no merge-train group branch"

echo "case: a pull-request run on a branch under force-march/ does not count"
# A pull_request run selects by graph reach, and a pull request's branch can have any name.
not_counted "$(tree_run 49300000001 pull_request force-march/gM77-retry "$group_head" "$landed_tree" success "$(list "$(ci_ok_run success)")")" \
  "run 49300000001 on force-march/gM77-retry is a pull_request run, not a dispatch"

echo "case: a passing group run of another tree is no run of this one"
# Group 81's run passed on the tree its own landing names, not on group 77's.
not_counted "$(tree_run 49341985818 workflow_dispatch force-march/gM81 af85a0b8ae26008bb3915f192f8fe0d8e9ce749b 3b01902fdb9f678639eaa89fe5c8e79da226fd6f success "$(list "$(dispatch_ci_ok success)")")" \
  "run 49341985818 on force-march/gM81 names tree 3b01902fdb9f678639eaa89fe5c8e79da226fd6f, not this one"

echo "case: of several runs of the tree, one passing group run is enough"
landing "$(list \
  "$(tree_run 49331652496 workflow_dispatch legion-envoy-v38.4.2 "$landed" "$landed_tree" success "$(list "$(dispatch_ci_ok success)")")" \
  "$(gm77_run success "$(list "$(dispatch_ci_ok success)")")")"
check "starts nothing" "$(is "$out" "")"
check "and says what each run is" \
  "$(contains "$err" "2 ci[.]yaml run(s) were read: run 49331652496 on legion-envoy-v38.4.2 is on no merge-train group branch; run 49311924628 on force-march/gM77 passed, and so did its ci-ok: tested\$")"

summary "the main bypass check's decision"
