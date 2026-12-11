#!/usr/bin/env bash
# Tests for rules 12 to 19 of `check-workflow-files.sh`, the rules of `ci_workflow_rules.py` that
# hold ci.yaml's router and the workflows beside it: no push condition in a job or step condition of
# ci.yaml or a file only ci.yaml calls (12), the re-run term in every job's `if:` (13), the cache
# key and path
# pairs between the fill workflows and every restore (14), no merge-group workflow but ci.yaml
# (15), the job shapes ci-ok's accounting reads, and the verdict jobs' cancellation condition (16),
# the browser-binaries fill's texts (17), the go test lines of a job that runs the results action
# (18) and the results workflows (19).
#
# Rule 17's cases are written for the table the rule holds itself. Each case builds a miniature
# repository under a temporary directory, the router fixture() writes, and runs the real
# check-workflow-files.sh in it, so the script under test is the file CI runs; the check's own
# rules 1 to 11 hold the fixture too, and it passes them. The boundary harnesses are described
# in .github/ci-notes/README.md.
#
# Rule 17's executable-go rows are SemanticCase data read in process, through the real modules:
# each row gives what the raw parser (shell_commands.commands_of, which raises a typed refusal),
# go_lines (which raises too) and check_binaries_fill (which annotates, over a miniature workflow
# with a job of the row's own and the table as its argument) must each return. Every row and
# reader is judged on its own, and one structured record names each failure.
#
# It needs python3 with PyYAML, and jq, which rule 16 runs ci-ok-classes.jq with.
#
# Run from anywhere: .github/scripts/ci-workflow-rules.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# fixture <name>: a router, ci.yaml with the shape its rules read - the changes job with the ref
# step and the output ref_is_main, the jobs app, image (a pull request's alone) and lint, each
# ending with the ci-ok report, and pr-title, private-names and ci-ok, the jobs main's ruleset
# requires - with check-workflow-files.sh and ci-ok-classes.jq linked in. Echoes the fixture root.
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
    if: needs.changes.outputs.app == 'true' && (github.event_name != 'merge_group' || github.run_attempt == '1')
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
    if: github.event_name == 'pull_request' && needs.changes.outputs.image == 'true' && (github.event_name != 'merge_group' || github.run_attempt == '1')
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
    if: ${{ !github.event.pull_request.draft }}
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
    if: ${{ !cancelled() }}
    runs-on: ubuntu-24.04
    steps:
      - name: Judge every job of this run
        run: echo verdict
      - name: Set every other ci-ok on this head to this job's conclusion
        if: ${{ always() && !(github.event_name == 'workflow_dispatch' && needs.changes.outputs.ref_is_main != 'true') && !(steps.verdict.outcome == 'failure' && github.event_name == 'merge_group' && github.run_attempt == '1') }}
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
# and 16 hold this job to both, as they hold the real dispatch-browser job that calls
# dispatch-browser.yaml.
calls_workflow() {
  local root=$1
  replace "$root/.github/workflows/ci.yaml" "      image: \${{ steps.select.outputs.image }}" \
    $'      image: ${{ steps.select.outputs.image }}\n      suite: ${{ steps.select.outputs.suite }}'
  replace "$root/.github/workflows/ci.yaml" "    needs: [changes, app, image, lint]" \
    "    needs: [changes, app, image, lint, suite]"
  cat >> "$root/.github/workflows/ci.yaml" <<'YAML'
  suite:
    needs: changes
    if: needs.changes.outputs.suite == 'true' && (github.event_name != 'merge_group' || github.run_attempt == '1')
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
replace "$root/.github/workflows/ci.yaml" "    if: needs.changes.outputs.app == 'true' && (github.event_name != 'merge_group' || github.run_attempt == '1')" \
  "    if: needs.changes.outputs.app == 'true'"
run_check "$root"
check "holds it to no rule of the router: the app job's missing re-run term passes" \
  "$(is "$(contains "$out" "job app's if: has no")" false)"

echo "case: a job joins ci-ok's classes by its if: alone"
# The fixture writes no list of the classes: ci-ok-classes.jq reads app and image off their if:s,
# each selected by its own output, and lint and changes as the jobs that run on every change.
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

echo "case: a job whose if: tests two outputs of changes"
# ci-ok.sh judges a job by the one output that selects it, so a second one leaves it in no class.
root=$(fixture ci-ok-two-outputs)
replace "$root/.github/workflows/ci.yaml" "    if: needs.changes.outputs.app == 'true' && " \
  "    if: (needs.changes.outputs.app == 'true' || needs.changes.outputs.site == 'true') && "
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the job and both outputs" \
  "$(contains "$out" "job app's if: tests 2 outputs of changes (app, site), so ci-ok cannot say which one selects it and ci-ok.sh fails its result; gate it on one")"

echo "case: a job whose if: tests one output for 'true' and another for not 'true'"
# The second output skips the job on a run that selects both, where ci-ok, which reads the job as
# selected by the first, fails its skip: a job with such a term must be named in CI_OK_EXEMPT,
# outside ci-ok's accounting.
root=$(fixture ci-ok-not-true-beside)
replace "$root/.github/workflows/ci.yaml" "    if: needs.changes.outputs.app == 'true' && " \
  "    if: needs.changes.outputs.app == 'true' && needs.changes.outputs.image != 'true' && "
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the job and both outputs" \
  "$(contains "$out" "job app's if: tests 2 outputs of changes (app, image), so ci-ok cannot say which one selects it and ci-ok.sh fails its result; gate it on one")"

echo "case: a job whose if: tests one output for not 'true' and none for 'true'"
# The term skips the job on exactly the runs that output selects, so ci-ok, reading the job as
# selected by it or as running on every change, fails that skip: the job is in no class.
root=$(fixture ci-ok-not-true-alone)
replace "$root/.github/workflows/ci.yaml" "  lint:
    needs: changes
    if: (github.event_name" "  lint:
    needs: changes
    if: needs.changes.outputs.image != 'true' && (github.event_name"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the job, the output and the way out" \
  "$(contains "$out" "job lint's if: tests output image of changes for not 'true', which skips the job on a run that output selects, so ci-ok cannot judge it by a class and ci-ok.sh fails its result; gate it on an output tested for 'true', or name it in CI_OK_EXEMPT")"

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
  "    if: needs.changes.outputs.app == 'true' && (github.event_name != 'merge_group' || github.run_attempt == '1')" \
  "    if: needs.changes.outputs.app == 'true'"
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
reconcile_if="\${{ always() && !(github.event_name == 'workflow_dispatch' && needs.changes.outputs.ref_is_main != 'true') && !(steps.verdict.outcome == 'failure' && github.event_name == 'merge_group' && github.run_attempt == '1') }}"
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

echo "case: a ci-ok carrier whose job condition calls always() is refused, whatever its case or spacing"
n=0
for given in 'always()' 'AlWaYs ( )'; do
  n=$((n + 1))
  root=$(fixture "ci-ok-cancel-always-$n")
  replace "$root/.github/workflows/ci.yaml" '    if: ${{ !cancelled() }}' "    if: \${{ $given }}"
  run_check "$root"
  check "$given: the carrier is refused, naming its name and the always() call" \
    "$(is "$status $(has "$out" "job ci-ok can carry ci-ok (\`name: $ciok_name\`) and its \`if:\` calls \`always()\`")" '1 true')"
done

echo "case: a carrier named by its default job ID cannot keep always()"
root=$(fixture ci-ok-cancel-default-name)
replace "$root/.github/workflows/ci.yaml" "    name: $ciok_name"$'\n' ""
replace "$root/.github/workflows/ci.yaml" '    if: ${{ !cancelled() }}' '    if: ${{ always() }}'
run_check "$root"
check "the default-named carrier is refused for its condition, apart from any refusal of its name" \
  "$(is "$status $(has "$out" 'job ci-ok can carry ci-ok (`name: ci-ok`) and its `if:` calls `always()`')" '1 true')"

echo "case: an extra job that can be named ci-ok, plainly or by an expression literal, cannot keep always()"
for form in plain expression; do
  root=$(fixture "ci-ok-cancel-extra-$form")
  named=ci-ok
  if [ "$form" = expression ]; then
    named="\${{ github.event_name == 'merge_group' && 'ci-ok' || 'image' }}"
  fi
  replace "$root/.github/workflows/ci.yaml" $'\n  image:\n' $'\n  image:\n'"    name: $named"$'\n'
  replace "$root/.github/workflows/ci.yaml" \
    "    if: github.event_name == 'pull_request' && needs.changes.outputs.image == 'true'" \
    "    if: always() && github.event_name == 'pull_request' && needs.changes.outputs.image == 'true'"
  run_check "$root"
  check "the $form carrier is refused for its condition, apart from the refusal of its duplicate name" \
    "$(is "$status $(has "$out" "job image can carry ci-ok (\`name: $named\`) and its \`if:\` calls \`always()\`")" '1 true')"
done

echo "case: always() in a quoted string, a job no carrier names or a step condition is allowed"
root=$(fixture ci-ok-cancel-boundaries)
replace "$root/.github/workflows/ci.yaml" '    if: ${{ !cancelled() }}' \
  "    if: \${{ !cancelled() && 'always()' != '' && 'it''s AlWaYs ( )' != '' }}"
replace "$root/.github/workflows/ci.yaml" \
  "    if: github.event_name == 'pull_request' && needs.changes.outputs.image == 'true'" \
  "    if: always() && github.event_name == 'pull_request' && needs.changes.outputs.image == 'true'"
run_check "$root"
check "the strings, the other job's condition and the step conditions pass" "$(is "$status" 0)"

echo "case: the verdict job's reconcile step runs on a dispatch of another ref, or after the hold"
# On a dispatch of another ref every other ci-ok of the head is a pull request's or the queue's,
# and the step would set each posted one to that run's verdict; `if: always()` alone runs the step
# there, and the expression's comparison of github.ref reads refs/heads/Main as main. The third
# shape runs the step on a merge group's first attempt whose verdict failed too, after the hold
# step, which must end the job so its check run concludes the moment the group is the front.
n=0
for given in "always()" "\${{ always() && !(github.event_name == 'workflow_dispatch' && github.ref != 'refs/heads/main') }}" \
  "\${{ always() && (github.event_name != 'workflow_dispatch' || needs.changes.outputs.ref_is_main == 'true') }}"; do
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
deep_if="\${{ always() && !($limited_dispatch) && !(steps.verdict.outcome == 'failure' && github.event_name == 'merge_group' && github.run_attempt == '1') }}"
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
replace "$root/.github/workflows/ci.yaml" \
  "    if: \${{ !github.event.pull_request.draft }}" \
  "    if: (github.event_name != 'merge_group' || github.run_attempt == '1')"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "says a skipped required check passes" \
  "$(contains "$out" "job pr-title is named for a check main's ruleset requires and its if: holds a term that skips it on a re-run attempt of a merge-group run")"

echo "case: pr-title skipped on a dispatch, so its check run carries the name expression's text"
# The shape this rule refuses: a dispatched run skipped pr-title, and GitHub, which evaluates a
# skipped job's name nowhere, named its check run by the expression's literal text.
root=$(fixture pr-title-skips-dispatch)
replace "$root/.github/workflows/ci.yaml" \
  "    if: \${{ !github.event.pull_request.draft }}" \
  "    if: \${{ !github.event.pull_request.draft && (github.event_name == 'pull_request' || github.event_name == 'merge_group') }}"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the if: it must carry and why" \
  "$(contains "$out" "job pr-title carries \`if: \${{ !github.event.pull_request.draft && (github.event_name == 'pull_request' || github.event_name == 'merge_group') }}\`: give it \`if: \${{ !github.event.pull_request.draft }}\`, so that it runs on a dispatch too")"

echo "case: the verdict job holding the re-run term"
root=$(fixture ci-ok-rerun-guard)
replace "$root/.github/workflows/ci.yaml" "    if: \${{ !cancelled() }}" \
  "    if: \${{ !cancelled() && (github.event_name != 'merge_group' || github.run_attempt == '1') }}"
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
replace "$root/.github/workflows/ci.yaml" $'  pr-title:\n'"    name: $prtitle_name"$'\n    if: ${{ !github.event.pull_request.draft }}\n    runs-on: ubuntu-24.04\n    steps:\n      - name: Check the pull request\'s text\n        run: echo text\n' ""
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
replace "$root/.github/workflows/ci.yaml" $'\n  ci-ok:\n    name: '"$ciok_name"$'\n    needs: [changes, app, image, lint]\n    if: ${{ !cancelled() }}\n    runs-on: ubuntu-24.04\n    steps:\n      - name: Judge every job of this run\n        run: echo verdict\n      - name: Set every other ci-ok on this head to this job\'s conclusion\n        if: '"$reconcile_if"$'\n        run: echo reconcile' ""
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
replace "$root/.github/workflows/ci.yaml" "    if: needs.changes.outputs.app == 'true' &&" \
  "    if: needs.changes.outputs.app == 'true' && github.ref != 'refs/heads/main' &&"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the job and the comparison" \
  "$(contains "$out" "job app has \`if: needs.changes.outputs.app == 'true' && github.ref != 'refs/heads/main' && (github.event_name != 'merge_group' || github.run_attempt == '1')\`, which tests \`github.ref != 'refs/heads/main'\`")"

echo "case: github.ref_name, and github.ref outside such a comparison, are no push gate"
root=$(fixture push-gate-free)
replace "$root/.github/workflows/ci.yaml" "    if: needs.changes.outputs.app == 'true' &&" \
  "    if: needs.changes.outputs.app == 'true' && github.ref_name != 'main' && !startsWith(github.ref, 'refs/heads/gh-readonly-queue/') &&"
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

echo "case: a family ci-caches.yaml fills that ci.yaml and the workflows it calls restore nowhere"
root=$(fixture cache-unrestored)
cache_workflow "$root"
replace "$root/.github/workflows/ci.yaml" 'key: go-app-${{ runner.os }}' 'key: go-other-${{ runner.os }}'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the family nothing restores" \
  "$(contains "$out" 'job fill saves cache family go-app, which no actions/cache/restore of .github/workflows/ci.yaml or of a workflow it calls reads')"

# changes_cache_workflow <root>: cache_workflow's shape with the second fill workflow,
# ci-caches-changes.yaml, which alone saves the family go-changes, under the key ci.yaml's second
# restore names followed by the commit, as that workflow saves changes-git. Rule 14 reads every
# fill workflow's saves (CACHE_WORKFLOWS), so a drift of this one is refused naming its file.
changes_cache_workflow() {
  cache_workflow "$1"
  cat > "$1/.github/workflows/ci-caches-changes.yaml" <<'YAML'
name: CI caches (changes job)
on:
  push:
    branches: [main]
jobs:
  fill:
    runs-on: ubuntu-24.04
    steps:
      - uses: actions/cache/save@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0
        with:
          path: .git
          key: go-changes-${{ runner.os }}-${{ github.sha }}
YAML
  replace "$1/.github/workflows/ci.yaml" "      - name: Test the app" \
    $'      - uses: actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0\n        with:\n          path: .git\n          key: go-changes-${{ runner.os }}\n      - name: Test the app'
}

echo "case: a family only ci-caches-changes.yaml saves, under the key and path ci.yaml restores"
root=$(fixture cache-changes-round-trip)
changes_cache_workflow "$root"
run_check "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: a save of ci-caches-changes.yaml whose key drifted from the key ci.yaml restores"
root=$(fixture cache-changes-key-drift)
changes_cache_workflow "$root"
replace "$root/.github/workflows/ci-caches-changes.yaml" 'key: go-changes-${{ runner.os }}-${{ github.sha }}' \
  'key: go-changes-${{ runner.arch }}-${{ github.sha }}'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the file, the family and both keys" \
  "$(contains "$out" '::error file=.github/workflows/ci-caches-changes.yaml::job fill saves family go-changes under key .*runner.arch.*, but job app of .github/workflows/ci.yaml restores it under ')"

echo "case: a save of ci-caches-changes.yaml whose path drifted from the path ci.yaml restores"
root=$(fixture cache-changes-path-drift)
changes_cache_workflow "$root"
replace "$root/.github/workflows/ci-caches-changes.yaml" '          path: .git' '          path: .git2'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the file, the family and both paths" \
  "$(contains "$out" '::error file=.github/workflows/ci-caches-changes.yaml::job fill saves family go-changes from .git2, but job app of .github/workflows/ci.yaml restores it into .git:')"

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
root=$(fixture cache-release-only)
cache_workflow "$root"
release_restore "$root" 'go-app-${{ runner.os }}'
replace "$root/.github/workflows/ci.yaml" 'key: go-app-${{ runner.os }}' 'key: go-other-${{ runner.os }}'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "still names the family ci.yaml restores nowhere" \
  "$(contains "$out" 'job fill saves cache family go-app, which no actions/cache/restore of .github/workflows/ci.yaml or of a workflow it calls reads')"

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

# The same hazard with the two saves in two fill workflows: rule 14 reads the saves of every one
# (CACHE_WORKFLOWS), and the bare entry wins every restore whichever file saved it.
echo "case: a family ci-caches.yaml saves without the commit and ci-caches-changes.yaml saves under it"
root=$(fixture cache-both-across-files)
cache_workflow "$root"
cat > "$root/.github/workflows/ci-caches-changes.yaml" <<'YAML'
name: CI caches (changes job)
on:
  push:
    branches: [main]
jobs:
  fill:
    runs-on: ubuntu-24.04
    steps:
      - uses: actions/cache/save@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0
        with:
          path: |
            ~/go/pkg/mod
            ~/.cache/go-build
          key: go-app-${{ runner.os }}-${{ github.sha }}
YAML
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the family and both files" \
  "$(contains "$out" "::error file=.github/workflows/ci-caches.yaml::family go-app is saved both under \`-\\\${{ github.sha }}\` (in .github/workflows/ci-caches-changes.yaml) and without it (in .github/workflows/ci-caches.yaml)")"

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

# A job of ci.yaml that calls a local workflow gives it its steps, cache steps among them: the
# real dispatch-browser job restores go-browser-binaries, go-envoy and go-envoy-test in the
# binaries, multiprocess, embedder and visual jobs of dispatch-browser.yaml. So the rule reads those jobs' restores as it
# reads ci.yaml's own, and names the file that holds them. Read over ci.yaml alone, the fill below
# would be a family nothing restores.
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
check "names the family nothing of ci.yaml's run restores" \
  "$(contains "$out" 'saves cache family bazel-repository, which no actions/cache/restore of .github/workflows/ci.yaml or of a workflow it calls reads')"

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

# dynamic_action_fill <root>: both jobs' disk caches are filled from the same matrix producer
# ci-caches.yaml runs, over the fixture's real workflow units. Neither producer verb runs Bazel.
dynamic_action_fill() {
  second_action_call "$1"
  mkdir -p "$1/bazel"
  for file in cache-fill.sh bazel-select.sh bazel_patterns.py; do
    ln -s "$script_dir/../../bazel/$file" "$1/bazel/$file"
  done
  for job in app image; do
    replace "$1/.github/workflows/ci.yaml" $'\n  '"$job:"$'\n' \
      $'\n  '"$job:"$'\n    env:\n      BAZEL_UNIT: '"$job/test"$'\n      BAZEL_TARGETS: //mod:app_test\n'
  done
  replace "$1/.github/workflows/ci-caches.yaml" $'  bazel:\n    runs-on: ubuntu-24.04' \
    $'  bazel:\n    needs: bazel-units\n    strategy:\n      matrix:\n        include: ${{ fromJSON(needs.bazel-units.outputs.matrix) }}\n    runs-on: ubuntu-24.04'
  replace "$1/.github/workflows/ci-caches.yaml" \
    $'  bazel:\n    needs: bazel-units\n    strategy:\n      matrix:\n        include: ${{ fromJSON(needs.bazel-units.outputs.matrix) }}\n    runs-on: ubuntu-24.04\n    steps:\n      - uses: ./.github/actions/setup-bazel\n        with:\n          job: app' \
    $'  bazel:\n    needs: bazel-units\n    strategy:\n      matrix:\n        include: ${{ fromJSON(needs.bazel-units.outputs.matrix) }}\n    runs-on: ubuntu-24.04\n    steps:\n      - uses: ./.github/actions/setup-bazel\n        with:\n          job: ${{ matrix.job }}'
  replace "$1/.github/workflows/ci-caches.yaml" \
    '[app]-${{ github.sha }}' '[${{ matrix.job }}]-${{ github.sha }}'
  cat >> "$1/.github/workflows/ci-caches.yaml" <<'YAML'
  bazel-units:
    runs-on: ubuntu-24.04
    outputs:
      matrix: ${{ steps.units.outputs.matrix }}
    steps:
      - id: units
        run: |
          echo "matrix=$(bazel/cache-fill.sh matrix)" >> "$GITHUB_OUTPUT"
YAML
}

echo "case: the dynamic fill resolves each matrix input through the existing unit producer"
root=$(fixture cache-action-dynamic-matrix)
dynamic_action_fill "$root"
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "names no cache-key problem" "$(is "$(contains "$out" '::error.*bazel-disk')" false)"

echo "case: a job absent from the producer's matrix has no matching fill"
root=$(fixture cache-action-dynamic-missing)
dynamic_action_fill "$root"
replace "$root/.github/workflows/ci.yaml" $'    env:\n      BAZEL_UNIT: image/test\n      BAZEL_TARGETS: //mod:app_test\n' ''
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the unserved job's own key" \
  "$(contains "$out" 'job image restores cache family bazel-disk.*\[image].*but no save of a fill workflow')"

echo "case: a failed unit producer is a refused cache-matrix read, never an empty passing matrix"
root=$(fixture cache-action-dynamic-refused)
dynamic_action_fill "$root"
replace "$root/.github/workflows/ci.yaml" $'  image:\n    env:\n      BAZEL_UNIT: image/test\n      BAZEL_TARGETS: //mod:app_test' \
  $'  image:\n    env:\n      BAZEL_UNIT: not-a-unit\n      BAZEL_TARGETS: //mod:app_test'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the existing producer and its failed read" \
  "$(contains "$out" 'file=bazel/bazel-select\.sh::cannot read repository input: units: .*the units cannot be read')"

echo "case: native matrix axes, excludes and includes keep each input's own key"
root=$(fixture cache-action-native-matrix)
dynamic_action_fill "$root"
replace "$root/.github/workflows/ci-caches.yaml" \
  '        include: ${{ fromJSON(needs.bazel-units.outputs.matrix) }}' \
  $'        job: [app, image]\n        exclude: [{job: image}]\n        include: [{job: image}]'
run_check "$root"
check "the included job has its own fill" "$(is "$status" 0)"
replace "$root/.github/workflows/ci-caches.yaml" '        include: [{job: image}]' ''
run_check "$root"
check "an excluded job with no include is unserved" "$(is "$status" 1)"
check "names image, not app" "$(contains "$out" 'job image restores cache family bazel-disk.*but no save')"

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
# action the rule cannot read; a setup-go with `cache: false`, which saves none and passes; a
# remote action whose owner and repository are not in lower case, which GitHub reads as the same
# action, in go-checks and in a step of a local action whose path, in mixed case, is read as
# written; each part of formal-models' corpus-save the rule holds; and an `if:` of corpus-save on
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
results_refused "a cache save in go-checks whose owner and repository are not in lower case" \
  "$refused_at job go-checks step save saves a cache (actions/cache/save): rule 19 (c)" \
  "$(results_step checks)" \
  $'      - id: save\n        uses: Actions/Cache/save@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0\n        with:\n          path: ~/go/pkg/mod\n          key: go-envoy-test-x\n'"$(results_step checks)"
mkdir -p "$root/.github/actions/Saver"
cat > "$root/.github/actions/Saver/action.yml" <<'YAML'
name: Saver
description: A local action at a path in mixed case, one of whose steps sets up Go with its cache.
runs:
  using: composite
  steps:
    - name: Set up Go
      uses: Actions/Setup-Go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e # v7.0.0
      with:
        go-version-file: mod/go.mod
YAML
results_refused "a local action at a mixed-case path whose step sets up Go under an owner and repository not in lower case" \
  "$refused_at job go-checks step saver saves a cache (./.github/actions/Saver, whose step Set up Go saves one: actions/setup-go, whose cache input is not false): rule 19 (c)" \
  "$(results_step checks)" $'      - id: saver\n        uses: ./.github/actions/Saver\n'"$(results_step checks)"
rm -r "$root/.github/actions/Saver"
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
# (d) In either file, and after a `}}` inside a quoted string, which ends no expression.
results_refused "a vars expression" "$refused_at job go-checks step checks's env.LEVEL reads the vars context in \`vars.LEVEL\`: rule 19 (d)" \
  "$(results_step checks)" "$(results_step checks)"$'\n        env:\n          LEVEL: ${{ vars.LEVEL }}'
caller_refused "a vars expression in the caller" \
  "$caller_refused_at's env.LEVEL reads the vars context in \`vars.LEVEL\`: rule 19 (d)" \
  $'\njobs:\n' $'\nenv:\n  LEVEL: ${{ vars.LEVEL }}\njobs:\n'
results_refused "a vars read after a }} inside a quoted string" \
  "$refused_at job go-checks step checks's env.LEVEL reads the vars context in \`format('}}{0}', vars.LEVEL)\`: rule 19 (d)" \
  "$(results_step checks)" "$(results_step checks)"$'\n        env:\n          LEVEL: ${{ format(\'}}{0}\', vars.LEVEL) }}'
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
# (q) In either file: a read of the secrets context, in a step's env and in the caller's, in
# another spelling in a step's name, and after a `}}` inside a quoted string that holds a quote
# written twice, which ends no expression; and, with (d), vars and secrets as a quoted string's
# text, which reads no context and passes; `id-token: write` in a job and in the file's
# permissions of each file, and write-all in a job; and a step of the Tailscale action and of the
# results action.
results_refused "a secrets. expression in ci-results.yaml" \
  "$refused_at job go-checks step tests's env.CONFIG reads the secrets context in \`secrets.CONFIG\`: rule 19 (q)" \
  '        run: go -C "$dir" test' $'        env:\n          CONFIG: ${{ secrets.CONFIG }}\n        run: go -C "$dir" test'
caller_refused "a secrets. expression in the caller" \
  "$caller_refused_at's env.CONFIG reads the secrets context in \`secrets.CONFIG\`: rule 19 (q)" \
  $'\njobs:\n' $'\nenv:\n  CONFIG: ${{ secrets.CONFIG }}\njobs:\n'
results_refused "the secrets context in another spelling, in a step's name" \
  "$refused_at job go-checks step checks's name reads the secrets context in \`toJSON(SECRETS)\`: rule 19 (q)" \
  $'      - id: checks\n' $'      - id: checks\n        name: Checks ${{ toJSON(SECRETS) }}\n'
results_refused "a secrets read after a }} inside a quoted string that holds a quote written twice" \
  "$refused_at job go-checks step tests's env.CONFIG reads the secrets context in \`format('it''s }}', secrets.CONFIG)\`: rule 19 (q)" \
  '        run: go -C "$dir" test' $'        env:\n          CONFIG: ${{ format(\'it\'\'s }}\', secrets.CONFIG) }}\n        run: go -C "$dir" test'
printf '%s\n' "$results_passing" > "$results"
printf '%s\n' "$caller_passing" > "$caller"
replace "$results" "$(results_step checks)" \
  "$(results_step checks)"$'\n        env:\n          LEVEL: ${{ \'no vars.LEVEL\' }}\n          CONFIG: ${{ \'no secrets.CONFIG\' }}'
run_check "$root"
check "passes with vars and secrets only as a quoted string's text" "$(is "$status" 0)"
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

# binaries_case <name>: a router whose ci-caches.yaml (cache_workflow's) holds the browser-binaries
# job, beside a dispatch-browser.yaml whose binaries job is that fill's reader, neither with its
# cache steps: each sets Go up from packages/envoy/go.mod and then runs, in packages/envoy, the two
# texts rule 17's table (ci_workflow_rules.BINARIES_FILLS) gives its pairs. Sets root.
binaries_steps() { # binaries_steps <the suffix of each step's name>
  cat <<YAML
      - id: setup-go
        uses: actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e # v7.0.0
        with:
          go-version-file: packages/envoy/go.mod
      - name: Build the binaries the browser suite runs$1
        run: |
          mkdir -p "\$RUNNER_TEMP/dispatch-e2e-bin"
          CGO_ENABLED=0 go build -ldflags='-s -w' -o "\$RUNNER_TEMP/dispatch-e2e-bin/" ./cmd/dispatch ./cmd/dev-oidc-issuer ./internal/cipher/ciphertest/requestseed ./internal/testnats/cmd/natsd
          CGO_ENABLED=0 go build -ldflags='-s -w' -o "\$RUNNER_TEMP/dispatch-e2e-bin/broker" ./cmd/cipherd
        working-directory: packages/envoy
      - name: Read the connections each stack's Postgres must allow$1
        run: |
          connections=\$(go run ./internal/dispatch/store/cmd/connections)
          [[ "\$connections" =~ ^[1-9][0-9]*\$ ]] || { echo "::error::go run ./internal/dispatch/store/cmd/connections printed '\$connections', not a positive whole number"; exit 1; }
          echo "connections=\$connections" >> "\$GITHUB_OUTPUT"
        working-directory: packages/envoy
YAML
}
binaries_case() {
  root=$(fixture "$1")
  cache_workflow "$root"
  { printf '  browser-binaries:\n    runs-on: ubuntu-24.04\n    steps:\n'; binaries_steps ", as the binaries job does"; } \
    >> "$root/.github/workflows/ci-caches.yaml"
  { printf 'name: Dispatch browser\non: workflow_call\nenv:\n  GOPROXY: https://proxy.golang.org|direct\njobs:\n'
    printf '  binaries:\n    runs-on: ubuntu-24.04\n    steps:\n'; binaries_steps ""; } \
    > "$root/.github/workflows/dispatch-browser.yaml"
}

# The refusal of each side's build step, up to the first thing it names.
fill_build="::error file=.github/workflows/ci-caches.yaml::job browser-binaries's step \"Build the binaries the browser suite runs, as the binaries job does\" is not what .github/scripts/ci_workflow_rules.py's BINARIES_FILLS gives its pair: "
reader_build="::error file=.github/workflows/dispatch-browser.yaml::job binaries's step \"Build the binaries the browser suite runs\" is not what .github/scripts/ci_workflow_rules.py's BINARIES_FILLS gives its pair: "
broker_line=$'          CGO_ENABLED=0 go build -ldflags=\'-s -w\' -o "$RUNNER_TEMP/dispatch-e2e-bin/broker" ./cmd/cipherd'
fill_dir=$'./cmd/cipherd\n        working-directory: packages/envoy\n      - name: Read the connections each stack\'s Postgres must allow, as'

echo "case: the browser-binaries fill runs its reader's two texts in its reader's directory"
binaries_case binaries-fill
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "and refuses no step of either side" "$(is "$(contains "$out" "BINARIES_FILLS")" false)"

echo "case: the fill's build line with a GOFLAGS= prefix is another text"
binaries_case binaries-fill-shape
replace "$root/.github/workflows/ci-caches.yaml" "$broker_line" "${broker_line/CGO_ENABLED=0/GOFLAGS=-trimpath CGO_ENABLED=0}"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "naming the file, the step, the table and the line that differs" "$(contains "$out" "${fill_build}its line 3 reads ")"
check "and not the reader, whose step is its text" "$(is "$(contains "$out" "file=.github/workflows/dispatch-browser.yaml::job binaries")" false)"

echo "case: the reader's build drifts from the text while the fill keeps it"
binaries_case binaries-reader-drift
replace "$root/.github/workflows/dispatch-browser.yaml" "$broker_line" "$broker_line ./cmd/dispatch"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "naming the reader's step" "$(contains "$out" "${reader_build}its line 3 reads ")"

echo "case: the fill's build step runs in another directory"
binaries_case binaries-fill-workdir
replace "$root/.github/workflows/ci-caches.yaml" "$fill_dir" "${fill_dir/working-directory: packages\/envoy/working-directory: packages/envoy/cmd}"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "naming both directories" "$(contains "$out" "${fill_build}it runs in packages/envoy/cmd, the pair's in packages/envoy\.")"

echo "case: the fill's build step sets a variable go reads, or GOCACHE"
for name in CGO_ENABLED GOCACHE; do
  binaries_case "binaries-fill-env-$name"
  replace "$root/.github/workflows/ci-caches.yaml" "$fill_dir" \
    "${fill_dir/working-directory: packages\/envoy/working-directory: packages/envoy
        env:
          $name: '1'}"
  run_check "$root"
  check "$name: fails" "$(is "$status" 1)"
  case $name in
    CGO_ENABLED) want="step \"Build the binaries the browser suite runs, as the binaries job does\"'s env sets CGO_ENABLED" ;;
    GOCACHE) want="its own env sets GOCACHE, which moves go's build cache off the ~/.cache/go-build" ;;
  esac
  check "$name: names it" "$(has "$out" "$want")"
done

echo "case: a step before the fill's build writes the job's environment"
binaries_case binaries-fill-env-write
replace "$root/.github/workflows/ci-caches.yaml" $'      - name: Build the binaries the browser suite runs, as' \
  $'      - name: Export a setting\n        run: echo "GOFLAGS=-trimpath" >> "$GITHUB_ENV"\n      - name: Build the binaries the browser suite runs, as'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the step that writes it" "$(has "$out" "step \"Export a setting\" runs \`\$GITHUB_ENV\`, which every later step inherits")"

echo "case: the fill's build step, or the reader's, runs under an if:"
for side in ci-caches dispatch-browser; do
  binaries_case "binaries-if-$side"
  replace "$root/.github/workflows/$side.yaml" "$broker_line" "$broker_line
        if: always()"
  run_check "$root"
  check "$side: fails" "$(is "$status" 1)"
  check "$side: names the if:" "$(has "$out" "it runs under \`if: always()\`, so it may run nothing at all")"
done

echo "case: the fill job, or the reader job, is gone"
binaries_case binaries-fill-gone
replace "$root/.github/workflows/ci-caches.yaml" "  browser-binaries:" "  other-binaries:"
run_check "$root"
check "fill gone: names the file and the table" \
  "$(has "$out" "::error file=.github/workflows/ci-caches.yaml::this workflow has no job browser-binaries, which .github/scripts/ci_workflow_rules.py's BINARIES_FILLS names")"
binaries_case binaries-reader-gone
replace "$root/.github/workflows/dispatch-browser.yaml" "  binaries:" "  build:"
run_check "$root"
check "reader gone: names the file and the table" \
  "$(has "$out" "::error file=.github/workflows/dispatch-browser.yaml::this workflow has no job binaries, which .github/scripts/ci_workflow_rules.py's BINARIES_FILLS names")"

echo "case: the fill's connections step is renamed"
binaries_case binaries-fill-renamed
replace "$root/.github/workflows/ci-caches.yaml" "must allow, as the binaries job does" "must allow"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the step it lacks" \
  "$(has "$out" "job browser-binaries has no step \"Read the connections each stack's Postgres must allow, as the binaries job does\", which .github/scripts/ci_workflow_rules.py's BINARIES_FILLS pairs with")"

echo "case: the fill sets Go up from another file than the reader's, or sets none up, or under an if:"
binaries_case binaries-go-file
replace "$root/.github/workflows/ci-caches.yaml" "go-version-file: packages/envoy/go.mod" "go-version-file: packages/daemon/go.mod"
run_check "$root"
check "another file: names both setups" \
  "$(has "$out" "job browser-binaries's last actions/setup-go step before \"Build the binaries the browser suite runs, as the binaries job does\" gives \`go-version-file: packages/daemon/go.mod\`, where .github/workflows/dispatch-browser.yaml's binaries job's last before")"
binaries_case binaries-go-none
replace "$root/.github/workflows/ci-caches.yaml" "          go-version-file: packages/envoy/go.mod" "          cache: false"
run_check "$root"
check "none: names the job and the step" \
  "$(has "$out" "::error file=.github/workflows/ci-caches.yaml::job browser-binaries has no actions/setup-go step that gives a go-version-file or go-version before \"Build the binaries the browser suite runs, as the binaries job does\"")"
binaries_case binaries-go-if
replace "$root/.github/workflows/ci-caches.yaml" $'        uses: actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e # v7.0.0\n        with:\n          go-version-file: packages/envoy/go.mod\n      - name: Build the binaries the browser suite runs, as' \
  $'        uses: actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e # v7.0.0\n        if: always()\n        with:\n          go-version-file: packages/envoy/go.mod\n      - name: Build the binaries the browser suite runs, as'
run_check "$root"
check "under an if:: names it" "$(has "$out" "job browser-binaries's last actions/setup-go step before \"Build the binaries the browser suite runs, as the binaries job does\", a step .github/scripts/ci_workflow_rules.py's BINARIES_FILLS pairs, has an \`if:\` of its own")"

echo "case: the reader job runs a go command no pair names"
binaries_case binaries-unpaired
printf '      - name: Build the seed\n        run: go build -o seed ./cmd/dispatch\n        working-directory: packages/envoy\n' \
  >> "$root/.github/workflows/dispatch-browser.yaml"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the step and its command" \
  "$(has "$out" "::error file=.github/workflows/dispatch-browser.yaml::job binaries's step \"Build the seed\" runs \`go build -o seed ./cmd/dispatch\`, and no pair of .github/scripts/ci_workflow_rules.py's BINARIES_FILLS names it")"

# Rule 17 reads an unpaired step's run: through go_lines, which reads the whole script with
# shell_commands and refuses what it cannot classify. Each row below gives what the raw reader,
# go_lines and the rule must each return, over a miniature workflow of its own.
echo "case: executable go discovery: each row's raw, go and binary-fill readers"
inventory_status=0
inventory_out=$(PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$script_dir" python3 - "$work/go-inventory" <<'PY'
# SemanticCase rows: workflow policy
# Each row gives every reader's own expected result. raw is commands_of, which raises a typed
# refusal (None asks only that it reads without one; Records gives its exact records). go is
# go_lines, which raises too: the source lines of each executed go command. policy is rule 17's
# check_binaries_fill on an unpaired step of a miniature workflow, which annotates: the first go
# line it names, the refusal kind, or nothing. These scripts are only classified, never executed.
from dataclasses import dataclass

KINDS = ("unterminated", "stdin", "dynamic", "unsupported")


@dataclass(frozen=True)
class Runs:
    """The source lines go_lines names, in order; none for a step that executes no go command."""
    lines: tuple = ()


@dataclass(frozen=True)
class Refuses:
    kind: str


@dataclass(frozen=True)
class Records:
    """The exact records commands_of returns, as (role, argv)."""
    records: tuple


@dataclass(frozen=True)
class SemanticCase:
    label: str
    script: str
    raw: object
    go: object
    policy: object
    style: str = "quoted"


def runs(label, script, *lines, raw=None, style="quoted"):
    return SemanticCase(label, script, raw, Runs(lines), Runs(lines[:1]), style)


def inert(label, script, raw=None, style="quoted"):
    return SemanticCase(label, script, raw, Runs(), Runs(), style)


def refuses(label, script, kind, style="quoted"):
    assert kind in KINDS, kind
    return SemanticCase(label, script, Refuses(kind), Refuses(kind), Refuses(kind), style)


def records(*pairs):
    return Records(tuple((role, tuple(argv)) for role, argv in pairs))


CASES = [
    # S0: printed listings and resumed arguments run nothing; nested and separated commands run.
    inert("printed listing", 'echo "go build ./..."'),
    inert("printf listing", "printf '%s\\n' 'go test ./...'"),
    inert("resumed arguments", 'echo "$(date)" go build ./...'),
    inert("resumed inside a word", 'echo "$(date)go" list ./...'),
    runs("nested substitution", 'echo "$(echo "$(go list ./...)")"', 'echo "$(echo "$(go list ./...)")"'),
    runs("process substitution", "diff <(go list ./...) /dev/null", "diff <(go list ./...) /dev/null"),
    runs("after a separator", 'echo "$(date)"; go build ./...', 'echo "$(date)"; go build ./...'),
    inert("quote across lines", 'echo "first\ngo build ./..."'),
    runs("command after a quote's close", 'echo "first\nsecond"; go build ./...', 'second"; go build ./...'),
    runs("continued command", "go test \\\n  ./...", "go test \\\n./..."),
    runs("quoted here-document then go", "cat <<'EOF'\nit's go build ./...\nEOF\ngo vet ./...", "go vet ./..."),
    inert("quoted here-document body", "cat <<'EOF'\n$(go build ./...)\nEOF"),
    runs("unquoted here-document substitution", "cat <<EOF\n$(go build ./...)\nEOF", "$(go build ./...)"),
    refuses("piped stdin shell", "printf '%s\\n' 'go build ./...' | bash", "stdin"),
    refuses("here-document stdin shell", "bash <<'EOF'\ngo build ./...\nEOF", "stdin"),
    # S1: ANSI-C quotes.
    runs("ANSI-C escaped quote hides no command", "printf $'x\\'y\\n'\ngo build ./...\necho it\\'s", "go build ./..."),
    runs("ANSI-C escaped executable word", "$'\\x67\\x6f' build ./...", "$'\\x67\\x6f' build ./...",
         raw=records(("command", ["go", "build", "./..."]))),
    runs("ANSI-C tab and newline", "printf $'a\\tb\\n'; go build ./...", "printf $'a\\tb\\n'; go build ./..."),
    runs("single-quoted end-dollar regex", "go test -run '^TestA$' ./...", "go test -run '^TestA$' ./..."),
    runs("single-quoted apostrophe regex", "go test -run 'it'\"'\"'s$' ./...\necho done",
         "go test -run 'it'\"'\"'s$' ./..."),
    refuses("ANSI-C control escape", "printf $'\\cA'; go build ./...", "unsupported"),
    # S2: case grammar, case inside quoted substitutions and balanced parameter expansions.
    runs("case arm in a quoted substitution", 'v="$(case $m in a) go build ./... ;; esac)"\necho done',
         'v="$(case $m in a) go build ./... ;; esac)"', raw=records(("command", ["go", "build", "./..."]),
                                                                  ("command", ["echo", "done"]))),
    runs("case arms in a quoted substitution", 'v="$(case $m in a) go build ./... ;; b|c) go vet ./... ;; esac)"',
         'v="$(case $m in a) go build ./... ;; b|c) go vet ./... ;; esac)"'),
    inert("case subject and patterns are data", "case go in go|test) echo build ;; *) echo other ;; esac",
          raw=records(("command", ["echo", "build"]), ("command", ["echo", "other"]))),
    runs("parameter close paren", 'echo "$(echo ${x%)*}; go build ./...)"', 'echo "$(echo ${x%)*}; go build ./...)"'),
    runs("parameter substitution", 'echo "${x:-$(go build ./...)}"', 'echo "${x:-$(go build ./...)}"'),
    refuses("extended case pattern", "case x in @(x|y)) go build ./... ;; esac", "unsupported"),
    # S3: legacy backticks.
    refuses("nested escaped legacy backticks", "echo `echo \\`go build ./...\\``", "unsupported"),
    refuses("quoted nested legacy backticks", 'echo `echo "\\`go build ./...\\`"`', "unsupported"),
    runs("ordinary backticks", "echo `go build ./...`", "echo `go build ./...`"),
    inert("escaped literal backticks", "echo \\`go build ./...\\`"),
    # S5: arithmetic is not a here-document and keeps its nested substitutions.
    runs("arithmetic expansion shift", "n=$(( 1 << 2 ))\ngo build ./...", "go build ./..."),
    runs("arithmetic command shift", "(( n = 1 << 2 ))\ngo build ./...", "go build ./..."),
    runs("quoted arithmetic and length", 'echo "$((1 << 2))" "${#parents[@]}"; go build ./...',
         'echo "$((1 << 2))" "${#parents[@]}"; go build ./...'),
    runs("arithmetic with nproc and date", "n=$((1 + $(nproc)))\nd=$(( $(date +%s) - 1 ))\ngo build ./...",
         "go build ./..."),
    runs("arithmetic substitution", "n=$((1 + $(go list ./... | wc -l)))", "n=$((1 + $(go list ./... | wc -l)))"),
    runs("arithmetic for loop", "for ((i=0; i<2; i++)); do go build ./...; done",
         "for ((i=0; i<2; i++)); do go build ./...; done"),
    runs("here-document after arithmetic", "((n=1<<2)); cat <<'EOF'\ngo build ./...\nEOF\ngo vet ./...", "go vet ./..."),
    # S6: version and help queries run no script; a bare -e reads stdin; a file operand is a file.
    inert("bash version query", "bash --version", raw=records(("wrapper", ["bash", "--version"]))),
    inert("sh help query", "sh --help", raw=records(("wrapper", ["sh", "--help"]))),
    inert("zsh version query", "zsh --version", raw=records(("wrapper", ["zsh", "--version"]))),
    refuses("bare bash -e", "bash -e", "stdin"),
    inert("bash -e script file", "bash -e x.sh",
          raw=records(("wrapper", ["bash", "-e", "x.sh"]), ("command", ["x.sh"]))),
    # S7: arrays are data; their substitutions run; a stored vector at command position refuses.
    inert("array data", 'args=(go test ./...)\necho "${args[@]}"', raw=records(("command", ["echo", "${args[@]}"]))),
    inert("array append data", 'args=(go); args+=(test ./...); echo "${args[@]}"'),
    runs("array element substitution", 'args=("$(go list ./...)")', 'args=("$(go list ./...)")'),
    runs("array element unquoted substitution", "args=($(go list ./...))", "args=($(go list ./...))"),
    refuses("array command", 'args=(go test ./...); "${args[@]}"', "dynamic"),
    refuses("array append command", 'args=(go); args+=(test ./...); "${args[@]}"', "dynamic"),
    inert("array as release-push arguments",
          'paths=(one two); "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" handed "${paths[@]}"'),
    # S8: delayed and interpreted code.
    refuses("variable eval", "script='go build ./...'\neval \"$script\"", "dynamic"),
    refuses("variable bash -c", "script='go build ./...'\nbash -c \"$script\"", "dynamic"),
    refuses("scalar command", "cmd='go test ./...'; $cmd", "dynamic"),
    refuses("scalar quoted command", 'cmd="go test ./..."; "$cmd"', "dynamic"),
    refuses("scalar append command", "cmd=go; cmd+=' test ./...'; $cmd", "dynamic"),
    refuses("substitution eval", 'eval "$(echo go build ./...)"', "dynamic"),
    refuses("whole Actions script", "bash -c '${{ inputs.script }}'", "dynamic"),
    refuses("whole Actions eval", 'eval "${{ inputs.script }}"', "dynamic"),
    runs("literal dollar -c script", "bash -c 'go build \"$1\"' ignored ./...", "bash -c 'go build \"$1\"' ignored ./..."),
    runs("literal prefix with an expansion", 'bash -c "go build $pkg"', 'bash -c "go build $pkg"'),
    runs("Actions argument keeps its source", "go build ${{ inputs.package }}", "go build ${{ inputs.package }}"),
    runs("Actions argument in a -c script", 'bash -c "go build ${{ inputs.package }}"',
         'bash -c "go build ${{ inputs.package }}"'),
    inert("opaque proof program", '"$proof" run ./...'),
    inert("opaque claude program", '$claude -p "summarize the run"'),
    runs("opaque program keeps its argv", '"$runner" go test ./...', '"$runner" go test ./...'),
    # The one-word alias limitation stays outside this reader: a literal one-word program alias is opaque.
    inert("one-word program alias", 'tool=go; "$tool" build ./...'),
    inert("literal path program alias", 'tool=/usr/local/go/bin/go; "$tool" build ./...'),
    # S9: generated scripts and process substitutions as script input.
    refuses("source process substitution", "source <(echo 'go build ./...')", "dynamic"),
    refuses("dot process substitution", ". <(echo 'go build ./...')", "dynamic"),
    refuses("bash process substitution", "bash <(echo 'go build ./...')", "dynamic"),
    refuses("generated script", "printf '%s\\n' 'go build ./...' > \"$dir/script\"\nbash \"$dir/script\"", "dynamic"),
    inert("command log never interpreted", "printf '%s\\n' 'go build ./...' > \"$dir/command\""),
    inert("printed metadata", 'echo "ran go test ./... with status $status"'),
    # R1: a final esac at the end of the run, in each carrier and YAML style.
    runs("EOF case keeps its final esac", "case x in x) go build ./... ;; esac", "case x in x) go build ./... ;; esac"),
    runs("EOF case plain scalar", "case x in x) go build ./... ;; esac", "case x in x) go build ./... ;; esac",
         style="plain"),
    runs("EOF case strip block", "case x in x) go build ./... ;; esac", "case x in x) go build ./... ;; esac",
         style="strip"),
    runs("EOF case nested", "if true; then\n  case x in x) go build ./... ;; esac\nfi",
         "case x in x) go build ./... ;; esac"),
    runs("EOF case bash -c", "bash -c 'case x in x) go build ./... ;; esac'", "bash -c 'case x in x) go build ./... ;; esac'"),
    runs("EOF case sh -c", "sh -c 'case x in x) go build ./... ;; esac'", "sh -c 'case x in x) go build ./... ;; esac'"),
    runs("EOF case eval", "eval 'case x in x) go build ./... ;; esac'", "eval 'case x in x) go build ./... ;; esac'"),
    runs("case arm terminators", "case x in x) go vet ./... ;& y) go build ./... ;;& *) echo z ;; esac",
         "case x in x) go vet ./... ;& y) go build ./... ;;& *) echo z ;; esac"),
    inert("EOF case data", "case go in go|test) echo ok ;; esac"),
    refuses("unclosed case at EOF", "case x in x) go build ./...", "unterminated"),
    refuses("unclosed case in a substitution", 'echo "$(case x in x) go build ./...)"', "unterminated"),
    refuses("unclosed case in backticks", "echo `case x in x) go build ./...`", "unterminated"),
    refuses("open quote", 'echo "unclosed\ngo build ./...', "unterminated"),
    refuses("open here-document", "cat <<EOF\ngo build ./...", "unterminated"),
    # R3: each reader has its own semantic oracle.
    inert("each reader has its own semantic oracle: version query", "go version", raw=records(("command", ["go", "version"]))),
    runs("go build and go test", "go build ./... && go test ./...", "go build ./... && go test ./..."),
    inert("printed go test", "echo go test ./..."),
    # R4: generated-script identity and persistent file effects.
    refuses("generated script identity survives a literal path alias",
            "file=script.sh; printf '%s\\n' 'go build ./...' > \"$file\"; bash script.sh", "dynamic"),
    refuses("generated input alias", "file=script.sh; printf '%s\\n' 'go build ./...' > script.sh; bash \"$file\"", "dynamic"),
    refuses("generated same spelling", "printf '%s\\n' 'go build ./...' > script.sh; bash script.sh", "dynamic"),
    refuses("file effects persist while child bindings stay scoped: subshell",
            "(printf '%s\\n' 'go build ./...' > script.sh); bash script.sh", "dynamic"),
    refuses("file effects: substitution", "x=$(printf '%s\\n' 'go build ./...' > script.sh); bash script.sh", "dynamic"),
    refuses("file effects: process substitution", "cat <(printf '%s\\n' 'go build ./...' > script.sh); bash script.sh", "dynamic"),
    refuses("file effects: unquoted here-document",
            "cat <<EOF\n$(printf '%s\\n' 'go build ./...' > script.sh)\nEOF\nbash script.sh", "dynamic"),
    refuses("file effects: literal interpreter", "bash -c \"printf '%s\\\\n' 'go build ./...' > script.sh\"; bash script.sh", "dynamic"),
    refuses("file effects: subshell output target", "(printf '%s\\n' 'go build ./...') > script.sh; bash script.sh", "dynamic"),
    inert("child bindings stay scoped", 'tool=go; (tool="go test ./..."); "$tool" build ./...'),
    # R6: case after supported control prefixes, direct and in a quoted substitution.
    runs("case grammar follows supported control prefixes: then",
         "if true; then case x in x) go build ./... ;; esac; fi", "if true; then case x in x) go build ./... ;; esac; fi"),
    runs("case after else", "if false; then :; else case x in x) go build ./... ;; esac; fi",
         "if false; then :; else case x in x) go build ./... ;; esac; fi"),
    runs("case after do", "for v in x; do case x in x) go build ./... ;; esac; done",
         "for v in x; do case x in x) go build ./... ;; esac; done"),
    runs("case in a group", "{ case x in x) go build ./... ;; esac; }", "{ case x in x) go build ./... ;; esac; }"),
    runs("case after then in a quoted substitution", 'echo "$(if true; then case x in x) go build ./... ;; esac; fi)"',
         'echo "$(if true; then case x in x) go build ./... ;; esac; fi)"'),
    inert("same-line case data", 'echo "$(if true; then case go in go|test) echo ok ;; esac; fi)"'),
    runs("esac before a redirection", "case x in x) go build ./... ;; esac>result", "case x in x) go build ./... ;; esac>result"),
    # R7: interpreter options locate the real -c operand.
    runs("interpreter options locate the real c operand", "bash -c -- 'go build ./...'", "bash -c -- 'go build ./...'"),
    runs("-c with an option operand", "bash -c -o pipefail 'go build ./...'", "bash -c -o pipefail 'go build ./...'"),
    runs("combined -c flags", "bash -ec -o pipefail -- 'go build ./...'", "bash -ec -o pipefail -- 'go build ./...'"),
    runs("long flags before -c", "bash --noprofile --norc -c 'go build ./...'", "bash --noprofile --norc -c 'go build ./...'"),
    refuses("missing -c operand", "bash -c --", "unsupported"),
    refuses("missing -o operand", "bash -c -o", "unsupported"),
    refuses("ambiguous -o cluster", "bash -oe pipefail -c 'go build ./...'", "unsupported"),
    refuses("unknown long option", "bash --debugger -c 'go build ./...'", "unsupported"),
    # R8: stored command values retain provenance.
    refuses("stored command values retain provenance: runtime scalar", "cmd=$(printf '%s' 'go build ./...'); $cmd", "dynamic"),
    refuses("runtime declaration", "declare cmd=$(printf %s go); $cmd build ./...", "dynamic"),
    refuses("for header command", "for cmd in 'go test ./...'; do $cmd; done", "dynamic"),
    refuses("adjacent parameters", "cmd='go build ./...'; suffix=; $cmd$suffix", "dynamic"),
    refuses("runtime alias", "cmd=$(printf '%s' 'go build ./...'); alias=$cmd; $alias", "dynamic"),
    inert("unused runtime value", 'cmd=$(printf %s go); echo "$cmd"'),
    inert("unused for value", 'for cmd in "go test ./..."; do echo "$cmd"; done'),
    # I1: comments stay comments in case and array contexts.
    runs("comments stay comments in case and array contexts: pattern comment",
         "case $m in\n# (legacy)\na) go build ./... ;;\nesac", "a) go build ./... ;;", raw=records(("command", ["go", "build", "./..."]))),
    runs("comment between arms", "case b in\na) go vet ./... ;;\n  # (b) is next\nb) go build ./... ;;\nesac",
         "a) go vet ./... ;;", "b) go build ./... ;;",
         raw=records(("command", ["go", "vet", "./..."]), ("command", ["go", "build", "./..."]))),
    runs("trailing arm comment", "case $m in\na) go build ./... ;; # (x)\nb) go vet ./... ;;\nesac",
         "a) go build ./... ;; # (x)", "b) go vet ./... ;;",
         raw=records(("command", ["go", "build", "./..."]), ("command", ["go", "vet", "./..."]))),
    runs("apostrophe comment in case", "case $m in\n  # it's a comment\n  a) go build ./... ;;\nesac", "a) go build ./... ;;",
         raw=records(("command", ["go", "build", "./..."]))),
    runs("comment in a quoted substitution case", 'v="$(case $m in\n# (c)\na) go build ./... ;; esac)"',
         'a) go build ./... ;; esac)"', raw=records(("command", ["go", "build", "./..."]))),
    inert("commented array literal", 'args=(one # (two) it\'s\ngo build ./...)\necho "${args[@]}"',
          raw=records(("command", ["echo", "${args[@]}"]))),
    runs("hash forms that are no comment", 'echo "${#a[@]}" $# ${x#p} $((16#ff)) a#b \\#c "#d"; go build ./...',
         'echo "${#a[@]}" $# ${x#p} $((16#ff)) a#b \\#c "#d"; go build ./...'),
    runs("bracket hash pattern", "case '#' in [#]) go build ./... ;; esac", "case '#' in [#]) go build ./... ;; esac",
         raw=records(("command", ["go", "build", "./..."]))),
    # I2: parameter operators inside double quotes. Bash 5.2 matches single quotes in ${...} even
    # inside double quotes: a paired quote is text, an unpaired one is an unclosed quote.
    runs("parameter operators retain enclosing and local quote contexts: paired",
         'echo "${x:-\'a\'}"; go build ./...', 'echo "${x:-\'a\'}"; go build ./...'),
    runs("quoted closing brace", 'echo "${x:-\'}\'}"; go build ./...', 'echo "${x:-\'}\'}"; go build ./...'),
    runs("nested double quotes keep an apostrophe", 'echo "${x:-"it\'s"}"; go build ./...',
         'echo "${x:-"it\'s"}"; go build ./...'),
    runs("escaped apostrophe pattern", 'echo "${x%\\\'s}"; go build ./...', 'echo "${x%\\\'s}"; go build ./...'),
    runs("substitution inside a parameter operator", 'echo "${x:-$(go list ./...)}"', 'echo "${x:-$(go list ./...)}"'),
    runs("substring, case and transform operators", 'echo "${x:0:1}" "${x^^}" "${x,}" "${x@Q}"; go build ./...',
         'echo "${x:0:1}" "${x^^}" "${x,}" "${x@Q}"; go build ./...'),
]
CASES += [refuses("unpaired apostrophe in a substring", 'echo "${x:1:\'2}"; go build ./...', "unterminated"),
          runs("apostrophe after a transform", 'echo "${x@Q}\'"; go build ./...', 'echo "${x@Q}\'"; go build ./...')]
for operator in (":-", ":=", ":+", ":?", "#", "##", "%", "%%", "/", "//", "^", "^^", ",", ",,"):
    CASES.append(refuses(f"unpaired apostrophe after {operator}", f'echo "${{x{operator}it\'s}}"; go build ./...',
                         "unterminated"))

# S4: the closed wrapper and interpreter inventories, with absolute names.
WRAPPERS = ("", "env -i ", "env -u NAME ", "env --unset=NAME ", "env -uNAME ", "env --ignore-environment -- A=one ",
            "exec -cl -a name ", "exec env -i ", "/usr/bin/env ", "command -p -- ", "nohup -- ",
            "sudo -n -u user -g group -- ", "time -p -- ", "timeout -s TERM -k 2 10 ",
            "timeout --signal=TERM --kill-after=2 10 ", "timeout -sTERM -k2 10 ", "nice ", "nice -n 3 ",
            "nice --adjustment=3 ")
WRAPPERS += tuple("/usr/bin/" + wrapper for wrapper in WRAPPERS if wrapper and not wrapper.startswith("/"))
for index, wrapper in enumerate(WRAPPERS):
    CASES.append(runs(f"wrapped go {index}", wrapper + "go build ./...", wrapper + "go build ./..."))
    for shell in ("bash", "/bin/bash", "sh", "/usr/bin/dash"):
        label = f"wrapped {index} {shell}"
        CASES += [refuses(label + " piped", "printf '%s\\n' 'go build ./...' | " + wrapper + shell, "stdin"),
                  refuses(label + " here-document", wrapper + shell + " <<'EOF'\ngo build ./...\nEOF", "stdin"),
                  refuses(label + " -s", wrapper + shell + " -s -- arg", "stdin"),
                  runs(label + " -c", wrapper + shell + " -c 'go build ./...'", wrapper + shell + " -c 'go build ./...'"),
                  refuses(label + " dynamic", wrapper + shell + ' -c "$script"', "dynamic")]
for flags in ("--rcfile /dev/null", "--init-file file", "-o pipefail", "+o pipefail", "-O extglob", "+O extglob",
              "-eo pipefail", "--noprofile --norc"):
    CASES += [refuses(f"bash {flags} stdin", "bash " + flags, "stdin"),
              runs(f"bash {flags} -c", f"bash {flags} -c 'go build ./...'", f"bash {flags} -c 'go build ./...'"),
              inert(f"bash {flags} file", f"bash {flags} ordinary.sh")]
# Bash takes an rc or init file as the next word and refuses the `=` spelling as an invalid option.
for flags in ("--rcfile=/dev/null", "--init-file=file"):
    CASES += [refuses(f"bash {flags} stdin", "bash " + flags, "unsupported"),
              refuses(f"bash {flags} -c", f"bash {flags} -c 'go build ./...'", "unsupported"),
              refuses(f"bash {flags} file", f"bash {flags} ordinary.sh", "unsupported")]
CASES += [
    runs("opaque unlisted wrapper keeps its argv", ".github/scripts/harness-pool.sh start x go test ./...",
         ".github/scripts/harness-pool.sh start x go test ./..."),
    runs("xargs keeps its argv", "xargs go build", "xargs go build"),
    # env's options end at its first assignment, so a `--` after one is the program, kept opaque.
    runs("env double dash after an assignment", "env A=one -- go build ./...", "env A=one -- go build ./...",
         raw=records(("wrapper", ["env", "A=one", "--", "go", "build", "./..."]), ("command", ["--", "go", "build", "./..."]))),
    refuses("env split string", "env -S 'go build ./...'", "unsupported"),
    refuses("unmodelled time option", "time -v go build ./...", "unsupported"),
    refuses("unmodelled sudo option", "sudo -k go build ./...", "unsupported"),
    refuses("wrapper with no program", "nohup", "unsupported"),
    inert("command -v query", "command -v go"),
    inert("timeout version query", "timeout --version"),
]
# Readers.
# A raising reader (raw, go) may answer a refusal row with a typed Unclassified; the annotating
# reader (policy) answers through rule 17's problems, and any exception it raises fails the row,
# even one of the expected kind. Each row and reader is evaluated on its own.
import json
import os
import re
import sys
from pathlib import Path

import yaml
from shell_commands import Unclassified, commands_of


@dataclass(frozen=True)
class Raised:
    type: str
    kind: object
    text: str


@dataclass(frozen=True)
class Annotated:
    problems: tuple


@dataclass(frozen=True)
class Failure:
    label: str
    script: str
    reader: str
    expected: object
    actual: object


def render(failure):
    return json.dumps({"label": failure.label, "script": failure.script, "reader": failure.reader,
                       "expected": repr(failure.expected), "actual": repr(failure.actual)})


def evaluate(cases, readers):
    """Every (row, reader) result that differs from the row's own expectation for that reader."""
    failures = []
    for index, case in enumerate(cases):
        for name, raises, read in readers:
            expected = getattr(case, name)
            try:
                actual = read(index, case)
            except Exception as exc:  # noqa: BLE001 - every exception is that row's typed result
                actual = Raised(type(exc).__name__, getattr(exc, "kind", None), str(exc))
                if raises and isinstance(exc, Unclassified) and expected == Refuses(exc.kind):
                    continue
                failures.append(Failure(case.label, case.script, name, expected, actual))
                continue
            if expected is None and isinstance(actual, Records):
                continue
            if actual != expected:
                failures.append(Failure(case.label, case.script, name, expected, actual))
    return failures


def step_of(index):
    return f"Row {index}"


def write_miniature(cases):
    """ci-caches.yaml's fill job and one reader job per row: both set Go up and run the paired
    step's text; the row's script is the reader job's one unpaired step."""
    setup = {"uses": "actions/setup-go@v5", "with": {"go-version-file": "go.mod"}}
    paired = {"name": "Build", "run": "go build ./cmd/x\n"}
    Path(".github/workflows").mkdir(parents=True, exist_ok=True)
    Path(".github/workflows/ci-caches.yaml").write_text(yaml.safe_dump(
        {"name": "fill", "on": "workflow_dispatch",
         "jobs": {"fill": {"runs-on": "ubuntu-24.04", "steps": [setup, paired]}}}, sort_keys=False))
    lines = ["name: reader", "on: workflow_call", "jobs:"]
    for index, case in enumerate(cases):
        lines += [f"  row-{index}:", "    runs-on: ubuntu-24.04", "    steps:",
                  "      - uses: actions/setup-go@v5", "        with:", "          go-version-file: go.mod",
                  "      - name: Build", "        run: |", "          go build ./cmd/x",
                  f"      - name: {step_of(index)}"]
        if case.style == "plain":
            lines.append(f"        run: {case.script}")
        elif case.style == "strip":
            lines.append("        run: |-")
            lines += ["          " + line for line in case.script.split("\n")]
        else:
            lines.append(f"        run: {json.dumps(case.script)}")
    Path(".github/workflows/reader.yaml").write_text("\n".join(lines) + "\n")


TABLE_PAIRS = [("Build", "Build", "go build ./cmd/x\n")]
POLICY_RUNS = re.compile(r'step "(?P<step>Row \d+)" runs `(?P<line>.*?)`, and no pair', re.S)
POLICY_REFUSED = re.compile(r'step "(?P<step>Row \d+)" .*?\(\[(?P<kind>[a-z]+)\] ', re.S)


def policy_result(index, problems):
    """The typed result rule 17 annotated for the row's step: a go line it names, a refusal kind,
    nothing, or the exact problems when they are anything else."""
    mine = [p for p in problems if f'"{step_of(index)}"' in p.message]
    if len(mine) == len(problems) == 0:
        return Runs()
    if len(mine) == len(problems) == 1 and mine[0].file == ".github/workflows/reader.yaml":
        if found := POLICY_RUNS.search(mine[0].message):
            if found["step"] == step_of(index):
                return Runs((found["line"],))
        if found := POLICY_REFUSED.search(mine[0].message):
            if found["step"] == step_of(index):
                return Refuses(found["kind"])
    return Annotated(tuple((p.file, p.message) for p in problems))
root = Path(sys.argv[1])
root.mkdir(parents=True, exist_ok=True)
os.chdir(root)
write_miniature(CASES)
import ci_workflow_rules as rules  # noqa: E402 - after chdir: REPO is the working directory at import


def raw_reader(index, case):
    return Records(tuple((command.role, tuple(command.words)) for command in commands_of(case.script)))


def go_reader(index, case):
    return Runs(tuple(rules.go_lines(case.script)))


def policy_reader(index, case):
    problems = []
    rules.check_binaries_fill([("fill", ".github/workflows/reader.yaml", f"row-{index}", ".", TABLE_PAIRS)], problems)
    return policy_result(index, problems)


READERS = (("raw", True, raw_reader), ("go", True, go_reader), ("policy", False, policy_reader))

# Each inventory reader reports its own failure: an injected error fails only its own row and
# reader, and the next row is still read. Raising and annotation readers have different failure
# contracts: an annotating reader that raises fails its row even with the expected kind.
def broken_raw(index, case):
    if index == 0:
        raise RuntimeError("injected")
    return raw_reader(index, case)


def raising_policy(index, case):
    raise Unclassified("stdin", "injected")


probe = [refuses("self-test refusal", "bash", "stdin"), runs("self-test runs", "go build ./...", "go build ./...")]
got = [(f.label, f.reader, f.actual.type, f.actual.kind)
       for f in evaluate(probe, (("raw", True, broken_raw), ("go", True, go_reader), ("policy", False, raising_policy)))]
want = [("self-test refusal", "raw", "RuntimeError", None),
        ("self-test refusal", "policy", "Unclassified", "stdin"),
        ("self-test runs", "policy", "Unclassified", "stdin")]
failed = got != want
if failed:
    print(f"each inventory reader reports its own failure; raising and annotation readers have different "
          f"failure contracts: expected {want!r}, actual {got!r}")
failures = evaluate(CASES, READERS)
for failure in failures:
    print(render(failure))
print(f"read {len(CASES)} rows with {len(READERS)} readers each: {len(failures)} failed")
sys.exit(int(failed or bool(failures)))
PY
) || inventory_status=$?
check "every row matches the raw reader's, go_lines' and rule 17's own expectations" "$(is "$inventory_status" 0)"
if [ "$inventory_status" -ne 0 ]; then printf '%s\n' "$inventory_out"; fi

summary "rules 12 to 19 of check-workflow-files.sh"
