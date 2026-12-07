#!/usr/bin/env bash
# CR1–CR16, CR18 and CR20: plan refusals 5–8 through check-workflow-files.sh's rules 20–23.
# CR17 is the unchanged-base inventory; CR19 lives in check-workflow-files.test.sh (rule 9).
# Fixtures run the actual workflow checker, with its modules resolved beside its own script.
set -euo pipefail
shopt -s inherit_errexit
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"
pair='github.event.pull_request.head.repo.id == github.event.pull_request.base.repo.id'
term="($pair || inputs.fork)"
run_pair='github.event.workflow_run.head_repository.id == github.event.repository.id'
pin=55cc8345863c7cc4c66a329aec7e433d2d1c52a9
wf=.github/workflows

fixture() {
  root="$work/$1"
  if [ -e "$root" ]; then echo "fixture already exists: $root" >&2; return 1; fi
  mkdir -p "$root/.github/scripts" "$root/.github/workflows"
  ln -s "$script_dir/check-workflow-files.sh" "$root/.github/scripts/check-workflow-files.sh"
}
put() { mkdir -p "$(dirname "$root/$1")"; printf '%s\n' "$2" > "$root/$1"; }
run_check() {
  status=0
  out=$("$root/.github/scripts/check-workflow-files.sh" 2>&1) || status=$?
}
# A single non-required job, with an optional condition, job keys and steps. Default steps run no code.
job() {
  printf 'on: %s\njobs:\n  test:\n' "$1"
  if [ -n "$2" ]; then printf '    if: %s\n' "$2"; fi
  printf '%s    runs-on: ubuntu-24.04\n    steps:\n%s\n' "${3:-}" "${4:-      - run: ':'}"
}
# One action step: optional if:, uses:, optional with: mapping.
step() {
  printf '      - name: restore\n'
  if [ -n "$1" ]; then printf '        if: %s\n' "$1"; fi
  printf '        uses: %s@%s\n%s' "$2" "$pin" "${3:-}"
}
one() { fixture "$1"; put "$wf/${2:-x.yaml}" "$3"; run_check; }
pass() { check "$1" "$(is "$status" 0)"; if [ "$status" != 0 ]; then printf '%s\n' "$out"; fi; }
refuse() {
  check "$1: exits 1" "$(is "$status" 1)"
  check "$1: names the refusal" "$(contains "$out" "$2")"
}
denial=$'    cache-mode: none\n'
cache_with=$'        with:\n          path: x\n          key: k\n'

one cr1 x.yaml "$(job pull_request '')"
refuse 'CR1 no cache-mode or pair' 'rule 20 (plan refusal 5): job test: a fork.s pull request run reaches it'
one cr1-review x.yaml "$(job pull_request_review_comment '')"
refuse 'CR1 review-comment entry' 'pull_request_review_comment starts'
one cr2 x.yaml "$(job pull_request '' "$denial")"
pass 'CR2 job-level none'
one cr2-read x.yaml "$(job pull_request '' $'    cache-mode: read\n')"
refuse 'CR2 read is not none' 'cache-mode `cache-mode: read`, job test.s own'
one cr3 x.yaml "cache-mode: none
$(job pull_request '')"
pass 'CR3 workflow-level none'

called=$(job workflow_call '')
fixture cr4
put "$wf/entry.yaml" $'on: pull_request\njobs:\n  denied:\n    cache-mode: none\n    uses: ./.github/workflows/called.yaml\n  open:\n    uses: ./.github/workflows/called.yaml'
put "$wf/called.yaml" "$called"
run_check
refuse 'CR4 only the unprotected caller path fails' 'whose job open calls .github/workflows/called.yaml'
check 'CR4 the none path passes' "$(is "$(contains "$out" 'whose job denied calls')" false)"
fixture cr4-none
put "$wf/entry.yaml" $'on: pull_request\njobs:\n  denied:\n    cache-mode: none\n    uses: ./.github/workflows/called.yaml'
put "$wf/called.yaml" "$called"
run_check
pass 'CR4 none caller path alone'

one cr5 x.yaml "$(job pull_request "\${{ !github.event.pull_request.draft && $pair }}")"
pass 'CR5 top-level pair'
one cr5-nested x.yaml "$(job pull_request "\${{ (github.event.action != 'edited' && $pair) }}")"
pass 'CR5 parenthesised conjunction'
one cr5-or x.yaml "$(job pull_request "$pair || github.event.action == 'edited'")"
refuse 'CR5 pair inside disjunction' 'rule 20 (plan refusal 5)'
one cr6 ci.yaml "$(job pull_request "\${{ !github.event.pull_request.draft && $term }}")"
pass 'CR6 ci.yaml fork term'
one cr6-other other.yaml "$(job pull_request "\${{ !github.event.pull_request.draft && $term }}")"
refuse 'CR6 other workflow fork term' 'rule 20 (plan refusal 5)'

needs_pair() {
  printf 'on: pull_request\njobs:\n  first:\n    if: %s\n    runs-on: ubuntu-24.04\n    steps:\n      - run: ":"\n  second:\n    needs: first\n' "$pair"
  if [ -n "${1:-}" ]; then printf '    if: %s\n' "$1"; fi
  printf '    runs-on: ubuntu-24.04\n    steps:\n      - run: ":"\n'
}
one cr7 x.yaml "$(needs_pair)"
pass 'CR7 needs alone'
one cr7-always x.yaml "$(needs_pair 'always()')"
refuse 'CR7 always bypasses implicit success' 'rule 20 (plan refusal 5): job second:'
one cr7-cancelled x.yaml "$(needs_pair '\${{ !cancelled() }}')"
refuse 'CR7 !cancelled bypasses implicit success' 'rule 20 (plan refusal 5): job second:'

# shellcheck disable=SC2016 # workflow expression, not shell expansion
one cr8 x.yaml "$(job pull_request "$pair" $'    cache-mode: ${{ inputs.mode }}\n')"
refuse 'CR8 expression mode' 'rule 21 (plan refusal 6).*none of the literals read, write, write-only, none'
for level in job workflow; do
  fixture "cr8-callee-$level"
  put "$wf/entry.yaml" $'on: pull_request\njobs:\n  call:\n    cache-mode: none\n    uses: ./.github/workflows/called.yaml'
  if [ "$level" = job ]; then
    put "$wf/called.yaml" "$(job workflow_call '' $'    cache-mode: write\n')"
  else
    put "$wf/called.yaml" "cache-mode: none
$called"
  fi
  run_check
  refuse "CR8 $level key below none caller" 'rule 21 (plan refusal 6): .*sets cache-mode, and job call'
done
fixture cr8-nested
put "$wf/entry.yaml" $'on: pull_request\njobs:\n  call:\n    cache-mode: none\n    uses: ./.github/workflows/middle.yaml'
put "$wf/middle.yaml" $'on: workflow_call\njobs:\n  middle:\n    uses: ./.github/workflows/called.yaml'
put "$wf/called.yaml" "cache-mode: read
$called"
run_check
refuse 'CR8 transitive key below none caller' 'rule 21 (plan refusal 6): .*sets cache-mode, and job call'

one cr9 x.yaml "$(job pull_request '' "$denial" "$(step '' actions/cache/restore "$cache_with")")"
refuse 'CR9 restore without pair' 'rule 22 (plan refusal 7): job test step 1 (restore): restores from the Actions cache'
one cr9-pair x.yaml "$(job pull_request '' "$denial" "$(step "$pair" actions/cache/restore "$cache_with")")"
pass 'CR9 restore with pair'
one cr9-or x.yaml "$(job pull_request '' "$denial" "$(step "github.event_name == 'push' || $pair" actions/cache "$cache_with")")"
refuse 'CR9 pair inside or' 'rule 22 (plan refusal 7).*as a top-level conjunct'
one cr9-name x.yaml "$(job pull_request '' "$denial" "$(step "github.event.pull_request.head.repo.full_name == '' || github.event.pull_request.head.repo.full_name == github.repository" actions/cache/restore "$cache_with")")"
refuse 'CR9 deleted-fork name form' 'rule 22 (plan refusal 7).*true on a deleted fork'
one cr9-name-pair x.yaml "$(job pull_request '' "$denial" "$(step "$pair && (github.event.pull_request.head.repo.full_name == '' || inputs.x)" actions/cache/restore "$cache_with")")"
refuse 'CR9 deleted-fork term beside pair' 'rule 22 (plan refusal 7).*true on a deleted fork'

for tool in go python java; do
  one "cr10-$tool" x.yaml "$(job pull_request '' "$denial" "$(step '' "actions/setup-$tool")")"
  refuse "CR10 setup-$tool default cache" "rule 22 (plan refusal 7).*actions/setup-$tool without"
  one "cr10-$tool-off" x.yaml "$(job pull_request '' "$denial" "$(step '' "actions/setup-$tool" $'        with:\n          cache: false\n')")"
  pass "CR10 setup-$tool false"
done
one cr10-node x.yaml "$(job pull_request '' "$denial" "$(step '' actions/setup-node $'        with:\n          cache: npm\n          package-manager-cache: false\n')")"
refuse 'CR10 node explicit manager cache' 'rule 22 (plan refusal 7).*actions/setup-node'
one cr10-node-off x.yaml "$(job pull_request '' "$denial" "$(step '' actions/setup-node $'        with:\n          package-manager-cache: false\n')")"
pass 'CR10 node package-manager-cache false without cache'
one cr10-node-default x.yaml "$(job pull_request '' "$denial" "$(step '' actions/setup-node)")"
refuse 'CR10 node default manager cache' 'rule 22 (plan refusal 7).*actions/setup-node'

action() { printf 'name: thing\ndescription: A composite action.\nruns:\n  using: composite\n  steps:\n%s\n' "$1"; }
fixture cr11
put "$wf/push.yaml" "$(job push '')"
put '.github/actions/thing/action.yml' "$(action "$(step '' actions/cache/restore "$cache_with")")"
run_check
refuse 'CR11 composite restore without pair' 'rule 22 (plan refusal 7): step 1 (restore)'
fixture cr11-pair
put "$wf/push.yaml" "$(job push '')"
put '.github/actions/thing/action.yml' "$(action "$(step "$pair" actions/cache/restore "$cache_with")")"
run_check
pass 'CR11 composite restore with pair'

one cr12 x.yaml "$(job pull_request '' "$denial" "$(step '' docker/build-push-action $'        with:\n          cache-from: |\n            type=registry,ref=x\n            type=gha,scope=build\n')")"
refuse 'CR12 gha docker cache' 'rule 22 (plan refusal 7).*type=gha'
one cr12-registry x.yaml "$(job pull_request '' "$denial" "$(step '' docker/build-push-action $'        with:\n          cache-from: type=registry,ref=x\n')")"
pass 'CR12 registry cache is not gha'
fixture cr13
put "$wf/push.yaml" "$(job push '')"
# shellcheck disable=SC2016 # action expression
put '.github/actions/setup-bun/action.yml' "$(action "$(step '' oven-sh/setup-bun $'        with:\n          no-cache: ${{ github.ref != \'refs/heads/main\' }}\n')")"
run_check
pass 'CR13 setup-bun off-main no-cache'
fixture cr13-cached
put "$wf/push.yaml" "$(job push '')"
put '.github/actions/setup-bun/action.yml' "$(action "$(step '' oven-sh/setup-bun)")"
run_check
refuse 'CR13 setup-bun cached' 'rule 22 (plan refusal 7).*oven-sh/setup-bun whose no-cache is not'

one cr14 x.yaml "$(job pull_request_target '')"
refuse 'CR14 target without pair' 'rule 23 (plan refusal 8): job test: pull_request_target runs it'
one cr14-pair x.yaml "$(job pull_request_target "$pair")"
pass 'CR14 target with pair'
one cr15 x.yaml "$(job workflow_run '')"
refuse 'CR15 workflow_run without pair' 'rule 23 (plan refusal 8): job test: workflow_run runs it'
one cr15-id x.yaml "$(job workflow_run "github.event.workflow_run.conclusion == 'success' && $run_pair")"
pass 'CR15 id pair'
one cr15-dispatch x.yaml "$(job '[workflow_run, workflow_dispatch]' "github.event_name == 'workflow_dispatch' || $run_pair")"
pass 'CR15 dispatch guard'
one cr15-not-run x.yaml "$(job '[workflow_run, workflow_dispatch]' "github.event_name != 'workflow_run' || $run_pair")"
pass 'CR15 non-workflow_run guard'
one cr15-name x.yaml "$(job workflow_run 'github.event.workflow_run.head_repository.full_name == github.repository')"
refuse 'CR15 full_name outside candidate' 'rule 23 (plan refusal 8).*accepted in .github/workflows/image-candidate.yaml alone'
one cr15-candidate image-candidate.yaml "$(job workflow_run 'github.event.workflow_run.head_repository.full_name == github.repository')"
pass 'CR15 candidate name form'

review_caller=$'on: pull_request_review\njobs:\n  verdict:\n    name: ${{ github.event.review.state == \'approved\' && \'ci-ok\' || \'review (not run)\' }}\n    if: ${{ github.event.review.state == \'approved\' }}\n    cache-mode: none\n    runs-on: ubuntu-24.04\n    steps:\n      - run: \':\'\n  approval:\n    if: ${{ github.event.review.state == \'approved\' }}\n    uses: ./.github/workflows/ci.yaml'
fixture cr16
put "$wf/review.yaml" "$review_caller"
put "$wf/ci.yaml" "$(job workflow_call "$term")"
run_check
pass 'CR16 review call without fork true excludes fork-termed jobs'
fixture cr16-bare
put "$wf/review.yaml" "$review_caller"
put "$wf/ci.yaml" "$called"
run_check
refuse 'CR16 review call still requires pair on bare jobs' 'rule 20 (plan refusal 5).*pull_request_review starts'
entry_caller() {
  printf 'on: pull_request\njobs:\n  verdict:\n    name: ${{ github.event.action != '\''edited'\'' && '\''ci-ok'\'' || '\''entry (not run)'\'' }}\n    if: ${{ github.event.action != '\''edited'\'' }}\n    cache-mode: none\n    runs-on: ubuntu-24.04\n    steps:\n      - run: ":"\n  ci:\n    if: ${{ github.event.action != '\''edited'\'' }}\n%s    uses: ./.github/workflows/ci.yaml\n    with:\n      fork: true\n' "${1:-}"
}
fixture cr16-fork
put "$wf/entry.yaml" "$(entry_caller '')"
put "$wf/ci.yaml" "$(job workflow_call "$term")"
run_check
refuse 'CR16 fork true without denial' 'rule 20 (plan refusal 5): job test:'
fixture cr16-denied
put "$wf/entry.yaml" "$(entry_caller "$denial")"
put "$wf/ci.yaml" "$(job workflow_call "$term")"
run_check
pass 'CR16 fork true under none caller'

fixture cr18
put "$wf/push.yaml" "$(job push '' '' "$(step '' actions/cache/restore "$cache_with")")"
put "$wf/ci.yaml" "$(job merge_group '' '' "$(step '' actions/cache "$cache_with")")"
run_check
pass 'CR18 push/merge_group-only jobs and restores need no pair'
one cr20 x.yaml "$(job pull_request "github.event_name == 'merge_group' && github.run_attempt == '1'")"
pass 'CR20 merge_group conjunct excludes every PR event'
one cr20-or x.yaml "$(job pull_request "(github.event_name == 'merge_group' && github.run_attempt == '1') || github.event_name == 'schedule'")"
pass 'CR20 only non-PR event disjuncts'
one cr20-pr x.yaml "$(job pull_request "github.event_name != 'merge_group'")"
refuse 'CR20 condition true on PRs' 'rule 20 (plan refusal 5): job test:'

# The merged repository's workflows and actions must satisfy these rules too.
root=$repo_root
run_check
pass 'Repository workflows pass all rules, including plan refusals 5–8'
summary 'fork-cache rules 20–23 (plan refusals 5–8; CR1–CR20)'
