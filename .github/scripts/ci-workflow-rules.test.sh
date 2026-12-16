#!/usr/bin/env bash
<<<<<<< HEAD
# Tests for rules 12 to 17 of `check-workflow-files.sh`, the rules of `ci_workflow_rules.py` that
# hold ci.yaml's router and the workflows beside it: no push condition in a job or step condition of
# ci.yaml or a file only ci.yaml calls (12), the re-run term in every job's `if:` (13), the cache
# key and path
# pairs between the fill workflows and every restore (14), no merge-group workflow but ci.yaml
# (15), the job shapes ci-ok's accounting reads and the verdict jobs' cancellation condition (16),
# and the browser-binaries fill's texts (17).
=======
# Tests for rules 12 to 14, 18 and 19 of check-workflow-files.sh: push conditions, the
# merge-group private-names job, cache save and restore pairs, and the CI-results rules.
# Each case builds a miniature repository and runs the real check-workflow-files.sh in it.
>>>>>>> origin/main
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

# calls_workflow <root>: a `suite` job of ci.yaml that calls .github/workflows/suite.yaml, whose
# `rows` job builds ./cmd/app, with the verdict job's need that goes with it, as ci.yaml's
# envoy-go-legs job calls ci-job-envoy-go.yaml.
calls_workflow() {
  local root=$1
  replace "$root/.github/workflows/ci.yaml" "    needs: [app, image, lint]" \
    "    needs: [app, image, lint, suite]"
  cat >> "$root/.github/workflows/ci.yaml" <<'YAML'
  suite:
    uses: ./.github/workflows/suite.yaml
YAML
  cat > "$root/.github/workflows/suite.yaml" <<'YAML'
name: Suite
on:
  workflow_call:
jobs:
  rows:
    runs-on: ubuntu-24.04
    steps:
      - name: Build the app
        run: go build ./cmd/app
        working-directory: mod
YAML
}

echo "case: the fixture passes every rule"
root=$(fixture plain)
run_check "$root"
check "exits 0" "$(is "$status" 0)"
<<<<<<< HEAD
check "and says what rules 12 to 17 held" \
=======
check "and says what rules 12 to 14, 18 and 19 held" \
>>>>>>> origin/main
  "$(contains "$out" '^.github/workflows/ci.yaml and the workflows it calls gate no job or step on a push')"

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

echo "case: a job of ci.yaml gated on a push, the comparison written the other way round"
root=$(fixture push-gated-job)
replace "$root/.github/workflows/ci.yaml" "    if: github.event_name == 'pull_request'" \
  "    if: \${{ 'push' != github.event_name }}"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the job and the comparison" \
  "$(has "$out" "job image has \`if: \${{ 'push' != github.event_name }}\`, which tests \`'push' != github.event_name\`")"
check "and nothing else" "$(contains "$out" '^1 problem(s) across ')"

echo "case: a comparison of github.ref or github.ref_name, and startsWith of github.ref, are no push gate"
# ci.yaml's own conditions compare github.ref with refs/heads/main on a dispatch; ci-route.sh, not
# this rule, holds which runs they admit.
root=$(fixture push-gate-free)
replace "$root/.github/workflows/ci.yaml" "    if: github.event_name == 'pull_request'" \
  "    if: github.event_name == 'pull_request' && github.ref != 'refs/heads/main' && github.ref_name != 'main' && !startsWith(github.ref, 'refs/heads/gh-readonly-queue/')"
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

echo "case: a family ci-caches.yaml fills that no workflow but ci-caches.yaml itself restores"
# ci-caches.yaml's own lookup of go-app reads nothing, so it does not make the fill a read one.
root=$(fixture cache-unrestored)
cache_workflow "$root"
replace "$root/.github/workflows/ci.yaml" 'key: go-app-${{ runner.os }}' 'key: go-other-${{ runner.os }}'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the family nothing restores" \
  "$(contains "$out" 'job fill saves cache family go-app, which no actions/cache/restore of a workflow of this repository but the fill workflows reads')"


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
# the save is held to it too, and it is a reader of the fill as ci.yaml's run is.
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
check "names no fill as unread: the release build reads it" \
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

cache_template_pairs() {
  cache_workflow "$1"
  save_key "$1" '${{ steps.go-app.outputs.cache-primary-key }}'
  replace "$1/.github/workflows/ci.yaml" 'key: go-app-${{ runner.os }}' \
    'key: go-app-${{ runner.os }}-${{ env.SOURCE_COMMIT }}'
  replace "$1/.github/workflows/ci-caches.yaml" 'key: go-app-${{ runner.os }}' \
    'key: go-app-${{ runner.os }}-${{ env.SOURCE_COMMIT }}'
  replace "$1/.github/workflows/ci.yaml" "      - name: Test the app" \
    $'      - uses: actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0\n        with:\n          path: /cache/pinned\n          key: go-app-${{ runner.os }}-${{ env.PINNED_COMMIT }}\n      - name: Test the app'
  cat >> "$1/.github/workflows/ci-caches.yaml" <<'YAML'
      - id: go-pinned
        uses: actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0
        with:
          path: /cache/pinned
          key: go-app-${{ runner.os }}-${{ env.PINNED_COMMIT }}
          lookup-only: true
      - uses: actions/cache/save@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0
        with:
          path: /cache/pinned
          key: ${{ steps.go-pinned.outputs.cache-primary-key }}
YAML
}

echo "case: each of two cache key templates in one family has its own matching paths and reader"
root=$(fixture cache-template-pairs)
cache_template_pairs "$root"
run_check "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: a second cache template's unmatched reader cannot borrow the first template's fill"
root=$(fixture cache-template-reader-drift)
cache_template_pairs "$root"
replace "$root/.github/workflows/ci.yaml" 'env.PINNED_COMMIT' 'env.MISSING_COMMIT'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the unmatched reader and its key" \
  "$(contains "$out" 'job app of .github/workflows/ci.yaml restores it under .*MISSING_COMMIT')"

echo "case: a third cache template with no CI reader cannot borrow either matched pair"
root=$(fixture cache-template-unread-save)
cache_template_pairs "$root"
cat >> "$root/.github/workflows/ci-caches.yaml" <<'YAML'
      - uses: actions/cache/save@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0
        with:
          path: /cache/orphan
          key: go-app-${{ runner.os }}-${{ env.ORPHAN_COMMIT }}
YAML
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the unread save's key" \
  "$(contains "$out" 'job fill saves family go-app under key .*ORPHAN_COMMIT.*, but job app')"

echo "case: a cache template's path drift is refused beside another complete pair"
root=$(fixture cache-template-path-drift)
cache_template_pairs "$root"
replace "$root/.github/workflows/ci.yaml" 'path: /cache/pinned' 'path: /cache/missing'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the paths of the matching key template" \
  "$(contains "$out" 'job fill saves family go-app from /cache/pinned, but job app of .github/workflows/ci.yaml restores it into /cache/missing')"

echo "case: an unread template's own fill lookup is no substitute for a CI reader"
root=$(fixture cache-template-self-read)
cache_template_pairs "$root"
replace "$root/.github/workflows/ci.yaml" \
  $'      - uses: actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0\n        with:\n          path: /cache/pinned\n          key: go-app-${{ runner.os }}-${{ env.PINNED_COMMIT }}\n' ''
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the save that only its own lookup reads" \
  "$(contains "$out" 'job fill saves family go-app under key .*PINNED_COMMIT.*, but job app')"

echo "case: a third restore template cannot borrow either complete cache pair"
root=$(fixture cache-template-unsaved-reader)
cache_template_pairs "$root"
replace "$root/.github/workflows/ci.yaml" "      - name: Test the app" \
  $'      - uses: actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0\n        with:\n          path: /cache/missing\n          key: go-app-${{ runner.os }}-${{ env.MISSING_COMMIT }}\n      - name: Test the app'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the reader no fill serves beside the two served readers" \
  "$(contains "$out" 'job app of .github/workflows/ci.yaml restores it under .*MISSING_COMMIT')"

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

# A job of ci.yaml that calls a local workflow gives it its steps, cache steps among them, so the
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


# action_cache_fixture <root>: cache_workflow's fixture with a local composite action
# (.github/actions/setup-bazel) that restores one shared bazel-repository cache per OS and
# architecture, as the real one does, beside a ci-caches.yaml job that fills it.
action_cache_fixture() {
  cache_workflow "$1"
  mkdir -p "$1/.github/actions/setup-bazel"
  cat > "$1/.github/actions/setup-bazel/action.yml" <<'YAML'
name: Set up Bazel
description: Restores the shared repository cache.
runs:
  using: composite
  steps:
    - uses: actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0
      with:
        path: /tmp/legion-bazel/repository-cache
        key: bazel-repository-${{ runner.os }}-${{ runner.arch }}-${{ github.sha }}
        restore-keys: bazel-repository-${{ runner.os }}-${{ runner.arch }}-
YAML
  replace "$1/.github/workflows/ci.yaml" "      - name: Test the app" \
    $'      - uses: ./.github/actions/setup-bazel\n      - name: Test the app'
  cat >> "$1/.github/workflows/ci-caches.yaml" <<'YAML'
  bazel-repository:
    runs-on: ubuntu-24.04
    steps:
      - uses: ./.github/actions/setup-bazel
      - uses: actions/cache/save@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0
        with:
          path: /tmp/legion-bazel/repository-cache
          key: bazel-repository-${{ runner.os }}-${{ runner.arch }}-${{ github.sha }}
YAML
}

echo "case: setup-bazel restores one shared repository cache per platform and no Bazel disk cache"
root=$(fixture cache-action-shared-repo)
action_cache_fixture "$root"
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "names no Bazel disk cache" "$(is "$(contains "$out" 'Bazel disk cache')" false)"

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
replace "$root/.github/workflows/ci.yaml" $'      - uses: ./.github/actions/setup-bazel\n' ''
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the family no workflow but the fill workflows restores" \
  "$(contains "$out" 'saves cache family bazel-repository, which no actions/cache/restore of a workflow of this repository but the fill workflows reads')"

echo "case: a composite call's cache cannot be filled under another suffix"
root=$(fixture cache-action-suffix)
action_cache_fixture "$root"
replace "$root/.github/workflows/ci-caches.yaml" \
  'key: bazel-repository-${{ runner.os }}-${{ runner.arch }}-${{ github.sha }}' \
  'key: bazel-repository-${{ runner.os }}-${{ runner.arch }}-${{ github.run_id }}'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names both keys and the call" \
  "$(contains "$out" 'job bazel-repository saves family bazel-repository under key `bazel-repository-.*-${{ github.run_id }}`, but action .github/actions/setup-bazel/action.yml restores it under .* where job app of .github/workflows/ci.yaml calls it')"

echo "case: a family only a composite action restores, with no save left"
root=$(fixture cache-action-unsaved)
action_cache_fixture "$root"
replace "$root/.github/workflows/ci-caches.yaml" \
  $'      - uses: actions/cache/save@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0\n        with:\n          path: /tmp/legion-bazel/repository-cache\n          key: bazel-repository-${{ runner.os }}-${{ runner.arch }}-${{ github.sha }}' ''
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the call, the action and the family no save writes" \
  "$(contains "$out" 'job app, through action .github/actions/setup-bazel/action.yml, restores cache family bazel-repository, which no actions/cache/save of any workflow or local action of this repository writes')"

# The remote cache holds the builds and test results a job reuses, so no actions/cache step of a
# workflow or local action may name a Bazel disk cache, by its family or its path.
echo "case: a setup-bazel restore of the Bazel disk cache"
root=$(fixture cache-action-disk-restore)
action_cache_fixture "$root"
cat >> "$root/.github/actions/setup-bazel/action.yml" <<'YAML'
    - name: Restore the disk cache
      uses: actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0
      with:
        path: /tmp/legion-bazel/disk-cache
        key: bazel-disk-${{ runner.os }}-${{ runner.arch }}-${{ github.sha }}
        restore-keys: bazel-disk-${{ runner.os }}-${{ runner.arch }}-
YAML
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the action, the step, its keys and path, and the rule" \
  "$(contains "$out" "file=.github/actions/setup-bazel/action.yml::step 'Restore the disk cache' uses actions/cache/restore on the Bazel disk cache (key \`bazel-disk-.*\`, restore-keys \`bazel-disk-.*-\`, path /tmp/legion-bazel/disk-cache), which no workflow or local action may save, restore or look up")"

echo "case: a fill's save of the Bazel disk cache's directory under another family"
root=$(fixture cache-fill-disk-path)
action_cache_fixture "$root"
cat >> "$root/.github/workflows/ci-caches.yaml" <<'YAML'
      - uses: actions/cache/save@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0
        with:
          path: /tmp/legion-bazel/disk-cache
          key: bazel-build-${{ runner.os }}-${{ runner.arch }}-${{ github.sha }}
YAML
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the fill, its job and step, and the path" \
  "$(contains "$out" "file=.github/workflows/ci-caches.yaml::job bazel-repository step 'actions/cache/save@55cc8345863c7cc4c66a329aec7e433d2d1c52a9' uses actions/cache/save on the Bazel disk cache (path /tmp/legion-bazel/disk-cache)")"

# A key or path that a step takes from an input names the Bazel disk cache as well: the action's
# defaults give it one, or a call does, here through a called workflow's own input.
echo "case: a composite action's input defaults name the Bazel disk cache"
root=$(fixture cache-action-disk-input-default)
action_cache_fixture "$root"
replace "$root/.github/actions/setup-bazel/action.yml" $'runs:\n' \
  $'inputs:\n  disk-key:\n    default: bazel-disk-Linux-X64-example\n  disk-path:\n    default: /tmp/legion-bazel/disk-cache\nruns:\n'
cat >> "$root/.github/actions/setup-bazel/action.yml" <<'YAML'
    - name: Cache the disk
      uses: actions/cache@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0
      with:
        key: ${{ inputs.disk-key }}
        path: ${{ inputs.disk-path }}
YAML
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the action, the step, and the key and path its defaults give it" \
  "$(contains "$out" "file=.github/actions/setup-bazel/action.yml::step 'Cache the disk' uses actions/cache on the Bazel disk cache (key \`bazel-disk-Linux-X64-example\`, path /tmp/legion-bazel/disk-cache), which no workflow or local action may save, restore or look up")"

echo "case: a called workflow's input names the Bazel disk cache through its call of a composite action"
root=$(fixture cache-action-disk-input-call)
action_cache_fixture "$root"
calls_workflow "$root"
replace "$root/.github/actions/setup-bazel/action.yml" $'runs:\n' \
  $'inputs:\n  disk-key:\n    required: false\n  disk-path:\n    required: false\nruns:\n'
cat >> "$root/.github/actions/setup-bazel/action.yml" <<'YAML'
    - name: Cache the disk
      uses: actions/cache@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0
      with:
        key: ${{ inputs.disk-key }}
        path: ${{ inputs.disk-path }}
YAML
replace "$root/.github/workflows/suite.yaml" $'  workflow_call:\n' \
  $'  workflow_call:\n    inputs:\n      cache-key:\n        type: string\n        required: true\n'
replace "$root/.github/workflows/ci.yaml" '    uses: ./.github/workflows/suite.yaml' \
  $'    uses: ./.github/workflows/suite.yaml\n    with:\n      cache-key: bazel-disk-suite'
replace "$root/.github/workflows/suite.yaml" "      - name: Build the app" \
  $'      - uses: ./.github/actions/setup-bazel\n        with:\n          disk-key: ${{ inputs.cache-key }}\n          disk-path: /tmp/legion-bazel/disk-cache\n      - name: Build the app'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the called workflow's job, the action, the step, and the key and path the call gives it" \
  "$(contains "$out" "file=.github/workflows/suite.yaml::job rows, through action .github/actions/setup-bazel, step 'Cache the disk' uses actions/cache on the Bazel disk cache (key \`bazel-disk-suite\`, path /tmp/legion-bazel/disk-cache)")"
check "and holds the restore that call makes to a save of its family" \
  "$(contains "$out" 'file=.github/workflows/suite.yaml::job rows, through action .github/actions/setup-bazel/action.yml, restores cache family bazel-disk-suite, which no actions/cache/save this check can read writes')"
check "names no call that gives the action no disk input" "$(is "$(contains "$out" 'job app, through action .github/actions/setup-bazel, step')" false)"

echo "case: a composite call's restore key reads an input: its default is filled, and another call's value is refused"
root=$(fixture cache-action-input-key)
action_cache_fixture "$root"
replace "$root/.github/actions/setup-bazel/action.yml" $'runs:\n' $'inputs:\n  flavor:\n    default: shared\nruns:\n'
replace "$root/.github/actions/setup-bazel/action.yml" \
  'key: bazel-repository-${{ runner.os }}-${{ runner.arch }}-${{ github.sha }}' \
  'key: bazel-repository-${{ runner.os }}-${{ runner.arch }}-${{ inputs.FLAVOR }}-${{ github.sha }}'
replace "$root/.github/workflows/ci-caches.yaml" \
  'key: bazel-repository-${{ runner.os }}-${{ runner.arch }}-${{ github.sha }}' \
  'key: bazel-repository-${{ runner.os }}-${{ runner.arch }}-shared-${{ github.sha }}'
run_check "$root"
check "a call that leaves the input out is filled under its default" "$(is "$status" 0)"
replace "$root/.github/workflows/ci.yaml" $'      - uses: ./.github/actions/setup-bazel\n' \
  $'      - uses: ./.github/actions/setup-bazel\n        with:\n          flavor: other\n'
run_check "$root"
check "a call that gives it another value fails" "$(is "$status" 1)"
check "names that call's own key" \
  "$(contains "$out" 'job app restores cache family bazel-repository through action .github/actions/setup-bazel/action.yml under `bazel-repository-.*-other-${{ github.sha }}`, but no save of a fill workflow is under that key')"

echo "case: a composite call's restore key reads an input that has no value in the call"
root=$(fixture cache-action-input-unresolved)
action_cache_fixture "$root"
replace "$root/.github/actions/setup-bazel/action.yml" $'runs:\n' $'inputs:\n  flavor:\n    required: true\nruns:\n'
replace "$root/.github/actions/setup-bazel/action.yml" \
  'key: bazel-repository-${{ runner.os }}-${{ runner.arch }}-${{ github.sha }}' \
  'key: bazel-repository-${{ runner.os }}-${{ runner.arch }}-${{ inputs.flavor }}-${{ github.sha }}'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the call and the input its key still reads" \
  "$(contains "$out" 'job app restores cache family bazel-repository through action .github/actions/setup-bazel/action.yml under key `bazel-repository-.*-${{ inputs.flavor }}-.*` into /tmp/legion-bazel/repository-cache, a key or a path that still reads an input of the action')"

# matrix_action_fill <root>: a repository-cache fill with an input-dependent key, so matrix
# resolution changes which calls its saves serve.
matrix_action_fill() {
  action_cache_fixture "$1"
  replace "$1/.github/actions/setup-bazel/action.yml" $'runs:\n' \
    $'inputs:\n  flavor:\n    default: X64\nruns:\n'
  replace "$1/.github/actions/setup-bazel/action.yml" \
    'key: bazel-repository-${{ runner.os }}-${{ runner.arch }}-${{ github.sha }}' \
    'key: bazel-repository-${{ runner.os }}-${{ runner.arch }}-${{ inputs.flavor }}-${{ github.sha }}'
  replace "$1/.github/workflows/ci.yaml" "      - name: Build" \
    $'      - uses: ./.github/actions/setup-bazel\n        with:\n          flavor: ARM64\n      - name: Build'
  replace "$1/.github/workflows/ci-caches.yaml" $'  bazel-repository:\n    runs-on: ubuntu-24.04' \
    $'  bazel-repository:\n    strategy:\n      matrix:\n        arch: [X64, ARM64]\n        exclude: [{arch: ARM64}]\n        include: [{arch: ARM64}]\n    runs-on: ubuntu-24.04'
  replace "$1/.github/workflows/ci-caches.yaml" \
    'key: bazel-repository-${{ runner.os }}-${{ runner.arch }}-${{ github.sha }}' \
    'key: bazel-repository-${{ runner.os }}-${{ runner.arch }}-${{ matrix.arch }}-${{ github.sha }}'
}

echo "case: a cache input that reads a runtime-only matrix refuses the cache read"
root=$(fixture cache-action-dynamic-refused)
matrix_action_fill "$root"
replace "$root/.github/workflows/ci-caches.yaml" \
  $'        arch: [X64, ARM64]\n        exclude: [{arch: ARM64}]\n        include: [{arch: ARM64}]' \
  '        include: ${{ fromJSON(needs.bazel-platforms.outputs.platforms) }}'
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the workflow and the cache input it cannot resolve" \
  "$(contains "$out" 'file=.github/workflows/ci-caches.yaml::cannot read repository input: .*cannot resolve cache inputs:.*known only at run time')"

echo "case: native matrix axes, excludes and includes keep each input's own key"
root=$(fixture cache-action-native-matrix)
matrix_action_fill "$root"
run_check "$root"
check "the included platform has its own fill" "$(is "$status" 0)"
replace "$root/.github/workflows/ci-caches.yaml" '        include: [{arch: ARM64}]' ''
run_check "$root"
check "an excluded platform with no include is unserved" "$(is "$status" 1)"
check "names image, not app" "$(contains "$out" 'job image restores cache family bazel-repository.*but no save')"

# suite_bazel_cache <root>: the called workflow's rows job sets Bazel up too, so it restores the
# shared repository cache the fill saves.
suite_bazel_cache() {
  replace "$1/.github/workflows/suite.yaml" "      - name: Build the app" \
    $'      - uses: ./.github/actions/setup-bazel\n      - name: Build the app'
}

echo "case: a reusable workflow passes its caller's scalar input into the action's cache key"
root=$(fixture cache-action-workflow-input)
action_cache_fixture "$root"
calls_workflow "$root"
suite_bazel_cache "$root"
replace "$root/.github/actions/setup-bazel/action.yml" $'runs:\n' $'inputs:\n  flavor:\n    default: shared\nruns:\n'
replace "$root/.github/actions/setup-bazel/action.yml" \
  'key: bazel-repository-${{ runner.os }}-${{ runner.arch }}-${{ github.sha }}' \
  'key: bazel-repository-${{ runner.os }}-${{ runner.arch }}-${{ inputs.flavor }}-${{ github.sha }}'
replace "$root/.github/workflows/ci-caches.yaml" \
  'key: bazel-repository-${{ runner.os }}-${{ runner.arch }}-${{ github.sha }}' \
  'key: bazel-repository-${{ runner.os }}-${{ runner.arch }}-shared-${{ github.sha }}'
replace "$root/.github/workflows/suite.yaml" $'  workflow_call:\n' \
  $'  workflow_call:\n    inputs:\n      cache-flavor:\n        type: string\n        required: true\n'
replace "$root/.github/workflows/ci.yaml" '    uses: ./.github/workflows/suite.yaml' \
  $'    uses: ./.github/workflows/suite.yaml\n    with:\n      cache-flavor: shared'
replace "$root/.github/workflows/suite.yaml" $'      - uses: ./.github/actions/setup-bazel\n' \
  $'      - uses: ./.github/actions/setup-bazel\n        with:\n          flavor: ${{ inputs.cache-flavor }}\n'
run_check "$root"
check "the caller's own key is served" "$(is "$status" 0)"
replace "$root/.github/workflows/ci.yaml" '      cache-flavor: shared' '      cache-flavor: other'
run_check "$root"
check "another caller input cannot use that save" "$(is "$status" 1)"
check "names the called job and its own input's key" \
  "$(contains "$out" 'file=.github/workflows/suite.yaml::job rows restores cache family bazel-repository through action .github/actions/setup-bazel/action.yml under `bazel-repository-.*-other-${{ github.sha }}`, but no save')"

echo "case: a call with restore-cache false owes no repository-cache key"
root=$(fixture cache-action-disabled-restore-cache)
action_cache_fixture "$root"
replace "$root/.github/actions/setup-bazel/action.yml" $'runs:\n' \
  $'inputs:\n  restore-cache:\n    default: "true"\n  flavor:\n    default: shared\nruns:\n'
replace "$root/.github/actions/setup-bazel/action.yml" '    - uses: actions/cache/restore@' \
  $'    - if: inputs.restore-cache != \'false\'\n      uses: actions/cache/restore@'
replace "$root/.github/actions/setup-bazel/action.yml" \
  'key: bazel-repository-${{ runner.os }}-${{ runner.arch }}-${{ github.sha }}' \
  'key: bazel-repository-${{ runner.os }}-${{ runner.arch }}-${{ inputs.flavor }}-${{ github.sha }}'
replace "$root/.github/workflows/ci-caches.yaml" \
  'key: bazel-repository-${{ runner.os }}-${{ runner.arch }}-${{ github.sha }}' \
  'key: bazel-repository-${{ runner.os }}-${{ runner.arch }}-shared-${{ github.sha }}'
replace "$root/.github/workflows/ci.yaml" "      - name: Build" \
  $'      - uses: ./.github/actions/setup-bazel\n        with:\n          flavor: not-saved\n          restore-cache: false\n      - name: Build'
run_check "$root"
check "the disabled repository restore asks for no missing cache" "$(is "$status" 0)"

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

# bazel_cache_root <root> <dir>: setup-bazel's restore and ci-caches.yaml's save of the repository
# cache under <dir> in place of /tmp/legion-bazel, the two still naming the same path.
bazel_cache_root() {
  local file text old="path: /tmp/legion-bazel/repository-cache" new="path: $2/bazel-repository-cache"
  for file in "$1/.github/actions/setup-bazel/action.yml" "$1/.github/workflows/ci-caches.yaml"; do
    text=$(<"$file")
    if [[ $text != *"$old"* ]]; then
      echo "  FAIL: $file has no '$old' to replace" >&2
      return 1
    fi
    printf '%s\n' "${text//"$old"/"$new"}" > "$file"
  done
}

echo "case: a container: job restores setup-bazel's cache from a fixed path outside the work directory"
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
  echo "case: a container: job restores setup-bazel's cache under $dir from a bare fill's save"
  root=$(fixture "cache-action-container-$name")
  action_cache_fixture "$root"
  calls_workflow "$root"
  container_bazel_job "$root"
  bazel_cache_root "$root" "$dir"
  run_check "$root"
  check "fails" "$(is "$status" 1)"
  check "names the fill job, the action in the container job and the repository cache's path" \
    "$(contains "$out" "job bazel-repository saves family bazel-repository on the runner, and action .github/actions/setup-bazel/action.yml in job rows of .github/workflows/suite.yaml, which runs in a container:, restores it, naming $pattern/bazel-repository-cache:")"
done

echo "case: a bare job restores setup-bazel's cache under runner.temp from a bare fill's save"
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

<<<<<<< HEAD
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
=======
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

summary "rules 12 to 14, 18 and 19 of check-workflow-files.sh"
>>>>>>> origin/main
