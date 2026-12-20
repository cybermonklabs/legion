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
# merge group, the merge bot's staging push and the scheduled run get the check from, as the real
# ci.yaml holds them, ci-ok's need of that job, and the push trigger of the bot's branches that the
# job's if: tests.
router() {
  replace "$1/.github/workflows/ci.yaml" "on: [pull_request]" $'on:\n  pull_request:\n  push:\n    branches: [\'automation/merge-bot/**\']'
  replace "$1/.github/workflows/ci.yaml" "    needs: [app, image, lint]" "    needs: [app, image, lint, private-names]"
  cat >> "$1/.github/workflows/ci.yaml" <<'YAML'
  targets:
    runs-on: ubuntu-24.04
    steps:
      - name: Select the tests
        run: echo select
  private-names:
    name: ${{ (github.event_name == 'merge_group' || github.event_name == 'push' && github.run_attempt == '1') && 'private-names' || github.event_name == 'schedule' && 'private-names (schedule)' || 'private-names (not run)' }}
    if: ((github.event_name == 'merge_group' || github.event_name == 'push' && github.run_attempt == '1')) || github.event_name == 'schedule'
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
replace "$root/.github/workflows/ci.yaml" "'private-names' || github.event_name == 'schedule' && 'private-names (schedule)' || 'private-names (not run)'" \
  "'public-names' || github.event_name == 'schedule' && 'public-names (schedule)' || 'public-names (not run)'"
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
group_if="(github.event_name == 'merge_group' || github.event_name == 'push' && github.run_attempt == '1')"
for drift in name if first-attempt push-arm needs secret verdict; do
  root=$(fixture "router-drift-$drift")
  router "$root"
  case $drift in
    name) replace "$root/.github/workflows/ci.yaml" "'private-names (not run)'" "'private-names (skipped)'"
          want="job private-names carries \`name: \${{ $group_if && 'private-names' || github.event_name == 'schedule' && 'private-names (schedule)' || 'private-names (skipped)' }}\`: give it" ;;
    if) replace "$root/.github/workflows/ci.yaml" "    if: ($group_if) || github.event_name == 'schedule'" \
          "    if: \${{ ($group_if) || github.event_name == 'schedule' || github.event_name == 'workflow_dispatch' }}"
        want="job private-names carries \`if: ($group_if) || github.event_name == 'schedule' || github.event_name == 'workflow_dispatch'\`: give it" ;;
    # The shape before a merge group's failed jobs could be re-run: a re-run could not clear a
    # scan that an infrastructure failure cut.
    first-attempt) replace "$root/.github/workflows/ci.yaml" "    if: ($group_if) || github.event_name == 'schedule'" \
                     "    if: ((github.event_name == 'merge_group' || github.event_name == 'push') && github.run_attempt == '1') || github.event_name == 'schedule'"
                   want="job private-names carries \`if: ((github.event_name == 'merge_group' || github.event_name == 'push') && github.run_attempt == '1') || github.event_name == 'schedule'\`: give it" ;;
    # The shape before the merge bot's staging push: no run of the bot's push would post the check.
    push-arm) replace "$root/.github/workflows/ci.yaml" "    if: ($group_if) || github.event_name == 'schedule'" \
                "    if: (github.event_name == 'merge_group') || github.event_name == 'schedule'"
              want="job private-names carries \`if: (github.event_name == 'merge_group') || github.event_name == 'schedule'\`: give it" ;;
    needs) replace "$root/.github/workflows/ci.yaml" "  private-names:" $'  private-names:\n    needs: targets'
           want="job private-names needs targets: it needs no job" ;;
    secret) replace "$root/.github/workflows/ci.yaml" "          PRIVATE_NAME_PUBLIC_ONLY: 'yes'" \
              "          PRIVATE_NAME_TERMS: \${{ secrets.PRIVATE_NAME_TERMS }}"
            want="job private-names reads a secret: a merge group runs a pull request's own copy of this file" ;;
    verdict) replace "$root/.github/workflows/ci.yaml" "    needs: [app, image, lint, private-names]" "    needs: [app, image, lint]"
             want="job ci-ok does not need private-names: main's ruleset requires ci-ok, not the check's own run, so the verdict must judge private-names wherever it ran, and on a merge group and on the merge bot's staging push it would post before private-names ends" ;;
  esac
  run_check "$root"
  check "$drift: fails" "$(is "$status" 1)"
  check "$drift: names the drift" "$(has "$out" "::error file=.github/workflows/ci.yaml::$want")"
done

summary "the workflow private-name guards"
