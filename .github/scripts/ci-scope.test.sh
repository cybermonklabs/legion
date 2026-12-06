#!/usr/bin/env bash
# Tests for `.github/scripts/ci-scope.sh`, the changes job's scope step
# (`.github/workflows/ci.yaml#changes`), and `.github/scripts/ci-job-graph.jq`, the job graph it
# reads: a pull request, a merge group and an approval's call get no output from it; a scheduled run
# and a dispatch of exactly refs/heads/main get every flag; the release comparison gets the
# two-build job's two flags; and any other dispatch is a request of one job, which it accepts, with
# the flags of the job's closure, the step gates, `matched_filters=all` and `requested_jobs`, or
# refuses, with `requested_jobs=[]` and a `refusal` that names the cause, exiting 0 either way.
#
# Each case runs the script in a fixture root of its own, as the step runs it: the workflow under
# test at .github/workflows/ci.yaml and every local workflow its jobs call beside it,
# .github/scripts as a link to this directory (or to a directory of links with one file a
# changed copy), .github/ci-gates as a link to the gate files whose RELEASE_COMPARISON_FLAGS the
# release comparison writes, a .git whose detached HEAD file holds the checked-out commit, and the stand-in gh of
# testdata/ci-scope first on PATH (its README says what it answers), with the scope step's `env:`
# names and the runner's variables set and nothing else of this shell's environment. The harness
# reads both record forms of $GITHUB_OUTPUT itself, as the runner does.
#
# What each request should give is the harness's own, never the selector's: the jobs a request may
# not name are written below with their reasons, each closure is an independent walk of `needs:`
# and native wait steps, and the outputs each job tests are read here off its `if:`.
# Copies of the selector and of the job graph, each with one exact text changed (scripts_with), show
# that the cases fail without what they guard.
#
# Run from anywhere: .github/scripts/ci-scope.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(cd "$script_dir/../.." && pwd)
fixtures=$script_dir/testdata/ci-scope

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

echo "case: the selector and the job graph it reads are present"
absent=''
for file in ci-scope.sh ci-job-graph.jq; do
  if [ ! -f "$script_dir/$file" ]; then
    check "$file is present: it is absent, so no case below can run" false
    absent=yes
  fi
done
if [ -n "$absent" ]; then
  summary "the scope step's selector"
fi

# holds <text> <fixed text>: true/false for check; the text holds that text, read as no pattern.
holds() { grep -qF -- "$2" <<<"$1" && echo true || echo false; }

# The run's commit and the open pull request whose head it is (pull-one.json, #7154).
head=c5688d89eabe6b1b133a0c78401f01656784650c
other=0951aead1a29e342d0fdade721ceaf64cdd9a35c
ci=$repo/.github/workflows/ci.yaml
WORKFLOW=$ci
SCRIPTS=$script_dir
GATES=$repo/.github/ci-gates
# The scope step's command, as its `run:` runs it, and whether a failing case keeps quiet.
RUN=.github/scripts/ci-scope.sh
QUIET=''

# records <file>: the step outputs a GITHUB_OUTPUT file holds, as one JSON object, each record read
# as the runner reads it: `name=value`, or `name<<delimiter`, the value's lines, then the delimiter
# alone on a line. A line that is neither, or a record its delimiter never closes, is listed under
# the key "!unread", which no case expects.
records() {
  python3 - "$1" <<'PY'
import json
import sys

lines = open(sys.argv[1], encoding="utf-8", newline="").read().split("\n")
if lines and lines[-1] == "":
    lines.pop()
outputs, at = {}, 0
while at < len(lines):
    line = lines[at]
    at += 1
    if not line:
        continue
    equals, opens = line.find("="), line.find("<<")
    if opens != -1 and (equals == -1 or opens < equals):
        name, delimiter, value = line[:opens], line[opens + 2:], []
        while at < len(lines) and lines[at] != delimiter:
            value.append(lines[at])
            at += 1
        if at == len(lines):
            outputs.setdefault("!unread", []).append(line)
            break
        at += 1
        outputs[name] = "\n".join(value)
    elif equals != -1:
        outputs[line[:equals]] = line[equals + 1:]
    else:
        outputs.setdefault("!unread", []).append(line)
print(json.dumps(outputs, sort_keys=True))
PY
}

# scope [NAME=value]...: runs .github/scripts/ci-scope.sh once, as the scope step runs it, in a fresh
# fixture root (WORKFLOW, every local workflow it calls beside it, and SCRIPTS name what goes
# in it, with GATES linked at .github/ci-gates). Each NAME=value sets one variable of the step's
# environment over the defaults below, a dispatch of a branch that no open pull request has
# as its head; CHECKOUT=<sha> sets the checked-out commit (default GITHUB_SHA). Sets status, said
# (stdout), err (stderr), outputs (records of $GITHUB_OUTPUT), calls (the stand-in gh's log) and
# root.
scope() {
  local arg name checkout called
  local workflows=("$WORKFLOW")
  local -A env=(
    [GITHUB_EVENT_NAME]=workflow_dispatch [GITHUB_REF]=refs/heads/feature/requests [GITHUB_SHA]=$head
    [GITHUB_REPOSITORY]=cybermonklabs/legion [GITHUB_REPOSITORY_OWNER]=cybermonklabs
    [JOB]='' [PULL_REQUEST]='' [HEAD_SHA]='' [ISSUE]='' [CHECK]='' [TWO_BUILDS_PREVIOUS]=''
    [IS_MAIN]=false [GH_TOKEN]=stand-in-token [STEP_TIMEOUT_MINUTES]=5 [GH_RETRY_SECONDS]=0
    [CI_SCOPE_GH_PULLS]=$fixtures/pulls-none.json
  )
  checkout=''
  for arg in "$@"; do
    name=${arg%%=*}
    if [ "$name" = CHECKOUT ]; then
      checkout=${arg#*=}
    else
      env[$name]=${arg#*=}
    fi
  done
  [ -n "${env[GITHUB_REF_NAME]:-}" ] || env[GITHUB_REF_NAME]=$(sed -E 's#^refs/(heads|tags)/##' <<<"${env[GITHUB_REF]}")
  # A directory of its own, made here rather than counted, since a case may run inside $(...).
  root=$(mktemp -d "$work/root.XXXXXX")
  mkdir -p "$root/.github/workflows" "$root/.git/objects" "$root/.git/refs" "$root/_bin" "$root/_temp" "$root/_tmp"
  while IFS= read -r called; do
    workflows+=("${WORKFLOW%/*}/${called##*/}")
  done < <(yq -r '.jobs[].uses // "" | select(test("^\\./\\.github/workflows/")) | sub("^\\./"; "")' "$WORKFLOW" | sort -u)
  cp "${workflows[@]}" "$root/.github/workflows/"
  ln -s "$SCRIPTS" "$root/.github/scripts"
  ln -s "$GATES" "$root/.github/ci-gates"
  ln -s "$fixtures/gh" "$root/_bin/gh"
  echo "${checkout:-${env[GITHUB_SHA]}}" > "$root/.git/HEAD"
  : > "$root/output"
  : > "$root/gh.log"
  env[GITHUB_OUTPUT]=$root/output
  env[RUNNER_TEMP]=$root/_temp
  env[CI_SCOPE_GH_LOG]=$root/gh.log
  local vars=(PATH="$root/_bin:$PATH" HOME="$root" TMPDIR="$root/_tmp")
  for name in "${!env[@]}"; do vars+=("$name=${env[$name]}"); done
  status=0
  (cd "$root" && env -i "${vars[@]}" bash -e -c "$RUN") > "$root/stdout" 2> "$root/stderr" || status=$?
  said=$(<"$root/stdout")
  err=$(<"$root/stderr")
  outputs=$(records "$root/output")
  calls=$(<"$root/gh.log")
}

# out <name>: one output of the last run, empty when it wrote none.
out() { jq -r --arg name "$1" '.[$name] // empty' <<<"$outputs"; }
# written: the names of every output the last run wrote, sorted, a space after each.
written() { jq -r 'keys[]' <<<"$outputs" | sort | tr '\n' ' '; }
# turned_on: the names of the outputs the last run wrote as `true`, sorted, a space after each.
turned_on() { jq -r 'to_entries[] | select(.value == "true") | .key' <<<"$outputs" | sort | tr '\n' ' '; }
# notices: the `ci request` notices the last run printed.
notices() { grep '^::notice title=ci request::' <<<"$said" || true; }
# explain: the last run, for a case that failed; nothing while QUIET is set (a negative control,
# whose case is meant to fail).
explain() {
  [ -z "$QUIET" ] || return 0
  {
    echo "    exit $status; outputs $outputs"
    [ -z "$said" ] || sed 's/^/    stdout: /' <<<"$said"
    [ -z "$err" ] || tail -n 5 <<<"$err" | sed 's/^/    stderr: /'
  } >&2
}
# escaped <text>: the text as the message of a workflow command carries it, `%`, CR and LF escaped.
escaped() {
  local text=${1//%/%25}
  text=${text//$'\r'/%0D}
  printf '%s' "${text//$'\n'/%0A}"
}

# refusal_shape: true when the last run is a refusal: exit 0, `requested_jobs=[]` and a `refusal`
# and no other output, and one notice that says it refused, with the reason escaped as GitHub's
# workflow commands are.
refusal_shape() {
  local reason
  reason=$(escaped "$(out refusal)")
  if [ "$status" = 0 ] && [ "$(written)" = "refusal requested_jobs " ] && [ "$(out requested_jobs)" = '[]' ] &&
    [ -n "$(out refusal)" ] && [ "$(notices)" = "::notice title=ci request::refused: $reason" ]; then
    echo true
  else
    explain
    echo false
  fi
}

# refused <description> <cause> [NAME=value]...: one refusal row: the run (scope's arguments) is a
# refusal (refusal_shape) whose reason holds <cause>, read as fixed text.
refused() {
  local description=$1 cause=$2
  shift 2
  scope "$@"
  check "$description: refused, exit 0, requested_jobs=[] and no selection output" "$(refusal_shape)"
  local named
  named=$(holds "$(out refusal)" "$cause")
  [ "$named" = true ] || echo "    the refusal reads: $(out refusal)" >&2
  check "$description: the refusal names its cause ($cause)" "$named"
}

# The open pull request #7154 of cybermonklabs/legion, whose head branch is legion/INFRA-7684 and
# whose head is $head (pulls-one.json, pull-one.json), and the four values that name it right.
on_pr=(GITHUB_REF=refs/heads/legion/INFRA-7684 CI_SCOPE_GH_PULLS="$fixtures/pulls-one.json"
  CI_SCOPE_GH_PULL="$fixtures/pull-one.json")
four=(PULL_REQUEST=7154 "HEAD_SHA=$head" ISSUE=INFRA-7843 CHECK=c-test-at-head)
# pull_like <name> <jq update>: a copy of pull-one.json with that update made; echoes its path.
pull_like() {
  jq "$2" "$fixtures/pull-one.json" > "$work/$1.json"
  echo "$work/$1.json"
}

echo "case: a dispatch off refs/heads/main names one job, and is refused without one"
refused "a dispatch of a branch with no job" "no job" GITHUB_REF=refs/heads/feature/requests
refused "a tag with no job" "no job" GITHUB_REF=refs/tags/legion-envoy-v1.2.3
refused "refs/heads/Main with no job, a request since only exactly refs/heads/main is main" "no job" \
  GITHUB_REF=refs/heads/Main
refused "refs/tags/main with no job" "no job" GITHUB_REF=refs/tags/main
refused "job beside two-builds-previous" "two-builds-previous" JOB=text-checks TWO_BUILDS_PREVIOUS=legion-envoy-v1.2.2 \
  GITHUB_REF=refs/tags/legion-envoy-v1.2.3

echo "case: a job id that names no job of ci.yaml is refused"
refused "job=no-such-job" "no-such-job is no job of ci.yaml" JOB=no-such-job
refused "job=Text-Checks, which differs from text-checks in case" "Text-Checks is no job of ci.yaml" JOB=Text-Checks

echo "case: each job a request may not name is refused by name, with the reason"
# The six jobs that do no work on a dispatch, and the router, the verdict and the queue's control,
# each with the reason the spec gives (spec v20, "Which jobs a request starts"), written here.
declare -A not_requestable=(
  [private-names]="its \`if:\` admits no workflow_dispatch"
  [changelog-fragments]="its \`if:\` admits no workflow_dispatch"
  [dispatch-references]="its \`if:\` admits no workflow_dispatch"
  [dispatch-browser-pr]="its \`if:\` admits no workflow_dispatch"
  [worker-image]="its \`if:\` admits no workflow_dispatch"
  [pr-title]="it starts on a workflow_dispatch, but its steps skip on one"
  [changes]="it is the router, which every run has"
  [ci-ok]="it is the run's verdict, which every run has"
  [cancel-started]="it is the merge queue's control, which runs only on a merge group"
)
for job in private-names changelog-fragments dispatch-references dispatch-browser-pr worker-image pr-title \
  changes ci-ok cancel-started; do
  refused "job=$job" "$job cannot be requested: ${not_requestable[$job]}" JOB="$job"
done

echo "case: a request value of the wrong shape is refused"
for value in abc 0 -3 1.5 '7 ' 07; do
  refused "pull-request='$value'" "pull-request '$value' is not a positive integer" JOB=text-checks PULL_REQUEST="$value"
done
for value in "${head^^}" "${head:1}" "${head}0" "$(printf 'g%.0s' {1..40})"; do
  refused "head-sha=$value" "head-sha '$value' is not 40 lower-case hexadecimal characters" JOB=text-checks HEAD_SHA="$value"
done
for value in A-1 infra-7843 ABCDEFGHIJK-1 INFRA-7843x 'INFRA-7843 '; do
  refused "on an open pull request's head branch, with the other three values right, issue='$value'" \
    "issue '$value' is not a Dispatch issue key" "${on_pr[@]}" JOB=text-checks "${four[@]}" ISSUE="$value"
done

echo "case: a request at another commit than the run's is refused"
refused "head-sha other than GITHUB_SHA" "head-sha $other is not this run's commit $head" \
  JOB=text-checks HEAD_SHA=$other
refused "a checkout other than GITHUB_SHA" "head-sha $head is not the checked-out commit $other" \
  JOB=text-checks HEAD_SHA=$head CHECKOUT=$other

echo "case: a failed read of the branch's open pull requests is refused"
refused "the list read fails" "the read of the open pull requests whose head is legion/INFRA-7684 failed" \
  "${on_pr[@]}" JOB=text-checks "${four[@]}" CI_SCOPE_GH_PULLS_FAIL=1

echo "case: on an open pull request's head branch, a request names all four values"
for value in PULL_REQUEST HEAD_SHA ISSUE CHECK; do
  input=${value,,}
  input=${input//_/-}
  refused "a request missing $input" "names no $input" "${on_pr[@]}" JOB=text-checks "${four[@]}" "$value="
done
refused "a request that names none of the four" "names no pull-request, head-sha, issue or check" \
  "${on_pr[@]}" JOB=text-checks

echo "case: the pull request a request names is read directly and must be this branch's open one, at this commit"
refused "pull-request naming another pull request (closed, on another branch)" "pull request #7151 is closed, not open" \
  "${on_pr[@]}" JOB=text-checks "${four[@]}" PULL_REQUEST=7151 CI_SCOPE_GH_PULL="$fixtures/pull-closed.json"
refused "the named pull request is closed" "pull request #7154 is closed, not open" \
  "${on_pr[@]}" JOB=text-checks "${four[@]}" CI_SCOPE_GH_PULL="$(pull_like closed '.state = "closed"')"
refused "the named pull request is on another branch" "pull request #7154's head branch is legion/INFRA-7726, not legion/INFRA-7684" \
  "${on_pr[@]}" JOB=text-checks "${four[@]}" CI_SCOPE_GH_PULL="$(pull_like other-branch '.head.ref = "legion/INFRA-7726"')"
refused "the named pull request is a fork's" "pull request #7154 comes from someone/legion, not cybermonklabs/legion" \
  "${on_pr[@]}" JOB=text-checks "${four[@]}" CI_SCOPE_GH_PULL="$(pull_like fork '.head.repo.full_name = "someone/legion"')"
refused "the pull request's head moved" "pull request #7154's head is $other, not this run's commit $head" \
  "${on_pr[@]}" JOB=text-checks "${four[@]}" CI_SCOPE_GH_PULL="$(pull_like moved ".head.sha = \"$other\"")"
refused "a failed direct read of the named pull request" "the read of pull request #7154 failed" \
  "${on_pr[@]}" JOB=text-checks "${four[@]}" CI_SCOPE_GH_PULL_FAIL=1

echo "case: pull-request on a ref that is no open pull request's head is refused"
refused "a branch with no open pull request, naming pull-request" \
  "refs/heads/feature/requests is the head of no open pull request of cybermonklabs/legion" \
  JOB=text-checks "${four[@]}"
refused "a tag, naming pull-request" "refs/tags/legion-envoy-v1.2.3 is the head of no open pull request of cybermonklabs/legion" \
  GITHUB_REF=refs/tags/legion-envoy-v1.2.3 JOB=text-checks "${four[@]}"
refused "a fork's pull request with the same branch name is no open pull request of this branch" \
  "refs/heads/legion/INFRA-7684 is the head of no open pull request of cybermonklabs/legion" \
  "${on_pr[@]}" CI_SCOPE_GH_PULLS="$fixtures/pulls-fork.json" JOB=text-checks "${four[@]}"

echo "case: the pages of the branch's open pull requests are all read"
# page_two: a request that names none of the four values on a branch whose one same-repository
# pull request is on page two of the list, behind a full page of a same-owner fork's.
page_two() {
  refused "a request on a branch whose open pull request is on page two, behind a same-owner fork's full page" \
    "names no pull-request, head-sha, issue or check" "${on_pr[@]}" CI_SCOPE_GH_PULLS="$fixtures/pulls-page-two.json" JOB=text-checks
}
page_two

echo "case: on the open pull request's head branch fix+docs, the branch reaches gh whole"
fix_docs=(GITHUB_REF=refs/heads/fix+docs CI_SCOPE_GH_EXPECT_HEAD=cybermonklabs:fix+docs
  CI_SCOPE_GH_PULLS="$(jq '[.[] | .head.ref = "fix+docs"]' "$fixtures/pulls-one.json" > "$work/pulls-fix-docs.json" &&
    echo "$work/pulls-fix-docs.json")"
  CI_SCOPE_GH_PULL="$(pull_like pull-fix-docs '.head.ref = "fix+docs"')" JOB=text-checks)
refused "fix+docs, a request missing its issue" "names no issue" "${fix_docs[@]}" "${four[@]}" ISSUE=
check "the stand-in gh was asked for head=cybermonklabs:fix+docs" "$(holds "$calls" "head=cybermonklabs:fix+docs ")"
refused "fix+docs, a request missing its check" "names no check" "${fix_docs[@]}" "${four[@]}" CHECK=

echo "case: a pull request, a merge group and an approval's call get no output, and read no pull request"
for event in pull_request merge_group pull_request_review; do
  scope GITHUB_EVENT_NAME=$event GITHUB_REF=refs/pull/7154/merge JOB=text-checks TWO_BUILDS_PREVIOUS=legion-envoy-v1.2.2
  check "$event: exits 0, writes no output, prints nothing and calls no gh" \
    "$(is "$status|$outputs|$said|$calls" "0|{}||")"
done

# flags_of <workflow>: the filter keys callers read, independently inventoried from their text.
flags_of() {
  yq -o=json '.jobs' "$1" | jq -r '[.. | strings
    | match("fromJSON\\(needs\\.changes\\.outputs\\.(?:scope|filter_verdicts) \\|\\| \u0027\\{\\}\u0027\\)\\.([A-Za-z0-9_-]+)"; "g")
    | .captures[0].string] | unique | .[]' | sort | tr '\n' ' '
}
ci_flags=$(flags_of "$ci")
check "the test reads caller selection keys (it finds $(wc -w <<<"$ci_flags"))" "$(is "$([ "$(wc -w <<<"$ci_flags")" -gt 40 ] && echo many)" many)"

echo "case: a scheduled run and a dispatch of exactly refs/heads/main select every job"
every="$(printf '%s\n' $ci_flags every_job matched_filters | sort | tr '\n' ' ')"
scope GITHUB_EVENT_NAME=schedule GITHUB_REF=refs/heads/main IS_MAIN=true
check "a scheduled run: every flag true, matched_filters=all, every_job=true and nothing else" \
  "$(is "$(written)|$(turned_on)|$(out matched_filters)|$calls" "$every|$(printf '%s\n' $ci_flags every_job | sort | tr '\n' ' ')|all|")"
scope GITHUB_REF=refs/heads/main IS_MAIN=true
check "a dispatch of main: every flag, and no notice" \
  "$(is "$(written)|$(out matched_filters)|$(notices)|$calls" "$every|all||")"
scope GITHUB_REF=refs/heads/main IS_MAIN=true JOB=text-checks
check "a dispatch of main with job=text-checks: every flag, and no pull request read" \
  "$(is "$(written)|$(out matched_filters)|$(out requested_jobs)|$calls" "$every|all||")"
check "and a notice that the job is not read" \
  "$(is "$(notices)" "::notice title=ci request::a dispatch of refs/heads/main runs every job, so this request is not read: job=text-checks pull-request= head-sha= issue= check=")"

echo "case: two-builds-previous on main is refused by the scope step, as today"
scope GITHUB_REF=refs/heads/main IS_MAIN=true TWO_BUILDS_PREVIOUS=legion-envoy-v1.2.2
check "exits 1, writes nothing and says why" \
  "$(is "$status|$outputs|$(holds "$err" "::error::two-builds-previous runs the two-build job alone")" "1|{}|true")"

echo "case: the release comparison selects the two-build job alone"
for ref in refs/tags/legion-envoy-v1.2.3 refs/heads/release-check; do
  scope GITHUB_REF=$ref TWO_BUILDS_PREVIOUS=legion-envoy-v1.2.2
  check "$ref: dispatch_two_builds, dispatch_two_builds_go and two_builds_alone, nothing else, no pull request read" \
    "$(is "$status|$(written)|$(turned_on)|$calls" "0|dispatch_two_builds dispatch_two_builds_go two_builds_alone |dispatch_two_builds dispatch_two_builds_go two_builds_alone |")"
done

# The step gates of ci.yaml: the flags a job reads by name outside its `if:` (lint's go_notices and
# dispatch-two-builds' dispatch_two_builds_go), written here.
gates='dispatch_two_builds_go go_notices'
declare -A edges_of=() tests_of=() flags_cache=() jobs_cache=()
# edges_of_workflow <workflow>: each `needs:` and native wait edge as "<job> <need>", then `end`.
# Read the called files independently of the selector, with the same caller ownership contract.
edges_of_workflow() {
  python3 - "$1" <<'PY'
import sys
from pathlib import Path
import yaml

workflow = Path(sys.argv[1])
jobs = yaml.safe_load(workflow.read_text()).get("jobs") or {}
callers = {}
for name, job in jobs.items():
    path = (job or {}).get("uses", "")
    if path.startswith("./.github/workflows/"):
        callers.setdefault(path, []).append(name)
steps = {name: list((job or {}).get("steps") or []) for name, job in jobs.items()}
for path, owners in callers.items():
    called = yaml.safe_load((workflow.parent / Path(path).name).read_text())
    for name, job in (called.get("jobs") or {}).items():
        for owner in ([name] if len(owners) > 1 and name in owners else owners):
            steps[owner] += (job or {}).get("steps") or []
for name, job in jobs.items():
    needs = (job or {}).get("needs") or []
    for need in ([needs] if isinstance(needs, str) else needs):
        print(name, need)
    for step in steps[name]:
        env = (step or {}).get("env") or {}
        if "WAIT_IN_PLACE_PRODUCERS" in env:
            for producer in str(env["WAIT_IN_PLACE_PRODUCERS"]).split():
                print(name, producer)
print("end")
PY
}
# tests_of_workflow <workflow>: {each job: the outputs of changes its `if:` names, sorted} as JSON.
tests_of_workflow() {
  yq -o=json '.jobs' "$1" | jq -c 'map_values([.if // "" | tostring
    | match("fromJSON\\(needs\\.changes\\.outputs\\.(?:scope|filter_verdicts) \\|\\| \u0027\\{\\}\u0027\\)\\.([A-Za-z0-9_-]+)"; "g").captures[0].string] | unique)'
}
# prepare <workflow>: fills the caches above outside any subshell, so inventory does not re-parse
# the workflow on every job.
prepare() {
  local workflow=$1
  if [ -z "${flags_cache[$workflow]:-}" ]; then
    flags_cache[$workflow]=$(flags_of "$workflow")
    jobs_cache[$workflow]=$(yq '.jobs | keys | .[]' "$workflow" | tr '\n' ' ')
    tests_of[$workflow]=$(tests_of_workflow "$workflow")
  fi
  if [ -z "${edges_of[$workflow]:-}" ]; then
    edges_of[$workflow]=$(edges_of_workflow "$workflow")
  fi
}
# closure_of <workflow> <job>: the job, its `needs:` but changes and native wait producers, each
# followed again; sorted, a space after each. A walk of its own.
closure_of() {
  local key=$1 job from to
  if [ -z "${edges_of[$key]:-}" ]; then
    edges_of[$key]=$(edges_of_workflow "$1")
  fi
  local -A seen=(["$2"]=1)
  local queue=("$2")
  while [ "${#queue[@]}" -gt 0 ]; do
    job=${queue[0]}
    queue=("${queue[@]:1}")
    while read -r from to; do
      if [ "$from" = "$job" ] && [ "$to" != changes ] && [ -z "${seen[$to]:-}" ]; then
        seen[$to]=1
        queue+=("$to")
      fi
    done <<<"${edges_of[$key]}"
  done
  printf '%s\n' "${!seen[@]}" | sort | tr '\n' ' '
}
# tests <workflow> <job>...: the outputs of changes the `if:` of those jobs names, sorted, a space
# after each; read here off every job, one whose key line marks it outside ci-ok's accounting
# among them.
tests() {
  local workflow=$1
  shift
  if [ -z "${tests_of[$workflow]:-}" ]; then
    tests_of[$workflow]=$(tests_of_workflow "$workflow")
  fi
  jq -r --args '. as $tests | [$ARGS.positional[] | $tests[.][]?] | unique | .[]' "$@" <<<"${tests_of[$workflow]}" | sort -u | tr '\n' ' '
}
# words_in <list> <list>: the words of the first list that the second holds, sorted, a space after
# each; words_out: those it does not hold.
words_in() { comm -12 <(tr ' ' '\n' <<<"$1" | sed '/^$/d' | sort -u) <(tr ' ' '\n' <<<"$2" | sed '/^$/d' | sort -u) | tr '\n' ' '; }
words_out() { comm -23 <(tr ' ' '\n' <<<"$1" | sed '/^$/d' | sort -u) <(tr ' ' '\n' <<<"$2" | sed '/^$/d' | sort -u) | tr '\n' ' '; }

# accepted_shape <workflow> <job> <closure>: true when the last run accepted a request
# of <job>: exit 0; requested_jobs the closure given; matched_filters=all; no refusal, every_job or
# two_builds_alone; as flags exactly those that the `if:` of a member of the closure tests, the step
# gates, and each flag that no job's `if:` tests, each `true`; and the accepted notice.
accepted_shape() {
  local workflow=$1 job=$2 closure=$3 flags all_jobs requested want got fault=''
  flags=${flags_cache[$workflow]:-$(flags_of "$workflow")}
  all_jobs=${jobs_cache[$workflow]:-$(yq '.jobs | keys | .[]' "$workflow" | tr '\n' ' ')}
  requested=$(out requested_jobs)
  # shellcheck disable=SC2046,SC2086 # the closure, the job ids and the word lists are words.
  want=$(printf '%s\n' $(words_in "$(tests "$workflow" $closure)" "$flags") $gates \
    $(words_out "$flags" "$(tests "$workflow" $all_jobs)") | sed '/^$/d' | sort -u | tr '\n' ' ')
  got=$(words_in "$(written)" "$flags")
  [ "$status" = 0 ] || fault+=" exit $status;"
  [ "$(jq -r '.[]' <<<"$requested" 2>/dev/null | sort | tr '\n' ' ' || true)" = "$closure" ] ||
    fault+=" requested_jobs is $requested, not the closure $closure;"
  [ "$(words_out "$(written)" "$flags")" = "matched_filters requested_jobs " ] ||
    fault+=" it writes $(words_out "$(written)" "$flags")beside the flags;"
  [ "$(out matched_filters)" = all ] || fault+=" matched_filters is $(out matched_filters);"
  [ "$got" = "$want" ] || fault+=" its flags are $got, not $want;"
  [ "$(words_in "$(turned_on)" "$flags")" = "$got" ] || fault+=" a flag it writes is not true;"
  [ "$(notices)" = "::notice title=ci request::accepted job=$(escaped "$job") closure=$(escaped "$requested") $(escaped_values)" ] ||
    fault+=" its notice is $(notices);"
  if [ -z "$fault" ]; then
    echo true
  else
    [ -n "$QUIET" ] || echo "    job=$job:$fault" >&2
    explain
    echo false
  fi
}
# The values of the last request, as its notice prints them; set by request.
values=(PULL_REQUEST= HEAD_SHA= ISSUE= CHECK=)
escaped_values() {
  local -A given=()
  local value
  for value in "${values[@]}"; do given[${value%%=*}]=${value#*=}; done
  printf 'pull-request=%s head-sha=%s issue=%s check=%s' "$(escaped "${given[PULL_REQUEST]}")" \
    "$(escaped "${given[HEAD_SHA]}")" "$(escaped "${given[ISSUE]}")" "$(escaped "${given[CHECK]}")"
}
# job_flags_named <workflow>: true when each job flag the last run wrote (a flag some job's `if:`
# tests, read off every job, and no step gate) is tested by the `if:` of a job of requested_jobs.
job_flags_named() {
  local workflow=$1 flag stray='' named job_flags flags all_jobs
  flags=${flags_cache[$workflow]:-$(flags_of "$workflow")}
  all_jobs=${jobs_cache[$workflow]:-$(yq '.jobs | keys | .[]' "$workflow" | tr '\n' ' ')}
  # shellcheck disable=SC2046 # the jobs are words.
  named=$(tests "$workflow" $(jq -r '.[]' <<<"$(out requested_jobs)" 2>/dev/null || true))
  # shellcheck disable=SC2086 # all_jobs is words.
  job_flags=$(words_out "$(words_in "$(tests "$workflow" $all_jobs)" "$flags")" "$gates")
  for flag in $(words_in "$(written)" "$job_flags"); do
    [ -n "$(words_in "$flag" "$named")" ] || stray+="$flag "
  done
  if [ -z "$stray" ]; then echo true; else
    [ -n "$QUIET" ] || echo "    job flags no job of requested_jobs tests: $stray" >&2
    echo false
  fi
}

# request <job> [NAME=value]...: runs a request of <job> (with scope's defaults, the branch with no
# open pull request), keeping its values for the notice.
request() {
  local job=$1
  shift
  values=(PULL_REQUEST= HEAD_SHA= ISSUE= CHECK=)
  local arg
  for arg in "$@"; do
    case $arg in PULL_REQUEST=* | HEAD_SHA=* | ISSUE=* | CHECK=*) values+=("$arg") ;; esac
  done
  scope JOB="$job" "$@"
}

# inventory <workflow> <refused job=reason>...: every job id of the workflow but
# changes, ci-ok and cancel-started, requested one at a time on a branch with no open pull request.
# A job whose closure (its own walk) holds a job of the refused list given is expected refused,
# naming the first of them (the job itself, else the first of the others by name) and its reason;
# every other is expected accepted, with its closure (accepted_shape), and each job flag it writes
# names a job of requested_jobs.
inventory() {
  local workflow=$1 job closure member first reason
  shift
  local -A reasons=()
  for member in "$@"; do reasons[${member%%=*}]=${member#*=}; done
  prepare "$workflow"
  WORKFLOW=$workflow
  for job in ${jobs_cache[$workflow]}; do
    case $job in changes | ci-ok | cancel-started) continue ;; esac
    closure=$(closure_of "$workflow" "$job")
    first=''
    if [ -n "${reasons[$job]:-}" ]; then
      first=$job
    else
      for member in $closure; do
        if [ -n "${reasons[$member]:-}" ]; then first=$member; break; fi
      done
    fi
    request "$job"
    if [ -z "$first" ]; then
      check "job=$job is accepted: closure $closure" "$(accepted_shape "$workflow" "$job" "$closure")"
      check "job=$job: each job flag it writes names a job of requested_jobs" "$(job_flags_named "$workflow")"
    elif [ "$first" = "$job" ]; then
      check "job=$job is refused with its own reason" \
        "$(is "$(refusal_shape)|$(holds "$(out refusal)" "job $job cannot be requested: ${reasons[$job]}")" "true|true")"
    else
      check "job=$job is refused with the reason of $first, which its closure holds" \
        "$(is "$(refusal_shape)|$(holds "$(out refusal)" "job $job needs $first, which cannot be requested: ${reasons[$first]}")" "true|true")"
    fi
  done
  WORKFLOW=$ci
}
no_dispatch_reason="its \`if:\` admits no workflow_dispatch"
refused_on_ci=()
for job in private-names changelog-fragments dispatch-references dispatch-browser-pr worker-image pr-title; do
  refused_on_ci+=("$job=${not_requestable[$job]}")
done

echo "case: a request of each job of ci.yaml but the six starts it and its closure, and turns on no flag of another job"
inventory "$ci" "${refused_on_ci[@]}"

echo "case: on an accepted request the step gates are true, and start no job by themselves"
request text-checks
check "job=text-checks writes go_notices and dispatch_two_builds_go true" \
  "$(is "$(out go_notices)|$(out dispatch_two_builds_go)" "true|true")"
check "and requested_jobs is [\"text-checks\"] alone" "$(is "$(out requested_jobs)" '["text-checks"]')"

# fixture_copy <dir>: a copy of ci.yaml with the fixture's caller-local formulas, exempt-report's
# key line marked outside ci-ok's accounting (fixture-jobs.yaml marks it). Its changes host keeps
# only the unchanged shared aggregate interface.
fixture_copy() {
  mkdir -p "$1/.github/workflows"
  cp "${ci%/*}/"*.yaml "$1/.github/workflows/"
  python3 - "$ci" "$fixtures/fixture-jobs.yaml" "$1/.github/workflows/ci.yaml" <<'PY' || return 1
import sys

ci, jobs, out = sys.argv[1:4]
lines = open(ci).read().splitlines(keepends=True)
at = lines.index("  ci-ok:  # ci-ok: outside its accounting\n")
while lines[at - 1].startswith("  #"):
    at -= 1
lines[at:at] = open(jobs).read().splitlines(keepends=True) + ["\n"]
open(out, "w").write("".join(lines))
PY
  echo "$1/.github/workflows/ci.yaml"
}
fixture=$(fixture_copy "$work/fixture")

echo "case: over the fixture copy, the fixture jobs are refused with their reasons and exempt-report is accepted"
inventory "$fixture" "${refused_on_ci[@]}" "pr-only=$no_dispatch_reason" "no-dispatch=$no_dispatch_reason"
# exempt_report_accepted: a request of exempt-report over the fixture copy is accepted with the
# closure exempt-report and dispatch-browser.
exempt_report_accepted() {
  WORKFLOW=$fixture request exempt-report
  accepted_shape "$fixture" exempt-report "dispatch-browser exempt-report "
}
check "a request of exempt-report, whose key line marks it outside ci-ok's accounting, is accepted with dispatch-browser" \
  "$(exempt_report_accepted)"
# text_checks_in_fixture: a request of text-checks over the fixture copy turns on no fixture job's
# flag (each job flag it writes names a job of requested_jobs).
text_checks_in_fixture() {
  WORKFLOW=$fixture request text-checks
  job_flags_named "$fixture"
}
check "a request of text-checks in the fixture copy turns exempt_report off" "$(text_checks_in_fixture)"

echo "case: a request of either fallback starts ci-images through needs: or native wait steps alone"
no_needs=$work/no-needs/.github/workflows/ci.yaml
mkdir -p "${no_needs%/ci.yaml}"
cp "${ci%/*}/"*.yaml "${no_needs%/*}/"
python3 - "$ci" "$no_needs" <<'PY'
import sys

body = open(sys.argv[1]).read()
for job in ("tool-fallback", "tool-fallback-arm"):
    text = f"  {job}:\n    needs:\n      - changes\n\n      - ci-images\n"
    if body.count(text) != 1:
        sys.exit(f"no-needs copy: ci.yaml holds {text!r} {body.count(text)} times, not once")
    body = body.replace(text, f"  {job}:\n    needs: changes\n")
open(sys.argv[2], "w").write(body)
PY
# wait_step <workflow file> <job> <producers>: a real native wait step first in that job.
wait_step() {
  python3 - "$@" <<'PY'
import sys

path, job, producers = sys.argv[1:]
body = open(path).read()
start = f"  {job}:\n"
if body.count(start) != 1:
    sys.exit(f"wait_step: {path} holds {start!r} {body.count(start)} times, not once")
at = body.index("    steps:\n", body.index(start)) + len("    steps:\n")
body = body[:at] + f"      - env:\n          WAIT_IN_PLACE_PRODUCERS: {producers}\n        run: echo wait\n" + body[at:]
open(path, "w").write(body)
PY
}
# fallback <job> <workflow>: true when the native request starts <job> and ci-images alone.
fallback() {
  WORKFLOW=$2 request "$1"
  accepted_shape "$2" "$1" "$(printf '%s\n' ci-images "$1" | sort | tr '\n' ' ')"
}
for job in tool-fallback tool-fallback-arm; do
  check "job=$job on ci.yaml (needs: ci-images): $job and ci-images alone" "$(fallback "$job" "$ci")"
  wait_step "${no_needs%/*}/ci-job-$job.yaml" "$job" ci-images
  check "job=$job on a copy with no needs edge, its called workflow waits for ci-images" \
    "$(fallback "$job" "$no_needs")"
done

echo "case: a shared called file keeps named sub-jobs' waits separate and gives common waits to both callers"
shared=$work/shared/.github/workflows/ci.yaml
mkdir -p "${shared%/*}"
cp "${ci%/*}/"*.yaml "${shared%/*}/"
wait_step "${shared%/*}/ci-job-test.yaml" test ci-images
wait_step "${shared%/*}/ci-job-test.yaml" tooling-checks tool-fallback-arm
cat >> "${shared%/*}/ci-job-test.yaml" <<'YAML'
  common:
    runs-on: ubuntu-24.04-arm
    steps:
      - env:
          WAIT_IN_PLACE_PRODUCERS: typecheck
        run: echo wait
YAML
shared_request() {
  WORKFLOW=$shared request "$1"
  accepted_shape "$shared" "$1" "$2"
}
check "test owns only its named wait and the common wait" \
  "$(shared_request test "ci-images test typecheck ")"
check "tooling-checks owns its named wait, the producer's transitive needs, and the common wait" \
  "$(shared_request tooling-checks "ci-images tool-fallback-arm tooling-checks typecheck ")"
check "the independent walker preserves named attribution and the transitive closure" \
  "$(is "$(closure_of "$shared" tooling-checks)" "ci-images tool-fallback-arm tooling-checks typecheck ")"

echo "case: unknown native producers are still refused by the scope selector"
unknown=$work/unknown/.github/workflows/ci.yaml
mkdir -p "${unknown%/*}"
cp "${ci%/*}/"*.yaml "${unknown%/*}/"
wait_step "${unknown%/*}/ci-job-tool-fallback.yaml" tool-fallback gone
WORKFLOW=$unknown refused "unknown native producer" "job tool-fallback needs gone, which cannot be requested: it is no job of ci.yaml" \
  JOB=tool-fallback

echo "case: one closure algorithm follows native wait and needs chains, while needs-only excludes waits"
native_graph='{
  workflow: {jobs: {
    root: {needs: ["changes", "needed"], steps: [
      {env: {WAIT_IN_PLACE_PRODUCERS: "producer producer"}},
      {env: {WAIT_IN_PLACE_PRODUCERS: "producer"}}]},
    needed: {needs: "leaf"}, leaf: {needs: "root"},
    producer: {needs: "via-need", steps: [{env: {WAIT_IN_PLACE_PRODUCERS: "tail"}}]},
    "via-need": {}, tail: {}, changes: {}}},
  documents: {}, producers: {root: ["invented"]}}'
graph_result=$(jq -cn -L "$script_dir" "include \"ci-job-graph\"; $native_graph
  | {waits: wait_producers, full: prerequisites(\"root\"), needs: needs_prerequisites(\"root\")}")
check "producer lists are sorted/unique, transitive closure excludes changes and self, and needs-only excludes waits" \
  "$(is "$graph_result" '{"waits":{"root":["producer"],"producer":["tail"]},"full":["leaf","needed","producer","tail","via-need"],"needs":["leaf","needed"]}')"
check "without a native wait, a supplied legacy entry cannot invent a producer" \
  "$(is "$(jq -cn -L "$script_dir" "include \"ci-job-graph\"; $native_graph
    | del(.workflow.jobs.root.steps) | prerequisites(\"root\")")" '["leaf","needed"]')"

echo "case: an open pull request's head branch, all four values right, is accepted"
# on_pr_accepted <pulls list> [NAME=value]...: a request of text-checks on #7154's branch, naming it
# right, over that list, is accepted.
on_pr_accepted() {
  local pulls=$1
  shift
  request text-checks "${on_pr[@]}" CI_SCOPE_GH_PULLS="$pulls" "${four[@]}" "$@"
  accepted_shape "$ci" text-checks "text-checks "
}
check "the list holds #7154" "$(on_pr_accepted "$fixtures/pulls-one.json")"
check "the list holds #7154 and #7153, both of this branch" "$(on_pr_accepted "$fixtures/pulls-two.json")"
request text-checks "${on_pr[@]}" CI_SCOPE_GH_PULLS="$fixtures/pulls-page-one.json" "${four[@]}"
check "a named pull request that the list's first page does not hold is read directly and accepted" \
  "$(accepted_shape "$ci" text-checks "text-checks ")"
check "and the direct read was made" "$(holds "$calls" "api repos/cybermonklabs/legion/pulls/7154")"
check "fix+docs, all four right" "$(request text-checks "${fix_docs[@]}" "${four[@]}" &&
  accepted_shape "$ci" text-checks "text-checks ")"
check "a fork's pull request of the same branch name: a request naming none of the four is accepted" \
  "$(request text-checks "${on_pr[@]}" CI_SCOPE_GH_PULLS="$fixtures/pulls-fork.json" &&
    accepted_shape "$ci" text-checks "text-checks ")"

echo "case: a request accepts any check id, Dispatch's own forms among them, and keeps it whole in its notice"
# check_id <id>: true when a request of text-checks naming check=<id> is accepted, its notice is one
# line whose check value, unescaped, is the id, and no file x is left in the step's directory (an id
# such as `$(touch x)` runs nothing).
check_id() {
  request text-checks CHECK="$1"
  local line said_id
  line=$(notices)
  said_id=$(python3 -c 'import re, sys; print(re.sub("%(25|0D|0A)", lambda m: {"25": "%", "0D": "\r", "0A": "\n"}[m.group(1)], sys.argv[1].split(" check=", 1)[1]), end="")' "$line" 2>/dev/null || true)
  if [ "$(accepted_shape "$ci" text-checks "text-checks ")" = true ] && [ "$said_id" = "$1" ] &&
    [ "$(wc -l <<<"$line")" = 1 ] && [ ! -e "$root/x" ]; then echo true; else echo false; fi
}
for id in c-test-at-head q:1 décision 'a b' "$(printf 'c%.0s' {1..300})"; do
  check "check='${id:0:40}' (${#id} characters)" "$(check_id "$id")"
done
for id in '100%' $'a\rb' $'a\nb' '$(touch x)' $'%0A::error::injected\n::error::x'; do
  check "check=$(printf '%q' "$id") is escaped in the notice, reads back whole, and runs nothing" "$(check_id "$id")"
done
request text-checks CHECK=$'50%\r\n'
check "the notice holds %25%0D%0A for %, CR and LF" "$(holds "$(notices)" "check=50%25%0D%0A")"

# The commits of the captures of a commit's pull requests (testdata/ci-scope/README): the head of
# the open pull request #7207, a commit of its branch that is not its head, main's tip then, and the
# head of the open pull request #2653 from a fork.
pr_tip=d7afa79aa389ee8d3b777275ec956f802ad385a3
inside=338c6da3cadc340c3ab6192ec6734f674d7b9efe
main_tip=d679cfeb6efb6d31582c7a8b5ec4502cc63be8fd
fork_tip=7837abb79bf34b4bad9ef886b8fe742e32dbc562
# A run at each commit on scope's default branch, which no open pull request has as its head, with
# the stand-in gh's answers for the commit's pull requests and for the open list (default `[]`).
at_head=("GITHUB_SHA=$pr_tip" "CI_SCOPE_GH_COMMIT_PULLS=$fixtures/commit-pulls-head.json")
at_closed=("GITHUB_SHA=$pr_tip" "CI_SCOPE_GH_COMMIT_PULLS=$fixtures/commit-pulls-closed-head.json")
at_inside=("GITHUB_SHA=$inside" "CI_SCOPE_GH_COMMIT_PULLS=$fixtures/commit-pulls-inside.json"
  "CI_SCOPE_GH_OPEN_PULLS=$fixtures/pulls-open-none-at-head.json")
at_main=("GITHUB_SHA=$main_tip" "CI_SCOPE_GH_COMMIT_PULLS=$fixtures/commit-pulls-main.json"
  "CI_SCOPE_GH_OPEN_PULLS=$fixtures/pulls-open-none-at-head.json")
at_main_open=("GITHUB_SHA=$main_tip" "CI_SCOPE_GH_COMMIT_PULLS=$fixtures/commit-pulls-main.json"
  "CI_SCOPE_GH_OPEN_PULLS=$fixtures/pulls-open-main-head.json")
at_fork=("GITHUB_SHA=$fork_tip" "CI_SCOPE_GH_COMMIT_PULLS=$fixtures/commit-pulls-fork-head.json"
  "CI_SCOPE_GH_OPEN_PULLS=$fixtures/pulls-open-fork-head.json")
# The four values that name #7207 at its head.
four_at_head=(PULL_REQUEST=7207 "HEAD_SHA=$pr_tip" ISSUE=INFRA-7843 CHECK=c-test-at-head)
# at_commit <sha> <pull requests> <missing values>: the refusal at a commit that is the head of an
# open pull request.
at_commit() {
  printf 'commit %s is the head of open pull request %s, so a request names pull-request, head-sha, issue and check: this one names no %s' \
    "$1" "$2" "$3"
}
none_named="pull-request, head-sha, issue or check"
# The list reads as the stand-in gh logs each call: the open pull requests of scope's default
# branch, a commit's pull requests and the open list.
branch_read="api --paginate -X GET repos/cybermonklabs/legion/pulls -f state=open -f head=cybermonklabs:feature/requests -f per_page=100"
commit_read() { printf 'api --paginate -X GET repos/cybermonklabs/legion/commits/%s/pulls -f per_page=100' "$1"; }
open_read="api --paginate -X GET repos/cybermonklabs/legion/pulls -f state=open -f per_page=100"

echo "case: at a commit that is the head of an open pull request, a request on another ref names all four values"
refused "none of the four values on another branch at #7207's head commit" "$(at_commit "$pr_tip" "#7207" "$none_named")" \
  JOB=text-checks "${at_head[@]}"
check "  it read the run's commit's pull requests, on every page, as a GET" "$(holds "$calls" "$(commit_read "$pr_tip")")"
check "  and, the first read having found the open head, made no read of the open list" \
  "$(is "$(holds "$calls" "$open_read")" false)"
refused "none of the four values on a tag at #7207's head commit" "$(at_commit "$pr_tip" "#7207" "$none_named")" \
  JOB=text-checks GITHUB_REF=refs/tags/legion-envoy-v1.2.3 "${at_head[@]}"
refused "pull-request alone missing at #7207's head commit" "$(at_commit "$pr_tip" "#7207" pull-request)" \
  JOB=text-checks "${at_head[@]}" "${four_at_head[@]}" PULL_REQUEST=
check "  the refusal names pull-request alone" "$(is "$(out refusal)" "$(at_commit "$pr_tip" "#7207" pull-request)")"
refused "pull-request and check missing at #7207's head commit" "$(at_commit "$pr_tip" "#7207" "pull-request or check")" \
  JOB=text-checks "${at_head[@]}" "${four_at_head[@]}" PULL_REQUEST= CHECK=
# With pull-request named, the ref that is no open pull request's head branch refuses first.
no_head_branch="refs/heads/feature/requests is the head of no open pull request of cybermonklabs/legion, and the request names pull-request #7207"
refused "check alone missing at #7207's head commit, on a ref that is no open pull request's head branch" "$no_head_branch" \
  JOB=text-checks "${at_head[@]}" "${four_at_head[@]}" CHECK=
refused "all four values on another branch at #7207's head commit, the ref being no open pull request's head branch" \
  "$no_head_branch" JOB=text-checks "${at_head[@]}" "${four_at_head[@]}"
check "  and no commit's pull requests were read" "$(is "$(holds "$calls" /commits/)" false)"

echo "case: a failed read of the open pull requests whose head is the run's commit is refused"
refused "a failed read of the commit's pull requests" "the read of the open pull requests whose head is commit $pr_tip failed" \
  JOB=text-checks "${at_head[@]}" CI_SCOPE_GH_COMMIT_PULLS_FAIL=1
refused "a failed read of the open list" "the read of the open pull requests whose head is commit $main_tip failed" \
  JOB=text-checks "${at_main[@]}" CI_SCOPE_GH_OPEN_PULLS_FAIL=1

echo "case: when the commit's pull requests hold no open one whose head is the commit, the open list decides"
request text-checks "${at_inside[@]}"
check "a commit inside #7207's branch, not its head, none of the four values: accepted" \
  "$(accepted_shape "$ci" text-checks "text-checks ")"
check "  after a read of the open list, on every page, as a GET" "$(holds "$calls" "$open_read")"
request text-checks "${at_main[@]}"
check "main's tip, whose pull requests name only the merged #7098, none of the four values, no open pull request at it: accepted" \
  "$(accepted_shape "$ci" text-checks "text-checks ")"
check "  after a read of the open list" "$(holds "$calls" "$open_read")"
check "a commit whose one pull request has it as its head but is closed, none of the four values: accepted" \
  "$(request text-checks "${at_closed[@]}" && accepted_shape "$ci" text-checks "text-checks ")"
refused "the head commit of the fork's open pull request #2653, which the commit's pull requests omit and the open list holds" \
  "$(at_commit "$fork_tip" "#2653" "$none_named")" JOB=text-checks "${at_fork[@]}"
refused "a commit of main that the open pull request #7154 has as its head, the commit's pull requests naming only the merged #7098" \
  "$(at_commit "$main_tip" "#7154" "$none_named")" JOB=text-checks "${at_main_open[@]}"

echo "case: each list read reads every page, as a GET"
# stand_in <gh argument>...: the stand-in gh's exit status for one call, with its default answers.
stand_in() { "$fixtures/gh" "$@" > /dev/null 2>&1 && echo 0 || echo $?; }
# list_read <what> <gh argument>...: one list read, its route and fields, made through the stand-in
# gh as the selector makes it, without --paginate, and without -X GET.
list_read() {
  local what=$1
  shift
  check "$what with --paginate -X GET is answered, exit 0" "$(is "$(stand_in api --paginate -X GET "$@")" 0)"
  check "$what without --paginate is refused by the stand-in gh, exit 2" "$(is "$(stand_in api -X GET "$@")" 2)"
  check "$what with -f fields and no -X GET is refused by the stand-in gh, exit 2" "$(is "$(stand_in api --paginate "$@")" 2)"
}
list_read "the branch's list" repos/cybermonklabs/legion/pulls -f state=open -f head=cybermonklabs:legion/INFRA-7684 -f per_page=100
list_read "a commit's pull requests" "repos/cybermonklabs/legion/commits/$pr_tip/pulls" -f per_page=100
list_read "the open list" repos/cybermonklabs/legion/pulls -f state=open -f per_page=100
# A commit's pull requests on two pages, one array as `gh api --paginate` prints it: a full page of
# 100 open pull requests whose head is another commit, then #7207, whose head is the commit.
jq -c --arg other "$inside" '[range(100) as $i | .[0] | .number = 9001 + $i | .head.sha = $other] + .' \
  "$fixtures/commit-pulls-head.json" > "$work/commit-pulls-page-two.json"
at_page_two=("GITHUB_SHA=$pr_tip" "CI_SCOPE_GH_COMMIT_PULLS=$work/commit-pulls-page-two.json")
refused "#7207 on page two of the commit's pull requests, behind a full page whose heads are another commit" \
  "$(at_commit "$pr_tip" "#7207" "$none_named")" JOB=text-checks "${at_page_two[@]}"
check "  naming #7207 alone" "$(is "$(out refusal)" "$(at_commit "$pr_tip" "#7207" "$none_named")")"

echo "case: the commit's reads are made only where they decide"
request text-checks
check "a request with none of the four values on a branch with no pull request, both commit reads answering []: accepted" \
  "$(accepted_shape "$ci" text-checks "text-checks ")"
check "  its gh calls: the branch's list, the run's commit's pull requests and the open list, in that order" \
  "$(is "$calls" "$branch_read"$'\n'"$(commit_read "$head")"$'\n'"$open_read")"
request text-checks "${on_pr[@]}" "${four[@]}"
check "on #7154's head branch, all four values right: accepted" "$(accepted_shape "$ci" text-checks "text-checks ")"
check "  its gh calls: the branch's list and the direct read of #7154, and no commit read" \
  "$(is "$calls" "api --paginate -X GET repos/cybermonklabs/legion/pulls -f state=open -f head=cybermonklabs:legion/INFRA-7684 -f per_page=100"$'\n'"api repos/cybermonklabs/legion/pulls/7154")"
request text-checks "${on_pr[@]}" "${at_head[@]}"
check "on #7154's head branch, none of the four values: refused by the branch, with no commit read" \
  "$(is "$(holds "$(out refusal)" "legion/INFRA-7684 is the head of open pull request #7154")|$(holds "$calls" /commits/)" "true|false")"

echo "case: dispatch_reason refuses the two forms alone, read with GitHub's precedence"
# reason_of <condition>: dispatch_reason of a job whose `if:` is <condition>, or null.
reason_of() {
  jq -n -r -L "$script_dir" --arg condition "$1" \
    'include "ci-job-graph"; {workflow: {jobs: {probe: {if: $condition}}}, documents: {}} | dispatch_reason("probe") // "null"'
}
while IFS='|' read -r label condition; do
  want=$label
  [ "$want" = refused ] && want=$no_dispatch_reason
  check "$label: $condition" "$(is "$(reason_of "$condition")" "$want")"
done <<'ROWS'
refused|(github.event_name == 'merge_group' && github.run_attempt == '1') || github.event_name == 'schedule'
refused|${{ github.event_name == 'merge_group' && github.run_attempt == '1' }}
refused|github.event_name == 'pull_request'
refused|((github.event_name == 'pull_request') || (github.event_name == 'merge_group'))
refused|github.event_name == 'pull_request' && needs.changes.outputs.typecheck == 'true'
refused|needs.changes.outputs.typecheck == 'true' && (github.event_name == 'pull_request' || github.event_name == 'schedule')
refused|github.event_name != 'workflow_dispatch' && needs.changes.outputs.typecheck == 'true'
refused|${{ !cancelled() && github.event_name != 'workflow_dispatch' }}
null|github.event_name == 'pull_request' && needs.changes.outputs.mixed_or == 'true' || github.event_name == 'workflow_dispatch'
null|github.event_name == 'pull_request' || needs.changes.outputs.typecheck == 'true'
null|github.event_name == 'workflow_dispatch' || github.event_name == 'schedule'
null|(github.event_name != 'merge_group' || github.run_attempt == '1') && needs.changes.outputs.typecheck == 'true'
null|github.event_name != 'workflow_dispatch' || needs.changes.result == 'success'
null|contains('github.event_name == ''pull_request''', 'x') && needs.changes.outputs.typecheck == 'true'
null|${{ !cancelled() }}
ROWS
check "dispatch_reason reads private-names' whole condition in ci.yaml as no dispatch" \
  "$(is "$(jq -n -r -L "$script_dir" --argjson workflow "$(yq -o=json . "$ci")" \
    'include "ci-job-graph"; {workflow: $workflow, documents: {}} | dispatch_reason("private-names")')" "$no_dispatch_reason")"

echo "case: a called workflow that cannot be read fails the step, and is no refusal"
broken=$work/broken/.github/workflows/ci.yaml
mkdir -p "${broken%/*}"
cp "${ci%/*}/"*.yaml "${broken%/*}/"
printf '{\n' > "${broken%/*}/ci-job-tool-fallback.yaml"
WORKFLOW=$broken request text-checks
check "a request over a called workflow that is no YAML: exit non-zero, no refusal and no output" \
  "$(is "$([ "$status" -ne 0 ] && echo failed)|$outputs" "failed|{}")"

# scripts_with <dir> <file> <text> <replacement> [<text> <replacement>]...: a directory of links to
# every file of this one, but <file>, a copy with each <text> replaced by its <replacement>, in
# order; echoes the directory. A <text> the file does not hold exactly once, after the pairs before
# it, and a replacement that is its own text stop the harness, naming the text, since a case run
# over an unchanged copy would test the file as it is.
scripts_with() {
  local dir=$1 file=$2 entry
  shift 2
  mkdir -p "$dir"
  for entry in "$script_dir"/*; do
    [ "${entry##*/}" = "$file" ] || ln -s "$entry" "$dir/${entry##*/}"
  done
  cp "$script_dir/$file" "$dir/$file"
  python3 - "$dir/$file" "$@" <<'PY'
import sys

path, pairs = sys.argv[1], sys.argv[2:]
if not pairs or len(pairs) % 2:
    sys.exit(f"scripts_with: {path}: give <text> <replacement> pairs, not {len(pairs)} argument(s)")
body = open(path).read()
for text, replacement in zip(pairs[::2], pairs[1::2]):
    if body.count(text) != 1:
        sys.exit(f"scripts_with: {path} holds {text!r} {body.count(text)} times, not once")
    if replacement == text:
        sys.exit(f"scripts_with: {path}: {text!r} is replaced by itself, which changes nothing")
    body = body.replace(text, replacement)
open(path, "w").write(body)
PY
  echo "$dir"
}

echo "case: on main, on a pull request and on a request, a script that fails fails the scope step"
step_run=$(yq '.jobs.changes.steps[] | select(.id == "scope") | .run' "${ci%/*}/ci-job-ci-filters.yaml")
check "the scope step runs .github/scripts/ci-scope.sh" "$(is "$step_run" .github/scripts/ci-scope.sh)"
failing=$(scripts_with "$work/scripts-failing" ci-scope.sh $'shopt -s inherit_errexit\n' $'shopt -s inherit_errexit\nfalse\n')
for run in "GITHUB_REF=refs/heads/main IS_MAIN=true" "GITHUB_EVENT_NAME=pull_request GITHUB_REF=refs/pull/7154/merge" "JOB=text-checks"; do
  # shellcheck disable=SC2086 # the assignments are words.
  SCRIPTS=$failing RUN=$step_run scope $run
  check "$run: the step exits non-zero, with no output" "$(is "$([ "$status" -ne 0 ] && echo failed)|$outputs" "failed|{}")"
done

echo "case: each negative control fails the case it guards"
QUIET=yes
copy=$(scripts_with "$work/graph-no-producers" ci-job-graph.jq \
  'wait_producers as $producers | _closure($job; $producers)' '_closure($job; {})')
check "a ci-job-graph.jq that ignores native waits starts tool-fallback without ci-images on the copy with no needs edge" \
  "$(is "$(SCRIPTS=$copy fallback tool-fallback "$no_needs")" false)"
copy=$(scripts_with "$work/graph-all-owners" ci-job-graph.jq \
  'then [$subjob] else $called.value end' 'then $called.value else $called.value end')
check "a graph attributing every named sub-job to every caller fails the shared-called-file case" \
  "$(is "$(SCRIPTS=$copy shared_request test "ci-images test typecheck ")" false)"
copy=$(scripts_with "$work/graph-no-whole" ci-job-graph.jq $'($condition | _event_test)\n          or (conjuncts' '(conjuncts')
check "a ci-job-graph.jq that reads no whole-condition event test accepts private-names" \
  "$(SCRIPTS=$copy request private-names && is "$(out refusal)" "")"
copy=$(scripts_with "$work/scope-classes" ci-scope.sh \
  'refused=$(graph -r --argjson members "$requested"' 'refused=$(graph -r --argjson classes "$(.github/scripts/ci-ok-classes.sh .github/workflows/ci.yaml)" --argjson members "$requested"' \
  '$graph | dispatch_reason($member)' '(if $classes.selected_by[$member] != null or any($classes.always_run[]; . == $member) then $graph | dispatch_reason($member) else "the classes of ci-ok leave it out" end)')
check "a selector that takes the requestable set from ci-ok's classes refuses exempt-report" \
  "$(is "$(SCRIPTS=$copy exempt_report_accepted)" false)"
copy=$(scripts_with "$work/scope-selected-by" ci-scope.sh \
  'writes=$(graph -r --argjson flags "$flags"' \
  'writes=$(graph -r --argjson selected "$(.github/scripts/ci-ok-classes.sh .github/workflows/ci.yaml)" --argjson flags "$flags"' \
  '([.workflow.jobs[] | .if | read_flags($flags)] | add // [] | unique) as $tested' \
  '([$selected.selected_by[].key] | unique) as $tested')
check "a selector that reads job flags from selected_by turns exempt_report on for a request of text-checks" \
  "$(is "$(SCRIPTS=$copy text_checks_in_fixture)" false)"
copy=$(scripts_with "$work/scope-no-gates" ci-scope.sh \
  '$own + $gates + ($flags - $tested) | unique | .[]' \
  '$own | unique | .[]')
check "a selector that leaves the step gates off fails the step-gate case" \
  "$(SCRIPTS=$copy request text-checks && is "$(out go_notices)|$(out dispatch_two_builds_go)" "|")"
check "and the accepted-request case" \
  "$(is "$(SCRIPTS=$copy request text-checks && accepted_shape "$ci" text-checks "text-checks ")" false)"
copy=$(scripts_with "$work/scope-one-page" ci-scope.sh '! pulls=$(gh_read gh api --paginate -X GET' '! pulls=$(gh_read gh api -X GET')
SCRIPTS=$copy scope "${on_pr[@]}" CI_SCOPE_GH_PULLS="$fixtures/pulls-page-two.json" JOB=text-checks
check "a selector that reads the list without --paginate fails the page-two case: the read is refused instead" \
  "$(holds "$(out refusal)" "the read of the open pull requests whose head is legion/INFRA-7684 failed")"
copy=$(scripts_with "$work/scope-no-commit-reads" ci-scope.sh $'else\n  # No open pull request has this ref as its head branch' \
  $'elif false; then\n  # No open pull request has this ref as its head branch')
SCRIPTS=$copy request text-checks "${at_head[@]}"
check "a selector without the commit's reads accepts a request with no values at #7207's head commit, failing the first row" \
  "$(is "$(out refusal)|$(out requested_jobs)" '|["text-checks"]')"
copy=$(scripts_with "$work/scope-commit-any-head" ci-scope.sh \
  'select(.state == "open" and .head.sha == $sha)' 'select(.state == "open")')
check "a selector whose commit read keeps an open pull request of another head refuses inside #7207's branch, failing that row" \
  "$(SCRIPTS=$copy request text-checks "${at_inside[@]}" && holds "$(out refusal)" "$(at_commit "$inside" "#7207" "$none_named")")"
copy=$(scripts_with "$work/scope-commit-closed" ci-scope.sh \
  'select(.state == "open" and .head.sha == $sha)' 'select(.head.sha == $sha)')
check "a selector whose commit read keeps a closed pull request refuses at its head commit, failing the closed row" \
  "$(SCRIPTS=$copy request text-checks "${at_closed[@]}" && holds "$(out refusal)" "$(at_commit "$pr_tip" "#7207" "$none_named")")"
copy=$(scripts_with "$work/scope-no-open-list" ci-scope.sh "if [ \"\$at_commit\" = '[]' ]; then" 'if false; then')
SCRIPTS=$copy request text-checks "${at_fork[@]}"
check "a selector without the read of the open list accepts at the fork's head commit, failing the fork row" \
  "$(is "$(out refusal)|$(out requested_jobs)" '|["text-checks"]')"
copy=$(scripts_with "$work/scope-commit-post" ci-scope.sh \
  'gh api --paginate -X GET "repos/$GITHUB_REPOSITORY/commits/' 'gh api --paginate "repos/$GITHUB_REPOSITORY/commits/')
SCRIPTS=$copy request text-checks
check "a selector whose commit read has no -X GET refuses a request of text-checks on a branch with no pull request" \
  "$(is "$(out refusal)" "the read of the open pull requests whose head is commit $head failed")"
check "  and fails the accepted rows of the commit's reads" \
  "$(is "$(SCRIPTS=$copy request text-checks "${at_inside[@]}" && accepted_shape "$ci" text-checks "text-checks ")|$(
    SCRIPTS=$copy request text-checks "${at_main[@]}" && accepted_shape "$ci" text-checks "text-checks ")" "false|false")"
copy=$(scripts_with "$work/scope-commit-one-page" ci-scope.sh \
  'gh api --paginate -X GET "repos/$GITHUB_REPOSITORY/commits/' 'gh api -X GET "repos/$GITHUB_REPOSITORY/commits/')
SCRIPTS=$copy request text-checks "${at_page_two[@]}"
check "a selector that reads the commit's pull requests without --paginate fails the page-two row: the read is refused instead" \
  "$(is "$(out refusal)" "the read of the open pull requests whose head is commit $pr_tip failed")"
QUIET=''

summary "the scope step's selector"
