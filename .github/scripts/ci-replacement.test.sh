#!/usr/bin/env bash
# Tests for the selector of the merge queue's replacement run (plan of INFRA-7844, D2 "The
# replacement selector"): the changes job's scope step (`.github/workflows/ci.yaml#changes`) runs
# .github/scripts/ci-scope.sh, which hands every workflow_dispatch that names replaces-run or
# attempt to .github/scripts/ci-replacement.sh before any other branch of the selector, a dispatch
# of main among them. The selector accepts only the dispatch github-actions[bot] makes on a
# refs/heads/gh-readonly-queue/ branch, naming a merge_group run of ci.yaml at that branch and
# commit whose merge-group-work record it reads, and a job whose work that run lost. Each refusal
# writes requested_jobs=[], a refusal naming its cause and no other output, prints a notice and
# exits 0. An accepted job=<J> writes requested_jobs (J and its consumers), each flag the if: of a
# member tests and each step gate whose recorded value is 'true', the recorded matched_filters,
# merge_group_base (the record's base_sha) and one more output, the record's event_base_sha
# (decision 9 of the plan names no name for it, so these cases name none).
#
# Each case runs the scope step's command, as its `run:` runs it, in a fixture root of its own:
# ci.yaml at .github/workflows/ci.yaml, the producers file, .github/scripts as a directory of links
# to this directory's files in which ci-ok-replace.sh is the stand-in classifier of
# testdata/ci-replacement (its header says what it answers), a .git whose detached HEAD file holds
# the checked-out commit, the event's payload at GITHUB_EVENT_PATH (every input of the dispatch
# under `.inputs`, as GitHub writes it) and the stand-in gh of testdata/ci-replacement first on
# PATH, which answers the replaced run, its jobs, its artifacts and the record's zip from the files
# the case names and hands every other call to testdata/ci-scope/gh. The step's `env:` names and the
# runner's variables are set and nothing else of this shell's environment.
#
# The fixtures are run 47251097814's (testdata/ci-replacement/README.md): a merge_group run of
# ci.yaml on gh-readonly-queue/main/pr-6861-6fe28d84..., whose jobs list `test / test`, which the
# stand-in classifier classes outside, and `lint / lint` and `changes`, which it classes success;
# run 46755306161's jobs list `dispatch-browser / shard (3)`, classed outside. Each record a case
# needs beside the hand-made one it builds in $work, from that one.
#
# What each case expects is the harness's own: the consumers of a job are a walk of `needs:` and the
# producers file read here with yq, the flags each job tests are read here off its `if:`, and the
# step gates are the flags a job reads outside its `if:`, read here too. The selector reads in the
# order D2 gives (the job, replaces-run and the inputs, the actors, the ref, replaces-run's shape,
# then the replaced run, its record, the job, and the jobs of the run and their class), and the
# first test that fails is the refusal, so each refusal case also holds that the selector read
# nothing a later test reads: no replaced run before the run's own tests, no record before the
# record's, no jobs list before the class, and no pull request at all.
#
# Each case names its negative control in a comment: a broken copy of the selector that drops the
# case's test. These cases cannot name the selector's text, which the plan's T3 writes after them,
# so each copy is the scope step's command run through a wrapper that gives the selector what the
# dropped test would have let through (the actor, the ref, the replaced run, the record, the class
# or the jobs read of the accepted dispatch), or that reads past the test as a selector without it
# reads; the work-of-a-name copy is ci-job-graph.jq with a definition of work_of appended, which a
# selector calling it from that library reads. A control's check holds that the case passes on the
# selector and fails on the copy, so it reads as a failure until the selector exists.
#
# Run from anywhere: .github/scripts/ci-replacement.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(cd "$script_dir/../.." && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

fixtures=$script_dir/testdata/ci-replacement
jobs_fixtures=$repo/tests/ci/ci-ok-replace
scope_fixtures=$script_dir/testdata/ci-scope
ci=$repo/.github/workflows/ci.yaml
producers=$repo/.github/wait-in-place-producers.yaml
bot='github-actions[bot]'
replaced=47251097814
queue_branch=$(jq -r .head_branch "$fixtures/run-$replaced.json")
head=$(jq -r .head_sha "$fixtures/run-$replaced.json")
record_base=$(jq -r .base_sha "$fixtures/zip-15805860071/merge-group-work.json")
# A commit whose name holds letters, the record's event base: its upper-case form is no commit name.
lettered_sha=$(jq -r .event_base_sha "$fixtures/zip-15805860071/merge-group-work.json")
# An event base other than the record's base_sha, so that a case reads which output carries which:
# INFRA-7843's head, a commit of main's history.
event_base=4c4b5987a486877e83a03d4c0b89911be30f8096

# all_true <value>...: true when every value is true; held <on the selector> <on the copy>: the
# case passes on the selector and fails on its control's copy.
all_true() {
  local value
  for value in "$@"; do
    [ "$value" = true ] || { echo false; return 0; }
  done
  echo true
}
held() { all_true "$1" "$([ "$2" = false ] && echo true || echo false)"; }
# holds <text> <fixed text>: the text holds that text, read as no pattern.
holds() { grep -qF -- "$2" <<<"$1" && echo true || echo false; }

# The scripts directories: links to every file of this directory but ci-ok-replace.sh, which is
# the stand-in classifier; scripts_with <name> <file> <text> gives the same directory with <file> a
# copy that ends with <text>.
links_dir() {
  local dir=$1 entry
  mkdir -p "$dir"
  for entry in "$script_dir"/*; do
    [ "${entry##*/}" = ci-ok-replace.sh ] || ln -s "$entry" "$dir/${entry##*/}"
  done
  ln -s "$fixtures/ci-ok-replace.sh" "$dir/ci-ok-replace.sh"
}
links_dir "$work/scripts"
scripts_with() {
  local dir=$work/scripts-$1
  links_dir "$dir"
  rm "$dir/$2"
  cp "$script_dir/$2" "$dir/$2"
  printf '\n%s\n' "$3" >> "$dir/$2"
  echo "$dir"
}

# record_dir <name> <jq update>: an artifacts list holding the one merge-group-work artifact of
# artifacts-one.json, beside a zip-15805860071 directory whose merge-group-work.json is the
# record_template with <jq update> made (`.`, the record as it is); echoes the list's path.
# raw_record_dir <name> <file> <text>: the same with the zip holding <file>, whose text is <text>.
record_template=$fixtures/zip-15805860071/merge-group-work.json
record_dir() {
  local dir=$work/records/$1
  mkdir -p "$dir/zip-15805860071"
  cp "$fixtures/artifacts-one.json" "$dir/artifacts.json"
  jq --arg event_base "$event_base" "$2" "$record_template" \
    > "$dir/zip-15805860071/merge-group-work.json"
  echo "$dir/artifacts.json"
}
raw_record_dir() {
  local dir=$work/records/$1
  mkdir -p "$dir/zip-15805860071"
  cp "$fixtures/artifacts-one.json" "$dir/artifacts.json"
  printf '%s\n' "$3" > "$dir/zip-15805860071/$2"
  echo "$dir/artifacts.json"
}
# Existing positive rows use the real writer's output from zip-15805860071/merge-group-work.json
# (produced by ci-replacement-record.test-helper.sh with base_source=changes-outputs).
accepted_record=$(record_dir accepted '.event_base_sha = $event_base')
record_of() { cat "${1%/artifacts.json}/zip-15805860071/merge-group-work.json"; }

# records <file>: the step outputs a GITHUB_OUTPUT file holds, as one JSON object, each record read
# as the runner reads it: `name=value`, or `name<<delimiter`, the value's lines, then the delimiter
# alone on a line; a later record of a name replaces an earlier one, as the runner's does. A line
# that is neither, or a record its delimiter never closes, is listed under the key "!unread".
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

# The scope step's command, as its `run:` runs it (a control points RUN at its copy), the scripts
# directory the fixture root links, and whether a failing case keeps quiet (a control's run, whose
# case is meant to fail).
RUN=.github/scripts/ci-scope.sh
SCRIPTS=$work/scripts
QUIET=''

# scope [NAME=value]...: runs RUN once, as the scope step runs it, in a fresh fixture root. Each
# NAME=value sets one variable of the step's environment over the defaults below, the accepted
# replacement of job=test: github-actions[bot] on run 47251097814's queue branch at its commit,
# naming that run, attempt 1, with run 47251097814's jobs and classes and the accepted record. The
# names REPLACES_RUN, ATTEMPT and MIGRATION_BASE set those inputs of the payload alone, as
# ci.yaml's scope step hands them to the script through no `env:` key; JOB, PULL_REQUEST,
# HEAD_SHA, ISSUE, CHECK and TWO_BUILDS_PREVIOUS set the input in the payload and in the
# environment both, as the step's `env:` does; CHECKOUT=<sha> sets the checked-out commit (default
# GITHUB_SHA). Sets status, said (stdout), err (stderr), outputs (records of $GITHUB_OUTPUT) and
# calls (the stand-in gh's log, one call a line).
scope() {
  local arg name root history='' choice_failure=''
  local -A env=(
    [GITHUB_EVENT_NAME]=workflow_dispatch [GITHUB_REF]="refs/heads/$queue_branch" [GITHUB_SHA]=$head
    [GITHUB_ACTOR]=$bot [GITHUB_TRIGGERING_ACTOR]=$bot
    [GITHUB_REPOSITORY]=cybermonklabs/legion [GITHUB_REPOSITORY_OWNER]=cybermonklabs
    [GITHUB_RUN_ID]=47600000200 [GITHUB_RUN_ATTEMPT]=1
    [JOB]=test [PULL_REQUEST]='' [HEAD_SHA]='' [ISSUE]='' [CHECK]='' [TWO_BUILDS_PREVIOUS]=''
    [IS_MAIN]=false [GH_TOKEN]=t [STEP_TIMEOUT_MINUTES]=5 [GH_RETRY_SECONDS]=0
    [CI_SCOPE_GH_PULLS]=$scope_fixtures/pulls-none.json
    [CI_RUNS_GH_REPLACED_RUN]=$fixtures/run-$replaced.json
    [CI_RUNS_GH_REPLACED_JOBS]=$jobs_fixtures/jobs-$replaced.json
    [CI_RUNS_GH_WORK_RECORD]=${component_record:-$accepted_record}
    [CI_REPLACEMENT_CLASSES]=$fixtures/classes-$replaced.json
  )
  local -A input=([REPLACES_RUN]=$replaced [ATTEMPT]=1 [MIGRATION_BASE]='')
  local checkout=''
  for arg in "$@"; do
    name=${arg%%=*}
    case $name in
      CHECKOUT) checkout=${arg#*=} ;;
      HISTORY) history=${arg#*=} ;;
      CHOICE_FAILURE) choice_failure=${arg#*=} ;;
      REPLACES_RUN | ATTEMPT | MIGRATION_BASE) input[$name]=${arg#*=} ;;
      *) env[$name]=${arg#*=} ;;
    esac
  done
  [ -n "${env[GITHUB_REF_NAME]:-}" ] || env[GITHUB_REF_NAME]=$(sed -E 's#^refs/(heads|tags)/##' <<<"${env[GITHUB_REF]}")
  root=$(mktemp -d "$work/root.XXXXXX")
  if [ -n "$history" ]; then
    git -c protocol.file.allow=always clone -q --shared --no-checkout "$history" "$root"
  fi
  mkdir -p "$root/.github/workflows" "$root/.git/objects" "$root/.git/refs" "$root/_bin" "$root/_temp" "$root/_tmp"
  # Real classifier rows read the called workflows too; keep the whole checked-out workflow
  # tree, rather than giving the classifier a router-only fixture.
  cp -R "${ci%/*}/." "$root/.github/workflows/"
  cp "$producers" "$root/.github/wait-in-place-producers.yaml"
  ln -s "$SCRIPTS" "$root/.github/scripts"
  ln -s "$fixtures/gh" "$root/_bin/gh"
  echo "${checkout:-${env[GITHUB_SHA]}}" > "$root/.git/HEAD"
  jq -n --arg ref "${env[GITHUB_REF]}" --arg job "${env[JOB]}" --arg pull "${env[PULL_REQUEST]}" \
    --arg sha "${env[HEAD_SHA]}" --arg issue "${env[ISSUE]}" --arg check "${env[CHECK]}" \
    --arg previous "${env[TWO_BUILDS_PREVIOUS]}" --arg replaces "${input[REPLACES_RUN]}" \
    --arg attempt "${input[ATTEMPT]}" --arg migration "${input[MIGRATION_BASE]}" \
    '{inputs: {"migration-base": $migration, job: $job, "pull-request": $pull, "head-sha": $sha, issue: $issue,
       check: $check, "two-builds-previous": $previous, "round-trips": "default", "replaces-run": $replaces,
       attempt: $attempt}, ref: $ref, repository: {full_name: "cybermonklabs/legion", default_branch: "main"}}' \
    > "$root/event.json"
  : > "$root/output"
  : > "$root/gh.log"
  env[GITHUB_EVENT_PATH]=$root/event.json
  env[GITHUB_OUTPUT]=$root/output
  env[RUNNER_TEMP]=$root/_temp
  env[CI_OK_WORKFLOW]=$root/.github/workflows/ci.yaml
  if [ -n "$choice_failure" ]; then
    : > "$root/not-a-directory"
    env[RUNNER_TEMP]=$root/not-a-directory
  fi
  env[CI_SCOPE_GH_LOG]=$root/gh.log
  local vars=(PATH="$root/_bin:$PATH" HOME="$root" TMPDIR="$root/_tmp")
  for name in "${!env[@]}"; do vars+=("$name=${env[$name]}"); done
  status=0
  (cd "$root" && env -i "${vars[@]}" timeout 120 bash -e -c "$RUN") > "$root/stdout" 2> "$root/stderr" || status=$?
  said=$(<"$root/stdout")
  err=$(<"$root/stderr")
  outputs=$(records "$root/output")
  calls=$(<"$root/gh.log")
  scope_root=$root
}

# out <name>: one output of the last run, empty when it wrote none.
out() { jq -r --arg name "$1" '.[$name] // empty' <<<"$outputs"; }
# written: the names of every output the last run wrote, sorted, a space after each.
written() { jq -r 'keys[]' <<<"$outputs" | sort | tr '\n' ' '; }
# explain: the last run, for a case that failed; nothing while QUIET is set.
explain() {
  [ -z "$QUIET" ] || return 0
  {
    echo "    exit $status; outputs $outputs"
    [ -z "$said" ] || tail -n 5 <<<"$said" | sed 's/^/    stdout: /'
    [ -z "$err" ] || tail -n 5 <<<"$err" | sed 's/^/    stderr: /'
  } >&2
}
# escaped <text>: the text as the message of a workflow command carries it, `%`, CR and LF escaped.
escaped() {
  local text=${1//%/%25}
  text=${text//$'\r'/%0D}
  printf '%s' "${text//$'\n'/%0A}"
}

# refusal_shape: the last run is a refusal: exit 0, requested_jobs=[] and a refusal and no other
# output, and a notice that ends with the reason, escaped as GitHub's workflow commands are.
refusal_shape() {
  local reason
  reason=$(escaped "$(out refusal)")
  if [ "$status" = 0 ] && [ "$(written)" = "refusal requested_jobs " ] && [ "$(out requested_jobs)" = '[]' ] &&
    [ -n "$(out refusal)" ] && grep -qF -- "refused: $reason" <<<"$(grep '^::notice ' <<<"$said" || true)"; then
    echo true
  else
    explain
    echo false
  fi
}
# names_all <text> <causes>: the text holds each line of <causes>, read as no pattern.
names_all() {
  local cause
  while IFS= read -r cause; do
    [ -z "$cause" ] || [ "$(holds "$1" "$cause")" = true ] || { echo false; return 0; }
  done <<<"$2"
  echo true
}
# The stages of what the selector reads, in its order: 1 the replaced run, 2 its record (the
# artifacts list and the zip), 3 its jobs. reads_within <stage>: the last run read nothing of a
# later stage, and no pull request (the request selector's reads, which a replacement never makes).
read_stage() {
  local line stage=0
  while IFS= read -r line; do
    case $line in
      *actions/runs/*/jobs*) stage=3 ;;
      *actions/runs/*/artifacts* | *actions/artifacts/*/zip*) [ "$stage" -ge 2 ] || stage=2 ;;
      *actions/runs/*) [ "$stage" -ge 1 ] || stage=1 ;;
    esac
  done <<<"$calls"
  echo "$stage"
}
reads_within() {
  if [ "$(read_stage)" -le "$1" ] && ! grep -Eq '/pulls|/commits/' <<<"$calls"; then
    echo true
  else
    [ -n "$QUIET" ] || sed 's/^/    gh: /' <<<"$calls" >&2
    echo false
  fi
}

# The controls: each a copy of the scope step's command that runs a snippet, then the real command
# (control <name> <snippet>), or the real command, then a snippet (after <name> <snippet>). In a
# snippet, `input <name> <value>` sets an input of the payload.
mkdir -p "$work/controls"
control_preamble='input() { local file; file=$(mktemp); jq --arg k "$1" --arg v "$2" ".inputs[\$k] = \$v" "$GITHUB_EVENT_PATH" > "$file"; export GITHUB_EVENT_PATH=$file; }'
control() {
  printf '#!/usr/bin/env bash\nset -e\n%s\n%s\nexec .github/scripts/ci-scope.sh\n' "$control_preamble" "$2" > "$work/controls/$1"
  chmod +x "$work/controls/$1"
}
after() {
  printf '#!/usr/bin/env bash\nstatus=0\n.github/scripts/ci-scope.sh || status=$?\n%s\nexit "$status"\n' "$2" > "$work/controls/$1"
  chmod +x "$work/controls/$1"
}
# classes_map <name> <JSON>: a map file of the stand-in classifier; classes_like <name> <jq update>:
# run 47251097814's map with <jq update> made. Each echoes the file's path.
classes_map() { printf '%s\n' "$2" > "$work/classes-$1.json" && echo "$work/classes-$1.json"; }
classes_like() { jq "$2" "$fixtures/classes-$replaced.json" > "$work/classes-$1.json" && echo "$work/classes-$1.json"; }
control any-actor "export GITHUB_ACTOR='$bot' GITHUB_TRIGGERING_ACTOR='$bot'"
control triggering-actor-unread 'export GITHUB_TRIGGERING_ACTOR="$GITHUB_ACTOR"'
control actor-unread 'export GITHUB_ACTOR="$GITHUB_TRIGGERING_ACTOR"'
control queue-ref "export GITHUB_REF='refs/heads/$queue_branch' GITHUB_REF_NAME='$queue_branch'"
control main-first 'input replaces-run ""; input attempt ""'
control any-run-id "input replaces-run $replaced"
control replaced-run "export CI_RUNS_GH_REPLACED_RUN='$fixtures/run-$replaced.json'"
control work-record "export CI_RUNS_GH_WORK_RECORD='$accepted_record'"
control inputs-unread 'export PULL_REQUEST= HEAD_SHA= ISSUE= CHECK= TWO_BUILDS_PREVIOUS=
for name in pull-request head-sha issue check two-builds-previous migration-base; do input "$name" ""; done'
control reads-run "gh api repos/cybermonklabs/legion/actions/runs/$replaced > /dev/null 2>&1 || true"
control reads-jobs "gh api --paginate 'repos/cybermonklabs/legion/actions/runs/$replaced/jobs?per_page=100' > /dev/null 2>&1 || true"
control lint-outside "export CI_REPLACEMENT_CLASSES='$(classes_like lint-outside '.["lint / lint"] = "outside"')'"
control classes-read "export CI_REPLACEMENT_CLASSES='$fixtures/classes-$replaced.json'"
control jobs-read 'unset CI_RUNS_GH_REPLACED_JOBS_FAIL'
control as-is ':'
after request-shape 'printf "matched_filters=all\n" >> "$GITHUB_OUTPUT"'
after no-group-base 'printf "merge_group_base<<EOF\n\nEOF\n" >> "$GITHUB_OUTPUT"'
after gates-true 'printf "go_notices=true\ndispatch_two_builds_go=true\n" >> "$GITHUB_OUTPUT"'

# against <control> <predicate> [NAME=value]...: the predicate over the case's run through the
# control's copy; then RUN is the scope step's command again.
against() {
  local control=$1 predicate=$2 result
  shift 2
  RUN=$work/controls/$control
  QUIET=yes
  scope "$@"
  result=$("$predicate")
  RUN=.github/scripts/ci-scope.sh
  QUIET=''
  echo "$result"
}

# refused_row <description> <stage> <control or -> <causes> [NAME=value]...: one refusal row: the
# run is a refusal (refusal_shape) whose reason holds each line of <causes>, and it read nothing
# past <stage>; then, where a control is named, the row fails through that control's copy.
row_causes='' row_stage=0
row_holds() { all_true "$(refusal_shape)" "$(names_all "$(out refusal)" "$row_causes")" "$(reads_within "$row_stage")"; }
refused_row() {
  local description=$1 control=$3 shape named within
  row_stage=$2 row_causes=$4
  shift 4
  scope "$@"
  shape=$(refusal_shape)
  named=$(names_all "$(out refusal)" "$row_causes")
  within=$(reads_within "$row_stage")
  check "$description: refused, exit 0, requested_jobs=[] and no other output, with a notice" "$shape"
  [ "$named" = true ] || echo "    the refusal reads: $(out refusal)" >&2
  check "$description: the refusal names its cause ($(tr '\n' ' ' <<<"$row_causes" | sed 's/ $//'))" "$named"
  check "$description: it reads nothing a later test reads" "$within"
  if [ "$control" != - ]; then
    check "$description: negative control, the copy $control, fails it" \
      "$(held "$(all_true "$shape" "$named" "$within")" "$(against "$control" row_holds "$@")")"
  fi
}

# The harness's own reading of ci.yaml and the producers file, with yq: the flags of changes (an
# output whose expression reads its own filter's verdict), the step gates (the flags a job reads by
# name outside its `if:`), and for a job its consumers and the flags the `if:` of it and of each
# consumer tests.
yq -o=json '.' "$ci" > "$work/ci.json"
yq -o=json '.' "$producers" > "$work/producers.json"
# facts <job>: one JSON object, {members: the job and its consumers, sorted; flags: the flags the
# `if:` of a member tests, sorted; gates: the step gates, sorted; all: every flag of changes}. A
# consumer is a job whose `needs:` names a member, or whose entry of the producers file does, until
# nothing is added; ci-ok, which needs every job, is none.
facts() {
  PYTHONPATH=$script_dir python3 - "$work/ci.json" "$work/producers.json" "$1" "$ci" <<'PY'
import json
import re
import sys

ci = json.load(open(sys.argv[1]))
producers = json.load(open(sys.argv[2])) or {}
job = sys.argv[3]
jobs = ci.get("jobs") or {}
# The flags are outputs of the changes job as ci.yaml reads it: the job of the file it calls.
from workflow_paths import router
changes_outputs = router(sys.argv[4]).outputs


def listed(value):
    return [] if value is None else [value] if isinstance(value, str) else list(value)


flags = [name for name, text in changes_outputs.items()
         if re.search(r"steps\.filter\.outputs\." + re.escape(name) + r"(?![A-Za-z0-9_-])", str(text))]


def named(text):
    return {m for m in re.findall(r"needs\.changes\.outputs\.([A-Za-z0-9_-]+)", text) if m in flags}


members = {job}
grown = True
while grown:
    grown = False
    for other, body in jobs.items():
        if other in members or other == "ci-ok":
            continue
        if set(listed((body or {}).get("needs"))) & members or set(listed(producers.get(other))) & members:
            members.add(other)
            grown = True
tested = set()
for member in members:
    tested |= named(str((jobs.get(member) or {}).get("if", "")))
gates = set()
for body in jobs.values():
    gates |= named(json.dumps({key: value for key, value in (body or {}).items() if key != "if"}))
print(json.dumps({"members": sorted(members), "flags": sorted(tested), "gates": sorted(gates), "all": flags}))
PY
}
all_flags=$(facts changes | jq -c '.all')
check "the harness reads the flags of changes off ci.yaml (it finds $(jq length <<<"$all_flags"))" \
  "$(is "$([ "$(jq length <<<"$all_flags")" -gt 40 ] && echo many)" many)"

# accepted_shape <job> <artifacts list>: the last run accepted a replacement of <job> over the
# record that list serves: exit 0; requested_jobs, read as a set, is the job and its consumers
# (facts); matched_filters is the recorded one; merge_group_base is the record's base_sha; the flags
# written are exactly those of the members' `if:` and the step gates whose recorded value is
# 'true', each written 'true'; and the one output beside these carries the record's event_base_sha.
# No refusal, and no pull request read.
accepted_shape() {
  local job=$1 record job_facts want_members got_members want_flags got_flags untrue rest result
  record=$(record_of "$2")
  job_facts=$(facts "$job")
  want_members=$(jq -c '.members' <<<"$job_facts")
  got_members=$(jq -c 'sort' <<<"$(out requested_jobs)" 2>/dev/null || echo unread)
  want_flags=$(jq -r --argjson record "$record" '(.flags + .gates | unique)[]
    | select($record.changes.outputs[.] == "true")' <<<"$job_facts" | tr '\n' ' ')
  got_flags=$(jq -r --argjson flags "$all_flags" 'keys[] | select(IN($flags[]))' <<<"$outputs" | tr '\n' ' ')
  untrue=$(jq -r --argjson flags "$all_flags" 'to_entries[] | select(.key | IN($flags[])) | select(.value != "true")
    | .key' <<<"$outputs" | tr '\n' ' ')
  rest=$(jq -r --argjson record "$record" --argjson flags "$all_flags" 'to_entries
    | map(select(.key | IN("requested_jobs", "matched_filters", "merge_group_base", $flags[]) | not))
    | if length == 1 and .[0].value == $record.event_base_sha then "one" else "\(map(.key))" end' <<<"$outputs")
  result=$(all_true "$(is "$status" 0)" "$(is "$got_members" "$want_members")" \
    "$(is "$(out matched_filters)" "$(jq -r '.changes.outputs.matched_filters' <<<"$record")")" \
    "$(is "$(out merge_group_base)" "$(jq -r '.base_sha' <<<"$record")")" \
    "$(is "$got_flags" "$want_flags")" "$(is "$untrue" "")" "$(is "$rest" one)" "$(reads_within 3)")
  if [ "$result" != true ] && [ -z "$QUIET" ]; then
    echo "    requested_jobs: want $want_members, got $got_members; flags: want $want_flags, got $got_flags; flags not true: $untrue; others: $rest" >&2
    explain
  fi
  echo "$result"
}

echo "case: the selector and the scripts it runs are present"
# Until T3 writes it, ci-replacement.sh is absent and every case below that needs it fails.
check "ci-replacement.sh is present" "$(is "$([ -f "$script_dir/ci-replacement.sh" ] && echo yes)" yes)"

echo "case: github-actions[bot] on gh-readonly-queue/main/pr-6861-... naming run 47251097814 with its record, job=test, test / test classed outside, is accepted"
# The acceptance row of the Trace. It writes test and its consumers, the flags their if: test and
# the step gates as the record gives them, the recorded matched_filters, the record's base_sha as
# merge_group_base and its event base beside it, and reads no pull request. Negative controls: the
# copy that writes matched_filters=all, as a request's selector does; and the copy that writes no
# merge_group_base.
accepted_test() { accepted_shape test "$accepted_record"; }
scope
accepted=$(accepted_test)
check "accepted, writing test and its consumers, their recorded flags and the record's two bases" "$accepted"
check "it prints no refusal" "$(is "$(grep -c 'refused' <<<"$said" || true)" 0)"
check "negative control: the copy that writes matched_filters=all fails it" \
  "$(held "$accepted" "$(against request-shape accepted_test)")"
check "negative control: the copy that writes no merge_group_base fails it" \
  "$(held "$accepted" "$(against no-group-base accepted_test)")"

echo "case: a recorded value that is not 'true' writes no flag"
# The record of a group whose changes selected test and nothing else (every other flag 'false',
# go_notices among the step gates): the step gates and every flag but test are not written.
# Negative control: the copy that writes the step gates true whatever the record says, as a
# request's selector writes them.
only_test=$(record_dir only-test '.event_base_sha = $event_base
  | .changes.outputs |= with_entries(if .value == "true" and .key != "test" then .value = "false" else . end)')
only_test_shape() { accepted_shape test "$only_test"; }
scope CI_RUNS_GH_WORK_RECORD="$only_test"
only=$(only_test_shape)
check "accepted, with test the one flag written" "$only"
check "  test is written true" "$(is "$(out test)" true)"
check "  go_notices, recorded false, is not written" "$(is "$(out go_notices)" "")"
check "negative control: the copy that writes the step gates true fails it" \
  "$(held "$only" "$(against gates-true only_test_shape CI_RUNS_GH_WORK_RECORD="$only_test")")"


# Refusal and synthetic component rows below use a separate synthetic input template, distinct from
# the real writer-produced manifests tested in ci-replacement-writer-cases.sh.
synthetic_outputs=$(jq -n --argjson flags "$all_flags" \
  'reduce $flags[] as $flag ({matched_filters: "test"}; .[$flag] = "true")')
component_record=$(raw_record_dir synthetic-selector-component merge-group-work.json \
  "$(jq -n --arg head "$head" --arg base "$record_base" --arg event "$event_base" \
    --argjson outputs "$synthetic_outputs" \
    '{head_sha: $head, base_sha: $base, event_base_sha: $event, base_source: "changes-outputs",
      changes: {result: "success", outputs: $outputs}}')")
record_template=${component_record%/artifacts.json}/zip-15805860071/merge-group-work.json
control work-record "export CI_RUNS_GH_WORK_RECORD='$component_record'"
echo "case: refused for any other actor"
# Negative controls (the Trace's): the copy that drops the test of both actors, and the copies that
# read GITHUB_ACTOR alone and GITHUB_TRIGGERING_ACTOR alone.
refused_row "actor legion-implementer[bot]" 0 any-actor 'legion-implementer[bot]' \
  'GITHUB_ACTOR=legion-implementer[bot]' 'GITHUB_TRIGGERING_ACTOR=legion-implementer[bot]'
refused_row "a person's re-run (GITHUB_TRIGGERING_ACTOR a person, GITHUB_ACTOR the bot)" 0 triggering-actor-unread \
  JasonGross GITHUB_TRIGGERING_ACTOR=JasonGross
refused_row "a bot's re-run of a person's dispatch (GITHUB_TRIGGERING_ACTOR the bot, GITHUB_ACTOR a person)" 0 actor-unread \
  JasonGross GITHUB_ACTOR=JasonGross

echo "case: refused on any ref but a refs/heads/gh-readonly-queue/ branch"
# Negative control (the Trace's): the copy that drops the ref's tests, run on the queue's branch.
refused_row "ref refs/heads/feature" 0 queue-ref refs/heads/feature GITHUB_REF=refs/heads/feature
refused_row "ref refs/heads/gh-readonly-queue-x" 0 queue-ref refs/heads/gh-readonly-queue-x \
  GITHUB_REF=refs/heads/gh-readonly-queue-x
refused_row "a tag, refs/tags/$queue_branch" 0 queue-ref "refs/tags/$queue_branch" GITHUB_REF="refs/tags/$queue_branch"
# A dispatch of main naming replaces-run is handed to the replacement selector before the branch
# that selects every job on main. Negative control: the copy whose main branch comes first, run as
# the same dispatch without replaces-run and attempt, which selects every job.
refused_row "a dispatch of refs/heads/main naming replaces-run" 0 main-first refs/heads/main \
  GITHUB_REF=refs/heads/main IS_MAIN=true

echo "case: refused when replaces-run is not a positive integer, or empty beside attempt"
# The shape is tested before any read. Negative control (the Trace's): the copy that drops the
# test of replaces-run, run as the selector that reads replaces-run as run 47251097814.
refused_row "replaces-run abc" 0 any-run-id $'replaces-run\nabc' REPLACES_RUN=abc
refused_row "replaces-run 0" 0 any-run-id replaces-run REPLACES_RUN=0
# Handed to the replacement selector by attempt alone, then refused for the missing replaces-run.
refused_row "replaces-run empty with attempt 1" 0 any-run-id replaces-run REPLACES_RUN=

echo "case: refused when the replaced run is not a merge_group run of ci.yaml at this branch and commit"
# Each run is run 47251097814's with one field changed (testdata/ci-replacement/README.md). Negative
# control (the Trace's): the copy that drops the run's test, run as the selector that reads run
# 47251097814 as it is.
refused_row "a run of another workflow" 1 replaced-run .github/workflows/ci-results.yaml \
  CI_RUNS_GH_REPLACED_RUN="$fixtures/run-$replaced-path.json"
refused_row "a pull_request run" 1 replaced-run pull_request CI_RUNS_GH_REPLACED_RUN="$fixtures/run-$replaced-event.json"
refused_row "a run of another queue branch" 1 replaced-run gh-readonly-queue/main/pr-6862- \
  CI_RUNS_GH_REPLACED_RUN="$fixtures/run-$replaced-branch.json"
refused_row "a run at another commit" 1 replaced-run "$(jq -r .head_sha "$fixtures/run-$replaced-sha.json")" \
  CI_RUNS_GH_REPLACED_RUN="$fixtures/run-$replaced-sha.json"
# A run GitHub answers 404 for: the stand-in answers only run 47251097814. Negative control: the
# copy that reads replaces-run as run 47251097814.
refused_row "a run GitHub answers 404 for" 1 any-run-id 47251097815 REPLACES_RUN=47251097815

echo "case: refused unless the run lists exactly one unexpired merge-group-work, whose zip holds the record"
# Negative control (the Trace's): the copy that drops the record's tests, run as the selector that
# reads the accepted record.
refused_row "no merge-group-work artifact" 2 work-record merge-group-work \
  CI_RUNS_GH_WORK_RECORD="$fixtures/artifacts-$replaced.json"
refused_row "an expired merge-group-work artifact" 2 work-record $'merge-group-work\nexpired' \
  CI_RUNS_GH_WORK_RECORD="$fixtures/artifacts-expired.json"
refused_row "two merge-group-work artifacts" 2 work-record merge-group-work \
  CI_RUNS_GH_WORK_RECORD="$fixtures/artifacts-two.json"
refused_row "a zip without merge-group-work.json" 2 work-record merge-group-work.json \
  CI_RUNS_GH_WORK_RECORD="$(raw_record_dir no-file other.json '{}')"
refused_row "a record that is no JSON" 2 work-record merge-group-work.json \
  CI_RUNS_GH_WORK_RECORD="$(raw_record_dir no-json merge-group-work.json 'not json {')"
other_head=0123456789abcdef0123456789abcdef01234567
refused_row "a record whose head_sha is another commit" 2 work-record "$other_head" \
  CI_RUNS_GH_WORK_RECORD="$(record_dir other-head ".head_sha = \"$other_head\"")"
refused_row "a record whose base_sha is not 40 lower-case hexadecimal characters" 2 work-record \
  $'base_sha\n'"${lettered_sha^^}" CI_RUNS_GH_WORK_RECORD="$(record_dir upper-base ".base_sha = \"${lettered_sha^^}\"")"

echo "case: refused when a request's inputs, two-builds-previous or migration-base stand beside replaces-run"
# A migration-base would override the recorded base. Negative control (the Trace's): the copy
# that drops the test of the inputs, run as the selector that reads each of them empty.
refused_row "pull-request beside replaces-run" 0 inputs-unread pull-request PULL_REQUEST=7154
refused_row "head-sha beside replaces-run" 0 inputs-unread head-sha HEAD_SHA="$head"
refused_row "issue beside replaces-run" 0 inputs-unread issue ISSUE=INFRA-7844
refused_row "check beside replaces-run" 0 inputs-unread check CHECK=c-replacement
refused_row "two-builds-previous beside replaces-run" 0 inputs-unread two-builds-previous \
  TWO_BUILDS_PREVIOUS=legion-envoy-v1.2.2
refused_row "migration-base beside replaces-run" 0 inputs-unread migration-base MIGRATION_BASE="$record_base"

echo "case: refused when job is empty, ci-ok, or no job of ci.yaml"
# The job is named first; the job's id is tested after the record, before the jobs read. Negative
# controls (the Trace's, a copy that drops the test): for the empty job, the copy that goes on to
# read the replaced run; for ci-ok and no-such-job, the copy that goes on to read the run's jobs.
refused_row "job empty" 0 reads-run job JOB=
refused_row "job=ci-ok" 2 reads-jobs ci-ok JOB=ci-ok
refused_row "job=no-such-job" 2 reads-jobs no-such-job JOB=no-such-job

echo "case: the job names work the replaced run lost"
# test / test is classed outside (the acceptance case above); lint / lint and changes success.
# Lint's false outside answer defeats its guard. For changes, the recorded successful router
# must still be refused even if a stand-in incorrectly calls it outside.
refused_row "job=lint, lint / lint classed success" 3 lint-outside lint JOB=lint
refused_row "job=changes, changes classed success" 3 - changes JOB=changes
scope JOB=changes CI_REPLACEMENT_CLASSES="$(classes_like changes-outside '.changes = "outside"')"
check "an outside stand-in answer cannot turn recorded successful changes into a lost router" \
  "$(all_true "$(refusal_shape)" "$(holds "$(out refusal)" 'ended success')")"
# A job other than changes needs the recorded changes to have succeeded. Negative control: the
# copy that reads no recorded result, run over the accepted record.
refused_row "job=test when the recorded changes result is cancelled" 3 work-record cancelled \
  CI_RUNS_GH_WORK_RECORD="$(record_dir changes-cancelled '.base_source = "changes-base" | .changes = {result: "cancelled"}')"
# A classifier that exits 1 (its map holds no class for test / test) is a refusal, never a pass.
# Negative control: the copy that reads a classifier's failure as outside, run with the map that
# classes test / test outside.
refused_row "a classifier that exits 1" 3 classes-read 'test / test' \
  CI_REPLACEMENT_CLASSES="$(classes_map none '{}')"
# Negative control: the copy that reads a refused jobs read as read, run with the read answered.
refused_row "a jobs read GitHub refuses at every attempt" 3 jobs-read jobs CI_RUNS_GH_REPLACED_JOBS_FAIL=1

echo "case: job=changes reads the router by its API leaf, changes / changes, and never by its sibling changes / ci-filters"
# Run 47251097814's jobs as GitHub names them once the router's steps live in ci-job-ci-filters.yaml:
# its changes job is `changes / changes`, beside the skipped `changes / ci-filters` of that call
# (workflow_paths.py's router reading names the two names the router may hold, `changes` and
# `changes / changes`). The leaf lost to a cancel from outside makes job=changes accepted over the
# recorded bases; the flat-name rows above keep the historical `changes`.
jq 'map(if .name == "changes" then .name = "changes / changes" else . end)
  + [{id: 146000000001, run_id: 47251097814, name: "changes / ci-filters", status: "completed", conclusion: "skipped", steps: []}]' \
  "$jobs_fixtures/jobs-47251097814.json" > "$work/jobs-leaf.json"
leaf=(CI_RUNS_GH_REPLACED_JOBS="$work/jobs-leaf.json")
# The record is the after-reader capture row's: INFRA-7845's real base step and capture input, then
# the real writer (ci-replacement-record.test-helper.sh --capture-rows, which runs
# ci-ok-replace-capture-cases.sh unchanged). The writer-to-selector cases below read the other rows.
# Stated mutation of that row's jobs alone: changes carries its API leaf name, beside a skipped
# changes / ci-filters; the record is unchanged.
capture_rows=$work/capture-rows
"$script_dir/ci-replacement-record.test-helper.sh" --capture-rows="$capture_rows"
leaf_dir=$capture_rows/after-reader
jq 'map(if .name == "changes" then .name = "changes / changes" else . end)
  + [{id: 146000000001, run_id: 47251097814, name: "changes / ci-filters", status: "completed", conclusion: "skipped", steps: []}]' \
  "$leaf_dir/jobs.json" > "$work/capture-leaf-jobs.json"
{
  read -r leaf_head
  read -r leaf_ref
  read -r leaf_event
} < "$leaf_dir/identity"
SCRIPTS=$script_dir scope JOB=changes GITHUB_REPOSITORY=o/r GITHUB_SHA="$leaf_head" GITHUB_REF="$leaf_ref" \
  CI_RUNS_GH_REPLACED_RUN="$leaf_dir/run.json" CI_RUNS_GH_REPLACED_JOBS="$work/capture-leaf-jobs.json" \
  CI_RUNS_GH_WORK_RECORD="$leaf_dir/artifacts.json" CI_RUNS_GH_FALLBACK="$leaf_dir/gh-stand-in" WK_GH="$leaf_dir/gh"
leaf_accepted=$(all_true "$(is "$status" 0)" "$(is "$(out refusal)" "")" "$(is "$(out requested_jobs)" "")" \
  "$(is "$(out merge_group_base)" "$(jq -r .base_sha "$leaf_dir/zip-15805860071/merge-group-work.json")")" \
  "$(is "$(out merge_group_event_base)" "$leaf_event")")
check "changes / changes classed outside accepts job=changes, writing the recorded bases alone" "$leaf_accepted"
# Negative control: the same jobs with the router leaf classed success and its skipped sibling
# classed outside. A reader that took every `changes / ` leaf for the router would accept; this
# selector refuses, since no job the router's names name was lost.
scope "${leaf[@]}" JOB=changes \
  CI_REPLACEMENT_CLASSES="$(classes_like leaf-sibling 'del(.changes) + {"changes / changes": "success", "changes / ci-filters": "outside"}')"
check "changes / ci-filters classed outside is no lost router: refused, naming no lost work" \
  "$(all_true "$(refusal_shape)" "$(names_all "$(out refusal)" changes)")"

echo "case: a job inside a called workflow is replaced by its caller's id"
# Run 46755306161's jobs and classes: dispatch-browser / shard (3) classed outside makes the work
# dispatch-browser, whose consumers start with it. The run object and the record are run
# 47251097814's, which the selector reads for the run's tests alone. Negative control: a
# ci-job-graph.jq copy whose work_of reads a name as the job id it is, so the shard names no job of
# ci.yaml.
browser=(CI_RUNS_GH_REPLACED_JOBS="$jobs_fixtures/jobs-46755306161.json" CI_REPLACEMENT_CLASSES="$fixtures/classes-46755306161.json")
browser_shape() { accepted_shape dispatch-browser "$accepted_record"; }
scope "${browser[@]}" JOB=dispatch-browser CI_RUNS_GH_WORK_RECORD="$accepted_record"
browser_accepted=$(browser_shape)
check "dispatch-browser / shard (3) classed outside accepts job=dispatch-browser" "$browser_accepted"
exact_name=$(scripts_with exact-name ci-job-graph.jq 'def work_of($name): $name;')
check "negative control: the work_of copy that reads a name as it is fails it" \
  "$(held "$browser_accepted" "$(SCRIPTS=$exact_name against as-is browser_shape "${browser[@]}" JOB=dispatch-browser CI_RUNS_GH_WORK_RECORD="$accepted_record")")"
refused_row "job=shard, which is no job of ci.yaml" 2 reads-jobs shard "${browser[@]}" JOB=shard

# Component evidence only: these cases never establish producer/capture/recovery acceptance.
# shellcheck source=.github/scripts/ci-replacement-component-cases.sh
source "$script_dir/ci-replacement-component-cases.sh"

# Real producer/capture/writer records are kept distinct from the synthetic component section.
# shellcheck source=.github/scripts/ci-replacement-writer-cases.sh
source "$script_dir/ci-replacement-writer-cases.sh"

summary "the replacement selector accepts the queue's replacement run alone and runs exactly the work its record gives"
