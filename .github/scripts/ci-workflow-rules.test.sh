#!/usr/bin/env bash
# Tests for the workflow rules that guard private names and keep stored secrets, ID tokens and
# private-network access out of the results workflows, plus GitHub's branch-filter restriction.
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

# has <text> <string>: true/false for check, a fixed-string match: these strings hold [ and $,
# which contains would read as a regex.
has() { grep -Fq -- "$2" <<<"$1" && echo true || echo false; }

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

echo "case: the results workflows refuse stored secrets, ID tokens and private-network access"
# Each refusal starts from a clean pair of workflows and changes one credential boundary.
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

# results_step <id>: the lines of one step of job go-checks in the passing file, as the file
# spells them, with no newline after the last.
results_step() {
  awk -v job="  go-checks:" -v id="      - id: $1" '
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

results_refused "a workflow_call that declares a secret" \
  "$refused_at's on.workflow_call holds \[\"inputs\", \"secrets\"\], where it holds exactly the one key inputs: rule 19 (k)" \
  $'        default: ci\n' $'        default: ci\n    secrets:\n      CONFIG:\n        required: true\n'
caller_refused "a branches key beside branches-ignore" \
  "$caller_refused_at's on.push holds \[\"branches\", \"branches-ignore\"\], where it holds the one key branches-ignore: rule 19 (k)" \
  "    branches-ignore:" $'    branches: [\'**\']\n    branches-ignore:'
caller_refused "secrets: inherit in the caller" \
  "$caller_refused_at job ci-results has the key secrets, where its keys are exactly permissions and uses: rule 19 (p)" \
  "$call_uses" "$call_uses"$'\n    secrets: inherit'
caller_refused "a secrets: mapping in the caller" \
  "$caller_refused_at job ci-results has the key secrets, where its keys are exactly permissions and uses: rule 19 (p)" \
  "$call_uses" "$call_uses"$'\n    secrets:\n      CONFIG: ${{ secrets.CONFIG }}'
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

summary "the workflow credential and private-name guards, and GitHub's branch-filter restriction"
