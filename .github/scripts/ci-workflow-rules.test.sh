#!/usr/bin/env bash
# Tests for rules 12 to 20 and 30 of `check-workflow-files.sh`, the rules of `ci_workflow_rules.py`
# that hold ci.yaml's router and the workflows beside it: no push condition in a job or step condition of
# ci.yaml or a file only ci.yaml calls (12), the re-run term in every job's `if:` (13), the cache
# key and path
# pairs between the fill workflows and every restore (14), no merge-group workflow but ci.yaml
# (15), the job shapes ci-ok's accounting reads (16), the go test lines of a job that runs the
# results action (18) and the results workflows (19); and, at the end, the planned gate of five
# jobs (Decision 39) and pr-title's condition (Decision 41), which rule 16 holds, the
# merge-group terms of the merge queue's replacement run, and the fixed shapes of
# private-names.yaml's two jobs and of pr-title-repair.yaml (20).
#
# Each case builds a miniature
# repository under a temporary directory, the router fixture() writes, and runs the real
# check-workflow-files.sh in it, so the script under test is the file CI runs; the check's own
# rules 1 to 11 hold the fixture too, and it passes them. The boundary harnesses are described
# in .github/ci-notes/README.md. Rule 20's cases copy the repository's own private-names.yaml or
# pr-title-repair.yaml into a fixture that holds no router, and change one thing in it.
#
# It needs python3 with PyYAML, and jq, which rule 16 runs ci-ok-classes.jq with.
#
# Run from anywhere: .github/scripts/ci-workflow-rules.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check-workflow-files.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# fixture <name>: a router, ci.yaml with the shape its rules read - the changes job with the ref
# step and the output ref_is_main, the jobs app, image and lint, each ending with the ci-ok report
# and gated on no output of changes, and pr-title (with Decision 41's needs: and if:), private-names
# and ci-ok, the jobs main's ruleset requires - with check-workflow-files.sh and ci-ok-classes.jq
# linked in. Echoes the fixture root.
fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/scripts" "$root/.github/workflows"
  for linked in check-workflow-files.sh ci-ok-classes.jq; do
    ln -s "$script_dir/$linked" "$root/.github/scripts/$linked"
  done
  cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: CI
on: [pull_request]
env:
  CI_OK_EXEMPT: '["ci-ok", "pr-title", "private-names"]'
jobs:
  changes:
    if: (github.event_name != 'merge_group' || github.run_attempt == '1')
    runs-on: ubuntu-24.04
    outputs:
      app: ${{ steps.select.outputs.app }}
      image: ${{ steps.select.outputs.image }}
      site: ${{ steps.select.outputs.site }}
      ref_is_main: ${{ steps.ref.outputs.is_main }}
    steps:
      - name: Read whether this run's ref is exactly refs/heads/main
        id: ref
        run: if [ "$GITHUB_REF" = refs/heads/main ]; then echo is_main=true; else echo is_main=false; fi >> "$GITHUB_OUTPUT"
      - name: Answer which jobs this run reaches
        id: select
        run: echo app=true >> "$GITHUB_OUTPUT"
  app:
    needs: changes
    if: github.event_name != 'schedule' && (github.event_name != 'merge_group' || github.run_attempt == '1')
    runs-on: ubuntu-24.04
    steps:
      - name: Test the app
        run: go test ./cmd/app ./lib
        working-directory: mod
      - name: Report ci-ok when this job decides a merge-group run
        if: always()
        uses: ./.github/actions/ci-ok-report
        with:
          changes: ${{ toJSON(needs.changes) }}
          job-status: ${{ job.status }}
  image:
    needs: changes
    if: github.event_name == 'pull_request' && (github.event_name != 'merge_group' || github.run_attempt == '1')
    runs-on: ubuntu-24.04
    steps:
      - name: Build
        run: go build ./...
      - name: Report ci-ok when this job decides a merge-group run
        if: always()
        uses: ./.github/actions/ci-ok-report
        with:
          changes: ${{ toJSON(needs.changes) }}
          job-status: ${{ job.status }}
  lint:
    needs: changes
    if: (github.event_name != 'merge_group' || github.run_attempt == '1')
    runs-on: ubuntu-24.04
    steps:
      - name: Lint everything
        run: echo lint
      - name: Report ci-ok when this job decides a merge-group run
        if: always()
        uses: ./.github/actions/ci-ok-report
        with:
          changes: ${{ toJSON(needs.changes) }}
          job-status: ${{ job.status }}
  pr-title:
    name: ${{ github.event_name == 'workflow_dispatch' && 'pr-title (dispatch)' || github.event_name == 'schedule' && 'pr-title (schedule)' || 'pr-title' }}
    needs: changes
    if: ${{ !cancelled() && !github.event.pull_request.draft && (github.event_name != 'workflow_dispatch' || (needs.changes.result == 'success' && needs.changes.outputs.pr_title_planned == 'true')) }}
    runs-on: ubuntu-24.04
    steps:
      - name: Check the pull request's text
        run: echo text
  private-names:
    name: ${{ github.event_name == 'merge_group' && github.run_attempt == '1' && 'private-names' || github.event_name == 'schedule' && 'private-names (schedule)' || 'private-names (not run)' }}
    if: (github.event_name == 'merge_group' && github.run_attempt == '1') || github.event_name == 'schedule'
    runs-on: ubuntu-24.04
    steps:
      - name: Check the tree's names
        run: echo names
  ci-ok:
    name: ${{ github.event_name == 'workflow_dispatch' && needs.changes.outputs.ref_is_main != 'true' && 'ci-ok (dispatch)' || 'ci-ok' }}
    needs: [changes, app, image, lint]
    if: ${{ always() }}
    runs-on: ubuntu-24.04
    steps:
      - name: Judge every job of this run
        run: echo verdict
      - name: Set every other ci-ok on this head to this job's conclusion
        if: ${{ always() && !(github.event_name == 'workflow_dispatch' && needs.changes.outputs.ref_is_main != 'true') && !needs.changes.outputs.same_head_run && !(steps.verdict.outcome == 'failure' && github.event_name == 'merge_group' && github.run_attempt == '1') }}
        run: echo reconcile
YAML
  echo "$root"
}

# run_check <root>: the check in the fixture.
run_check() {
  local root=$1
  set +e
  out=$("$root/.github/scripts/check-workflow-files.sh" 2>&1)
  status=$?
  set -e
}

# replace <file> <old> <new>: one literal replacement, failing the case loudly if <old> is absent.
replace() {
  local file=$1 old=$2 new=$3 text
  text=$(<"$file")
  if [[ $text != *"$old"* ]]; then
    echo "  FAIL: $file has no '$old' to replace" >&2
    return 1
  fi
  printf '%s\n' "${text/"$old"/"$new"}" > "$file"
}

# calls_workflow <root>: a `suite` job of ci.yaml that calls .github/workflows/suite.yaml, whose
# `rows` job builds ./cmd/app and ends with the ci-ok report for suite, with the output and the
# verdict job's need that go with it. The verdict job waits for every job of the file, and a job of
# ci.yaml carries the term that holds it back on a re-run attempt of a merge-group run: rules 13
# and 16 hold this job to both, as they would hold a job of ci.yaml that calls a local workflow.
calls_workflow() {
  local root=$1
  replace "$root/.github/workflows/ci.yaml" "      image: \${{ steps.select.outputs.image }}" \
    $'      image: ${{ steps.select.outputs.image }}\n      suite: ${{ steps.select.outputs.suite }}'
  replace "$root/.github/workflows/ci.yaml" "    needs: [changes, app, image, lint]" \
    "    needs: [changes, app, image, lint, suite]"
  cat >> "$root/.github/workflows/ci.yaml" <<'YAML'
  suite:
    needs: changes
    if: (github.event_name != 'merge_group' || github.run_attempt == '1')
    uses: ./.github/workflows/suite.yaml
    with:
      ci-ok-changes: ${{ toJSON(needs.changes) }}
YAML
  cat > "$root/.github/workflows/suite.yaml" <<'YAML'
name: Suite
on:
  workflow_call:
    inputs:
      ci-ok-changes:
        type: string
        default: ""
jobs:
  rows:
    runs-on: ubuntu-24.04
    steps:
      - name: Build the app
        run: go build ./cmd/app
        working-directory: mod
      - name: Report ci-ok when this job decides a merge-group run
        if: always()
        uses: ./.github/actions/ci-ok-report
        with:
          job: suite
          changes: ${{ inputs.ci-ok-changes }}
          job-status: ${{ job.status }}
YAML
}

echo "case: the router fixture passes every rule"
root=$(fixture router)
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "and says what rules 12 to 19 held" \
  "$(contains "$out" '^.github/workflows/ci.yaml and the workflows it calls gate no job or step on a push')"

echo "case: a ci.yaml with no changes job is no router"
root=$(fixture no-router)
replace "$root/.github/workflows/ci.yaml" "  changes:" "  setup:"
replace "$root/.github/workflows/ci.yaml" "    if: github.event_name != 'schedule' && (github.event_name != 'merge_group' || github.run_attempt == '1')" \
  "    if: github.event_name != 'schedule'"
run_check "$root"
check "holds it to no rule of the router: the app job's missing re-run term passes" \
  "$(is "$(contains "$out" "job app's if: has no")" false)"

echo "case: a job joins ci-ok's classes by its if: alone"
# The fixture writes no list of the class: ci-ok-classes.jq reads app, image, lint and changes off
# their if:s, each of which tests no output of changes, as the jobs ci-ok holds to success.
root=$(fixture ci-ok-classes-read)
run_check "$root"
check "passes with CI_OK_EXEMPT the only list in the env" "$(is "$status" 0)"

echo "case: the env still binds a list of a class"
# A list of a class is read by nothing, and it would stand beside the jobs as the line two
# branches that each add a job both edit.
for list in CI_OK_SELECTED_BY CI_OK_PULL_REQUEST_ONLY CI_OK_MERGE_GROUP_ONLY CI_OK_ALWAYS_RUN; do
  root=$(fixture "ci-ok-stale-$list")
  replace "$root/.github/workflows/ci.yaml" "  CI_OK_EXEMPT:" "  $list: '[]'
  CI_OK_EXEMPT:"
  run_check "$root"
  check "$list: fails" "$(is "$status" 1)"
  check "$list: names it and what replaces it" \
    "$(contains "$out" "the env binds $list, a list of ci-ok's classes, which ci-ok reads off each job's if: (.github/scripts/ci-ok-classes.jq): delete it")"
done

echo "case: a job whose if: tests an output of changes for 'true'"
# No output of changes selects a job: every job runs on every run, and ci-ok.sh fails a job in no
# class.
root=$(fixture ci-ok-one-output)
replace "$root/.github/workflows/ci.yaml" "    if: github.event_name != 'schedule' && " \
  "    if: needs.changes.outputs.app == 'true' && "
run_check "$root"
check "fails" "$(is "$status" 1)"

echo "case: a job whose if: tests two outputs of changes"
root=$(fixture ci-ok-two-outputs)
replace "$root/.github/workflows/ci.yaml" "    if: github.event_name != 'schedule' && " \
  "    if: (needs.changes.outputs.app == 'true' || needs.changes.outputs.site == 'true') && "
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the job and both outputs" \
  "$(contains "$out" "job app's if: tests outputs app, site of changes, and no output of changes selects a job")"

echo "case: a job whose if: tests one output for not 'true'"
# The term skips the job on exactly the runs that output is 'true', where ci-ok, which holds every
# job to success, fails that skip.
root=$(fixture ci-ok-not-true-alone)
replace "$root/.github/workflows/ci.yaml" "  lint:
    needs: changes
    if: (github.event_name" "  lint:
    needs: changes
    if: needs.changes.outputs.image != 'true' && (github.event_name"
run_check "$root"
check "fails" "$(is "$status" 1)"

# job_if <root> <job> <if>: the job's if: line made `if: <if>`.
job_if() {
  python3 - "$1/.github/workflows/ci.yaml" "$2" "$3" <<'PY'
import re
import sys

path, job, condition = sys.argv[1:]
lines = open(path, encoding="utf-8").read().split("\n")
start = lines.index(f"  {job}:")
end = next((i for i in range(start + 1, len(lines)) if re.match(r"  \S", lines[i])), len(lines))
at = next(i for i in range(start + 1, end) if lines[i].startswith("    if:"))
lines[at] = f"    if: {condition}"
open(path, "w", encoding="utf-8").write("\n".join(lines))
PY
}
# classes_program_copy <root> <python re.sub pattern> <replacement>: the fixture's ci-ok-classes.jq
# made a copy of the real program changed by one substitution, so a case runs rule 16 over a broken
# program; fails when the pattern matches nothing.
classes_program_copy() {
  rm "$1/.github/scripts/ci-ok-classes.jq"
  regex_copy "classes_program_copy: $script_dir/ci-ok-classes.jq" "$script_dir/ci-ok-classes.jq" \
    "$1/.github/scripts/ci-ok-classes.jq" "$2" "$3"
}
# has <text> <string>: true/false for check, a fixed-string match: these strings hold [ and $,
# which contains would read as a regex.
has() { grep -Fq -- "$2" <<<"$1" && echo true || echo false; }
skip_term='!needs.changes.outputs.same_head_run'

# The same-head skip term on each of ci.yaml's five work jobs, beside its gate, is held at the end of
# this file, once the planned fixture is there.

echo "case: rule 16 refuses every other new form of a job's if: that tests an output of changes"
# A test of same_head_run that holds on a skip run (`!= 'true'`, `== ''`, the term behind a `||`
# outside or inside parentheses) would start the job there, and the skip term beside another
# output's test still tests an output that selects nothing. Each is refused, and the error names
# the one term an if: may hold. Negative control: a copy of the program that reads same_head_run as
# no output wherever it stands, a rule 16 that accepts another form, passes the four forms that
# test same_head_run otherwise. The two forms behind a `||` test the schedule, not a merge group,
# whose positive test rule 30 refuses on its own without the marker term.
guard="(github.event_name != 'merge_group' || github.run_attempt == '1')"
forms=(
  "\${{ needs.changes.outputs.same_head_run != 'true' && $guard }}"
  "\${{ needs.changes.outputs.same_head_run == '' && $guard }}"
  "\${{ github.event_name == 'schedule' || $skip_term && $guard }}"
  "\${{ (github.event_name == 'schedule' || $skip_term) && $guard }}"
  "\${{ $skip_term && needs.changes.outputs.app == 'true' && $guard }}"
)
n=0
accepted_by_copy=0
for given in "${forms[@]}"; do
  n=$((n + 1))
  root=$(fixture "skip-term-other-$n")
  job_if "$root" lint "$given"
  run_check "$root"
  check "form $n, if: $given: fails, naming the job and the one term an if: may hold" \
    "$([ "$status" -eq 1 ] && [ "$(has "$out" "job lint's if: tests output")" = true ] \
      && [ "$(has "$out" "the one term an if: may hold is \`$skip_term\`, as a conjunct of the whole condition")" = true ] \
      && echo true || echo false)"
  root=$(fixture "skip-term-other-accepted-$n")
  job_if "$root" lint "$given"
  classes_program_copy "$root" '(def tested_outputs:[\s\S]*?)\| unique;' '\1| map(select(. != "same_head_run")) | unique;'
  run_check "$root"
  [ "$status" -ne 0 ] || accepted_by_copy=$((accepted_by_copy + 1))
done
check "negative control: a rule 16 that reads same_head_run as no output wherever it stands passes the four forms that test it otherwise" \
  "$(is "$accepted_by_copy" 4)"

echo "case: ci-ok-classes.jq that cannot run"
root=$(fixture ci-ok-program-broken)
rm "$root/.github/scripts/ci-ok-classes.jq"
echo 'this is not jq (' > "$root/.github/scripts/ci-ok-classes.jq"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the program" "$(contains "$out" "ci-ok-classes.jq cannot read ci.yaml's jobs")"

echo "case: a job whose last step is not the ci-ok report"
root=$(fixture ci-ok-unreported)
replace "$root/.github/workflows/ci.yaml" "        if: always()" "        if: success()"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the job and what its last step must be" \
  "$(contains "$out" "job app's last step is not \`uses: ./.github/actions/ci-ok-report\` with \`if: always()\`")"

echo "case: a called workflow's report step guarded off after always()"
# The last step of a called job is held to `if: always()` and no other term, as the last step of a
# job of ci.yaml is: a term after always() can skip the report on the merge-group run it is for.
# Negative control: calls_workflow's report with `if: always()`, which passes.
root=$(fixture called-report)
calls_workflow "$root"
run_check "$root"
check "with if: always(): exits 0" "$(is "$status" 0)"
root=$(fixture called-report-guarded)
calls_workflow "$root"
replace "$root/.github/workflows/suite.yaml" "        if: always()" "        if: always() && github.event_name != 'merge_group'"
run_check "$root"
check "with a term after always(): fails" "$(is "$status" 1)"
check "  names the called file, its caller and the report step's one if:" \
  "$(has "$out" ".github/workflows/suite.yaml, which job suite calls, has no job whose last step is \`uses: ./.github/actions/ci-ok-report\` with \`if: always()\` and no other term, \`job: suite\`")"

# cancel_job <root>: appends a merge-group-only job that exists to stop a run the queue has
# thrown away. It reports nothing to ci-ok, as a job of CI_OK_EXEMPT must not.
cancel_job() {
  cat >> "$1/.github/workflows/ci.yaml" <<'YAML'
  cancel:
    if: github.event_name == 'merge_group' && github.run_attempt == '1'
    runs-on: ubuntu-24.04
    permissions:
      actions: write
    steps:
      - name: Cancel the rest of the run
        run: gh run cancel "$GITHUB_RUN_ID"
YAML
}

echo "case: a job CI_OK_EXEMPT names passes without the ci-ok report step"
root=$(fixture ci-ok-exempt)
cancel_job "$root"
replace "$root/.github/workflows/ci.yaml" "CI_OK_EXEMPT: '[\"ci-ok\", \"pr-title\", \"private-names\"]'" \
  "CI_OK_EXEMPT: '[\"ci-ok\", \"pr-title\", \"private-names\", \"cancel\"]'"
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "says what it checked" "$(contains "$out" '^.github/workflows/ci.yaml and the workflows it calls gate no job or step on a push')"

echo "case: a job CI_OK_EXEMPT does not name still needs the ci-ok report step"
root=$(fixture ci-ok-exempt-absent)
cancel_job "$root"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the job and what its last step must be" \
  "$(contains "$out" "job cancel's last step is not \`uses: ./.github/actions/ci-ok-report\` with \`if: always()\`")"

echo "case: a job with no term holding it back on a re-run attempt of a merge-group run"
root=$(fixture rerun-guard)
replace "$root/.github/workflows/ci.yaml" \
  "    if: github.event_name != 'schedule' && (github.event_name != 'merge_group' || github.run_attempt == '1')" \
  "    if: github.event_name != 'schedule'"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the job and the term it lacks" \
  "$(contains "$out" "job app's if: has no \`(github.event_name != 'merge_group' || github.run_attempt == '1')\`")"
check "says why the changes job's own skip is not enough" \
  "$(contains "$out" 'gh run rerun --failed` does not re-run the `changes` that succeeded')"

echo "case: a merge-group-only job with no attempt-1 term"
root=$(fixture rerun-guard-cancel)
cancel_job "$root"
replace "$root/.github/workflows/ci.yaml" \
  $'  cancel:\n    if: github.event_name == \'merge_group\' && github.run_attempt == \'1\'' \
  $'  cancel:\n    if: github.event_name == \'merge_group\''
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the job and the term it lacks" \
  "$(contains "$out" "job cancel runs on merge_group and its if: has no \`github.run_attempt == '1'\`")"

echo "case: a job named for a required check"
root=$(fixture ci-ok-job)
replace "$root/.github/workflows/ci.yaml" $'\n  image:\n' $'\n  image:\n    name: ci-ok\n'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the job and the check" \
  "$(contains "$out" "job image is named ci-ok, a check main's ruleset requires")"

echo "case: a job named for the other required check"
root=$(fixture pr-title-job)
replace "$root/.github/workflows/ci.yaml" $'\n  image:\n' $'\n  image:\n    name: pr-title\n'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the job and the check" \
  "$(contains "$out" "job image is named pr-title, a check main's ruleset requires, and is not the pr-title job")"

# The two names, the reconcile step's if: and the ref step's run: the fixture carries, as
# check_ci_ok holds them and prints them.
ciok_name="\${{ github.event_name == 'workflow_dispatch' && needs.changes.outputs.ref_is_main != 'true' && 'ci-ok (dispatch)' || 'ci-ok' }}"
prtitle_name="\${{ github.event_name == 'workflow_dispatch' && 'pr-title (dispatch)' || github.event_name == 'schedule' && 'pr-title (schedule)' || 'pr-title' }}"
# pr-title's one if: (Decision 41, admitted by Decision 46), as ci_workflow_rules.py's PR_TITLE_IF.
prtitle_if="\${{ !cancelled() && !github.event.pull_request.draft && (github.event_name != 'workflow_dispatch' || (needs.changes.result == 'success' && needs.changes.outputs.pr_title_planned == 'true')) }}"
reconcile_if="\${{ always() && !(github.event_name == 'workflow_dispatch' && needs.changes.outputs.ref_is_main != 'true') && !needs.changes.outputs.same_head_run && !(steps.verdict.outcome == 'failure' && github.event_name == 'merge_group' && github.run_attempt == '1') }}"
ref_run='if [ "$GITHUB_REF" = refs/heads/main ]; then echo is_main=true; else echo is_main=false; fi >> "$GITHUB_OUTPUT"'

echo "case: a job named for a required check renamed away from the check"
root=$(fixture pr-title-renamed)
replace "$root/.github/workflows/ci.yaml" "    name: $prtitle_name" "    name: PR title"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the name it carries and the one it must carry" \
  "$(has "$out" "job pr-title carries \`name: PR title\`, and pr-title is a check main's ruleset requires: give it \`name: $prtitle_name\`")"

echo "case: a required check's job carries no name, so a dispatch of a branch would report it"
# A required check's job with no name: a workflow_dispatch run of a pull request's branch posts
# its own ci-ok, and its pr-title skipped, on the pull request's head, beside the pull request's
# own, where a reader by name takes the newer.
for job in ci-ok pr-title; do
  want=$ciok_name
  [ "$job" = ci-ok ] || want=$prtitle_name
  root=$(fixture "$job-unnamed")
  replace "$root/.github/workflows/ci.yaml" $'\n'"    name: $want"$'\n' $'\n'
  run_check "$root"
  check "$job: fails" "$(is "$status" 1)"
  check "$job: says it carries no name and names the one it must carry" \
    "$(has "$out" "job $job carries no \`name:\`, and $job is a check main's ruleset requires: give it \`name: $want\`")"
  check "$job: and says what a dispatch of a branch does" \
    "$(has "$out" "never sits beside the pull request's $job on the branch's head")"
done

echo "case: a required check's job named apart on every dispatch, main's among them"
# The bypass check's dispatch on main posts its verdict on main's tip under ci-ok, where a person
# reading that commit looks for it; only a dispatch of another ref reports under its own name.
root=$(fixture ci-ok-dispatch-everywhere)
every="\${{ github.event_name == 'workflow_dispatch' && 'ci-ok (dispatch)' || 'ci-ok' }}"
replace "$root/.github/workflows/ci.yaml" "    name: $ciok_name" "    name: $every"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the name it carries" "$(has "$out" "job ci-ok carries \`name: $every\`")"

echo "case: ci-ok named apart by an expression's comparison of the ref, which ignores case"
# GitHub's expression == and != ignore case, so github.ref != 'refs/heads/main' is false for the
# branches refs/heads/Main and refs/heads/MAIN, which git accepts, and github.ref_name != 'main'
# for those and for a tag named main: a dispatch of any of them reported ci-ok.
n=0
for form in "github.ref != 'refs/heads/main'" "github.ref_name != 'main'"; do
  n=$((n + 1))
  root=$(fixture "ci-ok-dispatch-expression-ref-$n")
  named="\${{ github.event_name == 'workflow_dispatch' && $form && 'ci-ok (dispatch)' || 'ci-ok' }}"
  replace "$root/.github/workflows/ci.yaml" "    name: $ciok_name" "    name: $named"
  run_check "$root"
  check "$form: fails" "$(is "$status" 1)"
  check "$form: names the form it carries and the one it must carry" \
    "$(has "$out" "job ci-ok carries \`name: $named\`, and ci-ok is a check main's ruleset requires: give it \`name: $ciok_name\`")"
done

echo "case: a job whose name expression can evaluate to a required check's name"
# A plain-name comparison alone passes `\${{ … && 'ci-ok' || 'changes' }}`: on a run where the
# term is true, that job posts the required check under its own result, and a skipped one posts a
# pass.
root=$(fixture ci-ok-in-expression)
replace "$root/.github/workflows/ci.yaml" $'\n  image:\n' \
  $'\n  image:\n    name: ${{ github.event_name == \'merge_group\' && \'ci-ok\' || \'image\' }}\n'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the job, its name and the check it can evaluate to" \
  "$(contains "$out" "job image carries \`name: \${{ github.event_name == 'merge_group' && 'ci-ok' || 'image' }}\`, which evaluates to ci-ok on some run, a check main's ruleset requires, and is not the ci-ok job")"
root=$(fixture image-named-by-expression)
replace "$root/.github/workflows/ci.yaml" $'\n  image:\n' \
  $'\n  image:\n    name: ${{ github.event_name == \'merge_group\' && \'image (queue)\' || \'image\' }}\n'
run_check "$root"
check "a name expression that names no required check passes" "$(is "$status" 0)"

echo "case: the verdict job's reconcile step runs on a dispatch of another ref, after the hold, or on a skip run"
# On a dispatch of another ref every other ci-ok of the head is a pull request's or the queue's,
# and the step would set each posted one to that run's verdict; `if: always()` alone runs the step
# there, and the expression's comparison of github.ref reads refs/heads/Main as main. The third
# shape runs the step on a merge group's first attempt whose verdict failed too, after the hold
# step, which must end the job so its check run concludes the moment the group is the front. The
# fourth, the step's if: before the same-head skip, runs it on a skip run, whose verdict is another
# run's at its head, so a refused read of that run would set that run's ci-ok to failure.
n=0
for given in "always()" "\${{ always() && !(github.event_name == 'workflow_dispatch' && github.ref != 'refs/heads/main') }}" \
  "\${{ always() && !(github.event_name == 'workflow_dispatch' && needs.changes.outputs.ref_is_main != 'true') }}" \
  "\${{ always() && !(github.event_name == 'workflow_dispatch' && needs.changes.outputs.ref_is_main != 'true') && !(steps.verdict.outcome == 'failure' && github.event_name == 'merge_group' && github.run_attempt == '1') }}"; do
  n=$((n + 1))
  root=$(fixture "ci-ok-reconcile-if-$n")
  replace "$root/.github/workflows/ci.yaml" "        if: $reconcile_if" "        if: $given"
  run_check "$root"
  check "if: $given: fails" "$(is "$status" 1)"
  check "if: $given: names the step, the if: it carries and the one it must carry" \
    "$(has "$out" "job ci-ok's step \"Set every other ci-ok on this head to this job's conclusion\" carries \`if: $given\`: give it \`if: $reconcile_if\`")"
done

echo "case: a deep dispatch must neither report nor reconcile the required ci-ok check"
root=$(fixture ci-ok-deep-dispatch)
workflow="$root/.github/workflows/ci.yaml"
replace "$workflow" "on: [pull_request]" $'on:\n  pull_request:\n  workflow_dispatch:\n    inputs:\n      formal-models-deep:\n        type: boolean\n        default: false'
limited_dispatch="github.event_name == 'workflow_dispatch' && (inputs.formal-models-deep || needs.changes.outputs.ref_is_main != 'true')"
deep_name="\${{ $limited_dispatch && 'ci-ok (dispatch)' || 'ci-ok' }}"
deep_if="\${{ always() && !($limited_dispatch) && !needs.changes.outputs.same_head_run && !(steps.verdict.outcome == 'failure' && github.event_name == 'merge_group' && github.run_attempt == '1') }}"
replace "$workflow" "    name: $ciok_name" "    name: $deep_name"
replace "$workflow" "        if: $reconcile_if" "        if: $deep_if"
run_check "$root"
check "name and reconcile if both exclude deep dispatch: exit $status (want 0)" "$(is "$status" 0)"
replace "$workflow" "    name: $deep_name" "    name: $ciok_name"
run_check "$root"
check "name omits inputs.formal-models-deep: exit $status (want 1)" "$(is "$status" 1)"
check "names the required deep dispatch name" "$(has "$out" "give it \`name: $deep_name\`")"
replace "$workflow" "    name: $ciok_name" "    name: $deep_name"
replace "$workflow" "        if: $deep_if" "        if: $reconcile_if"
run_check "$root"
check "reconcile if omits inputs.formal-models-deep: exit $status (want 1)" "$(is "$status" 1)"
check "names the required deep dispatch reconcile condition" "$(has "$out" "give it \`if: $deep_if\`")"

echo "case: the changes job without the output the name and the reconcile step read"
root=$(fixture ref-output-absent)
replace "$root/.github/workflows/ci.yaml" $'      ref_is_main: ${{ steps.ref.outputs.is_main }}\n' ""
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the output it must carry" \
  "$(has "$out" "the changes job has no output ref_is_main: give it \`ref_is_main: \${{ steps.ref.outputs.is_main }}\`")"

echo "case: the changes job's ref step changed from the exact shell test"
# A case-folding test reads refs/heads/Main as main again, a step held back by an if: writes
# nothing on the runs it skips, and with no step the output is empty on every run.
fold_run='if [ "${GITHUB_REF,,}" = refs/heads/main ]; then echo is_main=true; else echo is_main=false; fi >> "$GITHUB_OUTPUT"'
for change in fold if absent; do
  root=$(fixture "ref-step-$change")
  case $change in
    fold) replace "$root/.github/workflows/ci.yaml" "        run: $ref_run" "        run: $fold_run" ;;
    if) replace "$root/.github/workflows/ci.yaml" $'        id: ref\n' \
          $'        id: ref\n        if: github.event_name == \'workflow_dispatch\'\n' ;;
    absent) replace "$root/.github/workflows/ci.yaml" \
              $'      - name: Read whether this run\'s ref is exactly refs/heads/main\n        id: ref\n'"        run: $ref_run"$'\n' "" ;;
  esac
  run_check "$root"
  check "$change: fails" "$(is "$status" 1)"
  check "$change: names the step and the exact run: it must carry" \
    "$(has "$out" "with id ref, and must hold exactly one, named \"Read whether this run's ref is exactly refs/heads/main\", with no \`if:\` and \`run: $ref_run\`")"
done

echo "case: the ref step the check holds ci.yaml to reads main case-sensitively"
# The check holds ci.yaml's step to REF_STEP_RUN, ci_workflow_rules.py's own text, and this case runs
# that text: only exactly refs/heads/main is main, and Main, MAIN, a tag named main, a branch whose
# name starts with main and a pull request's merge ref are not.
held_run=$(cd "$script_dir" && PYTHONDONTWRITEBYTECODE=1 python3 -c 'import ci_workflow_rules as c; print(c.REF_STEP_RUN)' 2>&1) ||
  held_run="ci_workflow_rules.py holds no REF_STEP_RUN"
check "is the fixture's step" "$(is "$held_run" "$ref_run")"
for pair in refs/heads/main=true refs/heads/Main=false refs/heads/MAIN=false refs/tags/main=false \
  refs/heads/main-next=false refs/pull/1/merge=false; do
  ref=${pair%=*}
  want=${pair#*=}
  : >"$work/ref-output"
  GITHUB_REF=$ref GITHUB_OUTPUT="$work/ref-output" bash -c "$held_run" 2>/dev/null || true
  check "$ref: writes is_main=$want" "$(is "$(cat "$work/ref-output")" "is_main=$want")"
done

echo "case: a job named for a required check holding the re-run term"
root=$(fixture pr-title-rerun-guard)
replace "$root/.github/workflows/ci.yaml" "    if: $prtitle_if" \
  "    if: (github.event_name != 'merge_group' || github.run_attempt == '1')"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "says a skipped required check passes" \
  "$(contains "$out" "job pr-title is named for a check main's ruleset requires and its if: holds a term that skips it on a re-run attempt of a merge-group run")"

echo "case: pr-title on any other if:, which skips it where Decision 41's runs it"
# Decision 46: pr-title holds Decision 41's if: and no other. This one skips it on a dispatch of main
# that planned it, and its own skip posts the name expression's text, which GitHub writes for a
# job it skips. Negative control: the fixture, which holds Decision 41's if: and passes the cases
# above.
root=$(fixture pr-title-skips-dispatch)
other_if="\${{ github.event_name == 'pull_request' || github.event_name == 'merge_group' }}"
replace "$root/.github/workflows/ci.yaml" "    if: $prtitle_if" "    if: $other_if"
run_check "$root"
check "fails, naming pr-title's if:" \
  "$([ "$status" -eq 1 ] && [ "$(has "$out" "job pr-title carries \`if: $other_if\`")" = true ] && echo true || echo false)"

echo "case: the verdict job holding the re-run term"
root=$(fixture ci-ok-rerun-guard)
replace "$root/.github/workflows/ci.yaml" "    if: \${{ always() }}" \
  "    if: \${{ always() && (github.event_name != 'merge_group' || github.run_attempt == '1') }}"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the verdict and what a skip would hand the group" \
  "$(contains "$out" "job ci-ok is named for a check main's ruleset requires and its if: holds a term that skips it on a re-run attempt of a merge-group run: a skipped job's check run is a passing required check, so that attempt would merge on ci-ok concluded by nothing")"

echo "case: a job CI_OK_EXEMPT does not name the pr-title job"
root=$(fixture pr-title-not-exempt)
replace "$root/.github/workflows/ci.yaml" "CI_OK_EXEMPT: '[\"ci-ok\", \"pr-title\", \"private-names\"]'" "CI_OK_EXEMPT: '[\"ci-ok\", \"private-names\"]'"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "asks it for the report step no exempt job carries" \
  "$(contains "$out" "job pr-title's last step is not \`uses: ./.github/actions/ci-ok-report\`")"
check "and asks the verdict to need it" \
  "$(contains "$out" "job ci-ok does not need pr-title, so it reaches the verdict while that job is still running and says nothing about it; add pr-title to its needs:")"

echo "case: the file has no pr-title job"
root=$(fixture pr-title-absent)
replace "$root/.github/workflows/ci.yaml" $'  pr-title:\n'"    name: $prtitle_name"$'\n    needs: changes\n'"    if: $prtitle_if"$'\n    runs-on: ubuntu-24.04\n    steps:\n      - name: Check the pull request\'s text\n        run: echo text\n' ""
replace "$root/.github/workflows/ci.yaml" "CI_OK_EXEMPT: '[\"ci-ok\", \"pr-title\", \"private-names\"]'" "CI_OK_EXEMPT: '[\"ci-ok\", \"private-names\"]'"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the check nothing would carry" \
  "$(contains "$out" "this file has no pr-title job, a check main's ruleset requires")"

echo "case: the ci-ok job does not need a job of the file"
root=$(fixture ci-ok-needs-missing)
replace "$root/.github/workflows/ci.yaml" "    needs: [changes, app, image, lint]" "    needs: [changes, app, lint]"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the job it would judge nothing of" \
  "$(contains "$out" "job ci-ok does not need image, so it reaches the verdict while that job is still running and says nothing about it; add image to its needs:")"

echo "case: the ci-ok job needs a job CI_OK_EXEMPT names"
root=$(fixture ci-ok-needs-exempt)
cancel_job "$root"
replace "$root/.github/workflows/ci.yaml" "CI_OK_EXEMPT: '[\"ci-ok\", \"pr-title\", \"private-names\"]'" \
  "CI_OK_EXEMPT: '[\"ci-ok\", \"pr-title\", \"private-names\", \"cancel\"]'"
replace "$root/.github/workflows/ci.yaml" "    needs: [changes, app, image, lint]" "    needs: [changes, app, image, lint, cancel]"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the exempt job and why the verdict cannot read it" \
  "$(contains "$out" "job ci-ok needs cancel, but CI_OK_EXEMPT holds it outside ci-ok's accounting, and ci-ok.sh fails a result for a job in none of ci-ok's classes; drop it from its needs:")"

echo "case: CI_OK_EXEMPT does not name the ci-ok job"
root=$(fixture ci-ok-not-exempt)
replace "$root/.github/workflows/ci.yaml" "  CI_OK_EXEMPT: '[\"ci-ok\", \"pr-title\", \"private-names\"]'" "  CI_OK_EXEMPT: '[\"pr-title\", \"private-names\"]'"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "says the verdict reports nothing to itself" \
  "$(contains "$out" "CI_OK_EXEMPT does not name ci-ok, which reports no verdict to itself")"
check "and asks it for the report step no exempt job carries" \
  "$(contains "$out" "job ci-ok's last step is not \`uses: ./.github/actions/ci-ok-report\`")"

echo "case: the private-names job, a required check posted on a merge group alone"
names_name="    name: \${{ github.event_name == 'merge_group' && github.run_attempt == '1' && 'private-names' || github.event_name == 'schedule' && 'private-names (schedule)' || 'private-names (not run)' }}"
names_if_text="(github.event_name == 'merge_group' && github.run_attempt == '1') || github.event_name == 'schedule'"
names_if="    if: $names_if_text"
root=$(fixture merge-group-check-plain-name)
replace "$root/.github/workflows/ci.yaml" "$names_name" "    name: private-names"
run_check "$root"
check "a plain name: fails" "$(is "$status" 1)"
check "asks for the merge-group name" \
  "$(contains "$out" "job private-names carries \`name: private-names\`, and private-names is a check main's ruleset requires that another workflow posts on a pull request's head")"
root=$(fixture merge-group-check-no-attempt)
replace "$root/.github/workflows/ci.yaml" "$names_if" "    if: (github.event_name == 'merge_group') || github.event_name == 'schedule'"
run_check "$root"
check "an if: with no attempt term: fails" "$(is "$status" 1)"
check "asks for the merge-group if:" \
  "$(has "$out" "job private-names carries \`if: (github.event_name == 'merge_group') || github.event_name == 'schedule'\`: give it \`if: $names_if_text\`")"
check "and the re-run attempt term" \
  "$(contains "$out" "job private-names runs on merge_group and its if: has no \`github.run_attempt == '1'\`")"
# An if: that admits a pull request, and one of the merge group alone, which skips the job on a
# scheduled run: each is refused for the pinned one.
for drift in widened merge-group-only; do
  case $drift in
    widened) drift_if="$names_if_text || github.event_name == 'pull_request'" label="an if: that admits a pull request too" ;;
    merge-group-only) drift_if="github.event_name == 'merge_group' && github.run_attempt == '1'" label="an if: of the merge group alone" ;;
  esac
  root=$(fixture "merge-group-check-$drift")
  replace "$root/.github/workflows/ci.yaml" "$names_if" "    if: $drift_if"
  run_check "$root"
  check "$label: fails" "$(is "$status" 1)"
  check "asks for the pinned if:" \
    "$(has "$out" "job private-names carries \`if: $drift_if\`: give it \`if: $names_if_text\`, the conditions its name holds, so it runs on a merge group's first attempt and on a scheduled run, and nowhere else")"
done
root=$(fixture merge-group-check-absent)
replace "$root/.github/workflows/ci.yaml" $'  private-names:\n'"$names_name"$'\n'"$names_if"$'\n    runs-on: ubuntu-24.04\n    steps:\n      - name: Check the tree\'s names\n        run: echo names\n' ""
replace "$root/.github/workflows/ci.yaml" "CI_OK_EXEMPT: '[\"ci-ok\", \"pr-title\", \"private-names\"]'" "CI_OK_EXEMPT: '[\"ci-ok\", \"pr-title\"]'"
run_check "$root"
check "no private-names job: fails" "$(is "$status" 1)"
check "names the check nothing would carry on a merge group" "$(contains "$out" "this file has no private-names job")"

echo "case: the file has no ci-ok job"
# The job is the last of the fixture, and `replace` reads the file without its trailing newline,
# so the block to cut starts at the newline before it and ends at its last line.
root=$(fixture ci-ok-absent)
replace "$root/.github/workflows/ci.yaml" $'\n  ci-ok:\n    name: '"$ciok_name"$'\n    needs: [changes, app, image, lint]\n    if: ${{ always() }}\n    runs-on: ubuntu-24.04\n    steps:\n      - name: Judge every job of this run\n        run: echo verdict\n      - name: Set every other ci-ok on this head to this job\'s conclusion\n        if: '"$reconcile_if"$'\n        run: echo reconcile' ""
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the check nothing would carry" \
  "$(contains "$out" "this file has no ci-ok job, the check main's ruleset requires")"


echo "case: a step of ci.yaml gated on a push, an event the workflow does not run on"
root=$(fixture push-gated-step)
replace "$root/.github/workflows/ci.yaml" "      - name: Test the app" \
  $'      - name: Test the app\n        if: github.event_name == \'push\''
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the job, the step and the expression" \
  "$(contains "$out" "job app step \"Test the app\" has \`if: github.event_name == 'push'\`, which tests \`github.event_name == 'push'\`")"
check "says where such work belongs instead" \
  "$(contains "$out" 'belongs in .github/workflows/ci-caches.yaml')"

echo "case: a job of ci.yaml gated on main's ref"
root=$(fixture push-gated-job)
replace "$root/.github/workflows/ci.yaml" "    if: github.event_name != 'schedule' &&" \
  "    if: github.event_name != 'schedule' && github.ref != 'refs/heads/main' &&"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the job and the comparison" \
  "$(contains "$out" "job app has \`if: github.event_name != 'schedule' && github.ref != 'refs/heads/main' && (github.event_name != 'merge_group' || github.run_attempt == '1')\`, which tests \`github.ref != 'refs/heads/main'\`")"

echo "case: github.ref_name, and github.ref outside such a comparison, are no push gate"
root=$(fixture push-gate-free)
replace "$root/.github/workflows/ci.yaml" "    if: github.event_name != 'schedule' &&" \
  "    if: github.event_name != 'schedule' && github.ref_name != 'main' && !startsWith(github.ref, 'refs/heads/gh-readonly-queue/') &&"
run_check "$root"
check "exits 0" "$(is "$status" 0)"

# cache_workflow <root>: the shape .github/workflows/ci-caches.yaml and ci.yaml have here - a fill
# job that looks the family's key up, builds only on a miss and saves the entry, and a restore of
# that same key and those same paths in the job that reads it.
cache_workflow() {
  cat > "$1/.github/workflows/ci-caches.yaml" <<'YAML'
name: CI caches
on:
  push:
    branches: [main]
jobs:
  fill:
    runs-on: ubuntu-24.04
    steps:
      - id: go-app
        uses: actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0
        with:
          path: |
            ~/go/pkg/mod
            ~/.cache/go-build
          key: go-app-${{ runner.os }}
          lookup-only: true
      - if: steps.go-app.outputs.cache-hit != 'true'
        run: go test -count=1 ./cmd/app ./lib
        working-directory: mod
      - if: steps.go-app.outputs.cache-hit != 'true'
        run: go test -c -o /dev/null -race ./lib/
        working-directory: mod
      - if: steps.go-app.outputs.cache-hit != 'true'
        uses: actions/cache/save@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0
        with:
          path: |
            ~/go/pkg/mod
            ~/.cache/go-build
          key: go-app-${{ runner.os }}
YAML
  replace "$1/.github/workflows/ci.yaml" "      - name: Test the app" \
    $'      - id: go-cache\n        uses: actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0\n        with:\n          path: |\n            ~/go/pkg/mod\n            ~/.cache/go-build\n          key: go-app-${{ runner.os }}\n          restore-keys: ${{ format(\'go-app-{0}-\', runner.os) }}\n      - name: Test the app'
}

echo "case: a family ci-caches.yaml saves under the key and paths ci.yaml restores"
root=$(fixture cache-round-trip)
cache_workflow "$root"
run_check "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: a restore key that drifted from the key ci-caches.yaml saves"
root=$(fixture cache-key-drift)
cache_workflow "$root"
replace "$root/.github/workflows/ci.yaml" 'key: go-app-${{ runner.os }}' 'key: go-app-${{ runner.os }}-v2'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the family and both keys" \
  "$(contains "$out" 'job fill saves family go-app under key .*, but job app of .github/workflows/ci.yaml restores it under .*-v2')"

echo "case: a restore path the save of that family does not name"
root=$(fixture cache-path-drift)
cache_workflow "$root"
replace "$root/.github/workflows/ci.yaml" $'            ~/.cache/go-build\n' $'            ~/.cache/go-build\n            ~/.cache/legion\n'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names both path lists" \
  "$(contains "$out" 'job fill saves family go-app from ~/go/pkg/mod, ~/.cache/go-build, but job app of .github/workflows/ci.yaml restores it into ~/go/pkg/mod, ~/.cache/go-build, ~/.cache/legion')"

echo "case: a family ci-caches.yaml fills that no workflow of the directory restores"
root=$(fixture cache-unrestored)
cache_workflow "$root"
replace "$root/.github/workflows/ci.yaml" 'key: go-app-${{ runner.os }}' 'key: go-other-${{ runner.os }}'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the family nothing restores" \
  "$(contains "$out" 'job fill saves cache family go-app, which no actions/cache/restore of .github/workflows/ci.yaml, of a workflow it calls or of any other workflow of .github/workflows reads, so it is a fill nobody reads')"

# A restore of a family no workflow saves misses on every run and fails nothing. A misspelled
# family name (go-envoy-tests- for go-envoy-test) is such a family: the paired-key rules above
# read it as a family of its own, and they hold it to nothing.
echo "case: a restore of a family no workflow of the repository saves"
root=$(fixture cache-restore-unsaved)
cache_workflow "$root"
replace "$root/.github/workflows/ci.yaml" "      - name: Test the app" \
  $'      - uses: actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0\n        with:\n          path: |\n            ~/go/pkg/mod\n            ~/.cache/go-build\n          key: go-apps-${{ runner.os }}\n      - name: Test the app'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the file, the job, the family and the families a save writes" \
  "$(contains "$out" '::error file=.github/workflows/ci.yaml::job app restores cache family go-apps, which no actions/cache/save of any workflow or local action of this repository writes: .* name a family a save writes (go-app)')"

# docs_restore <root>: cache_workflow's fixture with a second restore in ci.yaml, of the family
# go-docs, which ci-caches.yaml does not save; the cases below give a save of it to another file.
docs_restore() {
  cache_workflow "$1"
  replace "$1/.github/workflows/ci.yaml" "      - name: Test the app" \
    $'      - id: go-docs\n        uses: actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0\n        with:\n          path: |\n            ~/go/pkg/mod\n            ~/.cache/go-build\n          key: go-docs-${{ runner.os }}\n      - name: Test the app'
}

# docs_save <root> <key>: a workflow of its own, docs.yaml, whose build job restores go-docs as
# the step go-cache and saves it under <key>, as docs-site.yaml saves go-docs here.
docs_save() {
  cat > "$1/.github/workflows/docs.yaml" <<YAML
name: Docs
on:
  push:
    branches: [main]
jobs:
  build:
    runs-on: ubuntu-24.04
    steps:
      - id: go-cache
        uses: actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0
        with:
          path: |
            ~/go/pkg/mod
            ~/.cache/go-build
          key: go-docs-\${{ runner.os }}
      - uses: actions/cache/save@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0
        with:
          path: |
            ~/go/pkg/mod
            ~/.cache/go-build
          key: $2
YAML
}

echo "case: a restore of a family another workflow saves under its restore's computed key"
root=$(fixture cache-restore-saved-elsewhere)
docs_restore "$root"
docs_save "$root" '${{ steps.go-cache.outputs.cache-primary-key }}'
run_check "$root"
check "exits 0 ($status)" "$(is "$status" 0)"
check "names no unsaved family" "$(is "$(contains "$out" 'restores cache family go-docs')" false)"

echo "case: a restore of a family another workflow saves under a key with a hashFiles()"
root=$(fixture cache-restore-saved-hashfiles)
docs_restore "$root"
docs_save "$root" "go-docs-\${{ runner.os }}-\${{ hashFiles('mod/go.mod') }}"
run_check "$root"
check "exits 0 ($status)" "$(is "$status" 0)"
check "names no unsaved family" "$(is "$(contains "$out" 'restores cache family go-docs')" false)"

echo "case: a restore of a family only a save whose family cannot be read might write"
root=$(fixture cache-restore-saved-unread)
docs_restore "$root"
docs_save "$root" '${{ steps.other.outputs.cache-primary-key }}'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "says no save it can read writes the family, never that no save does" \
  "$(contains "$out" 'job app restores cache family go-docs, which no actions/cache/save this check can read writes\.')"
check "names the save it cannot read, and why" \
  "$(contains "$out" 'It cannot read the family of the save of job build of .github/workflows/docs.yaml under `${{ steps.other.outputs.cache-primary-key }}`, which names no actions/cache/restore of its steps, so one of those may write it')"

echo "case: a restore of a family a composite action of the repository saves"
root=$(fixture cache-restore-saved-action)
docs_restore "$root"
mkdir -p "$root/.github/actions/docs-cache"
cat > "$root/.github/actions/docs-cache/action.yml" <<'YAML'
name: Docs cache
description: Restores and saves go-docs.
runs:
  using: composite
  steps:
    - id: go-cache
      uses: actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0
      with:
        path: |
          ~/go/pkg/mod
          ~/.cache/go-build
        key: go-docs-${{ runner.os }}
    - uses: actions/cache/save@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0
      with:
        path: |
          ~/go/pkg/mod
          ~/.cache/go-build
        key: ${{ steps.go-cache.outputs.cache-primary-key }}
YAML
run_check "$root"
check "exits 0 ($status)" "$(is "$status" 0)"
check "names no unsaved family" "$(is "$(contains "$out" 'restores cache family go-docs')" false)"

# release_restore <root> <key>: a workflow ci.yaml does not call - a release build, as
# release.yaml and release-envoy-infra.yaml are here - restoring the go-app entry ci-caches.yaml
# fills, under <key>. Its restore misses as silently as one of ci.yaml's when its key drifts, so
# the save is held to it too; only the existence check stays ci.yaml's.
release_restore() {
  cat > "$1/.github/workflows/release.yaml" <<YAML
name: Release
on:
  push:
    branches: [main]
jobs:
  build:
    runs-on: ubuntu-24.04
    steps:
      - uses: actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0
        with:
          path: |
            ~/go/pkg/mod
            ~/.cache/go-build
          key: $2
          restore-keys: go-app-\${{ runner.os }}-
YAML
}

echo "case: a release workflow restoring a filled family under the key ci-caches.yaml saves"
root=$(fixture cache-release-same)
cache_workflow "$root"
release_restore "$root" 'go-app-${{ runner.os }}'
run_check "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: a release workflow's restore key that drifted from the key ci-caches.yaml saves"
root=$(fixture cache-release-drift)
cache_workflow "$root"
release_restore "$root" 'go-app-${{ runner.os }}-v2'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the release workflow's job and both keys" \
  "$(contains "$out" 'job fill saves family go-app under key .*, but job build of .github/workflows/release.yaml restores it under .*-v2')"

echo "case: a family only a release workflow restores"
# A fill serves the release and nightly workflows that restore it as well as ci.yaml's run.
root=$(fixture cache-release-only)
cache_workflow "$root"
release_restore "$root" 'go-app-${{ runner.os }}'
replace "$root/.github/workflows/ci.yaml" 'key: go-app-${{ runner.os }}' 'key: go-other-${{ runner.os }}'
run_check "$root"
check "names no family nothing restores, since the release workflow reads it" \
  "$(is "$(contains "$out" 'job fill saves cache family go-app, which no actions/cache/restore')" false)"

echo "case: a lookup of ci-caches.yaml whose key drifted from the key its own save writes"
root=$(fixture cache-lookup-drift)
cache_workflow "$root"
replace "$root/.github/workflows/ci-caches.yaml" $'          key: go-app-${{ runner.os }}\n          lookup-only: true' $'          key: go-app-${{ runner.os }}-v2\n          lookup-only: true'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the lookup's job and both keys" \
  "$(contains "$out" 'job fill saves family go-app under key .*, but job fill of .github/workflows/ci-caches.yaml restores it under .*-v2')"

echo "case: a lookup of ci-caches.yaml that downloads the entry"
root=$(fixture cache-lookup-only)
cache_workflow "$root"
replace "$root/.github/workflows/ci-caches.yaml" "          lookup-only: true"$'\n' ""
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the job and the family" \
  "$(contains "$out" "job fill's actions/cache/restore of family go-app is not \`lookup-only: true\`")"

echo "case: a lookup of ci-caches.yaml with restore-keys"
root=$(fixture cache-lookup-prefix)
cache_workflow "$root"
replace "$root/.github/workflows/ci-caches.yaml" "          lookup-only: true" $'          lookup-only: true\n          restore-keys: go-app-'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the job and the family" \
  "$(contains "$out" "job fill's actions/cache/restore of family go-app has restore-keys")"

# refill_workflow <root>: cache_workflow's shape with the fill made again on every push, as
# ci-caches.yaml's Go families but go-envoy-infra are filled: the fill's restore
# downloads the family's newest entry (no lookup-only, and its key and a `-` as restore-keys), its
# builds and its save run on every push, and its save names the commit after the key ci.yaml
# restores.
refill_workflow() {
  local caches="$1/.github/workflows/ci-caches.yaml" gate=$'      - if: steps.go-app.outputs.cache-hit != \'true\'\n'
  cache_workflow "$1"
  replace "$caches" $'          key: go-app-${{ runner.os }}\n          lookup-only: true' \
    $'          key: go-app-${{ runner.os }}\n          restore-keys: go-app-${{ runner.os }}-'
  replace "$caches" "${gate}        run: go test -count" '      - run: go test -count'
  replace "$caches" "${gate}        run: go test -c" '      - run: go test -c'
  replace "$caches" "${gate}        uses: actions/cache/save" '      - uses: actions/cache/save'
  replace "$caches" \
    $'cache/save@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0\n        with:\n          path: |\n            ~/go/pkg/mod\n            ~/.cache/go-build\n          key: go-app-${{ runner.os }}' \
    $'cache/save@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0\n        with:\n          path: |\n            ~/go/pkg/mod\n            ~/.cache/go-build\n          key: go-app-${{ runner.os }}-${{ github.sha }}'
}

echo "case: a family ci-caches.yaml fills again on every push, under the key ci.yaml restores and the commit"
root=$(fixture cache-refill)
refill_workflow "$root"
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "and the save does name the commit" \
  "$(contains "$(<"$root/.github/workflows/ci-caches.yaml")" 'key: go-app-\${{ runner.os }}-\${{ github.sha }}')"

echo "case: a family saved under the commit whose ci-caches.yaml restore is a lookup"
root=$(fixture cache-refill-lookup)
refill_workflow "$root"
replace "$root/.github/workflows/ci-caches.yaml" '          restore-keys: go-app-${{ runner.os }}-' '          lookup-only: true'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the job, the family and what the fill then builds" \
  "$(contains "$out" "job fill's actions/cache/restore of family go-app is \`lookup-only: true\`, but this workflow saves the family under \`-\\\${{ github.sha }}\`.* or each fill compiles everything from nothing")"

# An expression can evaluate to true, and the check does not evaluate it, so the fill's restore of
# a family saved under the commit may set no lookup-only at all.
echo "case: a family saved under the commit whose ci-caches.yaml restore is a lookup by expression"
root=$(fixture cache-refill-lookup-expression)
refill_workflow "$root"
replace "$root/.github/workflows/ci-caches.yaml" '          restore-keys: go-app-${{ runner.os }}-' $'          restore-keys: go-app-${{ runner.os }}-\n          lookup-only: ${{ true }}'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the job, the family and the expression" \
  "$(contains "$out" "job fill's actions/cache/restore of family go-app is \`lookup-only: \\\${{ true }}\`, but this workflow saves the family under")"

echo "case: a family saved under the commit whose ci-caches.yaml restore takes a shorter prefix"
root=$(fixture cache-refill-prefix)
refill_workflow "$root"
replace "$root/.github/workflows/ci-caches.yaml" '          restore-keys: go-app-${{ runner.os }}-' '          restore-keys: go-app-'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the job, the family, its restore-keys and the one it may take" \
  "$(contains "$out" "job fill's actions/cache/restore of family go-app has restore-keys go-app-, but a family this workflow saves under .* takes exactly \`go-app-\\\${{ runner.os }}-\`")"

echo "case: a family saved under the commit whose ci-caches.yaml restore has no restore-keys"
root=$(fixture cache-refill-no-prefix)
refill_workflow "$root"
replace "$root/.github/workflows/ci-caches.yaml" $'          restore-keys: go-app-${{ runner.os }}-\n' ''
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the job, the family and the restore-keys it must take" \
  "$(contains "$out" "job fill's actions/cache/restore of family go-app has restore-keys (none), but a family this workflow saves under .* takes exactly \`go-app-\\\${{ runner.os }}-\`")"

# The entry under the restores' own key wins every restore as an exact match, so a family saved
# both under the commit and without it fills nobody with its commit entries.
echo "case: a family ci-caches.yaml saves both under the commit and without it"
root=$(fixture cache-refill-both)
refill_workflow "$root"
cat >> "$root/.github/workflows/ci-caches.yaml" <<'YAML'
      - uses: actions/cache/save@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0
        with:
          path: |
            ~/go/pkg/mod
            ~/.cache/go-build
          key: go-app-${{ runner.os }}
YAML
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the family, the file of each save and what the bare entry does" \
  "$(contains "$out" "family go-app is saved both under \`-\\\${{ github.sha }}\` (in .github/workflows/ci-caches.yaml) and without it (in .github/workflows/ci-caches.yaml): the entry under the restores' own key wins every restore")"

echo "case: a save of ci-caches.yaml under the key ci.yaml restores and another suffix"
root=$(fixture cache-refill-other-suffix)
refill_workflow "$root"
replace "$root/.github/workflows/ci-caches.yaml" 'key: go-app-${{ runner.os }}-${{ github.sha }}' 'key: go-app-${{ runner.os }}-${{ github.run_id }}'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the family and both keys" \
  "$(contains "$out" 'job fill saves family go-app under key .*github.run_id.*, but job app of .github/workflows/ci.yaml restores it under ')"
check "and says which keys a save may carry, and what another suffix does" \
  "$(contains "$out" "a save's key must be the restore's, or the restore's followed by .*; that restore takes it only by prefix, .* so under any other suffix each fill's entry piles up beside the last")"

# save_key <root> <key>: ci-caches.yaml's lookup fill saving under <key> instead of the key its
# lookup names.
save_key() {
  replace "$1/.github/workflows/ci-caches.yaml" \
    $'cache/save@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0\n        with:\n          path: |\n            ~/go/pkg/mod\n            ~/.cache/go-build\n          key: go-app-${{ runner.os }}' \
    $'cache/save@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0\n        with:\n          path: |\n            ~/go/pkg/mod\n            ~/.cache/go-build\n          key: '"$2"
}

# A save under the key its lookup computed lands where the lookup and every reader look: the
# rule reads that restore step's key text in its place.
echo "case: a lookup fill of ci-caches.yaml that saves under the key its lookup computed"
root=$(fixture cache-computed-key)
cache_workflow "$root"
save_key "$root" '${{ steps.go-app.outputs.cache-primary-key }}'
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "and the save does name the lookup's output" \
  "$(contains "$(<"$root/.github/workflows/ci-caches.yaml")" 'key: \${{ steps.go-app.outputs.cache-primary-key }}')"

echo "case: a save of ci-caches.yaml under the computed key of a step that is no restore of its job"
root=$(fixture cache-computed-key-unknown)
cache_workflow "$root"
save_key "$root" '${{ steps.go-other.outputs.cache-primary-key }}'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the job and the step id it cannot find" \
  "$(contains "$out" "job fill saves under .*, but no actions/cache/restore of that job has the id go-other")"

# A save evaluates its own hashFiles() after the build, which can change a file it hashes, so the
# entry can land under a key no lookup asks for.
echo "case: a save of ci-caches.yaml whose own key holds hashFiles()"
root=$(fixture cache-save-hashfiles)
cache_workflow "$root"
save_key "$root" "go-app-\${{ runner.os }}-\${{ hashFiles('mod/go.mod') }}"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the job, the key and what to save under instead" \
  "$(contains "$out" "job fill saves under .*hashFiles('mod/go.mod').*, which holds hashFiles(): the save evaluates it after the build.*save under the key the lookup computed")"

# A job of ci.yaml that calls a local workflow gives it its steps, cache steps among them. So the
# rule reads those jobs' restores as it reads ci.yaml's own, and names the file that holds them.
# Read over ci.yaml alone, the fill below would be a family nothing restores.
#
# suite_cache <root>: a second family, go-suite, that ci-caches.yaml's fill job saves and only
# the called workflow's `rows` job restores. Call it after cache_workflow and calls_workflow.
suite_cache() {
  cat >> "$1/.github/workflows/ci-caches.yaml" <<'YAML'
      - if: steps.go-app.outputs.cache-hit != 'true'
        uses: actions/cache/save@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0
        with:
          path: |
            ~/go/pkg/mod
            ~/.cache/go-build
          key: go-suite-${{ runner.os }}
YAML
  replace "$1/.github/workflows/suite.yaml" "      - name: Build the app" \
    $'      - id: go-suite-cache\n        uses: actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0\n        with:\n          path: |\n            ~/go/pkg/mod\n            ~/.cache/go-build\n          key: go-suite-${{ runner.os }}\n      - name: Build the app'
}

echo "case: a family only a called workflow's job restores"
root=$(fixture cache-called-workflow)
cache_workflow "$root"
calls_workflow "$root"
suite_cache "$root"
run_check "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: a called workflow's restore key that drifted from the save's"
root=$(fixture cache-called-workflow-drift)
cache_workflow "$root"
calls_workflow "$root"
suite_cache "$root"
replace "$root/.github/workflows/suite.yaml" 'key: go-suite-${{ runner.os }}' 'key: go-suite-${{ runner.os }}-v2'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the called workflow's job and both keys" \
  "$(contains "$out" 'job fill saves family go-suite under key .*, but job rows of .github/workflows/suite.yaml restores it under .*-v2')"


# A second call of setup-bazel asks for image's disk-cache key. Supplying <id> adds that save
# beside app's, so another job's input can never borrow app's passing cache pair.
second_action_call() {
  action_cache_fixture "$1"
  replace "$1/.github/workflows/ci.yaml" "      - name: Build" \
    $'      - uses: ./.github/actions/setup-bazel\n        with:\n          job: image\n      - name: Build'
  if [ -n "${2:-}" ]; then
    cat >> "$1/.github/workflows/ci-caches.yaml" <<YAML
      - uses: actions/cache/save@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0
        with:
          path: /tmp/legion-bazel/disk-cache
          key: bazel-disk-\${{ runner.os }}-\${{ runner.arch }}-[$2]-\${{ github.sha }}
YAML
  fi
}

# action_cache_fixture <root>: cache_workflow's fixture with a local composite action
# (.github/actions/setup-bazel) that restores one shared bazel-repository cache per OS and
# architecture (no job in the key) and a per-job bazel-disk cache (carrying inputs.job), beside
# ci-caches.yaml jobs that fill both.
action_cache_fixture() {
  cache_workflow "$1"
  mkdir -p "$1/.github/actions/setup-bazel"
  cat > "$1/.github/actions/setup-bazel/action.yml" <<'YAML'
name: Set up Bazel
description: Restores the shared repository cache and the job's disk cache.
inputs:
  job:
    required: false
    default: app
runs:
  using: composite
  steps:
    - uses: actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0
      with:
        path: /tmp/legion-bazel/repository-cache
        key: bazel-repository-${{ runner.os }}-${{ runner.arch }}-${{ github.sha }}
        restore-keys: bazel-repository-${{ runner.os }}-${{ runner.arch }}-
    - uses: actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0
      with:
        path: /tmp/legion-bazel/disk-cache
        key: bazel-disk-${{ runner.os }}-${{ runner.arch }}-[${{ inputs.job }}]-${{ github.sha }}
        restore-keys: bazel-disk-${{ runner.os }}-${{ runner.arch }}-[${{ inputs.job }}]-
YAML
  replace "$1/.github/workflows/ci.yaml" "      - name: Test the app" \
    $'      - uses: ./.github/actions/setup-bazel\n        with:\n          job: app\n      - name: Test the app'
  cat >> "$1/.github/workflows/ci-caches.yaml" <<'YAML'
  bazel-repository:
    runs-on: ubuntu-24.04
    steps:
      - uses: ./.github/actions/setup-bazel
        with:
          job: app
      - uses: actions/cache/save@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0
        with:
          path: /tmp/legion-bazel/repository-cache
          key: bazel-repository-${{ runner.os }}-${{ runner.arch }}-${{ github.sha }}
  bazel:
    runs-on: ubuntu-24.04
    steps:
      - uses: ./.github/actions/setup-bazel
        with:
          job: app
      - uses: actions/cache/save@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0
        with:
          path: /tmp/legion-bazel/disk-cache
          key: bazel-disk-${{ runner.os }}-${{ runner.arch }}-[app]-${{ github.sha }}
YAML
}

echo "case: a composite action restores one shared repository cache per platform and per-job disk caches"
root=$(fixture cache-action-shared-repo)
action_cache_fixture "$root"
run_check "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: a fill saving the shared repository cache under a per-job key drifts from setup-bazel"
root=$(fixture cache-action-shared-repo-key-drift)
action_cache_fixture "$root"
replace "$root/.github/workflows/ci-caches.yaml" \
  'key: bazel-repository-${{ runner.os }}-${{ runner.arch }}-${{ github.sha }}' \
  'key: bazel-repository-${{ runner.os }}-${{ runner.arch }}-[app]-${{ github.sha }}'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the fill job, the action and both keys" \
  "$(contains "$out" 'job bazel-repository saves family bazel-repository under key .*\[app\].*, but action .github/actions/setup-bazel/action.yml restores it under')"

echo "case: a fill saving a composite action's cache from another path drifts from the action"
root=$(fixture cache-action-shared-repo-path-drift)
action_cache_fixture "$root"
replace "$root/.github/workflows/ci-caches.yaml" \
  'path: /tmp/legion-bazel/repository-cache' \
  'path: /tmp/legion-bazel/other-repo-cache'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the fill job, the action and both paths" \
  "$(contains "$out" 'job bazel-repository saves family bazel-repository from .*other-repo-cache, but action .github/actions/setup-bazel/action.yml restores it into .*legion-bazel/repository-cache')"

echo "case: a fill of a family only an unused composite action restores is still unread"
root=$(fixture cache-action-unused)
action_cache_fixture "$root"
replace "$root/.github/workflows/ci.yaml" $'      - uses: ./.github/actions/setup-bazel\n        with:\n          job: app\n' ''
run_check "$root"
check "fails" "$(is "$status" 1)"
check "annotates the fill workflow and bazel-repository family" \
  "$(contains "$out" '^::error file=\.github/workflows/ci-caches\.yaml::.*bazel-repository')"

echo "case: a composite call's disk-cache key cannot be filled under another job's id"
root=$(fixture cache-action-job-drift)
action_cache_fixture "$root"
replace "$root/.github/workflows/ci-caches.yaml" '[app]-${{ github.sha }}' '[wrong]-${{ github.sha }}'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names both keys and the call" \
  "$(contains "$out" 'job bazel saves family bazel-disk under key `bazel-disk-.*-\[wrong]-.*`, but action .github/actions/setup-bazel/action.yml restores it under `bazel-disk-.*-\[app]-.*` where job app of .github/workflows/ci.yaml calls it')"

echo "case: a composite call's cache cannot be filled under another suffix"
root=$(fixture cache-action-job-suffix)
action_cache_fixture "$root"
replace "$root/.github/workflows/ci-caches.yaml" '[app]-${{ github.sha }}' '[app]-${{ github.run_id }}'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names both keys and the call" \
  "$(contains "$out" 'job bazel saves family bazel-disk under key `bazel-disk-.*-\[app]-${{ github.run_id }}`, but action .github/actions/setup-bazel/action.yml restores it under .* where job app of .github/workflows/ci.yaml calls it')"

echo "case: a family only a composite action restores, with no save left"
root=$(fixture cache-action-unsaved)
action_cache_fixture "$root"
replace "$root/.github/workflows/ci-caches.yaml" \
  $'      - uses: actions/cache/save@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0\n        with:\n          path: /tmp/legion-bazel/disk-cache\n          key: bazel-disk-${{ runner.os }}-${{ runner.arch }}-[app]-${{ github.sha }}' ''
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the call, the action and the family no save writes" \
  "$(contains "$out" 'job app, through action .github/actions/setup-bazel/action.yml, restores cache family bazel-disk, which no actions/cache/save of any workflow or local action of this repository writes')"

echo "case: two calls with different job inputs are each filled under their own id"
root=$(fixture cache-action-two-calls)
second_action_call "$root" image
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "names no problem of bazel-disk" "$(is "$(contains "$out" '::error.*bazel-disk')" false)"

echo "case: two calls with different job inputs, one with no save of its own"
root=$(fixture cache-action-two-calls-unsaved)
second_action_call "$root"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the unserved call and the keys that are saved" \
  "$(contains "$out" 'job image restores cache family bazel-disk through action .github/actions/setup-bazel/action.yml under `bazel-disk-.*-\[image]-.*`, but no save of a fill workflow is under that key or that key followed by `-${{ github.sha }}`: they save the family only under .* (job bazel of .github/workflows/ci-caches.yaml)')"
check "and is that one problem" "$(contains "$out" '^1 problem(s) across ')"

echo "case: two calls with different job inputs, one saved under another id"
root=$(fixture cache-action-two-calls-drift)
second_action_call "$root" wrong
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the stray save, the unserved call and both keys" \
  "$(contains "$out" 'job bazel saves family bazel-disk under key `bazel-disk-.*-\[wrong]-.*`, but action .github/actions/setup-bazel/action.yml restores it under `bazel-disk-.*-\[image]-.*` where job image of .github/workflows/ci.yaml calls it')"
check "and is that one problem" "$(contains "$out" '^1 problem(s) across ')"

echo "case: a call that omits its job input is filled under the input's default"
root=$(fixture cache-action-default)
action_cache_fixture "$root"
replace "$root/.github/workflows/ci.yaml" $'      - uses: ./.github/actions/setup-bazel\n        with:\n          job: app\n' $'      - uses: ./.github/actions/setup-bazel\n'
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "names no problem of bazel-disk" "$(is "$(contains "$out" '::error.*bazel-disk')" false)"

echo "case: a call whose default names a job no save names is refused"
root=$(fixture cache-action-default-drift)
action_cache_fixture "$root"
replace "$root/.github/actions/setup-bazel/action.yml" '    default: app' '    default: other'
replace "$root/.github/workflows/ci.yaml" $'      - uses: ./.github/actions/setup-bazel\n        with:\n          job: app\n' $'      - uses: ./.github/actions/setup-bazel\n'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the call and the key its default gives it" \
  "$(contains "$out" 'job app restores cache family bazel-disk through action .github/actions/setup-bazel/action.yml under `bazel-disk-.*-\[other]-.*`, but no save of a fill workflow is under that key')"

echo "case: a call that omits an input its key reads, with no default, is refused"
root=$(fixture cache-action-unresolved)
action_cache_fixture "$root"
replace "$root/.github/actions/setup-bazel/action.yml" $'    required: false\n    default: app' '    required: true'
replace "$root/.github/workflows/ci.yaml" $'      - uses: ./.github/actions/setup-bazel\n        with:\n          job: app\n' $'      - uses: ./.github/actions/setup-bazel\n'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the call and the unresolved input" \
  "$(contains "$out" 'job app restores cache family bazel-disk through action .github/actions/setup-bazel/action.yml under key `bazel-disk-.*-\[${{ inputs.job }}]-.*` into /tmp/legion-bazel/disk-cache, a key or a path that still reads an input of the action')"

echo "case: a restore key reads the input's name in any case"
root=$(fixture cache-action-input-case)
action_cache_fixture "$root"
replace "$root/.github/actions/setup-bazel/action.yml" 'key: bazel-disk-${{ runner.os }}-${{ runner.arch }}-[${{ inputs.job }}]' 'key: bazel-disk-${{ runner.os }}-${{ runner.arch }}-[${{ inputs.JOB }}]'
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "names no problem of bazel-disk" "$(is "$(contains "$out" '::error.*bazel-disk')" false)"

# shard_matrix_job <root>: the fixture's app job made the router's planned shard job, a matrix of
# changes' shard entries started by its own gate, `needs.changes.outputs.shard_planned == 'true'`,
# beside app's schedule and re-run terms, as ci.yaml's shard job is: rule 16 refuses a matrix of
# changes' entries whose if: holds no gate of its own. changes publishes shard and shard_planned,
# and the verdict needs shard in app's place.
shard_matrix_job() {
  local workflow="$1/.github/workflows/ci.yaml"
  replace "$workflow" "      app: \${{ steps.select.outputs.app }}" \
    $'      app: ${{ steps.select.outputs.app }}\n      shard: ${{ steps.select.outputs.shard }}\n      shard_planned: ${{ steps.select.outputs.shard_planned }}'
  replace "$workflow" $'  app:\n    needs: changes\n    if: github.event_name != \'schedule\' && ' \
    $'  shard:\n    needs: changes\n    strategy:\n      matrix:\n        entry: ${{ fromJSON(needs.changes.outputs.shard) }}\n    if: needs.changes.outputs.shard_planned == \'true\' && github.event_name != \'schedule\' && '
  replace "$workflow" "    needs: [changes, app, image, lint]" "    needs: [changes, shard, image, lint]"
}

echo "case: a composite input unused by cache steps does not resolve a runtime matrix"
root=$(fixture cache-action-unused-runtime-matrix)
action_cache_fixture "$root"
shard_matrix_job "$root"
replace "$root/.github/workflows/ci.yaml" '          job: app' '          job: shard-${{ matrix.entry.entry }}'
replace "$root/.github/actions/setup-bazel/action.yml" \
  $'key: bazel-disk-${{ runner.os }}-${{ runner.arch }}-[${{ inputs.job }}]-${{ github.sha }}\n        restore-keys: bazel-disk-${{ runner.os }}-${{ runner.arch }}-[${{ inputs.job }}]-' \
  $'key: bazel-disk-${{ runner.os }}-${{ runner.arch }}-[app]-${{ github.sha }}\n        restore-keys: bazel-disk-${{ runner.os }}-${{ runner.arch }}-[app]-'
run_check "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: a composite input read by a cache step still refuses an unmodelled runtime matrix"
replace "$root/.github/actions/setup-bazel/action.yml" \
  'key: bazel-disk-${{ runner.os }}-${{ runner.arch }}-[app]-${{ github.sha }}' \
  'key: bazel-disk-${{ runner.os }}-${{ runner.arch }}-[${{ inputs.job }}]-${{ github.sha }}'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "refuses the cache-relevant runtime matrix" \
  "$(contains "$out" '^::error file=bazel/cache-fill\.sh::')"

echo "case: a runtime-matrix job's restore and its save under the computed key keep the matrix as text"
# No fill workflow saves the family, so no check compares its key with a fill's save, and the save
# writes the key the restore computed: the matrix needs no value, as for the fuzz corpus
# ci-job-formal-models.yaml restores and saves for each model.
root=$(fixture cache-self-saved-runtime-matrix)
cache_workflow "$root"
shard_matrix_job "$root"
replace "$root/.github/workflows/ci.yaml" '      - name: Test the app' \
  $'      - id: corpus\n        uses: actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0\n        with:\n          path: ~/.cache/app-corpus\n          key: app-corpus-${{ matrix.entry.entry }}-${{ runner.os }}:${{ github.run_id }}\n          restore-keys: \'app-corpus-${{ matrix.entry.entry }}-${{ runner.os }}:\'\n      - name: Test the app'
replace "$root/.github/workflows/ci.yaml" $'        working-directory: mod\n      - name: Report ci-ok' \
  $'        working-directory: mod\n      - uses: actions/cache/save@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0\n        with:\n          path: ~/.cache/app-corpus\n          key: ${{ steps.corpus.outputs.cache-primary-key }}\n      - name: Report ci-ok'
run_check "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: that job's save under the computed key of a step that is no restore of it"
replace "$root/.github/workflows/ci.yaml" 'key: ${{ steps.corpus.outputs.cache-primary-key }}' \
  'key: ${{ steps.other.outputs.cache-primary-key }}'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the restore whose family no save it can read writes" \
  "$(contains "$out" 'job shard restores cache family app-corpus, which no actions/cache/save this check can read writes')"

echo "case: that job's runtime-matrix family may match a shared fill and still refuses the matrix"
replace "$root/.github/workflows/ci.yaml" 'key: ${{ steps.other.outputs.cache-primary-key }}' \
  'key: ${{ steps.corpus.outputs.cache-primary-key }}'
replace "$root/.github/workflows/ci.yaml" 'key: app-corpus-' 'key: go-'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "refuses the runtime matrix the fill's key comparison needs" \
  "$(contains "$out" '^::error file=bazel/cache-fill\.sh::')"

# dynamic_action_fill <root>: the real cache-fill platform producer expands the fill's matrix from
# the configurations and the changes job's runner, ubuntu-24.04 (X64). The calls of app and of the
# fill's bazel-repository job, both on X64 runners, ask for the X64 key, and image's for ARM64.
dynamic_action_fill() {
  second_action_call "$1"
  mkdir -p "$1/bazel" "$1/.github/ci"
  ln -s "$script_dir/../../bazel/cache-fill.sh" "$1/bazel/cache-fill.sh"
  echo '{"configurations":[{"architecture":"x86-64"},{"architecture":"arm64"}]}' > "$1/.github/ci/configurations.json"
  replace "$1/.github/workflows/ci.yaml" '          job: app' '          job: X64'
  replace "$1/.github/workflows/ci.yaml" '          job: image' '          job: ARM64'
  replace "$1/.github/workflows/ci-caches.yaml" \
    $'  bazel-repository:\n    runs-on: ubuntu-24.04\n    steps:\n      - uses: ./.github/actions/setup-bazel\n        with:\n          job: app' \
    $'  bazel-repository:\n    runs-on: ubuntu-24.04\n    steps:\n      - uses: ./.github/actions/setup-bazel\n        with:\n          job: X64'
  replace "$1/.github/workflows/ci-caches.yaml" \
    $'  bazel:\n    runs-on: ubuntu-24.04\n    steps:\n      - uses: ./.github/actions/setup-bazel\n        with:\n          job: app' \
    $'  bazel:\n    needs: bazel-platforms\n    strategy:\n      matrix:\n        include: ${{ fromJSON(needs.bazel-platforms.outputs.matrix) }}\n    runs-on: ubuntu-24.04\n    steps:\n      - uses: ./.github/actions/setup-bazel\n        with:\n          job: ${{ matrix.arch }}'
  replace "$1/.github/workflows/ci-caches.yaml" \
    '[app]-${{ github.sha }}' '[${{ matrix.arch }}]-${{ github.sha }}'
  cat >> "$1/.github/workflows/ci-caches.yaml" <<'YAML'
  bazel-platforms:
    runs-on: ubuntu-24.04
    outputs:
      matrix: ${{ steps.platforms.outputs.matrix }}
    steps:
      - id: platforms
        run: |
          echo "matrix=$(bazel/cache-fill.sh platforms)" >> "$GITHUB_OUTPUT"
YAML
}

echo "case: the dynamic fill resolves each matrix input through the existing platform producer"
root=$(fixture cache-action-dynamic-matrix)
dynamic_action_fill "$root"
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "names no cache-key problem" "$(is "$(contains "$out" '::error.*bazel-disk')" false)"

echo "case: a job absent from the producer's matrix has no matching fill"
root=$(fixture cache-action-dynamic-missing)
dynamic_action_fill "$root"
replace "$root/.github/ci/configurations.json" ',{"architecture":"arm64"}' ''
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the unserved job's own key" \
  "$(contains "$out" 'job image restores cache family bazel-disk.*\[ARM64].*but no save of a fill workflow')"

echo "case: a failed platform producer is a refused cache-matrix read, never an empty passing matrix"
root=$(fixture cache-action-dynamic-refused)
dynamic_action_fill "$root"
rm "$root/.github/ci/configurations.json"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the existing producer and its failed read" \
  "$(contains "$out" 'file=bazel/cache-fill\.sh::cannot read repository input: platforms: .*configurations.json cannot be read')"

echo "case: native matrix axes, excludes and includes keep each input's own key"
root=$(fixture cache-action-native-matrix)
dynamic_action_fill "$root"
replace "$root/.github/workflows/ci-caches.yaml" \
  '        include: ${{ fromJSON(needs.bazel-platforms.outputs.matrix) }}' \
  $'        arch: [X64, ARM64]\n        exclude: [{arch: ARM64}]\n        include: [{arch: ARM64}]'
run_check "$root"
check "the included job has its own fill" "$(is "$status" 0)"
replace "$root/.github/workflows/ci-caches.yaml" '        include: [{arch: ARM64}]' ''
run_check "$root"
check "an excluded job with no include is unserved" "$(is "$status" 1)"
check "names image, not app" "$(contains "$out" 'job image restores cache family bazel-disk.*but no save')"

echo "case: cache matrices use the shared finite-matrix reader"
matching_rows=$(PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" <<'PY'
import json
import sys

sys.path.insert(0, sys.argv[1])
from ci_workflow_rules import cache_matrix_rows

matrices = {
    "exclude-case": {"os": ["Ubuntu"], "exclude": [{"os": "ubuntu"}]},
    "include-case": {"os": ["Ubuntu"], "include": [{"os": "ubuntu", "extra": "added"}]},
    "exclude-missing": {"os": ["ubuntu"], "exclude": [{"missing": None}]},
    "exclude-all": {"os": ["ubuntu"], "exclude": [{"os": "ubuntu"}]},
    "include-only": {"include": [{"os": "ubuntu"}, {"os": "windows"}]},
    "empty-include": {"include": []},
    "ordinary": {
        "os": ["ubuntu", "windows"],
        "version": [1, 2],
        "exclude": [{"os": "windows", "version": 1}],
        "include": [
            {"os": "ubuntu", "extra": "first"},
            {"os": "ubuntu", "extra": "last"},
            {"os": "windows", "version": 1, "extra": "restored"},
            {"os": "macos", "version": 3},
        ],
    },
}
print(json.dumps({name: cache_matrix_rows({}, {"strategy": {"matrix": matrix}}, {})
                  for name, matrix in matrices.items()}, separators=(",", ":")))
PY
)
check "exclusions compare strings without regard to case" \
  "$(jq -r '.["exclude-case"] == []' <<<"$matching_rows")"
check "includes preserve an original value's spelling while adding fields" \
  "$(jq -r '.["include-case"] == [{"os":"Ubuntu","extra":"added"}]' <<<"$matching_rows")"
check "a missing property does not match an exclusion's null" \
  "$(jq -r '.["exclude-missing"] == [{"os":"ubuntu"}]' <<<"$matching_rows")"
check "an exact exclusion can remove every row" \
  "$(jq -r '.["exclude-all"] == []' <<<"$matching_rows")"
check "an include-only matrix keeps every included row" \
  "$(jq -r '.["include-only"] == [{"os":"ubuntu"},{"os":"windows"}]' <<<"$matching_rows")"
check "an explicitly empty include runs nothing" \
  "$(jq -r '.["empty-include"] == []' <<<"$matching_rows")"
check "products, partial matches, added-value updates and re-inclusion keep every concrete result" \
  "$(jq -r '.ordinary == [
    {"os":"ubuntu","version":1,"extra":"last"},
    {"os":"ubuntu","version":2,"extra":"last"},
    {"os":"windows","version":2},
    {"os":"windows","version":1,"extra":"restored"},
    {"os":"macos","version":3}
  ]' <<<"$matching_rows")"

# suite_bazel_cache <root>: the called workflow's rows job restores its own disk cache, and
# the fill saves that key beside app's. Each composite call must be served on its own.
suite_bazel_cache() {
  replace "$1/.github/workflows/suite.yaml" "      - name: Build the app" \
    $'      - uses: ./.github/actions/setup-bazel\n        with:\n          job: suite\n      - name: Build the app'
  cat >> "$1/.github/workflows/ci-caches.yaml" <<'YAML'
      - uses: actions/cache/save@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0
        with:
          path: /tmp/legion-bazel/disk-cache
          key: bazel-disk-${{ runner.os }}-${{ runner.arch }}-[suite]-${{ github.sha }}
YAML
}

echo "case: a reusable workflow passes its caller's scalar input into the action's cache key"
root=$(fixture cache-action-workflow-input)
action_cache_fixture "$root"
calls_workflow "$root"
suite_bazel_cache "$root"
replace "$root/.github/workflows/suite.yaml" "      ci-ok-changes:" \
  $'      cache-job:\n        type: string\n        required: true\n      ci-ok-changes:'
replace "$root/.github/workflows/ci.yaml" '      ci-ok-changes: ${{ toJSON(needs.changes) }}' \
  $'      cache-job: suite\n      ci-ok-changes: ${{ toJSON(needs.changes) }}'
replace "$root/.github/workflows/suite.yaml" '          job: suite' '          job: ${{ inputs.cache-job }}'
run_check "$root"
check "the caller's own key is served" "$(is "$status" 0)"
replace "$root/.github/workflows/ci.yaml" '      cache-job: suite' '      cache-job: other'
run_check "$root"
check "another caller input cannot use that save" "$(is "$status" 1)"
check "names the called job and its own input's key" \
  "$(contains "$out" 'job rows of .github/workflows/suite.yaml calls it')"

# Add the two independent guards setup-bazel uses to the existing action fixture.
action_cache_switches() {
  replace "$1/.github/actions/setup-bazel/action.yml" $'inputs:\n' \
    $'inputs:\n  restore-cache:\n    default: "true"\n  restore-disk-cache:\n    default: "true"\n'
  for cache in repository disk; do
    condition="inputs.restore-cache != 'false'"
    if [ "$cache" = disk ]; then condition+=" && inputs.restore-disk-cache != 'false'"; fi
    replace "$1/.github/actions/setup-bazel/action.yml" \
      $'    - uses: actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0\n      with:\n        path: /tmp/legion-bazel/'"$cache-cache" \
      "    - if: $condition"$'\n      uses: actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0\n      with:\n        path: /tmp/legion-bazel/'"$cache-cache"
  done
}

for flag in restore-cache restore-disk-cache; do
  echo "case: a call with $flag false owes no disk-cache key"
  root=$(fixture "cache-action-disabled-$flag")
  second_action_call "$root"
  action_cache_switches "$root"
  replace "$root/.github/workflows/ci.yaml" '          job: image' \
    '          job: not-saved'$'\n'"          $flag: false"
  run_check "$root"
  check "the disabled disk restore asks for no missing job's cache" "$(is "$status" 0)"
done

# container_bazel_job <root>: after action_cache_fixture and calls_workflow, the called workflow's
# rows job runs in a container: and sets Bazel up there, as dispatch-browser.yaml's shard and
# alone jobs do, while ci-caches.yaml's fills run on the bare runner.
container_bazel_job() {
  container_job "$1"
  suite_bazel_cache "$1"
}

# container_job <root>: after calls_workflow, the called workflow's rows job runs in a container:.
container_job() {
  replace "$1/.github/workflows/suite.yaml" $'  rows:\n    runs-on: ubuntu-24.04' \
    $'  rows:\n    runs-on: ubuntu-24.04\n    container:\n      image: ghcr.io/example/ci:1\n      options: --user 1001'
}

# bazel_cache_root <root> <dir>: setup-bazel's restores and ci-caches.yaml's saves of both Bazel
# caches under <dir> in place of /tmp/legion-bazel, the two still naming the same paths.
bazel_cache_root() {
  local cache file old new text
  for cache in repository disk; do
    old="path: /tmp/legion-bazel/$cache-cache"
    new="path: $2/bazel-$cache-cache"
    for file in "$1/.github/actions/setup-bazel/action.yml" "$1/.github/workflows/ci-caches.yaml"; do
      text=$(<"$file")
      if [[ $text != *"$old"* ]]; then
        echo "  FAIL: $file has no '$old' to replace" >&2
        return 1
      fi
      printf '%s\n' "${text//"$old"/"$new"}" > "$file"
    done
  done
}

echo "case: a container: job restores setup-bazel's caches from a fixed path outside the work directory"
root=$(fixture cache-action-container-fixed-path)
action_cache_fixture "$root"
calls_workflow "$root"
container_bazel_job "$root"
run_check "$root"
check "exits 0" "$(is "$status" 0)"

# The three roots a runner gives a container job's steps as other directories than a bare job's.
for named in 'runner-temp|${{ runner.temp }}|\${{ runner.temp }}' \
  'workspace|${{ github.workspace }}|\${{ github.workspace }}' 'home|~|~'; do
  IFS='|' read -r name dir pattern <<<"$named"
  echo "case: a container: job restores setup-bazel's caches under $dir from a bare fill's save"
  root=$(fixture "cache-action-container-$name")
  action_cache_fixture "$root"
  calls_workflow "$root"
  container_bazel_job "$root"
  bazel_cache_root "$root" "$dir"
  run_check "$root"
  check "fails" "$(is "$status" 1)"
  check "names the fill job, the action in the container job and the repository cache's path" \
    "$(contains "$out" "job bazel-repository saves family bazel-repository on the runner, and action .github/actions/setup-bazel/action.yml in job rows of .github/workflows/suite.yaml, which runs in a container:, restores it, naming $pattern/bazel-repository-cache:")"
  check "names the disk cache's path too" \
    "$(contains "$out" "job bazel saves family bazel-disk on the runner, .* naming $pattern/bazel-disk-cache:")"
done

echo "case: a bare job restores setup-bazel's caches under runner.temp from a bare fill's save"
root=$(fixture cache-action-bare-runner-temp)
action_cache_fixture "$root"
calls_workflow "$root"
suite_bazel_cache "$root"
bazel_cache_root "$root" '${{ runner.temp }}'
run_check "$root"
check "exits 0: the runner gives both jobs the same path" "$(is "$status" 0)"

echo "case: a container: job's own restore under ~ of a family a bare fill saves"
root=$(fixture cache-called-workflow-container-home)
cache_workflow "$root"
calls_workflow "$root"
suite_cache "$root"
container_job "$root"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the fill job, the container job and both paths" \
  "$(contains "$out" 'job fill saves family go-suite on the runner, and job rows of .github/workflows/suite.yaml, which runs in a container:, restores it, naming ~/go/pkg/mod, ~/.cache/go-build:')"

echo "case: a container: job's restore under ~ of a family a container fill saves"
root=$(fixture cache-called-workflow-container-both)
cache_workflow "$root"
calls_workflow "$root"
suite_cache "$root"
container_job "$root"
replace "$root/.github/workflows/ci-caches.yaml" $'  fill:\n    runs-on: ubuntu-24.04' \
  $'  fill:\n    runs-on: ubuntu-24.04\n    container:\n      image: ghcr.io/example/ci:1\n      options: --user 1001'
run_check "$root"
check "exits 0: the save and the restore see one home" "$(is "$status" 0)"

echo "case: the merge-group trigger belongs to ci.yaml alone"
# ci-ok-report.sh POSTs the failing ci-ok of a merge-group run the reporting job's own result
# decides, and a POSTed check run joins the Actions App's first check suite at that commit
# rather than the posting run's, so the queue reads that POST only while ci.yaml is the one
# workflow a merge group starts.
root=$(fixture merge-group-only)
replace "$root/.github/workflows/ci.yaml" "on: [pull_request]" $'on:\n  pull_request:\n  merge_group:'
run_check "$root"
check "passes with ci.yaml itself on merge_group" "$(is "$status" 0)"
cat > "$root/.github/workflows/scan.yaml" <<'YAML'
name: Scan
on:
  pull_request:
  merge_group:
jobs:
  scan:
    runs-on: ubuntu-24.04
    steps:
      - run: echo scan
YAML
run_check "$root"
check "fails once a second workflow runs on it" "$(is "$status" 1)"
check "naming the file it found and the one workflow that may" \
  "$(contains "$out" "::error file=.github/workflows/scan.yaml::.github/workflows/scan.yaml runs on merge_group, which only .github/workflows/ci.yaml may")"
check "the early POST a second suite breaks" \
  "$(contains "$out" "a POSTed check run joins the Actions App.s first check suite at that commit rather than the posting run.s")"
check "and the measurement behind it" \
  "$(contains "$out" 'measured on pull request #2847, which the queue refused to enqueue')"
mv "$root/.github/workflows/scan.yaml" "$root/.github/workflows/scan.yml"
run_check "$root"
check "and reads the .yml spelling GitHub reads too" \
  "$(contains "$out" "::error file=.github/workflows/scan.yml::")"

echo "case: ci-results.yaml and its caller hold rule 19, letter by letter, and each program check names a job of it"
# The passing ci-results.yaml runs on workflow_call, with the input depth alone, and on the
# schedule; it has both reporting jobs, go-checks (at the depth ci alone, on ubuntu-24.04) and
# formal-models (on ubuntu-24.04-arm, with its corpus-save after upload, at the depth deep alone),
# each uploading its report as the artifact named for it, and a spec file with one program check
# naming go-checks. The passing ci-results-push.yaml runs on a push, and its one job calls main's
# copy of ci-results.yaml with contents: read and nothing more. Neither file holds a stored
# secret, an ID token or a join of the tailnet. A stand-in for the results action, which saves no
# cache, is there for the step of rule (q) that uses it. Each refusal below starts from a fresh
# copy of both files, makes one change in one of them, and asserts the check fails naming the
# rule's letter, the file and the job or step. go-checks' tests step runs the go -C "$dir" test
# -json line and formal-models' the "$RUNNER_TEMP/models" run line, the two lines of
# ci_workflow_rules.py's REPORT_FORMS, each word for word, so rule 19 (j), which holds each job
# that reports to a line of that list as rule 18 holds a job that runs the results action, passes
# over both.
root=$(fixture ci-results)
results="$root/.github/workflows/ci-results.yaml"
caller="$root/.github/workflows/ci-results-push.yaml"
refused_at="::error file=.github/workflows/ci-results.yaml::.github/workflows/ci-results.yaml"
caller_refused_at="::error file=.github/workflows/ci-results-push.yaml::.github/workflows/ci-results-push.yaml"
mkdir -p "$root/.github/actions/dispatch-results" "$root/.dispatch/spec"
cat > "$root/.github/actions/dispatch-results/action.yml" <<'YAML'
name: Dispatch results
description: A stand-in for the results action, which saves no cache.
runs:
  using: composite
  steps:
    - shell: bash
      run: echo report
YAML
cat > "$root/.dispatch/spec/probe.yaml" <<'YAML'
id: probe
type: check
procedure: program
test:
  job: go-checks
  runner: go
  selector: example.com/m/lib TestData
YAML
cat > "$results" <<'YAML'
name: CI results
on:
  workflow_call:
    inputs:
      depth:
        description: ci on a push, deep on the schedule
        type: string
        default: ci
  schedule:
    - cron: '23 3 * * *'
permissions:
  contents: read
jobs:
  go-checks:
    if: (inputs.depth || 'deep') == 'ci'
    runs-on: ubuntu-24.04
    permissions:
      contents: read
    steps:
      - id: checks
        run: echo count=1 >> "$GITHUB_OUTPUT"
      - id: tests
        if: ${{ steps.checks.outputs.count != '0' }}
        run: go -C "$dir" test -json -count=1 -run "^($names)\$" . | tee -a "$RUNNER_TEMP/spec-report/report.jsonl" | jq -rj 'select(.Action=="output") | .Output' || status=1
      - id: upload
        if: ${{ always() && steps.checks.outcome == 'success' && steps.checks.outputs.count != '0' }}
        uses: actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a # v7.0.1
        with:
          name: spec-report--go-checks--${{ github.run_attempt }}
          path: ${{ runner.temp }}/spec-report/report.jsonl
          retention-days: 7
  formal-models:
    runs-on: ubuntu-24.04-arm
    permissions:
      contents: read
    steps:
      - id: checks
        run: echo count=1 >> "$GITHUB_OUTPUT"
      - id: tests
        if: ${{ steps.checks.outputs.count != '0' }}
        run: |
          "$RUNNER_TEMP/models" run --depth "$MODELS_DEPTH" --enforce-limit --report "$RUNNER_TEMP/spec-report/report.jsonl" --summary "$GITHUB_STEP_SUMMARY" -- "${models[@]}" || status=$?
      - id: upload
        if: ${{ always() && steps.checks.outcome == 'success' && steps.checks.outputs.count != '0' }}
        uses: actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a # v7.0.1
        with:
          name: spec-report--formal-models--${{ github.run_attempt }}
          path: ${{ runner.temp }}/spec-report/report.jsonl
          retention-days: 7
      - id: corpus-save
        if: ${{ !cancelled() && (inputs.depth || 'deep') == 'deep' }}
        uses: actions/cache/save@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0
        with:
          path: corpus
          key: models-fuzz-corpus-${{ github.run_id }}
YAML
results_passing=$(<"$results")
cat > "$caller" <<'YAML'
name: CI results on a push
on:
  push:
    branches-ignore: [main, 'gh-readonly-queue/**', 'dependabot/**']
permissions:
  contents: read
jobs:
  ci-results:
    permissions:
      contents: read
    uses: cybermonklabs/legion/.github/workflows/ci-results.yaml@main
YAML
caller_passing=$(<"$caller")
call_uses="    uses: cybermonklabs/legion/.github/workflows/ci-results.yaml@main"
run_check "$root"
check "passes with both reporting jobs, called on a push and run on the schedule" "$(is "$status" 0)"

# results_step <id> [job]: the lines of one step of the passing file, of job go-checks unless
# another is named, as the file spells them, with no newline after the last.
results_step() {
  awk -v job="  ${2:-go-checks}:" -v id="      - id: $1" '
    $0 == job { in_job = 1; next }
    in_job && /^  [^ ]/ { in_job = 0 }
    in_job && $0 == id { on = 1; print; next }
    on && (/^      - / || /^  [^ ]/) { exit }
    on { print }' <<<"$results_passing"
}
# refused_in <file> <description> <regex> <old> <new> [<old> <new>]...: both passing files, with
# each literal replacement made in turn in <file> (`replace` makes the first), checked: the check
# fails, and its output matches <regex>, which names the rule's letter, the file and the place.
refused_in() {
  local file=$1 description=$2 expected=$3
  shift 3
  printf '%s\n' "$results_passing" > "$results"
  printf '%s\n' "$caller_passing" > "$caller"
  while [ $# -gt 0 ]; do
    replace "$file" "$1" "$2"
    shift 2
  done
  run_check "$root"
  check "fails with $description" "$(is "$status" 1)"
  check "  naming the letter, the file and the place" "$(contains "$out" "$expected")"
}
# results_refused and caller_refused <description> <regex> <old> <new>...: refused_in, with the
# replacements made in ci-results.yaml and in ci-results-push.yaml.
results_refused() { refused_in "$results" "$@"; }
caller_refused() { refused_in "$caller" "$@"; }

# One of the two files without the other, each way round, and neither: the tree passes again.
printf '%s\n' "$results_passing" > "$results"
rm "$caller"
run_check "$root"
check "fails with ci-results.yaml and no ci-results-push.yaml" "$(is "$status" 1)"
check "  naming the letter and the file that is missing" \
  "$(contains "$out" "::error file=.github/workflows/ci-results.yaml::.github/workflows/ci-results-push.yaml is missing, while .github/workflows/ci-results.yaml is there: rule 19 (p)")"
printf '%s\n' "$caller_passing" > "$caller"
rm "$results"
run_check "$root"
check "fails with ci-results-push.yaml and no ci-results.yaml" "$(is "$status" 1)"
check "  naming the letter and the file that is missing" \
  "$(contains "$out" "::error file=.github/workflows/ci-results-push.yaml::.github/workflows/ci-results.yaml is missing, while .github/workflows/ci-results-push.yaml is there: rule 19 (p)")"
rm "$caller"
run_check "$root"
check "passes with neither file" "$(is "$status" 0)"

# (a) Each trigger of ci-results.yaml but workflow_call and schedule, push among them, and a
# schedule and a workflow_dispatch in the caller, which runs on a push alone. The merge-group rule
# refuses merge_group too, and the case asserts (a)'s own message for it.
for trigger in push pull_request pull_request_target workflow_run workflow_dispatch merge_group; do
  results_refused "a $trigger trigger" "$refused_at runs on $trigger: rule 19 (a) of check-workflow-files.sh refuses it" \
    $'\non:\n' $'\non:\n  '"$trigger"$':\n'
done
for trigger in schedule workflow_dispatch; do
  caller_refused "a $trigger trigger in the caller" \
    "$caller_refused_at runs on $trigger: rule 19 (a) of check-workflow-files.sh refuses it" \
    $'\non:\n' $'\non:\n  '"$trigger"$':\n'
done
# (c) A save in go-checks in each form cache_save reads: actions/cache/save, actions/cache, a
# setup-go whose cache input is not false, a local action one of whose steps saves one, and a local
# action the rule cannot read; a setup-go with `cache: false`, which saves none and passes; each
# part of formal-models' corpus-save the rule holds; and an `if:` of corpus-save on
# github.event_name in place of the depth.
results_refused "a cache save in go-checks" "$refused_at job go-checks step save saves a cache (actions/cache/save): rule 19 (c)" \
  "$(results_step checks)" \
  $'      - id: save\n        uses: actions/cache/save@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0\n        with:\n          path: ~/go/pkg/mod\n          key: go-envoy-test-x\n'"$(results_step checks)"
results_refused "an actions/cache step in go-checks" \
  "$refused_at job go-checks step cache saves a cache (actions/cache, whose post step saves): rule 19 (c)" \
  "$(results_step checks)" \
  $'      - id: cache\n        uses: actions/cache@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0\n        with:\n          path: ~/go/pkg/mod\n          key: go-envoy-test-x\n'"$(results_step checks)"
results_setup_go=$'      - id: setup-go\n        uses: actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e # v7.0.0\n        with:\n          go-version-file: mod/go.mod'
results_refused "a setup-go in go-checks with no cache input" \
  "$refused_at job go-checks step setup-go saves a cache (actions/setup-go, whose cache input is not false): rule 19 (c)" \
  "$(results_step checks)" "$results_setup_go"$'\n'"$(results_step checks)"
printf '%s\n' "$results_passing" > "$results"
printf '%s\n' "$caller_passing" > "$caller"
replace "$results" "$(results_step checks)" "$results_setup_go"$'\n          cache: false\n'"$(results_step checks)"
run_check "$root"
check "passes with a setup-go in go-checks whose cache is false" "$(is "$status" 0)"
mkdir -p "$root/.github/actions/saver"
cat > "$root/.github/actions/saver/action.yml" <<'YAML'
name: Saver
description: A local action one of whose steps saves a cache.
runs:
  using: composite
  steps:
    - name: Save the Go modules
      uses: actions/cache/save@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0
      with:
        path: ~/go/pkg/mod
        key: go-envoy-test-x
YAML
results_refused "a local action in go-checks whose step saves a cache" \
  "$refused_at job go-checks step saver saves a cache (./.github/actions/saver, whose step Save the Go modules saves one: actions/cache/save): rule 19 (c)" \
  "$(results_step checks)" $'      - id: saver\n        uses: ./.github/actions/saver\n'"$(results_step checks)"
rm -r "$root/.github/actions/saver"
results_refused "a local action in go-checks the rule cannot read" \
  "$refused_at job go-checks step saver saves a cache (./.github/actions/saver, which this rule cannot read, so it may save one): rule 19 (c)" \
  "$(results_step checks)" $'      - id: saver\n        uses: ./.github/actions/saver\n'"$(results_step checks)"
results_refused "a corpus-save that also saves at the depth ci" \
  "$refused_at job formal-models step corpus-save saves a cache (actions/cache/save), and its if: is not .*: rule 19 (c)" \
  "        if: \${{ !cancelled() && (inputs.depth || 'deep') == 'deep' }}" "        if: \${{ !cancelled() }}"
results_refused "a corpus-save with an if: on github.event_name" \
  "$refused_at job formal-models step corpus-save saves a cache (actions/cache/save), and its if: is not \`[$]{{ !cancelled() && (inputs.depth || 'deep') == 'deep' }}\`: rule 19 (c)" \
  "        if: \${{ !cancelled() && (inputs.depth || 'deep') == 'deep' }}" \
  "        if: \${{ !cancelled() && github.event_name == 'schedule' }}"
results_refused "a corpus-save not pinned by a commit SHA" \
  "$refused_at job formal-models step corpus-save saves a cache (actions/cache/save), and its uses: is not actions/cache/save pinned by a full commit SHA: rule 19 (c)" \
  "actions/cache/save@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0" "actions/cache/save@v6.1.0"
results_refused "a corpus-save under another family's key" \
  "$refused_at job formal-models step corpus-save saves a cache (actions/cache/save), and its key does not start with models-fuzz-corpus-: rule 19 (c)" \
  "key: models-fuzz-corpus-" "key: go-envoy-test-"
results_refused "a corpus-save before step upload" \
  "$refused_at job formal-models step corpus-save saves a cache (actions/cache/save), and it does not stand after step upload: rule 19 (c)" \
  "$(results_step upload formal-models)"$'\n'"$(results_step corpus-save formal-models)" \
  "$(results_step corpus-save formal-models)"$'\n'"$(results_step upload formal-models)"
# (d) In either file.
results_refused "a vars expression" "$refused_at job go-checks step checks's env.LEVEL reads the vars context in \`vars.LEVEL\`: rule 19 (d)" \
  "$(results_step checks)" "$(results_step checks)"$'\n        env:\n          LEVEL: ${{ vars.LEVEL }}'
caller_refused "a vars expression in the caller" \
  "$caller_refused_at's env.LEVEL reads the vars context in \`vars.LEVEL\`: rule 19 (d)" \
  $'\njobs:\n' $'\nenv:\n  LEVEL: ${{ vars.LEVEL }}\njobs:\n'
# (i) go-checks on ubuntu-latest, and formal-models on ubuntu-24.04, the runner of every other job.
results_refused "a job on ubuntu-latest" "$refused_at job go-checks runs on \"ubuntu-latest\", where job go-checks runs on ubuntu-24.04: rule 19 (i)" \
  "    runs-on: ubuntu-24.04" "    runs-on: ubuntu-latest"
results_refused "formal-models on ubuntu-24.04" \
  "$refused_at job formal-models runs on \"ubuntu-24.04\", where job formal-models runs on ubuntu-24.04-arm: rule 19 (i)" \
  "    runs-on: ubuntu-24.04-arm" "    runs-on: ubuntu-24.04"
# (j) The order the rule holds, the if: of a step from tests on, step upload's action and inputs,
# and the report lines: a -v in go-checks' tests line, a job none of whose lines is listed, and a
# formal-models tests line with the `--` before the model ids left out, which no go test is.
results_refused "a step between tests and upload" \
  "$refused_at job go-checks runs checks, tests, extra, upload, where steps checks, tests, upload run in that order with no other step between them: rule 19 (j)" \
  "$(results_step upload)" $'      - id: extra\n        run: echo extra\n'"$(results_step upload)"
results_refused "upload before tests" \
  "$refused_at job go-checks runs checks, upload, tests, where steps checks, tests, upload run in that order" \
  "$(results_step tests)"$'\n'"$(results_step upload)" "$(results_step upload)"$'\n'"$(results_step tests)"
results_refused "step upload that runs whatever the checks step did" \
  "$refused_at job go-checks step upload has \`if: [$]{{ always() }}\`, where it has \`if: [$]{{ always() && steps.checks.outcome == 'success' && steps.checks.outputs.count != '0' }}\`: rule 19 (j)" \
  "        if: \${{ always() && steps.checks.outcome == 'success' && steps.checks.outputs.count != '0' }}" "        if: \${{ always() }}"
# And a step missing, and a step from tests on with no if:.
results_refused "a reporting job without step checks" \
  "$refused_at job go-checks has no step checks: rule 19 (j)" \
  "$(results_step checks)"$'\n' ""
results_refused "step tests with no if:" \
  "$refused_at job go-checks step tests has no if:, where it has \`if: [$]{{ steps.checks.outputs.count != '0' }}\`: rule 19 (j)" \
  $'\n        if: ${{ steps.checks.outputs.count != \'0\' }}' ""
upload_name="spec-report--go-checks--[$]{{ github.run_attempt }}"
upload_with="{\"name\": \"$upload_name\", \"path\": \"[$]{{ runner.temp }}/spec-report/report.jsonl\", \"retention-days\": 7}"
results_refused "an upload with another name" \
  "$refused_at job go-checks step upload has \`with: {\"name\": \"spec-report\", \"path\": \"[$]{{ runner.temp }}/spec-report/report.jsonl\", \"retention-days\": 7}\`, where it has exactly \`with: $upload_with\`: rule 19 (j)" \
  "name: spec-report--go-checks--\${{ github.run_attempt }}" "name: spec-report"
results_refused "an upload under the old name, with no attempt" \
  "$refused_at job go-checks step upload has \`with: {\"name\": \"spec-report--go-checks\", \"path\": \"[$]{{ runner.temp }}/spec-report/report.jsonl\", \"retention-days\": 7}\`, where it has exactly \`with: $upload_with\`: rule 19 (j)" \
  "name: spec-report--go-checks--\${{ github.run_attempt }}" "name: spec-report--go-checks"
results_refused "an upload named with another expression in place of the attempt" \
  "$refused_at job go-checks step upload has \`with: {\"name\": \"spec-report--go-checks--[$]{{ github.run_id }}\", \"path\": \"[$]{{ runner.temp }}/spec-report/report.jsonl\", \"retention-days\": 7}\`, where it has exactly \`with: $upload_with\`: rule 19 (j)" \
  "name: spec-report--go-checks--\${{ github.run_attempt }}" "name: spec-report--go-checks--\${{ github.run_id }}"
results_refused "an upload with another path" \
  "$refused_at job go-checks step upload has \`with: {\"name\": \"$upload_name\", \"path\": \"[$]{{ runner.temp }}/report.jsonl\", \"retention-days\": 7}\`, where it has exactly \`with: $upload_with\`: rule 19 (j)" \
  "path: \${{ runner.temp }}/spec-report/report.jsonl" "path: \${{ runner.temp }}/report.jsonl"
results_refused "an upload with another retention" \
  "$refused_at job go-checks step upload has \`with: {\"name\": \"$upload_name\", \"path\": \"[$]{{ runner.temp }}/spec-report/report.jsonl\", \"retention-days\": 1}\`, where it has exactly \`with: $upload_with\`: rule 19 (j)" \
  "retention-days: 7" "retention-days: 1"
results_refused "an upload not pinned by a commit SHA" \
  "$refused_at job go-checks step upload has \`uses: actions/upload-artifact@v7\`, where it uses actions/upload-artifact pinned by a full commit SHA: rule 19 (j)" \
  "actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a # v7.0.1" "actions/upload-artifact@v7"
results_refused "a -v in go-checks' tests line" \
  "$refused_at job go-checks step tests runs \`go -C \"[$]dir\" test -json -count=1 -v -run .*\`, which is not a line of ci_workflow_rules.py's REPORT_FORMS: .*: rule 19 (j)" \
  'go -C "$dir" test -json -count=1 -run' 'go -C "$dir" test -json -count=1 -v -run'
results_refused "a reporting job that runs no listed go test line" \
  "$refused_at job go-checks runs no line of ci_workflow_rules.py's REPORT_FORMS: .*: rule 19 (j)" \
  "$(results_step tests)" $'      - id: tests\n        if: ${{ steps.checks.outputs.count != \'0\' }}\n        run: go run ./tools/make-report'
results_refused "a formal-models tests line with no -- before the model ids" \
  "$refused_at job formal-models runs no line of ci_workflow_rules.py's REPORT_FORMS: .*: rule 19 (j)" \
  '--summary "$GITHUB_STEP_SUMMARY" -- "${models[@]}"' '--summary "$GITHUB_STEP_SUMMARY" "${models[@]}"'
# (k) The call's keys, a secret it declares among them, its one input and that input's keys, the
# one schedule entry, and the caller's push, with its one key and its list.
results_refused "a workflow_call with a key beside inputs" \
  "$refused_at's on.workflow_call holds \[\"inputs\", \"outputs\"\], where it holds exactly the one key inputs: rule 19 (k)" \
  $'        default: ci\n' $'        default: ci\n    outputs:\n      count:\n        value: one\n'
results_refused "a workflow_call that declares a secret" \
  "$refused_at's on.workflow_call holds \[\"inputs\", \"secrets\"\], where it holds exactly the one key inputs: rule 19 (k)" \
  $'        default: ci\n' $'        default: ci\n    secrets:\n      CONFIG:\n        required: true\n'
results_refused "a second input" \
  "$refused_at's on.workflow_call.inputs holds \[\"depth\", \"level\"\], where it holds the one input depth: rule 19 (k)" \
  $'        default: ci\n' $'        default: ci\n      level:\n        type: string\n'
results_refused "a depth whose default is deep" \
  "$refused_at's on.workflow_call.inputs.depth is {\"description\": \"ci on a push, deep on the schedule\", \"type\": \"string\", \"default\": \"deep\"}, where it is exactly {\"type\": \"string\", \"default\": \"ci\"}, with a description or none: rule 19 (k)" \
  "        default: ci" "        default: deep"
results_refused "a second schedule" \
  "$refused_at's on.schedule is \[{\"cron\": \"23 3 \* \* \*\"}, {\"cron\": \"0 12 \* \* \*\"}\], where it is exactly .*: rule 19 (k)" \
  "    - cron: '23 3 * * *'" $'    - cron: \'23 3 * * *\'\n    - cron: \'0 12 * * *\''
results_refused "a schedule entry with a key beside cron" \
  "$refused_at's on.schedule is \[{\"cron\": \"23 3 \* \* \*\", \"timezone\": \"UTC\"}\], where it is exactly .*: rule 19 (k)" \
  "    - cron: '23 3 * * *'" $'    - cron: \'23 3 * * *\'\n      timezone: UTC'
caller_refused "a branches-ignore without main" \
  "$caller_refused_at's on.push.branches-ignore is \[\"gh-readonly-queue/\*\*\", \"dependabot/\*\*\"\], where it is exactly .*: rule 19 (k)" \
  "branches-ignore: [main, " "branches-ignore: ["
caller_refused "a branches key beside branches-ignore" \
  "$caller_refused_at's on.push holds \[\"branches\", \"branches-ignore\"\], where it holds the one key branches-ignore: rule 19 (k)" \
  "    branches-ignore:" $'    branches: [\'**\']\n    branches-ignore:'
caller_refused "a tags key" \
  "$caller_refused_at's on.push holds \[\"tags\", \"branches-ignore\"\], where it holds the one key branches-ignore: rule 19 (k)" \
  "    branches-ignore:" $'    tags: [\'v*\']\n    branches-ignore:'
# And each trigger missing: the call, the schedule, and the caller's push.
results_refused "no workflow_call" "$refused_at's on has no workflow_call: rule 19 (k)" \
  $'  workflow_call:\n    inputs:\n      depth:\n        description: ci on a push, deep on the schedule\n        type: string\n        default: ci\n' ""
results_refused "no schedule" "$refused_at's on has no schedule: rule 19 (k)" \
  $'  schedule:\n    - cron: \'23 3 * * *\'\n' ""
caller_refused "a caller with no push" "$caller_refused_at's on has no push: rule 19 (k)" \
  $'  push:\n    branches-ignore: [main, \'gh-readonly-queue/**\', \'dependabot/**\']\n' ""
# (l)
results_refused "a reporting job with a name" "$refused_at job go-checks has \`name: Go checks\`: rule 19 (l)" \
  $'  go-checks:\n' $'  go-checks:\n    name: Go checks\n'
# (n) With no if:, with one that runs it on the schedule too, and with an if: on github.event_name
# in place of the depth.
results_refused "go-checks with no if:" \
  "$refused_at job go-checks has no if:, where it has \`if: (inputs.depth || 'deep') == 'ci'\`: rule 19 (n)" \
  $'    if: (inputs.depth || \'deep\') == \'ci\'\n' ""
results_refused "go-checks on the schedule too" \
  "$refused_at job go-checks has \`if: always()\`, where it has \`if: (inputs.depth || 'deep') == 'ci'\`: rule 19 (n)" \
  "    if: (inputs.depth || 'deep') == 'ci'" "    if: always()"
results_refused "go-checks with an if: on github.event_name" \
  "$refused_at job go-checks has \`if: github.event_name == 'push'\`, where it has \`if: (inputs.depth || 'deep') == 'ci'\`: rule 19 (n)" \
  "    if: (inputs.depth || 'deep') == 'ci'" "    if: github.event_name == 'push'"
# (p) A call of the local path, or of main's file at another ref, the secrets inherited or passed
# by name, a with: that sets the depth, the permissions with another scope, a second job, and a
# third workflow that calls ci-results.yaml at main, inheriting the secrets.
caller_refused "a call of the local path" \
  "$caller_refused_at job ci-results has \`uses: ./.github/workflows/ci-results.yaml\`, where it has exactly \`uses: cybermonklabs/legion/.github/workflows/ci-results.yaml@main\`: rule 19 (p)" \
  "uses: cybermonklabs/legion/.github/workflows/ci-results.yaml@main" "uses: ./.github/workflows/ci-results.yaml"
for ref in feature v1; do
  caller_refused "a call at @$ref" \
    "$caller_refused_at job ci-results has \`uses: cybermonklabs/legion/.github/workflows/ci-results.yaml@$ref\`, where it has exactly \`uses: cybermonklabs/legion/.github/workflows/ci-results.yaml@main\`: rule 19 (p)" \
    "ci-results.yaml@main" "ci-results.yaml@$ref"
done
caller_refused "secrets: inherit in the caller" \
  "$caller_refused_at job ci-results has the key secrets, where its keys are exactly permissions and uses: rule 19 (p)" \
  "$call_uses" "$call_uses"$'\n    secrets: inherit'
caller_refused "a secrets: mapping in the caller" \
  "$caller_refused_at job ci-results has the key secrets, where its keys are exactly permissions and uses: rule 19 (p)" \
  "$call_uses" "$call_uses"$'\n    secrets:\n      CONFIG: ${{ secrets.CONFIG }}'
caller_refused "a call with the depth deep" \
  "$caller_refused_at job ci-results has the key with, where its keys are exactly permissions and uses: rule 19 (p)" \
  "$call_uses" "$call_uses"$'\n    with:\n      depth: deep'
caller_refused "a call that grants another scope" \
  "$caller_refused_at job ci-results has \`permissions: {\"contents\": \"read\", \"actions\": \"read\"}\`, where it has exactly \`permissions: {\"contents\": \"read\"}\`: rule 19 (p)" \
  $'      contents: read\n    uses:' $'      contents: read\n      actions: read\n    uses:'
caller_refused "a second job in the caller" \
  "$caller_refused_at holds 2 jobs (ci-results, other), where it holds exactly one, the call: rule 19 (p)" \
  "$call_uses" "$call_uses"$'\n  other:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: echo other'
cat > "$root/.github/workflows/other-call.yaml" <<'YAML'
name: Another call
on: [workflow_dispatch]
jobs:
  results:
    uses: cybermonklabs/legion/.github/workflows/ci-results.yaml@main
    secrets: inherit
YAML
results_refused "a third workflow that calls ci-results.yaml at main, inheriting the secrets" \
  "::error file=.github/workflows/other-call.yaml::.github/workflows/other-call.yaml job results calls \`cybermonklabs/legion/.github/workflows/ci-results.yaml@main\`, where no workflow but .github/workflows/ci-results-push.yaml calls .github/workflows/ci-results.yaml: rule 19 (p)"
rm "$root/.github/workflows/other-call.yaml"
# And a caller with no job.
caller_refused "a caller with no job" \
  "$caller_refused_at holds 0 jobs, where it holds exactly one, the call: rule 19 (p)" \
  $'jobs:\n  ci-results:\n    permissions:\n      contents: read\n'"$call_uses" "jobs: {}"
# (q) In either file: a read of the secrets context, in a step's env and in the caller's, and in
# another spelling in a step's name; `id-token: write` in a job and in the file's permissions of
# each file, and write-all in a job; and a step of the Tailscale action and of the results action.
results_refused "a secrets. expression in ci-results.yaml" \
  "$refused_at job go-checks step tests's env.CONFIG reads the secrets context in \`secrets.CONFIG\`: rule 19 (q)" \
  '        run: go -C "$dir" test' $'        env:\n          CONFIG: ${{ secrets.CONFIG }}\n        run: go -C "$dir" test'
caller_refused "a secrets. expression in the caller" \
  "$caller_refused_at's env.CONFIG reads the secrets context in \`secrets.CONFIG\`: rule 19 (q)" \
  $'\njobs:\n' $'\nenv:\n  CONFIG: ${{ secrets.CONFIG }}\njobs:\n'
results_refused "the secrets context in another spelling, in a step's name" \
  "$refused_at job go-checks step checks's name reads the secrets context in \`toJSON(SECRETS)\`: rule 19 (q)" \
  $'      - id: checks\n' $'      - id: checks\n        name: Checks ${{ toJSON(SECRETS) }}\n'
results_refused "id-token: write in a job of ci-results.yaml" \
  "$refused_at job go-checks's permissions grant \`id-token: write\`: rule 19 (q)" \
  $'      contents: read\n' $'      contents: read\n      id-token: write\n'
results_refused "id-token: write in ci-results.yaml's permissions" \
  "$refused_at's permissions grant \`id-token: write\`: rule 19 (q)" \
  $'permissions:\n  contents: read\n' $'permissions:\n  contents: read\n  id-token: write\n'
caller_refused "id-token: write in the caller's job" \
  "$caller_refused_at job ci-results's permissions grant \`id-token: write\`: rule 19 (q)" \
  $'      contents: read\n    uses:' $'      contents: read\n      id-token: write\n    uses:'
caller_refused "id-token: write in the caller's permissions" \
  "$caller_refused_at's permissions grant \`id-token: write\`: rule 19 (q)" \
  $'permissions:\n  contents: read\n' $'permissions:\n  contents: read\n  id-token: write\n'
results_refused "write-all in a job of ci-results.yaml" \
  "$refused_at job go-checks's permissions are \`write-all\`, which grants \`id-token: write\`: rule 19 (q)" \
  $'    permissions:\n      contents: read\n' $'    permissions: write-all\n'
results_refused "a tailscale/github-action step" \
  "$refused_at job go-checks step tailnet uses \`tailscale/github-action@99a8333667fff04fdd6cffb46dfd409f8329a7bf\`, which joins the tailnet: rule 19 (q)" \
  "$(results_step upload)" "$(results_step upload)"$'\n      - id: tailnet\n        uses: tailscale/github-action@99a8333667fff04fdd6cffb46dfd409f8329a7bf # v4.3.0'
results_refused "a ./.github/actions/dispatch-results step" \
  "$refused_at job go-checks step report uses \`./.github/actions/dispatch-results\`, the results action, which writes results to Dispatch through the secrets broker: rule 19 (q)" \
  "$(results_step upload)" "$(results_step upload)"$'\n      - id: report\n        uses: ./.github/actions/dispatch-results'
# (m) A check naming formal-models passes while that job reports, and is refused, naming both jobs
# that do, once the job is renamed; a spec file that is no YAML is refused by name; and a tree with
# no spec directory has no check to hold.
cat >> "$root/.dispatch/spec/probe.yaml" <<'YAML'
---
id: models-probe
type: check
procedure: program
test:
  job: formal-models
  runner: go
  selector: example.com/m/lib TestData
YAML
printf '%s\n' "$results_passing" > "$results"
printf '%s\n' "$caller_passing" > "$caller"
run_check "$root"
check "passes with a check naming formal-models" "$(is "$status" 0)"
results_refused "the models job renamed away from the check's job" \
  "::error file=.dispatch/spec/probe.yaml::.dispatch/spec/probe.yaml: check models-probe names job formal-models, which no job of .github/workflows/ci-results.yaml that uploads its report (actions/upload-artifact) is (its jobs: go-checks, models): rule 19 (m)" \
  $'  formal-models:\n' $'  models:\n'
# And no job that uploads its report, so each check is refused naming none.
results_refused "no job that uploads its report" \
  "::error file=.dispatch/spec/probe.yaml::.dispatch/spec/probe.yaml: check probe names job go-checks, which no job of .github/workflows/ci-results.yaml that uploads its report (actions/upload-artifact) is (its jobs: none): rule 19 (m)" \
  "        uses: actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a # v7.0.1" "        uses: actions/github-script@v8" \
  "        uses: actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a # v7.0.1" "        uses: actions/github-script@v8"
printf 'id: broken\ntest: [\n' > "$root/.dispatch/spec/broken.yaml"
results_refused "a spec file that is no YAML" \
  "::error file=.dispatch/spec/broken.yaml::.dispatch/spec/broken.yaml: cannot be read as YAML (.*: rule 19 (m)"
rm -r "$root/.dispatch"
run_check "$root"
check "passes with no .dispatch/spec" "$(is "$status" 0)"

echo "case: a job that runs the results action runs go test only as a line of the report rule's list"
# go test -json runs the test binary with -test.v=test2json, whose frame lines carry a mark, and a
# -v replaces it, so a test could print a line that reads as its own pass. So a job that runs the
# results action runs go test only as a line of ci_workflow_rules.py's REPORT_FORMS, whole and word
# for word. A job that does not run the action is not read, whatever it runs.
root=$(fixture report-forms)
cat > "$root/.github/workflows/results.yaml" <<'YAML'
name: Results
on: push
jobs:
  go-checks:
    runs-on: ubuntu-24.04
    steps:
      - name: Run the tests the checks name
        run: |
          set -o pipefail
          # A comment that says go test -v is no command.
          status=0
          for dir in mod; do
            names=TestA
            go -C "$dir" test -json -count=1 -run "^($names)\$" . | tee -a "$RUNNER_TEMP/spec-report/report.jsonl" | jq -rj 'select(.Action=="output") | .Output' || status=1
          done
          exit "$status"
      - uses: ./.github/actions/dispatch-results
        with:
          report: ${{ runner.temp }}/spec-report/report.jsonl
          project: ACME
  no-report:
    runs-on: ubuntu-24.04
    steps:
      - run: go test -json -v ./mod/... | xargs echo
YAML
command='go -C "$dir" test -json -count=1 -run "^($names)\$" .'
tail=' | tee -a "$RUNNER_TEMP/spec-report/report.jsonl" | jq -rj '"'"'select(.Action=="output") | .Output'"'"' || status=1'
list="may run go test with: \`$command$tail\`"
run_check "$root"
check "passes with the listed line, a comment, and a job that does not run the action and passes -v" \
  "$(is "$status" 0)"
check "and says what it read" \
  "$(contains "$out" '; ./.github/actions/dispatch-results: run by 1 job(s), which run 1 listed go test line(s); ')"
check "and reads nothing of the job that does not run the action" "$(is "$(has "$out" "job no-report")" false)"
# The listed line changed: a -v before the package or after it, a -test.v after -args, and a go
# test that is not on the list. Each is refused, naming the line and the list.
for row in 'go -C "$dir" test -json -count=1 -v -run "^($names)\$" .' \
  'go -C "$dir" test -json -count=1 -run "^($names)\$" . -v' \
  'go -C "$dir" test -json -count=1 -run "^($names)\$" . -args -test.v=true' \
  'go test -json -count=1 ./mod/...'; do
  replace "$root/.github/workflows/results.yaml" "$command$tail" "$row$tail"
  run_check "$root"
  check "fails with $row" "$(is "$status" 1)"
  check "naming the line and the list" \
    "$(has "$out" "::error file=.github/workflows/results.yaml::.github/workflows/results.yaml job go-checks step \"Run the tests the checks name\" runs \`$row$tail\`, which is not on the list of lines a job that runs ./.github/actions/dispatch-results $list")"
  replace "$root/.github/workflows/results.yaml" "$row$tail" "$command$tail"
done
# A second go test beside the listed line is refused too: the job runs go test only as a line of
# the list.
replace "$root/.github/workflows/results.yaml" "          exit \"\$status\"" \
  $'          exit "$status"\n      - run: go test -json -v ./mod/... > /dev/null'
run_check "$root"
check "fails with a go test beside the listed line" \
  "$(has "$out" "step \"go test -json -v ./mod/... > /dev/null\" runs \`go test -json -v ./mod/... > /dev/null\`, which is not on the list")"
replace "$root/.github/workflows/results.yaml" $'\n      - run: go test -json -v ./mod/... > /dev/null' ""
# A job whose report another command makes runs no line of the list.
replace "$root/.github/workflows/results.yaml" "$command$tail" "go run ./tools/make-report"
run_check "$root"
check "fails when no line of the job is on the list" "$(is "$status" 1)"
check "naming the job and the list" \
  "$(has "$out" "::error file=.github/workflows/results.yaml::.github/workflows/results.yaml job go-checks runs ./.github/actions/dispatch-results, and no run: step of it runs a line of the list a job that runs it $list")"

# ---------------------------------------------------------------------------------------------------
# The planned gate (Decision 39, dispatch://INFRA-7843/comment/06785a70-8741-4c25-a402-97d6a61b45fb,
# as Decision 41 amends it): changes publishes <job>_planned for each of shard, browser, lint,
# browser-report and priority-conflicts, and each of those five jobs reads its own output, exactly as
# `needs.changes.outputs.<job id with _ for ->_planned == 'true'`, as a positive top-level && conjunct
# of its if:. Rule 16 and ci-ok-classes.jq accept that one form there, with the five jobs in a class
# of their own, and refuse it inside ||, under a negation, in any other form or on any other job, and
# a gate that reads another job's output. Each negative control runs the same fixture under a copy
# of ci-ok-classes.jq (classes_copy): the program the tree holds, with its output changed after it
# has run, so the copy is that program whatever its own text becomes.
rerun_term="(github.event_name != 'merge_group' || github.run_attempt == '1')"
draft_term='!github.event.pull_request.draft'

# planned_job <root> <job> <needs> <if> [<matrix output>]: appends a job ci-ok judges with those
# needs: and if:, its entries changes' <matrix output> when given, ending with the ci-ok report.
planned_job() {
  local matrix=""
  if [ -n "${5:-}" ]; then
    matrix=$'\n    strategy:\n      fail-fast: false\n      matrix:\n        entry: ${{ fromJSON(needs.changes.outputs.'"$5"') }}'
  fi
  cat >> "$1/.github/workflows/ci.yaml" <<YAML
  $2:
    needs: $3
    if: $4
    runs-on: ubuntu-24.04$matrix
    steps:
      - name: Run what the plan gives this job
        run: echo $2
      - name: Report ci-ok when this job decides a merge-group run
        if: always()
        uses: ./.github/actions/ci-ok-report
        with:
          changes: \${{ toJSON(needs.changes) }}
          job-status: \${{ job.status }}
YAML
}

# add_outputs <root> <output...>: changes publishing each <output> it does not publish already, each
# from its select step.
add_outputs() {
  python3 - "$1/.github/workflows/ci.yaml" "${@:2}" <<'PY'
import sys

path, *names = sys.argv[1:]
lines = open(path, encoding="utf-8").read().split("\n")
at = next(i for i in range(lines.index("  changes:") + 1, len(lines)) if lines[i] == "    outputs:") + 1
end = at
while end < len(lines) and lines[end].startswith("      "):
    end += 1
held = {line.strip().split(":", 1)[0] for line in lines[at:end]}
lines[end:end] = [f"      {name}: ${{{{ steps.select.outputs.{name} }}}}" for name in names if name not in held]
open(path, "w", encoding="utf-8").write("\n".join(lines))
PY
}

# verdict_needs <root> <job...>: the verdict job, ci-ok, needing each <job> it does not need already.
verdict_needs() {
  python3 - "$1/.github/workflows/ci.yaml" "${@:2}" <<'PY'
import sys

path, *jobs = sys.argv[1:]
lines = open(path, encoding="utf-8").read().split("\n")
at = next(i for i in range(lines.index("  ci-ok:") + 1, len(lines)) if lines[i].startswith("    needs: ["))
needed = [job.strip() for job in lines[at].split("[", 1)[1].rstrip("]").split(",")]
lines[at] = f"    needs: [{', '.join(needed + [job for job in jobs if job not in needed])}]"
open(path, "w", encoding="utf-8").write("\n".join(lines))
PY
}

# planned_fixture <name>: the router fixture with the five jobs a plan starts, each gated on its own
# output: shard and browser, matrices of changes' outputs, appended; lint, the fixture's own, made a
# matrix; browser-report and priority-conflicts, appended; and the verdict needing each. changes
# publishes the matrices and the six _planned outputs, and image_planned. Echoes the root.
planned_fixture() {
  local root output
  root=$(fixture "$1")
  add_outputs "$root" shard browser lint shard_planned browser_planned lint_planned browser_report_planned \
    priority_conflicts_planned pr_title_planned image_planned
  job_if "$root" lint "\${{ needs.changes.outputs.lint_planned == 'true' && $rerun_term }}"
  replace "$root/.github/workflows/ci.yaml" $'  lint:\n    needs: changes\n' \
    $'  lint:\n    needs: changes\n    strategy:\n      fail-fast: false\n      matrix:\n        entry: ${{ fromJSON(needs.changes.outputs.lint) }}\n'
  verdict_needs "$root" shard browser browser-report priority-conflicts
  for output in shard browser; do
    planned_job "$root" "$output" changes \
      "\${{ $draft_term && needs.changes.outputs.${output}_planned == 'true' && $rerun_term }}" "$output"
  done
  planned_job "$root" browser-report "[changes, shard, browser]" \
    "\${{ !cancelled() && needs.changes.outputs.browser_report_planned == 'true' && $draft_term && $rerun_term }}"
  planned_job "$root" priority-conflicts changes \
    "\${{ !cancelled() && needs.changes.outputs.priority_conflicts_planned == 'true' && $draft_term && $rerun_term }}"
  echo "$root"
}

# classes_copy <root> <jq filter>: the fixture's ci-ok-classes.jq made the real program followed by
# <filter>, which reads the program's output, with the workflow as $doc.
classes_copy() {
  local program="$1/.github/scripts/ci-ok-classes.jq"
  rm "$program"
  {
    printf 'def real_classes:\n'
    cat "$script_dir/ci-ok-classes.jq"
    printf '\n;\n. as $doc | real_classes | %s\n' "$2"
  } > "$program"
}
# A copy that accepts a _planned output wherever it stands and whichever job's it is: each job
# whose only tested outputs are _planned ones leaves unclassified for always_run.
accepts_gate='reduce ((.unclassified // {}) | to_entries[] | select(.value | all(test("_planned$")))) as $e
  (.; del(.unclassified[$e.key]) | .always_run += [$e.key])'
# A copy that refuses the planned gate: each job but the exempt ones whose if: tests a _planned
# output is taken out of every class and made unclassified, with those outputs.
refuses_gate='(($doc.env.CI_OK_EXEMPT // "[]") | fromjson) as $exempt
  | reduce (($doc.jobs // {}) | to_entries[] | select(.key as $job | $exempt | index($job) | not)
      | {job: .key, outputs: ([(.value.if // "") | tostring
          | match("needs\\.changes\\.outputs\\.([A-Za-z0-9_-]+_planned)"; "g") | .captures[0].string] | unique)}
      | select(.outputs | length > 0)) as $gated
    (.; with_entries(if (.value | type) == "array" then .value |= map(select(. != $gated.job))
                     elif (.value | type) == "object" then .value |= del(.[$gated.job]) else . end)
        | .unclassified[$gated.job] = $gated.outputs)'

# classes_of <root>: ci-ok-classes.jq's output over the fixture's ci.yaml, as ci_ok_classes.py, rule
# 16's reader, runs it.
classes_of() {
  (cd "$1" && PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$script_dir" python3 -c '
import json
from pathlib import Path

import ci_ok_classes
import yaml

document = yaml.safe_load(open(".github/workflows/ci.yaml", encoding="utf-8"))
print(json.dumps(ci_ok_classes.classes(document, Path(".github/scripts/ci-ok-classes.jq"))))
')
}
# class_of <classes> <job>: each class of that output that holds <job>, one a line.
class_of() {
  jq -r --arg job "$2" 'to_entries[] | select(((.value | type) == "array" and (.value | index($job) != null))
    or ((.value | type) == "object" and (.value | has($job)))) | .key' <<<"$1"
}

gated_jobs=(shard browser lint browser-report priority-conflicts)

echo "case: rule 16 accepts each of the five jobs' own planned gate, a positive top-level && conjunct of its if:"
# Negative control: the same fixture under a copy of ci-ok-classes.jq that refuses the gate fails.
root=$(planned_fixture planned-gates)
run_check "$root"
check "exits 0" "$(is "$status" 0)"
for job in "${gated_jobs[@]}"; do
  check "  and refuses nothing of $job's if:" "$(is "$(has "$out" "job $job's if:")" false)"
done
root=$(planned_fixture planned-gates-refused)
classes_copy "$root" "$refuses_gate"
run_check "$root"
check "negative control: under a copy of ci-ok-classes.jq that refuses the planned gate, it fails" \
  "$(is "$status" 1)"

echo "case: ci-ok-classes.jq puts the five gated jobs in a class of their own"
# Each of the five is in one class, neither always_run nor unclassified, which holds neither app nor
# image, whose if:s test no output of changes: ci-ok counts it only when its gate is true. Negative
# control: the copy that refuses the gate, which leaves each unclassified.
got=$(classes_of "$work/planned-gates")
app_classes=$(class_of "$got" app)
image_classes=$(class_of "$got" image)
for job in "${gated_jobs[@]}"; do
  classes=$(class_of "$got" "$job")
  check "$job is in a class of its own (it is in: $(tr '\n' ' ' <<<"$classes"))" \
    "$([ -n "$classes" ] && [ "$(wc -l <<<"$classes")" -eq 1 ] && [ "$classes" != always_run ] \
      && [ "$classes" != unclassified ] && [ "$app_classes" != "$classes" ] \
      && [ "$image_classes" != "$classes" ] && echo true || echo false)"
done
got=$(classes_of "$work/planned-gates-refused")
for job in "${gated_jobs[@]}"; do
  check "negative control: the copy that refuses the gate leaves $job unclassified" \
    "$(is "$(class_of "$got" "$job")" unclassified)"
done

echo "case: rule 16 and ci-ok-classes.jq refuse the planned gate in any other place"
# Each form starts its job while its own gate is false, or reads another job's gate: inside a ||, at
# the top and nested; under a negation; another comparison, the bare output and a function of it;
# the form on a job none of the five is; and a gate that reads another job's output. Each is
# refused, naming the job and the output, and ci-ok-classes.jq leaves the job unclassified. The
# forms stand on jobs that run no matrix (priority-conflicts, browser-report, image), so rule 16's
# reading of the if: is the one rule that refuses them; the next case holds a matrix job. Negative
# control: the same fixture under a copy of ci-ok-classes.jq that accepts a _planned output wherever
# it stands and whichever job's it is, which passes each.
pc_planned="needs.changes.outputs.priority_conflicts_planned"
gate_forms=(
  "the gate at the top of a ||@@priority-conflicts@@priority_conflicts_planned@@\${{ $pc_planned == 'true' || github.event_name == 'schedule' && $rerun_term }}"
  "the gate inside a ||@@priority-conflicts@@priority_conflicts_planned@@\${{ !cancelled() && ($pc_planned == 'true' || github.event_name == 'schedule') && $draft_term && $rerun_term }}"
  "the gate under a negation@@priority-conflicts@@priority_conflicts_planned@@\${{ !cancelled() && !($pc_planned == 'true') && $draft_term && $rerun_term }}"
  "another comparison of the output@@priority-conflicts@@priority_conflicts_planned@@\${{ !cancelled() && $pc_planned != 'false' && $draft_term && $rerun_term }}"
  "the bare output@@priority-conflicts@@priority_conflicts_planned@@\${{ !cancelled() && $pc_planned && $draft_term && $rerun_term }}"
  "a function of the output@@priority-conflicts@@priority_conflicts_planned@@\${{ !cancelled() && contains($pc_planned, 'true') && $draft_term && $rerun_term }}"
  "the form on image, none of the five@@image@@image_planned@@\${{ needs.changes.outputs.image_planned == 'true' && github.event_name == 'pull_request' && $rerun_term }}"
  "priority-conflicts' gate reading browser-report's output@@priority-conflicts@@browser_report_planned@@\${{ !cancelled() && needs.changes.outputs.browser_report_planned == 'true' && $draft_term && $rerun_term }}"
  "browser-report's gate reading priority-conflicts' output@@browser-report@@priority_conflicts_planned@@\${{ !cancelled() && $pc_planned == 'true' && $draft_term && $rerun_term }}"
)
n=0
for form in "${gate_forms[@]}"; do
  n=$((n + 1))
  label=${form%%@@*} rest=${form#*@@}
  job=${rest%%@@*} rest=${rest#*@@}
  output=${rest%%@@*} given=${rest#*@@}
  root=$(planned_fixture "planned-form-$n")
  job_if "$root" "$job" "$given"
  run_check "$root"
  check "$label: fails, naming job $job and $output" \
    "$([ "$status" -eq 1 ] && [ "$(has "$out" "job $job's if:")" = true ] && [ "$(has "$out" "$output")" = true ] \
      && echo true || echo false)"
  check "  and ci-ok-classes.jq leaves $job unclassified" "$(is "$(class_of "$(classes_of "$root")" "$job")" unclassified)"
  classes_copy "$root" "$accepts_gate"
  run_check "$root"
  check "  negative control: under a copy of ci-ok-classes.jq that accepts it, it passes" "$(is "$status" 0)"
done

echo "case: a matrix job whose gate is false does not expand"
# shard's entries are changes' shard output, [] on a run whose plan holds none of shard's work, and
# GitHub fails a job whose matrix has no entry; only the job's own gate, a positive top-level &&
# conjunct of its if:, skips it before its matrix expands. A matrix job with no gate of its own, and
# one whose gate stands behind a ||, which starts it on a merge group whatever its plan, are
# refused, naming the job and its gate. The case failed at 4e46160e, whose rule read a job's if: and
# not its matrix, and passed the first.
for copy in ungated behind-or; do
  case $copy in
    ungated) given="\${{ $draft_term && $rerun_term }}" label="shard with no gate of its own" ;;
    behind-or)
      given="\${{ $draft_term && (needs.changes.outputs.shard_planned == 'true' || github.event_name == 'merge_group') && $rerun_term }}"
      label="shard's gate behind a ||"
      ;;
  esac
  root=$(planned_fixture "planned-matrix-$copy")
  job_if "$root" shard "$given"
  run_check "$root"
  check "$label: fails, naming job shard and its gate shard_planned" \
    "$([ "$status" -eq 1 ] && [ "$(has "$out" "job shard")" = true ] && [ "$(has "$out" "shard_planned")" = true ] \
      && echo true || echo false)"
done

# set_pr_title <root> <needs> <if>: the fixture's pr-title job with `needs: <needs>` (none when
# empty) and `if: <if>`, in place of its if: or, where it has none, before its runs-on, its other
# lines as they were, and changes publishing pr_title_planned.
set_pr_title() {
  python3 - "$1/.github/workflows/ci.yaml" "$2" "$3" <<'PY'
import re
import sys

path, needs, condition = sys.argv[1:]
lines = open(path, encoding="utf-8").read().split("\n")
start = lines.index("  pr-title:")
end = next((i for i in range(start + 1, len(lines)) if re.match(r"  \S", lines[i])), len(lines))
block = [line for line in lines[start + 1:end] if not line.startswith("    needs:")]
at = next((i for i, line in enumerate(block) if line.startswith("    if:")), None)
if at is None:
    at = next(i for i, line in enumerate(block) if line.startswith("    runs-on:"))
    block.insert(at, "")
block[at] = f"    if: {condition}"
if needs:
    block.insert(at, f"    needs: {needs}")
lines[start + 1:end] = block
open(path, "w", encoding="utf-8").write("\n".join(lines))
PY
  add_outputs "$1" pr_title_planned
}
dispatch_term="(github.event_name != 'workflow_dispatch' || (needs.changes.result == 'success' && needs.changes.outputs.pr_title_planned == 'true'))"

echo "case: pr-title, needing changes, runs after a failed and after a skipped changes on a pull request and on a merge group's re-run attempt"
# Decision 41 (dispatch://INFRA-7843/comment/0ab01999-69e7-402a-b2d9-ffff5cd39e51): pr-title takes
# no planned gate. It needs changes, and its if: holds !cancelled(), which starts it whatever changes
# concluded, its d679cfeb draft term, and a term that reads the plan on a dispatch alone; so on every
# pull-request and merge-group event its condition is the one at d679cfeb, a re-run attempt (where
# changes skips) and a failed changes included. It stays in CI_OK_EXEMPT, which rule 16 does not
# classify. ci-run-expressions.test.ts evaluates the real file's if: in each of those states.
# Negative controls: the job with the plain planned gate, and with Decision 41's terms but no
# !cancelled(), whose implicit success() skips it after a failed or a skipped changes: each is
# refused, naming pr-title's if:.
root=$(fixture pr-title-decision-41)
set_pr_title "$root" changes "\${{ !cancelled() && $draft_term && $dispatch_term }}"
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "  and refuses nothing of pr-title" "$(is "$(has "$out" "job pr-title")" false)"
for copy in plain no-cancelled; do
  case $copy in
    plain) given="\${{ $draft_term && needs.changes.outputs.pr_title_planned == 'true' }}" label="the plain planned gate" ;;
    no-cancelled) given="\${{ $draft_term && $dispatch_term }}" label="Decision 41's terms without !cancelled()" ;;
  esac
  root=$(fixture "pr-title-decision-41-$copy")
  set_pr_title "$root" changes "$given"
  run_check "$root"
  check "negative control: $label fails, naming pr-title's if:" \
    "$([ "$status" -eq 1 ] && [ "$(has "$out" "job pr-title carries \`if: $given\`")" = true ] && echo true || echo false)"
done

echo "case: pr-title skips on a dispatch that did not plan it"
# On a dispatch pr-title starts only when changes succeeded and planned it. Each if: below starts it
# on a dispatch that did not: the d679cfeb if: with no need of changes, which runs on every dispatch;
# Decision 41's terms with no dispatch term; and a dispatch term that reads the plan and not changes'
# result, which starts it after a changes that published its plan and then failed. Each is refused,
# naming pr-title's if:. Negative control: Decision 41's if:, which the case above passes.
for copy in d679cfeb no-dispatch-term no-result; do
  case $copy in
    d679cfeb) needs="" given="\${{ $draft_term }}" label="the d679cfeb if: with no need of changes" ;;
    no-dispatch-term) needs=changes given="\${{ !cancelled() && $draft_term }}" label="no dispatch term" ;;
    no-result)
      needs=changes
      given="\${{ !cancelled() && $draft_term && (github.event_name != 'workflow_dispatch' || needs.changes.outputs.pr_title_planned == 'true') }}"
      label="a dispatch term without changes' result"
      ;;
  esac
  root=$(fixture "pr-title-dispatch-$copy")
  set_pr_title "$root" "$needs" "$given"
  run_check "$root"
  check "$label: fails, naming pr-title's if:" \
    "$([ "$status" -eq 1 ] && [ "$(has "$out" "job pr-title carries \`if: $given\`")" = true ] && echo true || echo false)"
done

echo "case: pr-title holds Decision 41's if: and needs: and no other (Decision 46)"
# Decision 46 (dispatch://INFRA-7843/comment/c50592e8-c895-401f-a018-adb7fe5013f8) admits on pr-title
# exactly Decision 41's form: needs: changes and its one if:. An if: with no draft term starts it on
# a draft's push; a needs: beside changes holds it back behind another job, which can skip it; no
# needs: leaves its if: reading a changes it does not wait for. Each is refused, naming pr-title's
# if: or needs:. Negative control: Decision 41's form, which the first case of this section passes.
for copy in no-draft other-needs no-needs; do
  case $copy in
    no-draft)
      needs=changes given="\${{ !cancelled() && $dispatch_term }}" label="an if: with no draft term"
      want="job pr-title carries \`if: $given\`"
      ;;
    other-needs) needs="[changes, app]" given=$prtitle_if label="needs: beside changes" want="job pr-title carries \`needs: [\"changes\", \"app\"]\`" ;;
    no-needs) needs="" given=$prtitle_if label="no needs:" want="job pr-title carries no \`needs:\`" ;;
  esac
  root=$(fixture "pr-title-form-$copy")
  set_pr_title "$root" "$needs" "$given"
  run_check "$root"
  check "$label: fails, naming it" "$([ "$status" -eq 1 ] && [ "$(has "$out" "$want")" = true ] && echo true || echo false)"
done

echo "case: rule 16 accepts the same-head skip term beside the gate on each of ci.yaml's five work jobs"
# The skip term is the one term beside a job's own start gate in which its if: may test an output of
# changes: ci-ok-classes.jq reads a job whose if: holds both as conjuncts of the whole condition in
# the planned class, which ci-ok holds to a skip on a skip run, where changes plans nothing
# (.github/ci-notes/ci.md#the-same-head-read-and-the-skip-run). Each of the five work jobs' if:,
# read from the real ci.yaml, stands on the fixture's job of the same id and passes. Negative
# control: the same if: under a copy of the program that counts the skip term as a test of an
# output, a rule 16 that refuses the skip term, fails.
real_workflow="$script_dir/../workflows/ci.yaml"
real_ifs=$(yq -o=json '.jobs | map_values(.if)' "$real_workflow")
for job in "${gated_jobs[@]}"; do
  given=$(jq -r --arg job "$job" '.[$job]' <<<"$real_ifs")
  root=$(planned_fixture "skip-term-$job")
  job_if "$root" "$job" "$given"
  run_check "$root"
  accepted=$([ "$status" -eq 0 ] && [ "$(has "$given" "&& $skip_term &&")" = true ] && echo true || echo false)
  check "$job: its if: holds the skip term as a conjunct beside its gate, and passes" "$accepted"
  root=$(planned_fixture "skip-term-refused-$job")
  job_if "$root" "$job" "$given"
  classes_program_copy "$root" 'def holds_skip_term: [^\n]*;' 'def holds_skip_term: false;'
  run_check "$root"
  check "$job: negative control: a rule 16 that refuses the skip term fails it" \
    "$([ "$accepted" = true ] && [ "$status" -eq 1 ] && echo true || echo false)"
done

# ---------------------------------------------------------------------------------------------------
# The merge-group terms (spec v44, "The merge-group terms"; plan #workflow-verdict): rule 30 of
# edbe0750's ci_workflow_rules.py (check_merge_group_terms, MERGE_GROUP_TEST, GROUP_BASE_READ) on
# #7520's layout, where ci.yaml calls no workflow. changes publishes merge_group_base and
# merge_group_event_base on a validated replacement alone. Each job ci-ok judges, and each step of
# one, whose condition runs it only on a positive `github.event_name == 'merge_group'` test also
# holds `|| needs.changes.outputs.merge_group_base != ''`, the marker term, and each read of
# github.event.merge_group.base_sha falls back with `|| needs.changes.outputs.merge_group_base`; rule
# 16 and ci-ok-classes.jq accept the marker term. The re-run guard
# `(github.event_name != 'merge_group' || github.run_attempt == '1')` is no positive test and holds
# on a replacement, so it needs no term. The exceptions are the jobs CI_OK_EXEMPT names, ci-ok's own
# steps and the ci-ok-report action, matched by file, job and step, never by a name alone. The cases
# are edbe0750's check-ci-filters.test.sh's, written for this layout.
marker_term="needs.changes.outputs.merge_group_base != ''"
group_base="\${{ github.event.merge_group.base_sha || needs.changes.outputs.merge_group_base }}"
bare_base="\${{ github.event.merge_group.base_sha }}"
group_step="Read the group's base"
hold_step="Hold a failing verdict until this group is the front of the queue"
mg_only="\${{ !cancelled() && github.event_name == 'merge_group' && github.run_attempt == '1' }}"

# group_fixture <name>: the router fixture whose changes job publishes the replacement's two base
# outputs. Echoes the root.
group_fixture() {
  local root
  root=$(fixture "$1")
  add_outputs "$root" merge_group_base merge_group_event_base
  echo "$root"
}

# group_job <root> <if>: a job ci-ok judges, mg-job, with that if:, and the verdict needing it.
group_job() {
  verdict_needs "$1" mg-job
  planned_job "$1" mg-job changes "$2"
}

# first_step <root> <job> <name> <if or ''> <BASE or ''> [<workflow file>]: a step that echoes $BASE,
# made the first of <job>'s steps in that file of the fixture's workflows, ci.yaml where none is given.
first_step() {
  python3 - "$1/.github/workflows/${6:-ci.yaml}" "$2" "$3" "$4" "$5" <<'PY'
import sys

path, job, name, condition, base = sys.argv[1:]
lines = open(path, encoding="utf-8").read().split("\n")
start = lines.index(f"  {job}:")
at = next(i for i in range(start + 1, len(lines)) if lines[i] == "    steps:")
step = [f"      - name: {name}"]
if condition:
    step.append(f"        if: {condition}")
if base:
    step += ["        env:", f"          BASE: {base}"]
step.append('        run: echo "$BASE"')
lines[at + 1:at + 1] = step
open(path, "w", encoding="utf-8").write("\n".join(lines))
PY
}

# report_action <root>: the ci-ok-report action, which every judged job ends with, holding a step
# that runs on a merge group alone and reads the group's base with no fallback.
report_action() {
  mkdir -p "$1/.github/actions/ci-ok-report"
  cat > "$1/.github/actions/ci-ok-report/action.yml" <<'YAML'
name: Report ci-ok
description: Posts the failing ci-ok of a merge-group run its own job's result decides.
inputs:
  changes:
    description: The changes job's result and outputs.
    required: true
  job-status:
    description: The job's status.
    required: true
runs:
  using: composite
  steps:
    - name: Read the group's base
      if: github.event_name == 'merge_group'
      shell: bash
      env:
        BASE: ${{ github.event.merge_group.base_sha }}
      run: echo "$BASE"
YAML
}

# group_refused <case> <job> <step, called job or ''> [<term>]: the check over the last root fails,
# rule 30 refuses something of the job, and those refusals name the step or the called job and the
# place's term, merge_group_base where none is given. Each is read off rule 30's own lines: rule 16
# refuses some of the same if:s of a judged job, and names the job and merge_group_base as well.
group_refused() {
  local own
  own=$(grep -F -- "rule 30" <<<"$out" | grep -F -- "job $2" || true)
  check "$1: fails" "$(is "$status" 1)"
  check "  rule 30 names job $2" "$([ -n "$own" ] && echo true || echo false)"
  [ -z "$3" ] || check "  and $3" "$(has "$own" "$3")"
  check "  and ${4:-merge_group_base}" "$(has "$own" "${4:-merge_group_base}")"
}

echo "case: the merge-group term rule accepts the marker term on a judged job"
# The case failed at 4e46160e, whose rule 16 left every job whose if: tests an output of changes
# unclassified and refused it.
root=$(group_fixture group-term-job)
group_job "$root" "\${{ (github.event_name == 'merge_group' || $marker_term) && github.run_attempt == '1' }}"
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "  and ci-ok-classes.jq leaves mg-job classified" \
  "$([[ $(class_of "$(classes_of "$root")" mg-job) != *unclassified* ]] && echo true || echo false)"

echo "case: the merge-group term rule accepts the marker term on a step of a judged job, and a read of the group's base with its fallback"
# Negative control: the three cases below, each of which takes one of them away and is refused.
root=$(group_fixture group-term-step)
first_step "$root" app "$group_step" "github.event_name == 'merge_group' || $marker_term" "$group_base"
run_check "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: the merge-group term rule refuses a judged job that runs only on a merge group, without the marker term"
# The case failed at 4e46160e, where no rule read a merge-group test, and the job passed.
root=$(group_fixture group-term-job-missing)
group_job "$root" "github.event_name == 'merge_group' && github.run_attempt == '1'"
run_check "$root"
group_refused "a job" mg-job ""

echo "case: the merge-group term rule refuses a step of a judged job that runs only on a merge group, without the marker term"
# The case failed at 4e46160e, where no rule read the condition of a job or of a step.
root=$(group_fixture group-term-step-missing)
first_step "$root" app "$group_step" "github.event_name == 'merge_group'" ""
run_check "$root"
group_refused "a step of app" app "$group_step"

echo "case: the merge-group term rule refuses a read of the group's base with no fallback"
# The case failed at 4e46160e, where no rule read a condition or a read of the group's base.
root=$(group_fixture group-term-read)
first_step "$root" app "$group_step" "" "$bare_base"
run_check "$root"
group_refused "a read in a step of app" app "$group_step"

echo "case: the merge-group term rule reads bare text as an expression in an if: alone"
# GitHub reads an if: with no ${{ }} as one expression, and every other field only inside ${{ }}:
# the text github.event.merge_group.base_sha in a step's env, outside ${{ }}, is literal and reads
# no context. Negative controls: the same read inside ${{ }} in that env, refused in the case above,
# and bare in the step's if:, refused here, each with no fallback.
root=$(group_fixture group-term-literal)
first_step "$root" app "$group_step" "" "github.event.merge_group.base_sha"
run_check "$root"
check "the text in a step's env, outside \${{ }}: exits 0" "$(is "$status" 0)"
root=$(group_fixture group-term-literal-if)
first_step "$root" app "$group_step" "github.event.merge_group.base_sha != ''" ""
run_check "$root"
group_refused "the bare read in a step's if:" app "$group_step"

echo "case: the merge-group term rule needs no term beside the re-run guard"
# Every job of the fixture holds the guard, which is no positive test of merge_group: the case
# guards against a rule that reads any test of merge_group as positive, which would refuse it.
root=$(group_fixture group-term-rerun)
run_check "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: the merge-group term rule's exceptions: a job CI_OK_EXEMPT names, ci-ok's own steps and the ci-ok-report action"
# private-names, which CI_OK_EXEMPT names, runs on a positive merge-group test in the fixture already;
# cancel is a merge-group-only job CI_OK_EXEMPT names that reads the group's base; a step of ci-ok
# runs on a merge group alone and reads it, as ci-ok's hold step does; and the ci-ok-report action
# holds a step that does both. Negative controls: the same terms on a judged job and on a step of
# one, refused above, and the name of ci-ok's step on a step of another job, refused below.
root=$(group_fixture group-term-exceptions)
cancel_job "$root"
replace "$root/.github/workflows/ci.yaml" "CI_OK_EXEMPT: '[\"ci-ok\", \"pr-title\", \"private-names\"]'" \
  "CI_OK_EXEMPT: '[\"ci-ok\", \"pr-title\", \"private-names\", \"cancel\"]'"
first_step "$root" cancel "$group_step" "" "$bare_base"
first_step "$root" ci-ok "$hold_step" "$mg_only" "$bare_base"
report_action "$root"
run_check "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: the merge-group term rule excuses no step by its name alone"
# The name of ci-ok's hold step, and of private-names' step, on steps of judged jobs that run on a
# merge group alone and read the group's base with no fallback: each is refused, since an exception
# is a step of its own job and file. Negative control: the case above, which passes the same step
# in ci-ok.
root=$(group_fixture group-term-name-only)
first_step "$root" app "$hold_step" "$mg_only" "$bare_base"
run_check "$root"
group_refused "ci-ok's hold step's name on a step of app" app "$hold_step"
root=$(group_fixture group-term-name-only-names)
first_step "$root" image "Check the tree's names" "github.event_name == 'merge_group'" "$bare_base"
run_check "$root"
group_refused "private-names' step's name on a step of image" image "Check the tree's names"

# The places of rule 30's other two spellings of the recorded base (GROUP_TERMS): a step of changes
# reads the request step's output, and a workflow a judged job calls reads the input its caller
# hands it. group_call <root>: calls_workflow's suite job, which ci-ok judges, handing suite.yaml
# the recorded base as its input merge-group-base.
group_call() {
  calls_workflow "$1"
  replace "$1/.github/workflows/ci.yaml" "      ci-ok-changes: \${{ toJSON(needs.changes) }}" \
    $'      ci-ok-changes: ${{ toJSON(needs.changes) }}\n      merge-group-base: ${{ needs.changes.outputs.merge_group_base }}'
  replace "$1/.github/workflows/suite.yaml" $'      ci-ok-changes:\n        type: string' \
    $'      merge-group-base:\n        type: string\n        default: ""\n      ci-ok-changes:\n        type: string'
}

# called_job <root> <if or ''> <BASE or ''>: suite.yaml's job rows given that if: and an env BASE.
called_job() {
  python3 - "$1/.github/workflows/suite.yaml" "$2" "$3" <<'PY'
import sys

path, condition, base = sys.argv[1:]
lines = open(path, encoding="utf-8").read().split("\n")
at = lines.index("  rows:") + 1
held = [f"    if: {condition}"] if condition else []
if base:
    held += ["    env:", f"      BASE: {base}"]
lines[at:at] = held
open(path, "w", encoding="utf-8").write("\n".join(lines))
PY
}

# group_place <name> <place> <if or ''> <BASE or ''>: group_fixture <name> with one holder in
# <place> that carries that if: and BASE: job, mg-job, which carries the if: alone; step, a step of
# app; changes, a step of changes; called-job, the job rows of the workflow suite calls
# (group_call), with BASE in its env; called-step, a step of rows. Echoes the root.
group_place() {
  local root
  root=$(group_fixture "$1")
  case $2 in
    job) group_job "$root" "$3" ;;
    step) first_step "$root" app "$group_step" "$3" "$4" ;;
    changes) first_step "$root" changes "$group_step" "$3" "$4" ;;
    called-job)
      group_call "$root"
      called_job "$root" "$3" "$4"
      ;;
    called-step)
      group_call "$root"
      first_step "$root" rows "$group_step" "$3" "$4" suite.yaml
      ;;
    *)
      echo "  FAIL: group_place has no place $2" >&2
      return 1
      ;;
  esac
  echo "$root"
}

# group_at <place>: sets at_term, the place's spelling of the recorded base, and at_job and
# at_named, the job a refusal in the place names and the step or the called job it names besides.
group_at() {
  case $1 in
    job) at_term=needs.changes.outputs.merge_group_base at_job=mg-job at_named="" ;;
    step) at_term=needs.changes.outputs.merge_group_base at_job=app at_named=$group_step ;;
    changes) at_term=steps.request.outputs.base_sha at_job=changes at_named=$group_step ;;
    called-job) at_term=inputs.merge-group-base at_job=suite at_named="job rows" ;;
    called-step) at_term=inputs.merge-group-base at_job=suite at_named=$group_step ;;
    *)
      echo "  FAIL: group_at has no place $1" >&2
      return 1
      ;;
  esac
}

# group_if <place> <form>: the if: a holder in <place> carries around <form>: mg-job's beside the
# re-run term rule 13 asks of a job that runs on a merge group, the step of rows' between two
# conjuncts, and any other's the form alone.
group_if() {
  case $1 in
    job) printf '%s\n' "\${{ ($2) && github.run_attempt == '1' }}" ;;
    called-step) printf '%s\n' "\${{ !cancelled() && ($2) && github.run_attempt == '1' }}" ;;
    *) printf '%s\n' "$2" ;;
  esac
}

echo "case: the merge-group term rule accepts the marker term and the fallback in a step of changes, a called job and a step of it"
# Each holds the marker term in its place's spelling beside the merge group's own test, and reads the
# group's base with that term as its fallback; the step of rows holds the disjunction between two
# conjuncts, which stay. Negative control: the two cases below, each of which holds one of the two
# in a form that does nothing on the replacement, in one of these places, mg-job or a step of app.
for place in changes called-job called-step; do
  group_at "$place"
  root=$(group_place "group-term-accepted-$place" "$place" \
    "$(group_if "$place" "github.event_name == 'merge_group' || $at_term != ''")" \
    "\${{ github.event.merge_group.base_sha || $at_term }}")
  run_check "$root"
  check "$place: exits 0" "$(is "$status" 0)"
done

# A marker term that runs nothing on the replacement, a workflow_dispatch on which the term holds the
# recorded base, with @T@ for the place's term: behind `false &&`; before `&& false`, which binds the
# term before `||` reads it; under a negation; as the text of a quoted string that github.head_ref,
# empty on a dispatch, is compared with; and beside another event's test, in a disjunction the merge
# group's test is no part of.
ineffective_markers=(
  "behind false &&@@github.event_name == 'merge_group' || (false && @T@ != '')"
  "before && false@@github.event_name == 'merge_group' || @T@ != '' && false"
  "under a negation@@github.event_name == 'merge_group' || !(@T@ != '')"
  "as a quoted string's text@@github.event_name == 'merge_group' || github.head_ref == '@T@'"
  "beside another event's test@@github.event_name == 'merge_group' && (github.event_name == 'schedule' || @T@ != '')"
)
echo "case: the merge-group term rule refuses a marker term that runs nothing on a replacement"
# Each form in mg-job's if:, a step of changes, the called job rows and a step of rows, none of which
# reads the group's base, so each refusal is of the condition. A rule that finds the term anywhere in
# the condition's text passes each. Negative control: the accepting cases above.
for place in job changes called-job called-step; do
  group_at "$place"
  n=0
  for form in "${ineffective_markers[@]}"; do
    n=$((n + 1))
    label=${form%%@@*} given=${form#*@@}
    given="${given//@T@/"$at_term"}"
    root=$(group_place "group-term-marker-$place-$n" "$place" "$(group_if "$place" "$given")" "")
    run_check "$root"
    group_refused "$place, the term $label" "$at_job" "$at_named" "$at_term"
  done
done

# A read of the group's base whose fallback is not the recorded base, with @T@ for the place's term:
# behind `false &&`; before `&& false`; under a negation; as the text of a quoted string; and after
# another fallback, github.sha, which is never empty, so the term is never read.
ineffective_fallbacks=(
  "behind false &&@@github.event.merge_group.base_sha || (false && @T@)"
  "before && false@@github.event.merge_group.base_sha || @T@ && false"
  "under a negation@@github.event.merge_group.base_sha || !@T@"
  "as a quoted string's text@@github.event.merge_group.base_sha || '@T@'"
  "after another fallback@@github.event.merge_group.base_sha || github.sha || @T@"
)
echo "case: the merge-group term rule refuses a read of the group's base whose fallback is not the recorded base"
# Each form as the env BASE of a step of app, a step of changes, the called job rows and a step of
# rows, none of which has an if:, so each refusal is of the read. A rule that finds the term anywhere
# in the expression passes each. Negative control: the accepting cases above.
for place in step changes called-job called-step; do
  group_at "$place"
  n=0
  for form in "${ineffective_fallbacks[@]}"; do
    n=$((n + 1))
    label=${form%%@@*} given=${form#*@@}
    given="${given//@T@/"$at_term"}"
    root=$(group_place "group-term-fallback-$place-$n" "$place" "" "\${{ $given }}")
    run_check "$root"
    group_refused "$place, the fallback $label" "$at_job" "$at_named" "$at_term"
  done
done

# ---------------------------------------------------------------------------------------------------
# The three forms together (plan #same-head, "derived-gate, skip and replacement combination
# cases"): a job's own start gate, the same-head skip term and the marker term beside the merge
# group's own test are each read as no test of an output, so any of them may stand beside the
# others as conjuncts of the whole condition; a job with its gate is in the planned class, and one
# with the skip term and no gate in the same-head class. Each in any other place is still refused.
# accepts_all: a copy of ci-ok-classes.jq's output filter that leaves no job unclassified, a rule 16
# that accepts every form.
accepts_all='reduce ((.unclassified // {}) | to_entries[]) as $e (.; del(.unclassified[$e.key]) | .always_run += [$e.key])'
marker_form_test="(github.event_name == 'merge_group' || $marker_term)"

echo "case: rule 16 and ci-ok-classes.jq accept a job's gate beside the marker term, and beside both the marker term and the skip term"
# priority-conflicts with its gate, the merge group's test with the marker term, and, in the second
# fixture, the skip term: each is in the planned class, mapped to its gate. Negative controls: the
# same if:s under a copy of the program that reads the marker term as a test of an output, and,
# for the second, under one that refuses the skip term: each fails, naming the term's output.
combo_gate_marker="\${{ !cancelled() && $pc_planned == 'true' && $marker_form_test && $rerun_term }}"
combo_all="\${{ !cancelled() && $pc_planned == 'true' && $skip_term && $marker_form_test && $rerun_term }}"
n=0
for given in "$combo_gate_marker" "$combo_all"; do
  n=$((n + 1))
  root=$(planned_fixture "combo-accepted-$n")
  add_outputs "$root" merge_group_base merge_group_event_base
  job_if "$root" priority-conflicts "$given"
  run_check "$root"
  accepted=$([ "$status" -eq 0 ] && got=$(classes_of "$root") && [ "$(class_of "$got" priority-conflicts)" = planned ] \
    && [ "$(jq -r '.planned["priority-conflicts"]' <<<"$got")" = priority_conflicts_planned ] \
    && echo true || echo false)
  check "if: $given: passes, priority-conflicts in the planned class under its gate" "$accepted"
  root=$(planned_fixture "combo-accepted-no-marker-$n")
  add_outputs "$root" merge_group_base merge_group_event_base
  job_if "$root" priority-conflicts "$given"
  classes_program_copy "$root" 'def marker_form: [^\n]*;' 'def marker_form: "^$never";'
  run_check "$root"
  check "  negative control: a program that reads the marker term as a test fails it, naming merge_group_base" \
    "$([ "$accepted" = true ] && [ "$status" -eq 1 ] && [ "$(has "$out" merge_group_base)" = true ] && echo true || echo false)"
done
root=$(planned_fixture "combo-accepted-no-skip")
add_outputs "$root" merge_group_base merge_group_event_base
job_if "$root" priority-conflicts "$combo_all"
classes_program_copy "$root" 'def holds_skip_term: [^\n]*;' 'def holds_skip_term: false;'
run_check "$root"
check "  negative control: a program that refuses the skip term fails the three together, naming same_head_run" \
  "$([ "$status" -eq 1 ] && [ "$(has "$out" same_head_run)" = true ] && echo true || echo false)"

echo "case: rule 16 and ci-ok-classes.jq accept the skip term beside the marker term on a job with no gate, in the same-head class"
# app, which a plan does not start, runs on a merge group and a validated replacement alone, and is
# held back on a skip run. Negative control: a copy of the program that refuses the skip term
# leaves it unclassified, and rule 16 fails it.
combo_skip_marker="\${{ $skip_term && $marker_form_test && $rerun_term }}"
root=$(group_fixture combo-skip-marker)
job_if "$root" app "$combo_skip_marker"
run_check "$root"
# Beside same_head, app is in deep_run, as every job whose if: names no inputs.formal-models-deep.
skip_marker=$([ "$status" -eq 0 ] && classes=$(class_of "$(classes_of "$root")" app) && grep -qx same_head <<<"$classes" \
  && ! grep -qx always_run <<<"$classes" && echo true || echo false)
check "if: $combo_skip_marker: passes, app in the same-head class" "$skip_marker"
root=$(group_fixture combo-skip-marker-refused)
job_if "$root" app "$combo_skip_marker"
classes_program_copy "$root" 'def holds_skip_term: [^\n]*;' 'def holds_skip_term: false;'
run_check "$root"
check "  negative control: a program that refuses the skip term fails it, and leaves app unclassified" \
  "$([ "$skip_marker" = true ] && [ "$status" -eq 1 ] && [ "$(class_of "$(classes_of "$root")" app)" = unclassified ] \
    && echo true || echo false)"

echo "case: rule 16 and ci-ok-classes.jq refuse the three forms together in any other place"
# Each starts priority-conflicts where its own gate is false or on another job's plan, or holds it
# back on no skip run: the gate and the marker term behind one ||; the marker term as a conjunct of
# its own, without the merge group's test; the skip term behind a ||; and the marker form and the
# skip term beside browser-report's gate. Each is refused, naming the job and the output, and
# ci-ok-classes.jq leaves the job unclassified. Negative control: the same fixture under a copy of
# the program that leaves no job unclassified, which passes each.
combo_forms=(
  "the gate and the marker term behind one ||@@priority_conflicts_planned@@\${{ !cancelled() && ($pc_planned == 'true' || $marker_term) && $skip_term && $rerun_term }}"
  "the marker term without the merge group's test@@merge_group_base@@\${{ !cancelled() && $pc_planned == 'true' && $marker_term && $rerun_term }}"
  "the skip term behind a ||@@same_head_run@@\${{ !cancelled() && $pc_planned == 'true' && ($skip_term || $marker_form_test) && $rerun_term }}"
  "the marker form and the skip term beside another job's gate@@browser_report_planned@@\${{ !cancelled() && needs.changes.outputs.browser_report_planned == 'true' && $skip_term && $marker_form_test && $rerun_term }}"
)
n=0
for form in "${combo_forms[@]}"; do
  n=$((n + 1))
  label=${form%%@@*} rest=${form#*@@}
  output=${rest%%@@*} given=${rest#*@@}
  root=$(planned_fixture "combo-refused-$n")
  add_outputs "$root" merge_group_base merge_group_event_base
  job_if "$root" priority-conflicts "$given"
  run_check "$root"
  check "$label: fails, naming job priority-conflicts and $output" \
    "$([ "$status" -eq 1 ] && [ "$(has "$out" "job priority-conflicts's if:")" = true ] && [ "$(has "$out" "$output")" = true ] \
      && echo true || echo false)"
  check "  and ci-ok-classes.jq leaves priority-conflicts unclassified" \
    "$(is "$(class_of "$(classes_of "$root")" priority-conflicts)" unclassified)"
  classes_copy "$root" "$accepts_all"
  run_check "$root"
  check "  negative control: under a copy of ci-ok-classes.jq that accepts it, it passes" "$(is "$status" 0)"
done

# The private-name workflows (rule 20; plan #text-workflows): private-names.yaml's two jobs, the
# scan job private-names and the edit job pr-title, in their fixed shape alone, and
# pr-title-repair.yaml, the completion handler of old pr-title.yaml rows, in its own. The cases
# are bf7dee05's check-workflow-secrets.test.sh's cases of those two files, each with its label.
# Each copies the repository's own file into a fixture of its own, which holds
# check-workflow-files.sh and no router, and changes one thing in one named job, since the two
# jobs of private-names.yaml repeat many lines; each refusal is read by its reason, the job's
# first unmet requirement, and not by its exit status alone.
repo_root=$(cd "$script_dir/../.." && pwd)
trusted_file="$repo_root/.github/workflows/private-names.yaml"
handler_file="$repo_root/.github/workflows/pr-title-repair.yaml"

# bare_fixture <name>: check-workflow-files.sh linked into a fresh root whose workflow directory is
# empty. Echoes the root.
bare_fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/scripts" "$root/.github/workflows"
  ln -s "$check_script" "$root/.github/scripts/check-workflow-files.sh"
  echo "$root"
}

# mutate <file> <where> <old> <new>: replaces the only literal occurrence of <old> with <new> in the
# job <where> names, from its `  <job>:` line to the next line of the jobs mapping or of the file,
# or in the whole file where <where> is `workflow`. A text without exactly one occurrence there
# fails the run, so a case cannot pass by changing nothing.
mutate() {
  python3 - "$1" "$2" "$3" "$4" <<'PY'
import re
import sys

path, where, old, new = sys.argv[1:5]
text = open(path).read()
start, end = 0, len(text)
if where != "workflow":
    head = re.search(rf"^  {re.escape(where)}:\n", text, re.M)
    if head is None:
        sys.exit(f"{path}: no job {where}")
    start = head.start()
    after = re.compile(r"^(?:  )?\S", re.M).search(text, head.end())
    end = after.start() if after else len(text)
block = text[start:end]
if block.count(old) != 1:
    sys.exit(f"{path}: expected exactly one occurrence of {old!r} in {where}, found {block.count(old)}")
open(path, "w").write(text[:start] + block.replace(old, new) + text[end:])
PY
}

# from_repo <source> <name> [where old new]...: a fixture holding the repository's workflow file
# <source> under its own name, with each change in turn (mutate), checked.
from_repo() {
  local source=$1 root file
  root=$(bare_fixture "$2")
  shift 2
  file="$root/.github/workflows/$(basename "$source")"
  cp "$source" "$file"
  while [ $# -gt 0 ]; do
    mutate "$file" "$1" "$2" "$3"
    shift 3
  done
  run_check "$root"
}

echo "case: private-names.yaml's two jobs read the term list, in their fixed shape alone"
check "the repository holds .github/workflows/private-names.yaml" "$(is "$([ -f "$trusted_file" ] && echo yes)" yes)"
from_repo "$trusted_file" trusted-as-is
check "trusted-as-is: the repository's private-names.yaml as it is: exits 0" "$(is "$status" 0)"
echo "case: G-real-scanners: the two jobs, the edit job's conditional fork step among them, pass as they are"
check "G-real-scanners: private-names.yaml holds the jobs private-names and pr-title" \
  "$(is "$(python3 -c 'import sys, yaml; print(" ".join(sorted(yaml.safe_load(open(sys.argv[1]))["jobs"])))' "$trusted_file")" "pr-title private-names")"
check "G-real-scanners: both jobs as they are: exits 0" "$(is "$status" 0)"
check "G-real-scanners: says rule 20 read the file's two jobs" \
  "$(has "$out" "rule 20: .github/workflows/private-names.yaml's two jobs hold their fixed shape")"
# pn_refuses <label> <where> <the reason, a regex> <old> <new>: one change of private-names.yaml, in
# the job <where> names or in the whole file (`workflow`), which the check refuses naming that
# reason as that job's first unmet requirement (the job private-names', for a change of the whole
# file, which each job reports).
pn_n=0
pn_refuses() {
  local job=$2
  [ "$job" != workflow ] || job=private-names
  pn_n=$((pn_n + 1))
  from_repo "$trusted_file" "trusted-$pn_n" "$2" "$4" "$5"
  check "$1: exits 1" "$(is "$status" 1)"
  check "$1: says why" "$(contains "$out" "job $job: names stored secret PRIVATE_NAME_TERMS, and only this job in its fixed shape may read it on pull_request_target, but $3")"
}
tree_env=$'          PRIVATE_NAME_SCAN_ROOT: ${{ github.workspace }}/candidate\n'
text_env=$'          GH_TOKEN: ${{ github.token }}\n'
same='github.event.pull_request.head.repo.id == github.event.pull_request.base.repo.id'
echo "case: G-existing: each refusal of the scan job private-names"
pn_refuses "the tree scan runs the head's copy of the script" private-names \
  "step 3, the scan of candidate/ runs .*candidate/.github/scripts/check-private-names.sh.*, not .*trusted/.github/scripts/check-private-names.sh" \
  '"$GITHUB_WORKSPACE/trusted/.github/scripts/check-private-names.sh"' '"$GITHUB_WORKSPACE/candidate/.github/scripts/check-private-names.sh"'
pn_refuses "the text scan runs the head's copy of its script" private-names \
  "step 4, the check of the pull request.s text runs .*candidate/.github/scripts/check-pr-text.sh.*, not .*trusted/.github/scripts/check-pr-text.sh" \
  '"$GITHUB_WORKSPACE/trusted/.github/scripts/check-pr-text.sh"' '"$GITHUB_WORKSPACE/candidate/.github/scripts/check-pr-text.sh"'
pn_refuses "the scripts' checkout takes the head" private-names \
  "step 1, the checkout of main.s commit at trusted/ carries another with: than its fixed one: ref is not in it; its fixed with: is .path: trusted., .persist-credentials: false." \
  $'          path: trusted\n' $'          ref: ${{ github.event.pull_request.head.sha }}\n          path: trusted\n'
pn_refuses "the scripts' checkout carries a key of its own" private-names "step 1, the checkout of main.s commit at trusted/ carries env, which" \
  $'          path: trusted\n' $'          path: trusted\n        env:\n          BASH_ENV: x\n'
pn_refuses "the scripts' checkout takes a tag, not a commit" private-names \
  "step 1, the checkout of main.s commit at trusted/ uses .actions/checkout@v4., not actions/checkout pinned to a commit" \
  $'whose scripts run\n        uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1' \
  $'whose scripts run\n        uses: actions/checkout@v4'
pn_refuses "the head's checkout uses another action" private-names \
  "step 2, the checkout of the head at candidate/ uses .some-org/x@3d3c42e5aac5ba805825da76410c181273ba90b1., not actions/checkout pinned to a commit" \
  $'read and never run\n        uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1' \
  $'read and never run\n        uses: some-org/x@3d3c42e5aac5ba805825da76410c181273ba90b1'
pn_refuses "the head's checkout carries env" private-names "step 2, the checkout of the head at candidate/ carries env, which can change what it runs" \
  $'          path: candidate\n          persist-credentials: false\n' \
  $'          path: candidate\n          persist-credentials: false\n        env:\n          BASH_ENV: candidate/x\n'
pn_refuses "the head's checkout keeps its credential" private-names \
  "step 2, the checkout of the head at candidate/ carries another with: than its fixed one: persist-credentials is true, not false" \
  $'          path: candidate\n          persist-credentials: false\n' $'          path: candidate\n          persist-credentials: true\n'
pn_refuses "the head's checkout with persist-credentials: 0, a number and no boolean" private-names \
  "step 2, the checkout of the head at candidate/ carries another with: than its fixed one: persist-credentials is 0, not false" \
  $'          path: candidate\n          persist-credentials: false\n' $'          path: candidate\n          persist-credentials: 0\n'
pn_refuses "the head's checkout with persist-credentials: 0.0, a number and no boolean" private-names \
  "step 2, the checkout of the head at candidate/ carries another with: than its fixed one: persist-credentials is 0[.]0, not false" \
  $'          path: candidate\n          persist-credentials: false\n' $'          path: candidate\n          persist-credentials: 0.0\n'
pn_refuses "a job beside the scanner" workflow "its workflow holds jobs beside pr-title, private-names .build., which" \
  $'jobs:\n' $'jobs:\n  build:\n    runs-on: ubuntu-24.04\n    steps:\n      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1\n        with:\n          ref: ${{ github.event.pull_request.head.sha }}\n      - run: bun install\n'
pn_refuses "a step of its own beside the four" private-names "it does not run exactly its 4 steps" $'    steps:\n' $'    steps:\n      - run: bun install\n'
pn_refuses "the tree scan's working-directory" private-names "step 3, the scan of candidate/ carries working-directory, which" \
  "$tree_env" "$tree_env"$'        working-directory: candidate\n'
pn_refuses "the text check's shell" private-names "step 4, the check of the pull request.s text carries shell, which" \
  $'        if: ${{ !cancelled() }}\n' $'        if: ${{ !cancelled() }}\n        shell: sh\n'
pn_refuses "BASH_ENV in the tree scan's env" private-names "step 3, the scan of candidate/ carries another env: than its fixed one: BASH_ENV is not in it; its fixed env: is " \
  "$tree_env" "$tree_env"$'          BASH_ENV: candidate/x\n'
pn_refuses "BASH_ENV in the text check's env" private-names "step 4, the check of the pull request.s text carries another env: than its fixed one: BASH_ENV is not in it" \
  "$text_env" "$text_env"$'          BASH_ENV: candidate/x\n'
# A reason is printed on one annotation line, so a value of any length or shape stays on its line:
# YAML folds a long one and writes a nested one over several lines, which cuts the reason in two.
pn_refuses "a long value in the tree scan's env" private-names \
  "step 3, the scan of candidate/ carries another env: than its fixed one: PRIVATE_NAME_SCAN_ROOT is .*would fold past its eightieth column, not .*/candidate; its fixed env: is " \
  "$tree_env" $'          PRIVATE_NAME_SCAN_ROOT: ${{ github.workspace }}/candidate, a value a dump of eighty columns would fold past its eightieth column\n'
pn_refuses "a nested value in the tree scan's env" private-names \
  "step 3, the scan of candidate/ carries another env: than its fixed one: PRIVATE_NAME_SCAN_ROOT is ..candidate., .other.., not .*/candidate" \
  "$tree_env" $'          PRIVATE_NAME_SCAN_ROOT:\n            - candidate\n            - other\n'
pn_refuses "a job env beside the timeout" private-names "the job.s env sets BASH_ENV, which reaches every step" \
  $'      JOB_TIMEOUT_MINUTES: 10' $'      BASH_ENV: candidate/x\n      JOB_TIMEOUT_MINUTES: 10'
pn_refuses "job defaults" private-names "the job carries defaults, which can change what its steps run" \
  $'    timeout-minutes: 10\n' $'    timeout-minutes: 10\n    defaults:\n      run:\n        working-directory: candidate\n'
pn_refuses "a job container" private-names "the job carries container, which can change what its steps run" \
  $'    timeout-minutes: 10\n' $'    timeout-minutes: 10\n    container: node:24\n'
pn_refuses "a runner of its own" private-names "it runs on self-hosted, not a GitHub-hosted runner" \
  $'    runs-on: ubuntu-24.04\n' $'    runs-on: self-hosted\n'
pn_refuses "the workflow's permissions" workflow "its workflow.s permissions are not {}" $'permissions: {}\n' $'permissions:\n  contents: read\n'
pn_refuses "a workflow default that moves every run into the head" workflow "its workflow carries defaults, which can change" \
  $'permissions: {}\n' $'permissions: {}\n\ndefaults:\n  run:\n    working-directory: candidate\n'
pn_refuses "no Environment" private-names "its environment is not private-names" $'    environment:\n      name: private-names\n      deployment: false\n' ''
pn_refuses "another Environment" private-names "its environment is not private-names" $'      name: private-names\n' $'      name: release\n'
pn_refuses "a second trigger" workflow "its workflow runs on pull_request_target, push, not on pull_request_target alone" \
  $'  pull_request_target:\n' $'  push:\n  pull_request_target:\n'
pn_refuses "a write scope" private-names "its permissions are not contents, issues and pull-requests read alone" \
  $'      pull-requests: read\n' $'      pull-requests: write\n'
pn_refuses "no if: that keeps a fork's pull request out" private-names "its if: is not " \
  "    if: $same && !(github.event.changes.title || github.event.changes.body) && (github.event.action != 'edited' || github.event.changes.base)"$'\n' ''
# The workflow's own keys reach every job, so a stored secret in its name is in each job's reach.
pn_refuses "the list in the workflow's name" workflow \
  "its workflow.s own keys name stored secret PRIVATE_NAME_TERMS, which reaches every job" \
  $'name: Private names\n' $'name: Private names ${{ secrets.PRIVATE_NAME_TERMS }}\n'
from_repo "$trusted_file" trusted-deploy-key private-names "$tree_env" "$tree_env"$'          KEY: ${{ secrets.DEPLOY_KEY }}\n'
check "trusted-deploy-key: the job reads DEPLOY_KEY too: exits 1, as only the list is read here" \
  "$(is "$status:$(contains "$out" 'job private-names: names stored secret DEPLOY_KEY, PRIVATE_NAME_TERMS, but pull_request_target can start it')" 1:true)"
# Rule 20 reads private-names.yaml by its path; the same jobs in a file of another name are rule
# 9's, whose poster rule lets no job of another workflow carry the private-names check's name.
root=$(bare_fixture trusted-elsewhere)
cp "$trusted_file" "$root/.github/workflows/other.yaml"
run_check "$root"
check "trusted-elsewhere: the same job in a file of another name: exits 1" "$(is "$status" 1)"
check "trusted-elsewhere: refused as a job of another workflow that would post private-names" \
  "$(has "$out" "job 'private-names' can carry the name private-names, which only .github/workflows/private-names.yaml's job private-names and .github/workflows/ci.yaml's job private-names may post")"
# A file that keeps its path and drops both job ids leaves no job of it held by its id: refused
# whole, so a rename is no way around the two shapes.
from_repo "$trusted_file" trusted-renamed workflow $'  private-names:\n' $'  scan:\n' workflow $'  pr-title:\n' $'  edit:\n'
check "the two jobs under other ids: exits 1" "$(is "$status" 1)"
check "the two jobs under other ids: says no job of the file is held" \
  "$(has "$out" ".github/workflows/private-names.yaml holds neither private-names nor pr-title, the two jobs that read PRIVATE_NAME_TERMS in their fixed shape alone")"

echo "case: G-secret-fork: no step a fork's edit runs checks out its head or names the list, and neither does the job"
terms_line=$'          PRIVATE_NAME_TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}\n'
pn_refuses "G-secret-fork: the edit job's head checkout without SAME" pr-title \
  "step 2, the checkout of the head at candidate/ carries no if:, not .if: $same." \
  "        if: $same"$'\n        timeout-minutes: 2\n        uses:' $'        timeout-minutes: 2\n        uses:'
pn_refuses "G-secret-fork: the edit job's scan with the list, without SAME" pr-title \
  "step 3, the scan of candidate/ carries no if:, not .if: $same." \
  "        if: $same"$'\n        timeout-minutes: 2\n        env:\n          PRIVATE_NAME_TERMS' $'        timeout-minutes: 2\n        env:\n          PRIVATE_NAME_TERMS'
pn_refuses "G-secret-fork: the edit job's text check with the list, without SAME" pr-title \
  "step 4, the check of the pull request.s text with the list carries .if: .{{ !cancelled() }}., not .if: .{{ !cancelled() && $same }}." \
  "        if: \${{ !cancelled() && $same }}"$'\n' $'        if: ${{ !cancelled() }}\n'
pn_refuses "G-secret-fork: the list in the fork step's env" pr-title \
  "step 5, the public-only check of a fork.s text carries another env: than its fixed one: PRIVATE_NAME_TERMS is not in it" \
  $'          PRIVATE_NAME_PUBLIC_ONLY: \'yes\'\n' $'          PRIVATE_NAME_PUBLIC_ONLY: \'yes\'\n'"$terms_line"
pn_refuses "G-secret-fork: the fork step reads the list, not the public rules alone" pr-title \
  "step 5, the public-only check of a fork.s text carries another env: than its fixed one: PRIVATE_NAME_PUBLIC_ONLY is missing; PRIVATE_NAME_TERMS is not in it" \
  $'          PRIVATE_NAME_PUBLIC_ONLY: \'yes\'\n' "$terms_line"
pn_refuses "G-secret-fork: the list in the edit job's env" pr-title "the job.s env sets PRIVATE_NAME_TERMS, which reaches every step" \
  $'      JOB_TIMEOUT_MINUTES: 21' $'      PRIVATE_NAME_TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}\n      JOB_TIMEOUT_MINUTES: 21'
pn_refuses "G-secret-fork: the list as the edit job's JOB_TIMEOUT_MINUTES" pr-title \
  "the job.s own keys name stored secret PRIVATE_NAME_TERMS, which only the fixed env: of a step may" \
  $'      JOB_TIMEOUT_MINUTES: 21 #' $'      JOB_TIMEOUT_MINUTES: ${{ secrets.PRIVATE_NAME_TERMS }} #'
pn_refuses "G-secret-fork: the list in the fork step's name" pr-title \
  "step 5, the public-only check of a fork.s text names stored secret PRIVATE_NAME_TERMS in its name, which only its fixed env: may" \
  $'      - name: Check a fork\'s title' $'      - name: ${{ secrets.PRIVATE_NAME_TERMS }} Check a fork\'s title'
pn_refuses "G-secret-fork: the list in the repair step's env" pr-title \
  "step 7, the repair of the head.s newest pr-title.yaml row carries another env: than its fixed one: PRIVATE_NAME_TERMS is not in it" \
  $'          PR_UPDATED_AT: ${{ github.event.pull_request.updated_at }}\n' $'          PR_UPDATED_AT: ${{ github.event.pull_request.updated_at }}\n'"$terms_line"

echo "case: G-secret-origin: the list is read only for a pull request of this repository, and only by main's scripts"
pn_refuses "G-secret-origin: the scan job's if: without SAME" private-names "its if: is not .$same && " \
  "    if: $same && " '    if: true && '
pn_refuses "G-secret-origin: the edit job's scan runs the head's copy of the script" pr-title \
  "step 3, the scan of candidate/ runs .*candidate/.github/scripts/check-private-names.sh.*, not .*trusted/.github/scripts/check-private-names.sh" \
  '"$GITHUB_WORKSPACE/trusted/.github/scripts/check-private-names.sh"' '"$GITHUB_WORKSPACE/candidate/.github/scripts/check-private-names.sh"'
pn_refuses "G-secret-origin: the edit job's text check with the list runs the head's copy of its script" pr-title \
  "step 4, the check of the pull request.s text with the list runs .*candidate/.github/scripts/check-pr-text.sh.*, not .*trusted/.github/scripts/check-pr-text.sh" \
  $'PRIVATE_NAME_TERMS }}\n        run: |\n          "$GITHUB_WORKSPACE/trusted/' $'PRIVATE_NAME_TERMS }}\n        run: |\n          "$GITHUB_WORKSPACE/candidate/'
pn_refuses "G-secret-origin: the fork step runs the head's copy of its script" pr-title \
  "step 5, the public-only check of a fork.s text runs .*candidate/.github/scripts/check-pr-text.sh.*, not .*trusted/.github/scripts/check-pr-text.sh" \
  $'\'yes\'\n        run: |\n          "$GITHUB_WORKSPACE/trusted/' $'\'yes\'\n        run: |\n          "$GITHUB_WORKSPACE/candidate/'
pn_refuses "G-secret-origin: Go set up from the head's tools module" pr-title \
  "step 6, the setup of Go for the repair carries another with: than its fixed one: go-version-file is candidate/tools/go.mod, not trusted/tools/go.mod" \
  $'          go-version-file: trusted/tools/go.mod\n' $'          go-version-file: candidate/tools/go.mod\n'
pn_refuses "G-secret-origin: the repair helper built from the head's tools" pr-title \
  "step 7, the repair of the head.s newest pr-title.yaml row carries .working-directory: candidate/tools., not .working-directory: trusted/tools." \
  $'        working-directory: trusted/tools\n' $'        working-directory: candidate/tools\n'

echo "case: G-shape: no job, step, scope, Environment, checkout or command beyond the two jobs' fixed ones"
pn_refuses "G-shape: a third job" workflow "its workflow holds jobs beside pr-title, private-names .notes., which run outside these requirements" \
  $'jobs:\n' $'jobs:\n  notes:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: echo notes\n'
pn_refuses "G-shape: a step of the edit job's own" pr-title "it does not run exactly its 7 steps" \
  $'    steps:\n' $'    steps:\n      - run: go build ./...\n'
pn_refuses "G-shape: a scope beyond the edit job's" pr-title \
  "its permissions are not actions write and contents, issues and pull-requests read alone" \
  $'      actions: write\n' $'      actions: write\n      checks: write\n'
pn_refuses "G-shape: actions: write on the scan job" private-names "its permissions are not contents, issues and pull-requests read alone" \
  $'      contents: read\n' $'      actions: write\n      contents: read\n'
pn_refuses "G-shape: the edit job on another Environment" pr-title "its environment is not private-names" \
  $'      name: private-names\n' $'      name: release\n'
pn_refuses "G-shape: the edit job's scripts' checkout takes the head" pr-title \
  "step 1, the checkout of main.s commit at trusted/ carries another with: than its fixed one: ref is not in it" \
  $'          path: trusted\n' $'          ref: ${{ github.event.pull_request.head.sha }}\n          path: trusted\n'
pn_refuses "G-shape: the edit job's head checkout takes the branch, not the event's commit" pr-title \
  "step 2, the checkout of the head at candidate/ carries another with: than its fixed one: ref is .*head.ref.*, not .*head.sha" \
  $'          ref: ${{ github.event.pull_request.head.sha }}\n' $'          ref: ${{ github.event.pull_request.head.ref }}\n'
pn_refuses "G-shape: another command in the repair step" pr-title \
  "step 7, the repair of the head.s newest pr-title.yaml row runs .go run ./ci/cmd/other " \
  'go run ./ci/cmd/pr-title-repair' 'go run ./ci/cmd/other'
pn_refuses "G-shape: setup-go by a tag" pr-title \
  "step 6, the setup of Go for the repair uses .actions/setup-go@v6., not actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e" \
  'actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e' 'actions/setup-go@v6'
pn_refuses "G-shape: setup-go under another id" pr-title \
  "step 6, the setup of Go for the repair carries .id: go., not .id: setup-go." \
  $'        id: setup-go\n' $'        id: go\n'
pn_refuses "G-shape: the repair runs where Go was not set up" pr-title \
  "step 7, the repair of the head.s newest pr-title.yaml row carries .if: .{{ always() }}., not .if: .{{ !cancelled() && steps.setup-go.outcome == .success. }}." \
  $'        if: ${{ !cancelled() && steps.setup-go.outcome == \'success\' }}\n' $'        if: ${{ always() }}\n'
pn_refuses "G-shape: a container on the edit job" pr-title "the job carries container, which can change what its steps run" \
  $'    runs-on: ubuntu-24.04\n' $'    runs-on: ubuntu-24.04\n    container: golang:1\n'
pn_refuses "G-shape: the edit job's if: that runs it on every event" pr-title \
  "its if: is not .(github.event.changes.title || github.event.changes.body)." \
  $'    if: (github.event.changes.title || github.event.changes.body)\n' $'    if: always()\n'
from_repo "$trusted_file" g-shape-no-list pr-title "$terms_line$tree_env" "$tree_env" \
  pr-title "$text_env$terms_line" "$text_env" pr-title $'    steps:\n' $'    steps:\n      - run: bun install\n'
check "G-shape: the edit job, reading no list, with a step of its own: exits 1" "$(is "$status" 1)"
check "G-shape: the edit job, reading no list, with a step of its own: says why" \
  "$(contains "$out" "job pr-title: reads no stored secret, but is one of the two jobs of private-names.yaml, which hold their fixed shape on pull_request_target, and it does not run exactly its 7 steps")"

echo "case: bounded edit steps leave Go setup and repair their 6 minutes within the 21-minute job"
from_repo "$trusted_file" edit-limits-as-is
check "edit-limits-as-is: the repository's private-names.yaml, with the edit job's limits: exits 0" "$(is "$status" 0)"
check "either text path at every preceding step's limit leaves both repair limits and 2 minutes" \
  "$(python3 - "$trusted_file" <<'PY'
import sys
import yaml

job = yaml.safe_load(open(sys.argv[1]))["jobs"]["pr-title"]
limits = [step.get("timeout-minutes") for step in job["steps"]]
if len(limits) != 7 or not all(type(limit) is int for limit in limits):
    print("false")
else:
    repair = sum(limits[5:])
    paths = (sum(limits[:3]) + limits[3], limits[0] + limits[4])
    print("true" if type(job.get("timeout-minutes")) is int and
          all(job["timeout-minutes"] - elapsed >= repair + 2 for elapsed in paths) else "false")
PY
)"
pn_refuses "the edit job's step 1 without timeout-minutes" pr-title \
  "step 1, the checkout of main.s commit at trusted/ carries no timeout-minutes:, not .timeout-minutes: 2." \
  $'whose scripts run\n        timeout-minutes: 2\n        uses:' $'whose scripts run\n        uses:'
pn_refuses "the edit job's step 2 with timeout-minutes: 9" pr-title \
  "step 2, the checkout of the head at candidate/ carries .timeout-minutes: 9., not .timeout-minutes: 2." \
  "        if: $same"$'\n        timeout-minutes: 2\n        uses:' \
  "        if: $same"$'\n        timeout-minutes: 9\n        uses:'
pn_refuses "the edit job's step 3 without timeout-minutes" pr-title \
  "step 3, the scan of candidate/ carries no timeout-minutes:, not .timeout-minutes: 2." \
  "        if: $same"$'\n        timeout-minutes: 2\n        env:' "        if: $same"$'\n        env:'
edit_text_keys="        if: \${{ !cancelled() && $same }}"$'\n        timeout-minutes: 7\n        env:\n'
fork_text_if="        if: \${{ !cancelled() && !($same) }}"$'\n'
step_wait=$'          STEP_TIMEOUT_MINUTES: 7 # this step\'s timeout-minutes, for gh-read.sh\'s wait\n'
pn_refuses "the edit job's step 4 without timeout-minutes" pr-title \
  "step 4, the check of the pull request.s text with the list carries no timeout-minutes:, not .timeout-minutes: 7." \
  "$edit_text_keys" "        if: \${{ !cancelled() && $same }}"$'\n        env:\n'
pn_refuses "the edit job's step 4 with timeout-minutes: \"7\", a string and no number" pr-title \
  "step 4, the check of the pull request.s text with the list carries .timeout-minutes: .7.., not .timeout-minutes: 7." \
  "$edit_text_keys" "        if: \${{ !cancelled() && $same }}"$'\n        timeout-minutes: "7"\n        env:\n'
pn_refuses "the edit job's step 5 with timeout-minutes: 9" pr-title \
  "step 5, the public-only check of a fork.s text carries .timeout-minutes: 9., not .timeout-minutes: 7." \
  "$fork_text_if"$'        timeout-minutes: 7\n' "$fork_text_if"$'        timeout-minutes: 9\n'
pn_refuses "the edit job's step 4 without STEP_TIMEOUT_MINUTES" pr-title \
  "step 4, the check of the pull request.s text with the list carries another env: than its fixed one: STEP_TIMEOUT_MINUTES is missing" \
  "$edit_text_keys$step_wait" "$edit_text_keys"
from_repo "$trusted_file" edit-job-limit pr-title $'    timeout-minutes: 21' $'    timeout-minutes: 10' \
  pr-title $'      JOB_TIMEOUT_MINUTES: 21 #' $'      JOB_TIMEOUT_MINUTES: 10 #'
check "edit-job-limit: the edit job with timeout-minutes and JOB_TIMEOUT_MINUTES: 10: exits 1" "$(is "$status" 1)"
check "edit-job-limit: the edit job with timeout-minutes and JOB_TIMEOUT_MINUTES: 10: says why" \
  "$(contains "$out" "job pr-title: names stored secret PRIVATE_NAME_TERMS, and only this job in its fixed shape may read it on pull_request_target, but its timeout-minutes is not the integer 21, which leaves steps 6 and 7 their 6 minutes after the preceding steps. 13, plus 2 minutes for setup and post steps")"
from_repo "$trusted_file" edit-job-limit-string pr-title $'    timeout-minutes: 21' $'    timeout-minutes: "21"' \
  pr-title $'      JOB_TIMEOUT_MINUTES: 21 #' $'      JOB_TIMEOUT_MINUTES: "21" #'
check "edit-job-limit-string: the edit job with timeout-minutes and JOB_TIMEOUT_MINUTES: \"21\": exits 1" "$(is "$status" 1)"
check "edit-job-limit-string: the edit job with timeout-minutes and JOB_TIMEOUT_MINUTES: \"21\": says why" \
  "$(contains "$out" "job pr-title: .*its timeout-minutes is not the integer 21")"
pn_refuses "the scan job's step 4 with timeout-minutes: 7" private-names \
  "step 4, the check of the pull request.s text carries timeout-minutes, which can change what it runs" \
  $'        if: ${{ !cancelled() }}\n' $'        if: ${{ !cancelled() }}\n        timeout-minutes: 7\n'

echo "case: the edit job's Go setup and repair alone carry continue-on-error, each stopping at 3 minutes, so the text check alone decides pr-title"
from_repo "$trusted_file" conclusion-as-is
check "conclusion-as-is: the repository's private-names.yaml, its steps 6 and 7 carrying continue-on-error and timeout-minutes: exits 0" "$(is "$status" 0)"
go_keys=$'        continue-on-error: true\n        timeout-minutes: 3\n        uses: actions/setup-go'
repair_keys=$'        continue-on-error: true\n        timeout-minutes: 3\n        working-directory:'
pn_refuses "the Go setup without continue-on-error" pr-title \
  "step 6, the setup of Go for the repair carries no continue-on-error:, not .continue-on-error: true." \
  "$go_keys" $'        timeout-minutes: 3\n        uses: actions/setup-go'
pn_refuses "the Go setup without timeout-minutes" pr-title \
  "step 6, the setup of Go for the repair carries no timeout-minutes:, not .timeout-minutes: 3." \
  "$go_keys" $'        continue-on-error: true\n        uses: actions/setup-go'
pn_refuses "the repair without continue-on-error" pr-title \
  "step 7, the repair of the head.s newest pr-title.yaml row carries no continue-on-error:, not .continue-on-error: true." \
  "$repair_keys" $'        timeout-minutes: 3\n        working-directory:'
pn_refuses "the repair with continue-on-error: false" pr-title \
  "step 7, the repair of the head.s newest pr-title.yaml row carries .continue-on-error: false., not .continue-on-error: true." \
  "$repair_keys" $'        continue-on-error: false\n        timeout-minutes: 3\n        working-directory:'
pn_refuses "the repair with continue-on-error: 1, a number and no boolean" pr-title \
  "step 7, the repair of the head.s newest pr-title.yaml row carries .continue-on-error: 1., not .continue-on-error: true." \
  "$repair_keys" $'        continue-on-error: 1\n        timeout-minutes: 3\n        working-directory:'
pn_refuses "the repair with timeout-minutes: 9" pr-title \
  "step 7, the repair of the head.s newest pr-title.yaml row carries .timeout-minutes: 9., not .timeout-minutes: 3." \
  "$repair_keys" $'        continue-on-error: true\n        timeout-minutes: 9\n        working-directory:'
pn_refuses "the repair with timeout-minutes: \"3\", a string and no number" pr-title \
  "step 7, the repair of the head.s newest pr-title.yaml row carries .timeout-minutes: .3.., not .timeout-minutes: 3." \
  "$repair_keys" $'        continue-on-error: true\n        timeout-minutes: "3"\n        working-directory:'
pn_refuses "the edit job's text check with the list carries continue-on-error" pr-title \
  "step 4, the check of the pull request.s text with the list carries continue-on-error, which would let the job succeed where this step fails" \
  "        if: \${{ !cancelled() && $same }}"$'\n' "        if: \${{ !cancelled() && $same }}"$'\n        continue-on-error: true\n'
pn_refuses "the scan job's scan of candidate/ carries continue-on-error" private-names \
  "step 3, the scan of candidate/ carries continue-on-error, which would let the job succeed where this step fails" \
  "$tree_env" "$tree_env"$'        continue-on-error: true\n'

echo "case: rule 20 holds the source guard's boundaries and no new value"
# The source guard took any commit of actions/checkout, the Environment by its name, the triggers by
# their event names, and no run name, concurrency, step name or scan job timeout: each of these
# changes passes.
from_repo "$trusted_file" trusted-other-checkout private-names \
  $'whose scripts run\n        uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1' \
  $'whose scripts run\n        uses: actions/checkout@0123456789abcdef0123456789abcdef01234567'
check "the scripts' checkout at another commit of actions/checkout: exits 0" "$(is "$status" 0)"
from_repo "$trusted_file" trusted-plain-environment pr-title \
  $'    environment:\n      name: private-names\n      deployment: false\n' $'    environment: private-names\n'
check "the edit job's Environment by its plain name: exits 0" "$(is "$status" 0)"
from_repo "$trusted_file" trusted-scan-timeout private-names $'    timeout-minutes: 10\n' $'    timeout-minutes: 15\n' \
  private-names $'      JOB_TIMEOUT_MINUTES: 10 #' $'      JOB_TIMEOUT_MINUTES: 15 #'
check "the scan job's timeout at 15 minutes, mirrored: exits 0" "$(is "$status" 0)"
from_repo "$trusted_file" trusted-types workflow $'    types: [opened, synchronize, reopened, ready_for_review, edited]\n' \
  $'    types: [opened, synchronize, reopened, edited]\n' private-names \
  $'      - name: Check out main\'s commit, whose scripts run\n' $'      - name: Check out main\'s tree\n'
check "the trigger's types and a step's name changed: exits 0" "$(is "$status" 0)"

echo "case: G-handler: the completion handler of old pr-title.yaml rows holds its fixed shape, though it names no secret"
check "G-handler: the repository holds .github/workflows/pr-title-repair.yaml" "$(is "$([ -f "$handler_file" ] && echo yes)" yes)"
from_repo "$handler_file" g-handler-as-is
check "g-handler-as-is: the handler as it is: exits 0" "$(is "$status" 0)"
check "g-handler-as-is: says rule 20 read the handler" \
  "$(has "$out" "rule 20: .github/workflows/pr-title-repair.yaml holds its fixed shape")"
# handler_refuses <label> <where> <the reason, a regex> <old> <new>: one change of the handler, which
# the check refuses naming that reason as the handler's first unmet requirement.
handler_n=0
handler_refuses() {
  handler_n=$((handler_n + 1))
  from_repo "$handler_file" "g-handler-$handler_n" "$2" "$4" "$5"
  check "$1: exits 1" "$(is "$status" 1)"
  check "$1: says why" "$(contains "$out" "pr-title-repair.yaml: the completion handler of old pr-title.yaml rows holds its fixed trigger, condition, permissions and steps, but $3")"
}
trigger_said="its trigger is not workflow_run alone, on the completion of the PR Title workflow alone"
handler_refuses "G-handler: another workflow's completions" workflow "$trigger_said" \
  $'    workflows: [PR Title]\n' $'    workflows: [PR Title, CI]\n'
handler_refuses "G-handler: another trigger source beside workflow_run" workflow "$trigger_said" \
  $'on:\n  workflow_run:\n' $'on:\n  pull_request:\n  workflow_run:\n'
handler_refuses "G-handler: a run's request as well as its completion" workflow "$trigger_said" \
  $'    types: [completed]\n' $'    types: [completed, requested]\n'
handler_refuses "G-handler: another conclusion" repair "its if: is not .github.event.workflow_run.conclusion == 'failure' " \
  $'== \'cancelled\'\n' $'== \'cancelled\' || github.event.workflow_run.conclusion == \'success\'\n'
handler_refuses "G-handler: an extra scope" repair "its permissions are not actions write, contents read and pull-requests read alone" \
  $'      pull-requests: read\n' $'      pull-requests: read\n      checks: write\n'
handler_refuses "G-handler: a write scope for a read" repair "its permissions are not actions write, contents read and pull-requests read alone" \
  $'      contents: read\n' $'      contents: write\n'
handler_refuses "G-handler: the workflow's own scopes" workflow "its workflow.s permissions are not {}" \
  $'permissions: {}\n' $'permissions:\n  actions: write\n'
handler_refuses "G-handler: a secret" repair "it names stored secret DEPLOY_KEY, and it reads none" \
  $'          LEGACY_RUN_ID: ${{ github.event.workflow_run.id }}\n' \
  $'          LEGACY_RUN_ID: ${{ github.event.workflow_run.id }}\n          KEY: ${{ secrets.DEPLOY_KEY }}\n'
handler_refuses "G-handler: an extra step" repair "it does not run exactly its 3 steps" \
  $'    steps:\n' $'    steps:\n      - run: echo hello\n'
handler_refuses "G-handler: a second job" workflow "its jobs are other, repair, not the one job repair" \
  $'jobs:\n' $'jobs:\n  other:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: echo hello\n'
handler_refuses "G-handler: a checkout of the run's head" repair \
  "step 1, the checkout of main.s commit at trusted/ carries another with: than its fixed one: ref is not in it" \
  $'          path: trusted\n' $'          ref: ${{ github.event.workflow_run.head_sha }}\n          path: trusted\n'
handler_refuses "G-handler: Go set up from a head's tools module" repair \
  "step 2, the setup of Go for the repair carries another with: than its fixed one: go-version-file is candidate/tools/go.mod, not trusted/tools/go.mod" \
  $'          go-version-file: trusted/tools/go.mod\n' $'          go-version-file: candidate/tools/go.mod\n'
handler_refuses "G-handler: the event's text in the command" repair \
  'step 3, the completion repair runs .go run ./ci/cmd/pr-title-repair completion repair --repo "$GITHUB_REPOSITORY" --run "${{ github.event.workflow_run.id }}" --apply., not ' \
  '--run "$LEGACY_RUN_ID"' '--run "${{ github.event.workflow_run.id }}"'
handler_refuses "G-handler: the helper built from a head's tools" repair \
  "step 3, the completion repair carries .working-directory: candidate/tools., not .working-directory: trusted/tools." \
  $'        working-directory: trusted/tools\n' $'        working-directory: candidate/tools\n'
handler_refuses "G-handler: a runner of its own" repair "it runs on self-hosted, not a GitHub-hosted runner" \
  $'    runs-on: ubuntu-24.04\n' $'    runs-on: self-hosted\n'
handler_refuses "G-handler: a long timeout" repair "its timeout-minutes is 360, not a whole number from 1 to 10" \
  $'    timeout-minutes: 10\n' $'    timeout-minutes: 360\n'
handler_refuses "G-handler: a job env" repair "the job carries env, which can change what its steps run" \
  $'    timeout-minutes: 10\n' $'    timeout-minutes: 10\n    env:\n      BASH_ENV: x\n'

echo "case: G-handler: a stored secret's name, in each spelling GitHub reads, where the handler reads none"
# Each spelling of the source guard's cases, written in the handler's workflow name, which its
# shape leaves free: the rule reads it as GitHub does, by dot, by index, in any case and whole,
# and ends an expression only at a }} outside a quoted string.
spellings=(
  "secrets.DEPLOY_KEY@DEPLOY_KEY" "secrets['DEPLOY_KEY']@DEPLOY_KEY" 'secrets["DEPLOY_KEY"]@DEPLOY_KEY'
  "secrets.deploy_key@DEPLOY_KEY" "SECRETS.PRIVATE_NAME_TERMS@PRIVATE_NAME_TERMS" "secrets . DEPLOY_KEY@DEPLOY_KEY"
  "toJSON(secrets)@<the whole secrets context or a computed name>"
  "secrets[inputs.name]@<the whole secrets context or a computed name>"
  "format('{0}', secrets)@<the whole secrets context or a computed name>"
  "format('}}{0}', secrets.DEPLOY_KEY)@DEPLOY_KEY" "format('it''s }}', secrets.DEPLOY_KEY)@DEPLOY_KEY"
)
spelling_n=0
for spelling in "${spellings[@]}"; do
  spelling_n=$((spelling_n + 1))
  expression=${spelling%@*} named=${spelling##*@}
  from_repo "$handler_file" "g-handler-spelling-$spelling_n" workflow $'name: PR Title repair\n' "name: PR Title repair \${{ $expression }}"$'\n'
  check "G-handler: $expression in its name: exits 1, naming $named" \
    "$(is "$status:$(has "$out" "but it names stored secret $named, and it reads none")" 1:true)"
done
# The generated token, a string literal, a comment and a step whose id is secrets name no stored
# secret.
controls=(
  "secrets.GITHUB_TOKEN" "secrets['github_token']" "github.token" "format('secrets.{0}', 'DEPLOY_KEY')"
  "steps.secrets.outputs.value"
)
for expression in "${controls[@]}"; do
  spelling_n=$((spelling_n + 1))
  from_repo "$handler_file" "g-handler-spelling-$spelling_n" workflow $'name: PR Title repair\n' "name: PR Title repair \${{ $expression }}"$'\n'
  check "G-handler: $expression in its name, no stored secret: exits 0" "$(is "$status" 0)"
done
from_repo "$handler_file" g-handler-comment workflow $'permissions: {}\n' $'# ${{ secrets.DEPLOY_KEY }}\npermissions: {}\n'
check "G-handler: secrets.DEPLOY_KEY in a comment: exits 0" "$(is "$status" 0)"

echo "case: a tree that holds neither private-name workflow is held to neither, and says so"
root=$(bare_fixture private-names-absent)
run_check "$root"
check "no private-names.yaml and no pr-title-repair.yaml: exits 0" "$(is "$status" 0)"
check "and says rule 20 read neither" \
  "$(has "$out" "rule 20 read neither .github/workflows/private-names.yaml nor .github/workflows/pr-title-repair.yaml")"

summary "rules 12 to 20 and 30 of check-workflow-files.sh"
