#!/usr/bin/env bash
# Tests for the workflow rules that guard private names: the merge-group private-names job of
# check-workflow-files.sh.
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

summary "the workflow private-name guards"
