#!/usr/bin/env bash
# Tests for `.github/scripts/ci-request.sh`, the admission step of ci.yaml's changes job (plan of
# INFRA-7843, "Fixed contracts", "Admission and modes", and its task `#admission`). It runs after
# the checkout and before the base step, and decides what a workflow_dispatch asks for: the mode
# table and the identity rules of the plan.
#
# The interface these cases fix, which `#admission` builds to:
#   Run:          from the checkout's root, as the step's `run:` runs it: .github/scripts/ci-request.sh
#   Environment:  through the step's `env:`, never interpolated into its `run:`:
#                   JOB, PULL_REQUEST, HEAD_SHA, ISSUE, CHECK and TWO_BUILDS_PREVIOUS, the inputs
#                   job, pull-request, head-sha, issue, check and two-builds-previous;
#                   REPLACES_RUN, ATTEMPT and RECONCILE (`true` or `false`), the replacement inputs,
#                   and MIGRATION_BASE, which it hands on with the rest of its environment;
#                   FORMAL_MODELS_DEEP (`true` or `false`), the deep input formal-models-deep;
#                   GH_TOKEN and STEP_TIMEOUT_MINUTES, for gh-read.sh;
#                 and the runner's GITHUB_EVENT_NAME, GITHUB_REF, GITHUB_SHA, GITHUB_REPOSITORY,
#                 GITHUB_REPOSITORY_OWNER and GITHUB_OUTPUT (GITHUB_ACTOR, GITHUB_TRIGGERING_ACTOR and
#                 RUNNER_TEMP reach the replacement selector through it).
#   Reads:        .github/ci/configurations.json under its working directory, whose source jobs are
#                 the parts of the pattern sets' `from` before `/`; the checked-out commit
#                 (`git rev-parse HEAD`); and GitHub through gh-read.sh's gh_read: each list as
#                 `gh api --paginate -X GET <route>` with `per_page=100`, the branch's open pull
#                 requests with the branch as `-f head=<owner>:<branch>`.
#   Outputs:      $GITHUB_OUTPUT, every record in the delimiter form (`name<<delimiter`):
#                   dispatch_mode   on every workflow_dispatch it decides: all, request, release,
#                                   deep or refused;
#                   requested_job   the source job in mode request or an off-main deep request;
#                   refusal         the reason, in mode refused alone.
#                 On any other event it writes nothing and reads nothing from GitHub.
#   Precedence:   replacement intent (REPLACES_RUN or ATTEMPT not empty, or RECONCILE=true) is
#                 handed, with the same environment, to .github/scripts/ci-replacement.sh beside it,
#                 whose outputs and exit status are the step's: ci-request.sh writes nothing itself
#                 and reads nothing from GitHub then. Then deep mode, exactly refs/heads/main (all),
#                 the release comparison (TWO_BUILDS_PREVIOUS and no JOB, off main), a source
#                 request, and refusal.
#   Exit status:  0 in every mode, a refusal among them. A fault of the script (a configuration
#                 file it cannot read, an output it cannot write) exits non-zero and is no refusal.
#   Annotations:  an accepted request prints a workflow command naming the job and the four
#                 values, and a refusal one holding its reason, each with %, CR and LF escaped as
#                 GitHub's workflow commands read them.
#
# Each case runs the step's command once in a fixture root of its own: the configuration file at
# .github/ci/configurations.json (the repository's, or a copy the case names), .github/scripts as a
# directory of links to this directory's files, in which ci-replacement.sh is a stand-in that logs
# the hand-off and writes dispatch_mode=replacement, a .git whose detached HEAD file holds the
# checked-out commit, and testdata/ci-request/gh first on PATH (its README, section "Stand-in gh",
# says what it answers; DERIVED.md says which files here are derived), with the step's `env:` names
# and the runner's variables set and nothing else of this shell's environment. The harness reads
# $GITHUB_OUTPUT's records itself, as the runner does.
#
# The script does not exist when these cases are written, so each case is one check, and each
# fails by its own line until the script exists. A case's control is a broken copy of the step,
# under $work/controls: the step's command run through a wrapper that gives the script what the
# test the case guards would refuse (the event, the ref, the reads, the values), or through a gh
# on PATH that changes the script's calls as a script that made them otherwise would, or that
# changes what the script printed. These copies name no text of the script, which does not exist
# yet. A case passes only when it holds on the script and fails on its control's copy.
#
# Run from anywhere: .github/scripts/ci-request.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(cd "$script_dir/../.." && pwd)
fixtures=$script_dir/testdata/ci-request
configurations=$repo/.github/ci/configurations.json

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

present=''
if [ -f "$script_dir/ci-request.sh" ]; then
  present=yes
else
  echo "ci-request.sh is absent beside this harness, so every case below fails, one line each"
fi

# The run's commit and the open pull request #7154 whose head it is (pulls-one.json, pull-one.json),
# and another commit (#7153's head).
head=c5688d89eabe6b1b133a0c78401f01656784650c
other=0951aead1a29e342d0fdade721ceaf64cdd9a35c
# The commits of the captures of a commit's pull requests (README): the head of the open pull
# request #7207, a commit of its branch that is not its head, main's tip then, and the head of the
# fork's open pull request #2653.
pr_tip=d7afa79aa389ee8d3b777275ec956f802ad385a3
inside=338c6da3cadc340c3ab6192ec6734f674d7b9efe
main_tip=d679cfeb6efb6d31582c7a8b5ec4502cc63be8fd
fork_tip=7837abb79bf34b4bad9ef886b8fe742e32dbc562
release=legion-envoy-v1.2.2

# The scripts directory each fixture root links: every file of this directory but
# ci-replacement.sh, and the replacement selector's stand-in, which logs the inputs it was handed
# to CI_REQUEST_SELECTOR_LOG, writes dispatch_mode=replacement and exits
# CI_REQUEST_SELECTOR_STATUS (0 by default).
mkdir -p "$work/scripts"
for entry in "$script_dir"/*; do
  [ "${entry##*/}" = ci-replacement.sh ] || ln -s "$entry" "$work/scripts/${entry##*/}"
done
cat > "$work/scripts/ci-replacement.sh" <<'SH'
#!/usr/bin/env bash
printf 'replaces-run=%s attempt=%s reconcile=%s job=%s\n' "${REPLACES_RUN:-}" "${ATTEMPT:-}" \
  "${RECONCILE:-}" "${JOB:-}" >> "$CI_REQUEST_SELECTOR_LOG"
printf 'dispatch_mode<<STAND_IN_SELECTOR\nreplacement\nSTAND_IN_SELECTOR\n' >> "$GITHUB_OUTPUT"
exit "${CI_REQUEST_SELECTOR_STATUS:-0}"
SH
chmod +x "$work/scripts/ci-replacement.sh"

# A copy without text-checks' pattern sets, derived from the repository's configuration.
without_text_checks=$work/configurations-without-text-checks.json
jq '.configurations |= map(.pattern_sets |= map(select(.from | startswith("text-checks/") | not)))' \
  "$configurations" > "$without_text_checks"
# A configuration file that is no JSON.
not_json=$work/configurations-not-json.json
printf '{\n' > "$not_json"

# The step's command, as its `run:` runs it, and whether a run explains itself when its case fails
# (QUIET is set while a control's copy runs, which is meant to fail).
RUN=.github/scripts/ci-request.sh
QUIET=''

# run_step [NAME=value]...: runs RUN once, as the step runs it, in a fresh fixture root. Each
# NAME=value sets one variable of the step's environment over the defaults below, a dispatch of
# refs/heads/feature/requests, which no open pull request has as its head, at $head, with no input;
# CHECKOUT=<sha> sets the checked-out commit (default GITHUB_SHA), CONFIGURATIONS=<file> the
# configuration file (default the repository's) and CI_REQUEST_OUTPUT=directory makes
# $GITHUB_OUTPUT a directory, which no record can be written to. Sets status, said (stdout), err
# (stderr), outputs and forms (the records of $GITHUB_OUTPUT), calls (the stand-in gh's log, a call
# a line), handoffs (the stand-in selector's log) and root.
run_step() {
  local arg name checkout='' config=$configurations output_dir=''
  local -A env=(
    [GITHUB_EVENT_NAME]=workflow_dispatch [GITHUB_REF]=refs/heads/feature/requests [GITHUB_SHA]=$head
    [GITHUB_REPOSITORY]=cybermonklabs/legion [GITHUB_REPOSITORY_OWNER]=cybermonklabs
    [GITHUB_ACTOR]='legion-implementer[bot]' [GITHUB_TRIGGERING_ACTOR]='legion-implementer[bot]'
    [JOB]='' [PULL_REQUEST]='' [HEAD_SHA]='' [ISSUE]='' [CHECK]='' [TWO_BUILDS_PREVIOUS]=''
    [REPLACES_RUN]='' [ATTEMPT]='' [RECONCILE]=false [FORMAL_MODELS_DEEP]=false
    [GH_TOKEN]=stand-in-token [STEP_TIMEOUT_MINUTES]=5 [GH_RETRY_SECONDS]=0
    [CI_SCOPE_GH_PULLS]=$fixtures/pulls-none.json
  )
  for arg in "$@"; do
    name=${arg%%=*}
    case $name in
      CHECKOUT) checkout=${arg#*=} ;;
      CONFIGURATIONS) config=${arg#*=} ;;
      CI_REQUEST_OUTPUT) output_dir=${arg#*=} ;;
      *) env[$name]=${arg#*=} ;;
    esac
  done
  root=$(mktemp -d "$work/root.XXXXXX")
  mkdir -p "$root/.github/ci" "$root/.git/objects" "$root/.git/refs" "$root/_bin" "$root/_temp" "$root/_tmp"
  [ ! -e "$config" ] || cp "$config" "$root/.github/ci/configurations.json"
  ln -s "$work/scripts" "$root/.github/scripts"
  ln -s "$fixtures/gh" "$root/_bin/gh"
  echo "${checkout:-${env[GITHUB_SHA]}}" > "$root/.git/HEAD"
  : > "$root/gh.log"
  : > "$root/selector.log"
  if [ -n "$output_dir" ]; then
    mkdir "$root/output"
  else
    : > "$root/output"
  fi
  env[GITHUB_OUTPUT]=$root/output
  env[RUNNER_TEMP]=$root/_temp
  env[CI_SCOPE_GH_LOG]=$root/gh.log
  env[CI_REQUEST_SELECTOR_LOG]=$root/selector.log
  local vars=(PATH="$root/_bin:$PATH" HOME="$root" TMPDIR="$root/_tmp")
  for name in "${!env[@]}"; do vars+=("$name=${env[$name]}"); done
  status=0
  (cd "$root" && env -i "${vars[@]}" timeout 120 bash -e -c "$RUN") > "$root/stdout" 2> "$root/stderr" || status=$?
  said=$(<"$root/stdout")
  err=$(<"$root/stderr")
  local read
  read=$(records "$root/output")
  outputs=$(jq -c .outputs <<<"$read")
  forms=$(jq -c .forms <<<"$read")
  calls=$(<"$root/gh.log")
  handoffs=$(<"$root/selector.log")
}

# records <file>: the step outputs a GITHUB_OUTPUT file holds, read as the runner reads them:
# `name=value`, or `name<<delimiter`, the value's lines, then the delimiter alone on a line; a later
# record of a name replaces an earlier one. One JSON object: outputs (name to value), forms (name to
# `delimiter` or `line`), and the lines no record reads under outputs' key "!unread", which no case
# expects. A file that is no regular file has no records.
records() {
  python3 - "$1" <<'PY'
import json
import os
import sys

outputs, forms = {}, {}
if os.path.isfile(sys.argv[1]):
    lines = open(sys.argv[1], encoding="utf-8", newline="").read().split("\n")
    if lines and lines[-1] == "":
        lines.pop()
    at = 0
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
            outputs[name], forms[name] = "\n".join(value), "delimiter"
        elif equals != -1:
            outputs[line[:equals]], forms[line[:equals]] = line[equals + 1:], "line"
        else:
            outputs.setdefault("!unread", []).append(line)
print(json.dumps({"outputs": outputs, "forms": forms}, sort_keys=True))
PY
}

# out <name>: one output of the last run, empty when it wrote none.
out() { jq -r --arg name "$1" '.[$name] // empty' <<<"$outputs"; }
# holds <text> <fixed text>: the text holds that text, read as no pattern.
holds() { grep -qF -- "$2" <<<"$1" && echo true || echo false; }
# all_true <value>...: true when every value is true.
all_true() {
  local value
  for value in "$@"; do
    [ "$value" = true ] || { echo false; return 0; }
  done
  echo true
}
# explain: the last run, for a case that failed; nothing while QUIET is set or the script is absent.
explain() {
  [ -z "$QUIET" ] && [ -n "$present" ] || return 0
  {
    echo "    exit $status; outputs $outputs; forms $forms"
    [ -z "$said" ] || tail -n 6 <<<"$said" | sed 's/^/    stdout: /'
    [ -z "$err" ] || tail -n 6 <<<"$err" | sed 's/^/    stderr: /'
    [ -z "$calls" ] || sed 's/^/    gh: /' <<<"$calls"
  } >&2
}
# verdict <value>...: true when every value is true; else false, explaining the run.
verdict() {
  if [ "$(all_true "$@")" = true ]; then
    echo true
  else
    explain
    echo false
  fi
}

# annotated <text>: true when a workflow command the last run printed on stdout (`::notice::`,
# `::warning::` or `::error::`, with or without properties) carries <text> in its message once that
# message is read as GitHub reads it: %0A as LF, %0D as CR and %25 as %.
annotated() {
  python3 - "$root/stdout" "$1" <<'PY'
import re
import sys

text = sys.argv[2]
found = False
for line in open(sys.argv[1], encoding="utf-8", errors="replace", newline="").read().split("\n"):
    match = re.match(r"::(notice|warning|error)( [^:]*)?::(.*)", line, re.S)
    if match:
        message = re.sub("%(25|0D|0A)", lambda m: {"25": "%", "0D": "\r", "0A": "\n"}[m.group(1)], match.group(3))
        found = found or text in message
print("true" if found else "false")
PY
}
# delimited: every record of the last run's $GITHUB_OUTPUT is in the delimiter form.
delimited() { jq -e 'all(.[]; . == "delimiter")' <<<"$forms" > /dev/null && echo true || echo false; }
# written: the names of every output the last run wrote, sorted, a space after each.
written() { jq -r 'keys[]' <<<"$outputs" | sort | tr '\n' ' '; }
# no_handoff: the last run handed nothing to the replacement selector.
no_handoff() { is "$handoffs" ""; }

# The shapes of a run, each true or false (with the run explained when false):
# refused_for <cause>...: a refusal: exit 0, the outputs dispatch_mode=refused and a refusal that
# holds each <cause> (fixed text), and no other, all in the delimiter form, an annotation that
# carries the reason, and no hand-off.
refused_for() {
  local results=() cause reason
  reason=$(out refusal)
  results+=("$(is "$status" 0)" "$(is "$(written)" "dispatch_mode refusal ")" "$(is "$(out dispatch_mode)" refused)")
  results+=("$([ -n "$reason" ] && echo true || echo false)" "$(delimited)" "$(no_handoff)")
  for cause in "$@"; do results+=("$(holds "$reason" "$cause")"); done
  [ -z "$reason" ] || results+=("$(annotated "$reason")")
  verdict "${results[@]}"
}
# accepted <job>: a request of <job>: exit 0, the outputs dispatch_mode=request and
# requested_job=<job> and no other, in the delimiter form, an annotation that names the job, and
# no hand-off.
accepted() {
  verdict "$(is "$status" 0)" "$(is "$(written)" "dispatch_mode requested_job ")" "$(is "$(out dispatch_mode)" request)" \
    "$(is "$(out requested_job)" "$1")" "$(delimited)" "$(no_handoff)" "$(annotated "$1")"
}
# mode_alone <mode>: exit 0, dispatch_mode=<mode> the one output, in the delimiter form, no hand-off.
mode_alone() {
  verdict "$(is "$status" 0)" "$(is "$(written)" "dispatch_mode ")" "$(is "$(out dispatch_mode)" "$1")" \
    "$(delimited)" "$(no_handoff)"
}
# deep_mode: exit 0, the outputs dispatch_mode=deep and requested_job=formal-models and no other.
deep_mode() {
  verdict "$(is "$status" 0)" "$(is "$(written)" "dispatch_mode requested_job ")" "$(is "$(out dispatch_mode)" deep)" \
    "$(is "$(out requested_job)" formal-models)" "$(delimited)" "$(no_handoff)"
}
# quiet: exit 0, no output, no GitHub read and no hand-off.
quiet() {
  verdict "$(is "$status" 0)" "$(is "$outputs" '{}')" "$(is "$calls" "")" "$(no_handoff)" \
    "$([ -n "$present" ] && echo true || echo false)"
}
# handed [<status>]: the dispatch was handed to the replacement selector: one hand-off, the step's
# exit the selector's (0 unless given), its outputs the selector's alone, and no GitHub read.
handed() {
  verdict "$(is "$status" "${1:-0}")" "$([ -n "$handoffs" ] && [ "$(wc -l <<<"$handoffs")" -eq 1 ] && echo true || echo false)" \
    "$(is "$outputs" '{"dispatch_mode":"replacement"}')" "$(is "$calls" "")" \
    "$([ -n "$present" ] && echo true || echo false)"
}
# faulted: the script ran and failed (an exit status that is neither 0 nor the shell's 126 or 127
# for a command it could not run), with no refusal and no dispatch_mode.
faulted() {
  verdict "$([ -n "$present" ] && [ "$status" -ne 0 ] && [ "$status" -ne 126 ] && [ "$status" -ne 127 ] &&
    echo true || echo false)" "$(is "$(out refusal)" "")" "$(is "$(out dispatch_mode)" "")"
}
# list_read <route ERE> [<head>|-]: a call of the last run reads that list with --paginate, as an
# explicit GET, 100 a page; with <head>, one that passes `-f head=<head>` whole, and with `-` one
# that names no head at all (the open list).
list_read() {
  local line found=false
  while IFS= read -r line; do
    grep -Eq -- "(^| )$1( |\?|$)" <<<"$line" || continue
    grep -Eq -- '(^| )--paginate( |$)' <<<"$line" || continue
    grep -Eq -- '(^| )(-X GET|--method GET|--method=GET)( |$)' <<<"$line" || continue
    grep -Eq -- 'per_page=100( |&|$)' <<<"$line" || continue
    case ${2:-} in
      '') ;;
      -) ! grep -q -- 'head=' <<<"$line" || continue ;;
      *) grep -qF -- " -f head=$2 " <<<"$line " || continue ;;
    esac
    found=true
  done <<<"$calls"
  echo "$found"
}

# The controls: control <name> <snippet> writes a copy of the step's command that runs the snippet
# and then the script (an exported variable reaches it); after <name> <snippet> one that runs the
# script and then the snippet, with the script's stdout in $said_file; shim <name> <program> a
# copy that runs the script with a gh first on PATH that runs <program> (a bash program, with the
# call's arguments as "$@" and the stand-in gh as $stand_in) in place of the stand-in gh.
mkdir -p "$work/controls" "$work/shims"
control() {
  printf '#!/usr/bin/env bash\nset -e\n%s\nexec .github/scripts/ci-request.sh\n' "$2" > "$work/controls/$1"
  chmod +x "$work/controls/$1"
}
after() {
  printf '#!/usr/bin/env bash\nsaid_file=$(mktemp)\nstatus=0\n.github/scripts/ci-request.sh > "$said_file" || status=$?\n%s\nexit "$status"\n' \
    "$2" > "$work/controls/$1"
  chmod +x "$work/controls/$1"
}
shim() {
  mkdir -p "$work/shims/$1"
  printf '#!/usr/bin/env bash\nstand_in=%q\n%s\n' "$fixtures/gh" "$2" > "$work/shims/$1/gh"
  chmod +x "$work/shims/$1/gh"
  printf '#!/usr/bin/env bash\nexport PATH=%q:"$PATH"\nexec .github/scripts/ci-request.sh\n' "$work/shims/$1" > "$work/controls/$1"
  chmod +x "$work/controls/$1"
}
# against <control> <predicate> [<predicate argument>]... -- [NAME=value]...: the predicate over
# the run of the control's copy.
against() {
  local name=$1 predicate=() result
  shift
  while [ "$1" != -- ]; do predicate+=("$1"); shift; done
  shift
  RUN=$work/controls/$name QUIET=yes run_step "$@"
  result=$(QUIET=yes "${predicate[@]}")
  echo "$result"
}
# row <description> <control or -> <predicate> [<predicate argument>]... -- [NAME=value]...: one
# case, one check: the predicate holds over the script's run, and, where a control is named, fails
# over the run of that control's copy.
row() {
  local description=$1 control=$2 predicate=() result
  shift 2
  while [ "$1" != -- ]; do predicate+=("$1"); shift; done
  shift
  run_step "$@"
  result=$("${predicate[@]}")
  if [ "$result" = true ] && [ "$control" != - ]; then
    if [ "$(against "$control" "${predicate[@]}" -- "$@")" != false ]; then
      echo "    negative control $control: the case holds over its copy too" >&2
      result=false
    fi
  fi
  check "$description" "$result"
}

# The controls the cases name.
control as-dispatch 'export GITHUB_EVENT_NAME=workflow_dispatch'
control main-by-name 'case ${GITHUB_REF,,} in refs/heads/main* | refs/tags/main) export GITHUB_REF=refs/heads/main ;; esac'
control not-main 'export GITHUB_REF=refs/heads/Main'
control job-named 'export JOB=text-checks'
control job-as-source 'jq --arg job "$JOB" ".configurations[0].pattern_sets += [{from: (\$job + \"/x\"), patterns: [\"//x/...\"]}]" .github/ci/configurations.json > .github/ci/c.json
mv .github/ci/c.json .github/ci/configurations.json'
control job-unknown 'jq --arg job "$JOB" ".configurations |= map(.pattern_sets |= map(select(.from | startswith(\$job + \"/\") | not)))" .github/ci/configurations.json > .github/ci/c.json
mv .github/ci/c.json .github/ci/configurations.json'
control release-unread 'export TWO_BUILDS_PREVIOUS='
control values-right "export PULL_REQUEST=7154 HEAD_SHA=$head ISSUE=INFRA-7843 CHECK=c-test-at-head"
control sha-agrees 'export GITHUB_SHA=$HEAD_SHA
echo "$HEAD_SHA" > .git/HEAD'
control checkout-agrees 'echo "$GITHUB_SHA" > .git/HEAD'
control pull-read-answered "unset CI_SCOPE_GH_PULL_FAIL
export CI_SCOPE_GH_PULL=$fixtures/pull-one.json"
control pull-read-closed "export CI_SCOPE_GH_PULL=$fixtures/pull-closed.json"
control branch-is-pr-head "export CI_SCOPE_GH_PULLS=$fixtures/pulls-one.json"
control ref-is-pr-branch "export GITHUB_REF=refs/heads/legion/INFRA-7684 CI_SCOPE_GH_PULLS=$fixtures/pulls-one.json"
# The branch read as the head branch of #7207, the pull request of the commit's capture, so an
# alias branch's request reads as one on that pull request's own branch.
control alias-is-head-branch "pull=\$(mktemp)
jq --arg ref \"\${GITHUB_REF#refs/heads/}\" '.[0] | .head.ref = \$ref' $fixtures/commit-pulls-head.json > \"\$pull\"
pulls=\$(mktemp)
jq -s . \"\$pull\" > \"\$pulls\"
export CI_SCOPE_GH_PULL=\$pull CI_SCOPE_GH_PULLS=\$pulls"
control pr-reads-empty "export CI_SCOPE_GH_PULLS=$fixtures/pulls-none.json CI_SCOPE_GH_COMMIT_PULLS= CI_SCOPE_GH_OPEN_PULLS=
unset CI_SCOPE_GH_PULLS_FAIL CI_SCOPE_GH_COMMIT_PULLS_FAIL CI_SCOPE_GH_OPEN_PULLS_FAIL CI_SCOPE_GH_EXPECT_HEAD"
# A failed read answered as an empty list, as a script that took a failure for no pull request
# would read it.
control reads-empty "[ -z \"\${CI_SCOPE_GH_PULLS_FAIL:-}\" ] || export CI_SCOPE_GH_PULLS=$fixtures/pulls-none.json
[ -z \"\${CI_SCOPE_GH_COMMIT_PULLS_FAIL:-}\" ] || export CI_SCOPE_GH_COMMIT_PULLS=
[ -z \"\${CI_SCOPE_GH_OPEN_PULLS_FAIL:-}\" ] || export CI_SCOPE_GH_OPEN_PULLS=
unset CI_SCOPE_GH_PULLS_FAIL CI_SCOPE_GH_COMMIT_PULLS_FAIL CI_SCOPE_GH_OPEN_PULLS_FAIL"
control no-replacement-first 'export REPLACES_RUN= ATTEMPT= RECONCILE=false'
control replaces-named 'export REPLACES_RUN=47251097814'
control deep-off 'export FORMAL_MODELS_DEEP=false'
control deep-on 'export FORMAL_MODELS_DEEP=true'
control deep-as-main 'export GITHUB_REF=refs/heads/main'
control check-dropped 'export CHECK=x'
control check-cut 'export CHECK=${CHECK:0:100}'
# The check id interpolated into a command, as a step that wrote an input into its `run:` runs it.
control interpolated 'bash -c "true $CHECK" > /dev/null 2>&1 || true'
# The script's stdout as a copy that escapes nothing would print it: each %0A, %0D and %25 read back.
after unescaped 'python3 -c "import re, sys; sys.stdout.write(re.sub(\"%(25|0D|0A)\", lambda m: {\"25\": \"%\", \"0D\": \"\\r\", \"0A\": \"\\n\"}[m.group(1)], open(sys.argv[1], encoding=\"utf-8\", newline=\"\").read()))" "$said_file"'
# A fault of the script read as a refusal.
after fault-as-refusal 'cat "$said_file"
if [ "$status" -ne 0 ]; then
  [ ! -f "$GITHUB_OUTPUT" ] || printf "dispatch_mode<<E\nrefused\nE\nrefusal<<E\nthe step failed\nE\n" >> "$GITHUB_OUTPUT"
  echo "::notice::refused: the step failed"
  status=0
fi'
# The calls a script would make without -X GET, or reading one page, or with the branch in the
# query string as GitHub reads one, or without the open list, each through the stand-in gh.
shim drop-get 'args=()
skip=""
for arg in "$@"; do
  if [ -n "$skip" ]; then skip=""; [ "$arg" = GET ] && continue; args+=(-X "$arg"); continue; fi
  case $arg in -X | --method) skip=yes ;; --method=GET) ;; *) args+=("$arg") ;; esac
done
exec "$stand_in" "${args[@]}"'
shim first-page-only 'args=()
filter=""
while [ $# -gt 0 ]; do
  case $1 in
    -q | --jq) filter=$2; shift 2 ;;
    --jq=*) filter=${1#--jq=}; shift ;;
    *) args+=("$1"); shift ;;
  esac
done
status=0
answer=$("$stand_in" "${args[@]}") || status=$?
[ "$status" -eq 0 ] || { printf "%s\n" "$answer"; exit "$status"; }
if jq -e "type == \"array\" and length > 100" <<<"$answer" > /dev/null 2>&1; then
  answer=$(jq ".[:100]" <<<"$answer")
fi
if [ -n "$filter" ]; then jq -r "$filter" <<<"$answer"; else printf "%s\n" "$answer"; fi'
shim branch-as-query 'args=()
for arg in "$@"; do
  case $arg in
    head=*) args+=("head=$(python3 -c "import sys, urllib.parse; v = sys.argv[1].split(\"#\", 1)[0].split(\"&\", 1)[0]; print(urllib.parse.unquote_plus(v), end=\"\")" "${arg#head=}")") ;;
    *) args+=("$arg") ;;
  esac
done
exec "$stand_in" "${args[@]}"'
shim no-open-list 'for arg in "$@"; do case $arg in head=*) exec "$stand_in" "$@" ;; esac; done
unset CI_SCOPE_GH_OPEN_PULLS CI_SCOPE_GH_OPEN_PULLS_FAIL
exec "$stand_in" "$@"'

# The open pull request #7154 of cybermonklabs/legion, whose head branch is legion/INFRA-7684 and
# whose head is $head, and the four values that name it right.
on_pr=(GITHUB_REF=refs/heads/legion/INFRA-7684 CI_SCOPE_GH_PULLS="$fixtures/pulls-one.json"
  CI_SCOPE_GH_PULL="$fixtures/pull-one.json")
four=(PULL_REQUEST=7154 "HEAD_SHA=$head" ISSUE=INFRA-7843 CHECK=c-test-at-head)
# A run at each commit of the commit captures, on the default branch, which no open pull request
# has as its head, with the stand-in's answers for the commit's pull requests and the open list.
at_head=(GITHUB_SHA=$pr_tip CI_SCOPE_GH_COMMIT_PULLS="$fixtures/commit-pulls-head.json")
four_at_head=(PULL_REQUEST=7207 "HEAD_SHA=$pr_tip" ISSUE=INFRA-7843 CHECK=c-test-at-head)
at_inside=(GITHUB_SHA=$inside CI_SCOPE_GH_COMMIT_PULLS="$fixtures/commit-pulls-inside.json"
  CI_SCOPE_GH_OPEN_PULLS="$fixtures/pulls-open-none-at-head.json")
at_main=(GITHUB_SHA=$main_tip CI_SCOPE_GH_COMMIT_PULLS="$fixtures/commit-pulls-main.json"
  CI_SCOPE_GH_OPEN_PULLS="$fixtures/pulls-open-none-at-head.json")
at_main_open=(GITHUB_SHA=$main_tip CI_SCOPE_GH_COMMIT_PULLS="$fixtures/commit-pulls-main.json"
  CI_SCOPE_GH_OPEN_PULLS="$fixtures/pulls-open-main-head.json")
at_fork=(GITHUB_SHA=$fork_tip CI_SCOPE_GH_COMMIT_PULLS="$fixtures/commit-pulls-fork-head.json"
  CI_SCOPE_GH_OPEN_PULLS="$fixtures/pulls-open-fork-head.json")
at_closed=(GITHUB_SHA=$pr_tip CI_SCOPE_GH_COMMIT_PULLS="$fixtures/commit-pulls-closed-head.json")
at_page_two=(GITHUB_SHA=$pr_tip CI_SCOPE_GH_COMMIT_PULLS="$fixtures/commit-pulls-page-two.json")
# The open pull request of the branch fix+docs&x#y%z, whose name holds +, &, # and %, which reach
# GitHub whole only through -f head=... (pulls-one-symbols.json, pull-one-symbols.json).
symbols=(GITHUB_REF='refs/heads/fix+docs&x#y%z' CI_SCOPE_GH_EXPECT_HEAD='cybermonklabs:fix+docs&x#y%z'
  CI_SCOPE_GH_PULLS="$fixtures/pulls-one-symbols.json" CI_SCOPE_GH_PULL="$fixtures/pull-one-symbols.json")
deep=(FORMAL_MODELS_DEEP=true)

echo "case: the stand-in gh answers a list only to an explicit, paginated GET, as the controls of the read cases need"
stand_in() { "$fixtures/gh" "$@" > /dev/null 2>&1 && echo 0 || echo $?; }
check "a list read with --paginate -X GET is answered, and one without --paginate or without -X GET is refused" \
  "$(is "$(stand_in api --paginate -X GET repos/cybermonklabs/legion/pulls -f state=open -f per_page=100)|$(
    stand_in api -X GET repos/cybermonklabs/legion/pulls -f state=open -f per_page=100)|$(
    stand_in api --paginate repos/cybermonklabs/legion/pulls -f state=open -f per_page=100)" "0|2|2")"

echo "case: a pull request, a merge group, a schedule and an approval's call: no output, and no read"
for event in pull_request merge_group schedule pull_request_review; do
  row "$event: exit 0, writes nothing, reads nothing [control: the event read as a dispatch]" as-dispatch quiet -- \
    GITHUB_EVENT_NAME=$event GITHUB_REF=refs/pull/7154/merge JOB=text-checks TWO_BUILDS_PREVIOUS=$release
done

echo "case: a dispatch of exactly refs/heads/main is mode all, with no read"
row "main, no input: dispatch_mode=all alone [control: the ref read as Main]" not-main mode_alone all -- \
  GITHUB_REF=refs/heads/main
main_unused() { all_true "$(mode_alone all)" "$(is "$calls" "")" "$(annotated text-checks)"; }
row "main with job=text-checks and the four values: all, no read, and an annotation names the unused job [control: the ref read as Main]" \
  not-main main_unused -- GITHUB_REF=refs/heads/main JOB=text-checks "${four[@]}"
row "main with two-builds-previous: all, since exact main comes before the release comparison [control: the ref read as Main]" \
  not-main mode_alone all -- GITHUB_REF=refs/heads/main TWO_BUILDS_PREVIOUS=$release

echo "case: Main, MAIN, tag main and other refs are never main"
for ref in refs/heads/Main refs/heads/MAIN refs/tags/main refs/heads/main/x refs/heads/mainline; do
  row "$ref with no job: refused for the missing job, not mode all [control: a copy that reads $ref as main]" \
    main-by-name refused_for job -- GITHUB_REF=$ref
done

echo "case: the release comparison, two-builds-previous and no job off main"
release_read() {
  all_true "$(mode_alone release)" "$(list_read 'repos/cybermonklabs/legion/pulls' cybermonklabs:feature/requests)" \
    "$(list_read "repos/cybermonklabs/legion/commits/$head/pulls")" "$(list_read 'repos/cybermonklabs/legion/pulls' -)"
}
row "on a branch no open pull request has as its head, at a commit that heads none: mode release, after the branch's, the commit's and the open list's reads [control: a copy that reads no two-builds-previous]" \
  release-unread release_read -- TWO_BUILDS_PREVIOUS=$release
tag_release() { all_true "$(mode_alone release)" "$(list_read "repos/cybermonklabs/legion/commits/$head/pulls")"; }
row "on a tag at a commit that heads no open pull request: mode release, after the commit's read [control: a copy that reads no two-builds-previous]" \
  release-unread tag_release -- GITHUB_REF=refs/tags/legion-envoy-v1.2.3 TWO_BUILDS_PREVIOUS=$release
row "beside job: refused [control: a copy that reads no two-builds-previous]" release-unread \
  refused_for two-builds-previous -- JOB=text-checks TWO_BUILDS_PREVIOUS=$release GITHUB_REF=refs/tags/legion-envoy-v1.2.3
row "on #7154's head branch, the four values named: refused [control: the head reads answered empty]" pr-reads-empty \
  refused_for 7154 -- "${on_pr[@]}" "${four[@]}" TWO_BUILDS_PREVIOUS=$release
row "on another branch at #7207's head commit, the four values named: refused [control: the head reads answered empty]" \
  pr-reads-empty refused_for 7207 -- "${at_head[@]}" "${four_at_head[@]}" TWO_BUILDS_PREVIOUS=$release
row "on a tag at the head commit of the fork's #2653, which the open list alone holds: refused [control: the head reads answered empty]" \
  pr-reads-empty refused_for 2653 -- GITHUB_REF=refs/tags/legion-envoy-v1.2.3 "${at_fork[@]}" TWO_BUILDS_PREVIOUS=$release
row "when the branch's read fails: refused, not a release [control: the failed read answered empty]" reads-empty \
  refused_for feature/requests -- TWO_BUILDS_PREVIOUS=$release CI_SCOPE_GH_PULLS_FAIL=1

echo "case: a dispatch off main names one configured source job"
row "no job: refused [control: job=text-checks]" job-named refused_for job --
row "job=no-such-job: refused, naming it [control: a configuration file with a no-such-job pattern set]" job-as-source \
  refused_for no-such-job -- JOB=no-such-job
row "job=Text-Checks, which differs from text-checks in case: refused [control: a configuration file with a Text-Checks pattern set]" \
  job-as-source refused_for Text-Checks -- JOB=Text-Checks
# ci.yaml's own jobs, which no pattern set names: top-level `pr-title`, `private-names` and
# `changelog-fragments` among them (plan `#admission`).
for job in pr-title private-names changelog-fragments shard browser browser-report priority-conflicts ci-ok changes cancel-started; do
  row "job=$job, a job of ci.yaml and no source job: refused [control: a configuration file with a $job pattern set]" \
    job-as-source refused_for "$job" -- JOB=$job
done
row "job=text-checks on a copy of the configuration file without text-checks' pattern sets: refused, since sources are read from the file [control: a copy of the file with its pattern set]" \
  job-as-source refused_for text-checks -- JOB=text-checks CONFIGURATIONS="$without_text_checks"
row "job=formal-models from the repository's configuration: accepted [control: the copy without its pattern sets]" \
  job-unknown accepted formal-models -- JOB=formal-models

echo "case: every source job of .github/ci/configurations.json is accepted on a branch with no pull request"
sources=$(jq -r '[.configurations[].pattern_sets[].from | split("/")[0]] | unique[]' "$configurations")
for source in $sources; do
  row "job=$source: accepted, requested_job=$source [control: the file without $source's pattern sets]" job-unknown \
    accepted "$source" -- JOB="$source"
done

echo "case: a request value of the wrong shape is refused, on #7154's head branch with the other values right"
for value in abc 0 -3 1.5 '7 ' 07; do
  row "pull-request='$value': refused, naming pull-request [control: the four values right]" values-right \
    refused_for pull-request -- "${on_pr[@]}" JOB=text-checks "${four[@]}" PULL_REQUEST="$value"
done
for value in "${head^^}" "${head:1}" "${head}0" "$(printf 'g%.0s' {1..40})"; do
  row "head-sha='$value': refused, naming head-sha [control: the four values right]" values-right \
    refused_for head-sha -- "${on_pr[@]}" JOB=text-checks "${four[@]}" HEAD_SHA="$value"
done
for value in A-1 infra-7843 ABCDEFGHIJK-1 INFRA-7843x 'INFRA-7843 ' '-7843' 'INFRA-'; do
  row "issue='$value': refused, naming issue [control: the four values right]" values-right \
    refused_for issue -- "${on_pr[@]}" JOB=text-checks "${four[@]}" ISSUE="$value"
done
for value in AB-1 ABCDEFGHIJ-7843 A1B2-07; do
  row "issue='$value', a Dispatch issue key: accepted [control: the pull request read closed]" pull-read-closed \
    accepted text-checks -- "${on_pr[@]}" JOB=text-checks "${four[@]}" ISSUE="$value"
done

echo "case: head-sha is compared with GITHUB_SHA, the checkout and the named pull request's head"
row "head-sha other than GITHUB_SHA: refused [control: GITHUB_SHA and the checkout at head-sha]" sha-agrees \
  refused_for "$other" -- JOB=text-checks HEAD_SHA=$other
row "a checkout other than GITHUB_SHA: refused [control: the checkout at GITHUB_SHA]" checkout-agrees \
  refused_for "$other" -- JOB=text-checks HEAD_SHA=$head CHECKOUT=$other
row "head-sha and the checkout at another commit than GITHUB_SHA, no pull request named: refused, naming head-sha and the run's commit [control: GITHUB_SHA and the checkout at head-sha]" \
  sha-agrees refused_for "$other" "$head" -- JOB=text-checks HEAD_SHA=$other CHECKOUT=$other
row "the named pull request's head moved on: refused [control: the pull request read at this head]" pull-read-answered \
  refused_for "$other" -- "${on_pr[@]}" JOB=text-checks "${four[@]}" CI_SCOPE_GH_PULL="$fixtures/pull-one-moved.json"

echo "case: on an open pull request's own head branch, a request names all four values and that pull request at its current head"
row "#7154's branch, all four values right: accepted [control: the pull request read closed]" pull-read-closed \
  accepted text-checks -- "${on_pr[@]}" JOB=text-checks "${four[@]}"
row "#7154's branch, which #7154 and #7153 share, all four right: accepted [control: the pull request read closed]" \
  pull-read-closed accepted text-checks -- "${on_pr[@]}" JOB=text-checks "${four[@]}" CI_SCOPE_GH_PULLS="$fixtures/pulls-two.json"
row "#7154's branch, the list's page not holding #7154: the direct read decides, accepted [control: the pull request read closed]" \
  pull-read-closed accepted text-checks -- "${on_pr[@]}" JOB=text-checks "${four[@]}" CI_SCOPE_GH_PULLS="$fixtures/pulls-page-one.json"
for value in PULL_REQUEST HEAD_SHA ISSUE CHECK; do
  input=${value,,}
  input=${input//_/-}
  row "#7154's branch, $input missing: refused, naming #7154 and $input [control: the four values right]" values-right \
    refused_for 7154 "$input" -- "${on_pr[@]}" JOB=text-checks "${four[@]}" "$value="
done
row "#7154's branch, none of the four: refused, naming #7154 and each [control: the four values right]" values-right \
  refused_for 7154 pull-request head-sha issue check -- "${on_pr[@]}" JOB=text-checks
row "#7154's branch naming the closed #7151: refused [control: the pull request read as #7154's]" pull-read-answered \
  refused_for 7151 -- "${on_pr[@]}" JOB=text-checks "${four[@]}" PULL_REQUEST=7151 CI_SCOPE_GH_PULL="$fixtures/pull-closed.json"
row "#7154 read closed: refused [control: the pull request read open]" pull-read-answered \
  refused_for 7154 -- "${on_pr[@]}" JOB=text-checks "${four[@]}" CI_SCOPE_GH_PULL="$fixtures/pull-one-closed.json"
row "#7154 read on another branch: refused [control: the pull request read on this branch]" pull-read-answered \
  refused_for 7154 -- "${on_pr[@]}" JOB=text-checks "${four[@]}" CI_SCOPE_GH_PULL="$fixtures/pull-one-other-branch.json"
row "#7154 read as a fork's: refused [control: the pull request read as this repository's]" pull-read-answered \
  refused_for 7154 -- "${on_pr[@]}" JOB=text-checks "${four[@]}" CI_SCOPE_GH_PULL="$fixtures/pull-one-fork.json"
row "a fork's pull request of the same branch name is no pull request of this branch: a request with no values is accepted [control: the branch read as #7154's]" \
  branch-is-pr-head accepted text-checks -- "${on_pr[@]}" JOB=text-checks CI_SCOPE_GH_PULLS="$fixtures/pulls-fork.json"
row "a fork's pull request of the same branch name, the request naming pull-request: refused [control: the branch read as #7154's]" \
  branch-is-pr-head refused_for 7154 -- "${on_pr[@]}" JOB=text-checks "${four[@]}" CI_SCOPE_GH_PULLS="$fixtures/pulls-fork.json"
row "a branch with no open pull request, naming pull-request: refused [control: the ref read as #7154's branch]" \
  ref-is-pr-branch refused_for 7154 -- JOB=text-checks "${four[@]}" CI_SCOPE_GH_PULL="$fixtures/pull-one.json"
row "a tag naming pull-request: refused [control: the ref read as #7154's branch]" ref-is-pr-branch \
  refused_for 7154 -- GITHUB_REF=refs/tags/legion-envoy-v1.2.3 JOB=text-checks "${four[@]}" CI_SCOPE_GH_PULL="$fixtures/pull-one.json"

echo "case: every page of the branch's open pull requests is read"
row "#7154 on page two, behind a full page of a same-owner fork's pull requests of the same branch name, no values named: refused [control: a copy that reads the first page alone]" \
  first-page-only refused_for 7154 pull-request -- "${on_pr[@]}" JOB=text-checks CI_SCOPE_GH_PULLS="$fixtures/pulls-page-two.json"

echo "case: the branch reaches GitHub whole, +, &, # and % kept, as -f head=..."
symbols_read() {
  all_true "$(refused_for 7154 issue)" "$(list_read 'repos/cybermonklabs/legion/pulls' 'cybermonklabs:fix+docs&x#y%z')"
}
row "fix+docs&x#y%z, a request missing its issue: refused for the issue, the branch's read made whole [control: a copy that puts the branch in the query string]" \
  branch-as-query symbols_read -- "${symbols[@]}" JOB=text-checks "${four[@]}" ISSUE=
row "fix+docs&x#y%z, all four right: accepted [control: a copy that puts the branch in the query string]" \
  branch-as-query accepted text-checks -- "${symbols[@]}" JOB=text-checks "${four[@]}"

echo "case: off an open pull request's head branch, a commit that heads an open pull request needs the four values"
row "another branch at #7207's head commit, none of the four: refused, naming #7207 [control: the head reads answered empty]" \
  pr-reads-empty refused_for 7207 -- JOB=text-checks "${at_head[@]}"
row "a tag at #7207's head commit, none of the four: refused, naming #7207 [control: the head reads answered empty]" \
  pr-reads-empty refused_for 7207 -- JOB=text-checks GITHUB_REF=refs/tags/legion-envoy-v1.2.3 "${at_head[@]}"
row "#7207's head commit, pull-request missing: refused, naming #7207 and pull-request [control: the head reads answered empty]" \
  pr-reads-empty refused_for 7207 pull-request -- JOB=text-checks "${at_head[@]}" "${four_at_head[@]}" PULL_REQUEST=
row "an alias branch at #7207's head commit naming #7207 with all four values: refused [control: the branch read as #7207's own head branch]" \
  alias-is-head-branch refused_for 7207 -- JOB=text-checks "${at_head[@]}" "${four_at_head[@]}"
row "#7207 on page two of the commit's pull requests, behind a full page of another head's: refused, naming #7207 [control: a copy that reads the first page alone]" \
  first-page-only refused_for 7207 -- JOB=text-checks "${at_page_two[@]}"
row "a commit of #7207's branch that is not its head, the open list holding no pull request at it: accepted [control: the branch read as #7154's]" \
  branch-is-pr-head accepted text-checks -- JOB=text-checks "${at_inside[@]}"
row "main's tip, whose pull requests name only the merged #7098: accepted [control: the branch read as #7154's]" \
  branch-is-pr-head accepted text-checks -- JOB=text-checks "${at_main[@]}"
row "a commit whose one pull request has it as its head but is closed: accepted [control: the branch read as #7154's]" \
  branch-is-pr-head accepted text-checks -- JOB=text-checks "${at_closed[@]}"
row "the head commit of the fork's #2653, which the commit's pull requests omit and the complete open list holds: refused, naming #2653 [control: a copy without the open list]" \
  no-open-list refused_for 2653 -- JOB=text-checks "${at_fork[@]}"
row "a commit of main that #7154 has as its head, the commit's pull requests naming only the merged #7098: refused, naming #7154 [control: a copy without the open list]" \
  no-open-list refused_for 7154 -- JOB=text-checks "${at_main_open[@]}"

echo "case: a failed required read is no empty list"
row "the branch's list fails: refused, naming the branch [control: the failed read answered empty]" reads-empty \
  refused_for legion/INFRA-7684 -- "${on_pr[@]}" JOB=text-checks CI_SCOPE_GH_PULLS_FAIL=1
row "the commit's pull requests fail: refused, naming the commit [control: the failed read answered empty]" reads-empty \
  refused_for "$pr_tip" -- JOB=text-checks "${at_head[@]}" CI_SCOPE_GH_COMMIT_PULLS_FAIL=1
row "the open list fails: refused, naming the commit [control: the failed read answered empty]" reads-empty \
  refused_for "$main_tip" -- JOB=text-checks "${at_main[@]}" CI_SCOPE_GH_OPEN_PULLS_FAIL=1
row "the named pull request's read fails: refused, naming it [control: the read answered]" pull-read-answered \
  refused_for 7154 -- "${on_pr[@]}" JOB=text-checks "${four[@]}" CI_SCOPE_GH_PULL_FAIL=1

echo "case: each list is read whole, as an explicit GET, 100 a page"
reads_shape() {
  all_true "$(accepted text-checks)" "$(list_read 'repos/cybermonklabs/legion/pulls' cybermonklabs:feature/requests)" \
    "$(list_read "repos/cybermonklabs/legion/commits/$head/pulls")" "$(list_read 'repos/cybermonklabs/legion/pulls' -)"
}
row "a request with no values on a branch with no pull request: accepted after the branch's, the commit's and the open list's reads [control: a copy whose reads carry no -X GET]" \
  drop-get reads_shape -- JOB=text-checks

echo "case: a request takes any nonempty check id whole, and escapes %, CR and LF in its annotations"
# check_kept <id>: accepted, an annotation carries the id whole once read as GitHub reads it, no
# line of stdout is a workflow command the id holds, and no file x was made (`$(touch x)` ran nothing).
check_kept() {
  verdict "$(accepted text-checks)" "$(annotated "$1")" "$([ ! -e "$root/x" ] && echo true || echo false)" \
    "$(grep -Eq '^::error::(x|injected)' <<<"$said" && echo false || echo true)" \
    "$(grep -q $'\r' "$root/stdout" && echo false || echo true)"
}
for id in c-test-at-head q:1 décision 'a b' "$(printf 'c%.0s' {1..300})"; do
  control_of=check-dropped
  [ "${#id}" -le 100 ] || control_of=check-cut
  row "check='${id:0:40}' (${#id} characters): accepted, the id whole in its annotation [control: the id $( [ "$control_of" = check-cut ] && echo 'cut to 100 characters' || echo 'replaced')]" \
    "$control_of" check_kept "$id" -- JOB=text-checks CHECK="$id"
done
# Each id holds what a copy that escapes nothing would print otherwise: an escape sequence of its
# own (100%25), a CR, an LF, a command, or a workflow command after an LF.
for id in '100%25' $'a\rb' $'a\nb' '$(touch x)' $'%0A::error::injected\n::error::x'; do
  control_of=unescaped
  [ "$id" != '$(touch x)' ] || control_of=interpolated
  row "check=$(printf '%q' "$id"): accepted, escaped in its annotation, read back whole, running nothing [control: $( [ "$control_of" = unescaped ] && echo 'a copy that escapes nothing' || echo 'the id interpolated into a command')]" \
    "$control_of" check_kept "$id" -- JOB=text-checks CHECK="$id"
done
refusal_escaped() {
  all_true "$(refused_for no-such-job)" "$(grep -Eq '^::error::(x|injected)' <<<"$said" && echo false || echo true)"
}
row "job=\$'no-such-job\\n::error::x': refused, its reason escaped in its annotation [control: a copy that escapes nothing]" \
  unescaped refusal_escaped -- JOB=$'no-such-job\n::error::x'

echo "case: replacement intent goes to the replacement selector before every other mode"
row "replaces-run named: handed to ci-replacement.sh, whose outputs alone are the step's, with no read [control: a copy that reads no replacement input]" \
  no-replacement-first handed -- JOB=shard:x86-64-1 REPLACES_RUN=47251097814 ATTEMPT=1
row "attempt alone: handed [control: a copy that reads no replacement input]" no-replacement-first handed -- JOB=text-checks ATTEMPT=1
row "reconcile=true alone: handed [control: a copy that reads no replacement input]" no-replacement-first handed -- \
  JOB=browser-report RECONCILE=true
row "replaces-run on exactly refs/heads/main: handed, not mode all [control: a copy that reads no replacement input]" \
  no-replacement-first handed -- GITHUB_REF=refs/heads/main JOB=changes REPLACES_RUN=47251097814 ATTEMPT=1
row "replaces-run beside formal-models-deep: handed, not mode deep [control: a copy that reads no replacement input]" \
  no-replacement-first handed -- GITHUB_REF=refs/heads/main "${deep[@]}" JOB=changes REPLACES_RUN=47251097814 ATTEMPT=1
row "replaces-run beside two-builds-previous and no job: handed, not mode release [control: a copy that reads no replacement input]" \
  no-replacement-first handed -- TWO_BUILDS_PREVIOUS=$release REPLACES_RUN=47251097814 ATTEMPT=1
row "replaces-run beside a request of text-checks on #7154's branch with the four values: handed [control: a copy that reads no replacement input]" \
  no-replacement-first handed -- "${on_pr[@]}" JOB=text-checks "${four[@]}" REPLACES_RUN=47251097814 ATTEMPT=1
row "the selector's failure is the step's: exit 3, and no output of ci-request.sh's own [control: a copy that reads no replacement input]" \
  no-replacement-first handed 3 -- JOB=shard:x86-64-1 REPLACES_RUN=47251097814 ATTEMPT=1 CI_REQUEST_SELECTOR_STATUS=3
row "reconcile=false and no replaces-run or attempt: no hand-off, a request [control: replaces-run named]" replaces-named \
  accepted text-checks -- JOB=text-checks RECONCILE=false

echo "case: the deep run of the formal models"
deep_main() { all_true "$(mode_alone deep)" "$(is "$calls" "")"; }
row "formal-models-deep on exactly refs/heads/main: mode deep, no requested job, with no read [control: a copy that reads no deep input]" \
  deep-off deep_main -- GITHUB_REF=refs/heads/main FORMAL_MODELS_DEEP=true
row "formal-models-deep on main beside job=text-checks and the four values: mode deep, the request not read [control: a copy that reads no deep input]" \
  deep-off deep_main -- GITHUB_REF=refs/heads/main FORMAL_MODELS_DEEP=true JOB=text-checks "${four[@]}"
row "formal-models-deep and job=formal-models on a branch with no pull request: mode deep [control: a copy that reads no deep input]" \
  deep-off deep_mode -- "${deep[@]}" JOB=formal-models
row "formal-models-deep and job=formal-models on #7154's branch with the four values: mode deep [control: a copy that reads no deep input]" \
  deep-off deep_mode -- "${deep[@]}" JOB=formal-models "${on_pr[@]}" "${four[@]}"
row "job=formal-models with no deep input: a request of formal-models [control: formal-models-deep on]" deep-on \
  accepted formal-models -- JOB=formal-models
row "formal-models-deep off main with no job: refused [control: the ref read as main]" deep-as-main \
  refused_for formal-models -- "${deep[@]}"
row "formal-models-deep off main beside job=text-checks: refused [control: the ref read as main]" deep-as-main \
  refused_for formal-models text-checks -- "${deep[@]}" JOB=text-checks
row "formal-models-deep and job=formal-models on a tag: refused [control: the ref read as main]" deep-as-main \
  refused_for formal-models -- "${deep[@]}" JOB=formal-models GITHUB_REF=refs/tags/legion-envoy-v1.2.3
row "formal-models-deep and job=formal-models beside two-builds-previous: refused [control: the ref read as main]" deep-as-main \
  refused_for two-builds-previous -- "${deep[@]}" JOB=formal-models TWO_BUILDS_PREVIOUS=$release
row "formal-models-deep and job=formal-models on #7154's branch, none of the four: refused, naming #7154 [control: the ref read as main]" \
  deep-as-main refused_for 7154 -- "${deep[@]}" JOB=formal-models "${on_pr[@]}"
row "formal-models-deep and job=formal-models at #7207's head commit, none of the four: refused, naming #7207 [control: the ref read as main]" \
  deep-as-main refused_for 7207 -- "${deep[@]}" JOB=formal-models "${at_head[@]}"
for value in PULL_REQUEST HEAD_SHA ISSUE CHECK; do
  input=${value,,}
  input=${input//_/-}
  row "deep on #7154's branch, $input missing: refused, naming #7154 and $input [control: the four values right]" \
    values-right refused_for 7154 "$input" -- "${deep[@]}" JOB=formal-models "${on_pr[@]}" "${four[@]}" "$value="
done
row "deep on Main with no job: refused, never main's deep dispatch [control: Main read as main]" \
  main-by-name refused_for formal-models -- "${deep[@]}" GITHUB_REF=refs/heads/Main
row "deep with a stale head-sha: refused [control: GITHUB_SHA and checkout at head-sha]" \
  sha-agrees refused_for "$other" -- "${deep[@]}" JOB=formal-models HEAD_SHA=$other
row "deep at #2653's fork head, found by the open-list fallback: refused [control: no open-list fallback]" \
  no-open-list refused_for 2653 -- "${deep[@]}" JOB=formal-models "${at_fork[@]}"
row "deep after the named pull request closed: refused [control: the pull request read open]" \
  pull-read-answered refused_for 7154 -- "${deep[@]}" JOB=formal-models "${on_pr[@]}" "${four[@]}" CI_SCOPE_GH_PULL="$fixtures/pull-one-closed.json"

echo "case: a fault of the script fails the step, and is no refusal"
row "a configuration file that is no JSON: the step fails, with no refusal and no mode [control: a copy that reads a fault as a refusal]" \
  fault-as-refusal faulted -- JOB=text-checks CONFIGURATIONS="$not_json"
row "no configuration file: the step fails, with no refusal and no mode [control: a copy that reads a fault as a refusal]" \
  fault-as-refusal faulted -- JOB=text-checks CONFIGURATIONS="$work/no-such-file.json"
row "an output file it cannot write: the step fails [control: a copy that reads a fault as a refusal]" \
  fault-as-refusal faulted -- JOB=text-checks CI_REQUEST_OUTPUT=directory

summary "ci-request.sh admits each workflow_dispatch by the mode table and the identity rules"
