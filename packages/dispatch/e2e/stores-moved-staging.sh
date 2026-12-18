#!/usr/bin/env bash
# The driver of the check c-stores-moved-staging. It reads one completed run of the deployment
# repository's staging workflow, staging.yaml, whose staging test moved the priority store and the
# workflow store of a staging database into the graph store. It checks the machine-readable
# clauses in the run's answer, jobs and artifact staging-test-stores-moved-<STAGING_RUN_ID>.
#
# It starts no run, waits for none and writes nothing. Its only remote reads are `gh api` reads, as
# the account gh is signed in with: the run, the run's jobs and artifacts (100 to a page) and the
# artifact's zip. It reads nothing of staging's cloud project and names no repository, address or
# credential of its own: the inputs name the run.
#
# Inputs, each required; an unset or malformed one exits 2 before any read:
#   STAGING_REPOSITORY      owner/name of the repository whose staging.yaml ran the test
#   STAGING_TEST_NAME       exactly stores-moved, the one test this verifier serves
#   STAGING_RUN_ID          the id of a completed run of that workflow that ran the test
#   CANDIDATE_SHA           this head, the source commit of the candidate image
#   CANDIDATE_IMAGE_DIGEST  sha256:<64 hex digits>, the digest of the image built from this head
#   BASELINE_SHA            the source commit of the baseline build the tester recorded
#
# Two inputs that only a negative control sets each replace one live read, after that read ran:
#   STAGING_RUN_FILE        the run as `gh api repos/<repository>/actions/runs/<id>` answers it,
#                           with one key added, `jobs`: the `jobs` arrays of the pages of
#                           `gh api repos/<repository>/actions/runs/<id>/jobs`, joined in order. Its
#                           id, run_attempt and head_sha must be those of the live run.
#   STAGING_EVIDENCE_DIR    the files of the artifact's zip
# stores-moved-staging.md, beside this file, says how to run this check, how a control makes both
# copies and which field each control changes, and lists what each section requires.
#
# Each section prints the values it reads; each clause that holds prints `PASS: <section> <what>`,
# and the first that does not prints `FAIL: <section> <what>: <what it read>` and exits 1. No line
# it prints starts with SKIP.
#
# Three readings it never makes. The run's head_sha is the commit of the workflow's main: it is not
# the deployment pull request's head, which the artifact's top-level `commit` names, and not
# CANDIDATE_SHA, which the candidate's own /healthz serves. The tester's own Dispatch record of the
# production build it observed is the authority on the baseline: the run carries a copy, which
# this driver prints and checks for form and binding, and which the tester compares with that
# record before it records a result; this driver does not read the record. And an original run
# whose objects a later recovery removed publishes no artifact under the final name: an artifact
# that records a recovery fails.

# shellcheck disable=SC2016 # each single-quoted jq filter names jq's variables, not the shell's
set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: STAGING_REPOSITORY=<owner>/<repository> STAGING_TEST_NAME=stores-moved STAGING_RUN_ID=<run id> \
         CANDIDATE_SHA=<this head> CANDIDATE_IMAGE_DIGEST=sha256:<digest> BASELINE_SHA=<commit> \
         bash e2e/stores-moved-staging.sh
       (a negative control adds STAGING_RUN_FILE=<copy of the run with its jobs> and
       STAGING_EVIDENCE_DIR=<copy of the artifact's files>; stores-moved-staging.md says how)
USAGE
}

# require_env NAME…: refuses the first named environment variable that is unset or empty.
require_env() {
  local variable
  for variable in "$@"; do
    if [[ -z "${!variable:-}" ]]; then
      printf 'required environment variable %s is unset\n' "$variable" >&2
      usage
      exit 2
    fi
  done
}

# require_commands COMMAND…: refuses the first named command that is not on PATH.
require_commands() {
  local command
  for command in "$@"; do
    command -v "$command" >/dev/null || {
      printf 'required command %s is unavailable\n' "$command" >&2
      exit 2
    }
  done
}

# work_dir sets the caller's `work` to a directory of its own, which the caller removes. The umask
# is the run's own, so nothing it writes there is readable by another account.
work_dir() {
  umask 077
  work="$(mktemp -d)"
  readonly work
}

# pass SECTION WHAT: a clause of a check that holds prints its PASS line on stdout.
pass() { printf 'PASS: %s %s\n' "$1" "$2"; }

# fail SECTION WHAT GOT: the first clause that does not hold prints its FAIL line, with what it
# read, on stderr and exits 1.
fail() {
  printf 'FAIL: %s %s: %s\n' "$1" "$2" "$3" >&2
  exit 1
}

require_env STAGING_REPOSITORY STAGING_TEST_NAME STAGING_RUN_ID CANDIDATE_SHA CANDIDATE_IMAGE_DIGEST BASELINE_SHA
malformed() {
  printf '%s\n' "$1" >&2
  usage
  exit 2
}
[[ "$STAGING_REPOSITORY" =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] ||
  malformed "STAGING_REPOSITORY is '$STAGING_REPOSITORY', not owner/name"
[[ "$STAGING_TEST_NAME" == stores-moved ]] ||
  malformed "STAGING_TEST_NAME is '$STAGING_TEST_NAME'. This verifier serves only stores-moved."
[[ "$STAGING_RUN_ID" =~ ^[1-9][0-9]*$ ]] || malformed "STAGING_RUN_ID is '$STAGING_RUN_ID', no run's id"
[[ "$CANDIDATE_SHA" =~ ^[0-9a-f]{40}$ ]] ||
  malformed "CANDIDATE_SHA is '$CANDIDATE_SHA', not a commit's 40 hex digits"
[[ "$BASELINE_SHA" =~ ^[0-9a-f]{40}$ ]] ||
  malformed "BASELINE_SHA is '$BASELINE_SHA', not a commit's 40 hex digits"
[[ "$CANDIDATE_IMAGE_DIGEST" =~ ^sha256:[0-9a-f]{64}$ ]] ||
  malformed "CANDIDATE_IMAGE_DIGEST is '$CANDIDATE_IMAGE_DIGEST', not sha256:<64 hex digits>"
[[ -z "${STAGING_RUN_FILE:-}" || (-f "$STAGING_RUN_FILE" && -r "$STAGING_RUN_FILE") ]] ||
  malformed "STAGING_RUN_FILE names $STAGING_RUN_FILE, which is no readable file"
[[ -z "${STAGING_EVIDENCE_DIR:-}" || -d "$STAGING_EVIDENCE_DIR" ]] ||
  malformed "STAGING_EVIDENCE_DIR names $STAGING_EVIDENCE_DIR, which is no directory"
require_commands gh jq unzip
work_dir
trap 'rm -rf "$work"' EXIT

readonly api="repos/$STAGING_REPOSITORY/actions"
readonly artifact_name="staging-test-$STAGING_TEST_NAME-$STAGING_RUN_ID"
# Every filter below reads the inputs as these jq variables; the run section adds $run_head.
common=(--arg run "$STAGING_RUN_ID" --arg test "$STAGING_TEST_NAME" --arg repository "$STAGING_REPOSITORY"
  --arg candidate_sha "$CANDIDATE_SHA" --arg candidate_digest "$CANDIDATE_IMAGE_DIGEST"
  --arg baseline_sha "$BASELINE_SHA")
current=""

# The jq definitions every filter below starts with. A clause's filter prints "ok", or the
# observation that breaks it: verdict(COND; MESSAGE) is "ok" where COND is true, and MESSAGE where
# COND is false, absent or unreadable; first_fault is the first of a list that is not "ok".
defs="$(
  cat <<'JQ'
def is(c): [try c catch false] as $v | ($v | length) > 0 and all($v[]; . == true);
def verdict(c; m):
  if is(c) then "ok"
  else ([try m catch "a field this clause reads is absent or unreadable"] | first // "a field this clause reads is absent")
  end;
def fault(c; m):
  if is(c) then empty
  else ([try m catch "a fixture read is absent or unreadable"] | first // "a fixture read is absent")
  end;
def first_fault: (map(select(. != "ok")) | first) // "ok";
def commit: type == "string" and test("^[0-9a-f]{40}$");
def digest: type == "string" and test("^sha256:[0-9a-f]{64}$");
def digest_of: if type == "string" and test("@sha256:[0-9a-f]{64}$") then split("@") | last else null end;
def second_time:
  type == "string" and test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$")
  and is(fromdateiso8601 | type == "number");
# A time as seconds since the epoch: Kubernetes' and the record's UTC seconds, and Postgres'
# timestamptz in JSON, with its fraction and its offset.
def epoch:
  capture("^(?<base>[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2})(?<fraction>\\.[0-9]+)?(?<zone>Z|(?<sign>[+-])(?<hours>[0-9]{2}):(?<minutes>[0-9]{2}))$")
  | ((.base + "Z") | fromdateiso8601)
    + (if .fraction == null then 0 else ("0" + .fraction | tonumber) end)
    - (if .zone == "Z" then 0
       else (if .sign == "+" then 1 else -1 end) * ((.hours | tonumber) * 3600 + (.minutes | tonumber) * 60)
       end);
def at: [try epoch catch empty] | first;
def keys_are($wanted): type == "object" and (keys | sort) == ($wanted | sort);
# The production bridge's agreed forms: the tester's record, and each guard over the stores' SQL.
def record_link:
  type == "string"
  and test("^dispatch://[A-Z][A-Z0-9_]*-[1-9][0-9]*/(comment/[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}|artifact/[a-z0-9][a-z0-9-]*(#b-[a-z0-9-]+)?@v[1-9][0-9]*)$");
def sql_paths:
  type == "array" and length > 0 and . == unique
  and all(.[]; type == "string" and startswith("packages/envoy/") and (contains("/../") | not)
    and (contains("/./") | not) and (startswith("packages/envoy/cmd/dispatch-seed/") | not)
    and (endswith("_test.go") | not) and test("\\.(go|sql)$"));
def guard:
  keys_are(["fromCommit", "toCommit", "paths", "unchanged"]) and (.fromCommit | commit)
  and (.toCommit | commit) and (.paths | sql_paths) and .unchanged == true;
def container($name): [((.spec.template.spec.containers // .spec.containers) // [])[] | select(.name == $name)];
def database_secret: [(.env // [])[] | select(.name == "DATABASE_URL") | .valueFrom.secretKeyRef.name];
def without_revision: walk(if type == "object" then del(.advances_revision) else . end);
def own_advances: [.advances[] | select(.inherited != true) | .id] | sort;
# Each count and digest a snapshot holds: each store's whole nodes and tuples, and each kind's.
def tallies:
  [(("priority", "workflow") as $store | ("nodes", "tuples") as $rows
     | {store: $store, kind: null, rows: $rows, path: ["stores", $store, $rows]}),
   ((["priority", "priority"], ["workflow", "step"], ["workflow", "plan"]) as $pair | ("nodes", "tuples") as $rows
     | {store: $pair[0], kind: $pair[1], rows: $rows, path: ["stores", $pair[0], "kinds", $pair[1], $rows]})];
def tally_name:
  if .kind == null then "the \(.store) store, all its \(.rows)" else "the \(.store) store, kind \(.kind), \(.rows)" end;
# The shapes of c-stores-moved's fixtures in one read of them through the API: three priorities,
# one moved in rank and one deleted; two issues that advanced the first, one of them retracted;
# two runs of one issue's step, the second reporting a handoff, the plan it ran from and a rated
# retro; an issue finished with no run and no plan; and the priority faults. After the writes
# through the views ($postmove) the read also holds the priority written then, the retracted
# issue advancing it and a fourth run.
def fixture_faults($postmove):
  . as $f
  | ("stores-moved-" + $run) as $p
  | ($p + "-first") as $first | ($p + "-second") as $second
  | ($p + "-deleted") as $deleted | ($p + "-after") as $after
  | (if $postmove then [$second, $first, $after] else [$second, $first] end) as $live
  | [try (($f.steps.tasks // [])[] | (.steps // [])[]) catch empty] as $runs
  | [fault($f.ids | keys_are(["ran", "retracted", "never_ran", "unprioritized", "parked"]);
       "it names the issues \($f.ids | tojson), not ran, retracted, never_ran, unprioritized and parked"),
     fault([$f.priorities.priorities[].id] == $live;
       "its live priorities are \([$f.priorities.priorities[]?.id] | tojson), not \($live | tojson)"),
     fault([$f.histories[$second][] | select(.field == "rank")] | length == 2;
       "the history of \($second) does not hold its first rank and the one rank move"),
     fault($f.histories[$deleted] | any(.[]; .field == "state" and .value == "gone");
       "the history of \($deleted) holds no state gone, so the delete of a priority is lost"),
     fault($f.histories[$first] | any(.[]; .issue == $f.ids.retracted and .field == "advances" and .asserted == false);
       "the history of \($first) holds no retracted advances of \($f.ids.retracted)"),
     fault($f.priorities.work_under_no_priority.count > 0 and $f.priorities.priority_work_parked.count > 0;
       "a fault list of the priorities is empty: work_under_no_priority \($f.priorities.work_under_no_priority.count | tojson), priority_work_parked \($f.priorities.priority_work_parked.count | tojson)"),
     fault(($f.issue_states | {ran: .ran.status, retracted: .retracted.status, never_ran: .never_ran.status,
           unprioritized: .unprioritized.status, parked: .parked.status})
         == {ran: "done", retracted: "todo", never_ran: "done", unprioritized: "in_progress", parked: "backlog"};
       "its issue statuses are \($f.issue_states | map_values(.status) | tojson)"),
     fault(($f.issue_states.ran | own_advances) == [$first];
       "the issue ran advances \($f.issue_states.ran | own_advances | tojson), not [\($first)]"),
     fault(($f.issue_states.retracted | own_advances) == (if $postmove then [$after] else [] end);
       "the issue retracted advances \($f.issue_states.retracted | own_advances | tojson)"),
     fault(($f.issue_states.unprioritized | own_advances) == [];
       "the issue unprioritized advances \($f.issue_states.unprioritized | own_advances | tojson), not nothing"),
     fault(($f.issue_states.parked | own_advances) == [$second];
       "the issue parked advances \($f.issue_states.parked | own_advances | tojson), not [\($second)]"),
     fault(($runs | length) == (if $postmove then 4 else 3 end) and ($runs | map(.id) | unique | length) == ($runs | length);
       "its step read holds \($runs | length) runs, \($runs | map(.id) | unique | length) of them distinct, not \(if $postmove then 4 else 3 end)"),
     fault([$runs[] | select(.result == "failed" and .attempt == 1)] | length == 1;
       "its step read holds no one failed first run"),
     fault(($f.handoff.id | type == "string")
         and ([$runs[] | select(.result == "passed" and .attempt == 2 and .report == $f.handoff.id)] | length == 1);
       "its step read holds no one passed second run whose report names the handoff \($f.handoff.id | tojson)"),
     fault([$runs[] | select(.rating == 4 and .rating_reason == "The recorded plan covers the fixture work.")] | length == 1;
       "its step read holds no one rated retro run"),
     fault($f.never_ran_steps.tasks == []; "the issue never_ran holds a plan or a run"),
     fault([$f.plans.issues[] | select(.issue == $f.ids.ran) | .plan.id | strings] | length == 1;
       "the plans of the project hold no one plan of the issue ran"),
     fault([$f.plans.issues[] | select(.issue == $f.ids.never_ran)] | length == 1 and .[0].plan == null;
       "the plans of the project do not hold the finished issue never_ran with no plan")];
JQ
)"

# The candidate boot in output.txt, read as kubectl writes a pod's log (`[pod/<pod>/<container>] `
# before each line) and as the server's slog text handler writes a line (msg="..."): the one
# container whose log holds the end of the move, its lines from the start of the migrations to
# that end, the census before the drop and the duration of the move. It prints one object; its
# `fault`, or its first `faults`, is what breaks the clause.
boot_program="$(
  cat <<'JQ'
def comparison:
  capture("^(?<store>[a-z]+): (?<what>[a-z ]+): old (?<old>[0-9]+) \\(md5 (?<old_md5>[0-9a-f]{32})\\), moved (?<moved>[0-9]+) \\(md5 (?<moved_md5>[0-9a-f]{32})\\), (?<differing>[0-9]+) differing$");
def counted: capture("^(?<store>[a-z]+): (?<what>.+): (?<rows>[0-9]+)$");
def took:
  [capture("(^| )took=(?<value>\"[^\"]*\"|[^ ]+)") | .value
   | if startswith("\"") then fromjson else . end] | first;
"dispatch: the boot's migrations begin" as $migrations_begin
| "dispatch: the boot's migrations ended" as $migrations_end
| "dispatch: the move of the priority store and the workflow store into the graph store begins" as $move_begin
| "dispatch: the move of the priority store and the workflow store into the graph store ended" as $move_end
| "dispatch: the census before the drop: " as $census
| [split("\n")[] | select(length > 0) | . as $raw
   | capture("^(?<prefix>\\[[^]]*\\] )?(?<body>.*)$")
   | . + {raw: $raw, msg: ([.body | capture("msg=\"(?<m>(?:[^\"\\\\]|\\\\.)*)\"") | .m] | first)}] as $lines
| [$lines | to_entries[] | select(.value.msg == $move_end)] as $ended
| if ($ended | length) != 1 then
    {fault: "output.txt holds \($ended | length) lines \"\($move_end)\", not the one line of the candidate boot that moved the stores"}
  else
    $ended[0].value.prefix as $prefix
    | $ended[0].key as $ve
    | [$lines | to_entries[] | select(.value.prefix == $prefix)] as $own
    | [$own[] | select(.value.msg == $migrations_begin) | .key] as $mb
    | [$own[] | select(.value.msg == $migrations_end) | .key] as $me
    | [$own[] | select(.value.msg == $move_begin) | .key] as $vb
    | ([($prefix // "") | capture("^\\[pod/(?<pod>[^/]+)/(?<container>[^]]+)\\] $")] | first) as $source
    | if ($mb | length) != 1 or ($me | length) != 1 or ($vb | length) != 1 then
        {prefix: $prefix, pod: $source.pod,
         fault: "the log \($prefix // "with no pod prefix") holds \($mb | length) lines \"\($migrations_begin)\", \($me | length) lines \"\($migrations_end)\" and \($vb | length) lines \"\($move_begin)\", not one of each"}
      elif ($mb[0] < $me[0] and $me[0] < $vb[0] and $vb[0] < $ve) | not then
        {prefix: $prefix, pod: $source.pod, fault: "the log \($prefix) holds the migrations and the move out of order"}
      else
        [$lines[$mb[0]:($ve + 1)][] | select(.prefix == $prefix)] as $range
        | [$range[] | .msg | strings | select(startswith($census)) | ltrimstr($census)] as $taken
        | [$taken[] | comparison] as $comparisons
        | [$taken[] | select([comparison] | length == 0)] as $rest
        | [$rest[] | select(startswith("first difference: "))] as $differences
        | [$rest[] | select(startswith("first difference: ") | not) | counted] as $counts
        | [$rest[] | select(startswith("first difference: ") | not) | select([counted] | length == 0)] as $unread
        | ($lines[$ve].body | took) as $took
        | ($lines[$me[0]].body | took) as $migrations_took
        | {prefix: $prefix, pod: $source.pod, container: $source.container,
           lines: [$range[] | .raw], census: $taken, took: $took,
           migrations_took: $migrations_took,
           faults: [
             (if ($taken | length) == 0 then "the boot logged no census before the drop" else empty end),
             ($differences[] | "the census before the drop read a difference: \(.)"),
             ($unread[] | "a census line this driver cannot read: \(.)"),
             ($comparisons[] | select(.differing != "0")
              | "the census counts \(.differing) differing \(.store) \(.what): old \(.old), moved \(.moved)"),
             ($counts[] | select(.rows != "0") | "the census counts \(.rows) \(.store) \(.what)"),
             (("priority", "workflow") as $store | ("node rows", "tuples") as $what
              | [$comparisons[] | select(.store == $store and .what == $what)] as $found
              | if ($found | length) != 1 then "the census holds \($found | length) lines of the \($store) store's \($what), not one"
                elif $found[0].old != $found[0].moved or $found[0].old_md5 != $found[0].moved_md5 then
                  "the census reads the \($store) store's \($what) old \($found[0].old) (md5 \($found[0].old_md5)), moved \($found[0].moved) (md5 \($found[0].moved_md5))"
                else empty end),
             (if ($took | type) != "string" or $took == "" then
                "the move duration took is missing or empty: \($took | tojson)" else empty end),
             (if ($migrations_took | type) != "string" or $migrations_took == "" then
                "the migrations duration took is missing or empty: \($migrations_took | tojson)" else empty end)]}
      end
  end
JQ
)"

section() {
  current=$1
  printf '\n== %s\n' "$1"
}

# holds FILE SECTION WHAT [JQ-OPTION...]: the filter on stdin, after the definitions above, run over
# FILE with the inputs as jq variables, prints "ok", or the observation that breaks WHAT, which
# fails the run.
holds() {
  local file=$1 section=$2 what=$3 filter got
  shift 3
  filter="$(cat)"
  got="$(jq -r "${common[@]}" "$@" "$defs
$filter" "$file" 2>&1)" || fail "$section" "$what" "the read of $(basename "$file") failed: $got"
  [[ "$got" == ok ]] || fail "$section" "$what" "$got"
  pass "$section" "$what"
}

# show FILE LABEL FILTER [JQ-OPTION...]: prints LABEL and what FILTER reads in FILE.
show() {
  local file=$1 label=$2 filter=$3 got
  shift 3
  got="$(jq -r "${common[@]}" "$@" "$defs
$filter" "$file" 2>&1)" || fail "$current" "print $label" "the read of $(basename "$file") failed: $got"
  printf '  %s: %s\n' "$label" "$got"
}

# gh_read SECTION PATH FILE: one `gh api` read of PATH into FILE.
gh_read() {
  gh api "$2" >"$3" 2>"$work/gh" </dev/null ||
    fail "$1" "read $2" "gh api failed: $(head -c 600 "$work/gh")"
}

# gh_pages SECTION PATH KEY FILE: gh follows every page, 100 entries per page. Validate each
# response and its total_count before joining its KEY arrays in response order.
gh_pages() {
  local section=$1 path=$2 key=$3 file=$4
  gh api --paginate --slurp "$path?per_page=100" >"$work/pages.json" 2>"$work/gh" </dev/null ||
    fail "$section" "read $path" "gh api --paginate --slurp failed: $(head -c 600 "$work/gh")"
  jq -e --arg key "$key" '
    if type != "array" or length == 0 then error("GitHub returned no pages") else . end
    | . as $pages
    | [to_entries[] | select((.value | type) != "object" or (.value[$key] | type) != "array") | .key + 1] as $bad
    | if ($bad | length) > 0 then error("page \($bad[0]) holds no \($key) array") else . end
    | [ .[][$key][] ] as $entries
    | $pages[0].total_count as $total
    | if ($total | type) != "number" or $total < 0 or ($total | floor) != $total then
        error("GitHub returned invalid total_count \($total | tojson)")
      elif any($pages[]; .total_count != $total) then
        error("GitHub returned inconsistent total_count values \($pages | map(.total_count) | tojson)")
      elif ($entries | length) != $total then
        error("GitHub counts \($total), and its pages held \($entries | length)")
      else $entries end
  ' "$work/pages.json" >"$file" 2>"$work/page-error" ||
    fail "$section" "read $path" "invalid gh api pages: $(<"$work/page-error")"
}

section inputs
printf '  STAGING_REPOSITORY: %s\n  STAGING_TEST_NAME: %s\n  STAGING_RUN_ID: %s\n' \
  "$STAGING_REPOSITORY" "$STAGING_TEST_NAME" "$STAGING_RUN_ID"
printf '  CANDIDATE_SHA: %s\n  CANDIDATE_IMAGE_DIGEST: %s\n  BASELINE_SHA: %s\n' \
  "$CANDIDATE_SHA" "$CANDIDATE_IMAGE_DIGEST" "$BASELINE_SHA"

section run
gh_read run "$api/runs/$STAGING_RUN_ID" "$work/run-answer.json"
gh_pages run "$api/runs/$STAGING_RUN_ID/jobs" jobs "$work/jobs.json"
jq --slurpfile jobs "$work/jobs.json" '. + {jobs: $jobs[0]}' "$work/run-answer.json" >"$work/run.json" 2>/dev/null ||
  fail run "read $api/runs/$STAGING_RUN_ID" "its answer is no JSON object: $(head -c 300 "$work/run-answer.json")"
run_file=$work/run.json
if [[ -n "${STAGING_RUN_FILE:-}" ]]; then
  printf '  STAGING_RUN_FILE replaces the live read of the run and its jobs: %s\n' "$STAGING_RUN_FILE"
  holds "$STAGING_RUN_FILE" run "STAGING_RUN_FILE is a copy of this run, with its jobs" --slurpfile live "$work/run.json" <<'JQ'
[verdict(type == "object"; "it is no JSON object"),
 verdict(.id == $live[0].id and .run_attempt == $live[0].run_attempt and .head_sha == $live[0].head_sha;
   "it is run \(.id | tojson), attempt \(.run_attempt | tojson), at \(.head_sha | tojson); the live run is \($live[0].id), attempt \($live[0].run_attempt), at \($live[0].head_sha)"),
 verdict(.jobs | type == "array"; "it holds no jobs array, which a copy of the run adds")]
| first_fault
JQ
  run_file=$STAGING_RUN_FILE
fi
show "$run_file" "the run" '"\(.id), attempt \(.run_attempt), \(.html_url)"'
show "$run_file" "its workflow file" '.path'
show "$run_file" "its event and branch" '"\(.event) on \(.head_branch)"'
show "$run_file" "its head_sha, the commit of the workflow's main (not the deployment pull request's head, not CANDIDATE_SHA)" '.head_sha'
show "$run_file" "its status and conclusion" '"\(.status), \(.conclusion)"'
holds "$run_file" run "the answer is run $STAGING_RUN_ID of $STAGING_REPOSITORY" <<'JQ'
verdict((.id | tostring) == $run and (.repository.full_name | ascii_downcase) == ($repository | ascii_downcase);
  "the answer is run \(.id | tojson) of \(.repository.full_name | tojson)")
JQ
holds "$run_file" run "its workflow file is staging.yaml" <<'JQ'
verdict((.path | split("@") | first) == ".github/workflows/staging.yaml";
  "the run's workflow file is \(.path | tojson), not .github/workflows/staging.yaml")
JQ
holds "$run_file" run "staging.yaml was dispatched from main" <<'JQ'
verdict(.head_branch == "main" and .event == "workflow_dispatch";
  "the run has head_branch \(.head_branch | tojson) and event \(.event | tojson). Expected main and workflow_dispatch.")
JQ
holds "$run_file" run "it has completed" <<'JQ'
verdict(.status == "completed";
  "the run's status is \(.status | tojson), not completed: this driver reads only a run that has completed")
JQ
holds "$run_file" run "it concluded success" <<'JQ'
verdict(.conclusion == "success"; "the run's conclusion is \(.conclusion | tojson), not success")
JQ
run_head="$(jq -r '.head_sha' "$run_file")"
[[ "$run_head" =~ ^[0-9a-f]{40}$ ]] || fail run "read its head_sha" "its head_sha is '$run_head', no commit"
common+=(--arg run_head "$run_head")
show "$run_file" "its jobs" '[.jobs[] | "\(.name): \(.status), \(.conclusion)"] | join("\n    ")'
holds "$run_file" run "every job read is a job of this run" <<'JQ'
verdict(all(.jobs[]; (.run_id | tostring) == $run);
  "a job read belongs to run \([.jobs[] | .run_id | tostring | select(. != $run)] | first)")
JQ
holds "$run_file" run "the job of the test $STAGING_TEST_NAME completed with the conclusion success" <<'JQ'
("staging test " + $test) as $name | [.jobs[] | select(.name == $name)] as $jobs
| if ($jobs | length) != 1 then "the run holds \($jobs | length) jobs named \($name | tojson), not one"
  else verdict($jobs[0].status == "completed" and $jobs[0].conclusion == "success";
    "the job \($name | tojson) is \($jobs[0].status | tojson) with the conclusion \($jobs[0].conclusion | tojson), not completed with success")
  end
JQ
holds "$run_file" run "the apply of the head completed with the conclusion success" <<'JQ'
[.jobs[] | select(.name | test("^staging head-apply .+ at #[1-9][0-9]*$"))] as $jobs
| if ($jobs | length) != 1 then "the run holds \($jobs | length) jobs that apply a pull request's head, not one"
  else verdict($jobs[0].status == "completed" and $jobs[0].conclusion == "success";
    "the job \($jobs[0].name | tojson) is \($jobs[0].status | tojson) with the conclusion \($jobs[0].conclusion | tojson), not completed with success")
  end
JQ
holds "$run_file" run "the restore from main completed with the conclusion success" <<'JQ'
[.jobs[] | select(.name | test("^staging restore .+ from main$"))] as $jobs
| if ($jobs | length) != 1 then "the run holds \($jobs | length) jobs that restore main, not one"
  else verdict($jobs[0].status == "completed" and $jobs[0].conclusion == "success";
    "the restore job \($jobs[0].name | tojson) is \($jobs[0].status | tojson) with the conclusion \($jobs[0].conclusion | tojson), not completed with success")
  end
JQ

section artifact
gh_pages artifact "$api/runs/$STAGING_RUN_ID/artifacts" artifacts "$work/artifacts.json"
holds "$work/artifacts.json" artifact "the run holds the artifact $artifact_name" --arg name "$artifact_name" <<'JQ'
[.[] | select(.name == $name)] as $found
| if ($found | length) != 1 then "the run holds \($found | length) artifacts named \($name), not one: it holds \([.[].name] | tojson)"
  else verdict($found[0].expired == false; "the artifact \($name) has expired, so its files cannot be read")
  end
JQ
artifact_id="$(jq -r --arg name "$artifact_name" '.[] | select(.name == $name) | .id' "$work/artifacts.json")"
gh api "$api/artifacts/$artifact_id/zip" >"$work/artifact.zip" 2>"$work/gh" </dev/null ||
  fail artifact "download $artifact_name" "gh api failed: $(head -c 600 "$work/gh")"
mkdir "$work/evidence"
unzip -q "$work/artifact.zip" -d "$work/evidence" >"$work/unzip" 2>&1 ||
  fail artifact "unpack $artifact_name" "unzip failed: $(head -c 600 "$work/unzip")"
evidence=$work/evidence
if [[ -n "${STAGING_EVIDENCE_DIR:-}" ]]; then
  printf '  STAGING_EVIDENCE_DIR replaces the files of the downloaded artifact: %s\n' "$STAGING_EVIDENCE_DIR"
  evidence=$STAGING_EVIDENCE_DIR
fi
for file in output.txt staging-test-result.json; do
  [[ -s "$evidence/$file" ]] || fail artifact "the artifact holds $file" "$evidence/$file is absent or empty"
done
pass artifact "the artifact holds output.txt and staging-test-result.json"
result=$evidence/staging-test-result.json
output=$evidence/output.txt
show "$result" "the reader result" '"\(.test) \(.result), run \(.runId), \(.startedAt) to \(.endedAt)"'
show "$result" "the deployment pull request's head the run applied (the artifact's commit, not CANDIDATE_SHA)" '.commit'
holds "$result" artifact "the reader passed for this test and this run" <<'JQ'
verdict(type == "object" and .test == $test and (.runId | tostring) == $run and .result == "passed" and (.commit | commit);
  "the artifact names the test \(.test | tojson), run \(.runId | tojson), result \(.result | tojson) and commit \(.commit | tojson)")
JQ
holds "$result" artifact "the ownership record of this run is closed and records no recovery" <<'JQ'
.lifecycle.ownership as $o
| if $o.recovery != null or .lifecycle.cleanup.recovery != null then
    "the artifact records the recovery of an original run (\((($o.recovery // .lifecycle.cleanup.recovery).route) | tojson)), and a recovered run has no staging pass"
  else verdict($o.state == "closed" and ($o.runId | tostring) == $run and $o.headCommit == .commit;
    "the ownership record is \($o.state | tojson) for run \($o.runId | tojson) at \($o.headCommit | tojson), not closed for run \($run) at \(.commit | tojson)")
  end
JQ
show "$result" "the lifecycle's stages" '.lifecycle.ownership.stages as $s | ["baseline", "quiesce", "postmove", "test", "restore", "cleanup"] | map("\(.): \($s[.].result), completed \($s[.].completedAt), attempt \($s[.].attempt)") | join("\n    ")'
holds "$result" artifact "its six stages succeeded for this run, head and database, in order" <<'JQ'
.lifecycle.ownership as $o | ["baseline", "quiesce", "postmove", "test", "restore", "cleanup"] as $names
| [($names[] as $n | $o.stages[$n] as $s
    | verdict($s.result == "success" and ($s.runId | tostring) == $run and $s.headCommit == $o.headCommit
        and $s.database == $o.resources.database.id and ($s.completedAt | second_time);
      "the stage \($n) is \($s | tojson). Expected success for run \($run), head \($o.headCommit), database \($o.resources.database.id).")),
   verdict([$names[] as $n | $o.stages[$n].completedAt | at] as $t | all(range(1; $t | length); $t[. - 1] <= $t[.]);
     "the stages completed out of order: \([$names[] as $n | "\($n) \($o.stages[$n].completedAt)"] | join(", "))")]
| first_fault
JQ

section applied
show "$result" "the image the run applied" '.applied.image'
show "$result" "its digest" '.applied.image | digest_of'
show "$result" "CANDIDATE_IMAGE_DIGEST" '$candidate_digest'
holds "$result" applied "the digest of the image the run applied is CANDIDATE_IMAGE_DIGEST" <<'JQ'
verdict((.applied.image | digest_of) == $candidate_digest;
  "the run applied \(.applied.image | tojson), whose digest is \(.applied.image | digest_of | tojson), and CANDIDATE_IMAGE_DIGEST is \($candidate_digest)")
JQ
show "$result" "the image each candidate pod ran (imageID)" '[(.candidate.pods.items // [])[] | "\(.metadata.name): \([.status.containerStatuses[]? | select(.name == "envoy-dispatch") | .imageID] | join(", "))"] | join("\n    ")'
holds "$result" applied "the recorded candidate pin, the Deployment, each candidate pod and the versions gate ran that image" <<'JQ'
.applied.image as $image | ($image | digest_of) as $digest
| [verdict(.lifecycle.ownership.images.candidate == $image;
     "the ownership record pins the candidate \(.lifecycle.ownership.images.candidate | tojson), not \($image)"),
   verdict(.candidate.deployment | container("envoy-dispatch") | length == 1 and .[0].image == $image;
     "the candidate Deployment runs \(.candidate.deployment | container("envoy-dispatch") | map(.image) | tojson), not \($image)"),
   verdict((.candidate.pods.items | length) > 0; "the artifact records no candidate pod"),
   ((.candidate.pods.items // [])[]
    | verdict((container("envoy-dispatch") | length == 1 and .[0].image == $image)
        and ([.status.containerStatuses[]? | select(.name == "envoy-dispatch") | .imageID] | length == 1 and all(.[]; . == $digest or endswith("@" + $digest)));
      "the candidate pod \(.metadata.name) runs \(container("envoy-dispatch") | map(.image) | tojson) with the imageID \([.status.containerStatuses[]? | select(.name == "envoy-dispatch") | .imageID] | tojson), not \($digest)")),
   verdict(.candidate.versionsGate | container("versions") | length == 1 and .[0].image == $image;
     "the candidate versions gate ran \(.candidate.versionsGate | container("versions") | map(.image) | tojson), not \($image)")]
| first_fault
JQ
show "$result" "the source commit the candidate's own /healthz serves" '.candidate.health.commit'
show "$result" "the source commit the artifact records as applied" '.applied.sourceCommit'
show "$result" "CANDIDATE_SHA" '$candidate_sha'
holds "$result" applied "the source commit of that image, read from its own /healthz, is CANDIDATE_SHA" <<'JQ'
[verdict(.applied.sourceCommit == $candidate_sha;
   "the artifact records the applied source commit \(.applied.sourceCommit | tojson), and CANDIDATE_SHA is \($candidate_sha)"),
 verdict(.candidate.stage == "candidate" and .candidate.health.commit == $candidate_sha;
   "the candidate's /healthz read (stage \(.candidate.stage | tojson)) serves \(.candidate.health.commit | tojson), and CANDIDATE_SHA is \($candidate_sha)"),
 verdict(.candidate.health.db == true; "the candidate's /healthz read is \(.candidate.health | tojson), with no working database")]
| first_fault
JQ

section isolation
show "$result" "the run's own database, login and binding" '.lifecycle.ownership.resources | "database \(.database.id), login \(.login.id), Secret \(.binding.id)"'
show "$result" "claimed at" '.lifecycle.ownership.claimedAt'
show "$result" "the first Job of the run created at" '[.lifecycle.ownership.resources[] | .execution.createdAt // empty] | sort | first'
holds "$result" isolation "the ownership record names only this run's own database, login and objects" <<'JQ'
def owned_resource($db):
  if .kind == "database" or .kind == "login" then .id == $db
  else (.id | test("^stores-moved-" + $run + "(-[a-z-]+)?$")) end;
.lifecycle.ownership.resources as $r | ("stores_moved_" + $run) as $db
| [verdict($r.database.kind == "database" and $r.database.id == $db and $r.login.kind == "login" and $r.login.id == $db;
     "the record names the database \($r.database | tojson) and the login \($r.login | tojson), not \($db)"),
   verdict($r.binding.kind == "secret" and $r.binding.id == ("stores-moved-" + $run + "-database");
     "the record names the binding \($r.binding | tojson), not stores-moved-\($run)-database"),
   verdict(all($r[]; owned_resource($db));
     "the record names objects outside this run: \([$r[] | select(owned_resource($db) | not) | .id] | tojson)")]
| first_fault
JQ
holds "$result" isolation "the claim time is not after any recorded Job creation" <<'JQ'
.lifecycle.ownership as $o | ($o.claimedAt | at) as $claimed
| [verdict($o.claimedAt | second_time; "the record holds the claim time \($o.claimedAt | tojson)"),
   verdict($o.resources.baseline.execution.createdAt | at != null;
     "the record holds no creation time for the baseline Job: \($o.resources.baseline.execution | tojson)"),
   ($o.resources | to_entries[] | select(.value.execution != null)
    | verdict((.value.execution.createdAt | at) >= $claimed;
        "the Job \(.value.id) was created at \(.value.execution.createdAt | tojson), before the claim at \($o.claimedAt)"))]
| first_fault
JQ
holds "$result" isolation "each capture is bound to this run's own database, head, images and fixture script" <<'JQ'
.lifecycle.ownership as $o
| {run_id: $run, database: $o.resources.database.id, head_commit: $o.headCommit, baseline_image: $o.images.baseline,
   candidate_image: $o.images.candidate, fixture_sha256: $o.fixtureSha256} as $want
| [(["baseline", "api"], ["baseline", "snapshot"], ["postmove", "api"], ["postmove", "snapshot"]) as $path
   | getpath($path) as $capture
   | verdict($capture.binding == $want and $capture.stage == $path[0];
       "the \($path | join(" ")) capture of the stage \($capture.stage | tojson) is bound to \($capture.binding | tojson), not \($want | tojson)")]
| first_fault
JQ
show "$result" "the database binding of the candidate Deployment and of its versions gate" '"\(.candidate.deployment | container("envoy-dispatch") | map(database_secret[]) | join(", ")); versions gate \(.candidate.versionsGate | container("versions") | map(database_secret[]) | join(", "))"'
holds "$result" isolation "the candidate booted, and its versions gate ran, on the run's own database" <<'JQ'
.lifecycle.ownership.resources.binding.id as $binding
| [verdict(.candidate.deployment | container("envoy-dispatch") | length == 1 and (.[0] | database_secret) == [$binding];
     "the candidate Deployment reads DATABASE_URL from \(.candidate.deployment | container("envoy-dispatch") | map(database_secret) | tojson), not \($binding)"),
   ((.candidate.pods.items // [])[]
    | verdict(container("envoy-dispatch") | length == 1 and (.[0] | database_secret) == [$binding];
        "the candidate pod \(.metadata.name) reads DATABASE_URL from \(container("envoy-dispatch") | map(database_secret) | tojson), not \($binding)")),
   verdict(.candidate.versionsGate | container("versions") | length == 1 and (.[0] | database_secret) == [$binding];
     "the candidate versions gate reads DATABASE_URL from \(.candidate.versionsGate | container("versions") | map(database_secret) | tojson), not \($binding)")]
| first_fault
JQ
show "$result" "the closed-state readback of the ordinary callers" '.lifecycle.quiescence.closed'
holds "$result" isolation "the supported isolation closed the ordinary callers before the candidate booted" <<'JQ'
verdict(.lifecycle.quiescence.closed == true;
  "the ordinary callers were not recorded closed: lifecycle.quiescence.closed is \(.lifecycle.quiescence.closed | tojson)")
JQ

section provenance
show "$result" "the tester's record the run carried" '.baseline.productionProvenance.object.record'
show "$result" "the observation it carried" '.baseline.productionProvenance.object.observation | tojson'
show "$result" "read from the pull request" '.baseline.productionProvenance | "#\(.pullRequest) at \(.headCommit), at \(.readAt), body sha256 \(.bodySha256)"'
show "$result" "the baseline the run selected" '.baseline.productionProvenance.selectedBaseline | "\(.sourceCommit), \(.imageDigest), \(.image)"'
show "$result" "BASELINE_SHA" '$baseline_sha'
show "$result" "the tester's own record is the authority" '"compare this observation with \(.baseline.productionProvenance.object.record) before recording a result; this driver does not read that record"'
holds "$result" provenance "the run carried the production bridge of its ownership record, read from the applied pull request" <<'JQ'
.baseline.productionProvenance as $p | .lifecycle.ownership as $o
| [verdict($p != null and $p == $o.baselineProvenance;
     "baseline.productionProvenance is \($p | tojson), and lifecycle.ownership.baselineProvenance is \($o.baselineProvenance | tojson)"),
   verdict($p | keys_are(["bodySha256", "headCommit", "object", "objectText", "pullRequest", "readAt", "selectedBaseline"]);
     "the bridge has the keys \($p | keys | tojson)"),
   verdict($p.headCommit == $o.headCommit and ($p.pullRequest | tostring) == ($o.pullRequest | tostring)
       and ($p.pullRequest | tostring | test("^[1-9][0-9]*$"));
     "the bridge was read from #\($p.pullRequest) at \($p.headCommit | tojson), and the run applied #\($o.pullRequest) at \($o.headCommit | tojson)"),
   verdict($p.bodySha256 | type == "string" and test("^[0-9a-f]{64}$"); "the bridge's bodySha256 is \($p.bodySha256 | tojson)"),
   verdict($p.readAt | second_time; "the bridge's readAt is \($p.readAt | tojson)"),
   verdict(($p.objectText | fromjson) == $p.object;
     "the transported objectText is \($p.objectText | tojson), and the object is \($p.object | tojson)")]
| first_fault
JQ
holds "$result" provenance "the transported observation of the tester has its agreed form" <<'JQ'
.baseline.productionProvenance as $p | $p.object as $b | $b.observation as $obs
| [verdict($b | keys_are(["record", "observation"]); "the transported object has the keys \($b | keys | tojson)"),
   verdict($b.record | record_link; "its record is \($b.record | tojson), no Dispatch comment or version-pinned document"),
   verdict($obs | keys_are(["baselineSha", "baselineImageDigest", "production", "preMoveBaselineSha", "sqlComparisons"]);
     "its observation has the keys \($obs | keys | tojson)"),
   verdict(($obs.baselineSha | commit) and ($obs.baselineImageDigest | digest);
     "its baseline is \($obs.baselineSha | tojson), \($obs.baselineImageDigest | tojson)"),
   verdict($obs.production | keys_are(["sourceCommit", "imageDigest", "observedAt", "readSurface"]);
     "its production observation has the keys \($obs.production | keys | tojson)"),
   verdict(($obs.production.sourceCommit | commit) and ($obs.production.imageDigest | digest);
     "it observed production at \($obs.production.sourceCommit | tojson), \($obs.production.imageDigest | tojson)"),
   verdict(($obs.production.observedAt | second_time) and ($obs.production.observedAt | at) <= ($p.readAt | at);
     "it observed production at \($obs.production.observedAt | tojson), which is no UTC second at or before its read at \($p.readAt | tojson)"),
   verdict($obs.production.readSurface | type == "string" and test("\\S");
     "its read surface is \($obs.production.readSurface | tojson)")]
| first_fault
JQ
holds "$result" provenance "BASELINE_SHA is the baseline the artifact records and the run selected" <<'JQ'
.baseline.productionProvenance as $p | $p.object.observation as $obs | $p.selectedBaseline as $s
| [verdict($obs.baselineSha == $baseline_sha;
     "the artifact's baseline is \($obs.baselineSha | tojson), and BASELINE_SHA is \($baseline_sha)"),
   verdict($s | keys_are(["sourceCommit", "imageDigest", "image"]); "the selected baseline has the keys \($s | keys | tojson)"),
   verdict($s.sourceCommit == $baseline_sha and $s.imageDigest == $obs.baselineImageDigest and ($s.image | digest_of) == $s.imageDigest;
     "the run selected \($s | tojson), and the observation records \($obs.baselineSha), \($obs.baselineImageDigest); BASELINE_SHA is \($baseline_sha)")]
| first_fault
JQ
show "$result" "the production build observed before the move" '.baseline.productionProvenance.object.observation | if $baseline_sha == .production.sourceCommit then "\(.production.sourceCommit), \(.production.imageDigest), observed at \(.production.observedAt) through \(.production.readSurface): BASELINE_SHA itself" else "\(.production.sourceCommit), \(.production.imageDigest), observed at \(.production.observedAt) through \(.production.readSurface); the guards: \(.sqlComparisons | tojson)" end'
holds "$result" provenance "BASELINE_SHA is the production commit observed before the move, or both guards show no change in the stores' SQL" <<'JQ'
.baseline.productionProvenance.object.observation as $obs
| if $baseline_sha == $obs.production.sourceCommit then
    verdict($obs.baselineImageDigest == $obs.production.imageDigest and $obs.preMoveBaselineSha == null and $obs.sqlComparisons == [];
      "BASELINE_SHA is the production commit, and the observation records the digests \($obs.baselineImageDigest | tojson) and \($obs.production.imageDigest | tojson), the pre-move baseline \($obs.preMoveBaselineSha | tojson) and the guards \($obs.sqlComparisons | tojson)")
  elif ($obs.sqlComparisons | type) != "array" or ($obs.sqlComparisons | length) == 0 then
    "BASELINE_SHA \($baseline_sha) differs from the production commit \($obs.production.sourceCommit | tojson), and the result of the two guards is missing"
  elif any($obs.sqlComparisons[]; .unchanged != true) then
    "BASELINE_SHA \($baseline_sha) differs from the production commit \($obs.production.sourceCommit | tojson), and a guard shows a change in the stores' SQL: \($obs.sqlComparisons | tojson)"
  else
    [verdict($obs.preMoveBaselineSha | commit; "the pre-move baseline is \($obs.preMoveBaselineSha | tojson)"),
     verdict(($obs.sqlComparisons | length) == 2 and all($obs.sqlComparisons[]; guard);
       "the guards are \($obs.sqlComparisons | tojson), not two comparisons of the stores' SQL paths"),
     verdict($obs.sqlComparisons[0].fromCommit == $obs.production.sourceCommit and $obs.sqlComparisons[0].toCommit == $baseline_sha
         and $obs.sqlComparisons[1].fromCommit == $baseline_sha and $obs.sqlComparisons[1].toCommit == $obs.preMoveBaselineSha
         and $obs.sqlComparisons[0].paths == $obs.sqlComparisons[1].paths;
       "the SQL comparisons are \($obs.sqlComparisons | tojson). Expected production \($obs.production.sourceCommit) to \($baseline_sha), then \($baseline_sha) to \($obs.preMoveBaselineSha), with identical path sets.")]
    | first_fault
  end
JQ

section baseline
show "$result" "the baseline's /healthz before the move" '.baseline.api | "stage \(.stage), commit \(.health.commit), db \(.health.db)"'
show "$result" "the baseline image" '.baseline.image'
show "$result" "the image each baseline pod ran (imageID)" '[(.baseline.pods.items // [])[] | "\(.metadata.name): \([.status.initContainerStatuses[]? | select(.name == "baseline") | .imageID] | join(", "))"] | join("\n    ")'
show "$result" "the baseline Job ran" '.lifecycle.ownership.resources.baseline.execution | "\(.createdAt) to \(.completedAt)"'
show "$result" "the candidate pods were created" '[(.candidate.pods.items // [])[] | "\(.metadata.name) at \(.metadata.creationTimestamp)"] | join(", ")'
holds "$result" baseline "staging served the build of BASELINE_SHA, from the image the run selected" <<'JQ'
.baseline as $b | .baseline.productionProvenance.selectedBaseline as $s
| [verdict($b.api.stage == "baseline" and $b.api.health.commit == $baseline_sha and $b.api.baseline.commit == $baseline_sha
       and $b.api.health.db == true;
     "the baseline read has stage \($b.api.stage | tojson), health.commit \($b.api.health.commit | tojson), baseline.commit \($b.api.baseline.commit | tojson), db \($b.api.health.db | tojson). Expected baseline, \($baseline_sha), \($baseline_sha), true."),
   verdict(.lifecycle.ownership.baselineCommit == $baseline_sha;
     "the ownership record holds the baseline commit \(.lifecycle.ownership.baselineCommit | tojson), and BASELINE_SHA is \($baseline_sha)"),
   verdict($b.image == $s.image and $b.image == .lifecycle.ownership.images.baseline and $b.api.baseline.image == $s.image;
     "baseline.image is \($b.image | tojson), baseline.api.baseline.image is \($b.api.baseline.image | tojson), the run selected \($s.image | tojson) and pinned \(.lifecycle.ownership.images.baseline | tojson)"),
   verdict(($b.pods.items | length) > 0; "the artifact records no baseline pod"),
   (($b.pods.items // [])[]
    | verdict(([(.spec.initContainers // [])[] | select(.name == "baseline") | .image] == [$b.image])
        and ([.status.initContainerStatuses[]? | select(.name == "baseline") | .imageID] | length == 1 and all(.[]; . == $s.imageDigest or endswith("@" + $s.imageDigest)));
      "the baseline pod \(.metadata.name) ran \([.status.initContainerStatuses[]? | select(.name == "baseline") | .imageID] | tojson), not \($s.imageDigest)"))]
| first_fault
JQ
holds "$result" baseline "it served before the candidate booted" <<'JQ'
.lifecycle.ownership.resources.baseline.execution.completedAt as $end | ($end | at) as $done
| [verdict($done != null; "the record holds no end of the baseline Job: \($end | tojson)"),
   ((.candidate.pods.items // [])[]
    | verdict((.metadata.creationTimestamp | at) > $done;
        "the candidate pod \(.metadata.name) was created at \(.metadata.creationTimestamp | tojson), before the baseline Job ended at \($end)"))]
| first_fault
JQ
show "$result" "the fixture script's sha256" '.baseline.seedSha256'
show "$result" "the fixtures that build wrote" '.baseline.api.fixtures | "issues \(.ids | tojson); live priorities \([.priorities.priorities[]?.id] | tojson); runs \([.steps.tasks[]? | (.steps // [])[] | "\(.result) attempt \(.attempt)"] | tojson)"'
holds "$result" baseline "that build wrote the fixtures of c-stores-moved through its API, in their shapes" <<'JQ'
[verdict(.baseline.seedSha256 == .lifecycle.ownership.fixtureSha256 and (.baseline.seedSha256 | type == "string" and test("^[0-9a-f]{64}$"));
   "the baseline ran the fixture script \(.baseline.seedSha256 | tojson), and the run recorded \(.lifecycle.ownership.fixtureSha256 | tojson)"),
 (.baseline.api.fixtures | fixture_faults(false)[] | "the fixtures the baseline wrote: " + .)]
| first_fault
JQ

section old-tables
show "$result" "pg_class just before the candidate's boot" '.baseline.snapshot.relkinds | to_entries | map("\(.key) \(.value)") | join(", ")'
show "$result" "rows and tuples in the old tables" '.baseline.snapshot.populations | to_entries | map("\(.key): \(.value.nodes) rows, \(.value.tuples) tuples") | join("; ")'
show "$result" "the baseline API and old-table snapshot capture times" '"API \(.baseline.api.captured_at | tojson), snapshot \(.baseline.snapshot.captured_at | tojson)"'
holds "$result" old-tables "the old-table snapshot is at or after the API capture and before every candidate pod" <<'JQ'
.baseline.api.captured_at as $api_time | .baseline.snapshot.captured_at as $snapshot_time
| ($api_time | at) as $api_at | ($snapshot_time | at) as $snapshot_at
| [verdict($api_at != null and $snapshot_at != null;
     "the baseline API capture time is \($api_time | tojson), and its snapshot time is \($snapshot_time | tojson). Both must be parseable timestamps."),
   verdict($api_at <= $snapshot_at;
     "the old-table snapshot at \($snapshot_time | tojson) precedes the baseline API capture at \($api_time | tojson)"),
   ((.candidate.pods.items // [])[]
    | (.metadata.creationTimestamp | at) as $boot_at
    | verdict($boot_at != null and $snapshot_at < $boot_at;
        "the old-table snapshot at \($snapshot_time | tojson) must precede candidate pod \(.metadata.name | tojson) created at \(.metadata.creationTimestamp | tojson)"))]
| first_fault
JQ
holds "$result" old-tables "pg_class holds the four old names as tables before the candidate's boot" <<'JQ'
.baseline.snapshot.relkinds as $kinds
| [("priority_nodes", "priority_tuples", "workflow_nodes", "workflow_tuples") as $name
   | verdict($kinds[$name] == "r";
       "the baseline is moved already: pg_class holds \($name) as relkind \($kinds[$name] | tojson), not as a table (r), before the candidate's boot, and a boot over it moves nothing")]
| first_fault
JQ
holds "$result" old-tables "they hold more than 0 rows and tuples of priority, step and plan" <<'JQ'
.baseline.snapshot.populations as $populations
| [("priority", "step", "plan") as $kind | ("nodes", "tuples") as $rows
   | verdict(($populations[$kind][$rows] | type) == "number" and $populations[$kind][$rows] > 0;
       "the old tables hold no population of \($kind) \(if $rows == "nodes" then "rows" else "tuples" end): the count is \($populations[$kind][$rows] | tojson)")]
| first_fault
JQ

section boot
jq -R -s "$boot_program" "$output" >"$work/boot.json" 2>"$work/boot.err" ||
  fail boot "read the candidate's boot in output.txt" "$(head -c 600 "$work/boot.err")"
show "$work/boot.json" "the log that holds the move" '.prefix // "none"'
show "$work/boot.json" "its lines from the start of the migrations to the end of the move" '(.lines // []) | join("\n    ")'
holds "$work/boot.json" boot "the candidate's boot logged its migrations, the move and each line of the census before the drop with 0 differing" <<'JQ'
if .fault != null then .fault elif (.faults | length) > 0 then .faults[0] else "ok" end
JQ
holds "$work/boot.json" boot "the application container of a candidate pod ran that boot" --slurpfile result "$result" <<'JQ'
.pod as $pod
| verdict(.container == "envoy-dispatch" and any($result[0].candidate.pods.items[]; .metadata.name == $pod);
    "the boot source is pod \($pod | tojson), container \(.container | tojson). Expected envoy-dispatch in one of \([$result[0].candidate.pods.items[]?.metadata.name] | tojson).")
JQ
show "$work/boot.json" "the duration of the migrations" '.migrations_took'
show "$work/boot.json" "the duration of the move, held to no bound (no source bounds it on staging's hardware)" '.took'

section move
show "$result" "the snapshot method, before and after" '"\(.baseline.snapshot.normalization); after: \(.postmove.snapshot.normalization)"'
show "$result" "each store and kind, before the move and after it" '. as $root | tallies | map(. as $t | ($root.baseline.snapshot | getpath($t.path)) as $b | ($root.postmove.snapshot | getpath($t.path)) as $a | "\($t | tally_name): before \($b.count) sha256 \($b.digest); after \($a.count) sha256 \($a.digest)") | join("\n    ")'
holds "$result" move "the baseline snapshot holds a count and a SHA-256 digest of the old rows of each store and kind" <<'JQ'
. as $root
| [tallies[] as $t | ($root.baseline.snapshot | getpath($t.path)) as $v
   | verdict(($v.count | type) == "number" and $v.count > 0 and ($v.digest | type) == "string" and ($v.digest | test("^[0-9a-f]{64}$"));
       "the baseline snapshot holds no \(if is($v.digest | test("^[0-9a-f]{64}$")) then "count above 0" else "SHA-256 digest" end) of \($t | tally_name): \($v | tojson)")]
| first_fault
JQ
holds "$result" move "the postmove snapshot holds a count and a SHA-256 digest of the moved rows of each store and kind" <<'JQ'
. as $root
| [tallies[] as $t | ($root.postmove.snapshot | getpath($t.path)) as $v
   | verdict(($v.count | type) == "number" and $v.count > 0 and ($v.digest | type) == "string" and ($v.digest | test("^[0-9a-f]{64}$"));
       "the postmove snapshot holds no \(if is($v.digest | test("^[0-9a-f]{64}$")) then "count above 0" else "SHA-256 digest" end) of the moved rows of \($t | tally_name): \($v | tojson)")]
| first_fault
JQ
show "$result" "the moved rows were read at" '.postmove.snapshot.captured_at'
show "$result" "the writes through the views were read back at" '.postmove.api.captured_at'
holds "$result" move "the postmove snapshot read the moved rows behind the views, before the writes through them" <<'JQ'
(.postmove.snapshot.captured_at | at) as $read | (.postmove.api.captured_at | at) as $written
| [verdict(.postmove.snapshot.stage == "postmove"
       and ([.postmove.snapshot.relkinds[("priority_nodes", "priority_tuples", "workflow_nodes", "workflow_tuples")]] | all(. == "v"));
     "after the move pg_class holds \(.postmove.snapshot.relkinds | tojson), not the four old names as views (v)"),
   verdict($read != null and $written != null and $read < $written;
     "the moved rows were read at \(.postmove.snapshot.captured_at | tojson), not before the writes through the views, read back at \(.postmove.api.captured_at | tojson)")]
| first_fault
JQ
holds "$result" move "for each store and kind the count and the digest of the old rows equal those of the moved rows, by one method" <<'JQ'
. as $root
| [tallies[] as $t | ($root.baseline.snapshot | getpath($t.path)) as $b | ($root.postmove.snapshot | getpath($t.path)) as $a
   | verdict($a == $b;
       "\($t | tally_name): before the move \($b.count) rows, sha256 \($b.digest); after it \($a.count), sha256 \($a.digest)")]
  + [verdict(.baseline.snapshot.stores == .postmove.snapshot.stores;
       "the stores of the two snapshots differ beyond the listed kinds: \(.baseline.snapshot.stores | tojson) against \(.postmove.snapshot.stores | tojson)"),
     verdict(.baseline.snapshot.normalization == .postmove.snapshot.normalization
         and (.baseline.snapshot.normalization | type == "string" and length > 0);
       "the two snapshots name the methods \(.baseline.snapshot.normalization | tojson) and \(.postmove.snapshot.normalization | tojson)")]
| first_fault
JQ

section ready
show "$run_file" "the apply of the head" '[.jobs[] | select(.name | test("^staging head-apply .+ at #[1-9][0-9]*$")) | "\(.name): \(.conclusion), \(.started_at) to \(.completed_at)"] | join(", ")'
holds "$result" ready "the run applied the pull request its ownership record names" --slurpfile run_answer "$run_file" <<'JQ'
[$run_answer[0].jobs[] | select(.name | test("^staging head-apply .+ at #[1-9][0-9]*$")) | .name | capture("#(?<n>[0-9]+)$").n] as $applied
| verdict($applied == [.lifecycle.ownership.pullRequest | tostring];
    "the apply job applied #\($applied | join(", #")), and the ownership record names #\(.lifecycle.ownership.pullRequest)")
JQ
show "$result" "the candidate Deployment" '.candidate.deployment | "generation \(.metadata.generation), observed \(.status.observedGeneration), replicas \(.spec.replicas // 1), updated \(.status.updatedReplicas), ready \(.status.readyReplicas)"'
show "$result" "the candidate's versions gate" '.candidate.versionsGate | "\(.metadata.name): \([.status.conditions[]? | "\(.type)=\(.status)"] | join(", "))"'
holds "$result" ready "the candidate started and became ready, and its versions gate completed" <<'JQ'
.candidate.deployment as $d | ($d.spec.replicas // 1) as $n
| [verdict(.applied.ready == true; "the artifact records the applied candidate ready as \(.applied.ready | tojson)"),
   verdict($n > 0 and $d.status.observedGeneration == $d.metadata.generation and $d.status.updatedReplicas == $n
       and $d.status.readyReplicas == $n and $d.status.replicas == $n;
     "the candidate Deployment wants \($n) replicas at generation \($d.metadata.generation | tojson), observed \($d.status.observedGeneration | tojson), with \($d.status.replicas | tojson) total, \($d.status.updatedReplicas | tojson) updated and \($d.status.readyReplicas | tojson) ready"),
   ((.candidate.pods.items // [])[]
    | verdict(any(.status.conditions[]?; .type == "Ready" and .status == "True"); "the candidate pod \(.metadata.name) is not Ready")),
   verdict(any(.candidate.versionsGate.status.conditions[]?; .type == "Complete" and .status == "True")
       and (any(.candidate.versionsGate.status.conditions[]?; .type == "Failed" and .status == "True") | not);
     "the candidate versions gate must be Complete and not Failed. Observed \([.candidate.versionsGate.status.conditions[]? | "\(.type)=\(.status)"] | join(", ")).")]
| first_fault
JQ

section writes
show "$result" "the build that wrote through the views" '.postmove.api | "stage \(.stage), /healthz commit \(.health.commit)"'
show "$result" "the candidate it read beside" '.postmove.api.candidate_health.commit'
show "$result" "its writes" '.postmove.api.writes | "priority \(.priority); advances \(.advances.issue) -> \(.advances.priority); run \(.run)"'
holds "$result" writes "after the move the baseline build wrote a priority, an advances relation and a run through the four views" <<'JQ'
.postmove.api as $p | ("stores-moved-" + $run + "-after") as $after
| [verdict($p.stage == "postmove" and $p.health.commit == $baseline_sha and $p.baseline.commit == $baseline_sha and $p.health.db == true;
     "the writer has stage \($p.stage | tojson), health.commit \($p.health.commit | tojson), baseline.commit \($p.baseline.commit | tojson), db \($p.health.db | tojson). Expected postmove, \($baseline_sha), \($baseline_sha), true."),
   verdict($p.baseline.image == .baseline.productionProvenance.selectedBaseline.image;
     "postmove.api.baseline.image is \($p.baseline.image | tojson). Expected selected baseline image \(.baseline.productionProvenance.selectedBaseline.image | tojson)."),
   verdict($p.candidate_health.commit == $candidate_sha and $p.candidate_health.db == true;
     "the postmove reader observed candidate commit \($p.candidate_health.commit | tojson), db \($p.candidate_health.db | tojson). Expected \($candidate_sha), true."),
   verdict(($p.writes | keys_are(["advances", "priority", "run"])) and $p.writes.priority == $after
       and $p.writes.advances == {issue: $p.readbacks.after.baseline.ids.retracted, priority: $after}
       and ($p.writes.run | type == "string" and length > 0);
     "its writes are \($p.writes | tojson), not the priority \($after), the retracted issue advancing it and a run")]
| first_fault
JQ
show "$result" "the image each Pod of that build ran (imageID), and the digest the run recorded" '.postmove.imageAttestation | "\(.podImageIDs // [] | map(tostring) | join(", ")); recorded \(.recordedDigest)"'
holds "$result" writes "the build that wrote through the views ran the selected baseline image" <<'JQ'
.postmove.imageAttestation as $a | .baseline.productionProvenance.selectedBaseline.imageDigest as $digest
| [verdict($a.recordedDigest == $digest;
     "the writer's recorded baseline digest is \($a.recordedDigest | tojson), and the run selected \($digest | tojson)"),
   verdict(($a.podImageIDs | type == "array" and length > 0)
       and all($a.podImageIDs[]; type == "string" and (. == $digest or endswith("@" + $digest)));
     "the writer's Pods ran \($a.podImageIDs | tojson), not \($digest)")]
| first_fault
JQ
holds "$result" writes "each write reads back through that build and through the candidate, and both builds read every fixture alike" <<'JQ'
.postmove.api as $p | $p.readbacks as $r
| [((["before", "baseline"], ["before", "candidate"]) as $side
    | $r | getpath($side) | fixture_faults(false)[] | "the \($side[1]) read \($side[0]) the writes: " + .),
   ((["after", "baseline"], ["after", "candidate"]) as $side
    | $r | getpath($side) | fixture_faults(true)[] | "the \($side[1]) read \($side[0]) the writes: " + .),
   verdict(($r.before.baseline | without_revision) == ($r.before.candidate | without_revision);
     "before the writes the baseline read is \($r.before.baseline | without_revision | tojson), and the candidate read is \($r.before.candidate | without_revision | tojson)"),
   verdict(($r.before.baseline | without_revision) == (.baseline.api.fixtures | without_revision);
     "before the writes the baseline read is \($r.before.baseline | without_revision | tojson), and the pre-move fixture read is \(.baseline.api.fixtures | without_revision | tojson)"),
   verdict(($r.after.baseline | without_revision) == ($r.after.candidate | without_revision);
     "after the writes the baseline read is \($r.after.baseline | without_revision | tojson), and the candidate read is \($r.after.candidate | without_revision | tojson)"),
   ((["after", "baseline"], ["after", "candidate"]) as $side
    | ($r | getpath($side)) as $read
    | verdict(any($read.priorities.priorities[]; .id == $p.writes.priority)
        and any($read.steps.tasks[]? | (.steps // [])[]; .id == $p.writes.run)
        and ($read.issue_states.retracted | own_advances) == [$p.writes.advances.priority];
      "the \($side[1]) read \($side[0]) the writes lacks one: the priority \($p.writes.priority), the run \($p.writes.run) or the advances \($p.writes.advances | tojson)")),
   verdict(.candidate.readbacks | fixture_faults(true) | length == 0;
     "the candidate's reader read: \(.candidate.readbacks | fixture_faults(true) | first)")]
| first_fault
JQ

section restore
show "$result" "its route" '.lifecycle.restore.route'
show "$result" "its success" '.lifecycle.restore.success'
show "$result" "the image it applied" '.lifecycle.restore.image'
show "$result" "its versions gate" '.lifecycle.restore.versionsGate | "\(.metadata.name), image \(container("versions") | map(.image) | join(", ")), DATABASE_URL from \(container("versions") | map(database_secret[]) | join(", ")): \([.status.conditions[]? | "\(.type)=\(.status)"] | join(", "))"'
show "$result" "its apply record" '.lifecycle.restore.record | tojson'
show "$result" "the build staging serves after it" '.lifecycle.servedBuild | "commit \(.commit), db \(.db)"'
show "$result" "the bindings after it" '.lifecycle.binding | "Deployment \(.deployment), versions gate \(.versions)"'
show "$result" "the ordinary callers reopened" '.lifecycle.reopen.reopened'
show "$result" "the objects cleanup removed" '[.lifecycle.cleanup.resources | to_entries[] | "\(.value.kind) \(.value.id): removed \(.value.removed)"] | join("\n    ")'
holds "$result" restore "the restore applied main again by its route, and its versions gate admitted it" <<'JQ'
.lifecycle.restore as $r | ($r.versionsGate | container("versions")) as $gate
| [verdict($r.success == true;
     "the restore did not succeed (success \($r.success | tojson)); its versions gate is \([$r.versionsGate.status.conditions[]? | "\(.type)=\(.status)"] | join(", "))"),
   verdict(any($r.versionsGate.status.conditions[]?; .type == "Complete" and .status == "True")
       and (any($r.versionsGate.status.conditions[]?; .type == "Failed" and .status == "True") | not);
     "the restore's versions gate refused it: \([$r.versionsGate.status.conditions[]? | "\(.type)=\(.status) \(.reason // "")"] | join(", "))"),
   verdict($r.route | type == "string" and length > 0; "the restore names no route: \($r.route | tojson)"),
   verdict($r.image == .lifecycle.ownership.images.baseline and ($gate | length == 1) and $gate[0].image == $r.image;
     "the restore applied \($r.image | tojson) and its versions gate ran \($gate | map(.image) | tojson), and main pins \(.lifecycle.ownership.images.baseline | tojson)"),
   verdict($r.record.operation == "restore" and $r.record.pullRequest == null and $r.record.appliedCommit == $run_head
       and ($r.record.runId | tostring) == $run and $r.record.targeted == false;
     "the restore's apply record is \($r.record | tojson), not an untargeted restore of main at \($run_head) by run \($run)")]
| first_fault
JQ
holds "$result" restore "staging serves the build of BASELINE_SHA again, on its ordinary bindings, to its reopened callers" <<'JQ'
.lifecycle as $l | ($l.restore.versionsGate | container("versions")) as $gate
| [verdict($l.servedBuild == $l.restore.servedBuild and $l.servedBuild.commit == $baseline_sha and $l.servedBuild.db == true;
     "lifecycle.servedBuild is \($l.servedBuild | tojson), and restore.servedBuild is \($l.restore.servedBuild | tojson). Expected equal health reads with commit \($baseline_sha) and db true."),
   verdict(($l.binding.deployment | type == "string" and length > 0) and $l.binding.versions == $l.binding.deployment
       and $l.binding.deployment != $l.ownership.resources.binding.id;
     "after the restore the Deployment reads \($l.binding.deployment | tojson) and the versions gate \($l.binding.versions | tojson), and the run's own binding is \($l.ownership.resources.binding.id)"),
   verdict(($gate | length == 1) and ($gate[0] | database_secret) == [$l.binding.versions];
     "the restore's versions gate reads DATABASE_URL from \($gate | map(database_secret) | tojson), not \($l.binding.versions | tojson)"),
   verdict($l.reopen.reopened == true; "the ordinary callers were not reopened: \($l.reopen | tojson)")]
| first_fault
JQ
holds "$result" restore "cleanup dropped the run's own database and removed exactly the objects the ownership record names" <<'JQ'
.lifecycle as $l | ("stores_moved_" + $run) as $db
| [verdict($l.cleanup.closed == true; "the cleanup record is closed: \($l.cleanup.closed | tojson)"),
   verdict($l.cleanup.resources == $l.ownership.resources;
     "cleanup.resources is \($l.cleanup.resources | tojson), and ownership.resources is \($l.ownership.resources | tojson)"),
   verdict($l.cleanup.resources.database.kind == "database" and $l.cleanup.resources.database.id == $db
       and $l.cleanup.resources.database.removed == true;
     "the run's own database is \($l.cleanup.resources.database | tojson), not \($db) removed"),
   ($l.cleanup.resources | to_entries[] | verdict(.value.removed == true; "cleanup did not remove \(.value.kind) \(.value.id)"))]
| first_fault
JQ

section output
last_line="$(jq -R -s -r 'split("\n") | map(select(length > 0)) | last // ""' "$output")"
printf '  the final nonempty line of the kept output: %s\n' "${last_line:-none}"
[[ "$last_line" == "PASS: "* ]] ||
  fail output "the kept output ends on its PASS line" "its final nonempty line is '$last_line'"
pass output "the kept output ends on its PASS line"
skipped="$(grep -nE '^(\[[^]]*\] )?SKIP' "$output" || true)"
[[ -z "$skipped" ]] || fail output "the kept output holds no SKIP line" "${skipped:0:600}"
pass output "the kept output holds no SKIP line"
sections="$(grep '^== lifecycle ' "$output" | cut -c 14- | tr '\n' ' ' || true)"
[[ "$sections" == 'baseline quiesce postmove test restore reopen cleanup ' ]] ||
  fail output "the kept output holds the lifecycle's sections in order" "its sections are '$sections'"
pass output "the kept output holds the lifecycle's sections in order"

replaced_reads=()
[[ -z "${STAGING_RUN_FILE:-}" ]] || replaced_reads+=("STAGING_RUN_FILE (run and jobs)")
[[ -z "${STAGING_EVIDENCE_DIR:-}" ]] || replaced_reads+=("STAGING_EVIDENCE_DIR (artifact files)")
if ((${#replaced_reads[@]} > 0)); then
  printf -v replacements '%s, ' "${replaced_reads[@]}"
  pass stores-moved-staging "CONTROL - not staging evidence: all machine-readable clauses passed for run $STAGING_RUN_ID of $STAGING_REPOSITORY, candidate $CANDIDATE_SHA, baseline $BASELINE_SHA. Replaced reads: ${replacements%, }."
else
  pass stores-moved-staging "all machine-readable clauses passed for run $STAGING_RUN_ID of $STAGING_REPOSITORY, candidate $CANDIDATE_SHA, baseline $BASELINE_SHA. The tester must compare the printed production observation with its prior Dispatch record before recording a result."
fi
