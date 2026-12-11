#!/usr/bin/env bash
# Tests for rules 12 to 17 of `check-workflow-files.sh`, the rules of `ci_workflow_rules.py` that
# hold ci.yaml's router and the workflows beside it: no push condition in a job or step condition of
# ci.yaml or a file only ci.yaml calls (12), the re-run term in every job's `if:` (13), the cache
# key and path
# pairs between the fill workflows and every restore (14), no merge-group workflow but ci.yaml
# (15), the job shapes ci-ok's accounting reads, and the verdict jobs' cancellation condition (16),
# and the browser-binaries fill's texts (17).
#
# Rule 17's cases are written for the table the rule holds itself. Each case builds a miniature
# repository under a temporary directory, the router fixture() writes, and runs the real
# check-workflow-files.sh in it, so the script under test is the file CI runs; the check's own
# rules 1 to 11 hold the fixture too, and it passes them. The boundary harnesses are described
# in .github/ci-notes/README.md.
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
check "and says what rules 12 to 17 held" \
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
# has <text> <string>: true/false for check, a fixed-string match: these strings hold [ and $,
# which contains would read as a regex.
has() { grep -Fq -- "$2" <<<"$1" && echo true || echo false; }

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

summary "rules 12 to 17 of check-workflow-files.sh"
