#!/usr/bin/env bash
# Tests for `check-workflow-secrets.py`: a job that a pull request's events, the merge queue's group,
# a comment or another run can start names no stored secret, in any spelling GitHub reads (by dot,
# by index, in any case, the whole context, through the workflow's own `env:`), and neither does a
# local reusable workflow such a job calls, at any depth, nor one no local workflow calls; a job of
# any other event reads a stored secret only from the GitHub Environment that holds it (DEPLOY_KEY
# from `release`, PRIVATE_NAME_TERMS from `release` or `private-names`), and no job forwards one to
# a reusable workflow or hands it every secret with `secrets: inherit`; private-names.yaml's job
# reads the term list in its fixed shape alone, so a change of that shape that could run the pull
# request's code, or read the list elsewhere, is refused; a directory with no workflow, or one the
# check cannot read, is UNKNOWN, never clean; every job a fork's pull request run reaches runs with a
# literal `cache-mode: none`, read on each path that reaches it, no `cache-mode` is an expression or
# sits in a workflow a `none` caller calls, every restore of a workflow a fork's run reaches and of
# every composite action skips a fork's run by the same-repository pair, and every job of a
# pull_request_target or workflow_run workflow holds its pair (rules 5 to 8, one case a row of the
# plan's "Test rows: the CI rule", CR1 to CR20; CR17 is a run of the check over the base, and CR19
# a case of check-workflow-files.test.sh); and the repository's own workflows pass.
#
# Each case writes workflows under a temporary directory and runs the check over that directory, so
# the check under test is the file CI runs. The trusted scanner's cases start from the repository's
# own private-names.yaml and change one thing.
#
# Run from anywhere: .github/scripts/check-workflow-secrets.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check-workflow-secrets.py"
repo_root=$(cd "$script_dir/../.." && pwd)
trusted_file="$repo_root/.github/workflows/private-names.yaml"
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
# The job is denied the Actions cache (`cache-mode: none`), so rule 5 passes it on any trigger and
# a case reads the secret rules alone.
workflow() {
  # shellcheck disable=SC2016 # the `${{ … }}` is the workflow's own text, written literally
  printf 'on: %s\njobs:\n  test:\n    runs-on: ubuntu-24.04\n    cache-mode: none\n%s    steps:\n      - env:\n          VALUE: ${{ %s }}\n        run: ":"\n' \
    "$1" "$2" "$3"
}

# one <name> <file> <text>: a fixture holding that one workflow, checked. Echoes nothing.
one() {
  local root
  root=$(fixture "$1")
  printf '%s' "$3" > "$root/.github/workflows/$2"
  run_check "$root"
}

# mutate <file> <old> <new>: replaces the only literal occurrence of <old> with <new>. A file
# without exactly one occurrence fails the run, so a case cannot pass by changing nothing.
mutate() {
  python3 - "$1" "$2" "$3" <<'PY'
import sys

path, old, new = sys.argv[1:4]
text = open(path).read()
if text.count(old) != 1:
    sys.exit(f"{path}: expected exactly one occurrence of {old!r}, found {text.count(old)}")
open(path, "w").write(text.replace(old, new))
PY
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
one forward-token ci.yaml $'on: pull_request\njobs:\n  test:\n    cache-mode: none\n    uses: ./.github/workflows/called.yaml\n    secrets:\n      TOKEN: ${{ secrets.GITHUB_TOKEN }}\n'
check "a pull request's call that forwards GITHUB_TOKEN alone: exits 0" "$(is "$status" 0)"

echo "case: private-names.yaml's job reads the term list, in its fixed shape alone"
# trusted <name> [old new]: a fixture holding the repository's private-names.yaml, with one change.
trusted() {
  local root
  root=$(fixture "$1")
  if [ ! -f "$trusted_file" ]; then
    status=missing
    out="no $trusted_file"
    return
  fi
  cp "$trusted_file" "$root/.github/workflows/private-names.yaml"
  if [ $# -eq 3 ]; then mutate "$root/.github/workflows/private-names.yaml" "$2" "$3"; fi
  run_check "$root"
}
check "the repository holds .github/workflows/private-names.yaml" "$(is "$([ -f "$trusted_file" ] && echo yes)" yes)"
trusted trusted-as-is
check "the repository's private-names.yaml as it is: exits 0" "$(is "$status" 0)"
# refuses <label> <the reason, a regex> <old> <new>: one change of private-names.yaml, which the
# check refuses naming that reason as the job's first unmet requirement.
n=0
refuses() {
  n=$((n + 1))
  trusted "trusted-$n" "$3" "$4"
  check "$1: exits 1" "$(is "$status" 1)"
  check "$1: says why" "$(contains "$out" "job private-names: names stored secret PRIVATE_NAME_TERMS, and only this job in its fixed shape may read it on pull_request_target, but $2")"
}
tree_env=$'          PRIVATE_NAME_SCAN_ROOT: ${{ github.workspace }}/candidate\n'
text_env=$'          GH_TOKEN: ${{ github.token }}\n'
refuses "the tree scan runs the head's copy of the script" \
  "step 3, the scan of candidate/ runs .*candidate/.github/scripts/check-private-names.sh.*, not .*trusted/.github/scripts/check-private-names.sh" \
  '"$GITHUB_WORKSPACE/trusted/.github/scripts/check-private-names.sh"' '"$GITHUB_WORKSPACE/candidate/.github/scripts/check-private-names.sh"'
refuses "the text scan runs the head's copy of its script" \
  "step 4, the check of the pull request.s text runs .*candidate/.github/scripts/check-pr-text.sh.*, not .*trusted/.github/scripts/check-pr-text.sh" \
  '"$GITHUB_WORKSPACE/trusted/.github/scripts/check-pr-text.sh"' '"$GITHUB_WORKSPACE/candidate/.github/scripts/check-pr-text.sh"'
refuses "the scripts' checkout takes the head" \
  "step 1, the checkout of main.s commit at trusted/ carries another with: than its fixed one: ref is not in it; its fixed with: is .path: trusted., .persist-credentials: false." \
  $'          path: trusted\n' $'          ref: ${{ github.event.pull_request.head.sha }}\n          path: trusted\n'
refuses "the scripts' checkout carries a key of its own" "step 1, the checkout of main.s commit at trusted/ carries env, which" \
  $'          path: trusted\n' $'          path: trusted\n        env:\n          BASH_ENV: x\n'
refuses "the scripts' checkout takes a tag, not a commit" \
  "step 1, the checkout of main.s commit at trusted/ uses .actions/checkout@v4., not actions/checkout pinned to a commit" \
  $'whose scripts run\n        uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1' \
  $'whose scripts run\n        uses: actions/checkout@v4'
refuses "the head's checkout uses another action" \
  "step 2, the checkout of the head at candidate/ uses .some-org/x@3d3c42e5aac5ba805825da76410c181273ba90b1., not actions/checkout pinned to a commit" \
  $'read and never run\n        uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1' \
  $'read and never run\n        uses: some-org/x@3d3c42e5aac5ba805825da76410c181273ba90b1'
refuses "the head's checkout carries env" "step 2, the checkout of the head at candidate/ carries env, which can change what it runs" \
  $'          path: candidate\n          persist-credentials: false\n' \
  $'          path: candidate\n          persist-credentials: false\n        env:\n          BASH_ENV: candidate/x\n'
refuses "the head's checkout keeps its credential" \
  "step 2, the checkout of the head at candidate/ carries another with: than its fixed one: persist-credentials is true, not false" \
  $'          path: candidate\n          persist-credentials: false\n' $'          path: candidate\n          persist-credentials: true\n'
refuses "a job beside the scanner" "its workflow holds jobs beside private-names .build., which" \
  $'jobs:\n' $'jobs:\n  build:\n    runs-on: ubuntu-24.04\n    steps:\n      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1\n        with:\n          ref: ${{ github.event.pull_request.head.sha }}\n      - run: bun install\n'
refuses "a step of its own beside the four" "it does not run exactly its 4 steps" $'    steps:\n' $'    steps:\n      - run: bun install\n'
refuses "the tree scan's working-directory" "step 3, the scan of candidate/ carries working-directory, which" \
  "$tree_env" "$tree_env"$'        working-directory: candidate\n'
refuses "the text check's shell" "step 4, the check of the pull request.s text carries shell, which" \
  $'        if: ${{ !cancelled() }}\n' $'        if: ${{ !cancelled() }}\n        shell: sh\n'
refuses "BASH_ENV in the tree scan's env" "step 3, the scan of candidate/ carries another env: than its fixed one: BASH_ENV is not in it; its fixed env: is " \
  "$tree_env" "$tree_env"$'          BASH_ENV: candidate/x\n'
refuses "BASH_ENV in the text check's env" "step 4, the check of the pull request.s text carries another env: than its fixed one: BASH_ENV is not in it" \
  "$text_env" "$text_env"$'          BASH_ENV: candidate/x\n'
# A reason is printed on one `::error::` line, so a value of any length or shape stays on its line:
# YAML folds a long one and writes a nested one over several lines, which cuts the reason in two.
refuses "a long value in the tree scan's env" \
  "step 3, the scan of candidate/ carries another env: than its fixed one: PRIVATE_NAME_SCAN_ROOT is .*would fold past its eightieth column, not .*/candidate; its fixed env: is " \
  "$tree_env" $'          PRIVATE_NAME_SCAN_ROOT: ${{ github.workspace }}/candidate, a value a dump of eighty columns would fold past its eightieth column\n'
refuses "a nested value in the tree scan's env" \
  "step 3, the scan of candidate/ carries another env: than its fixed one: PRIVATE_NAME_SCAN_ROOT is ..candidate., .other.., not .*/candidate" \
  "$tree_env" $'          PRIVATE_NAME_SCAN_ROOT:\n            - candidate\n            - other\n'
refuses "a job env beside the timeout" "the job.s env sets BASH_ENV, which reaches every step" \
  $'      JOB_TIMEOUT_MINUTES: 10' $'      BASH_ENV: candidate/x\n      JOB_TIMEOUT_MINUTES: 10'
refuses "job defaults" "the job carries defaults, which can change what its steps run" \
  $'    timeout-minutes: 10\n' $'    timeout-minutes: 10\n    defaults:\n      run:\n        working-directory: candidate\n'
refuses "a job container" "the job carries container, which can change what its steps run" \
  $'    timeout-minutes: 10\n' $'    timeout-minutes: 10\n    container: node:24\n'
refuses "a runner of its own" "it runs on self-hosted, not a GitHub-hosted runner" \
  $'    runs-on: ubuntu-24.04\n' $'    runs-on: self-hosted\n'
refuses "the workflow's permissions" "its workflow.s permissions are not {}" $'permissions: {}\n' $'permissions:\n  contents: read\n'
refuses "a workflow default that moves every run into the head" "its workflow carries defaults, which can change" \
  $'permissions: {}\n' $'permissions: {}\n\ndefaults:\n  run:\n    working-directory: candidate\n'
refuses "no Environment" "its environment is not private-names" $'    environment:\n      name: private-names\n      deployment: false\n' ''
refuses "another Environment" "its environment is not private-names" $'      name: private-names\n' $'      name: release\n'
refuses "a second trigger" "its workflow runs on pull_request_target, push, not on pull_request_target alone" \
  $'  pull_request_target:\n' $'  push:\n  pull_request_target:\n'
refuses "a write scope" "its permissions are not contents, issues and pull-requests read alone" \
  $'      pull-requests: read\n' $'      pull-requests: write\n'
refuses "no if: that keeps a fork's pull request out" "its if: is not " \
  $'    if: github.event.pull_request.head.repo.id == github.event.pull_request.base.repo.id\n' ''
trusted trusted-deploy-key "$tree_env" "$tree_env"$'          KEY: ${{ secrets.DEPLOY_KEY }}\n'
check "the job reads DEPLOY_KEY too: exits 1, as any pull request's job reading it does" \
  "$(is "$status:$(contains "$out" 'names stored secret DEPLOY_KEY, PRIVATE_NAME_TERMS, but pull_request_target can start it')" 1:true)"
root=$(fixture trusted-elsewhere)
status=missing
if [ -f "$trusted_file" ]; then
  cp "$trusted_file" "$root/.github/workflows/other.yaml"
  run_check "$root"
fi
check "the same job in a file of another name: exits 1" "$(is "$status" 1)"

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

# Rules 5 to 8. pair is the same-repository pair, term ci.yaml's fork term.
pair='github.event.pull_request.head.repo.id == github.event.pull_request.base.repo.id'
term="($pair || inputs.fork)"
wf=.github/workflows
pin=55cc8345863c7cc4c66a329aec7e433d2d1c52a9

# files <name> <path> <text> [<path> <text> ...]: a fixture holding those files, each path from the
# root, checked. Echoes nothing.
files() {
  local root
  root=$(fixture "$1")
  shift
  while [ $# -gt 0 ]; do
    mkdir -p "$(dirname "$root/$1")"
    printf '%s\n' "$2" > "$root/$1"
    shift 2
  done
  run_check "$root"
}

# pr_job <if> [<job lines>]: a pull_request workflow of one job, test, with that if: (none where it
# is empty), those lines and one step.
pr_job() {
  local if_line=""
  if [ -n "$1" ]; then if_line="    if: $1"$'\n'; fi
  printf 'on: pull_request\njobs:\n  test:\n%s%s    runs-on: ubuntu-24.04\n    steps:\n      - run: ":"\n' \
    "$if_line" "${2:-}"
}

# step <if> <uses> [<with lines>]: one step named restore, with that if: (none where it is empty),
# that action and those inputs.
step() {
  local if_line=""
  if [ -n "$1" ]; then if_line="        if: $1"$'\n'; fi
  printf '      - name: restore\n%s        uses: %s\n%s' "$if_line" "$2" "${3:-}"
}

# denied <steps>: a pull_request workflow of one job, test, denied the cache, running those steps.
denied() {
  printf 'on: pull_request\njobs:\n  test:\n    cache-mode: none\n    runs-on: ubuntu-24.04\n    steps:\n%s' "$1"
}

# action <steps>: a composite action running those steps.
action() {
  printf 'name: thing\ndescription: A composite action.\nruns:\n  using: composite\n  steps:\n%s' "$1"
}

cache_with=$'        with:\n          path: x\n          key: k\n'
push_only=$'on: push\njobs:\n  test:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: ":"\n'

echo "case: rule 5, a job a fork's pull request run reaches runs with cache-mode none"
files cr1 "$wf/x.yaml" "$(pr_job "")"
check "CR1: a pull_request job with no cache-mode and no pair: exits 1" "$(is "$status" 1)"
check "CR1: names the job and the path that reaches it" \
  "$(contains "$out" "^::error::.github/workflows/x.yaml: job test: a fork's pull request run reaches it (pull_request starts .github/workflows/x.yaml (cache-mode set nowhere on that path))")"
files cr1-review "$wf/x.yaml" "$(pr_job "" | sed 's/^on: pull_request$/on: pull_request_review_comment/')"
check "CR1: the same job on pull_request_review_comment: exits 1" \
  "$(is "$status:$(contains "$out" 'job test: a fork.s pull request run reaches it (pull_request_review_comment starts')" 1:true)"
files cr2 "$wf/x.yaml" "$(pr_job "" $'    cache-mode: none\n')"
check "CR2: the same job with a job-level cache-mode: none: exits 0" "$(is "$status" 0)"
files cr2-read "$wf/x.yaml" "$(pr_job "" $'    cache-mode: read\n')"
check "CR2: the same job with cache-mode: read: exits 1" "$(is "$status" 1)"
check "CR2: names the key it holds and where" "$(contains "$out" "job test: a fork's pull request run reaches it .*(cache-mode \`cache-mode: read\`, job test's own)")"
files cr3 "$wf/x.yaml" "cache-mode: none
$(pr_job "")"
check "CR3: a workflow-level cache-mode: none: exits 0" "$(is "$status" 0)"

called_job=$'on: workflow_call\njobs:\n  test:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: ":"\n'
files cr4 "$wf/entry.yaml" $'on: pull_request\njobs:\n  denied:\n    cache-mode: none\n    uses: ./.github/workflows/called.yaml\n  open:\n    uses: ./.github/workflows/called.yaml\n' \
  "$wf/called.yaml" "$called_job"
check "CR4: a called job under a none caller and under a caller without none or the pair: exits 1" "$(is "$status" 1)"
check "CR4: refuses it on the path through the caller without none" \
  "$(contains "$out" "job test: a fork's pull request run reaches it (pull_request starts .github/workflows/entry.yaml, whose job open calls .github/workflows/called.yaml (cache-mode set nowhere on that path))")"
check "CR4: and not on the path through the none caller" "$(is "$(contains "$out" 'whose job denied calls')" false)"
files cr4-none "$wf/entry.yaml" $'on: pull_request\njobs:\n  denied:\n    cache-mode: none\n    uses: ./.github/workflows/called.yaml\n' \
  "$wf/called.yaml" "$called_job"
check "CR4: the none caller's path alone: exits 0" "$(is "$status" 0)"

files cr5 "$wf/x.yaml" "$(pr_job "\${{ !github.event.pull_request.draft && $pair }}")"
check "CR5: the pair as a top-level conjunct: exits 0" "$(is "$status" 0)"
files cr5-nested "$wf/x.yaml" "$(pr_job "\${{ !github.event.pull_request.draft && (github.event.action != 'edited' && $pair) }}")"
check "CR5: the pair in a parenthesised conjunction: exits 0" "$(is "$status" 0)"
files cr5-or "$wf/x.yaml" "$(pr_job "\${{ $pair || github.event.action == 'edited' }}")"
check "CR5: the pair inside ||: exits 1" "$(is "$status:$(contains "$out" 'job test: a fork.s pull request run reaches it')" 1:true)"

files cr6 "$wf/ci.yaml" "$(pr_job "\${{ !github.event.pull_request.draft && $term }}")"
check "CR6: the fork term in ci.yaml: exits 0" "$(is "$status" 0)"
files cr6-other "$wf/other.yaml" "$(pr_job "\${{ !github.event.pull_request.draft && $term }}")"
check "CR6: the same term in another workflow: exits 1" \
  "$(is "$status:$(contains "$out" 'other.yaml: job test: a fork.s pull request run reaches it')" 1:true)"

# needs_pair [<second job's lines>]: a job with the pair and a second job that needs it.
needs_pair() {
  printf 'on: pull_request\njobs:\n  first:\n    if: %s\n    runs-on: ubuntu-24.04\n    steps:\n      - run: ":"\n  second:\n    needs: first\n%s    runs-on: ubuntu-24.04\n    steps:\n      - run: ":"\n' \
    "$pair" "${1:-}"
}
files cr7 "$wf/x.yaml" "$(needs_pair)"
check "CR7: a job gated only by needs on a job with the pair: exits 0" "$(is "$status" 0)"
files cr7-always "$wf/x.yaml" "$(needs_pair $'    if: always()\n')"
check "CR7: the same with always(): exits 1" "$(is "$status:$(contains "$out" 'job second: a fork')" 1:true)"
files cr7-cancelled "$wf/x.yaml" "$(needs_pair $'    if: ${{ !cancelled() }}\n')"
check "CR7: the same with !cancelled(): exits 1" "$(is "$status:$(contains "$out" 'job second: a fork')" 1:true)"

echo "case: rule 6, cache-mode is a literal, and no workflow a none caller calls holds one"
files cr8 "$wf/x.yaml" "$(pr_job "$pair" $'    cache-mode: ${{ github.event_name == \'push\' && \'read\' || \'none\' }}\n')"
check "CR8: a cache-mode holding \${{ }}: exits 1" "$(is "$status" 1)"
check "CR8: says it is no literal" "$(contains "$out" "job test sets \`cache-mode: .*which is none of the literals read, write, write-only, none")"
files cr8-callee "$wf/entry.yaml" $'on: pull_request\njobs:\n  call:\n    cache-mode: none\n    uses: ./.github/workflows/called.yaml\n' \
  "$wf/called.yaml" "$(sed 's/^  test:$/  test:\n    cache-mode: write/' <<<"$called_job")"
check "CR8: a cache-mode key in a workflow a none caller calls: exits 1" "$(is "$status" 1)"
check "CR8: names the key and the caller" \
  "$(contains "$out" "^::error::.github/workflows/called.yaml: job test sets cache-mode, and job call of .github/workflows/entry.yaml, whose cache-mode is none, calls")"
files cr8-callee-workflow "$wf/entry.yaml" $'on: pull_request\njobs:\n  call:\n    cache-mode: none\n    uses: ./.github/workflows/called.yaml\n' \
  "$wf/called.yaml" "cache-mode: none
$called_job"
check "CR8: a workflow-level key there, none itself: exits 1" "$(is "$status:$(contains "$out" 'called.yaml: its workflow-level key sets cache-mode')" 1:true)"

echo "case: rule 7, every restore skips a fork's run by the pair"
files cr9 "$wf/x.yaml" "$(denied "$(step "" "actions/cache/restore@$pin" "$cache_with")")"
check "CR9: actions/cache/restore without the pair: exits 1" "$(is "$status" 1)"
check "CR9: names the step" \
  "$(contains "$out" "^::error::.github/workflows/x.yaml: job test step 1 (restore): restores from the Actions cache (actions/cache/restore) in a workflow a fork's pull request run reaches")"
files cr9-pair "$wf/x.yaml" "$(denied "$(step "$pair" "actions/cache/restore@$pin" "$cache_with")")"
check "CR9: with the pair: exits 0" "$(is "$status" 0)"
files cr9-or "$wf/x.yaml" "$(denied "$(step "github.event_name == 'push' || $pair" "actions/cache@$pin" "$cache_with")")"
check "CR9: the pair inside ||: exits 1" "$(is "$status:$(contains "$out" 'as a top-level conjunct, so a fork.s run restores it')" 1:true)"
files cr9-name "$wf/x.yaml" "$(denied "$(step "github.event.pull_request.head.repo.full_name == '' || github.event.pull_request.head.repo.full_name == github.repository" "actions/cache/restore@$pin" "$cache_with")")"
check "CR9: the full_name == '' form: exits 1" "$(is "$status" 1)"
check "CR9: says a deleted fork makes it true" "$(contains "$out" "holds \`head.repo.full_name == ''\`, which is true on a deleted fork's pull request")"
files cr9-name-pair "$wf/x.yaml" "$(denied "$(step "$pair && (github.event.pull_request.head.repo.full_name == '' || inputs.x)" "actions/cache/restore@$pin" "$cache_with")")"
check "CR9: the full_name == '' form beside the pair: exits 1" "$(is "$status:$(contains "$out" 'true on a deleted fork')" 1:true)"

files cr10-go "$wf/x.yaml" "$(denied "$(step "" "actions/setup-go@$pin" $'        with:\n          go-version-file: go.mod\n')")"
check "CR10: actions/setup-go with cache unset: exits 1" "$(is "$status:$(contains "$out" 'actions/setup-go without `cache: false`')" 1:true)"
files cr10-go-false "$wf/x.yaml" "$(denied "$(step "" "actions/setup-go@$pin" $'        with:\n          cache: false\n')")"
check "CR10: actions/setup-go with cache: false: exits 0" "$(is "$status" 0)"
files cr10-python "$wf/x.yaml" "$(denied "$(step "" "actions/setup-python@$pin")")"
check "CR10: actions/setup-python with cache unset: exits 1" "$(is "$status:$(contains "$out" 'actions/setup-python without')" 1:true)"
files cr10-node "$wf/x.yaml" "$(denied "$(step "" "actions/setup-node@$pin" $'        with:\n          cache: npm\n          package-manager-cache: false\n')")"
check "CR10: actions/setup-node with cache: npm: exits 1" \
  "$(is "$status:$(contains "$out" 'actions/setup-node with a .cache. input')" 1:true)"
files cr10-node-off "$wf/x.yaml" "$(denied "$(step "" "actions/setup-node@$pin" $'        with:\n          package-manager-cache: false\n')")"
check "CR10: actions/setup-node with package-manager-cache: false and no cache: exits 0" "$(is "$status" 0)"
files cr10-node-default "$wf/x.yaml" "$(denied "$(step "" "actions/setup-node@$pin")")"
check "CR10: actions/setup-node with neither: exits 1" "$(is "$status:$(contains "$out" 'actions/setup-node with a .cache. input')" 1:true)"

files cr11 "$wf/push.yaml" "$push_only" ".github/actions/thing/action.yml" "$(action "$(step "" "actions/cache/restore@$pin" "$cache_with")")"
check "CR11: a restore in a composite action without the pair: exits 1" "$(is "$status" 1)"
check "CR11: names the action and its step" \
  "$(contains "$out" "^::error::.github/actions/thing/action.yml: step 1 (restore): restores from the Actions cache (actions/cache/restore) in a composite action")"
files cr11-pair "$wf/push.yaml" "$push_only" ".github/actions/thing/action.yml" "$(action "$(step "$pair" "actions/cache/restore@$pin" "$cache_with")")"
check "CR11: the same with the pair: exits 0" "$(is "$status" 0)"
files cr11-unreadable "$wf/push.yaml" "$push_only" ".github/actions/thing/action.yml" $'runs: [composite\n'
check "CR11: an action file that is not YAML: UNKNOWN, exits 1" "$(is "$status:$(contains "$out" 'UNKNOWN: .github/actions/thing/action.yml is not YAML')" 1:true)"

files cr12 "$wf/x.yaml" "$(denied "$(step "" "docker/build-push-action@$pin" $'        with:\n          cache-from: |\n            type=registry,ref=x\n            type=gha,scope=build\n')")"
check "CR12: docker/build-push-action with cache-from type=gha without the pair: exits 1" "$(is "$status:$(contains "$out" 'type=gha')" 1:true)"
files cr12-registry "$wf/x.yaml" "$(denied "$(step "" "docker/build-push-action@$pin" $'        with:\n          cache-from: type=registry,ref=x\n')")"
check "CR12: a registry cache-from alone: exits 0" "$(is "$status" 0)"

# shellcheck disable=SC2016 # the `${{ … }}` is the action's own text
files cr13 "$wf/push.yaml" "$push_only" ".github/actions/setup-bun/action.yml" \
  "$(action "$(step "" "oven-sh/setup-bun@$pin" $'        with:\n          no-cache: ${{ github.ref != \'refs/heads/main\' }}\n')")"
check "CR13: the setup-bun wrapper with its off-main no-cache expression: exits 0" "$(is "$status" 0)"
files cr13-cached "$wf/push.yaml" "$push_only" ".github/actions/setup-bun/action.yml" "$(action "$(step "" "oven-sh/setup-bun@$pin")")"
check "CR13: the wrapper with no no-cache: exits 1" "$(is "$status:$(contains "$out" 'oven-sh/setup-bun whose no-cache is not')" 1:true)"

echo "case: rule 8, pull_request_target and workflow_run jobs hold their pair"
files cr14 "$wf/t.yaml" "$(pr_job "" | sed 's/^on: pull_request$/on: pull_request_target/')"
check "CR14: a pull_request_target job without the pair: exits 1" "$(is "$status:$(contains "$out" 'job test: pull_request_target runs it')" 1:true)"
files cr14-pair "$wf/t.yaml" "$(pr_job "$pair" | sed 's/^on: pull_request$/on: pull_request_target/')"
check "CR14: with the pair: exits 0" "$(is "$status" 0)"

run_pair='github.event.workflow_run.head_repository.id == github.event.repository.id'
# run_job <name> <file> <if>: a workflow_run and workflow_dispatch workflow of one job with that if:.
run_job() {
  local if_line=""
  if [ -n "$3" ]; then if_line="    if: $3"$'\n'; fi
  files "$1" "$wf/$2" "$(printf 'on:\n  workflow_run:\n    workflows: [CI]\n    types: [completed]\n  workflow_dispatch:\njobs:\n  test:\n%s    runs-on: ubuntu-24.04\n    steps:\n      - run: ":"\n' "$if_line")"
}
run_job cr15 run.yaml ""
check "CR15: a workflow_run job without the head-repository term: exits 1" "$(is "$status:$(contains "$out" 'job test: workflow_run runs it')" 1:true)"
run_job cr15-id run.yaml "\${{ github.event.workflow_run.conclusion == 'success' && $run_pair }}"
check "CR15: with the id form: exits 0" "$(is "$status" 0)"
run_job cr15-dispatch run.yaml "\${{ github.event_name == 'workflow_dispatch' || $run_pair }}"
check "CR15: behind github.event_name == 'workflow_dispatch' ||: exits 0" "$(is "$status" 0)"
run_job cr15-not-run run.yaml "github.event_name != 'workflow_run' || $run_pair"
check "CR15: behind github.event_name != 'workflow_run' ||: exits 0" "$(is "$status" 0)"
run_job cr15-name run.yaml "github.event.workflow_run.head_repository.full_name == github.repository"
check "CR15: the full_name form outside image-candidate.yaml: exits 1" "$(is "$status" 1)"
check "CR15: says where that form is accepted" "$(contains "$out" 'is accepted in .github/workflows/image-candidate.yaml alone')"
run_job cr15-name-candidate image-candidate.yaml "github.event.workflow_run.head_repository.full_name == github.repository"
check "CR15: the full_name form in image-candidate.yaml: exits 0" "$(is "$status" 0)"

echo "case: CR16, a pull_request_review entry calls ci.yaml without fork: true"
review_ci=$(printf 'on: workflow_call\njobs:\n  termed:\n    if: ${{ %s }}\n    runs-on: ubuntu-24.04\n    steps:\n      - run: ":"\n  bare:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: ":"\n' "$term")
files cr16 "$wf/review.yaml" $'on: pull_request_review\njobs:\n  approval:\n    uses: ./.github/workflows/ci.yaml\n' "$wf/ci.yaml" "$review_ci"
check "CR16: exits 1" "$(is "$status" 1)"
check "CR16: ci.yaml's job without the pair is refused on that path" \
  "$(contains "$out" "^::error::.github/workflows/ci.yaml: job bare: a fork's pull request run reaches it (pull_request_review starts .github/workflows/review.yaml, whose job approval calls .github/workflows/ci.yaml")"
check "CR16: its job with the fork term passes, since the call passes no fork input" "$(is "$(contains "$out" 'job termed:')" false)"
files cr16-fork "$wf/review.yaml" $'on: pull_request_review\njobs:\n  approval:\n    uses: ./.github/workflows/ci.yaml\n    with:\n      fork: true\n' "$wf/ci.yaml" "$review_ci"
check "CR16: a call with fork: true and no none: the fork-termed job is refused too" "$(is "$status:$(contains "$out" 'job termed: a fork')" 1:true)"
files cr16-entry "$wf/entry.yaml" $'on: pull_request\njobs:\n  ci:\n    cache-mode: none\n    uses: ./.github/workflows/ci.yaml\n    with:\n      fork: true\n' "$wf/ci.yaml" "$review_ci"
check "CR16: the fork entry's shape, fork: true under a none caller: exits 0" "$(is "$status" 0)"

echo "case: CR18 and CR20, a run no fork's pull request starts holds no pair"
files cr18 "$wf/push.yaml" "$(printf 'on: push\njobs:\n  test:\n    runs-on: ubuntu-24.04\n    steps:\n%s' "$(step "" "actions/cache/restore@$pin" "$cache_with")")" \
  "$wf/group.yaml" "$(printf 'on:\n  merge_group:\n    types: [checks_requested]\njobs:\n  test:\n    runs-on: ubuntu-24.04\n    steps:\n%s' "$(step "" "actions/cache@$pin" "$cache_with")")"
check "CR18: a push-only and a merge_group-only workflow, restores and all, with no pair: exits 0" "$(is "$status" 0)"
files cr20 "$wf/x.yaml" "$(pr_job "\${{ github.event_name == 'merge_group' && github.run_attempt == '1' }}")"
check "CR20: a job whose if: has the conjunct github.event_name == 'merge_group': exits 0" "$(is "$status" 0)"
files cr20-or "$wf/x.yaml" "$(pr_job "(github.event_name == 'merge_group' && github.run_attempt == '1') || github.event_name == 'schedule'")"
check "CR20: a disjunction of events no pull request is: exits 0" "$(is "$status" 0)"
files cr20-pr "$wf/x.yaml" "$(pr_job "github.event_name != 'merge_group'")"
check "CR20: github.event_name != 'merge_group', true on a pull request: exits 1" \
  "$(is "$status:$(contains "$out" 'job test: a fork.s pull request run reaches it')" 1:true)"

echo "case: the repository's own workflows keep every stored secret behind a main-only Environment"
run_check "$repo_root"
check "exits 0" "$(is "$status" 0)"
check "says how many workflows it read" "$(contains "$out" '^check-workflow-secrets: [0-9][0-9]* workflows checked')"

summary "check-workflow-secrets.py"
