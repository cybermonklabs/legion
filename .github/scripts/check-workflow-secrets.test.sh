#!/usr/bin/env bash
# Tests for `check-workflow-secrets.py`: a job that a pull request's events, the merge queue's group,
# a comment or another run can start names no stored secret, in any spelling GitHub reads (by dot,
# by index, in any case, the whole context, through the workflow's own `env:`), and neither does a
# local reusable workflow such a job calls, at any depth, nor one no local workflow calls; a job of
# any other event reads a stored secret only from the GitHub Environment that holds it (DEPLOY_KEY
# from `release`, PRIVATE_NAME_TERMS from `release` or `private-names`), and no job forwards one to
# a reusable workflow or hands it every secret with `secrets: inherit`; private-names.yaml's two
# jobs, the scan and the edit job, read the term list in their fixed shape alone, so a change of
# that shape that could run the pull request's code, read the list elsewhere or on a fork's path,
# add a job, a step or a scope, change which steps can fail the job or consume repair's time, is refused;
# pr-title-repair.yaml, the completion handler of old pr-title.yaml rows, holds its fixed trigger,
# condition, permissions and steps though it names no secret; a directory with no workflow, or one
# the check cannot read, is UNKNOWN, never clean; and the repository's own workflows pass.
#
# Each case writes workflows under a temporary directory and runs the check over that directory, so
# the check under test is the file CI runs. The trusted scanner's cases start from the repository's
# own private-names.yaml and change one thing in one named job, since its two jobs repeat many
# lines, and the handler's from its own pr-title-repair.yaml.
#
# Run from anywhere: .github/scripts/check-workflow-secrets.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check-workflow-secrets.py"
repo_root=$(cd "$script_dir/../.." && pwd)
trusted_file="$repo_root/.github/workflows/private-names.yaml"
handler_file="$repo_root/.github/workflows/pr-title-repair.yaml"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# fixture <name>: an empty workflow directory under a fresh root. Echoes the root.
fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/workflows"
  echo "$root"
}

# run_check <root>: sets `out` to the combined output and `status` to the exit code.
run_check() {
  set +e
  out=$(PYTHONDONTWRITEBYTECODE=1 python3 "$check_script" "$1" 2>&1)
  status=$?
  set -e
}

# workflow <trigger> <environment lines> <expression>: one job whose one step maps the expression.
workflow() {
  # shellcheck disable=SC2016 # the `${{ … }}` is the workflow's own text, written literally
  printf 'on: %s\njobs:\n  test:\n    runs-on: ubuntu-24.04\n%s    steps:\n      - env:\n          VALUE: ${{ %s }}\n        run: ":"\n' \
    "$1" "$2" "$3"
}

# one <name> <file> <text>: a fixture holding that one workflow, checked. Echoes nothing.
one() {
  local root
  root=$(fixture "$1")
  printf '%s' "$3" > "$root/.github/workflows/$2"
  run_check "$root"
}

# mutate <file> <where> <old> <new>: replaces the only literal occurrence of <old> with <new> in the
# job <where> names, from its `  <job>:` line to the next line of the jobs mapping or of the file,
# or in the whole file where <where> is `workflow`. private-names.yaml's two jobs repeat many lines,
# so a change names its job. A text without exactly one occurrence there fails the run, so a case
# cannot pass by changing nothing.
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
# <source> under its own name, with each change in turn (mutate), checked. Where the repository
# holds no such file, `status` is `missing`.
from_repo() {
  local source=$1 root file
  root=$(fixture "$2")
  shift 2
  if [ ! -f "$source" ]; then
    status=missing
    out="no $source"
    return
  fi
  file="$root/.github/workflows/$(basename "$source")"
  cp "$source" "$file"
  while [ $# -gt 0 ]; do
    mutate "$file" "$1" "$2" "$3"
    shift 3
  done
  run_check "$root"
}

release=$'    environment: release\n'
names_env=$'    environment: private-names\n'

echo "case: a pull request's job that names a stored secret, in each spelling GitHub reads"
n=0
for trigger in pull_request pull_request_target pull_request_review pull_request_review_comment merge_group issue_comment workflow_run; do
  for expression in "secrets.DEPLOY_KEY" "secrets['DEPLOY_KEY']" 'secrets["DEPLOY_KEY"]' "secrets.deploy_key" \
    "SECRETS.PRIVATE_NAME_TERMS" "secrets . DEPLOY_KEY" "toJSON(secrets)" "secrets[inputs.name]" "format('{0}', secrets)" \
    "format('}}{0}', secrets.DEPLOY_KEY)" "format('it''s }}', secrets.DEPLOY_KEY)"; do
    n=$((n + 1))
    one "planted-$n" ci.yaml "$(workflow "$trigger" "" "$expression")"
    check "$trigger, $expression: exits 1" "$(is "$status" 1)"
    check "$trigger, $expression: names the file and job" "$(contains "$out" '^::error::.github/workflows/ci.yaml: job test: ')"
  done
done
one planted-names ci.yaml "$(workflow pull_request "" "secrets['PRIVATE_NAME_TERMS']")"
check "names the secret it read" "$(contains "$out" 'stored secret PRIVATE_NAME_TERMS')"
one planted-whole ci.yaml "$(workflow pull_request "" "toJSON(secrets)")"
check "names a read of the whole context as such" "$(contains "$out" '<the whole secrets context or a computed name>')"

echo "case: the generated token, a comment and a string literal name no stored secret"
one token-dot ci.yaml "$(workflow pull_request "" "secrets.GITHUB_TOKEN")"
check "secrets.GITHUB_TOKEN on a pull request: exits 0" "$(is "$status" 0)"
one token-index ci.yaml "$(workflow merge_group "" "secrets['github_token']")"
check "secrets['github_token'] on a merge group: exits 0" "$(is "$status" 0)"
one token-github ci.yaml "$(workflow pull_request "" "github.token")"
check "github.token: exits 0" "$(is "$status" 0)"
# shellcheck disable=SC2016 # the `${{ … }}` is the workflow's own text
one comment ci.yaml "$(printf '# ${{ secrets.DEPLOY_KEY }}\n%s' "$(workflow pull_request "" "format('secrets.{0}', 'DEPLOY_KEY')")")"
check "a comment and a literal that spell secrets.DEPLOY_KEY: exits 0" "$(is "$status" 0)"
one step-id ci.yaml "$(workflow pull_request "" "steps.secrets.outputs.value")"
check "a step whose id is secrets: exits 0" "$(is "$status" 0)"

echo "case: a workflow's own env reaches every job"
# shellcheck disable=SC2016 # the `${{ … }}` is the workflow's own text
one workflow-env ci.yaml "$(printf 'env:\n  TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}\n%s' "$(workflow pull_request "" "github.token")")"
check "a stored secret in the workflow's env, on a pull request: exits 1" "$(is "$status" 1)"
check "charges the job it reaches" "$(contains "$out" '^::error::.github/workflows/ci.yaml: job test: ')"
# shellcheck disable=SC2016 # the `${{ … }}` is the workflow's own text
one workflow-env-push release.yaml "$(printf 'env:\n  KEY: ${{ secrets.DEPLOY_KEY }}\n%s' "$(workflow push "$release" "github.token")")"
check "the same on a push job on release: exits 0" "$(is "$status" 0)"

echo "case: an Environment admits no stored secret into a pull request's job"
one pr-release ci.yaml "$(workflow pull_request "$release" "secrets.DEPLOY_KEY")"
check "a pull request's job on release that reads DEPLOY_KEY: exits 1" "$(is "$status" 1)"
one pr-names ci.yaml "$(workflow pull_request "$names_env" "secrets.PRIVATE_NAME_TERMS")"
check "a pull request's job on private-names that reads the list: exits 1" "$(is "$status" 1)"

echo "case: a job of any other event reads a stored secret only from the Environment that holds it"
n=0
for trigger in push workflow_dispatch schedule '[push, workflow_dispatch]'; do
  n=$((n + 1))
  one "deploy-bare-$n" release.yaml "$(workflow "$trigger" "" "secrets.DEPLOY_KEY")"
  check "$trigger, DEPLOY_KEY with no Environment: exits 1" "$(is "$status" 1)"
  one "deploy-release-$n" release.yaml "$(workflow "$trigger" "$release" "secrets.DEPLOY_KEY")"
  check "$trigger, DEPLOY_KEY on release: exits 0" "$(is "$status" 0)"
done
one deploy-names release.yaml "$(workflow push "$names_env" "secrets.DEPLOY_KEY")"
check "DEPLOY_KEY on private-names: exits 1" "$(is "$status" 1)"
check "says DEPLOY_KEY is release's" "$(contains "$out" 'DEPLOY_KEY is read only on the Environment release')"
one deploy-mapping release.yaml "$(workflow push $'    environment:\n      name: release\n      deployment: false\n' "secrets.DEPLOY_KEY")"
check "DEPLOY_KEY on release written as a mapping with deployment: false: exits 0" "$(is "$status" 0)"
one terms-names docs.yaml "$(workflow push "$names_env" "secrets.PRIVATE_NAME_TERMS")"
check "PRIVATE_NAME_TERMS on private-names: exits 0" "$(is "$status" 0)"
one terms-release release.yaml "$(workflow push "$release" "secrets.PRIVATE_NAME_TERMS")"
check "PRIVATE_NAME_TERMS on release: exits 0" "$(is "$status" 0)"
one terms-other docs.yaml "$(workflow push $'    environment: github-pages\n' "secrets.PRIVATE_NAME_TERMS")"
check "PRIVATE_NAME_TERMS on another Environment: exits 1" "$(is "$status" 1)"
one other-secret release.yaml "$(workflow push "$release" "secrets.NPM_TOKEN")"
check "a secret outside the allowed list, on release: exits 1" "$(is "$status" 1)"
check "says it is outside the allowed list" "$(contains "$out" 'NPM_TOKEN is outside the allowed list')"
one whole-release release.yaml "$(workflow push "$release" "toJSON(secrets)")"
check "the whole context, on release: exits 1" "$(is "$status" 1)"
one dynamic-env release.yaml "$(workflow push $'    environment: ${{ inputs.where }}\n' "secrets.DEPLOY_KEY")"
check "an Environment named by an expression: exits 1" "$(is "$status" 1)"

echo "case: a local reusable workflow runs under its caller's events"
root=$(fixture called-by-pr)
printf 'on: pull_request\njobs:\n  caller:\n    uses: ./.github/workflows/called.yml\n' > "$root/.github/workflows/ci.yaml"
workflow workflow_call "$release" "secrets.DEPLOY_KEY" > "$root/.github/workflows/called.yml"
run_check "$root"
check "a workflow a pull request's job calls, reading DEPLOY_KEY on release: exits 1" "$(is "$status" 1)"
check "names the called file's job" "$(contains "$out" '^::error::.github/workflows/called.yml: job test: ')"
root=$(fixture called-nested)
printf 'on: merge_group\njobs:\n  caller:\n    uses: ./.github/workflows/middle.yaml\n' > "$root/.github/workflows/ci.yaml"
printf 'on: workflow_call\njobs:\n  middle:\n    uses: ./.github/workflows/leaf.yaml\n' > "$root/.github/workflows/middle.yaml"
workflow workflow_call "$release" "secrets.DEPLOY_KEY" > "$root/.github/workflows/leaf.yaml"
run_check "$root"
check "two calls down from a merge group: exits 1, naming the leaf" \
  "$(is "$status:$(contains "$out" '^::error::.github/workflows/leaf.yaml: job test: ')" 1:true)"
root=$(fixture called-by-push)
printf 'on: push\njobs:\n  caller:\n    uses: ./.github/workflows/called.yml\n' > "$root/.github/workflows/release.yaml"
workflow workflow_call "$release" "secrets.DEPLOY_KEY" > "$root/.github/workflows/called.yml"
run_check "$root"
check "the same workflow called by a push job alone: exits 0" "$(is "$status" 0)"
one uncalled called.yml "$(workflow workflow_call "$release" "secrets.DEPLOY_KEY")"
check "a reusable workflow no local workflow calls, whose callers are unknown: exits 1" "$(is "$status" 1)"

echo "case: no job forwards a stored secret or hands over every secret"
one inherit-pr ci.yaml $'on: pull_request\njobs:\n  test:\n    uses: ./.github/workflows/called.yaml\n    secrets: inherit\n'
check "secrets: inherit on a pull request's call: exits 1" "$(is "$status" 1)"
check "names inherit" "$(contains "$out" 'secrets: inherit')"
one inherit-push release.yaml $'on: push\njobs:\n  test:\n    uses: ./.github/workflows/called.yaml\n    secrets: inherit\n'
check "secrets: inherit on a push's call: exits 1" "$(is "$status" 1)"
# shellcheck disable=SC2016 # the `${{ … }}` is the workflow's own text
one forward-push release.yaml $'on: push\njobs:\n  test:\n    uses: ./.github/workflows/called.yaml\n    secrets:\n      TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}\n'
check "a push's call that forwards the term list: exits 1" "$(is "$status" 1)"
check "says the called workflow reads it from its own Environment" "$(contains "$out" "the called workflow's job reads it from its own Environment")"
# shellcheck disable=SC2016 # the `${{ … }}` is the workflow's own text
one forward-token ci.yaml $'on: pull_request\njobs:\n  test:\n    uses: ./.github/workflows/called.yaml\n    secrets:\n      TOKEN: ${{ secrets.GITHUB_TOKEN }}\n'
check "a pull request's call that forwards GITHUB_TOKEN alone: exits 0" "$(is "$status" 0)"

echo "case: private-names.yaml's two jobs read the term list, in their fixed shape alone"
check "the repository holds .github/workflows/private-names.yaml" "$(is "$([ -f "$trusted_file" ] && echo yes)" yes)"
from_repo "$trusted_file" trusted-as-is
check "the repository's private-names.yaml as it is: exits 0" "$(is "$status" 0)"
echo "case: G-real-scanners: the two jobs, the edit job's conditional fork step among them, pass as they are"
check "G-real-scanners: private-names.yaml holds the jobs private-names and pr-title" \
  "$(is "$(python3 -c 'import sys, yaml; print(" ".join(sorted(yaml.safe_load(open(sys.argv[1]))["jobs"])))' "$trusted_file")" "pr-title private-names")"
check "G-real-scanners: both jobs as they are: exits 0" "$(is "$status" 0)"
check "G-real-scanners: says how many workflows it read" "$(contains "$out" '^check-workflow-secrets: [0-9][0-9]* workflows checked')"
# refuses <label> <where> <the reason, a regex> <old> <new>: one change of private-names.yaml, in
# the job <where> names or in the whole file (`workflow`), which the check refuses naming that
# reason as that job's first unmet requirement (the job private-names', for a change of the whole
# file, which each job reports).
n=0
refuses() {
  local job=$2
  [ "$job" != workflow ] || job=private-names
  n=$((n + 1))
  from_repo "$trusted_file" "trusted-$n" "$2" "$4" "$5"
  check "$1: exits 1" "$(is "$status" 1)"
  check "$1: says why" "$(contains "$out" "job $job: names stored secret PRIVATE_NAME_TERMS, and only this job in its fixed shape may read it on pull_request_target, but $3")"
}
tree_env=$'          PRIVATE_NAME_SCAN_ROOT: ${{ github.workspace }}/candidate\n'
text_env=$'          GH_TOKEN: ${{ github.token }}\n'
echo "case: G-existing: each refusal of the scan job private-names"
refuses "the tree scan runs the head's copy of the script" private-names \
  "step 3, the scan of candidate/ runs .*candidate/.github/scripts/check-private-names.sh.*, not .*trusted/.github/scripts/check-private-names.sh" \
  '"$GITHUB_WORKSPACE/trusted/.github/scripts/check-private-names.sh"' '"$GITHUB_WORKSPACE/candidate/.github/scripts/check-private-names.sh"'
refuses "the text scan runs the head's copy of its script" private-names \
  "step 4, the check of the pull request.s text runs .*candidate/.github/scripts/check-pr-text.sh.*, not .*trusted/.github/scripts/check-pr-text.sh" \
  '"$GITHUB_WORKSPACE/trusted/.github/scripts/check-pr-text.sh"' '"$GITHUB_WORKSPACE/candidate/.github/scripts/check-pr-text.sh"'
refuses "the scripts' checkout takes the head" private-names \
  "step 1, the checkout of main.s commit at trusted/ carries another with: than its fixed one: ref is not in it; its fixed with: is .path: trusted., .persist-credentials: false." \
  $'          path: trusted\n' $'          ref: ${{ github.event.pull_request.head.sha }}\n          path: trusted\n'
refuses "the scripts' checkout carries a key of its own" private-names "step 1, the checkout of main.s commit at trusted/ carries env, which" \
  $'          path: trusted\n' $'          path: trusted\n        env:\n          BASH_ENV: x\n'
refuses "the scripts' checkout takes a tag, not a commit" private-names \
  "step 1, the checkout of main.s commit at trusted/ uses .actions/checkout@v4., not actions/checkout pinned to a commit" \
  $'whose scripts run\n        uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1' \
  $'whose scripts run\n        uses: actions/checkout@v4'
refuses "the head's checkout uses another action" private-names \
  "step 2, the checkout of the head at candidate/ uses .some-org/x@3d3c42e5aac5ba805825da76410c181273ba90b1., not actions/checkout pinned to a commit" \
  $'read and never run\n        uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1' \
  $'read and never run\n        uses: some-org/x@3d3c42e5aac5ba805825da76410c181273ba90b1'
refuses "the head's checkout carries env" private-names "step 2, the checkout of the head at candidate/ carries env, which can change what it runs" \
  $'          path: candidate\n          persist-credentials: false\n' \
  $'          path: candidate\n          persist-credentials: false\n        env:\n          BASH_ENV: candidate/x\n'
refuses "the head's checkout keeps its credential" private-names \
  "step 2, the checkout of the head at candidate/ carries another with: than its fixed one: persist-credentials is true, not false" \
  $'          path: candidate\n          persist-credentials: false\n' $'          path: candidate\n          persist-credentials: true\n'
refuses "a job beside the scanner" workflow "its workflow holds jobs beside pr-title, private-names .build., which" \
  $'jobs:\n' $'jobs:\n  build:\n    runs-on: ubuntu-24.04\n    steps:\n      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1\n        with:\n          ref: ${{ github.event.pull_request.head.sha }}\n      - run: bun install\n'
refuses "a step of its own beside the four" private-names "it does not run exactly its 4 steps" $'    steps:\n' $'    steps:\n      - run: bun install\n'
refuses "the tree scan's working-directory" private-names "step 3, the scan of candidate/ carries working-directory, which" \
  "$tree_env" "$tree_env"$'        working-directory: candidate\n'
refuses "the text check's shell" private-names "step 4, the check of the pull request.s text carries shell, which" \
  $'        if: ${{ !cancelled() }}\n' $'        if: ${{ !cancelled() }}\n        shell: sh\n'
refuses "BASH_ENV in the tree scan's env" private-names "step 3, the scan of candidate/ carries another env: than its fixed one: BASH_ENV is not in it; its fixed env: is " \
  "$tree_env" "$tree_env"$'          BASH_ENV: candidate/x\n'
refuses "BASH_ENV in the text check's env" private-names "step 4, the check of the pull request.s text carries another env: than its fixed one: BASH_ENV is not in it" \
  "$text_env" "$text_env"$'          BASH_ENV: candidate/x\n'
# A reason is printed on one `::error::` line, so a value of any length or shape stays on its line:
# YAML folds a long one and writes a nested one over several lines, which cuts the reason in two.
refuses "a long value in the tree scan's env" private-names \
  "step 3, the scan of candidate/ carries another env: than its fixed one: PRIVATE_NAME_SCAN_ROOT is .*would fold past its eightieth column, not .*/candidate; its fixed env: is " \
  "$tree_env" $'          PRIVATE_NAME_SCAN_ROOT: ${{ github.workspace }}/candidate, a value a dump of eighty columns would fold past its eightieth column\n'
refuses "a nested value in the tree scan's env" private-names \
  "step 3, the scan of candidate/ carries another env: than its fixed one: PRIVATE_NAME_SCAN_ROOT is ..candidate., .other.., not .*/candidate" \
  "$tree_env" $'          PRIVATE_NAME_SCAN_ROOT:\n            - candidate\n            - other\n'
refuses "a job env beside the timeout" private-names "the job.s env sets BASH_ENV, which reaches every step" \
  $'      JOB_TIMEOUT_MINUTES: 10' $'      BASH_ENV: candidate/x\n      JOB_TIMEOUT_MINUTES: 10'
refuses "job defaults" private-names "the job carries defaults, which can change what its steps run" \
  $'    timeout-minutes: 10\n' $'    timeout-minutes: 10\n    defaults:\n      run:\n        working-directory: candidate\n'
refuses "a job container" private-names "the job carries container, which can change what its steps run" \
  $'    timeout-minutes: 10\n' $'    timeout-minutes: 10\n    container: node:24\n'
refuses "a runner of its own" private-names "it runs on self-hosted, not a GitHub-hosted runner" \
  $'    runs-on: ubuntu-24.04\n' $'    runs-on: self-hosted\n'
refuses "the workflow's permissions" workflow "its workflow.s permissions are not {}" $'permissions: {}\n' $'permissions:\n  contents: read\n'
refuses "a workflow default that moves every run into the head" workflow "its workflow carries defaults, which can change" \
  $'permissions: {}\n' $'permissions: {}\n\ndefaults:\n  run:\n    working-directory: candidate\n'
refuses "no Environment" private-names "its environment is not private-names" $'    environment:\n      name: private-names\n      deployment: false\n' ''
refuses "another Environment" private-names "its environment is not private-names" $'      name: private-names\n' $'      name: release\n'
refuses "a second trigger" workflow "its workflow runs on pull_request_target, push, not on pull_request_target alone" \
  $'  pull_request_target:\n' $'  push:\n  pull_request_target:\n'
refuses "a write scope" private-names "its permissions are not contents, issues and pull-requests read alone" \
  $'      pull-requests: read\n' $'      pull-requests: write\n'
same='github.event.pull_request.head.repo.id == github.event.pull_request.base.repo.id'
refuses "no if: that keeps a fork's pull request out" private-names "its if: is not " \
  "    if: $same && !(github.event.changes.title || github.event.changes.body) && (github.event.action != 'edited' || github.event.changes.base)"$'\n' ''
from_repo "$trusted_file" trusted-deploy-key private-names "$tree_env" "$tree_env"$'          KEY: ${{ secrets.DEPLOY_KEY }}\n'
check "the job reads DEPLOY_KEY too: exits 1, as any pull request's job reading it does" \
  "$(is "$status:$(contains "$out" 'names stored secret DEPLOY_KEY, PRIVATE_NAME_TERMS, but pull_request_target can start it')" 1:true)"
root=$(fixture trusted-elsewhere)
status=missing
if [ -f "$trusted_file" ]; then
  cp "$trusted_file" "$root/.github/workflows/other.yaml"
  run_check "$root"
fi
check "the same job in a file of another name: exits 1" "$(is "$status" 1)"

echo "case: G-secret-fork: no step a fork's edit runs checks out its head or names the list, and neither does the job"
terms_line=$'          PRIVATE_NAME_TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}\n'
refuses "G-secret-fork: the edit job's head checkout without SAME" pr-title \
  "step 2, the checkout of the head at candidate/ carries no if:, not .if: $same." \
  "        if: $same"$'\n        timeout-minutes: 2\n        uses:' $'        timeout-minutes: 2\n        uses:'
refuses "G-secret-fork: the edit job's scan with the list, without SAME" pr-title \
  "step 3, the scan of candidate/ carries no if:, not .if: $same." \
  "        if: $same"$'\n        timeout-minutes: 2\n        env:\n          PRIVATE_NAME_TERMS' $'        timeout-minutes: 2\n        env:\n          PRIVATE_NAME_TERMS'
refuses "G-secret-fork: the edit job's text check with the list, without SAME" pr-title \
  "step 4, the check of the pull request.s text with the list carries .if: .{{ !cancelled() }}., not .if: .{{ !cancelled() && $same }}." \
  "        if: \${{ !cancelled() && $same }}"$'\n' $'        if: ${{ !cancelled() }}\n'
refuses "G-secret-fork: the list in the fork step's env" pr-title \
  "step 5, the public-only check of a fork.s text carries another env: than its fixed one: PRIVATE_NAME_TERMS is not in it" \
  $'          PRIVATE_NAME_PUBLIC_ONLY: \'yes\'\n' $'          PRIVATE_NAME_PUBLIC_ONLY: \'yes\'\n'"$terms_line"
refuses "G-secret-fork: the fork step reads the list, not the public rules alone" pr-title \
  "step 5, the public-only check of a fork.s text carries another env: than its fixed one: PRIVATE_NAME_PUBLIC_ONLY is missing; PRIVATE_NAME_TERMS is not in it" \
  $'          PRIVATE_NAME_PUBLIC_ONLY: \'yes\'\n' "$terms_line"
refuses "G-secret-fork: the list in the edit job's env" pr-title "the job.s env sets PRIVATE_NAME_TERMS, which reaches every step" \
  $'      JOB_TIMEOUT_MINUTES: 21' $'      PRIVATE_NAME_TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}\n      JOB_TIMEOUT_MINUTES: 21'
refuses "G-secret-fork: the list as the edit job's JOB_TIMEOUT_MINUTES" pr-title \
  "the job.s own keys name stored secret PRIVATE_NAME_TERMS, which only the fixed env: of a step may" \
  $'      JOB_TIMEOUT_MINUTES: 21 #' $'      JOB_TIMEOUT_MINUTES: ${{ secrets.PRIVATE_NAME_TERMS }} #'
refuses "G-secret-fork: the list in the fork step's name" pr-title \
  "step 5, the public-only check of a fork.s text names stored secret PRIVATE_NAME_TERMS in its name, which only its fixed env: may" \
  $'      - name: Check a fork\'s title' $'      - name: ${{ secrets.PRIVATE_NAME_TERMS }} Check a fork\'s title'
refuses "G-secret-fork: the list in the repair step's env" pr-title \
  "step 7, the repair of the head.s newest pr-title.yaml row carries another env: than its fixed one: PRIVATE_NAME_TERMS is not in it" \
  $'          PR_UPDATED_AT: ${{ github.event.pull_request.updated_at }}\n' $'          PR_UPDATED_AT: ${{ github.event.pull_request.updated_at }}\n'"$terms_line"

echo "case: G-secret-origin: the list is read only for a pull request of this repository, and only by main's scripts"
refuses "G-secret-origin: the scan job's if: without SAME" private-names "its if: is not .$same && " \
  "    if: $same && " '    if: true && '
refuses "G-secret-origin: the edit job's scan runs the head's copy of the script" pr-title \
  "step 3, the scan of candidate/ runs .*candidate/.github/scripts/check-private-names.sh.*, not .*trusted/.github/scripts/check-private-names.sh" \
  '"$GITHUB_WORKSPACE/trusted/.github/scripts/check-private-names.sh"' '"$GITHUB_WORKSPACE/candidate/.github/scripts/check-private-names.sh"'
refuses "G-secret-origin: the edit job's text check with the list runs the head's copy of its script" pr-title \
  "step 4, the check of the pull request.s text with the list runs .*candidate/.github/scripts/check-pr-text.sh.*, not .*trusted/.github/scripts/check-pr-text.sh" \
  $'PRIVATE_NAME_TERMS }}\n        run: |\n          "$GITHUB_WORKSPACE/trusted/' $'PRIVATE_NAME_TERMS }}\n        run: |\n          "$GITHUB_WORKSPACE/candidate/'
refuses "G-secret-origin: the fork step runs the head's copy of its script" pr-title \
  "step 5, the public-only check of a fork.s text runs .*candidate/.github/scripts/check-pr-text.sh.*, not .*trusted/.github/scripts/check-pr-text.sh" \
  $'\'yes\'\n        run: |\n          "$GITHUB_WORKSPACE/trusted/' $'\'yes\'\n        run: |\n          "$GITHUB_WORKSPACE/candidate/'
refuses "G-secret-origin: Go set up from the head's tools module" pr-title \
  "step 6, the setup of Go for the repair carries another with: than its fixed one: go-version-file is candidate/tools/go.mod, not trusted/tools/go.mod" \
  $'          go-version-file: trusted/tools/go.mod\n' $'          go-version-file: candidate/tools/go.mod\n'
refuses "G-secret-origin: the repair helper built from the head's tools" pr-title \
  "step 7, the repair of the head.s newest pr-title.yaml row carries .working-directory: candidate/tools., not .working-directory: trusted/tools." \
  $'        working-directory: trusted/tools\n' $'        working-directory: candidate/tools\n'

echo "case: G-shape: no job, step, scope, Environment, checkout or command beyond the two jobs' fixed ones"
refuses "G-shape: a third job" workflow "its workflow holds jobs beside pr-title, private-names .notes., which run outside these requirements" \
  $'jobs:\n' $'jobs:\n  notes:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: echo notes\n'
refuses "G-shape: a step of the edit job's own" pr-title "it does not run exactly its 7 steps" \
  $'    steps:\n' $'    steps:\n      - run: go build ./...\n'
refuses "G-shape: a scope beyond the edit job's" pr-title \
  "its permissions are not actions write and contents, issues and pull-requests read alone" \
  $'      actions: write\n' $'      actions: write\n      checks: write\n'
refuses "G-shape: actions: write on the scan job" private-names "its permissions are not contents, issues and pull-requests read alone" \
  $'      contents: read\n' $'      actions: write\n      contents: read\n'
refuses "G-shape: the edit job on another Environment" pr-title "its environment is not private-names" \
  $'      name: private-names\n' $'      name: release\n'
refuses "G-shape: the edit job's scripts' checkout takes the head" pr-title \
  "step 1, the checkout of main.s commit at trusted/ carries another with: than its fixed one: ref is not in it" \
  $'          path: trusted\n' $'          ref: ${{ github.event.pull_request.head.sha }}\n          path: trusted\n'
refuses "G-shape: the edit job's head checkout takes the branch, not the event's commit" pr-title \
  "step 2, the checkout of the head at candidate/ carries another with: than its fixed one: ref is .*head.ref.*, not .*head.sha" \
  $'          ref: ${{ github.event.pull_request.head.sha }}\n' $'          ref: ${{ github.event.pull_request.head.ref }}\n'
refuses "G-shape: another command in the repair step" pr-title \
  "step 7, the repair of the head.s newest pr-title.yaml row runs .go run ./ci/cmd/other " \
  'go run ./ci/cmd/pr-title-repair' 'go run ./ci/cmd/other'
refuses "G-shape: setup-go by a tag" pr-title \
  "step 6, the setup of Go for the repair uses .actions/setup-go@v6., not actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e" \
  'actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e' 'actions/setup-go@v6'
refuses "G-shape: setup-go under another id" pr-title \
  "step 6, the setup of Go for the repair carries .id: go., not .id: setup-go." \
  $'        id: setup-go\n' $'        id: go\n'
refuses "G-shape: the repair runs where Go was not set up" pr-title \
  "step 7, the repair of the head.s newest pr-title.yaml row carries .if: .{{ always() }}., not .if: .{{ !cancelled() && steps.setup-go.outcome == .success. }}." \
  $'        if: ${{ !cancelled() && steps.setup-go.outcome == \'success\' }}\n' $'        if: ${{ always() }}\n'
refuses "G-shape: a container on the edit job" pr-title "the job carries container, which can change what its steps run" \
  $'    timeout-minutes: 21\n' $'    timeout-minutes: 21\n    container: golang:1\n'
refuses "G-shape: the edit job's if: that runs it on every event" pr-title \
  "its if: is not .(github.event.changes.title || github.event.changes.body)." \
  $'    if: (github.event.changes.title || github.event.changes.body)\n' $'    if: always()\n'
from_repo "$trusted_file" g-shape-no-list pr-title "$terms_line$tree_env" "$tree_env" \
  pr-title "$text_env$terms_line" "$text_env" pr-title $'    steps:\n' $'    steps:\n      - run: bun install\n'
check "G-shape: the edit job, reading no list, with a step of its own: exits 1" "$(is "$status" 1)"
check "G-shape: the edit job, reading no list, with a step of its own: says why" \
  "$(contains "$out" "job pr-title: reads no stored secret, but is one of the two jobs of private-names.yaml, which hold their fixed shape on pull_request_target, and it does not run exactly its 7 steps")"

echo "case: bounded edit steps leave Go setup and repair their 6 minutes within the 21-minute job"
from_repo "$trusted_file" edit-limits-as-is
check "the repository's private-names.yaml, with the edit job's limits: exits 0" "$(is "$status" 0)"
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
refuses "the edit job's step 1 without timeout-minutes" pr-title \
  "step 1, the checkout of main.s commit at trusted/ carries no timeout-minutes:, not .timeout-minutes: 2." \
  $'whose scripts run\n        timeout-minutes: 2\n        uses:' $'whose scripts run\n        uses:'
refuses "the edit job's step 2 with timeout-minutes: 9" pr-title \
  "step 2, the checkout of the head at candidate/ carries .timeout-minutes: 9., not .timeout-minutes: 2." \
  "        if: $same"$'\n        timeout-minutes: 2\n        uses:' \
  "        if: $same"$'\n        timeout-minutes: 9\n        uses:'
refuses "the edit job's step 3 without timeout-minutes" pr-title \
  "step 3, the scan of candidate/ carries no timeout-minutes:, not .timeout-minutes: 2." \
  "        if: $same"$'\n        timeout-minutes: 2\n        env:' "        if: $same"$'\n        env:'
edit_text_keys="        if: \${{ !cancelled() && $same }}"$'\n        timeout-minutes: 7\n        env:\n'
fork_text_if="        if: \${{ !cancelled() && !($same) }}"$'\n'
step_wait=$'          STEP_TIMEOUT_MINUTES: 7 # this step\'s timeout-minutes, for gh-read.sh\'s wait\n'
refuses "the edit job's step 4 without timeout-minutes" pr-title \
  "step 4, the check of the pull request.s text with the list carries no timeout-minutes:, not .timeout-minutes: 7." \
  "$edit_text_keys" "        if: \${{ !cancelled() && $same }}"$'\n        env:\n'
refuses "the edit job's step 4 with timeout-minutes: \"7\", a string and no number" pr-title \
  "step 4, the check of the pull request.s text with the list carries .timeout-minutes: .7.., not .timeout-minutes: 7." \
  "$edit_text_keys" "        if: \${{ !cancelled() && $same }}"$'\n        timeout-minutes: "7"\n        env:\n'
refuses "the edit job's step 5 with timeout-minutes: 9" pr-title \
  "step 5, the public-only check of a fork.s text carries .timeout-minutes: 9., not .timeout-minutes: 7." \
  "$fork_text_if"$'        timeout-minutes: 7\n' "$fork_text_if"$'        timeout-minutes: 9\n'
refuses "the edit job's step 4 without STEP_TIMEOUT_MINUTES" pr-title \
  "step 4, the check of the pull request.s text with the list carries another env: than its fixed one: STEP_TIMEOUT_MINUTES is missing" \
  "$edit_text_keys$step_wait" "$edit_text_keys"
from_repo "$trusted_file" edit-job-limit pr-title $'    timeout-minutes: 21\n' $'    timeout-minutes: 10\n' \
  pr-title $'      JOB_TIMEOUT_MINUTES: 21 #' $'      JOB_TIMEOUT_MINUTES: 10 #'
check "the edit job with timeout-minutes and JOB_TIMEOUT_MINUTES: 10: exits 1" "$(is "$status" 1)"
check "the edit job with timeout-minutes and JOB_TIMEOUT_MINUTES: 10: says why" \
  "$(contains "$out" "job pr-title: names stored secret PRIVATE_NAME_TERMS, and only this job in its fixed shape may read it on pull_request_target, but its timeout-minutes is not the integer 21, which leaves steps 6 and 7 their 6 minutes after the preceding steps. 13, plus 2 minutes for setup and post steps")"
from_repo "$trusted_file" edit-job-limit-string pr-title $'    timeout-minutes: 21\n' $'    timeout-minutes: "21"\n' \
  pr-title $'      JOB_TIMEOUT_MINUTES: 21 #' $'      JOB_TIMEOUT_MINUTES: "21" #'
check "the edit job with timeout-minutes and JOB_TIMEOUT_MINUTES: \"21\": exits 1" "$(is "$status" 1)"
check "the edit job with timeout-minutes and JOB_TIMEOUT_MINUTES: \"21\": says why" \
  "$(contains "$out" "job pr-title: .*its timeout-minutes is not the integer 21")"
refuses "the scan job's step 4 with timeout-minutes: 7" private-names \
  "step 4, the check of the pull request.s text carries timeout-minutes, which can change what it runs" \
  $'        if: ${{ !cancelled() }}\n' $'        if: ${{ !cancelled() }}\n        timeout-minutes: 7\n'

echo "case: the edit job's Go setup and repair alone carry continue-on-error, each stopping at 3 minutes, so the text check alone decides pr-title"
from_repo "$trusted_file" conclusion-as-is
check "the repository's private-names.yaml, its steps 6 and 7 carrying continue-on-error and timeout-minutes: exits 0" "$(is "$status" 0)"
go_keys=$'        continue-on-error: true\n        timeout-minutes: 3\n        uses: actions/setup-go'
repair_keys=$'        continue-on-error: true\n        timeout-minutes: 3\n        working-directory:'
refuses "the Go setup without continue-on-error" pr-title \
  "step 6, the setup of Go for the repair carries no continue-on-error:, not .continue-on-error: true." \
  "$go_keys" $'        timeout-minutes: 3\n        uses: actions/setup-go'
refuses "the Go setup without timeout-minutes" pr-title \
  "step 6, the setup of Go for the repair carries no timeout-minutes:, not .timeout-minutes: 3." \
  "$go_keys" $'        continue-on-error: true\n        uses: actions/setup-go'
refuses "the repair without continue-on-error" pr-title \
  "step 7, the repair of the head.s newest pr-title.yaml row carries no continue-on-error:, not .continue-on-error: true." \
  "$repair_keys" $'        timeout-minutes: 3\n        working-directory:'
refuses "the repair with continue-on-error: false" pr-title \
  "step 7, the repair of the head.s newest pr-title.yaml row carries .continue-on-error: false., not .continue-on-error: true." \
  "$repair_keys" $'        continue-on-error: false\n        timeout-minutes: 3\n        working-directory:'
refuses "the repair with continue-on-error: 1, a number and no boolean" pr-title \
  "step 7, the repair of the head.s newest pr-title.yaml row carries .continue-on-error: 1., not .continue-on-error: true." \
  "$repair_keys" $'        continue-on-error: 1\n        timeout-minutes: 3\n        working-directory:'
refuses "the repair with timeout-minutes: 9" pr-title \
  "step 7, the repair of the head.s newest pr-title.yaml row carries .timeout-minutes: 9., not .timeout-minutes: 3." \
  "$repair_keys" $'        continue-on-error: true\n        timeout-minutes: 9\n        working-directory:'
refuses "the repair with timeout-minutes: \"3\", a string and no number" pr-title \
  "step 7, the repair of the head.s newest pr-title.yaml row carries .timeout-minutes: .3.., not .timeout-minutes: 3." \
  "$repair_keys" $'        continue-on-error: true\n        timeout-minutes: "3"\n        working-directory:'
refuses "the edit job's text check with the list carries continue-on-error" pr-title \
  "step 4, the check of the pull request.s text with the list carries continue-on-error, which would let the job succeed where this step fails" \
  "        if: \${{ !cancelled() && $same }}"$'\n' "        if: \${{ !cancelled() && $same }}"$'\n        continue-on-error: true\n'
refuses "the scan job's scan of candidate/ carries continue-on-error" private-names \
  "step 3, the scan of candidate/ carries continue-on-error, which would let the job succeed where this step fails" \
  "$tree_env" "$tree_env"$'        continue-on-error: true\n'

echo "case: G-handler: the completion handler of old pr-title.yaml rows holds its fixed shape, though it names no secret"
check "G-handler: the repository holds .github/workflows/pr-title-repair.yaml" "$(is "$([ -f "$handler_file" ] && echo yes)" yes)"
from_repo "$handler_file" g-handler-as-is
check "G-handler: the handler as it is: exits 0" "$(is "$status" 0)"
# handler_refuses <label> <where> <the reason, a regex> <old> <new>: one change of the handler, which
# the check refuses naming that reason as the handler's first unmet requirement.
handler_refuses() {
  n=$((n + 1))
  from_repo "$handler_file" "g-handler-$n" "$2" "$4" "$5"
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

echo "case: a directory the check cannot read in full is UNKNOWN, never clean"
root=$(fixture empty)
run_check "$root"
check "no workflow file: exits 1" "$(is "$status" 1)"
check "says UNKNOWN" "$(contains "$out" 'UNKNOWN')"
one not-yaml ci.yaml $'on: [pull_request\njobs: {\n'
check "a file that is not YAML: exits 1" "$(is "$status" 1)"
check "says UNKNOWN for that file" "$(contains "$out" 'UNKNOWN.*ci.yaml')"
one no-trigger ci.yaml $'jobs:\n  test:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: ":"\n'
check "a workflow with no trigger: exits 1" "$(is "$status" 1)"

echo "case: the repository's own workflows keep every stored secret behind a main-only Environment"
run_check "$repo_root"
check "exits 0" "$(is "$status" 0)"
check "says how many workflows it read" "$(contains "$out" '^check-workflow-secrets: [0-9][0-9]* workflows checked')"

summary "check-workflow-secrets.py"
