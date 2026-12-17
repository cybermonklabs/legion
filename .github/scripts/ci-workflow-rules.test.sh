#!/usr/bin/env bash
# Tests for the workflow rules that guard private names and keep stored secrets, ID tokens and
# private-network access out of the results workflows, plus GitHub's branch-filter restriction.
#
# It needs python3 with PyYAML.
#
# Run from anywhere: .github/scripts/ci-workflow-rules.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# fixture <name>: a ci.yaml with the jobs app, image (a pull request's alone) and lint, and
# pr-title and ci-ok, the jobs main's ruleset requires, named as the real ci.yaml names them, with
# check-workflow-files.sh linked in. Echoes the fixture root.
fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/scripts" "$root/.github/workflows"
  ln -s "$script_dir/check-workflow-files.sh" "$root/.github/scripts/check-workflow-files.sh"
  cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: CI
on: [pull_request]
jobs:
  app:
    runs-on: ubuntu-24.04
    steps:
      - name: Test the app
        run: go test ./cmd/app ./lib
        working-directory: mod
  image:
    if: github.event_name == 'pull_request'
    runs-on: ubuntu-24.04
    steps:
      - name: Build
        run: go build ./...
  lint:
    runs-on: ubuntu-24.04
    steps:
      - name: Lint everything
        run: echo lint
  pr-title:
    name: ${{ github.event_name == 'workflow_dispatch' && 'pr-title (dispatch)' || github.event_name == 'schedule' && 'pr-title (schedule)' || 'pr-title' }}
    if: ${{ !github.event.pull_request.draft }}
    runs-on: ubuntu-24.04
    steps:
      - name: Check the pull request's text
        run: echo text
  ci-ok:
    name: ${{ github.event_name == 'workflow_dispatch' && github.ref != 'refs/heads/main' && 'ci-ok (dispatch)' || 'ci-ok' }}
    needs: [app, image, lint]
    if: ${{ !cancelled() }}
    runs-on: ubuntu-24.04
    steps:
      - name: Judge every job of this run
        run: echo verdict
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

# router <root>: the fixture's ci.yaml with the router job `targets` and the private-names job a
# merge group, the scheduled run and the merge bot's dispatch get the check from, as the real
# ci.yaml holds them.
router() {
  cat >> "$1/.github/workflows/ci.yaml" <<'YAML'
  targets:
    runs-on: ubuntu-24.04
    steps:
      - name: Select the tests
        run: echo select
  private-names:
    name: ${{ github.event_name == 'merge_group' && github.run_attempt == '1' && 'private-names' || github.event_name == 'schedule' && 'private-names (schedule)' || (github.event_name == 'workflow_dispatch' && github.run_attempt == '1' && (inputs.merge-bot-staging || inputs.merge-bot-intent != '') && inputs.job == '' && inputs.two-builds-previous == '' && (startsWith(github.ref, 'refs/heads/automation/merge-bot/') || startsWith(github.ref, 'refs/heads/gh-readonly-queue/main/'))) && 'private-names (dispatch)' || 'private-names (not run)' }}
    if: (github.event_name == 'merge_group' && github.run_attempt == '1') || github.event_name == 'schedule' || (github.event_name == 'workflow_dispatch' && github.run_attempt == '1' && (inputs.merge-bot-staging || inputs.merge-bot-intent != '') && inputs.job == '' && inputs.two-builds-previous == '' && (startsWith(github.ref, 'refs/heads/automation/merge-bot/') || startsWith(github.ref, 'refs/heads/gh-readonly-queue/main/')))
    runs-on: ubuntu-24.04
    steps:
      - name: Check the public rules
        env:
          PRIVATE_NAME_PUBLIC_ONLY: 'yes'
        run: echo names
YAML
}

echo "case: a router ci.yaml with its private-names job"
root=$(fixture router-private-names)
router "$root"
run_check "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: a router ci.yaml without a private-names job"
root=$(fixture router-no-private-names)
router "$root"
replace "$root/.github/workflows/ci.yaml" "  private-names:" "  public-names:"
replace "$root/.github/workflows/ci.yaml" "'private-names' || github.event_name == 'schedule' && 'private-names (schedule)'" \
  "'public-names' || github.event_name == 'schedule' && 'public-names (schedule)'"
replace "$root/.github/workflows/ci.yaml" "'private-names (dispatch)' || 'private-names (not run)'" \
  "'public-names (dispatch)' || 'public-names (not run)'"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the missing job" \
  "$(has "$out" "::error file=.github/workflows/ci.yaml::this file has no private-names job: no pull_request_target run comes on a merge group")"

echo "case: a ci.yaml with no router job is held to no rule 13"
root=$(fixture no-router)
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "and names no private-names job" "$(is "$(has "$out" "no private-names job")" false)"

echo "case: a private-names job that drifted from its shape"
bot_if="(github.event_name == 'workflow_dispatch' && github.run_attempt == '1' && (inputs.merge-bot-staging || inputs.merge-bot-intent != '') && inputs.job == '' && inputs.two-builds-previous == '' && (startsWith(github.ref, 'refs/heads/automation/merge-bot/') || startsWith(github.ref, 'refs/heads/gh-readonly-queue/main/')))"
for drift in name if bot-arm needs secret verdict; do
  root=$(fixture "router-drift-$drift")
  router "$root"
  case $drift in
    name) replace "$root/.github/workflows/ci.yaml" "'private-names (not run)'" "'private-names (skipped)'"
          want="job private-names carries \`name: \${{ github.event_name == 'merge_group' && github.run_attempt == '1' && 'private-names' || github.event_name == 'schedule' && 'private-names (schedule)' || $bot_if && 'private-names (dispatch)' || 'private-names (skipped)' }}\`: give it" ;;
    if) replace "$root/.github/workflows/ci.yaml" "    if: (github.event_name == 'merge_group' && github.run_attempt == '1') || github.event_name == 'schedule' || $bot_if" \
          "    if: \${{ (github.event_name == 'merge_group' && github.run_attempt == '1') || github.event_name == 'schedule' || github.event_name == 'workflow_dispatch' }}"
        want="job private-names carries \`if: (github.event_name == 'merge_group' && github.run_attempt == '1') || github.event_name == 'schedule' || github.event_name == 'workflow_dispatch'\`: give it" ;;
    # The shape before the merge bot's route: no run of the bot's dispatch would post the check.
    bot-arm) replace "$root/.github/workflows/ci.yaml" " || $bot_if"$'\n' $'\n'
             want="job private-names carries \`if: (github.event_name == 'merge_group' && github.run_attempt == '1') || github.event_name == 'schedule'\`: give it" ;;
    needs) replace "$root/.github/workflows/ci.yaml" "  private-names:" $'  private-names:\n    needs: targets'
           want="job private-names needs targets: it needs no job" ;;
    secret) replace "$root/.github/workflows/ci.yaml" "          PRIVATE_NAME_PUBLIC_ONLY: 'yes'" \
              "          PRIVATE_NAME_TERMS: \${{ secrets.PRIVATE_NAME_TERMS }}"
            want="job private-names reads a secret: a merge group runs a pull request's own copy of this file" ;;
    verdict) replace "$root/.github/workflows/ci.yaml" "    needs: [app, image, lint]" "    needs: [app, image, lint, private-names]"
             want="job ci-ok needs private-names, whose own check run is the required check private-names" ;;
  esac
  run_check "$root"
  check "$drift: fails" "$(is "$status" 1)"
  check "$drift: names the drift" "$(has "$out" "::error file=.github/workflows/ci.yaml::$want")"
done

echo "case: a ci.yaml whose dispatch declares merge-bot-staging: ci-ok must need private-names"
# The merge bot reads ci-ok alone, so on its staging dispatch the verdict needs the public scan.
staging_on=$'on:\n  pull_request:\n  workflow_dispatch:\n    inputs:\n      merge-bot-staging:\n        type: string\n        default: \'false\''
root=$(fixture router-staging-no-need)
router "$root"
replace "$root/.github/workflows/ci.yaml" "on: [pull_request]" "$staging_on"
run_check "$root"
check "without the need: fails" "$(is "$status" 1)"
check "  and names it" \
  "$(has "$out" "::error file=.github/workflows/ci.yaml::job ci-ok does not need private-names: the merge bot reads ci-ok alone")"
root=$(fixture router-staging-need)
router "$root"
replace "$root/.github/workflows/ci.yaml" "on: [pull_request]" "$staging_on"
replace "$root/.github/workflows/ci.yaml" "    needs: [app, image, lint]" "    needs: [app, image, lint, private-names]"
run_check "$root"
check "with the need: names no rule 13 fault of ci-ok" \
  "$(is "$(has "$out" "job ci-ok does not need private-names")$(has "$out" "job ci-ok needs private-names")" falsefalse)"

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
