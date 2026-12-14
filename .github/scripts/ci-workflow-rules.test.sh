#!/usr/bin/env bash
# Tests for the workflow rule that holds the private-names job, a check main's ruleset requires,
# to a merge group's first attempt and a scheduled run.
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

summary "the private-names job's name and condition"
