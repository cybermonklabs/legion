#!/usr/bin/env bash
# Tests for `ci-pull-request-runs.sh`, one case for each row C1-C29 and S1-S8 of INFRA-7844's R3
# state tables (.github/ci-notes/ci.md#the-cancel-of-a-pull-requests-older-heads and
# .github/ci-notes/ci.md#the-same-head-read-and-the-skip-run say what the script does and why):
#   - its mode `cancel`, which the step "Cancel the runs of this pull request's older heads" (id
#     cancel-older-heads) of ci.yaml's changelog-fragments job runs on every pull_request run,
#     cancels a waiting or running run of the same pull request only when that run tests an older
#     head: only when three reads of the pull request's head all give this run's own head, and only
#     a run created before this one; it cancels itself only on attempt 1, when the three reads give
#     a fast-forward descendant of its head that is not the event's `before`; it logs each run of
#     its lists with what it decided, and fails when GitHub refuses a read, or a cancel for any
#     reason but a fork's read-only token or a run that has already ended;
#   - its mode `same-head`, which ci.yaml's changes job runs on every pull_request run, writes
#     `same_head_run` only when another pull_request run of this pull request at this head did not
#     end cancelled and does or did the work: created before this run with its changes job not
#     completed, or with a changes that succeeded and a work job (any job but changes, ci-ok,
#     pr-title and changelog-fragments) that did not end skipped. A read GitHub refuses writes no
#     skip, the warning below and fails nothing.
#
# Each case runs the script as its step runs it, in a directory of its own, against the stand-in
# gh, testdata/ci-pull-request-runs/gh (its header gives every route and how it answers), which
# serves the case's answers from CI_RUNS_GH_PULL_REQUEST_RUNS: `pull-<k>.json` (or `.refused`) for
# the k-th read of `repos/<o>/<r>/pulls/<n>`, `snapshot-1/<status>.json` and
# `snapshot-2/<status>.json` for the first and later live snapshots, `completed.json`, `head.json` (the runs at a head), `run-<id>.json`,
# `jobs-<id>.json`, `cancel-<id>.http` and `compare-<base>...<head>.json`. Every answer is a copy of
# a fixture of testdata/ci-pull-request-runs (its README says how each was captured) with the
# fields the case names changed: ids, heads, statuses and times. The times are counted from the
# case's own start, since the script compares them with its own clock.
#
# What the script is handed, as its step hands it: the mode as its one argument; GITHUB_EVENT_NAME
# (pull_request), GITHUB_EVENT_PATH (the event's payload: number, before on a synchronize, and the
# pull request's head sha, ref and repository, base and created_at), GITHUB_REPOSITORY,
# GITHUB_RUN_ID, GITHUB_RUN_ATTEMPT, GITHUB_OUTPUT, GITHUB_STEP_SUMMARY and RUNNER_TEMP; GH_TOKEN;
# GH_RETRY_SECONDS=0, so gh-read.sh's retries cost no wait. In mode cancel the three head reads are
# the script's only reads of the pull request; the rest of it comes from the payload. The stand-in
# answers a runs list only to a call with --paginate and reads its query off the endpoint
# (`...runs?event=pull_request&branch=<ref>&status=<status>&per_page=100`); it answers each
# force-cancel with the case's HTTP answer, a 202 unless the case gives another, so every cancel
# the script asks for is in the trace. A compare is answered for the pairs the case names, both
# ways round. A stand-in `sleep` first on PATH records the seconds it is asked for and returns at
# once, so the ten seconds between the first two head reads cost none. The stand-in gh and the
# stand-in sleep append a line for each call to the case's trace, the same file the script's stdout
# and stderr go to, so the trace holds the script's lines and its calls in the order they happened:
# `api <arguments>` for a gh call, `sleep <seconds>`.
#
# The lines the cases read (stdout or stderr, both of which reach the step's log), as the script's
# header gives them; <time> is an RFC 3339 UTC time, <sha> a whole 40-character head:
#   this run: run <id> attempt <n> head <sha> before <sha|none>
#   head read <k>: <sha>                              k = 1, 2, 3, each as it is answered
#   later list taken at <time>                        once every query of the later list answered
#   run <id> attempt <n> head <sha> created <time>: <decision>
#       one line for each run of its lists but this one, its attempt the one observed and its
#       creation time GitHub's created_at, <decision> one of `cancel`, `spared: <reason>`, or
#       `ended before the cancel` for a run the completed answer alone holds
#   cancel request: run <id> attempt <n> at <time>    before each force-cancel
#   cancel answer: run <id>: <HTTP status> <outcome>  after it; the outcome of a 202 holds
#                                                     `cancelled`, of a 409 `ended before the
#                                                     cancel (409)`
#   this run: cancel | this run: spared: <reason>     what it decided of itself, where the three
#                                                     reads give another head than its own
# and the annotations: an `::error::` naming `head read <k>` for a read refused at every attempt and
# naming the run of a refused cancel; a `::warning::` naming the run of a cancel refused for a
# fork's read-only token; a `::notice::` naming the run of a 409, and one where the reads disagree;
# a `::notice::` naming the run `same_head_run` names; and, word for word,
#   ::warning title=same-head read refused::GitHub refused the read of this pull request's runs at <head>, so this run does its work
# A reason holds these words where the state tables name its cause: `same head`, `not of this pull
# request` (a fork's run of the same branch name, or a closed pull request's run of this branch),
# `reads disagree`, `created after`, `ended before the cancel`; a run spared because the reads give
# another head than this run's names that head; this run spared as a re-run holds `re-run`, where
# the reads give its `before` holds `before`, and where they give no fast-forward descendant of its
# head holds `fast-forward`.
#
# Each case names its negative control in a comment, and each control is run. Those the state
# tables name are broken copies under $work/controls that run the script and then break what the
# case holds (a copy that cancels by event name, one that ends success on a refused cancel, one
# that spares a run with no reason line, one that writes same_head_run and one that fails the step
# on a refused read), or, for the copy that counts a cancelled run, the script over the same
# answers with the run's `cancelled` read as `failure`. Every other control is the script itself
# with the one text the case guards replaced (mutant, below), under $work/mutants. A control's check
# holds that the case passes on the script and fails on the copy.
#
# The cases after S8 are the rows INFRA-7843's same-head table adds (#inventory, #same-head): a run
# that did no work whose verdict still runs, the draft-and-ready case of Decision 47, a refused read
# of a candidate's jobs and of this run itself, a fork's empty pull request list, several
# candidates, the configured graph's matrix names, an earlier changes that failed, and the
# candidate-read row.
#
# The history-completeness cases, which run first and alone with the argument history-completeness,
# read each runs list the script makes (the runs at the head, each live list of both snapshots, the
# completed list) where GitHub would cut it at 1000 runs a query: an older run behind 1000 newer
# ones, which the list must still find; and a list that counts more runs than it lists distinct
# (short, and short beside a repeated run) or 1000 runs in one second, which it must refuse. The
# short and exact-second cases' control is gh-runs-list.sh with total_count ignored
# (helper_mutant, below).
#
# Run from anywhere: .github/scripts/ci-pull-request-runs.test.sh [history-completeness]
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

case ${1:-} in
  "" | history-completeness) ;;
  *) echo "usage: $0 [history-completeness]" >&2; exit 2 ;;
esac

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

fixtures=$script_dir/testdata/ci-pull-request-runs
stand_in=$fixtures/gh
real=$script_dir/ci-pull-request-runs.sh
# The script each case runs: the real one, or a control's copy.
prr=$real
repository=cybermonklabs/legion

now=$(date -u +%s)
# at <seconds>: the RFC 3339 UTC time that many seconds after the case began (before it, when
# negative); begin sets the case's start, so a case's times stand where the script's clock reads
# them however long the cases before it took.
at() { date -u -d "@$((now + $1))" +%Y-%m-%dT%H:%M:%SZ; }
ts='[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]+)?Z'

# The heads. H and H0 are pull request #7307's head and its parent (pull-7307.json and the before of
# event-synchronize.json); the others name heads of the cases' own histories. Which head descends
# from which is what each case's compare answers say, and nothing else.
H=a8cd52e24e851015ee8ff157d8ab0912f159fe17
H0=9c5733ac64829e3ada81f92efbfc2856b91b7d05
Hp=4c4b5987a486877e83a03d4c0b89911be30f8096
H1=a0e2b05e40e6eec97bac0211a367718b421879b4
H2=1d2e3f4a5b6c7d8e9f0a1b2c3d4e5f60718293a4
H3=2e3f4a5b6c7d8e9f0a1b2c3d4e5f60718293a4b5
# H', a rebase of H: neither descends from the other.
Hr=3f4a5b6c7d8e9f0a1b2c3d4e5f60718293a4b5c6

# This run, and the other runs' ids. This run was created own_age seconds before its case began.
own=47600000100
R1=47600000001
R2=47600000002
own_age=300

# The pull request: #7307 of pull-7307.json, created two hours before each case began, before its
# runs. The fork's (event-fork.json, #2653 of JasonGross/legion) is C11's.
same_repository_pull() {
  pr_number=7307 pr_branch=legion/INFRA-7838 pr_repo=$repository fork=false
}
same_repository_pull

template=$(jq -c '.workflow_runs[0]' "$fixtures/runs-in_progress.json")
# a_run <id> <head> <status> <created> [<field>=<JSON value>]...: a pull_request run of ci.yaml of
# this pull request, runs-in_progress.json's run with these fields: completed ends `success` unless
# a field says otherwise, run_started_at and updated_at are its creation, attempt 1, the pull
# request's branch and head repository, and `pull_requests` naming the pull request (empty on a
# fork's, as GitHub lists none there). Each <field> is a jq path, set to the JSON value.
a_run() {
  local id=$1 head=$2 status=$3 created=$4 pair n=0 values=() updates=''
  shift 4
  for pair in "$@"; do
    values+=(--argjson "v$n" "${pair#*=}")
    updates+=" | .${pair%%=*} = \$v$n"
    n=$((n + 1))
  done
  jq -c --argjson id "$id" --arg head "$head" --arg status "$status" --arg created "$created" \
    --arg branch "$pr_branch" --argjson number "$pr_number" --arg repo "$pr_repo" --argjson fork "$fork" "${values[@]}" '
    .id = $id | .head_sha = $head | .head_commit.id = $head | .status = $status
    | .conclusion = (if $status == "completed" then "success" else null end)
    | .created_at = $created | .run_started_at = $created | .updated_at = $created
    | .run_attempt = 1 | .event = "pull_request" | .head_branch = $branch
    | .head_repository.full_name = $repo | .head_repository.fork = $fork
    | .pull_requests = (if $fork then [] else [.pull_requests[0] | .number = $number | .head.ref = $branch
        | .head.sha = $head | .url = "https://api.github.com/repos/\($repo)/pulls/\($number)"] end)
    | .url = "https://api.github.com/repos/cybermonklabs/legion/actions/runs/\($id)"'"$updates" <<<"$template"
}

declare -A r_head=() r_created=() r_attempt=()
# put <run>: the run's own read, run-<id>.json, and a 202 to a force-cancel of it unless the case
# gave another answer; records its head, creation and attempt for the lines the cases read.
put() {
  local fields id head created attempt
  fields=$(jq -r '.id, .head_sha, .created_at, .run_attempt' <<<"$1")
  { read -r id; read -r head; read -r created; read -r attempt; } <<<"$fields"
  printf '%s\n' "$1" > "$c/answers/run-$id.json"
  [ -e "$c/answers/cancel-$id.http" ] || cp "$fixtures/cancel-202.http" "$c/answers/cancel-$id.http"
  r_head[$id]=$head
  r_created[$id]=$created
  r_attempt[$id]=$attempt
}
# listed <list> <run>...: the runs list <list> holds, each put.
listed() {
  local list=$1 doc
  shift
  for doc in "$@"; do
    put "$doc"
    printf '%s\n' "$doc" >> "$c/lists/$list.jsonl"
  done
}
# live <k> <run>...: the runs the k-th list of their live status holds (1 the first list, 2 the
# later one).
live() { listed "$@"; }
# completed_answer <run>...: the runs the status=completed list holds.
completed_answer() { listed completed "$@"; }
# at_head <run>...: the runs the list of the runs at a head holds.
at_head() { listed head "$@"; }
# reads <sha|refused>...: the k-th read of the pull request gives the k-th head, or is refused at
# every attempt.
reads() {
  local k=0 sha
  for sha in "$@"; do
    k=$((k + 1))
    if [ "$sha" = refused ]; then
      : > "$c/answers/pull-$k.refused"
    else
      jq --arg sha "$sha" --arg created "$pr_created" --argjson number "$pr_number" --arg branch "$pr_branch" \
        --arg repo "$pr_repo" '.number = $number | .head.sha = $sha | .head.ref = $branch
          | .head.repo.full_name = $repo | .created_at = $created' "$fixtures/pull-7307.json" > "$c/answers/pull-$k.json"
    fi
  done
}
# compare_answer <base> <head> <ahead|behind|diverged>: GitHub's compare of base...head, the
# captured answer of that status with its base and merge base named.
compare_answer() {
  jq --arg base "$1" --arg head "$2" --arg status "$3" '.base_commit.sha = $base | .status = $status
    | .merge_base_commit.sha = (if $status == "ahead" then $base elif $status == "behind" then $head else .merge_base_commit.sha end)' \
    "$fixtures/compare-$3.json" > "$c/answers/compare-$1...$2.json"
}
# descends <older> <newer>: <newer> is a fast-forward descendant of <older>, read either way.
descends() {
  compare_answer "$1" "$2" ahead
  compare_answer "$2" "$1" behind
}
# diverge <a> <b>: neither descends from the other.
diverge() {
  compare_answer "$1" "$2" diverged
  compare_answer "$2" "$1" diverged
}
# cancel_answer <id> <fixture>: the HTTP answer of a force-cancel of run <id>.
cancel_answer() { cp "$fixtures/$2" "$c/answers/cancel-$1.http"; }
# jobs_of <id> <fixture> [<jq filter>]: run <id>'s jobs, a jobs file of the fixtures with its run
# id and the filter applied.
jobs_of() {
  jq --argjson id "$1" "map(.run_id = \$id) | ${3:-.}" "$fixtures/$2" > "$c/answers/jobs-$1.json"
}

# begin <name> <this run's head> <action> [<before>] [<attempt>]: a fresh case of this run, attempt
# 1 unless given, in progress in both lists, with a stand-in gh and sleep and the event's payload: a
# synchronize's (event-synchronize.json, or event-fork.json for a fork's pull request) with
# <before>, or that of `reopened` or `ready_for_review`, which carry none. A re-run keeps its run's
# created_at and starts again (run_started_at "Resets on re-run").
begin() {
  c=$work/$1
  own_head=$2
  action=$3
  before=${4:-}
  attempt=${5:-1}
  now=$(date -u +%s)
  pr_created=$(at -7200)
  own_created=$(at "-$own_age")
  mkdir -p "$c/answers" "$c/lists" "$c/bin"
  ln -s "$stand_in" "$c/bin/gh"
  printf '%s\n' '#!/usr/bin/env bash' 'printf "sleep %s\n" "$*" >> "$CI_RUNS_GH_LOG"' \
    '[ "${1:-}" != 10 ] || : > "$CI_RUNS_GH_STATE/later"' > "$c/bin/sleep"
  chmod +x "$c/bin/sleep"
  local base=$fixtures/event-$action.json
  [ "$fork" = false ] || base=$fixtures/event-fork.json
  jq --arg head "$own_head" --arg before "$before" --arg created "$pr_created" --argjson number "$pr_number" \
    --arg branch "$pr_branch" --arg repo "$pr_repo" '.number = $number | .pull_request.number = $number
      | .pull_request.head.sha = $head | .pull_request.head.ref = $branch | .pull_request.head.repo.full_name = $repo
      | .pull_request.created_at = $created
      | if .action == "synchronize" then .after = $head | .before = $before else . end' "$base" > "$c/event.json"
  local updates=("run_attempt=$attempt")
  [ "$attempt" -eq 1 ] || updates+=("run_started_at=\"$(at -30)\"" "updated_at=\"$(at -30)\"")
  self=$(a_run "$own" "$own_head" in_progress "$own_created" "${updates[@]}")
  live 1 "$self"
  live 2 "$self"
}
# begin_same <name>: a fresh case of the changes job's same-head read at H: this run at H, in
# progress, among the runs at its head, on a synchronize from H0.
begin_same() {
  begin "$1" "$H" synchronize "$H0"
  at_head "$self"
  reads "$H"
}

# seal: the list answers from what the case listed, one file of each status of each list.
seal() {
  local list k status
  for list in "$c"/lists/[0-9]*.jsonl; do
    [ -e "$list" ] || continue
    k=$(basename "$list" .jsonl)
    rm -rf "$c/answers/snapshot-$k"
    mkdir -p "$c/answers/snapshot-$k"
    for status in $(jq -r .status "$list" | sort -u); do
      jq -s --arg status "$status" 'map(select(.status == $status)) | {total_count: length, workflow_runs: .}' "$list" \
        > "$c/answers/snapshot-$k/$status.json"
    done
  done
  for list in completed head; do
    [ ! -e "$c/lists/$list.jsonl" ] ||
      jq -s '{total_count: length, workflow_runs: .}' "$c/lists/$list.jsonl" > "$c/answers/$list.json"
  done
  if [ -f "$c/history-target" ]; then
    list=$c/answers/$(<"$c/history-target")
    jq --slurpfile fault "$c/history-fault.json" '. + $fault[0]' "$list" > "$c/history-answer.json"
    mv "$c/history-answer.json" "$list"
  fi
}

# run_mode <mode> [<script>]: the script (or a control's copy) in <mode>, as its step runs it;
# sets status, out (the trace: its lines and its calls in order) and the case's output file.
run_mode() {
  seal
  rm -rf "$c/state" "$c/tmp"
  mkdir -p "$c/state" "$c/tmp"
  : > "$c/trace"
  : > "$c/output"
  : > "$c/summary"
  set +e
  (cd "$c" && PATH="$c/bin:$PATH" GITHUB_EVENT_NAME=pull_request GITHUB_EVENT_PATH="$c/event.json" \
    GITHUB_REPOSITORY=$repository GITHUB_REPOSITORY_OWNER=cybermonklabs GITHUB_RUN_ID=$own \
    GITHUB_RUN_ATTEMPT=$attempt GITHUB_OUTPUT="$c/output" GITHUB_STEP_SUMMARY="$c/summary" RUNNER_TEMP="$c/tmp" \
    GH_TOKEN=t GH_RETRY_SECONDS=0 CI_RUNS_GH_PULL_REQUEST_RUNS="$c/answers" CI_RUNS_GH_STATE="$c/state" \
    CI_RUNS_GH_LOG="$c/trace" timeout 120 "${2:-$prr}" "$1" >> "$c/trace" 2>&1)
  status=$?
  set -e
  out=$(<"$c/trace")
}

# has_line <ERE>: whether a line of the trace matches.
has_line() { grep -Eq -- "$1" <<<"$out" && echo true || echo false; }
# first_at <ERE>, last_at <ERE>: the number of the first or last line of the trace that matches,
# 0 for none.
first_at() { { grep -nE -m1 -- "$1" <<<"$out" || echo 0:; } | head -1 | cut -d: -f1; }
last_at() { { grep -nE -- "$1" <<<"$out" || echo 0:; } | tail -1 | cut -d: -f1; }
# nth_at <ERE> <n>: the number of the n-th line of the trace that matches, 0 for none.
nth_at() { { grep -nE -- "$1" <<<"$out" || true; } | sed -n "$2p" | cut -d: -f1 | grep . || echo 0; }
# before_in <ERE> <ERE>: whether a line matching the first comes before every line matching the
# second, both present.
before_in() {
  local a b
  a=$(first_at "$1")
  b=$(first_at "$2")
  [ "$a" -gt 0 ] && [ "$b" -gt 0 ] && [ "$a" -lt "$b" ] && echo true || echo false
}
# cancelled_runs: the runs the script force-cancelled, by its calls, sorted, each followed by a space.
cancelled_runs() {
  { grep -E '^api .*actions/runs/[0-9]+/force-cancel' <<<"$out" || true; } |
    grep -Eo 'runs/[0-9]+/force-cancel' | cut -d/ -f2 | sort -u | tr '\n' ' ' || true
}
# ids <id>...: as cancelled_runs prints them.
ids() { [ "$#" -eq 0 ] || printf '%s\n' "$@" | sort -u | tr '\n' ' '; }
# listed_as <id> <decision ERE>: whether the script's line of run <id> names its attempt, head and
# creation as the case listed them and a decision matching the ERE.
listed_as() {
  has_line "^run $1 attempt ${r_attempt[$1]:-?} head ${r_head[$1]:-?} created ${r_created[$1]:-?}: ($2)"
}
# identity: this run's line: its id, attempt, head and before.
identity() { has_line "^this run: run $own attempt $attempt head $own_head before ${before:-none}( |$)"; }
# head_reads <sha>...: the script's line of each head read.
head_reads() {
  local k=0 sha results=()
  for sha in "$@"; do
    k=$((k + 1))
    results+=("$(has_line "^head read $k: $sha( |$)")")
  done
  all_true "${results[@]}"
}
marker() { has_line "^later list taken at $ts( |$)"; }
# requested_in_order <id> <attempt>: the request line of run <id> before its first force-cancel
# call, and the answer line after its last.
requested_in_order() {
  local request first last answer
  request=$(first_at "^cancel request: run $1 attempt $2 at $ts( |$)")
  first=$(first_at "^api .*actions/runs/$1/force-cancel")
  last=$(last_at "^api .*actions/runs/$1/force-cancel")
  answer=$(first_at "^cancel answer: run $1: ")
  [ "$request" -gt 0 ] && [ "$first" -gt "$request" ] && [ "$answer" -gt "$last" ] && echo true || echo false
}
# answered <id> <ERE>: the answer line of run <id> matches.
answered() { has_line "^cancel answer: run $1: .*($2)"; }
# annotation <kind> <id> [<ERE>]: an ::<kind>:: line naming run <id> (and matching the ERE).
annotation() {
  local lines
  lines=$({ grep -E -- "^::$1( [^:]*)?::" <<<"$out" || true; } | { grep -E -- "\\b$2\\b" || true; })
  [ -n "$lines" ] && { [ -z "${3:-}" ] || grep -Eq -- "$3" <<<"$lines"; } && echo true || echo false
}
no_errors() { [ "$(has_line '^::error')" = false ] && echo true || echo false; }
# succeeded, failed: the script's exit.
succeeded() { is "$status" 0; }
failed() { [ "$status" -ne 0 ] && [ "$status" -ne 124 ] && [ "$status" -ne 127 ] && echo true || echo false; }
# skip_written: the value the script wrote to same_head_run, in either form of GITHUB_OUTPUT.
skip_written() {
  python3 - "$c/output" <<'PY'
import re
import sys

lines = open(sys.argv[1], encoding="utf-8", newline="").read().split("\n")
value, at = "", 0
while at < len(lines):
    heredoc = re.fullmatch(r"([^=<]+)<<(.+)", lines[at])
    if heredoc:
        end = lines.index(heredoc.group(2), at + 1) if heredoc.group(2) in lines[at + 1:] else len(lines)
        if heredoc.group(1) == "same_head_run":
            value = "\n".join(lines[at + 1:end])
        at = end + 1
        continue
    name, _, text = lines[at].partition("=")
    if name == "same_head_run":
        value = text
    at += 1
print(value, end="")
PY
}

# The controls the Trace names (the header says what each breaks).
mkdir -p "$work/controls"
control() {
  printf '#!/usr/bin/env bash\nreal=%q\n%s\n' "$real" "$2" > "$work/controls/$1"
  chmod +x "$work/controls/$1"
}
control cancel-by-event-name '"$real" "$@"
status=$?
for id in $(jq -r --argjson own "$GITHUB_RUN_ID" ".workflow_runs[] | select(.event == \"pull_request\" and .id != \$own) | .id" \
  "$CI_RUNS_GH_PULL_REQUEST_RUNS"/snapshot-*/*.json | sort -u); do
  gh api -X POST "repos/$GITHUB_REPOSITORY/actions/runs/$id/force-cancel" --silent || true
done
exit "$status"'
control success-on-refused-cancel '"$real" "$@"
exit 0'
control spared-without-reason '"$real" "$@" 2>&1 | grep -v -- spared
exit "${PIPESTATUS[0]}"'
control skip-on-refused-read '"$real" "$@"
status=$?
echo same_head_run=47600000999 >> "$GITHUB_OUTPUT"
exit "$status"'
control fail-on-refused-read '"$real" "$@"
exit 1'
# against <control> <predicate> <mode>: the case's predicate over the control's run; then the case
# is the script's again.
against() {
  run_mode "$3" "$work/controls/$1"
  "$2"
}

# mutant <name> <text> <replacement> [<text> <replacement>]...: the script with each <text>
# replaced by its <replacement>, in order, as $work/mutants/<name>/ci-pull-request-runs.sh, beside
# links to gh-read.sh and gh-runs-list.sh, which the copy sources from its own directory. A <text>
# the script does not hold exactly once (after the pairs before it) leaves no copy, and the reason
# in $work/mutants/<name>.why, so the control that runs it fails rather than passing over a copy
# that changed nothing.
mkdir -p "$work/mutants"
mutant() {
  local name=$1 dir=$work/mutants/$1
  shift
  mkdir -p "$dir"
  ln -sf "$script_dir/gh-read.sh" "$dir/gh-read.sh"
  ln -sf "$script_dir/gh-runs-list.sh" "$dir/gh-runs-list.sh"
  if ! exact_copy "$real" "$dir/ci-pull-request-runs.sh" "$@" 2> "$work/mutants/$name.why"; then
    rm -f "$dir/ci-pull-request-runs.sh"
    return 0
  fi
  chmod +x "$dir/ci-pull-request-runs.sh"
}
# against_mutant <name> <predicate> <mode>: the case's predicate over the run of mutant <name>, or
# `no-copy`, saying why, where that copy could not be made, which held reads as a control that did
# not fail the case.
against_mutant() {
  if [ ! -x "$work/mutants/$1/ci-pull-request-runs.sh" ]; then
    echo "    control $1 has no copy: $(cat "$work/mutants/$1.why")" >&2
    echo no-copy
    return 0
  fi
  run_mode "$3" "$work/mutants/$1/ci-pull-request-runs.sh"
  "$2"
}
# helper_mutant <name> <text> <replacement>: the script, beside a link to gh-read.sh and a copy of
# gh-runs-list.sh with the one <text> replaced, as $work/mutants/<name>/, which against_mutant runs.
# A <text> the helper does not hold exactly once, or a copy equal to the helper, leaves no copy of
# the script, and the reason in $work/mutants/<name>.why.
helper_mutant() {
  local name=$1 dir=$work/mutants/$1
  mkdir -p "$dir"
  ln -sf "$script_dir/gh-read.sh" "$dir/gh-read.sh"
  cp "$real" "$dir/ci-pull-request-runs.sh"
  if ! exact_copy "$script_dir/gh-runs-list.sh" "$dir/gh-runs-list.sh" "$2" "$3" 2> "$work/mutants/$name.why"; then
    rm -f "$dir/ci-pull-request-runs.sh"
  elif cmp -s "$script_dir/gh-runs-list.sh" "$dir/gh-runs-list.sh"; then
    echo "its copy of gh-runs-list.sh changes nothing" > "$work/mutants/$name.why"
    rm -f "$dir/ci-pull-request-runs.sh"
  else
    chmod +x "$dir/ci-pull-request-runs.sh"
  fi
}
# ignore-total-count: gh-runs-list.sh takes every answer as listed whole, its distinct runs as its
# count, and so never reads total_count: neither GitHub's cap nor a short list.
helper_mutant ignore-total-count '        | if $total < $cap then "listed\t\($total)\t\($distinct)"' \
  '        | if true then "listed\t\($distinct)\t\($distinct)"'
# The copies, one for each control a case below names; the case says which.
lists='for status in in_progress requested queued pending waiting; do'
mutant in-progress-alone "$lists" 'for status in in_progress; do'
mutant in-progress-and-queued "$lists" 'for status in in_progress queued; do'
mutant one-list 'list_live "$work/later" || failed=1' 'cp "$work/first" "$work/later"'
mutant every-event '"$runs_route?event=pull_request&branch=$branch_query&status=$status&per_page=100"' \
  '"$runs_route?branch=$branch_query&status=$status&per_page=100"' \
  'def of_pull($pull): .event == "pull_request" and .created_at' 'def of_pull($pull): .created_at'
mutant refused-read-agrees $'    reads+=(refused)\n    read_refused=true\n' $'    reads+=("$head")\n'
mutant fail-on-409 '      echo "::notice::run $id ended before the cancel (409): GitHub answers that it has completed"' \
  $'      echo "::notice::run $id ended before the cancel (409): GitHub answers that it has completed"\n      failed=1'
mutant fail-on-fork-403 '      if [ "$fork" = true ]; then' '      if false; then'
mutant last-two-reads 'x=${reads[0]}' 'x=${reads[2]}' 'for sha in "${reads[@]}"; do' 'for sha in "${reads[@]:1}"; do'
mutant first-two-reads 'for sha in "${reads[@]}"; do' 'for sha in "${reads[@]:0:2}"; do'
mutant ancestors-only $'    decision=cancel\n    cancels+=("$id $attempt")\n' \
  $'    decision=cancel\n    if [ "$(gh api "repos/$GITHUB_REPOSITORY/compare/$head...$sha" --jq .status 2> /dev/null || true)" = ahead ]; then\n      decision="spared: a descendant of this run\'s head"\n    else\n      cancels+=("$id $attempt")\n    fi\n'
mutant cancel-while-reads-elsewhere \
  $'  elif [ "$x" != "$head" ]; then\n    decision="spared: the head reads give $x, not this run\'s head (a late event or a stale read)"\n' ''
mutant cancel-created-after $'  elif [ "$later" = true ]; then\n    decision="spared: created after this run"\n' ''
mutant cancel-ended $'  elif [ "$live" != true ]; then\n    decision="ended before the cancel"\n' ''
mutant self-cancel-any-head '  if [ "$GITHUB_RUN_ATTEMPT" != 1 ]; then' \
  $'  if true; then\n    echo "this run: cancel"\n    force_cancel "$GITHUB_RUN_ID" "$GITHUB_RUN_ATTEMPT"\n  elif [ "$GITHUB_RUN_ATTEMPT" != 1 ]; then'
mutant no-before $'  elif [ "$x" = "$before" ]; then\n    echo "this run: spared: the reads give this run\'s before, $x"\n' ''
mutant no-compare '  elif [ "$compared" = ahead ]; then' '  elif [ -n "$compared" ]; then'
mutant any-attempt \
  $'  if [ "$GITHUB_RUN_ATTEMPT" != 1 ]; then\n    echo "this run: spared: a re-run (attempt $GITHUB_RUN_ATTEMPT) runs to its end"\n  elif [ "$x" = "$before" ]; then' \
  '  if [ "$x" = "$before" ]; then'
mutant by-start-time \
  'def created_before($run): .created_at < $run.created_at or (.created_at == $run.created_at and .id < $run.id);' \
  'def created_before($run): .run_started_at < $run.run_started_at or (.run_started_at == $run.run_started_at and .id < $run.id);'
mutant later-list-alone '  | ($first + $later | group_by(.id) | map(.[-1] + {live: true})) as $live' \
  '  | ($later | group_by(.id) | map(.[-1] + {live: true})) as $live'
mutant own-run-assumed $'  self=\'\'\nfi' $'  self=\'{"id": 0, "created_at": "9999-12-31T23:59:59Z"}\'\nfi'
candidates='select(of_pull($pull) and .id != $self.id and .conclusion != "cancelled"'
mutant live-runs-alone "$candidates" 'select(of_pull($pull) and .id != $self.id and .status != "completed" and .conclusion != "cancelled"'
mutant completed-runs-alone "$candidates" 'select(of_pull($pull) and .id != $self.id and .status == "completed" and .conclusion != "cancelled"'
mutant newest-first "    sort_by(.created_at, .id) | .[] | $candidates" "    sort_by(.created_at, .id) | reverse | .[] | $candidates"
mutant queued-whenever-created $'.conclusion != "cancelled"\n      and created_before($self)) | .id\'' '.conclusion != "cancelled") | .id'"'"
jobs_read=$'    gh_read gh api --paginate "repos/$GITHUB_REPOSITORY/actions/runs/$id/jobs?filter=latest&per_page=100" --jq \'.jobs[]\' \\\n'
mutant completed-by-conclusion "$jobs_read" \
  $'    if jq -e -s --argjson id "$id" \'any(.[]; .id == $id and .status == "completed")\' "$work/at-head" > /dev/null; then\n      echo "same_head_run=$id" >> "$GITHUB_OUTPUT"\n      exit 0\n    fi\n'"$jobs_read"
changes_open='then "its changes job has not completed"'
mutant changes-succeeded "$changes_open" \
  "$changes_open"' elif any(.[]; .name == "changes" and .conclusion == "success") then "its changes succeeded"'
mutant ended-work-alone "$changes_open" 'then empty'
changes_fault='      elif any(.[]; .name == "changes" and .conclusion != "success") then empty'
mutant live-verdict-no-work "$changes_fault" \
  "$changes_fault"$'\n      elif any(.[]; .name == "ci-ok" and .status != "completed") then empty'
work_jobs='      else first(.[] | select((.name | top | IN("changes", "ci-ok", "pr-title", "changelog-fragments") | not)'
mutant live-job-counts '      if map(select(.name == "changes" and .status == "completed")) == []' \
  '      if any(.[]; .status != "completed") then "a job of it still runs" elif map(select(.name == "changes" and .status == "completed")) == []'
mutant caller-names-alone "$work_jobs" \
  '      else first(.[] | select((.name | contains(" / ")) and (.name | top | IN("changes", "ci-ok", "pr-title", "changelog-fragments") | not)'
mutant no-created-bound 'def of_pull($pull): .event == "pull_request" and .created_at >= ($pull.created_at // "")' \
  'def of_pull($pull): .event == "pull_request"'
mutant skip-refused-candidate '      > "$work/jobs" || refused' \
  '      > "$work/jobs" || { echo "same_head_run=$id" >> "$GITHUB_OUTPUT"; exit 0; }'
mutant pass-refused-candidate '      > "$work/jobs" || refused' '      > "$work/jobs" || continue'
mutant no-own-run '  self=$(this_run "$work/at-head") || refused' \
  $'  self=$(this_run "$work/at-head") || self=\'{"id": 0, "created_at": "9999-12-31T23:59:59Z"}\''
fork_match='.head_repository.full_name == $pull.head.repo.full_name and .head_branch == $pull.head.ref end;'
mutant pull-requests-only "      else $fork_match" '      else false end;'
mutant branch-only "$fork_match" '.head_branch == $pull.head.ref end;'
mutant first-candidate-alone \
  $'  done\n  echo "no other run of this pull request at $head does or did this run\'s work, so this run does it"' \
  $'    break\n  done\n  echo "no other run of this pull request at $head does or did this run\'s work, so this run does it"'
# The predicates the controls read: quiet_holds, the step succeeds and cancels nothing;
# cancels_r1_holds, it succeeds and force-cancels run R1 alone; no_skip_holds, it succeeds and
# writes no same_head_run; skips_holds, it succeeds and writes same_head_run=$want_skip.
quiet_holds() { all_true "$(succeeded)" "$(is "$(cancelled_runs)" "")"; }
cancels_r1_holds() { all_true "$(succeeded)" "$(is "$(cancelled_runs)" "$(ids "$R1")")"; }
no_skip_holds() { all_true "$(succeeded)" "$(is "$(skip_written)" "")"; }
want_skip=''
skips_holds() { all_true "$(succeeded)" "$(is "$(skip_written)" "$want_skip")"; }

# history_rows <jsonl list> <status> <count> <shape>: generated later runs of this head.
# They need no own-run or jobs answers: cancellation spares their head, and same-head selection
# excludes them because they were created after this run. Only the omitted older source matters.
history_rows() {
  local row
  row=$(a_run "$((own + 1000))" "$H" "$2" "$(at -60)")
  jq -cn --argjson row "$row" --argjson count "$3" --arg shape "$4" \
    --arg early "$(at -90)" --arg late "$(at -60)" '
    range($count) as $i | $row
    | {id: (.id + $i), event, head_sha, head_branch, status, conclusion, run_attempt,
       head_repository: {full_name: .head_repository.full_name}, pull_requests}
    | .created_at = (if $shape != "exact-second" and $i < 500 then $early else $late end)
    | .updated_at = $late | .run_started_at = .created_at' >> "$1"
}

# history_fault <answer path> <shape> <repeated id>: total_count still advertises the source
# that the transport omits. The duplicate shape has enough raw rows but too few distinct IDs.
history_fault() {
  printf '%s\n' "$1" > "$c/history-target"
  jq -cn --argjson missing "$R1" --arg shape "$2" --argjson repeated "$3" '
    {history_omit_ids: [$missing],
     history_duplicate_ids: (if $shape == "duplicate" then [$repeated] else [] end)}' > "$c/history-fault.json"
}

# The incomplete histories' predicates: history_refused_holds, the same-head read's existing
# refused-read outcome (it succeeds, writes no same_head_run and warns, word for word);
# history_list_refused_holds, the cancel step's existing failure and list error for $live_status.
history_refused_holds() {
  all_true "$(no_skip_holds)" "$(has_line "^::warning title=same-head read refused::GitHub refused the read of this pull request's runs at $H, so this run does its work\$")"
}
history_list_refused_holds() {
  all_true "$(is "$status" 1)" "$(has_line "^::error::GitHub refused the list of the branch's $live_status runs at every attempt\$")"
}
# ignore_total_count_fails <predicate> <mode>: the check that the shape's case fails on the copy of
# gh-runs-list.sh that ignores total_count, for the short and exact-second shapes.
ignore_total_count_fails() {
  case $shape in
    short | exact-second)
      check "negative control: the copy of gh-runs-list.sh that ignores total_count fails it" \
        "$(held "$result" "$(against_mutant ignore-total-count "$1" "$2")")"
      ;;
  esac
}

history_completeness() {
  local shape phase live_status result
  for shape in splittable short duplicate exact-second; do
    echo "case: history-completeness same-head $shape"
    begin_same "history-same-$shape"
    if [ "$shape" = exact-second ]; then
      rm "$c/lists/head.jsonl"
      history_rows "$c/lists/head.jsonl" completed 1000 "$shape"
    else
      at_head "$(a_run "$R1" "$H" completed "$(at -1200)")"
      jobs_of "$R1" jobs-ready.json
      if [ "$shape" = splittable ]; then
        # Source + current run + 999 later skip runs: the first 1000 hide the work source.
        history_rows "$c/lists/head.jsonl" completed 999 "$shape"
      else
        history_fault head.json "$shape" "$own"
      fi
    fi
    run_mode same-head
    if [ "$shape" = splittable ]; then
      want_skip=$R1
      result=$(skips_holds)
      check "finds the older work source behind the 1000-run ceiling instead of doing duplicate work" "$result"
    else
      result=$(all_true "$(no_skip_holds)" "$(has_line "^::warning title=same-head read refused::GitHub refused the read of this pull request's runs at $H, so this run does its work\$")")
      check "$shape history writes no skip and uses the existing refused-read warning, never known absence" "$result"
      ignore_total_count_fails history_refused_holds same-head
    fi
  done

  # Both live snapshots must be whole. The other snapshot contains no older-head source, so it
  # cannot rescue a truncated answer. Each of the five statuses also gets a short-leaf case.
  for phase in 1 2; do
    for shape in splittable short duplicate exact-second; do
      history_cancel "$phase" queued "$shape"
    done
  done
  for live_status in in_progress requested pending waiting; do
    history_cancel 1 "$live_status" short
  done
  for shape in splittable short duplicate exact-second; do
    history_cancel completed completed "$shape"
  done
}

# history_cancel <snapshot|completed> <status> <shape>: the source exists only in this list.
history_cancel() {
  local phase=$1 live_status=$2 shape=$3 list answer result
  echo "case: history-completeness cancel $phase $live_status $shape"
  begin "history-cancel-$phase-$live_status-$shape" "$H" synchronize "$H0"
  reads "$H" "$H" "$H"
  list=$c/lists/$phase.jsonl
  answer=snapshot-$phase/$live_status.json
  [ "$phase" != completed ] || answer=completed.json
  if [ "$shape" != exact-second ]; then
    listed "$phase" "$(a_run "$R1" "$H0" "$live_status" "$(at -600)" "updated_at=\"$(at -10)\"")"
  fi
  case $shape in
    splittable) history_rows "$list" "$live_status" 1000 "$shape" ;;
    exact-second) history_rows "$list" "$live_status" 1000 "$shape" ;;
    short | duplicate)
      history_rows "$list" "$live_status" 1 "$shape"
      history_fault "$answer" "$shape" "$((own + 1000))"
      ;;
  esac
  run_mode cancel
  if [ "$shape" = splittable ]; then
    if [ "$phase" = completed ]; then
      result=$(all_true "$(quiet_holds)" "$(listed_as "$R1" 'ended before the cancel')")
      check "finds the older recently completed run behind the ceiling and records that it ended" "$result"
    else
      check "snapshot $phase finds and cancels the older $live_status run behind the ceiling" "$(cancels_r1_holds)"
    fi
  else
    result=$(all_true "$(is "$status" 1)" "$(has_line "^::error::GitHub refused the list of the branch's $live_status runs at every attempt\$")")
    check "snapshot $phase $live_status $shape fails with the existing list error, never reports a complete cancel" "$result"
    ignore_total_count_fails history_list_refused_holds cancel
  fi
}

history_completeness
if [ "${1:-}" = history-completeness ]; then
  summary "filtered run histories are count-checked before same-head or cancellation decisions"
  exit 0
fi

echo "case: C1, a synchronize at H: the runs of the older heads H0 (in progress) and Hp (queued), both created before, are force-cancelled"
# Also the order of the reads and lists (D3, "The cancel"): the first list, in_progress first; two
# head reads at least ten seconds apart; the later list and the completed answer; `later list
# taken`; the third read; then the cancels. Negative controls: a copy that lists in_progress alone
# (the queued Hp run is never cancelled), and one that takes one list before its reads.
begin c1 "$H" synchronize "$H0"
reads "$H" "$H" "$H"
r1=$(a_run "$R1" "$H0" in_progress "$(at -600)")
r2=$(a_run "$R2" "$Hp" queued "$(at -500)")
live 1 "$r1" "$r2"
live 2 "$r1" "$r2"
run_mode cancel
check "succeeds" "$(succeeded)"
check "force-cancels the H0 run and the Hp run, and nothing else" "$(is "$(cancelled_runs)" "$(ids "$R1" "$R2")")"
check "prints its own run, attempt, head and before" "$(identity)"
check "prints the three head reads" "$(head_reads "$H" "$H" "$H")"
check "prints later list taken, with its time" "$(marker)"
check "a line for each run of its lists, each decided cancel" "$(all_true "$(listed_as "$R1" cancel)" "$(listed_as "$R2" cancel)")"
check "each cancel request before its call, and its answer after it" \
  "$(all_true "$(requested_in_order "$R1" 1)" "$(requested_in_order "$R2" 1)")"
check "each answer is GitHub's 202, cancelled" "$(all_true "$(answered "$R1" '202.*cancelled')" "$(answered "$R2" '202.*cancelled')")"
pulls_read='^api .*repos/cybermonklabs/legion/pulls/7307([?[:space:]]|$)'
read1=$(nth_at "$pulls_read" 1)
read2=$(nth_at "$pulls_read" 2)
read3=$(nth_at "$pulls_read" 3)
check "reads the pull request's head three times, and only three" "$(is "$(grep -cE -- "$pulls_read" <<<"$out" || true)" 3)"
first_list=$(first_at '^api .*/runs\?')
first_list_line=
[ "$first_list" -eq 0 ] || first_list_line=$(sed -n "${first_list}p" <<<"$out")
check "its first list queries in_progress first" \
  "$(grep -Eq 'status=in_progress([&[:space:]]|$)' <<<"$first_list_line" && echo true || echo false)"
# listed_around <status> <read1> <read2>: the trace lists that live status before the first head
# read, at line <read1>, and again after the second, at line <read2>.
listed_around() {
  local query first second
  query="^api .*/runs\\?[^ ]*status=$1([&[:space:]]|\$)"
  first=$(nth_at "$query" 1)
  second=$(nth_at "$query" 2)
  [ "$first" -gt 0 ] && [ "$first" -lt "$2" ] && [ "$3" -gt 0 ] && [ "$second" -gt "$3" ] && echo true || echo false
}
for live_status in requested queued pending waiting in_progress; do
  check "lists $live_status before the first head read, and again after the second" \
    "$(listed_around "$live_status" "$read1" "$read2")"
done
slept=0
[ "$read1" -eq 0 ] || [ "$read2" -le "$read1" ] ||
  slept=$(sed -n "${read1},${read2}p" <<<"$out" | sed -n 's/^sleep \([0-9.]*\)s\{0,1\}$/\1/p' | awk '{ s += $1 } END { print s + 0 }')
check "sleeps at least ten seconds between the first two head reads (slept $slept)" \
  "$(awk -v s="$slept" -v r1="$read1" -v r2="$read2" 'BEGIN { print (r1 > 0 && r2 > r1 && s >= 10) ? "true" : "false" }')"
completed_query=$(first_at '^api .*/runs\?[^ ]*status=completed([&[:space:]]|$)')
taken=$(first_at "^later list taken at $ts")
last_list=$(last_at '^api .*/runs\?')
check "queries the completed runs of its branch after the second read, before later list taken" \
  "$([ "$completed_query" -gt "$read2" ] && [ "$taken" -gt "$completed_query" ] && echo true || echo false)"
check "prints later list taken once every list answered, and reads the head a third time after it" \
  "$([ "$taken" -gt "$last_list" ] && [ "$read3" -gt "$taken" ] && echo true || echo false)"
check "cancels only after the third read" "$([ "$(first_at '^api .*force-cancel')" -gt "$read3" ] && echo true || echo false)"
c1_holds() { all_true "$(succeeded)" "$(is "$(cancelled_runs)" "$(ids "$R1" "$R2")")"; }
# c1_lists_holds: each live status listed before the first head read and again after the second.
c1_lists_holds() {
  local read1 read2 live_status results=()
  read1=$(nth_at "$pulls_read" 1)
  read2=$(nth_at "$pulls_read" 2)
  for live_status in requested queued pending waiting in_progress; do
    results+=("$(listed_around "$live_status" "$read1" "$read2")")
  done
  all_true "${results[@]}"
}
check "negative control: the copy that lists in_progress alone fails C1" \
  "$(held "$(c1_holds)" "$(against_mutant in-progress-alone c1_holds cancel)")"
check "negative control: the copy that takes one list before its reads fails C1" \
  "$(held "$(c1_lists_holds)" "$(against_mutant one-list c1_lists_holds cancel)")"

echo "case: C2, an event at H beside a run at H in progress and one queued behind it, both created before: nothing is cancelled"
# Negative controls (the Trace's): the copy that cancels by event name cancels both runs, and the
# copy that spares a run with no reason line leaves both unnamed.
begin c2 "$H" reopened
reads "$H" "$H" "$H"
r1=$(a_run "$R1" "$H" in_progress "$(at -600)")
r2=$(a_run "$R2" "$H" pending "$(at -500)")
live 1 "$r1" "$r2"
live 2 "$r1" "$r2"
c2_holds() {
  all_true "$(succeeded)" "$(is "$(cancelled_runs)" "")" "$(listed_as "$R1" 'spared: .*same head')" \
    "$(listed_as "$R2" 'spared: .*same head')"
}
run_mode cancel
c2=$(c2_holds)
check "succeeds" "$(succeeded)"
check "cancels nothing" "$(is "$(cancelled_runs)" "")"
check "prints its own run, attempt, head and before (none on a reopen)" "$(identity)"
check "prints the three head reads and later list taken" "$(all_true "$(head_reads "$H" "$H" "$H")" "$(marker)")"
check "spares both runs at its own head, saying so" \
  "$(all_true "$(listed_as "$R1" 'spared: .*same head')" "$(listed_as "$R2" 'spared: .*same head')")"
check "negative control: the copy that cancels by event name fails C2" "$(held "$c2" "$(against cancel-by-event-name c2_holds cancel)")"
check "negative control: the copy that spares a run with no reason line fails C2" \
  "$(held "$c2" "$(against spared-without-reason c2_holds cancel)")"

echo "case: C3, the late run of an older head: an event at H whose run arrives after the run of the newer head H2, its reads giving H2, a fast-forward descendant of H and not its before: it cancels no run of the newer head, and force-cancels itself"
# Verification's c-same-head reads this case as its stand-in for an older head's event whose run
# arrives after a newer head's run. Negative control (the Trace's): the copy that cancels by event
# name, which cancels the H2 run, the pull request's current head.
begin c3 "$H" synchronize "$H0"
reads "$H2" "$H2" "$H2"
descends "$H" "$H2"
r1=$(a_run "$R1" "$H2" in_progress "$(at -600)")
live 1 "$r1"
live 2 "$r1"
c3_holds() {
  all_true "$(is "$(cancelled_runs)" "$(ids "$own")")" "$(listed_as "$R1" "spared: .*$H2")"
}
run_mode cancel
c3=$(c3_holds)
check "cancels no run of the newer head H2: force-cancels itself and nothing else" "$(is "$(cancelled_runs)" "$(ids "$own")")"
check "says so before it asks" "$(all_true "$(has_line '^this run: cancel( |$)')" "$(requested_in_order "$own" 1)")"
check "spares the H2 run, naming the head the reads give" "$(listed_as "$R1" "spared: .*$H2")"
check "prints its own run and the three head reads" "$(all_true "$(identity)" "$(head_reads "$H2" "$H2" "$H2")")"
check "negative control: the copy that cancels by event name fails C3" "$(held "$c3" "$(against cancel-by-event-name c3_holds cancel)")"

echo "case: C4, runs at H0 in progress of other pull requests: a fork's of the same branch name, and a closed pull request's of this branch created before this one: nothing is cancelled"
# Negative controls (the Trace's): the copy that cancels by event name cancels both, and the copy
# that spares a run with no reason line names neither.
begin c4 "$H" synchronize "$H0"
reads "$H" "$H" "$H"
r1=$(a_run "$R1" "$H0" in_progress "$(at -600)" 'pull_requests=[]' 'head_repository.full_name="JasonGross/legion"' \
  'head_repository.fork=true')
r2=$(a_run "$R2" "$H0" in_progress "$(at -9000)")
live 1 "$r1" "$r2"
live 2 "$r1" "$r2"
c4_holds() {
  all_true "$(succeeded)" "$(is "$(cancelled_runs)" "")" "$(listed_as "$R1" 'spared: .*not of this pull request')" \
    "$(listed_as "$R2" 'spared: .*not of this pull request')"
}
run_mode cancel
c4=$(c4_holds)
check "succeeds and cancels nothing" "$(all_true "$(succeeded)" "$(is "$(cancelled_runs)" "")")"
check "spares the fork's run, as not of this pull request" "$(listed_as "$R1" 'spared: .*not of this pull request')"
check "spares the closed pull request's run, as not of this pull request" "$(listed_as "$R2" 'spared: .*not of this pull request')"
check "negative control: the copy that cancels by event name fails C4" "$(held "$c4" "$(against cancel-by-event-name c4_holds cancel)")"
check "negative control: the copy that spares a run with no reason line fails C4" \
  "$(held "$c4" "$(against spared-without-reason c4_holds cancel)")"

echo "case: C5, a workflow_dispatch request on the branch at H0, in progress: nothing is cancelled"
# Negative control: a copy that lists the branch's runs of every event, and cancels the request.
begin c5 "$H" synchronize "$H0"
reads "$H" "$H" "$H"
r1=$(a_run "$R1" "$H0" in_progress "$(at -600)" 'event="workflow_dispatch"')
live 1 "$r1"
live 2 "$r1"
run_mode cancel
check "succeeds and cancels nothing" "$(all_true "$(succeeded)" "$(is "$(cancelled_runs)" "")")"
check "prints its three head reads and later list taken" "$(all_true "$(head_reads "$H" "$H" "$H")" "$(marker)")"
check "negative control: the copy that lists the branch's runs of every event fails C5" \
  "$(held "$(quiet_holds)" "$(against_mutant every-event quiet_holds cancel)")"

echo "case: C6, the second head read refused at every attempt: nothing is cancelled, and the step fails naming the read"
# Negative control: a copy that reads a refused read as agreeing, and cancels the H0 run.
begin c6 "$H" synchronize "$H0"
reads "$H" refused "$H"
r1=$(a_run "$R1" "$H0" in_progress "$(at -600)")
live 1 "$r1"
live 2 "$r1"
run_mode cancel
check "fails" "$(failed)"
check "cancels nothing" "$(is "$(cancelled_runs)" "")"
check "names the refused read in an error" "$(has_line '^::error( [^:]*)?::.*head read 2')"
check "prints the first read, and the second as refused" "$(all_true "$(head_reads "$H")" "$(has_line '^head read 2: refused( |$)')")"
c6_holds() { all_true "$(failed)" "$(is "$(cancelled_runs)" "")"; }
check "negative control: the copy that reads a refused read as agreeing fails C6" \
  "$(held "$(c6_holds)" "$(against_mutant refused-read-agrees c6_holds cancel)")"

echo "case: C7, a run at H0 created before, whose cancel GitHub answers 409: a notice, its line reads ended before the cancel (409), and the step succeeds"
# Negative control: a copy that fails the step on every refused cancel, a 409 among them.
begin c7 "$H" synchronize "$H0"
reads "$H" "$H" "$H"
cancel_answer "$R1" cancel-409.http
r1=$(a_run "$R1" "$H0" in_progress "$(at -600)")
live 1 "$r1"
live 2 "$r1"
run_mode cancel
check "succeeds" "$(succeeded)"
check "asks to cancel the H0 run, and nothing else" "$(is "$(cancelled_runs)" "$(ids "$R1")")"
check "its request before the call, its answer after" "$(requested_in_order "$R1" 1)"
check "its answer reads ended before the cancel (409)" "$(answered "$R1" '409.*ended before the cancel \(409\)')"
check "and a notice names it" "$(annotation notice "$R1" 'ended before the cancel \(409\)')"
check "no error" "$(no_errors)"
check "negative control: the copy that fails the step on a 409 fails C7" \
  "$(held "$(succeeded)" "$(against_mutant fail-on-409 succeeded cancel)")"

echo "case: C8, runs at H0 and H1 created before, the first cancel answering 500 at every attempt, the second 202: it tries both and fails naming the refused one"
# Negative control (the Trace's): the copy that ends success on a refused cancel.
begin c8 "$H" synchronize "$H0"
reads "$H" "$H" "$H"
cancel_answer "$R1" cancel-500.http
r1=$(a_run "$R1" "$H0" in_progress "$(at -700)")
r2=$(a_run "$R2" "$H1" in_progress "$(at -600)")
live 1 "$r1" "$r2"
live 2 "$r1" "$r2"
c8_holds() {
  all_true "$(failed)" "$(is "$(cancelled_runs)" "$(ids "$R1" "$R2")")" "$(annotation error "$R1")"
}
run_mode cancel
c8=$(c8_holds)
check "tries both cancels" "$(is "$(cancelled_runs)" "$(ids "$R1" "$R2")")"
check "fails" "$(failed)"
check "names the refused run in an error, and not the cancelled one" \
  "$(all_true "$(annotation error "$R1")" "$([ "$(annotation error "$R2")" = false ] && echo true || echo false)")"
check "the answer lines: 500 for H0's run, 202 cancelled for H1's" \
  "$(all_true "$(answered "$R1" 500)" "$(answered "$R2" '202.*cancelled')")"
check "negative control: the copy that ends success on a refused cancel fails C8" \
  "$(held "$c8" "$(against success-on-refused-cancel c8_holds cancel)")"

echo "case: C9, H with before H0, the reads stale at H0 (an ancestor of H), no other run: nothing is cancelled, itself included"
# Negative control: a copy that cancels itself whenever the reads give another head than its own.
begin c9 "$H" synchronize "$H0"
reads "$H0" "$H0" "$H0"
descends "$H0" "$H"
run_mode cancel
check "succeeds and cancels nothing, not itself" "$(all_true "$(succeeded)" "$(is "$(cancelled_runs)" "")")"
check "spares itself, with a reason" "$(has_line '^this run: spared: [^ ]')"
check "prints its own run and the three head reads" "$(all_true "$(identity)" "$(head_reads "$H0" "$H0" "$H0")")"
check "negative control: the copy that cancels itself whenever the reads give another head fails C9" \
  "$(held "$(quiet_holds)" "$(against_mutant self-cancel-any-head quiet_holds cancel)")"

echo "case: C10, reads H, H2, H2, which disagree, beside a run at H0 in progress: nothing is cancelled, a notice, success"
# Negative control: a copy that trusts the last two reads, or any two that agree, and cancels the
# H0 run.
begin c10 "$H" synchronize "$H0"
reads "$H" "$H2" "$H2"
descends "$H" "$H2"
r1=$(a_run "$R1" "$H0" in_progress "$(at -600)")
live 1 "$r1"
live 2 "$r1"
run_mode cancel
check "succeeds and cancels nothing" "$(all_true "$(succeeded)" "$(is "$(cancelled_runs)" "")")"
check "a notice says the reads disagree" "$(has_line '^::notice( [^:]*)?::.*reads disagree')"
check "spares the H0 run, as the reads disagree" "$(listed_as "$R1" 'spared: .*reads disagree')"
check "prints the three head reads" "$(head_reads "$H" "$H2" "$H2")"
check "negative control: the copy that trusts the last two reads fails C10" \
  "$(held "$(quiet_holds)" "$(against_mutant last-two-reads quiet_holds cancel)")"

echo "case: C11, a fork's pull request (read-only token), a run at H0 created before: GitHub refuses the cancel, a warning, success"
# Negative control: a copy that fails the step on every 403, the fork's among them.
fork=true pr_number=2653 pr_branch=dispatch/artifact-comments pr_repo=JasonGross/legion
Hf=7837abb79bf34b4bad9ef886b8fe742e32dbc562
Hf0=d4c7fc90d346c7e28f102ddba0295feae16bd4fd
begin c11 "$Hf" synchronize "$Hf0"
reads "$Hf" "$Hf" "$Hf"
cancel_answer "$R1" cancel-403.http
r1=$(a_run "$R1" "$Hf0" in_progress "$(at -600)")
live 1 "$r1"
live 2 "$r1"
run_mode cancel
same_repository_pull
check "succeeds" "$(succeeded)"
check "asks to cancel the older head's run" "$(is "$(cancelled_runs)" "$(ids "$R1")")"
check "a warning names the refused run" "$(annotation warning "$R1")"
check "no error" "$(no_errors)"
check "its answer line reads 403" "$(answered "$R1" 403)"
c11_holds() { all_true "$(succeeded)" "$(no_errors)"; }
check "negative control: the copy that fails the step on every 403 fails C11" \
  "$(held "$(c11_holds)" "$(against_mutant fail-on-fork-403 c11_holds cancel)")"

echo "case: C12, a push back to H0 (before H, H0 an ancestor of H), the reads at H0, a run at H created before: the H run is force-cancelled"
# Negative control: a copy that cancels only runs of an ancestor of its own head, and spares the H
# run, a descendant.
begin c12 "$H0" synchronize "$H"
reads "$H0" "$H0" "$H0"
descends "$H0" "$H"
r1=$(a_run "$R1" "$H" in_progress "$(at -600)")
live 1 "$r1"
live 2 "$r1"
run_mode cancel
check "succeeds" "$(succeeded)"
check "force-cancels the H run, and nothing else" "$(is "$(cancelled_runs)" "$(ids "$R1")")"
check "its line, request and answer" \
  "$(all_true "$(listed_as "$R1" cancel)" "$(requested_in_order "$R1" 1)" "$(answered "$R1" '202.*cancelled')")"
check "negative control: the copy that cancels only runs of an ancestor of its head fails C12" \
  "$(held "$(cancels_r1_holds)" "$(against_mutant ancestors-only cancels_r1_holds cancel)")"

echo "case: C13, a run at H3, a descendant of H, created after this run: nothing is cancelled"
# Negative controls (the Trace's): the copy that cancels by event name cancels the newer run, and
# the copy that spares a run with no reason line leaves it unnamed.
begin c13 "$H" synchronize "$H0"
reads "$H" "$H" "$H"
descends "$H" "$H3"
r1=$(a_run "$R1" "$H3" in_progress "$(at -100)")
live 1 "$r1"
live 2 "$r1"
c13_holds() { all_true "$(succeeded)" "$(is "$(cancelled_runs)" "")" "$(listed_as "$R1" 'spared: .*created after')"; }
run_mode cancel
c13=$(c13_holds)
check "succeeds and cancels nothing" "$(all_true "$(succeeded)" "$(is "$(cancelled_runs)" "")")"
check "spares the H3 run, as created after this run" "$(listed_as "$R1" 'spared: .*created after')"
check "negative control: the copy that cancels by event name fails C13" "$(held "$c13" "$(against cancel-by-event-name c13_holds cancel)")"
check "negative control: the copy that spares a run with no reason line fails C13" \
  "$(held "$c13" "$(against spared-without-reason c13_holds cancel)")"

echo "case: C14, H with before H0, the reads stale at H0, a run at H0 created before: nothing is cancelled, itself included (departure 6)"
# Negative control: a copy that cancels every run not at its own head while the reads give another
# (cancels the H0 run).
begin c14 "$H" synchronize "$H0"
reads "$H0" "$H0" "$H0"
descends "$H0" "$H"
r1=$(a_run "$R1" "$H0" in_progress "$(at -600)")
live 1 "$r1"
live 2 "$r1"
run_mode cancel
check "succeeds and cancels nothing, not itself" "$(all_true "$(succeeded)" "$(is "$(cancelled_runs)" "")")"
check "spares the H0 run, naming the head the reads give" "$(listed_as "$R1" "spared: .*$H0")"
check "spares itself, with a reason" "$(has_line '^this run: spared: [^ ]')"
check "negative control: the copy that cancels every run not at its head while the reads give another fails C14" \
  "$(held "$(quiet_holds)" "$(against_mutant cancel-while-reads-elsewhere quiet_holds cancel)")"

echo "case: C15, H', a rebase of H (before H), the reads stale at H, a run at H created before: nothing is cancelled, itself included (departure 6)"
# Negative control: a copy that cancels itself on a head that is no descendant of its own (here the
# reads give its before).
begin c15 "$Hr" synchronize "$H"
reads "$H" "$H" "$H"
diverge "$Hr" "$H"
r1=$(a_run "$R1" "$H" in_progress "$(at -600)")
live 1 "$r1"
live 2 "$r1"
run_mode cancel
check "succeeds and cancels nothing, not itself" "$(all_true "$(succeeded)" "$(is "$(cancelled_runs)" "")")"
check "spares the H run, naming the head the reads give" "$(listed_as "$R1" "spared: .*$H")"
check "spares itself, with a reason" "$(has_line '^this run: spared: [^ ]')"
check "negative control: the copy that cancels itself on a head that is no descendant of its own fails C15" \
  "$(held "$(quiet_holds)" "$(against_mutant self-cancel-any-head quiet_holds cancel)")"

echo "case: C16, a push back to H0 (before H), the reads stale at H, a descendant of H0: nothing is cancelled, itself included, as H is its before (departure 6)"
# Negative control: a copy that cancels itself for any fast-forward descendant the reads give,
# its before among them.
begin c16 "$H0" synchronize "$H"
reads "$H" "$H" "$H"
descends "$H0" "$H"
r1=$(a_run "$R1" "$H" in_progress "$(at -600)")
live 1 "$r1"
live 2 "$r1"
run_mode cancel
check "succeeds and cancels nothing, not itself" "$(all_true "$(succeeded)" "$(is "$(cancelled_runs)" "")")"
check "spares itself, as the reads give its before" "$(has_line '^this run: spared: .*before')"
check "spares the H run, naming the head the reads give" "$(listed_as "$R1" "spared: .*$H")"
check "negative control: the copy that cancels itself for its before fails C16" \
  "$(held "$(quiet_holds)" "$(against_mutant no-before quiet_holds cancel)")"

echo "case: C17, a run at H', a rebase of H, created after this run and before its list: nothing is cancelled"
# Negative control: a copy that cancels every run of another head, whenever it was created.
begin c17 "$H" synchronize "$H0"
reads "$H" "$H" "$H"
diverge "$H" "$Hr"
r1=$(a_run "$R1" "$Hr" in_progress "$(at -200)")
live 1 "$r1"
live 2 "$r1"
run_mode cancel
check "succeeds and cancels nothing" "$(all_true "$(succeeded)" "$(is "$(cancelled_runs)" "")")"
check "spares the H' run, as created after this run" "$(listed_as "$R1" 'spared: .*created after')"
check "negative control: the copy that cancels every run of another head, whenever it was created, fails C17" \
  "$(held "$(quiet_holds)" "$(against_mutant cancel-created-after quiet_holds cancel)")"

echo "case: C18, reads H, H, H' (a force push between the second and the third), a run at H' created after and one at H0 created before: nothing is cancelled, a notice"
# Negative control: a copy that decides on the first two reads alone, and cancels the H0 run.
begin c18 "$H" synchronize "$H0"
reads "$H" "$H" "$Hr"
diverge "$H" "$Hr"
r1=$(a_run "$R1" "$Hr" in_progress "$(at -100)")
r2=$(a_run "$R2" "$H0" in_progress "$(at -600)")
live 1 "$r2"
live 2 "$r1" "$r2"
run_mode cancel
check "succeeds and cancels nothing" "$(all_true "$(succeeded)" "$(is "$(cancelled_runs)" "")")"
check "a notice says the reads disagree" "$(has_line '^::notice( [^:]*)?::.*reads disagree')"
check "spares the H0 run, as the reads disagree" "$(listed_as "$R2" 'spared: .*reads disagree')"
check "names the H' run with a reason" "$(listed_as "$R1" 'spared: [^ ].*')"
check "prints the three head reads" "$(head_reads "$H" "$H" "$Hr")"
check "negative control: the copy that decides on the first two reads alone fails C18" \
  "$(held "$(quiet_holds)" "$(against_mutant first-two-reads quiet_holds cancel)")"

for listed in listed unlisted; do
  echo "case: C19 ($listed), a push back to H0 (before H), the reads at H0, a run at H (a late event) created after this run: nothing is cancelled (departure 6, ordering (i))"
  # Negative control: a copy that cancels every run of another head it lists, whenever it was
  # created (cancels the H run when it is listed).
  begin "c19-$listed" "$H0" synchronize "$H"
  reads "$H0" "$H0" "$H0"
  descends "$H0" "$H"
  r1=$(a_run "$R1" "$H" in_progress "$(at -200)")
  put "$r1"
  if [ "$listed" = listed ]; then
    live 2 "$r1"
  fi
  run_mode cancel
  check "succeeds and cancels nothing" "$(all_true "$(succeeded)" "$(is "$(cancelled_runs)" "")")"
  if [ "$listed" = listed ]; then
    check "spares the H run, as created after this run" "$(listed_as "$R1" 'spared: .*created after')"
    check "negative control: the copy that cancels every run of another head it lists, whenever it was created, fails C19" \
      "$(held "$(quiet_holds)" "$(against_mutant cancel-created-after quiet_holds cancel)")"
  else
    check "prints its three head reads and later list taken" "$(all_true "$(head_reads "$H0" "$H0" "$H0")" "$(marker)")"
  fi
done

echo "case: C20, H with before Hp (C19's late event), the reads at H0, an ancestor of H and not its before, a run at H0 created before: nothing is cancelled, itself included (departure 6)"
# Negative control: a copy that cancels itself whenever the reads give another head than its own
# and its before (H0 is an ancestor, no newer head).
begin c20 "$H" synchronize "$Hp"
reads "$H0" "$H0" "$H0"
descends "$H0" "$H"
r1=$(a_run "$R1" "$H0" in_progress "$(at -600)")
live 1 "$r1"
live 2 "$r1"
run_mode cancel
check "succeeds and cancels nothing, not itself" "$(all_true "$(succeeded)" "$(is "$(cancelled_runs)" "")")"
check "spares itself, as the reads give no fast-forward descendant of its head" "$(has_line '^this run: spared: .*fast-forward')"
check "spares the H0 run, naming the head the reads give" "$(listed_as "$R1" "spared: .*$H0")"
check "negative control: the copy that cancels itself whenever the reads give another head than its own and its before fails C20" \
  "$(held "$(quiet_holds)" "$(against_mutant no-compare quiet_holds cancel)")"

echo "case: C21, H with before Hp, a late event after a rebase, the reads at H' (diverged from H), a run at H' created before: nothing is cancelled, itself included (departure 6)"
# Negative control: a copy that reads any other head than its before as newer, and cancels itself.
begin c21 "$H" synchronize "$Hp"
reads "$Hr" "$Hr" "$Hr"
diverge "$H" "$Hr"
r1=$(a_run "$R1" "$Hr" in_progress "$(at -600)")
live 1 "$r1"
live 2 "$r1"
run_mode cancel
check "succeeds and cancels nothing, not itself" "$(all_true "$(succeeded)" "$(is "$(cancelled_runs)" "")")"
check "spares itself, as the reads give no fast-forward descendant of its head" "$(has_line '^this run: spared: .*fast-forward')"
check "spares the H' run, naming the head the reads give" "$(listed_as "$R1" "spared: .*$Hr")"
check "negative control: the copy that reads any other head than its before as newer fails C21" \
  "$(held "$(quiet_holds)" "$(against_mutant no-compare quiet_holds cancel)")"

echo "case: C22, a run at H0 created before this run and re-run (attempt 2, started after this run) while it lists: force-cancelled, as the run it re-runs"
# Negative control: a copy that orders runs by run_started_at, which a re-run resets, and spares the
# re-run as created after.
begin c22 "$H" synchronize "$H0"
reads "$H" "$H" "$H"
r1=$(a_run "$R1" "$H0" in_progress "$(at -900)" 'run_attempt=2' "run_started_at=\"$(at -100)\"" "updated_at=\"$(at -100)\"")
live 1 "$r1"
live 2 "$r1"
run_mode cancel
check "succeeds" "$(succeeded)"
check "force-cancels the re-run H0 run" "$(is "$(cancelled_runs)" "$(ids "$R1")")"
check "its line names attempt 2, and its request asks for attempt 2" "$(all_true "$(listed_as "$R1" cancel)" "$(requested_in_order "$R1" 2)")"
check "negative control: the copy that orders runs by run_started_at fails C22" \
  "$(held "$(cancels_r1_holds)" "$(against_mutant by-start-time cancels_r1_holds cancel)")"

echo "case: C23, a re-run (attempt 2) of H after the head moved on, the reads at H2, a descendant of H and not its before, a run at H2 created before: nothing is cancelled, itself included (decision 5)"
# Negative control: a copy that cancels itself on any attempt.
begin c23 "$H" synchronize "$H0" 2
reads "$H2" "$H2" "$H2"
descends "$H" "$H2"
r1=$(a_run "$R1" "$H2" in_progress "$(at -600)")
live 1 "$r1"
live 2 "$r1"
run_mode cancel
check "succeeds and cancels nothing, not itself" "$(all_true "$(succeeded)" "$(is "$(cancelled_runs)" "")")"
check "prints its attempt 2" "$(identity)"
check "spares itself, as a re-run" "$(has_line '^this run: spared: .*re-run')"
check "spares the H2 run, naming the head the reads give" "$(listed_as "$R1" "spared: .*$H2")"
check "negative control: the copy that cancels itself on any attempt fails C23" \
  "$(held "$(quiet_holds)" "$(against_mutant any-attempt quiet_holds cancel)")"

echo "case: C24, H' (before H) while the pull request goes back to H, the first H run's step not started and a second H run queued: nothing is cancelled by either run (departure 6, ordering (ii))"
# This run at H' reads H x3, its before (as C15 or C16); the first H run's step then reads H x3 and
# spares this run, created after it. Negative control: a copy that cancels every run of another
# head it lists, which the first H run's step would make of this H' run.
first_h=47600000003
begin c24 "$Hr" synchronize "$H"
reads "$H" "$H" "$H"
diverge "$Hr" "$H"
r1=$(a_run "$first_h" "$H" in_progress "$(at -600)")
r2=$(a_run "$R2" "$H" pending "$(at -200)")
live 1 "$r1" "$r2"
live 2 "$r1" "$r2"
run_mode cancel
check "this H' run: succeeds and cancels nothing, not itself" "$(all_true "$(succeeded)" "$(is "$(cancelled_runs)" "")")"
check "this H' run: spares itself, as the reads give its before" "$(has_line '^this run: spared: .*before')"
saved_own=$own
own=$first_h own_age=600
begin c24-first "$H" synchronize "$H0"
reads "$H" "$H" "$H"
diverge "$Hr" "$H"
hr_run=$(a_run "$saved_own" "$Hr" in_progress "$(at -300)")
r2=$(a_run "$R2" "$H" pending "$(at -200)")
live 1 "$hr_run" "$r2"
live 2 "$hr_run" "$r2"
run_mode cancel
c24_first=$(quiet_holds)
c24_first_control=$(against_mutant cancel-created-after quiet_holds cancel)
own=$saved_own own_age=300
check "the first H run: succeeds and cancels nothing" "$(all_true "$(succeeded)" "$(is "$(cancelled_runs)" "")")"
check "the first H run: spares the H' run, as created after it" "$(listed_as "$saved_own" 'spared: .*created after')"
check "the first H run: names the second H run with a reason" "$(listed_as "$R2" 'spared: [^ ].*')"
check "negative control: the copy that cancels every run of another head it lists fails the first H run of C24" \
  "$(held "$c24_first" "$c24_first_control")"

echo "case: C25, a branch pull request, a run at H0 created before whose cancel GitHub refuses 403 (a missing grant), and one at H1 it cancels: it tries every cancel and fails naming the refused run"
# Negative control (the Trace's): the copy that ends success on a refused cancel.
begin c25 "$H" synchronize "$H0"
reads "$H" "$H" "$H"
cancel_answer "$R1" cancel-403.http
r1=$(a_run "$R1" "$H0" in_progress "$(at -700)")
r2=$(a_run "$R2" "$H1" in_progress "$(at -600)")
live 1 "$r1" "$r2"
live 2 "$r1" "$r2"
c25_holds() {
  all_true "$(failed)" "$(is "$(cancelled_runs)" "$(ids "$R1" "$R2")")" "$(annotation error "$R1")"
}
run_mode cancel
c25=$(c25_holds)
check "tries every cancel" "$(is "$(cancelled_runs)" "$(ids "$R1" "$R2")")"
check "fails" "$(failed)"
check "names the refused run in an error, not as a warning" \
  "$(all_true "$(annotation error "$R1")" "$([ "$(annotation warning "$R1")" = false ] && echo true || echo false)")"
check "its answer line reads 403" "$(answered "$R1" 403)"
check "negative control: the copy that ends success on a refused cancel fails C25" \
  "$(held "$c25" "$(against success-on-refused-cancel c25_holds cancel)")"

echo "case: C26, a run at H0 created before, in the first list, missing from the later list, completed: force-cancelled, GitHub answers 409, its line reads ended before the cancel (409) after the answer"
# Negative control: a copy that decides on the later list alone, and spares the run with no line.
begin c26 "$H" synchronize "$H0"
reads "$H" "$H" "$H"
cancel_answer "$R1" cancel-409.http
r1=$(a_run "$R1" "$H0" in_progress "$(at -600)")
live 1 "$r1"
completed_answer "$(a_run "$R1" "$H0" completed "$(at -600)" 'conclusion="failure"' "updated_at=\"$(at -10)\"")"
run_mode cancel
check "succeeds" "$(succeeded)"
check "force-cancels it" "$(is "$(cancelled_runs)" "$(ids "$R1")")"
check "its request before the call, its answer after" "$(requested_in_order "$R1" 1)"
check "its answer reads ended before the cancel (409)" "$(answered "$R1" '409.*ended before the cancel \(409\)')"
check "negative control: the copy that decides on the later list alone fails C26" \
  "$(held "$(cancels_r1_holds)" "$(against_mutant later-list-alone cancels_r1_holds cancel)")"

echo "case: C27, one run at H0 created before, held by its group in each of pending, waiting, requested and queued: force-cancelled in each"
# Negative control: a copy that lists in_progress and queued alone, and never sees the run in the
# other three.
for held_status in pending waiting requested queued; do
  begin "c27-$held_status" "$H" synchronize "$H0"
  reads "$H" "$H" "$H"
  r1=$(a_run "$R1" "$H0" "$held_status" "$(at -600)")
  live 1 "$r1"
  live 2 "$r1"
  run_mode cancel
  check "$held_status: succeeds and force-cancels it" "$(all_true "$(succeeded)" "$(is "$(cancelled_runs)" "$(ids "$R1")")")"
  check "$held_status: its line, request and answer" "$(all_true "$(listed_as "$R1" cancel)" "$(requested_in_order "$R1" 1)")"
  if [ "$held_status" != queued ]; then
    check "$held_status: negative control: the copy that lists in_progress and queued alone fails C27" \
      "$(held "$(cancels_r1_holds)" "$(against_mutant in-progress-and-queued cancels_r1_holds cancel)")"
  fi
done

echo "case: C28, a run at H0 created before, completed between the step's start and its first list: nothing is cancelled; later list taken, then its line ended before the cancel"
# The completed answer also holds a run of the branch that ended an hour before the step, which is
# none of its lists (updated_at before the start less sixty seconds). Negative control: a copy that
# force-cancels a run the completed answer alone holds.
begin c28 "$H" synchronize "$H0"
reads "$H" "$H" "$H"
r1=$(a_run "$R1" "$H0" completed "$(at -600)" 'conclusion="failure"' "updated_at=\"$(at -20)\"")
r2=$(a_run "$R2" "$Hp" completed "$(at -5400)" 'conclusion="failure"' "updated_at=\"$(at -3600)\"")
completed_answer "$r1" "$r2"
run_mode cancel
check "succeeds and cancels nothing" "$(all_true "$(succeeded)" "$(is "$(cancelled_runs)" "")")"
check "its line reads ended before the cancel" "$(listed_as "$R1" 'ended before the cancel')"
check "after later list taken" \
  "$(before_in "^later list taken at $ts" "^run $R1 attempt [0-9]+ head [0-9a-f]{40} created [^ ]+: ended before the cancel")"
check "and no line of the run that ended an hour before the step" "$(is "$(has_line "^run $R2 ")" false)"
check "negative control: the copy that force-cancels a run the completed answer alone holds fails C28" \
  "$(held "$(quiet_holds)" "$(against_mutant cancel-ended quiet_holds cancel)")"

echo "case: C29, a run at H0 created before, in the first list, missing from the later list (a list that lags), still in progress: force-cancelled, GitHub answers 202, its line reads cancelled"
# Negative control: a copy that decides on the later list alone, and spares the run with no line.
begin c29 "$H" synchronize "$H0"
reads "$H" "$H" "$H"
r1=$(a_run "$R1" "$H0" in_progress "$(at -600)")
live 1 "$r1"
run_mode cancel
check "succeeds" "$(succeeded)"
check "force-cancels it" "$(is "$(cancelled_runs)" "$(ids "$R1")")"
check "its line decides cancel, and its answer reads 202 cancelled" \
  "$(all_true "$(listed_as "$R1" cancel)" "$(answered "$R1" '202.*cancelled')" "$(requested_in_order "$R1" 1)")"
check "negative control: the copy that decides on the later list alone fails C29" \
  "$(held "$(cancels_r1_holds)" "$(against_mutant later-list-alone cancels_r1_holds cancel)")"

# Mode same-head: the changes job's read of the runs at this run's head.
other=47562656293

echo "case: S1, a run at H that completed failure, its lint ended success: same_head_run is that run, with a notice"
# Negative control: a copy that reads only runs in progress, and misses a completed one.
begin_same s1
at_head "$(a_run "$other" "$H" completed "$(at -900)" 'conclusion="failure"')"
jobs_of "$other" jobs-ready.json
run_mode same-head
check "succeeds" "$(succeeded)"
check "writes same_head_run=$other" "$(is "$(skip_written)" "$other")"
check "a notice names that run" "$(annotation notice "$other")"
want_skip=$other
check "negative control: the copy that reads only runs in progress fails S1" \
  "$(held "$(skips_holds)" "$(against_mutant live-runs-alone skips_holds same-head)")"

echo "case: S2, a run at H that did no work: changes and every work job skipped, completed failure: no skip"
# jobs-draft.json, a draft's run of the router before #7520, which held a draft's work back (on
# #7520's layout a draft's run does the work: the draft-and-ready case below). Negative control: a
# copy that counts a completed run by its conclusion alone.
begin_same s2
at_head "$(a_run "$other" "$H" completed "$(at -900)" 'conclusion="failure"')"
jobs_of "$other" jobs-draft.json
run_mode same-head
check "succeeds and writes no same_head_run" "$(all_true "$(succeeded)" "$(is "$(skip_written)" "")")"
check "negative control: the copy that counts a completed run by its conclusion alone fails S2" \
  "$(held "$(no_skip_holds)" "$(against_mutant completed-by-conclusion no_skip_holds same-head)")"

echo "case: S3, a run at H that ended cancelled (a close): no skip"
# Negative control (the Trace's): the script over the same answers with that run's cancelled read as
# failure, as a copy that counts a cancelled run reads them; its cancelled priority-conflicts then
# reads as a work job that did not end skipped. Its changes, cancelled in the capture, is read as
# success, as before the close, so the control holds against a script that counts no run whose
# changes did not succeed (the changes-fault row below).
begin_same s3
at_head "$(a_run "$other" "$H" completed "$(at -900)" 'conclusion="cancelled"')"
jobs_of "$other" jobs-cancelled.json
run_mode same-head
s3=$(no_skip_holds)
check "succeeds and writes no same_head_run" "$s3"
sed -i 's/"cancelled"/"failure"/g' "$c/lists/head.jsonl" "$c/answers/jobs-$other.json" "$c/answers/run-$other.json"
jq 'map(if .name == "changes" then .conclusion = "success" else . end)' "$c/answers/jobs-$other.json" > "$c/jobs-s3.json"
mv "$c/jobs-s3.json" "$c/answers/jobs-$other.json"
run_mode same-head
check "negative control: a copy that counts a cancelled run fails S3" "$(held "$s3" "$(no_skip_holds)")"

echo "case: S4, a run at H whose changes succeeded and whose work jobs were all skipped (a skip run): no skip"
# Negative control: a copy that counts a run whose changes succeeded.
begin_same s4
at_head "$(a_run "$other" "$H" completed "$(at -900)")"
jobs_of "$other" jobs-skip.json
run_mode same-head
check "succeeds and writes no same_head_run" "$(all_true "$(succeeded)" "$(is "$(skip_written)" "")")"
check "negative control: the copy that counts a run whose changes succeeded fails S4" \
  "$(held "$(no_skip_holds)" "$(against_mutant changes-succeeded no_skip_holds same-head)")"

echo "case: S5, a run at H created before this one, in progress, its changes not completed: same_head_run is that run, with a notice"
# Negative control: a copy that counts only work jobs that ended, and misses a run still in changes.
begin_same s5
at_head "$(a_run "$other" "$H" in_progress "$(at -900)")"
jobs_of "$other" jobs-ready.json \
  '[.[] | select(.name == "changes") | .status = "in_progress" | .conclusion = null | .completed_at = null]'
run_mode same-head
check "succeeds" "$(succeeded)"
check "writes same_head_run=$other" "$(is "$(skip_written)" "$other")"
check "a notice names that run" "$(annotation notice "$other")"
want_skip=$other
check "negative control: the copy that counts only work jobs that ended fails S5" \
  "$(held "$(skips_holds)" "$(against_mutant ended-work-alone skips_holds same-head)")"

# The warning a refused read of the runs at H prints, word for word.
refused_warning="^::warning title=same-head read refused::GitHub refused the read of this pull request's runs at $H, so this run does its work\$"
# refused_holds: the step succeeds, writes no same_head_run, and warns, word for word.
refused_holds() { all_true "$(no_skip_holds)" "$(has_line "$refused_warning")"; }

echo "case: S6, the read of the runs at H refused at every attempt: no skip, the warning titled same-head read refused, and the step succeeds"
# Negative controls (the Trace's): the copy that writes same_head_run, and the copy that fails the
# step, on a refused read.
begin_same s6
rm -f "$c/lists/head.jsonl"
: > "$c/answers/head.refused"
run_mode same-head
s6=$(refused_holds)
check "succeeds" "$(succeeded)"
check "writes no same_head_run" "$(is "$(skip_written)" "")"
check "warns, word for word" "$(has_line "$refused_warning")"
check "negative control: the copy that writes same_head_run on a refused read fails S6" \
  "$(held "$s6" "$(against skip-on-refused-read refused_holds same-head)")"
check "negative control: the copy that fails the step on a refused read fails S6" \
  "$(held "$s6" "$(against fail-on-refused-read refused_holds same-head)")"

echo "case: S7, a completed run at H whose work jobs ran, of a closed pull request of the same branch created before this one, listed under this pull request's number: no skip"
# Negative control: a copy without the bound of the pull request's created_at.
begin_same s7
at_head "$(a_run "$other" "$H" completed "$(at -9000)" 'conclusion="failure"')"
jobs_of "$other" jobs-ready.json
run_mode same-head
check "succeeds and writes no same_head_run" "$(all_true "$(succeeded)" "$(is "$(skip_written)" "")")"
check "negative control: the copy without the bound of the pull request's created_at fails S7" \
  "$(held "$(no_skip_holds)" "$(against_mutant no-created-bound no_skip_holds same-head)")"

for queued in none changes; do
  echo "case: S8 ($queued), a run at H created after this one, queued behind it in its group: no skip"
  # Negative control: a copy that counts a run whose changes has not completed whenever it was
  # created.
  begin_same "s8-$queued"
  at_head "$(a_run "$other" "$H" pending "$(at -100)")"
  if [ "$queued" = none ]; then
    jobs_of "$other" jobs-ready.json '[]'
  else
    jobs_of "$other" jobs-ready.json \
      '[.[] | select(.name == "changes") | .status = "queued" | .conclusion = null | .started_at = null | .completed_at = null | .steps = []]'
  fi
  run_mode same-head
  check "succeeds and writes no same_head_run" "$(all_true "$(succeeded)" "$(is "$(skip_written)" "")")"
  check "negative control: the copy that counts a run whose changes has not completed whenever it was created fails S8 ($queued)" \
    "$(held "$(no_skip_holds)" "$(against_mutant queued-whenever-created no_skip_holds same-head)")"
done

# The rows of INFRA-7843's same-head table (its plan, "Same-head state and events") that the cases
# above leave out, each with its control run.

echo "case: S2 (a live verdict), a run at H that did no work, still in progress while its verdict runs: no skip"
# Its changes and every work job skipped, and its ci-ok in progress: jobs-draft.json with ci-ok
# live. The capture is a draft's run of the router before #7520, which held a draft's work back; on
# #7520's layout a draft's run does the work (the next case), so this run stands for any run at the
# head that did none, a skip run among them, whose verdict job still runs. Negative control: a copy
# that counts a job still running as work, the live ci-ok among them.
begin_same s2-live
at_head "$(a_run "$other" "$H" in_progress "$(at -900)")"
jobs_of "$other" jobs-draft.json \
  'map(if .name == "ci-ok" then .status = "in_progress" | .conclusion = null | .completed_at = null else . end)'
run_mode same-head
s2_live=$(no_skip_holds)
check "succeeds and writes no same_head_run" "$s2_live"
check "negative control: the copy that counts a running job as work fails S2 (a live verdict)" \
  "$(held "$s2_live" "$(against_mutant live-job-counts no_skip_holds same-head)")"

echo "case: the draft-and-ready case (Decision 47): the ready_for_review run at H after the draft's run at H, which ran the work, while the draft run's verdict still runs and after it ended: same_head_run is the draft's run"
# On #7520's layout a draft's push runs the work, and its pr-title skips (the draft term of
# Decision 41); marking the draft ready with no push is a same-head event, whose run starts no work
# job and whose ci-ok takes the draft run's verdict (ci-ok.test.sh holds that verdict, and
# ci-run-expressions.test.ts which jobs each run starts). The draft run's jobs are jobs-ready.json's,
# its lint / lint ended success, with pr-title skipped, first with its ci-ok in progress, then with
# the run completed. Negative controls, each a ready run that runs the work a second time: a copy
# that reads completed runs alone, and one that takes a run whose verdict still runs for no work,
# both of which miss the live draft run; and the copy of S1 that reads only runs in progress, which
# misses the ended one.
draft_jobs='map(if .name == "pr-title" then .conclusion = "skipped" | .steps = [] | .runner_id = null
  | .runner_name = null | .runner_group_id = null | .runner_group_name = null | .started_at = .created_at
  | .completed_at = .created_at else . end)'
begin s-ready-live "$H" ready_for_review
at_head "$self"
reads "$H"
at_head "$(a_run "$other" "$H" in_progress "$(at -900)")"
jobs_of "$other" jobs-ready.json \
  "$draft_jobs"' | map(if .name == "ci-ok" then .status = "in_progress" | .conclusion = null | .completed_at = null else . end)'
run_mode same-head
want_skip=$other
s_ready_live=$(all_true "$(skips_holds)" "$(annotation notice "$other")")
check "while the draft run's ci-ok runs: succeeds, writes same_head_run=$other and a notice naming it" "$s_ready_live"
check "negative control: the copy that reads completed runs alone runs the work again" \
  "$(held "$s_ready_live" "$(against_mutant completed-runs-alone skips_holds same-head)")"
check "negative control: the copy that takes a run whose verdict still runs for no work runs the work again" \
  "$(held "$s_ready_live" "$(against_mutant live-verdict-no-work skips_holds same-head)")"
begin s-ready-ended "$H" ready_for_review
at_head "$self"
reads "$H"
at_head "$(a_run "$other" "$H" completed "$(at -900)")"
jobs_of "$other" jobs-ready.json "$draft_jobs"
run_mode same-head
want_skip=$other
s_ready_ended=$(all_true "$(skips_holds)" "$(annotation notice "$other")")
check "after the draft run ended: succeeds, writes same_head_run=$other and a notice naming it" "$s_ready_ended"
check "negative control: the copy that reads only runs in progress runs the work again" \
  "$(held "$s_ready_ended" "$(against_mutant live-runs-alone skips_holds same-head)")"

echo "case: a candidate's jobs read refused at every attempt, of a run at H created before this one: no skip, the warning, and the step succeeds"
# Negative controls: S6's two (the copy that writes same_head_run, and the copy that fails the step,
# on a refused read), and a copy that writes the refused candidate as the run that did the work.
begin_same s-jobs-refused
at_head "$(a_run "$other" "$H" completed "$(at -900)" 'conclusion="failure"')"
: > "$c/answers/jobs-$other.refused"
run_mode same-head
s_jobs=$(refused_holds)
check "succeeds, writes no same_head_run, and warns, word for word" "$s_jobs"
check "negative control: the copy that writes same_head_run on a refused read fails it" \
  "$(held "$s_jobs" "$(against skip-on-refused-read refused_holds same-head)")"
check "negative control: the copy that fails the step on a refused read fails it" \
  "$(held "$s_jobs" "$(against fail-on-refused-read refused_holds same-head)")"
check "negative control: the copy that writes the refused candidate as same_head_run fails it" \
  "$(held "$s_jobs" "$(against_mutant skip-refused-candidate refused_holds same-head)")"

echo "case: this run's own read refused, in mode same-head: the runs at H omit this run (a list that lags) and GitHub refuses its own read, beside an earlier run at H that did the work: no skip, the warning, and the step succeeds"
# Negative control: a copy that goes on without this run's own record, which then counts the
# earlier run.
begin s-own "$H" synchronize "$H0"
reads "$H"
rm -f "$c/answers/run-$own.json"
: > "$c/answers/run-$own.refused"
at_head "$(a_run "$other" "$H" completed "$(at -900)" 'conclusion="failure"')"
jobs_of "$other" jobs-ready.json
run_mode same-head
s_own=$(refused_holds)
check "succeeds, writes no same_head_run, and warns, word for word" "$s_own"
check "negative control: the copy that goes on without this run's own record fails it" \
  "$(held "$s_own" "$(against_mutant no-own-run refused_holds same-head)")"

echo "case: this run's own read refused, in mode cancel: its lists omit this run and GitHub refuses its own read, beside a run at H0 created before: nothing is cancelled, an error, and the step fails"
# Negative control: a copy that takes this run as created after every listed run when its own
# read is refused, and cancels the H0 run.
begin c-own "$H" synchronize "$H0"
reads "$H" "$H" "$H"
rm -f "$c/lists/1.jsonl" "$c/lists/2.jsonl" "$c/answers/run-$own.json"
: > "$c/answers/run-$own.refused"
r1=$(a_run "$R1" "$H0" in_progress "$(at -600)")
live 1 "$r1"
live 2 "$r1"
c_own_holds() { all_true "$(failed)" "$(is "$(cancelled_runs)" "")" "$(has_line '^::error( [^:]*)?::')"; }
run_mode cancel
c_own=$(c_own_holds)
check "fails, cancels nothing, and says so in an error" "$c_own"
check "negative control: the copy that takes this run as created after every run fails it" \
  "$(held "$c_own" "$(against_mutant own-run-assumed c_own_holds cancel)")"

echo "case: a fork's pull request, whose runs GitHub lists with no pull request: of two runs at its head that did the work, another fork's run of the same branch name is not counted, and the pull request's own is"
# Negative controls: a copy that knows a run of this pull request by its pull_requests list alone,
# which counts neither, and one that knows a fork's run by its branch alone, which counts the other
# fork's earlier run.
fork=true pr_number=2653 pr_branch=dispatch/artifact-comments pr_repo=JasonGross/legion
begin s-fork "$Hf" synchronize "$Hf0"
at_head "$self"
reads "$Hf"
at_head "$(a_run "$R1" "$Hf" completed "$(at -1200)" 'conclusion="failure"' 'head_repository.full_name="someone/legion"')"
at_head "$(a_run "$other" "$Hf" completed "$(at -900)" 'conclusion="failure"')"
jobs_of "$R1" jobs-ready.json
jobs_of "$other" jobs-ready.json
run_mode same-head
same_repository_pull
want_skip=$other
s_fork=$(skips_holds)
check "succeeds and writes same_head_run=$other, the pull request's own fork run" "$s_fork"
check "negative control: the copy that reads a run's pull_requests list alone fails it" \
  "$(held "$s_fork" "$(against_mutant pull-requests-only skips_holds same-head)")"
check "negative control: the copy that knows a fork's run by its branch alone fails it" \
  "$(held "$s_fork" "$(against_mutant branch-only skips_holds same-head)")"

echo "case: several runs at H created before this one: the oldest, a draft's, did no work, and the next two did: same_head_run is the second, the oldest that counts"
# Negative controls: a copy that reads the newest run first, and one that reads the oldest alone.
begin_same s-several
at_head "$(a_run "$R1" "$H" completed "$(at -1200)" 'conclusion="failure"')"
at_head "$(a_run "$R2" "$H" completed "$(at -900)" 'conclusion="failure"')"
at_head "$(a_run "$other" "$H" completed "$(at -600)")"
jobs_of "$R1" jobs-draft.json
jobs_of "$R2" jobs-ready.json
jobs_of "$other" jobs-ready.json
run_mode same-head
want_skip=$R2
s_several=$(skips_holds)
check "succeeds and writes same_head_run=$R2" "$s_several"
check "negative control: the copy that reads the newest run first fails it" \
  "$(held "$s_several" "$(against_mutant newest-first skips_holds same-head)")"
check "negative control: the copy that reads the oldest run alone fails it" \
  "$(held "$s_several" "$(against_mutant first-candidate-alone skips_holds same-head)")"

echo "case: the configured graph's matrix names: a run at H whose one work job that did not end skipped is the entry shard (x86-64-1): same_head_run is that run"
# jobs-skip-entry.json (README, "Derived from a capture"): a skip run's jobs and the captured
# lint / lint job, which ended success, under the name the jobs API gives an entry of #7520's shard
# job. Negative control: a copy that reads a work job by the old router's `<caller> / <job>` name
# alone, and misses the entry.
begin_same s-entry
at_head "$(a_run "$other" "$H" completed "$(at -900)" 'conclusion="failure"')"
jobs_of "$other" jobs-skip-entry.json
run_mode same-head
want_skip=$other
s_entry=$(skips_holds)
check "succeeds and writes same_head_run=$other" "$s_entry"
check "negative control: the copy that reads only <caller> / <job> names fails it" \
  "$(held "$s_entry" "$(against_mutant caller-names-alone skips_holds same-head)")"

echo "case: S (changes fault), a run at H whose changes failed, beside the priority-conflicts that ci.yaml starts on !cancelled() after it, every other work job skipped: no skip"
# The earlier run did no work: its changes planned none (the same-head table's "Earlier changes
# failed without work"), and priority-conflicts' `if:` holds `!cancelled()`, so it ran after the
# failed changes. Its jobs are jobs-ready.json's with changes and ci-ok ended failure and every
# work job but priority-conflicts skipped, as jobs-skip.json skips them. Negative control: the
# script over the same answers with that changes read as success, as a copy that counts a run
# whatever its changes ended reads them.
begin_same s-changes-fault
at_head "$(a_run "$other" "$H" completed "$(at -900)" 'conclusion="failure"')"
jobs_of "$other" jobs-ready.json 'map(if .name == "changes" or .name == "ci-ok" then .conclusion = "failure"
  elif (.name | IN("pr-title", "changelog-fragments", "priority-conflicts")) or .conclusion == "skipped" then .
  else .conclusion = "skipped" | .steps = [] | .runner_id = null | .runner_name = null | .runner_group_id = null
    | .runner_group_name = null | .started_at = .created_at | .completed_at = .created_at end)'
run_mode same-head
s_fault=$(no_skip_holds)
check "succeeds and writes no same_head_run" "$s_fault"
jq 'map(if .name == "changes" then .conclusion = "success" else . end)' "$c/answers/jobs-$other.json" > "$c/jobs-success.json"
mv "$c/jobs-success.json" "$c/answers/jobs-$other.json"
run_mode same-head
check "negative control: the same answers with that changes read as success fail it" "$(held "$s_fault" "$(no_skip_holds)")"

echo "case: the candidate-read row: of the runs at H created before this one, the oldest did no work, GitHub refuses the next one's jobs, and the newest did the work: no skip, the warning, and the step succeeds"
# Negative controls: S6's copy that writes same_head_run on a refused read, and a copy that passes
# over the refused candidate to the next, which counts the newest run.
begin_same s-candidate-read
at_head "$(a_run "$R1" "$H" completed "$(at -1200)" 'conclusion="failure"')"
at_head "$(a_run "$R2" "$H" completed "$(at -900)" 'conclusion="failure"')"
at_head "$(a_run "$other" "$H" completed "$(at -600)")"
jobs_of "$R1" jobs-draft.json
: > "$c/answers/jobs-$R2.refused"
jobs_of "$other" jobs-ready.json
run_mode same-head
s_candidate=$(refused_holds)
check "succeeds, writes no same_head_run, and warns, word for word" "$s_candidate"
check "negative control: the copy that writes same_head_run on a refused read fails it" \
  "$(held "$s_candidate" "$(against skip-on-refused-read refused_holds same-head)")"
check "negative control: the copy that passes over the refused candidate fails it" \
  "$(held "$s_candidate" "$(against_mutant pass-refused-candidate refused_holds same-head)")"

summary "ci-pull-request-runs.sh cancels only runs of older heads and skips only work another run at its head does or did"
