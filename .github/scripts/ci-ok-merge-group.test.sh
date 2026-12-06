#!/usr/bin/env bash
# Tests for `ci-ok-merge-group.sh`, which the ci-ok-merge-group job of ci.yaml runs: the verdict of a
# merge group, which needs no job, waits in place for each job it judges, and judges them by one
# rule. The file starts with the inventory of what it judges, the declared set, written before the
# script:
#
# - I1, over the repository's own .github/workflows: the declared set names, at the top level,
#   every job of ci.yaml but those CI_OK_EXEMPT names, `changes` among them, and that is exactly
#   the needs: of the ci-ok job; under each caller it judges, every job of the file that caller
#   calls, each with the names GitHub lists its legs under and as many legs as its matrix makes
#   (read here with yq); no job of a caller CI_OK_EXEMPT names, though another caller of the same
#   file keeps it; and neither verdict job, ci-ok or ci-ok-merge-group.
# - I2, over GitHub's own listings of past runs (testdata/ci-ok-merge-group, whose README.md gives
#   each file's capture command), each read with the workflow files of its run's own head, never
#   with this checkout's: every job a listing holds, but the exempt ones and the verdict, is exactly
#   one entry of the declared set, by the name of a leg or a name of the whole job; and in a
#   listing of a run that listed every job its head declares, each job of ci.yaml the set holds,
#   and every entry under a caller that ran (one the run does not list under its own name as
#   skipped), is listed, a matrix job with each of its legs or once as a whole, a job listed as
#   skipped, such as one a failed need skipped, as much as any other. The raw listing of run
#   47251097814, whose group the queue removed before its jobs ended, lacks exactly one job its
#   head declares, dispatch-browser / merge.
#
# The declared set is what `ci-ok-merge-group.sh judged <workflows dir>` prints. It reads
# <dir>/ci.yaml and each file a job of it calls (`uses: ./.github/workflows/<f>`, read as
# <dir>/<f>), as the repository's .github/workflows and each testdata/ci-ok-merge-group/
# workflows-<head sha>/ hold them; the latter are cut to the fields the set reads, and a field a
# job lacks is there as null, which reads as no field. It prints one JSON array, one object per
# job of ci.yaml that the verdict judges (every job but those `.env.CI_OK_EXEMPT` names, read from
# the file), in the file's order. A job that runs steps is
#
#   {"id": "<job id>", "legs": ["<name>", ...], "whole": ["<name>", ...]}
#
# legs: the names GitHub lists the job under, one per leg: its `name:`, which holds no `${{` (the
# refusals below), or its id when it has none; for a matrix job (a mapping of lists of plain
# values), one name per combination of the values, `<id> (<value>, ...)` when it has no `name:`,
# else its `name:` with each `${{ matrix.<key> }}` read as that leg's value. whole: for a matrix
# job, the names GitHub lists the job under once when it ended before its legs were made, its id
# and its `name:` text with the `${{ … }}` unevaluated; [] for a job with no matrix. A job that
# calls a file is
#
#   {"id": "<job id>", "whole": ["<name>"], "calls": "<f>", "jobs": [<object of the first shape>, ...]}
#
# whole: the name GitHub lists the caller under once when it skipped the whole call, its `name:` or
# its id; calls: the file it calls; jobs: one object for each job of that file, in the file's order,
# each name in it prefixed with `<the caller's name> / `. A caller has no legs of its own. `judged`
# reads no expression in a name but a matrix job's `${{ matrix.<key> }}` with text around it, none
# in a matrix value, and one level of call, so it exits non-zero, naming the job on stderr
# (`<the caller's name> / <id>` for a job of a called file), on a job whose `name:` is exactly one
# `${{ … }}`, `${{ matrix.<key> }}` included, which GitHub lists, when it skips the job, under the
# expression's text with no `${{ }}`, on a job whose `name:` holds any other `${{ … }}` (any at
# all, for a job with no matrix), on a caller whose `name:` holds any, and on a
# matrix job, with a `name:` or none, whose matrix holds one in a value, each of which GitHub lists
# under the names the expressions evaluate to, and on a job of a called file that calls a file
# itself, whose jobs GitHub lists as `<caller> / <inner caller> / <job>`. A job is listed when every
# name of its legs is listed or any name of its whole is; a caller when its whole is or each of its
# jobs is. So dispatch-browser's jobs hold {"id": "shard", "legs":
# ["dispatch-browser / shard (1)", ..., "dispatch-browser / shard (6)"], "whole":
# ["dispatch-browser / shard"]}, and at the head of run 47369406079 envoy-e2e-local's jobs hold
# envoy-refill-legs with the whole names "envoy-e2e-local / envoy-refill-legs" and
# "envoy-e2e-local / envoy-refill (${{ matrix.scenario }})", the name GitHub listed it under as job
# 145177488114.
#
# Then the rows of the wait, `ci-ok-merge-group.sh wait` (its header says what it does), each named
# by the row of the plan's state table (S) or trace (R, N) it holds. Each runs the wait with the real
# gh against the stand-in GitHub, .github/scripts/ci-ok-merge-group-stand-in.py (its header names
# the files a row writes and what each makes it answer), reached as gh-read.test.sh reaches its
# own: GH_HOST=github.localhost through HTTP_PROXY, and GITHUB_API_URL=http://api.github.localhost
# through http_proxy, so the poll's curl reaches it too, and its logs count every request. Time is
# a fake clock, one file the stand-in GitHub and three stand-ins first on the wait's PATH read:
# `date` answers it; `sleep` moves it and records each call with its fake start and end; and
# `timeout` runs its command as a process group of its own, whose shell registers the command's
# simulated deadline with the stand-in GitHub, and has that acknowledged, before it execs the
# command. Each request latency and shell delay moves that same clock only as far as the earliest
# deadline, which kills the command and its descendants, and the timeout returns 124. Each step
# runs under its bound the same way. The stand-ins reach that clock from bash itself (/dev/tcp),
# over the stand-in GitHub's clock channel, so reaching it starts no process of its own. A
# stand-in ci-ok-replace.sh, the replacement script's agreed form, writes a class line a job on
# stderr, moves the clock by the seconds a row gives it, and logs each call with its environment,
# its lines, the reads it made and the jobs file it was given; it prints no stdout line in the rows
# before the replacement path's, and in those it runs the stand-in GitHub's `replace`, which reads
# GitHub through the stand-in GitHub as the real script does and answers by the replacement work's
# rules, dispatching the replacement runs a row's plan gives (the fixture README, "What the rows of
# a replacement build"). The stand-in GitHub only moves the clock by a latency a row gives a route,
# so every fake second of a row is a sleep, a latency, a call of the script, a step or a cut, and a
# row can hold the wait's whole time to them. Each NC row runs the one mutation it names on a copy
# of the scripts under its own mktemp -d (or of the stand-in GitHub's, for a mutation of the
# stand-in of the replacement script), except R35j (b)/(c)'s executable log-reader controls.
# Each passes only when the assertion it names fails for that mutation or log reader. Rows R35i,
# R35l, R35n, R35o, R35q and R42c's second-40 case, which hold a cap of the calls on one full read,
# also run a copy that makes fewer calls than the cap allows, an alternate the cap permits, which
# passes only when that same assertion holds. A row
# that bounds the tail asserts R1's one sleep: at most one sleep call overlaps the time from the
# last judged job's end to the end of the wait (or of the job's last step, for a row that runs
# them), a sleep in progress at that end counting as that one, and its part after that end is at
# most 30 fake seconds. A job under replacement ends, for that bound, at the full read whose call
# of the stand-in script first printed `replaced` for its work, which the stand-in's log of its
# calls gives (replaced_read), never at the completion GitHub gives its run: so a row where that
# read is the last asserts no sleep from its start on, and checks that the wait's log names that
# read as the run's end for the 30-second bound (bound_logged).
#
# Then the rows of the job's steps after the wait, the subcommands `refuse`, `verdict`, `hold` and
# `reconcile`, each run as the ci-ok-merge-group job runs it: after the wait, in the same
# RUNNER_TEMP, each under its step's if: on a merge group's first attempt (the verdict always, the
# hold where the verdict failed, the reconcile where it did not, with CONCLUSION the job's status
# then, and the upload of merge-group-work before the verdict where the wait asked for it), on the
# same fake clock and against the same stand-in GitHub. They run the real ci-ok.sh,
# ci-ok-hold.sh and ci-ok-reconcile.sh, each behind a spy that logs its call and env; the spy of
# ci-ok.sh spends the fake seconds a row gives the verdict's own judging. A stand-in git answers the
# hold's git ls-remote from the refs a row gives, as ci-ok-report.test.sh drives ci-ok-hold.sh. A
# row whose time runs to the end of the job holds it to the sleeps, the latencies, the calls of the
# script, the cuts and those steps' own fake times.
#
# R40 and the rows of the plan's table "How each end of the wait reaches the queue" run the job as
# GitHub's runner runs it (job_by_ifs): each step of the repository's own ci.yaml's ci-ok-merge-group
# job in its order, started where its if: holds, read with ci_router_outputs.Evaluator over the
# steps' outcomes and GitHub's implicit success(), each running the subcommand its run: names. R50
# runs the step of main-bypass-check.yaml that reads a merge group's ci-ok on a push to main, its
# run: text as the workflow holds it, with the real gh against the same stand-in GitHub.
#
# The file runs under an outer real guard, so a request nothing cuts fails the file rather than
# hanging the job. Each command also has a 600-second real harness guard, whose expiry fails the
# part by name, never as a simulated status 124. The outer guard is 20 minutes, and 40 for the file
# in series (the parts' paragraph below), which takes about twice the real time of 2 parts. A
# process stopped before its end, by a guard or a harness failure, prints what it holds before it
# removes its scratch: a part its last case and its stand-in GitHub's log, which names each command
# and request still in flight; the first process each part's log and the lines of its last case.
#
# Its cases run in parts beside each other, one a process with its own stand-in GitHub, fake clock,
# scratch and state, as many as nproc says from 2 to 4 (the parts' paragraph below): each case is
# one unit of the parts' work, `if case_; then echo "case ..."; ...; fi`, but the inventory and the
# rule rows, which read the declared sets I2 writes, are one unit together. A case leaves nothing
# another case reads, and the definitions and setups the cases share stand outside every case.
#
# It needs jq, mikefarah's yq v4, the real gh (not a wrapper), curl, unzip and python3.
#
# Run from anywhere: .github/scripts/ci-ok-merge-group.test.sh
set -euo pipefail
shopt -s inherit_errexit

if [ -z "${CI_OK_MERGE_GROUP_TEST_LIMITED:-}" ]; then
  export CI_OK_MERGE_GROUP_TEST_LIMITED=1
  limit=1200
  [ "${CI_OK_MERGE_GROUP_TEST_PARTS:-}" != 1 ] || limit=2400
  exec timeout -k 10 "$limit" "${BASH_SOURCE[0]}" "$@"
fi

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(cd "$script_dir/../.." && pwd)
work=$(mktemp -d)
servers=()
reported=''
# cleanup: stops what this process started (the parts, or a part's stand-in GitHub, whose SIGTERM
# kills every command group it still holds and logs each command and request still in flight) and
# waits for it. Where this process did not reach its end, it then prints what those left before it
# removes its scratch: a part its last case and its stand-in GitHub's log, the first process each
# part's log and the lines of each part's last case.
cleanup() {
  local status=$? pid k last
  [ ${#servers[@]} -eq 0 ] || kill "${servers[@]}" 2> /dev/null || true
  for pid in "${servers[@]}"; do wait "$pid" 2> /dev/null || true; done
  if [ "$status" != 0 ] && [ -n "${CI_OK_MERGE_GROUP_TEST_PART:-}" ]; then
    last=$(cat "$CI_OK_MERGE_GROUP_TEST_CASES/part-$CI_OK_MERGE_GROUP_TEST_PART.last" 2> /dev/null || echo none)
    echo "this part exited $status in case $last; its stand-in GitHub's log:" >&2
    sed 's/^/  /' "$work/server.err" >&2 || true
  elif [ "$status" != 0 ] && [ -z "$reported" ] && [ -d "$work/cases" ]; then
    echo "ci-ok-merge-group.test.sh exited $status before every part had ended; what each part left:"
    for ((k = 0; k < parts; k++)); do
      last=$(cat "$work/cases/part-$k.last" 2> /dev/null || echo none)
      echo "part $((k + 1)) of $parts, outside its cases:"
      sed 's/^/  /' "$work/part-$k.log" || true
      echo "part $((k + 1)) of $parts, its last case, $last:"
      [ ! -f "$work/cases/$last" ] || sed 's/^/  /' "$work/cases/$last" || true
    done
  fi
  rm -rf -- "$work"
}
trap cleanup EXIT
trap 'exit 143' TERM

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# The parts. With no CI_OK_MERGE_GROUP_TEST_PART set, this process starts the parts, each this file
# run again with it set to the part's number, beside each other: as many as nproc says, at least 2
# and at most 4, unless CI_OK_MERGE_GROUP_TEST_PARTS names the number (1 runs every case in one
# part, to time the file in series). Each part has its own stand-in GitHub, fake clock, scratch and
# state, makes every definition and every setup the cases share, and runs only the cases case_
# gives it, each case's lines into a file of their own. Once every part has ended, this process
# prints those files in the file's order, then what each part printed outside its cases, and counts
# every part's passes and failures, a part that did not reach its end being one more failure.
if [ -z "${CI_OK_MERGE_GROUP_TEST_PART:-}" ]; then
  parts=${CI_OK_MERGE_GROUP_TEST_PARTS:-}
  if [ -z "$parts" ]; then
    parts=$(nproc)
    [ "$parts" -ge 2 ] || parts=2
    [ "$parts" -le 4 ] || parts=4
  fi
  mkdir "$work/cases"
  for ((part = 0; part < parts; part++)); do
    CI_OK_MERGE_GROUP_TEST_PART=$part CI_OK_MERGE_GROUP_TEST_PARTS=$parts CI_OK_MERGE_GROUP_TEST_CASES=$work/cases \
      "${BASH_SOURCE[0]}" > "$work/part-$part.log" 2>&1 &
    # The trap ends a part still running when this process ends early, as it ends a stand-in.
    servers+=("$!")
  done
  statuses=()
  for ((part = 0; part < parts; part++)); do
    statuses[part]=0
    wait "${servers[part]}" || statuses[part]=$?
  done
  servers=()
  reported=yes
  for case_file in "$work/cases/"[0-9]*; do
    [ ! -f "$case_file" ] || cat "$case_file"
  done
  server_errors=''
  for ((part = 0; part < parts; part++)); do
    if [ -s "$work/part-$part.log" ]; then
      echo "part $((part + 1)) of $parts, outside its cases:"
      sed 's/^/  /' "$work/part-$part.log"
    fi
    if read -r passed failed 2> /dev/null < "$work/cases/part-$part.counts"; then
      PASS=$((PASS + passed)) FAIL=$((FAIL + failed))
      server_errors+=$(cat "$work/cases/part-$part.server.err")
    else
      last=$(cat "$work/cases/part-$part.last" 2> /dev/null || echo none)
      check "part $((part + 1)) of $parts ran to its end (it exited ${statuses[part]}; the lines of its last case, $last, follow)" false
      [ ! -f "$work/cases/$last" ] || sed 's/^/      /' "$work/cases/$last"
    fi
  done
  check "the stand-in GitHub of each part logged no error of its own" "$(is "$server_errors" "")"
  summary "ci-ok-merge-group.sh's declared set, rule, NEEDS builder, overlay and wait hold every case"
  exit 0
fi
part=$CI_OK_MERGE_GROUP_TEST_PART
parts=$CI_OK_MERGE_GROUP_TEST_PARTS
cases_dir=$CI_OK_MERGE_GROUP_TEST_CASES
exec {part_out}>&1 {part_err}>&2

# case_: starts the case that follows it (`if case_; then echo "case ..."; ...; fi`) and says
# whether this part runs it; when it does, every line of the case goes to a file of its own, which
# the first process prints in the file's order. A part runs every parts-th unit of the cases: one
# case, or the cases from group_ to group_end, which share files one of them writes.
case_k=0
unit_k=-1
unit=''
case_() {
  local k=$case_k
  case_k=$((case_k + 1))
  [ -n "$unit" ] || unit_k=$((unit_k + 1))
  [ $((unit_k % parts)) = "$part" ] || return 1
  exec > "$cases_dir/$(printf '%04d' "$k")" 2>&1
  printf '%04d\n' "$k" > "$cases_dir/part-$part.last"
}
# group_ <why>: the cases up to group_end are one unit, for that reason.
group_() { unit=$1; unit_k=$((unit_k + 1)); }
group_end() { unit=''; }
# cases_done: the part's own output again, after its last case.
cases_done() { exec 1>&"$part_out" 2>&"$part_err"; }

data=$script_dir/testdata/ci-ok-merge-group

# The jq every check below starts from.
# listed_as: the names a job of ci.yaml is listed under, read for a job the verdict does not judge:
# its id, its `name:`, and for a `name:` that is an expression each name it can evaluate to and the
# expression's own text, which GitHub lists a skipped job under (run 47317346894's private-names).
# exempt: those names of every job CI_OK_EXEMPT names and of both verdict jobs, and the name of each
# of them that calls a file, whose jobs GitHub lists under it.
# legs and whole: the names GitHub lists a job under, as this file reads its matrix (the header's
# shapes); a matrix whose legs it cannot name is an error naming the job.
# entries: every entry of a declared set, each job a caller calls included, with that caller;
# entry_name: how a check names one.
read -r -d '' lib <<'JQ' || true
def listed_as($id; $job):
  ($job.name // null) as $n
  | [$id]
    + if $n == null then []
      elif ($n | test("\\$\\{\\{")) then
        [$n | scan("'([^']*)'") | .[0]] + [($n | sub("^\\$\\{\\{\\s*"; "") | sub("\\s*\\}\\}$"; "")), $n]
      else [$n] end;
def exempt:
  .jobs as $jobs
  | [((.env.CI_OK_EXEMPT // "[]") | fromjson) + ["ci-ok", "ci-ok-merge-group"] | unique | .[]
     | select(. as $j | $jobs | has($j))] as $ids
  | {names: ([$ids[] | listed_as(.; $jobs[.])[]] | unique),
     callers: [$ids[] | select(($jobs[.].uses // null) != null) | ($jobs[.].name // .)]};
def is_exempt($x): . as $n | any($x.names[]; . == $n) or any($x.callers[]; . as $c | $n | startswith($c + " / "));
def legs($p; $id; $job):
  ($job.strategy.matrix // null) as $m | ($job.name // null) as $n
  | if $m == null then [$p + ($n // $id)]
    elif ($m | type) == "object" and ($m | length) > 0
      and all($m[]; type == "array" and length > 0 and all(.[]; type == "string" or type == "number" or type == "boolean"))
      and ($n == null or ($n | test("\\$\\{\\{ *matrix\\.[A-Za-z0-9_-]+ *\\}\\}")))
    then [$m | to_entries | map(.key as $k | .value | map({($k): .})) | combinations | add]
      | map(. as $c | $p + (if $n == null then "\($id) (\([$c[] | tostring] | join(", ")))"
                            else $n | gsub("\\$\\{\\{ *matrix\\.(?<k>[A-Za-z0-9_-]+) *\\}\\}"; $c[.k] | tostring) end))
    else error("\($p)\($id): a matrix whose legs this test cannot name: \($m | tojson)") end;
def whole($p; $id; $job):
  if ($job.strategy.matrix // null) == null then [] else [$p + $id] + [$job.name // empty | $p + .] | unique end;
def entries: .[] | {caller: null, id, legs, whole}, (.id as $c | (.jobs // [])[] | {caller: $c, id, legs, whole});
def names: (.legs // [])[], .whole[];
def entry_name: if .caller then "\(.caller) / \(.id)" else .id end;
JQ

# found <program> <jq option>...: the lines a check's jq program prints, the mismatches it finds,
# run with -n over the files its options name. A program that fails prints that it could not run,
# so a check that could not read its input fails rather than pass on an empty answer.
found() {
  local out
  if out=$(jq -n -r "${@:2}" "$lib $1" 2>&1); then
    printf '%s' "$out"
  else
    printf 'the check could not run: %s' "$out"
  fi
}

# held <description> <mismatches>: one check that passes when there are no mismatches, and lists
# each one under its FAIL line otherwise.
held() {
  check "$1" "$(is "$2" "")"
  if [ -n "$2" ]; then
    sed 's/^/      /' <<<"$2"
  fi
}

# workflows <dir> <out>: <dir>/ci.yaml and each file a job of it calls, read with yq into one JSON
# object, {"ci": <ci.yaml>, "files": {"<f>": <that file>}}, at <out>.
workflows() {
  local dir=$1 out=$2 f
  yq -o=json '.' "$dir/ci.yaml" > "$out.ci"
  : > "$out.files"
  while IFS= read -r f; do
    yq -o=json '.' "$dir/$f" | jq -c --arg f "$f" '{($f): .}' >> "$out.files"
  done < <(jq -r '[.jobs[] | .uses // empty | select(startswith("./.github/workflows/")) | ltrimstr("./.github/workflows/")] | unique[]' "$out.ci")
  jq -n -c --slurpfile ci "$out.ci" --slurpfile files "$out.files" '{ci: $ci[0], files: ($files | add // {})}' > "$out"
}

# declared <workflows dir> <out>: the declared set `ci-ok-merge-group.sh judged` prints for that
# directory, at <out>. When the script fails or prints no JSON array, the case fails here by one
# check naming the call and what it wrote on stderr, and the case's other checks do not run, since
# they would read nothing.
declared() {
  local dir=$1 out=$2 status=0
  "$script_dir/ci-ok-merge-group.sh" judged "$dir" > "$out" 2> "$out.err" || status=$?
  if [ "$status" = 0 ] && jq -e 'type == "array"' "$out" > /dev/null 2>&1; then
    return 0
  fi
  check "ci-ok-merge-group.sh judged ${dir#"$repo/"} prints the declared set (it exited $status: $(tr '\n' ' ' < "$out.err"))" false
  return 1
}

group_ "the rule rows read the declared sets I2 writes"
if case_; then
echo "case: I1, the declared set of the repository's own ci.yaml"
real=$repo/.github/workflows
workflows "$real" "$work/real-workflows.json"
w=(--slurpfile w "$work/real-workflows.json" --slurpfile d "$work/real-declared.json")
exempt_callers=$(found '$w[0].ci | exempt | .callers | join(", ")' --slurpfile w "$work/real-workflows.json")
if declared "$real" "$work/real-declared.json"; then
  held "the top level names every job of ci.yaml but those CI_OK_EXEMPT names, changes among them" "$(found '
    ($w[0].ci.env.CI_OK_EXEMPT | fromjson) as $x
    | [$w[0].ci.jobs | keys_unsorted[] | select(. as $j | any($x[]; . == $j) | not)] as $want
    | [$d[0][].id] as $have
    | ($have - $want | map("declared, but CI_OK_EXEMPT names it or ci.yaml has no such job: \(.)")[]),
      ($want - $have | map("judged, but not declared: \(.)")[]),
      ($have | group_by(.) | map(select(length > 1) | "declared \(length) times: \(.[0])")[])' "${w[@]}")"
  held "and they are exactly the needs: of the ci-ok job" "$(found '
    ($w[0].ci.jobs["ci-ok"].needs | if type == "string" then [.] else . end) as $needs | [$d[0][].id] as $have
    | ($have - $needs | map("declared, but ci-ok does not need it: \(.)")[]), ($needs - $have | map("ci-ok needs it, but it is not declared: \(.)")[])' "${w[@]}")"
  held "neither verdict job, ci-ok or ci-ok-merge-group, is in it" "$(found '
    $d[0] | entries | . as $e | (if .caller == null then .id else empty end), names
    | select(. == "ci-ok" or . == "ci-ok-merge-group" or startswith("ci-ok / ")
      or startswith("ci-ok-merge-group / ")) | "\($e | entry_name): \(.)"' "${w[@]}")"
  held "no job of a caller CI_OK_EXEMPT names ($exempt_callers) is in it" "$(found '
    ($w[0].ci | exempt | .callers) as $xc
    | $d[0] | entries | . as $e | (if .caller == null then .id else empty end), names
    | select(. as $n | any($xc[]; . as $c | $n == $c or ($n | startswith($c + " / ")))) | "\($e | entry_name): \(.)"' "${w[@]}")"
  held "each caller it judges is listed under its own name when the whole call is skipped, names the file it calls, and has no legs of its own" "$(found '
    $w[0].ci.jobs as $jobs
    | $d[0][] | select(($jobs[.id].uses // null) != null) | . as $e | ($jobs[.id].name // .id) as $name
    | ($jobs[.id].uses | ltrimstr("./.github/workflows/")) as $f
    | (if .whole != [$name] then "\(.id): whole \(.whole | tojson), want [\($name | tojson)]" else empty end),
      (if .calls != $f then "\(.id): calls \(.calls | tojson), want \($f | tojson)" else empty end),
      (if has("legs") then "\(.id): legs \(.legs | tojson), want none" else empty end),
      (if (.jobs | type) != "array" then "\(.id): jobs \(.jobs | tojson), want an array" else empty end)' "${w[@]}")"
  held "under each caller it judges, every job of the file it calls, each with the names GitHub lists its legs under" "$(found '
    $w[0].ci.jobs as $jobs
    | $d[0][] | select(($jobs[.id].uses // null) != null) | . as $e | ($jobs[.id].name // .id) as $name
    | $w[0].files[$jobs[.id].uses | ltrimstr("./.github/workflows/")].jobs as $called
    | ([($e.jobs // [])[].id] | sort) as $have | ($called | keys | sort) as $want
    | (if $have != $want then "\($e.id): jobs \($have | tojson), want those of the file it calls, \($want | tojson)" else empty end),
      (($e.jobs // [])[] | select($called[.id] != null) | . as $j
       | legs($name + " / "; .id; $called[.id]) as $legs | whole($name + " / "; .id; $called[.id]) as $whole
       | (if (.legs | sort) != ($legs | sort) then "\($e.id) / \(.id): legs \(.legs | tojson), want \($legs | tojson)" else empty end),
         (if (.whole | sort) != ($whole | sort) then "\($e.id) / \(.id): whole \(.whole | tojson), want \($whole | tojson)" else empty end))' "${w[@]}")"
  held "each of those jobs with as many legs as its matrix makes, read with yq" "$(found '
    $w[0].ci.jobs as $jobs
    | $d[0][] | select(($jobs[.id].uses // null) != null) | . as $e
    | $w[0].files[$jobs[.id].uses | ltrimstr("./.github/workflows/")].jobs as $called
    | ($e.jobs // [])[] | select($called[.id] != null)
    | ([($called[.id].strategy.matrix // {})[] | length] | reduce .[] as $n (1; . * $n)) as $count
    | select((.legs | length) != $count) | "\($e.id) / \(.id): \(.legs | length) legs, and its matrix makes \($count)"' "${w[@]}")"
  held "each job of ci.yaml it judges that runs steps is listed under its own name, or a matrix job under each leg" "$(found '
    $w[0].ci.jobs as $jobs
    | $d[0][] | select(($jobs[.id].uses // null) == null) | . as $e
    | legs(""; .id; $jobs[.id]) as $legs | whole(""; .id; $jobs[.id]) as $whole
    | (if (.legs | sort) != ($legs | sort) then "\(.id): legs \(.legs | tojson), want \($legs | tojson)" else empty end),
      (if (.whole | sort) != ($whole | sort) then "\(.id): whole \(.whole | tojson), want \($whole | tojson)" else empty end),
      (if has("jobs") or has("calls") then "\(.id): it calls no file, yet carries jobs or calls" else empty end)' "${w[@]}")"
fi
fi

# Each captured run with a jobs listing, with the listing's file and what the case holds it to:
# `ended`, a listing of a run that listed every job its head declares, where every job it lists is
# one entry, and each job of ci.yaml the set holds and every entry under a caller that ran is
# listed; `mapped`, the first clause alone, for the pages of runs read while they ran (jobsroute-*),
# both attempts of re-run run 47327695112, and run 47376410725, whose open jobs were cancelled,
# some before their legs were made; `raw`, the first clause, and the one entry it never lists is
# dispatch-browser / merge.
listings=(
  "47066326538 jobs-47066326538.json ended"
  "47226227529 jobs-47226227529.json ended"
  "47251097814 jobs-47251097814.json raw"
  "47251097814 jobs-47251097814-recovery.json ended"
  "47317346894 jobs-47317346894.json ended"
  "47327695112 jobs-47327695112-attempt1.json mapped"
  "47327695112 jobs-47327695112-latest.json mapped"
  "47369406079 jobsroute-47369406079.json mapped"
  "47370278761 jobsroute-47370278761.json mapped"
  "47373433991 jobsroute-47373433991.json mapped"
  "47376410725 jobs-47376410725.json mapped"
)
# The jobs GitHub listed once as a whole, before their legs were made, each with the entry it is: a
# matrix job its own `if:` skipped on the pull-request lane (47317346894), one its own `if:` skipped
# under the other caller of its file, listed under its `name:` unevaluated (47369406079), and one
# cancelled before its legs were made (47376410725).
wholes=(
  "47317346894|dispatch-browser-pr / alone|dispatch-browser-pr / alone"
  "47369406079|envoy-e2e-local / envoy-refill (\${{ matrix.scenario }})|envoy-e2e-local / envoy-refill-legs"
  "47376410725|dispatch-browser-pr / shard|dispatch-browser-pr / shard"
)

if case_; then
echo "case: I2, every jobs listing testdata holds is one this file reads"
held "and each one it reads is there" "$(
  read_here=$(printf '%s\n' "${listings[@]}" | cut -d' ' -f2 | sort)
  there=$(for f in "$data"/jobs-*.json "$data"/jobsroute-*.json; do printf '%s\n' "${f##*/}"; done | sort)
  comm -3 <(printf '%s\n' "$read_here") <(printf '%s\n' "$there") | sed 's/^\t/in testdata, read by no case: /; t; s/^/read by a case, not in testdata: /'
)"
fi

for listing in "${listings[@]}"; do
  read -r run file clause <<<"$listing"
  head=$(jq -r .head_sha "$data/run-$run.json")
  dir=$data/workflows-$head
  if case_; then
  echo "case: I2, run $run's $file, read with the workflow files of its head ${head:0:8}"
  if [ ! -f "$dir/ci.yaml" ]; then
    check "testdata holds the workflow files of head $head" false
    continue
  fi
  out=$work/declared-$file
  if ! declared "$dir" "$out"; then
    continue
  fi
  yq -o=json '.' "$dir/ci.yaml" > "$out.ci"
  w=(--slurpfile ci "$out.ci" --slurpfile d "$out" --slurpfile l "$data/$file")
  held "every job it lists, but the exempt ones and the verdict, is one entry of the declared set" "$(found '
    ($ci[0] | exempt) as $x | [$d[0] | entries] as $entries
    | $l[0] | (if type == "object" then .jobs else . end)[] | .name | select(is_exempt($x) | not) | . as $n
    | [$entries[] | select(any(names; . == $n)) | entry_name] as $hits
    | select($hits | length != 1) | "\($n): \($hits | length) entries \($hits | tojson)"' "${w[@]}")"
  missing=$(found '
    [$l[0] | (if type == "object" then .jobs else . end)[] | {name, conclusion}] as $listed
    | def listed($n): any($listed[]; .name == $n);
      def unlisted: if any(.whole[]; listed(.)) then empty else .legs[] | select(listed(.) | not) end;
      $d[0][]
      | if has("jobs") then
          (if [.whole[] as $w | $listed[] | select(.name == $w and .conclusion == "skipped")] != [] then empty
           else .jobs[] | unlisted end)
        else unlisted end' "${w[@]}")
  case $clause in
    ended)
      held "each job of ci.yaml it judges, and every entry under a caller that ran, is listed, a matrix job with all its legs or once as a whole" "$missing" ;;
    raw)
      check "the one entry it never lists is the merge job its head declares, dispatch-browser / merge" \
        "$(is "$missing" "dispatch-browser / merge")"
      [ "$missing" = "dispatch-browser / merge" ] || sed 's/^/      /' <<<"$missing" ;;
  esac
  for whole in "${wholes[@]}"; do
    IFS='|' read -r whole_run name entry <<<"$whole"
    [ "$whole_run" = "$run" ] || continue
    check "it lists $name once, the whole of $entry" "$(is "$(found '
      $d[0] | [entries | select(any(.whole[]; . == $name)) | entry_name] | join(", ")' "${w[@]}" --arg name "$name")" "$entry")"
  done
  fi
done

# --- Rule rows, NEEDS builder, overlay cases, and negative controls ---
# Each NC copies ci-ok-merge-group.sh, the two programs of its rule and the parse of the
# replacement script's lines that the rule and the wait include, gh-read.sh, which it sources,
# ci-ok-classes.sh and its program, which its wait runs, and the scripts its later steps run
# (ci-ok.sh with its program and runner-shutdown.sh, ci-ok-hold.sh and ci-ok-reconcile.sh) into its
# own `mktemp -d`, applies one mutation to a single line, and passes only when the row's check
# fails against that copy.

# mutant_copy <file> <old_line> <new_line>: creates a copy of the verdict scripts under its own
# mktemp -d with one exact substring replaced in <file> (none where <file> is empty), and prints
# the copy's directory.
mutant_copy() {
  local file=$1 old=$2 new=$3 dir
  dir=$(mktemp -d "$work/mutant.XXXXXX")
  cp "$script_dir/ci-ok-merge-group.sh" "$script_dir/ci-ok-judged.jq" "$script_dir/ci-ok-ended.jq" \
    "$script_dir/ci-ok-replace-lines.jq" "$script_dir/gh-read.sh" "$script_dir/ci-ok-classes.sh" \
    "$script_dir/ci-ok-classes.jq" "$script_dir/ci-ok.sh" "$script_dir/ci-ok.jq" "$script_dir/runner-shutdown.sh" \
    "$script_dir/ci-ok-hold.sh" "$script_dir/ci-ok-reconcile.sh" "$dir/"
  chmod +x "$dir/ci-ok-merge-group.sh" "$dir/ci-ok-classes.sh" "$dir/ci-ok.sh" "$dir/ci-ok-hold.sh" \
    "$dir/ci-ok-reconcile.sh"
  [ -z "$file" ] || mutate "$dir" "$file" "$old" "$new" || return 1
  printf '%s\n' "$dir"
}

# mutate <copy> <file> <old_line> <new_line>: replaces the one exact substring <old_line> of
# <copy>/<file> with <new_line>, for a row that changes a second file of a copy; fails, naming the
# count, where <old_line> is not on exactly one line.
mutate() {
  local count content
  count=$(grep -F -c -- "$3" "$1/$2" || true)
  if [ "$count" != 1 ]; then
    echo "mutate: expected 1 match for mutation target in $2, got $count" >&2
    return 1
  fi
  content=$(<"$1/$2")
  printf '%s\n' "${content/"$3"/"$4"}" > "$1/$2"
}

# fails_there <true|false>: an NC passes when the row's check fails on the mutated copy.
fails_there() { is "$1" false; }

# as_of <jobs file> <iso-or-epoch> <out>: transforms a captured listing as of a fake clock time.
as_of() {
  python3 "$script_dir/ci-ok-merge-group-stand-in.py" as-of "$1" "$2" > "$3"
}

# A stub gh, first on PATH in every run_ci_ok: where ci-ok.sh judges a failed job (N2),
# runner-shutdown.sh queries commits/<sha>/check-runs; the stub answers with nothing, so failures
# stay failures and no network request is made.
mkdir -p "$work/stub-gh"
cat > "$work/stub-gh/gh" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
case "$*" in
  *"/commits/"*"/check-runs"*) exit 0 ;;
  *) echo "unexpected gh call: $*" >&2; exit 2 ;;
esac
STUB
chmod +x "$work/stub-gh/gh"

# run_ci_ok <ci.yaml> <needs file> <event> <out file>: invokes the real ci-ok.sh with classes
# read off <ci.yaml> and returns ci-ok.sh's exit status.
run_ci_ok() {
  local ci_yaml=$1 needs_file=$2 event=$3 out_file=$4
  local classes selected_by pr_only mg_only always_run rc=0
  classes=$("$script_dir/ci-ok-classes.sh" "$ci_yaml")
  selected_by=$(jq -c .selected_by <<<"$classes")
  pr_only=$(jq -c .pull_request_only <<<"$classes")
  mg_only=$(jq -c .merge_group_only <<<"$classes")
  always_run=$(jq -c .always_run <<<"$classes")
  PATH="$work/stub-gh:$PATH" \
    NEEDS=$(<"$needs_file") \
    EVENT=$event \
    SELECTED_BY=$selected_by \
    PULL_REQUEST_ONLY=$pr_only \
    MERGE_GROUP_ONLY=$mg_only \
    ALWAYS_RUN=$always_run \
    GH_TOKEN=stub-token \
    HEAD_SHA=e6bc1bf81570cde3dd0ed8e7edfc4cfe4c7e3051 \
    GITHUB_REPOSITORY=cybermonklabs/legion \
    GITHUB_RUN_ID=47066326538 \
    "$script_dir/ci-ok.sh" > "$out_file" 2>&1 || rc=$?
  return "$rc"
}

# Unzip changes-outputs.json from the fixture archive once, for every case that reads it.
mkdir -p "$work/changes-outputs"
python3 -m zipfile -e "$data/changes-outputs.zip" "$work/changes-outputs"
changes_outputs_47066=$work/changes-outputs/changes-outputs.json

if case_; then
echo "case: judged refuses a judged matrix whose legs it cannot count, whose values hold an expression, or whose name is one expression"
mkdir -p "$work/bad-matrix"
cat > "$work/bad-matrix/ci.yaml" <<'YAML'
env:
  CI_OK_EXEMPT: '["ci-ok"]'
jobs:
  changes:
    runs-on: ubuntu-24.04-arm
  dynamic:
    strategy:
      matrix: ${{ fromJson(needs.changes.outputs.matrix) }}
  ci-ok:
    runs-on: ubuntu-24.04-arm
YAML
bad_rc=0
bad_err=$("$script_dir/ci-ok-merge-group.sh" judged "$work/bad-matrix" 2>&1 >/dev/null) || bad_rc=$?
check "uncountable matrix exits non-zero and names the job" \
  "$([ "$bad_rc" -ne 0 ] && contains "$bad_err" 'dynamic')"
mkdir -p "$work/expr-matrix"
cat > "$work/expr-matrix/ci.yaml" <<'YAML'
env:
  CI_OK_EXEMPT: '["ci-ok"]'
jobs:
  changes:
    runs-on: ubuntu-24.04-arm
  platforms:
    strategy: {matrix: {os: ["${{ inputs.os }}", "ubuntu"]}}
    runs-on: ubuntu-24.04-arm
  ci-ok:
    runs-on: ubuntu-24.04-arm
YAML
expr_rc=0
expr_err=$("$script_dir/ci-ok-merge-group.sh" judged "$work/expr-matrix" 2>&1 >/dev/null) || expr_rc=$?
check "a matrix with \${{ inputs.os }} among its values, and no name:, exits non-zero and names the job" \
  "$([ "$expr_rc" -ne 0 ] && contains "$expr_err" 'platforms')"
mkdir -p "$work/expr-name-matrix"
cat > "$work/expr-name-matrix/ci.yaml" <<'YAML'
env:
  CI_OK_EXEMPT: '["ci-ok"]'
jobs:
  changes:
    runs-on: ubuntu-24.04-arm
  proofs:
    name: ${{ matrix.proof }}
    strategy: {matrix: {proof: [lean, rocq]}}
    runs-on: ubuntu-24.04-arm
  ci-ok:
    runs-on: ubuntu-24.04-arm
YAML
name_rc=0
name_err=$("$script_dir/ci-ok-merge-group.sh" judged "$work/expr-name-matrix" 2>&1 >/dev/null) || name_rc=$?
check "a matrix job named \${{ matrix.proof }}, which GitHub lists skipped as matrix.proof, exits non-zero and names the job" \
  "$([ "$name_rc" -ne 0 ] && contains "$name_err" 'proofs')"
fi

if case_; then
echo "case: judged declares no leg name GitHub never lists: a name expression it cannot read (a job's or a caller's), a nested call"
# The rule matches each declared leg name to GitHub's listing by its text, and a declared name GitHub
# never lists keeps its job unfinished until the run's 170-minute bound. GitHub evaluates `github`,
# `inputs` and `vars` in a job's or a caller's `name:` (only a skipped job keeps the text), and lists
# a job of a file that a called file calls as `<caller> / <inner caller> / <job>`. So judged refuses
# such a job, naming it, or declares for it the names GitHub lists.
# declares_listed <dir> <job id> <names GitHub lists, JSON> <a name GitHub never lists, JSON>
declares_listed() {
  local dir=$1 id=$2 want=$3 never=$4 rc=0 out
  out=$("$script_dir/ci-ok-merge-group.sh" judged "$dir" 2> "$dir.err") || rc=$?
  if [ "$rc" -ne 0 ]; then
    contains "$(cat "$dir.err")" "$id"
    return
  fi
  jq -e --argjson want "$want" --argjson never "$never" '
    [.. | objects | .legs? // empty | .[]] as $legs
    | ($want - $legs | length) == 0 and ($legs | index($never) | not)
      and ($legs | all(test("\\$\\{\\{") | not))' <<<"$out" > /dev/null 2>&1 && echo true || echo false
}
mkdir -p "$work/named-top" "$work/named-called" "$work/named-matrix" "$work/nested"
cat > "$work/named-top/ci.yaml" <<'YAML'
env:
  CI_OK_EXEMPT: '["ci-ok"]'
jobs:
  changes:
    runs-on: ubuntu-24.04-arm
  lint:
    name: lint (${{ github.event_name }})
    runs-on: ubuntu-24.04-arm
  ci-ok:
    runs-on: ubuntu-24.04-arm
YAML
check "a job of ci.yaml named lint (\${{ github.event_name }}): refused naming lint, or declared as lint (merge_group)" \
  "$(declares_listed "$work/named-top" lint '["lint (merge_group)"]' '"lint (${{ github.event_name }})"')"
for d in named-called named-matrix nested; do
  cat > "$work/$d/ci.yaml" <<'YAML'
env:
  CI_OK_EXEMPT: '["ci-ok"]'
jobs:
  changes:
    runs-on: ubuntu-24.04-arm
  build:
    uses: ./.github/workflows/ci-job-build.yaml
    with:
      label: arm
  ci-ok:
    runs-on: ubuntu-24.04-arm
YAML
done
cat > "$work/named-called/ci-job-build.yaml" <<'YAML'
on:
  workflow_call:
    inputs:
      label: {type: string}
jobs:
  unit:
    name: unit (${{ inputs.label }})
    runs-on: ubuntu-24.04-arm
YAML
check "a called job named unit (\${{ inputs.label }}), called with label arm: refused naming unit, or declared as build / unit (arm)" \
  "$(declares_listed "$work/named-called" unit '["build / unit (arm)"]' '"build / unit (${{ inputs.label }})"')"
cat > "$work/named-matrix/ci-job-build.yaml" <<'YAML'
on:
  workflow_call:
    inputs:
      label: {type: string}
jobs:
  legs:
    name: legs ${{ inputs.label }} (leg ${{ matrix.leg }})
    strategy:
      matrix:
        leg: [1, 2]
    runs-on: ubuntu-24.04-arm
YAML
check "a called matrix job named legs \${{ inputs.label }} (leg \${{ matrix.leg }}): refused naming legs, or declared as build / legs arm (leg 1) and (leg 2)" \
  "$(declares_listed "$work/named-matrix" legs '["build / legs arm (leg 1)", "build / legs arm (leg 2)"]' '"build / legs ${{ inputs.label }} (leg 1)"')"
cat > "$work/nested/ci-job-build.yaml" <<'YAML'
on:
  workflow_call:
jobs:
  inner:
    uses: ./.github/workflows/ci-job-inner.yaml
YAML
cat > "$work/nested/ci-job-inner.yaml" <<'YAML'
on:
  workflow_call:
jobs:
  unit:
    runs-on: ubuntu-24.04-arm
YAML
check "a called file's job that calls another file: refused naming inner, or declared as build / inner / unit and never as build / inner" \
  "$(declares_listed "$work/nested" inner '["build / inner / unit"]' '"build / inner"')"
mkdir -p "$work/named-caller"
cat > "$work/named-caller/ci.yaml" <<'YAML'
env:
  CI_OK_EXEMPT: '["ci-ok"]'
jobs:
  changes:
    runs-on: ubuntu-24.04-arm
  build:
    name: build (${{ github.event_name }})
    uses: ./.github/workflows/ci-job-build.yaml
  ci-ok:
    runs-on: ubuntu-24.04-arm
YAML
cat > "$work/named-caller/ci-job-build.yaml" <<'YAML'
on:
  workflow_call:
jobs:
  unit:
    runs-on: ubuntu-24.04-arm
YAML
check "a caller named build (\${{ github.event_name }}): refused naming build, or its job declared as build (merge_group) / unit" \
  "$(declares_listed "$work/named-caller" build '["build (merge_group) / unit"]' '"build (${{ github.event_name }}) / unit"')"
fi

if case_; then
echo "case R1 (+NC): a caller listed skipped has ended, its called jobs not expected"
r1_check() {
  local bin=$1 out=$2
  "$bin/ci-ok-merge-group.sh" ended "$work/declared-jobs-47066326538.json" "$data/jobs-47066326538.json" > "$out"
  jq -e '.state == "ended"
    and ([.jobs[] | select(.id == "browser-image") | .state == "ended" and .result == "skipped" and .skipped_caller == true and (.jobs | length) == 0] | all)
    and ([.jobs[] | select(.id == "dispatch-browser") | .state == "ended" and .result == "skipped" and .skipped_caller == true] | all)' "$out" >/dev/null && echo true || echo false
}
check "R1: run 47066326538 concludes ended with browser-image and other skipped callers ended skipped" \
  "$(r1_check "$script_dir" "$work/r1.json")"
r1_mut=$(mutant_copy ci-ok-ended.jq \
  '  | if $w != null and $w.state == "ended" and $w.result == "skipped" and (caller_has_child_in($e; $overlay) | not) then' \
  '  | if false then')
check "R1 NC: a rule that waits for each declared job does not conclude" \
  "$(fails_there "$(r1_check "$r1_mut" "$work/r1-nc.json")")"
fi

if case_; then
echo "case R2 (+NC): a declared job of a running caller not yet listed keeps it unfinished"
as_of "$data/jobs-47226227529.json" "2026-12-04T00:05:40Z" "$work/r2-40.json"
as_of "$data/jobs-47226227529.json" "2026-12-04T00:05:41Z" "$work/r2-41.json"
r2_check() {
  local bin=$1 out40=$2 out41=$3
  "$bin/ci-ok-merge-group.sh" ended "$work/declared-jobs-47226227529.json" "$work/r2-40.json" > "$out40"
  "$bin/ci-ok-merge-group.sh" ended "$work/declared-jobs-47226227529.json" "$work/r2-41.json" > "$out41"
  jq -e -n --slurpfile a "$out40" --slurpfile b "$out41" '
    ($a[0].jobs[] | select(.id == "worker-image")) as $w40
    | ($b[0].jobs[] | select(.id == "worker-image")) as $w41
    | $w40.state == "unfinished"
      and ($w40.jobs[] | select(.id == "attest") | .state == "unfinished" and .not_listed == ["worker-image / attest"])
      and $w41.state == "ended" and $w41.result == "success"
      and ($w41.jobs[] | select(.id == "attest") | .state == "ended" and .result == "skipped")' >/dev/null && echo true || echo false
}
check "R2: worker-image is unfinished at 00:05:40Z (attest not listed) and ended at 00:05:41Z (attest listed by created_at)" \
  "$(r2_check "$script_dir" "$work/r2-out40.json" "$work/r2-out41.json")"
r2_mut=$(mutant_copy ci-ok-ended.jq \
  '        elif all($cresults[]; .state == "ended") then' \
  '        elif any($cresults[]; .state == "ended") and all($cresults[]; .state == "ended" or ((.not_listed // []) | length > 0)) then')
check "R2 NC: a rule that ends once every listed job ended answers ended for worker-image at 00:05:40Z" \
  "$(fails_there "$(r2_check "$r2_mut" "$work/r2-nc40.json" "$work/r2-nc41.json")")"
fi

if case_; then
echo "case R3: matrix job with 5 of 6 legs listed is unfinished and names the missing leg"
as_of "$data/jobs-47251097814.json" "2026-12-04T02:55:51Z" "$work/r3-51.json"
"$script_dir/ci-ok-merge-group.sh" ended "$work/declared-jobs-47251097814.json" "$work/r3-51.json" > "$work/r3.json"
check "R3: dispatch-browser / shard is unfinished at 02:55:51Z and names shard (6) as not listed" \
  "$(jq -e '.jobs[] | select(.id == "dispatch-browser") | .jobs[] | select(.id == "shard")
    | .state == "unfinished" and .not_listed == ["dispatch-browser / shard (6)"] and .why == "not listed: shard (6)"' "$work/r3.json" >/dev/null && echo true || echo false)"
fi

if case_; then
echo "case R3b (+NC): 5 of 6 matrix legs ended success, leg 6 unlisted, still unfinished"
# Hand-edit of run 47251097814 at 02:55:51Z: every listed job of dispatch-browser (including
# shards 1 to 5) is set completed/success while shard (6) stays absent, so only the missing leg
# keeps dispatch-browser / shard unfinished.
jq 'map(if (.name | startswith("dispatch-browser / ")) then .status = "completed" | .conclusion = "success" else . end)' \
  "$work/r3-51.json" > "$work/r3b-51.json"
r3b_check() {
  local bin=$1 out=$2
  "$bin/ci-ok-merge-group.sh" ended "$work/declared-jobs-47251097814.json" "$work/r3b-51.json" > "$out"
  jq -e '.jobs[] | select(.id == "dispatch-browser") | .jobs[] | select(.id == "shard")
    | .state == "unfinished" and .not_listed == ["dispatch-browser / shard (6)"] and .why == "not listed: shard (6)"' "$out" >/dev/null && echo true || echo false
}
check "R3b: dispatch-browser / shard stays unfinished naming shard (6) when legs 1..5 all succeeded" \
  "$(r3b_check "$script_dir" "$work/r3b.json")"
r3b_mut=$(mutant_copy ci-ok-ended.jq \
  '        elif all($states[]; .state == "ended") then' \
  '        elif any($states[]; .state == "ended") and all($states[]; .state == "ended" or .why == "not listed") then')
check "R3b NC: a rule that takes one listed leg for all reports dispatch-browser / shard as ended" \
  "$(fails_there "$(r3b_check "$r3b_mut" "$work/r3b-nc.json")")"
fi

if case_; then
echo "case R4: whole matrix job listed once under bare id as skipped has ended"
"$script_dir/ci-ok-merge-group.sh" ended "$work/declared-jobs-47317346894.json" "$data/jobs-47317346894.json" > "$work/r4.json"
check "R4: run 47317346894 dispatch-browser-pr / alone (listed once, skipped) is ended skipped" \
  "$(jq -e '(.jobs[] | select(.id == "dispatch-browser-pr")) as $c
    | $c.state == "ended" and $c.result == "success"
      and ($c.jobs[] | select(.id == "alone") | .state == "ended" and .result == "skipped" and .whole == true and (.not_listed | length) == 0)' "$work/r4.json" >/dev/null && echo true || echo false)"
fi

if case_; then
echo "case R4b (+NC): whole matrix job listed once under bare id as cancelled keeps cancelled"
r4b_check() {
  local bin=$1 out=$2 needs_out=$3
  "$bin/ci-ok-merge-group.sh" ended "$work/declared-jobs-47376410725.json" "$data/jobs-47376410725.json" > "$out"
  "$bin/ci-ok-merge-group.sh" needs "$out" > "$needs_out"
  jq -e -n --slurpfile e "$out" --slurpfile n "$needs_out" '
    ($e[0].jobs[] | select(.id == "dispatch-browser-pr")) as $c
    | $c.state == "ended" and $c.result == "cancelled"
      and ($c.jobs[] | select(.id == "shard") | .state == "ended" and .result == "cancelled" and .whole == true and (.not_listed | length) == 0)
      and $n[0]["dispatch-browser-pr"].result == "cancelled"' >/dev/null && echo true || echo false
}
check "R4b: run 47376410725 dispatch-browser-pr / shard is ended cancelled and NEEDS carries dispatch-browser-pr as cancelled" \
  "$(r4b_check "$script_dir" "$work/r4b.json" "$work/r4b-needs.json")"
r4b_mut=$(mutant_copy ci-ok-ended.jq \
  '  | if ($legs_overlaid | not) and $w != null then' \
  '  | ($w | if . != null and .state == "ended" then .result = "skipped" else . end) as $w | if ($legs_overlaid | not) and $w != null then')
check "R4b NC: reading every bare matrix entry as skipped fails R4b (shard becomes skipped while caller fold stays cancelled)" \
  "$([ "$(fails_there "$(r4b_check "$r4b_mut" "$work/r4b-nc.json" "$work/r4b-nc-needs.json")")" = true ] \
    && jq -e '(.jobs[] | select(.id == "dispatch-browser-pr")) as $c
      | $c.result == "cancelled" and ($c.jobs[] | select(.id == "shard") | .result == "skipped")' "$work/r4b-nc.json" >/dev/null && echo true || echo false)"
fi

if case_; then
echo "case R4c (+NC): whole matrix job listed once under unevaluated name expression as skipped has ended"
r4c_head=$(jq -r .head_sha "$data/run-47369406079.json")
r4c_check() {
  local bin=$1 decl=$2 out=$3
  "$bin/ci-ok-merge-group.sh" judged "$data/workflows-$r4c_head" > "$decl"
  "$bin/ci-ok-merge-group.sh" ended "$decl" "$data/jobsroute-47369406079.json" > "$out"
  jq -e '(.jobs[] | select(.id == "envoy-e2e-local")) as $c
    | $c.state == "ended" and $c.result == "success"
      and ($c.jobs[] | select(.id == "envoy-refill-legs") | .state == "ended" and .result == "skipped" and .whole == true and (.not_listed | length) == 0)' "$out" >/dev/null && echo true || echo false
}
check "R4c: run 47369406079 envoy-e2e-local / envoy-refill-legs (unevaluated name) is ended skipped covering all 4 legs" \
  "$(r4c_check "$script_dir" "$work/r4c-decl.json" "$work/r4c.json")"
r4c_mut=$(mutant_copy ci-ok-judged.jq \
  '  else ([$p + $id] + [$job.name // empty | $p + .]) | unique end;' \
  '  else [$p + $id] end;')
check "R4c NC: accepting only bare id or rendered legs keeps envoy-refill-legs unfinished naming all 4 legs" \
  "$([ "$(fails_there "$(r4c_check "$r4c_mut" "$work/r4c-nc-decl.json" "$work/r4c-nc.json")")" = true ] \
    && jq -e '.jobs[] | select(.id == "envoy-e2e-local") | .jobs[] | select(.id == "envoy-refill-legs")
      | .state == "unfinished" and .why == "not listed: envoy-refill (reread), envoy-refill (interrupt), envoy-refill (recreate-live), envoy-refill (refuse)"' "$work/r4c-nc.json" >/dev/null && echo true || echo false)"
fi

if case_; then
echo "case R5: a job of ci.yaml not listed yet at the run's start is unfinished (and stand-in as-of shapes)"
as_of "$data/jobs-47066326538.json" "2026-12-03T08:25:08Z" "$work/r5-start.json"
as_of "$data/jobs-47066326538.json" "2026-12-03T08:28:15Z" "$work/r5-mid.json"
"$script_dir/ci-ok-merge-group.sh" ended "$work/declared-jobs-47066326538.json" "$work/r5-start.json" > "$work/r5.json"
check "R5: at run start priority-conflicts is not listed yet and changes is queued" \
  "$(jq -e '.state == "unfinished"
    and (.jobs[] | select(.id == "priority-conflicts") | .state == "unfinished" and .not_listed == ["priority-conflicts"])
    and (.jobs[] | select(.id == "changes") | .state == "unfinished" and .why == "queued")' "$work/r5.json" >/dev/null && echo true || echo false)"
check "R5 stand-in: as-of produces GitHub's queued shape before started_at and in_progress with step states during run" \
  "$(jq -e -n --slurpfile s "$work/r5-start.json" --slurpfile m "$work/r5-mid.json" '
    ($s[0][] | select(.name == "changes")) as $q
    | ($m[0][] | select(.name == "changes")) as $ip
    | $q.status == "queued" and $q.started_at == $q.created_at and $q.completed_at == null
      and $q.conclusion == null and $q.runner_name == null and ($q.steps | length) == 0
      and $ip.status == "in_progress" and $ip.completed_at == null and $ip.conclusion == null
      and ($ip.runner_name | type) == "string" and ($ip.runner_name | length) > 0
      and any($ip.steps[]; .status == "completed")
      and any($ip.steps[]; .status == "in_progress" and .completed_at == null and .conclusion == null)
      and any($ip.steps[]; .status == "pending" and .started_at == null and .completed_at == null and .conclusion == null)' >/dev/null && echo true || echo false)"
fi

if case_; then
echo "case R5b (+NC): captured queued (started_at set, no steps) and in_progress jobs are unfinished"
r5b_check() {
  local bin=$1 out_q=$2 out_ip=$3
  "$bin/ci-ok-merge-group.sh" ended "$work/declared-jobsroute-47373433991.json" "$data/jobsroute-47373433991.json" > "$out_q"
  "$bin/ci-ok-merge-group.sh" ended "$work/declared-jobsroute-47370278761.json" "$data/jobsroute-47370278761.json" > "$out_ip"
  jq -e -n --slurpfile q "$out_q" --slurpfile ip "$out_ip" '
    ($q[0].jobs[] | select(.id == "priority-conflicts") | .state == "unfinished" and .why == "queued")
    and ($ip[0].jobs[] | select(.id == "plugin-pack") | .jobs[] | select(.id == "plugin-pack")
         | .state == "unfinished" and .why == "in_progress")' >/dev/null && echo true || echo false
}
check "R5b: captured queued priority-conflicts and in_progress plugin-pack are unfinished (decided from status, not timestamps)" \
  "$(r5b_check "$script_dir" "$work/r5b-q.json" "$work/r5b-ip.json")"
r5b_mut=$(mutant_copy ci-ok-ended.jq \
  '    | if $j.status == "completed" then' \
  '    | if $j.status == "completed" or ($j.started_at != null and (($j.steps // []) | length) == 0) then')
check "R5b NC: deciding from timestamps (started_at set with no steps) wrongly ends the queued job" \
  "$(fails_there "$(r5b_check "$r5b_mut" "$work/r5b-nc-q.json" "$work/r5b-nc-ip.json")")"
fi

if case_; then
echo "case R10 (rule part): a job cancelled at its own limit, with no replacement line, is ended cancelled and fails ci-ok.sh"
jq 'map(if .name == "typecheck / typecheck" then .conclusion = "cancelled" else . end)' \
  "$data/jobs-47066326538.json" > "$work/r10-jobs.json"
"$script_dir/ci-ok-merge-group.sh" ended "$work/declared-jobs-47066326538.json" "$work/r10-jobs.json" > "$work/r10-ended.json"
"$script_dir/ci-ok-merge-group.sh" needs "$work/r10-ended.json" "$changes_outputs_47066" > "$work/r10-needs.json"
r10_ci_yaml=$data/workflows-$(jq -r .head_sha "$data/run-47066326538.json")/ci.yaml
r10_rc=0
run_ci_ok "$r10_ci_yaml" "$work/r10-needs.json" merge_group "$work/r10-ciok.out" || r10_rc=$?
check "R10: ended reports typecheck ended cancelled and NEEDS carries cancelled" \
  "$(jq -e -n --slurpfile e "$work/r10-ended.json" --slurpfile n "$work/r10-needs.json" '
    $e[0].state == "ended"
    and ($e[0].jobs[] | select(.id == "typecheck") | .state == "ended" and .result == "cancelled")
    and $n[0].typecheck.result == "cancelled"' >/dev/null && echo true || echo false)"
check "R10: real ci-ok.sh fails naming typecheck ended cancelled" \
  "$([ "$r10_rc" -ne 0 ] && contains "$(<"$work/r10-ciok.out")" '^::error::typecheck ended cancelled')"
fi

if case_; then
echo "case N1: built NEEDS equals captured toJSON(needs) and real ci-ok.sh matches captured log lines"
"$script_dir/ci-ok-merge-group.sh" ended "$work/declared-jobs-47066326538.json" "$data/jobs-47066326538.json" > "$work/n1-ended.json"
"$script_dir/ci-ok-merge-group.sh" needs "$work/n1-ended.json" "$changes_outputs_47066" > "$work/n1-needs.json"
check "N1: built NEEDS equals captured toJSON(needs) of run 47066326538 (values and key order)" \
  "$(jq -e -n --slurpfile have "$work/n1-needs.json" --slurpfile want "$data/needs-47066326538.json" '
    $have[0] == $want[0].needs and ($have[0] | keys_unsorted) == ($want[0].needs | keys_unsorted)' >/dev/null && echo true || echo false)"
n1_rc=0
run_ci_ok "$r10_ci_yaml" "$work/n1-needs.json" merge_group "$work/n1-ciok.out" || n1_rc=$?
check "N1: real ci-ok.sh exits 0 and prints the exact verdict and result lines of the captured log" \
  "$([ "$n1_rc" -eq 0 ] && jq -e -n --rawfile have "$work/n1-ciok.out" --slurpfile want "$data/needs-47066326538.json" '
    ($have | rtrimstr("\n") | split("\n")) == $want[0].lines' >/dev/null && echo true || echo false)"
fi

if case_; then
echo "case N2: caller fold for mixed success+skip, failure+cancel, and all skipped, judged by real ci-ok.sh"
# (a) Mixed success and skip: run 47066326538 already has tooling-checks / tooling-checks=success
#     and tooling-checks / test=skipped (same for plugin-pack, step-models-chain, pi-legion).
check "N2a: mixed success and skip folds to success and real ci-ok.sh passes" \
  "$([ "$n1_rc" -eq 0 ] && jq -e '.["tooling-checks"].result == "success" and .["plugin-pack"].result == "success"' "$work/n1-needs.json" >/dev/null && echo true || echo false)"
# (b) A failure and a cancel under one selected caller (docs: build=failure, private-names=cancelled).
jq 'map(if .name == "docs / build" then .conclusion = "failure"
        elif .name == "docs / private-names" then .conclusion = "cancelled"
        else . end)' "$data/jobs-47066326538.json" > "$work/n2b-jobs.json"
"$script_dir/ci-ok-merge-group.sh" ended "$work/declared-jobs-47066326538.json" "$work/n2b-jobs.json" > "$work/n2b-ended.json"
"$script_dir/ci-ok-merge-group.sh" needs "$work/n2b-ended.json" "$changes_outputs_47066" > "$work/n2b-needs.json"
n2b_rc=0
run_ci_ok "$r10_ci_yaml" "$work/n2b-needs.json" merge_group "$work/n2b-ciok.out" || n2b_rc=$?
check "N2b: failure and cancel under docs folds to failure and real ci-ok.sh fails naming docs ended failure" \
  "$([ "$n2b_rc" -ne 0 ] && jq -e '.docs.result == "failure"' "$work/n2b-needs.json" >/dev/null \
    && contains "$(<"$work/n2b-ciok.out")" '^::error::docs ended failure')"
# (c) All skipped: selected caller (docs) folds to skipped and fails ci-ok.sh; unselected caller
#     (contracts, expanded with all called jobs skipped) folds to skipped and passes ci-ok.sh.
jq 'map(if (.name | startswith("docs / ")) then .conclusion = "skipped" else . end)' \
  "$data/jobs-47066326538.json" > "$work/n2c-sel-jobs.json"
"$script_dir/ci-ok-merge-group.sh" ended "$work/declared-jobs-47066326538.json" "$work/n2c-sel-jobs.json" > "$work/n2c-sel-ended.json"
"$script_dir/ci-ok-merge-group.sh" needs "$work/n2c-sel-ended.json" "$changes_outputs_47066" > "$work/n2c-sel-needs.json"
n2c_sel_rc=0
run_ci_ok "$r10_ci_yaml" "$work/n2c-sel-needs.json" merge_group "$work/n2c-sel-ciok.out" || n2c_sel_rc=$?
check "N2c (selected): all called jobs of selected docs skipped folds to skipped and real ci-ok.sh fails" \
  "$([ "$n2c_sel_rc" -ne 0 ] && jq -e '.docs.result == "skipped"' "$work/n2c-sel-needs.json" >/dev/null \
    && contains "$(<"$work/n2c-sel-ciok.out")" '^::error::docs ended skipped')"
jq 'map(select(.name != "contracts")) + [{id: 9991, name: "contracts / contracts", status: "completed", conclusion: "skipped"}]' \
  "$data/jobs-47066326538.json" > "$work/n2c-unsel-jobs.json"
"$script_dir/ci-ok-merge-group.sh" ended "$work/declared-jobs-47066326538.json" "$work/n2c-unsel-jobs.json" > "$work/n2c-unsel-ended.json"
"$script_dir/ci-ok-merge-group.sh" needs "$work/n2c-unsel-ended.json" "$changes_outputs_47066" > "$work/n2c-unsel-needs.json"
n2c_unsel_rc=0
run_ci_ok "$r10_ci_yaml" "$work/n2c-unsel-needs.json" merge_group "$work/n2c-unsel-ciok.out" || n2c_unsel_rc=$?
check "N2c (unselected): all called jobs of unselected contracts skipped folds to skipped and real ci-ok.sh passes" \
  "$([ "$n2c_unsel_rc" -eq 0 ] && jq -e '.contracts.result == "skipped"' "$work/n2c-unsel-needs.json" >/dev/null && echo true || echo false)"
fi

# A run id outside GitHub's form, in a `replacing` line's third field (neither `pending` nor
# digits) or a `replaced` line's fourth (not digits), which ci-ok-replace-lines.jq refuses, so that
# it reaches no route or file name; and the parse with that field's digit test dropped.
ov_bad_replacing=$'typecheck / typecheck\treplacing\t../47500000001'
ov_bad_replaced=$'changes\treplaced\tsuccess\t47500000001/attempts/2'
replacing_any_run=(ci-ok-replace-lines.jq '$p[1] == "replacing" and ($p[2] | test("^[0-9]+$"))' '$p[1] == "replacing"')
replaced_any_run=(ci-ok-replace-lines.jq '$p[1] == "replaced" and ($p[3] | test("^[0-9]+$"))' '$p[1] == "replaced"')
# ov_refused <copy> <line>: `ended` of the scripts in <copy>, over that one line, exits non-zero and
# names the line.
ov_refused() {
  local status=0
  printf '%s\n' "$2" > "$work/ov-bad.tsv"
  "$1/ci-ok-merge-group.sh" ended "$work/declared-jobs-47066326538.json" "$data/jobs-47066326538.json" "$work/ov-bad.tsv" \
    > /dev/null 2> "$work/ov-bad.err" || status=$?
  [ "$status" != 0 ] && grep -qF -- "invalid replacement line: $2" "$work/ov-bad.err" && echo true || echo false
}

if case_; then
echo "case (+NC): overlay lines at the rule level (replacing, upload, replaced including unlisted child, no-replacement, a run id outside GitHub's form)"
# (1) replacing keeps a completed job unfinished.
printf 'typecheck / typecheck\treplacing\t999001\n' > "$work/ov-replacing.tsv"
"$script_dir/ci-ok-merge-group.sh" ended "$work/declared-jobs-47066326538.json" "$data/jobs-47066326538.json" "$work/ov-replacing.tsv" > "$work/ov-replacing.json"
check "overlay replacing keeps typecheck unfinished" \
  "$(jq -e '.state == "unfinished" and (.jobs[] | select(.id == "typecheck") | .state == "unfinished" and .why == "replacing")' "$work/ov-replacing.json" >/dev/null && echo true || echo false)"

# (2) upload keeps a job unfinished and exposes upload_dir.
printf 'typecheck / typecheck\tupload\t/tmp/mgw-dir\n' > "$work/ov-upload.tsv"
"$script_dir/ci-ok-merge-group.sh" ended "$work/declared-jobs-47066326538.json" "$data/jobs-47066326538.json" "$work/ov-upload.tsv" > "$work/ov-upload.json"
check "overlay upload keeps typecheck unfinished and records upload_dir" \
  "$(jq -e '.state == "unfinished" and .upload_dir == "/tmp/mgw-dir" and (.jobs[] | select(.id == "typecheck") | .state == "unfinished" and .why == "upload")' "$work/ov-upload.json" >/dev/null && echo true || echo false)"

# (3) replaced success <id> ends cancelled jobs AND satisfies a declared child job that run 1 never
#     listed (dispatch-browser / merge in raw jobs-47251097814.json), and records changes' run_id.
jq -r '.[] | select(.conclusion == "cancelled") | "\(.name)\treplaced\tsuccess\t999002"' "$data/jobs-47251097814.json" > "$work/ov-replaced.tsv"
printf 'dispatch-browser / merge\treplaced\tsuccess\t999002\n' >> "$work/ov-replaced.tsv"
printf 'changes\treplaced\tsuccess\t999003\n' >> "$work/ov-replaced.tsv"
"$script_dir/ci-ok-merge-group.sh" ended "$work/declared-jobs-47251097814.json" "$data/jobs-47251097814.json" "$work/ov-replaced.tsv" > "$work/ov-replaced.json"
"$script_dir/ci-ok-merge-group.sh" needs "$work/ov-replaced.json" "$changes_outputs_47066" > "$work/ov-replaced-needs.json"
check "overlay replaced success ends cancelled jobs, adds entry for unlisted dispatch-browser / merge, and records changes run_id" \
  "$(jq -e -n --slurpfile e "$work/ov-replaced.json" --slurpfile n "$work/ov-replaced-needs.json" '
    $e[0].state == "ended"
    and ($e[0].jobs[] | select(.id == "changes") | .state == "ended" and .result == "success" and .run_id == "999003")
    and ($e[0].jobs[] | select(.id == "test") | .state == "ended" and .result == "success")
    and ($e[0].jobs[] | select(.id == "dispatch-browser") | .state == "ended" and .result == "success"
         and (.jobs[] | select(.id == "merge") | .state == "ended" and .result == "success" and .run_id == "999002"))
    and $n[0].test.result == "success" and $n[0]["dispatch-browser"].result == "success"' >/dev/null && echo true || echo false)"

# (4) no-replacement <cause> ends the rule as failed naming the cause even while other jobs run,
#     and puts failure into NEEDS.
printf 'test / test\tno-replacement\tthird cancel from outside of work test\n' > "$work/ov-norep.tsv"
"$script_dir/ci-ok-merge-group.sh" ended "$work/declared-jobs-47251097814.json" "$work/r3-51.json" "$work/ov-norep.tsv" > "$work/ov-norep.json"
"$script_dir/ci-ok-merge-group.sh" needs "$work/ov-norep.json" "$changes_outputs_47066" > "$work/ov-norep-needs.json"
check "overlay no-replacement ends as failed naming job and cause, and NEEDS carries failure" \
  "$(jq -e -n --slurpfile e "$work/ov-norep.json" --slurpfile n "$work/ov-norep-needs.json" '
    $e[0].state == "failed"
    and $e[0].failed == [{job: "test", name: "test / test", cause: "third cancel from outside of work test"}]
    and ($e[0].jobs[] | select(.id == "test") | .state == "failed" and .result == "failure" and .cause == "third cancel from outside of work test")
    and $n[0].test.result == "failure"' >/dev/null && echo true || echo false)"

# (5) a run id outside GitHub's form ends the rule, naming the line.
check "overlay replacing with a run id neither pending nor digits: ended exits non-zero naming the line" \
  "$(ov_refused "$script_dir" "$ov_bad_replacing")"
check "overlay replaced with a run id that is not digits: ended exits non-zero naming the line" \
  "$(ov_refused "$script_dir" "$ov_bad_replaced")"
ov_nc=$(mutant_copy "${replacing_any_run[@]}")
check "overlay NC: a parse with no digit test of replacing's run id reads that line" \
  "$(fails_there "$(ov_refused "$ov_nc" "$ov_bad_replacing")")"
ov_nc=$(mutant_copy "${replaced_any_run[@]}")
check "overlay NC: a parse with no digit test of replaced's run id reads that line" \
  "$(fails_there "$(ov_refused "$ov_nc" "$ov_bad_replaced")")"
fi
group_end

# --- The wait, on a fake clock against the stand-in GitHub (the header's second part) ---

if ! gh --version > /dev/null 2>&1 || ! command -v curl > /dev/null || ! command -v unzip > /dev/null; then
  echo "ci-ok-merge-group.test.sh needs the real gh, curl and unzip on PATH for the rows of the wait" >&2
  exit 1
fi
real_date=$(command -v date)
real_sleep=$(type -P sleep)
real_git=$(type -P git || true)
srv=$work/github
fake=$work/fakebin
clock_error=$work/clock.error
mkdir -p "$srv" "$fake" "$work/gh-config" "$work/runs" "$work/bin"
# The stand-in runner process of rows that set the job's and the step's limits: bash under the name
# GitHub's runner starts each job as (gh-read.sh's header, "Where the limit comes from").
ln -s "$(command -v bash)" "$work/bin/Runner.Worker"

# The stand-in GitHub, which holds the fake clock and its clock channel (its header). It writes its
# two ports, each of a loopback socket it holds from bind to exit, as one line into a FIFO this
# process holds open both ways, so neither the server's open nor this read waits on the other; the
# read is bounded by the real harness guard.
mkfifo "$work/ready"
exec {ready_fd}<> "$work/ready"
python3 "$script_dir/ci-ok-merge-group-stand-in.py" serve "$srv" "$work/ready" 2> "$work/server.err" &
servers+=("$!")
if ! read -r -t 600 port clock_port <&"$ready_fd"; then
  echo "the stand-in GitHub wrote no ports in 600 real seconds; its stderr:" >&2
  cat "$work/server.err" >&2
  exit 1
fi
exec {ready_fd}<&-

# The fake clock's helpers, which the stand-ins below source: a time is epoch nanoseconds, and the
# clock file holds epoch seconds with nine decimals. Every move, deadline and drain goes over the
# stand-in GitHub's clock channel from bash itself, which cuts registered commands at simulated
# deadlines before advancing past one.
{
  printf 'clock=%q\nlogs=%q\nreal_date=%q\nreal_sleep=%q\nclock_port=%q\nclock_error=%q\nharness_guard=600\n' \
    "$srv/clock" "$srv" "$real_date" "$real_sleep" "$clock_port" "$clock_error"
  cat <<'SH'
clock_ns() { local now; read -r now < "$clock"; echo $((10#${now%.*} * 1000000000 + 10#${now#*.})); }
ns_text() { printf '%d.%09d' $(($1 / 1000000000)) $(($1 % 1000000000)); }
secs_ns() {
  local whole=${1%%.*} fraction=''
  [[ $1 != *.* ]] || fraction=${1#*.}
  fraction=${fraction}000000000
  echo $((10#${whole:-0} * 1000000000 + 10#${fraction:0:9}))
}
# harness_failure <why>: a broken harness, never a simulated outcome. Logs <why> on stderr and in
# the error file run_step reads after each step, which then ends the part; returns 125.
harness_failure() {
  local line="harness failure, not a simulated timeout: $1"
  printf '%s\n' "$line" >> "$clock_error"
  printf '%s\n' "$line" >&2
  return 125
}
# clock_call <op> [<arg>...]: one operation of the clock channel, over a connection of its own: the
# line out and the answer back. Prints the answer's result, if it has one. An error, or a channel
# that refuses the connection or closes it unanswered, is a harness failure.
clock_call() {
  local fd reply
  if ! { exec {fd}<> "/dev/tcp/127.0.0.1/$clock_port"; } 2> /dev/null; then
    harness_failure "the clock channel refused the connection for $1"
    return
  fi
  printf '%s\n' "$*" >&"$fd"
  IFS= read -r reply <&"$fd" 2> /dev/null || reply="error the clock channel closed unanswered for $1"
  exec {fd}>&-
  case $reply in
    ok) ;;
    "ok "*) printf '%s\n' "${reply#ok }" ;;
    *) harness_failure "${reply#error }" ;;
  esac
}
# clock_move <ns|+ns>: an acknowledged move of the shared timeline, never backwards.
clock_move() { clock_call move "$1"; }
# supervise <seconds|-> <yes|no> <command>...: runs the command as a process group of its own (bash
# sets the job's group in itself and in the job before either goes on), under a simulated deadline
# <seconds> after it starts (none for -), and returns its status, or 124 where a move reached that
# deadline and the stand-in GitHub killed the group and every nested one there. The job's own shell
# registers the group, the deadline and the command it runs under (CI_OK_FAKE_SCOPE), and has that
# acknowledged, before it execs the command; with yes the stand-in logs the command in timeouts. A
# real watchdog of harness_guard seconds only guards a broken harness: its expiry names the command
# and what is in flight as a harness failure, never a 124. Every end reaps the job and the
# watchdog, a TERM's or an INT's too, which also gives the command up on the clock.
supervise() {
  local seconds=$1 record=$2 token=$BASHPID.$SRANDOM text pid guard ended status cut facts gone
  shift 2
  printf -v text '%q ' "$@"
  set -m
  (
    clock_call register "$token" "${CI_OK_FAKE_SCOPE:--}" "$BASHPID" "$seconds" "$record" "$text" || exit 125
    export CI_OK_FAKE_SCOPE=$token
    exec "$@"
  ) &
  pid=$!
  set +m
  "$real_sleep" "$harness_guard" &
  guard=$!
  gone='kill -KILL -- "-$pid" "$guard" 2> /dev/null; wait 2> /dev/null; clock_call cancel "$token"'
  trap "$gone; exit 143" TERM
  trap "$gone; exit 130" INT
  # Its stderr is bash's notice of a job a signal ended, which a real timeout never prints.
  wait -n -p ended "$pid" "$guard" 2> /dev/null
  status=$?
  if [ "$ended" = "$guard" ]; then
    facts=$(clock_call facts)
    kill -KILL -- "-$pid" 2> /dev/null
    wait "$pid" 2> /dev/null
    trap - TERM INT
    clock_call cancel "$token"
    harness_failure "${text% } reached neither its end nor a simulated deadline in $harness_guard real seconds; $facts"
    return
  fi
  kill "$guard" 2> /dev/null
  wait "$guard" 2> /dev/null
  trap - TERM INT
  cut=$(clock_call finish "$token") || return
  [ "$cut" = no ] || return 124
  return "$status"
}
SH
} > "$fake/clock.sh"
# The stand-in date is a POSIX sh script: the wait reads the clock many times a read, and sh starts
# in a third of bash's time.
{
  printf '#!/bin/sh\nclock=%q\nreal_date=%q\n' "$srv/clock" "$real_date"
  cat <<'SH'
read -r now < "$clock"
case "$*" in
  +%s) echo "${now%.*}"; exit 0 ;;
  +%s.%N) echo "$now"; exit 0 ;;
esac
for arg; do
  case $arg in -d* | --date* | -r* | --reference* | -f* | --file*) exec "$real_date" "$@" ;; esac
done
exec "$real_date" -d "@$now" "$@"
SH
} > "$fake/date"
{
  printf '#!/usr/bin/env bash\nsource %q\n' "$fake/clock.sh"
  cat <<'SH'
if ! [[ $# -eq 1 && $1 =~ ^[0-9]+(\.[0-9]+)?$ ]]; then
  echo "the fake clock's sleep takes one number of seconds, not '$*'" >&2
  exit 2
fi
# A row's sleep-overshoot, where it writes one, holds the seconds each sleep runs past its time,
# as a runner's sleep does by some milliseconds; with none, each sleep ends on its time.
over=0
[ ! -s "$logs/sleep-overshoot" ] || over=$(secs_ns "$(<"$logs/sleep-overshoot")")
start=$(clock_ns)
clock_move "+$(($(secs_ns "$1") + over))"
printf '%s\t%s\n' "$(ns_text "$start")" "$(ns_text "$(clock_ns)")" >> "$logs/sleeps"
SH
} > "$fake/sleep"
# The stand-in timeout takes the `--foreground --kill-after=<n>` that gh-read.sh gives each of its
# timeouts before the seconds, and does as it does without them: a cut command's group, and every
# nested one, is killed at once.
{
  printf '#!/usr/bin/env bash\nsource %q\n' "$fake/clock.sh"
  cat <<'SH'
given=$*
while [[ ${1:-} == --foreground || ${1:-} =~ ^--kill-after=[0-9]+(\.[0-9]+)?$ ]]; do
  shift
done
if ! [[ $# -ge 2 && $1 =~ ^[0-9]+(\.[0-9]+)?$ ]]; then
  echo "the fake clock's timeout takes [--foreground] [--kill-after=<seconds>], a number of seconds and a command, not '$given'" >&2
  exit 125
fi
supervise "$1" yes "${@:2}"
SH
} > "$fake/timeout"
# The runner's own bound of a step, which run_step runs each step under (- for none), unlogged.
printf '#!/usr/bin/env bash\nsource %q\nsupervise "$1" no "${@:2}"\n' "$fake/clock.sh" > "$work/step"
{
  printf '#!/usr/bin/env bash\nsource %q\nstand_in=%q\n' "$fake/clock.sh" "$script_dir/ci-ok-merge-group-stand-in.py"
  cat <<'SH'
# The stand-in of ci-ok-replace.sh, its `verdict` call in the agreed form. Where the row writes
# replace-plan.json, the stand-in GitHub's `replace` (its header) decides its lines, its class
# lines and its exit status at the call's entry, reading GitHub through the stand-in GitHub (or a
# copy of it the row names in replace-stand-in, for a row that mutates it); else it prints no stdout
# line but the row's replace-stdout, a class line on stderr for each ended job, and exits with the
# row's replace-exit. Either way it spends the row's replace-seconds (one line a call, the last
# repeated) on the fake clock, and logs one line of replace-calls a call, with its env, its lines
# and the reads it made, the jobs file it was given kept as replace-jobs-<n>.json. Where the row
# writes replace-remove-<n>, call <n> first removes the file of the wait's state directory that it
# names, which no real call does: the state a read of the wait's refused partway leaves.
mode=$1 jobs=$2
n=$(($(cat "$logs/replace-calls" 2> /dev/null | wc -l) + 1))
entry=$(clock_ns)
cp -- "$jobs" "$logs/replace-jobs-$n.json"
[ ! -s "$logs/replace-remove-$n" ] || rm -f -- "$CI_OK_REPLACE_STATE/$(<"$logs/replace-remove-$n")"
seconds=$(sed -n "${n}p" "$logs/replace-seconds" 2> /dev/null)
[ -n "$seconds" ] || seconds=$(tail -n 1 "$logs/replace-seconds" 2> /dev/null)
code=0
if [ -f "$logs/replace-plan.json" ]; then
  [ ! -s "$logs/replace-stand-in" ] || stand_in=$(<"$logs/replace-stand-in")
  err=$(python3 "$stand_in" replace "$logs" "$n" "$jobs" 2>&1 > "$logs/replace-out-$n") || code=$?
  [ -z "$err" ] || printf '%s\n' "$err" >&2
  # 125 is the stand-in's own harness failure (its header), never a status of the script.
  [ "$code" != 125 ] || { harness_failure "$err"; exit 125; }
else
  jq -r '.[] | select(.status == "completed") | "ci-ok-replace: \(.name): \(.conclusion)"' "$jobs" >&2
  cat "$logs/replace-stdout" > "$logs/replace-out-$n" 2> /dev/null || : > "$logs/replace-out-$n"
  code=$(cat "$logs/replace-exit" 2> /dev/null || echo 0)
fi
[ -f "$logs/replace-reads-$n.json" ] || echo '[]' > "$logs/replace-reads-$n.json"
clock_move "+$(secs_ns "${seconds:-0}")"
cat "$logs/replace-out-$n"
jq -n -c --arg n "$n" --arg mode "$mode" --arg entry "$(ns_text "$entry")" --arg end "$(ns_text "$(clock_ns)")" \
  --arg code "$code" --rawfile lines "$logs/replace-out-$n" --slurpfile reads "$logs/replace-reads-$n.json" '
  {n: ($n | tonumber), mode: $mode, entry: ($entry | tonumber), end: ($end | tonumber),
    exit: ($code | tonumber), env: ($ENV | {BASE_SHA, BASE_REF, HEAD_SHA, HEAD_REF, MERGE_GROUP_WORK_UPLOAD,
    CI_OK_REPLACE_STATE, GH_TOKEN, GH_READ_DEADLINE, GITHUB_RUN_ID}),
    lines: ($lines | split("\n") | map(select(. != ""))), reads: $reads[0]}' >> "$logs/replace-calls"
exit "$code"
SH
} > "$fake/ci-ok-replace.sh"
{
  printf '#!/usr/bin/env bash\nsource %q\nreal_git=%q\n' "$fake/clock.sh" "$real_git"
  cat <<'SH'
# The stand-in of git for the hold's `git ls-remote <remote> <base ref> <head ref>`, as
# ci-ok-report.test.sh drives ci-ok-hold.sh: each call logged in git-calls with the fake clock, and
# answered from the row's `remote`, one `<base ref's tip> <head ref's tip>` line a call (`-` for a
# ref the remote does not hold), the last line repeated; no `remote` is a remote that cannot be
# reached. Any other git command is the real git's.
if [ "${1:-}" != ls-remote ]; then
  [ -n "$real_git" ] || { echo "the stand-in git runs only ls-remote, and there is no real git for: $*" >&2; exit 2; }
  exec "$real_git" "$@"
fi
printf '%s\t%s\n' "$(ns_text "$(clock_ns)")" "$*" >> "$logs/git-calls"
if [ ! -s "$logs/remote" ]; then
  echo "fatal: unable to access '$2/': Could not resolve host" >&2
  exit 128
fi
read -r base group < "$logs/remote"
if [ "$(wc -l < "$logs/remote")" -gt 1 ]; then
  tail -n +2 "$logs/remote" > "$logs/remote.next"
  mv "$logs/remote.next" "$logs/remote"
fi
[ "$base" = - ] || printf '%s\t%s\n' "$base" "$3"
[ "$group" = - ] || printf '%s\t%s\n' "$group" "$4"
SH
} > "$fake/git"
chmod +x "$fake/date" "$fake/sleep" "$fake/timeout" "$fake/ci-ok-replace.sh" "$fake/git" "$work/step"

# chain_copy [<file> <old_line> <new_line>]: mutant_copy's copy of the scripts (with that one
# mutation, where one is given), in which ci-ok.sh, ci-ok-hold.sh and ci-ok-reconcile.sh, the
# scripts the verdict, hold and reconcile steps run, each sit behind a spy of the same name that
# runs the real one, renamed <name>.real.sh, in its place. Each spy logs its call in <name>-calls,
# one JSON line with the fake clock and the env the step gave it; the spy of ci-ok.sh then spends
# the row's ci-ok-seconds (0 where it names none) on the fake clock, the time the verdict's own
# judging takes. A timeout around ci-ok.sh shorter than that kills the spy at its simulated bound,
# before it can judge; a completed delay is logged in steps. Prints the copy's directory.
chain_copy() {
  local dir name
  dir=$(mutant_copy "${1:-}" "${2:-}" "${3:-}")
  for name in ci-ok ci-ok-hold ci-ok-reconcile; do
    mv "$dir/$name.sh" "$dir/$name.real.sh"
    {
      printf '#!/usr/bin/env bash\nsource %q\nname=%q\n' "$fake/clock.sh" "$name"
      cat <<'SH'
jq -n -c --arg at "$(ns_text "$(clock_ns)")" '{at: ($at | tonumber), env: ($ENV | {NEEDS, EVENT, HEAD_SHA,
  SELECTED_BY, PULL_REQUEST_ONLY, MERGE_GROUP_ONLY, ALWAYS_RUN, GH_READ_DEADLINE, GH_READ_NO_BUDGET_WAIT, BASE_SHA, BASE_REF,
  HEAD_REF, CI_OK_HOLD_AGE_SECONDS, CI_OK_HOLD_CREATED_AT, CI_OK_HOLD_RUN_SECONDS, CHECK_RUN_ID, CONCLUSION, STEP_TIMEOUT_MINUTES})}' \
  >> "$logs/$name-calls"
if [ "$name" = ci-ok ] && [ -s "$logs/ci-ok-seconds" ]; then
  seconds=$(<"$logs/ci-ok-seconds")
  start=$(clock_ns)
  clock_move "+$(secs_ns "$seconds")"
  printf '%s\t%s\tci-ok.sh judging\n' "$(ns_text "$start")" "$(ns_text "$(clock_ns)")" >> "$logs/steps"
fi
exec "$(dirname "${BASH_SOURCE[0]}")/$name.real.sh" "$@"
SH
    } > "$dir/$name.sh"
    chmod +x "$dir/$name.sh"
  done
  printf '%s\n' "$dir"
}
# The copy the steps after the wait run from where a row names no mutant.
chain=$(chain_copy)

# The run most rows read: merge-group run 47066326538, which passed, its listing whole, with the
# workflow files of its head. T0 is the second its wait starts in, unless a row says otherwise: there
# every judged job has ended but `envoy-go / envoy-go`, created 160 s before, which starts at T0+24
# and ends at T0+31.
run_id=47066326538
head=$(jq -r .head_sha "$data/run-$run_id.json")
wf=$data/workflows-$head
created=$(jq -r '.created_at | fromdate' "$data/run-$run_id.json")
T0=$(date -u -d 2026-12-03T08:49:17Z +%s)
# The base commit of the merge group of the event of run 47066326538, and of run 47251097814's below.
group_base=8f4a89d1c9fdfa7c62a56953065ba40db51b8a1e
jq -n --arg head "$head" --arg base "$group_base" '{action: "checks_requested", merge_group: {base_sha: $base,
  base_ref: "refs/heads/main", head_sha: $head,
  head_ref: "refs/heads/gh-readonly-queue/main/pr-6838-ab9c434a19de6d9bbae0a01fe60678d23fe9adab"}}' > "$work/event.json"
captured_needs=$(jq -c .needs "$data/needs-47066326538.json")
# The verdict's own check run, named ci-ok: the ci-ok job of run 47066326538's listing, which the
# reconcile step leaves alone as this job's own (CHECK_RUN_ID).
own_check_run=144126998760
# The step limits of the ci-ok-merge-group job, which a step run under the stand-in Runner.Worker
# passes as STEP_TIMEOUT_MINUTES, beside the job's 359.
declare -A step_minutes=([wait]=170 [verdict]=180 [hold]=175 [reconcile]=10)

# clock_op <op> [<arg>...]: one operation of the clock channel from this shell, as the stand-ins
# make it (clock_call); a failure is a harness failure.
clock_op() { bash -c 'source "$0"; clock_call "$@"' "$fake/clock.sh" "$@"; }

# gh_row <name> <clock start>: a fresh state for the stand-in GitHub, a fresh generation of its
# rules, and its fake clock at <clock start> (epoch seconds, decimals allowed). The acknowledged
# drain waits for accepted requests' threads as well as their clients before replacing the state.
gh_row() {
  local whole=${2%%.*} fraction=''
  clock_op drain || exit 1
  rm -rf -- "$srv"
  mkdir -p "$srv"
  printf '%s.%s%s\n' "$1" "$RANDOM" "$RANDOM" > "$srv/generation"
  [[ $2 != *.* ]] || fraction=${2#*.}
  fraction=${fraction}000000000
  printf '%s.%s\n' "$whole" "${fraction:0:9}" > "$srv/clock"
  : > "$srv/log"
  : > "$srv/answers"
  : > "$srv/sleeps"
  : > "$srv/timeouts"
  : > "$srv/replace-calls"
  : > "$srv/replace-dispatches"
  : > "$srv/steps"
  : > "$srv/git-calls"
  : > "$srv/ci-ok-calls"
  : > "$srv/ci-ok-hold-calls"
  : > "$srv/ci-ok-reconcile-calls"
}

# The jq definitions a row's listing program starts from: at(s), the time T0 + s; edit(name; f), f
# on that job; runs(name; from; to), that job started and completed at those offsets; last(from; to),
# the same for envoy-go / envoy-go; pad(n), n more jobs of a name no workflow declares.
read -r -d '' listing_lib <<'JQ' || true
def at($s): ($t0 + $s) | todate;
def edit($n; f): map(if .name == $n then f else . end);
def runs($n; $from; $to): edit($n; .started_at = at($from) | .completed_at = at($to));
def last($from; $to): runs("envoy-go / envoy-go"; $from; $to);
def pad($n): . + [range($n) as $i | .[0] | .id = 990000 + $i | .name = "padding \($i)"];
JQ

# serve_run [<listing program>] [<created>]: run 47066326538 on the stand-in GitHub: its object,
# created at <created> (epoch; by default its own creation), its listing through the program, and
# its artifacts: the changes-outputs artifact 900001 (changes-outputs.zip), created at 08:28:45,
# while its changes ran, and its ci-filters artifact, which the wait never reads.
serve_run() {
  jq --argjson c "${2:-$created}" '.created_at = ($c | todate)' "$data/run-$run_id.json" > "$srv/run-$run_id.json"
  jq --argjson t0 "$T0" "$listing_lib ${1:-.}" "$data/jobs-$run_id.json" > "$srv/jobs-$run_id.json"
  jq -n '[{id: 900002, name: "ci-filters", created_at: "2026-12-03T08:28:40Z"},
    {id: 900001, name: "changes-outputs", created_at: "2026-12-03T08:28:45Z"}]' > "$srv/artifacts-$run_id.json"
  cp "$data/changes-outputs.zip" "$srv/zip-900001.zip"
}

# rules <jq program>: the row's rules.json, the program run with $t0 (T0) and $created.
rules() { jq -n --argjson t0 "$T0" --argjson created "$created" "$1" > "$srv/rules.json"; }

# step_gap <seconds> <what>: moves the fake clock on by that much, logged in steps as <what>.
step_gap() {
  [ "$1" != 0 ] || return 0
  bash -c 'source "$0"; start=$(clock_ns); clock_move "+$(secs_ns "$1")"
    printf "%s\t%s\t%s\n" "$(ns_text "$start")" "$(ns_text "$(clock_ns)")" "$2" >> "$logs/steps"' "$fake/clock.sh" "$1" "$2"
}

# run_step [--dir <copy>] [--worker] [--limit <s>] [--gap <s>] <name> <subcommand> [<VAR=value>...]:
# runs that subcommand of the script in <copy> (by default $chain) as one step of the
# ci-ok-merge-group job of run <name>, whose steps share one RUNNER_TEMP, $work/runs/<name>: against
# the stand-in GitHub, with the fake clock's stand-ins first on PATH, in the env GitHub's runner
# gives a step of that job on a merge group's first attempt (the event, its head as GITHUB_SHA),
# the reconcile step with its own env: of ci-ok's reconcile env, HEAD_SHA (github.sha) and
# CHECK_RUN_ID, the verdict's own check run (job_after_wait gives it CONCLUSION); --limit gives a
# simulated step bound, and a separate real guard only fails a broken harness, never as status 124;
# with --worker under the stand-in Runner.Worker, with the job's JOB_TIMEOUT_MINUTES and the step's
# STEP_TIMEOUT_MINUTES; <gap> fake seconds after the step before it (GitHub's own time between two
# steps, 0 by default), logged in steps. A <VAR=value> of the
# row's overrides any of these. Sets step_status and step_out (its stdout and stderr). A <copy>
# that holds no ci-ok-merge-group.sh ends the part: an NC row whose mutant_copy found no line to
# mutate passes an empty <copy>, and must fail rather than pass on a step that never ran.
run_step() {
  local dir=$chain worker='' limit=- gap=0 name sub rt
  local -a cmd limits=() step_env=()
  while :; do
    case $1 in
      --dir) dir=$2; shift 2 ;;
      --worker) worker=yes; shift ;;
      --limit) limit=$2; shift 2 ;;
      --gap) gap=$2; shift 2 ;;
      *) break ;;
    esac
  done
  if [ ! -x "$dir/ci-ok-merge-group.sh" ]; then
    echo "run_step: no copy of the scripts at '$dir'" >&2
    exit 1
  fi
  name=$1 sub=$2
  shift 2
  rt=$work/runs/$name
  mkdir -p "$rt"
  step_gap "$gap" "the time before the $sub step"
  cmd=("$dir/ci-ok-merge-group.sh" "$sub")
  [ "$sub" != reconcile ] || step_env=(HEAD_SHA="$head" CHECK_RUN_ID="$own_check_run")
  if [ -n "$worker" ]; then
    cmd=("$work/bin/Runner.Worker" -c '"$@"; exit $?' worker "${cmd[@]}")
    limits=(JOB_TIMEOUT_MINUTES=359 "STEP_TIMEOUT_MINUTES=${step_minutes[$sub]:-}")
  fi
  set +e
  env -u JOB_TIMEOUT_MINUTES -u STEP_TIMEOUT_MINUTES -u GH_READ_DEADLINE -u GH_READ_NO_BUDGET_WAIT \
    -u GITHUB_TOKEN -u GH_RETRY_SECONDS -u CI_OK_WAIT_AGE_SECONDS -u CI_OK_HOLD_POLL_SECONDS -u MERGE_GROUP_WORK_UPLOAD -u CI_OK_FAKE_SCOPE \
    PATH="$fake:$PATH" GH_HOST=github.localhost GH_TOKEN=t GITHUB_API_URL=http://api.github.localhost \
    GH_CONFIG_DIR="$work/gh-config" GH_NO_UPDATE_NOTIFIER=1 GH_PROMPT_DISABLED=1 \
    HTTP_PROXY="http://127.0.0.1:$port" http_proxy="http://127.0.0.1:$port" NO_PROXY= no_proxy= \
    GITHUB_REPOSITORY=cybermonklabs/legion GITHUB_RUN_ID="$run_id" GITHUB_EVENT_PATH="$work/event.json" \
    GITHUB_RUN_ATTEMPT=1 GITHUB_EVENT_NAME=merge_group GITHUB_SHA="$head" GITHUB_SERVER_URL=https://github.com \
    RUNNER_TEMP="$rt" GITHUB_OUTPUT="$rt/github-output" CI_OK_WORKFLOW="$wf/ci.yaml" \
    CI_OK_REPLACE_SCRIPT="$fake/ci-ok-replace.sh" "${limits[@]}" "${step_env[@]}" \
    "$@" "$work/step" "$limit" "${cmd[@]}" > "$rt/$sub.out" 2>&1
  step_status=$?
  set -e
  if [ -s "$clock_error" ]; then
    cat "$clock_error" >&2
    exit 1
  fi
  clock_op drain || exit 1
  step_out=$(<"$rt/$sub.out")
}

# run_wait [--dir <copy>] [--worker] [--limit <s>] <name> [<VAR=value>...]: run_step's `wait` of
# the script in <copy> (by default this checkout's), in a fresh RUNNER_TEMP. Sets wait_status,
# wait_out (its stdout and stderr), mg (its state directory) and wait_end (the fake clock when it
# ended).
run_wait() {
  local -a opts=(--dir "$script_dir")
  while :; do
    case $1 in
      --dir) opts+=(--dir "$2"); shift 2 ;;
      --worker) opts+=(--worker); shift ;;
      --limit) opts+=(--limit "$2"); shift 2 ;;
      *) break ;;
    esac
  done
  rm -rf -- "$work/runs/$1"
  run_step "${opts[@]}" "$1" wait "${@:2}"
  wait_status=$step_status
  wait_out=$step_out
  mg=$work/runs/$1/ci-ok-merge-group
  wait_end=$(<"$srv/clock")
}

# job_after_wait [--dir <copy>] [--worker] [--gap <step>=<s>]... [--upload <s>:<outcome>] <name>
# [<VAR=value>...]: the steps of the ci-ok-merge-group job after the wait run_wait <name> ran,
# each through run_step under its if: in that job on a merge group's first attempt: the upload of
# merge-group-work, where the wait wrote upload_dir to GITHUB_OUTPUT (`steps.wait.outputs.upload_dir`),
# which takes <s> fake seconds (8 by default), logged in steps, and ends <outcome> (success by
# default; continue-on-error, so a failed upload fails no job), its outcome the verdict step's
# MERGE_GROUP_WORK_UPLOAD; the verdict (`!cancelled()`); the hold, where the verdict failed; else
# the reconcile, with CONCLUSION the job's status then (job.status, which is failure once a step
# failed). Sets upload_status (`skipped` where it did not run, else the outcome, and `no record`
# where upload_dir holds no merge-group-work.json), verdict_status, hold_status and
# reconcile_status (`skipped` for a step its if: skips), verdict_out, hold_out and reconcile_out,
# job_end (the fake clock when the job's last step ended) and job_conclusion (failure where a step
# failed).
job_after_wait() {
  local failed='' name upload=8:success dir
  local -a opts=() upload_env=()
  local -A gap=([verdict]=0 [hold]=0 [reconcile]=0)
  while :; do
    case $1 in
      --dir) opts+=(--dir "$2"); shift 2 ;;
      --worker) opts+=(--worker); shift ;;
      --gap) gap[${2%%=*}]=${2#*=}; shift 2 ;;
      --upload) upload=$2; shift 2 ;;
      *) break ;;
    esac
  done
  name=$1
  shift
  [ "$wait_status" = 0 ] || failed=yes
  upload_status=skipped
  dir=$(sed -n 's/^upload_dir=//p' "$work/runs/$name/github-output" 2> /dev/null || true)
  if [ -n "$dir" ]; then
    step_gap "${upload%%:*}" "the upload of merge-group-work"
    upload_status=${upload#*:}
    [ -f "$dir/merge-group-work.json" ] || upload_status="no record"
    upload_env=(MERGE_GROUP_WORK_UPLOAD="${upload#*:}")
  fi
  run_step "${opts[@]}" --gap "${gap[verdict]}" "$name" verdict "${upload_env[@]}" "$@"
  verdict_status=$step_status verdict_out=$step_out
  hold_status=skipped hold_out='' reconcile_status=skipped reconcile_out=''
  if [ "$verdict_status" != 0 ]; then
    failed=yes
    run_step "${opts[@]}" --gap "${gap[hold]}" "$name" hold "$@"
    hold_status=$step_status hold_out=$step_out
    [ "$hold_status" = 0 ] || failed=yes
  else
    run_step "${opts[@]}" --gap "${gap[reconcile]}" "$name" reconcile "$@" \
      CONCLUSION="$([ -z "$failed" ] && echo success || echo failure)"
    reconcile_status=$step_status reconcile_out=$step_out
    [ "$reconcile_status" = 0 ] || failed=yes
  fi
  job_end=$(<"$srv/clock")
  job_conclusion=$([ -z "$failed" ] && echo success || echo failure)
}

# run_job [--dir <copy>] [--worker] [--gap <step>=<s>]... <name> [<VAR=value>...]: run_wait <name>
# and job_after_wait <name>, each from <copy> (by default $chain).
run_job() {
  local dir=$chain
  local -a wait_opts=() job_opts=()
  while :; do
    case $1 in
      --dir) dir=$2; shift 2 ;;
      --worker) wait_opts+=(--worker); job_opts+=(--worker); shift ;;
      --gap | --upload) job_opts+=("$1" "$2"); shift 2 ;;
      *) break ;;
    esac
  done
  run_wait --dir "$dir" "${wait_opts[@]}" "$@"
  job_after_wait --dir "$dir" "${job_opts[@]}" "$@"
}

# The readers of a run's logs, each time an offset from T0 in seconds with three decimals.
# requests <ERE>: the arrival of each request whose `<METHOD> <path>?<query>` matches.
# ENVIRON preserves an ERE's backslashes: awk -v decodes them before compiling a dynamic ERE,
# and gawk turns \? into ?, which stops a query-specific assertion matching its request.
requests() { ROUTE_RE=$1 awk -F'\t' -v t0="$T0" '($2 " " $3) ~ ENVIRON["ROUTE_RE"] { printf "%.3f\n", $1 - t0 }' "$srv/log" 2> /dev/null || true; }
# answered <ERE>: `<offset> <status>` of each answer to a request that matches.
answered() { ROUTE_RE=$1 awk -F'\t' -v t0="$T0" '($3 " " $4) ~ ENVIRON["ROUTE_RE"] { printf "%.3f %s\n", $1 - t0, $2 }' "$srv/answers" 2> /dev/null || true; }
# off <epoch>: an epoch as an offset from T0.
off() { awk -v t="$1" -v t0="$T0" 'BEGIN { printf "%.3f\n", t - t0 }'; }
# sleeps: `<start> <end>` of each sleep the wait slept.
sleeps() { awk -F'\t' -v t0="$T0" '{ printf "%.3f %.3f\n", $1 - t0, $2 - t0 }' "$srv/sleeps" 2> /dev/null || true; }
# lines <text>: <text>'s lines joined by spaces, for one line of a check.
lines() { tr '\n' ' ' <<<"$1" | sed 's/ $//'; }
# first_pages: each request for page 1 of the run's jobs: the start of each full read, and each
# retry of that page.
first_pages() { requests '/actions/runs/[0-9]+/jobs\?.*[?&]page=1$'; }
# polls <status>: the requests of that poll route.
polls() { requests "check-runs\\?status=$1&"; }
# no_sleep_from <offset>: no sleep starts at or after that offset.
no_sleep_from() { [ "$(sleeps | awk -v t="$1" '$1 >= t' | wc -l)" = 0 ] && echo true || echo false; }
# one_tail_sleep <job end> [<end>]: R1's one sleep: at most one sleep overlaps the time from the
# last judged job's end to <end> (by default the wait's end), and its part after the job's end is at
# most 30 fake seconds; false where the sleeps log cannot be read.
one_tail_sleep() {
  awk -v t0="$T0" -v je="$1" -v we="${2:-$(off "$wait_end")}" -F'\t' '
    { s = $1 - t0; e = $2 - t0; if (s < we && e > je) { n++; p = e - (s > je ? s : je) } }
    END { print (n <= 1 && p <= 30.0005) ? "true" : "false" }' "$srv/sleeps" 2> /dev/null || echo false
}
# whole_time <start> [<end>]: whether the fake time from <start> to <end> (epochs; by default the
# wait's end) is the sleeps, the requests' latencies, the calls of the script, the time cuts moved
# the clock and the steps' own times (steps: ci-ok.sh's judging, the time between two steps) that
# ended by <end>, with no time unexplained.
whole_time() {
  local end=${2:-$wait_end}
  awk -F'\t' -v start="$1" -v end="$end" \
    -v script="$(jq -s --argjson end "$end" 'map(select(.end <= $end + 0.0005) | .end - .entry) | add // 0' "$srv/replace-calls")" '
    FILENAME ~ /sleeps$/ && $2 <= end + 0.0005 { t += $2 - $1 }
    FILENAME ~ /answers$/ && $1 <= end + 0.0005 { t += $5 }
    FILENAME ~ /timeouts$/ && $3 == "yes" && $4 <= end + 0.0005 { t += $4 - $1 }
    FILENAME ~ /steps$/ && $2 <= end + 0.0005 { t += $2 - $1 }
    END { d = end - start - t - script; print (d < 0.01 && d > -0.01) ? "true" : "false" }
  ' "$srv/sleeps" "$srv/answers" "$srv/timeouts" "$srv/steps"
}
# spied <name> <jq condition>: the condition holds of the calls of <name> (ci-ok, ci-ok-hold or
# ci-ok-reconcile) the spies of chain_copy logged, read as one JSON array.
spied() { jq -e -s "$2" "$srv/$1-calls" > /dev/null 2>&1 && echo true || echo false; }
# git_calls: the offset of each `git ls-remote` of the hold.
git_calls() { awk -F'\t' -v t0="$T0" '{ printf "%.3f\n", $1 - t0 }' "$srv/git-calls" 2> /dev/null || true; }
# needs_is <jq condition>: the condition holds of the needs the wait wrote.
needs_is() { jq -e "$1" "$mg/needs" > /dev/null 2>&1 && echo true || echo false; }
# no_refused: the wait wrote no refused.
no_refused() { [ ! -e "$mg/refused" ] && echo true || echo false; }

# The costs of the steps after the wait in the whole-chain rows R11 and R11h: ci-ok.sh judges in 1
# fake second, and the reconcile step's list of the head's ci-ok check runs answers in 5, holding a
# failing ci-ok that ci-ok-report.sh posted on the head, which the reconcile step sets to success.
chain_rules='{route: "check-runs\\?check_name=ci-ok&", latency: 5}'
chain_costs() {
  echo 1 > "$srv/ci-ok-seconds"
  jq '[.body.check_runs[] | select(.name == "ci-ok")][0]
    | [.id = 880100 | .status = "completed" | .conclusion = "failure" | .external_id = "ci-ok-post:47066326538"]' \
    "$data/commit-check-runs-29e7d6fb7b509fc2a441f8d99cca60cb925b9554-queued-1.json" > "$srv/check-runs-extra.json"
}
# chain_held <the last judged job's end> <the poll whose answer starts the last full read, or the
# last full read's start>: the whole chain of R11 and R11h, through the end of the reconcile step:
# R1's one sleep from the job's end to there, and no sleep from the given time on.
chain_held() {
  [ "$(one_tail_sleep "$1" "$(off "$job_end")")" = true ] && [ "$(no_sleep_from "$2")" = true ] \
    && echo true || echo false
}

if case_; then
echo "case: the fake clock cuts nested commands before a late HTTP answer and drains before the next case"
gh_row clock-nested "$T0"
serve_run 'last(-10; -5)'
rules '[{route: "^GET /repos/[^/]+/[^/]+/actions/runs/[0-9]+$", latency: 8, answer: "slow"}]'
run_wait --limit 5 clock-nested
check "the step's outer 5-second bound kills the inner 30-second request at 5, before its answer at 8" \
  "$([ "$wait_status" = 124 ] && [ "$(off "$wait_end")" = 5.000 ] \
    && [ "$(answered '/actions/runs/[0-9]+$')" = "5.000 -" ] && [ ! -s "$srv/replace-calls" ] && echo true || echo false)"
gh_row clock-after-cut "$T0"
serve_run 'last(-10; -5)'
run_wait clock-after-cut
check "the following case gets its own successful run read at zero, with no late answer or surviving timeout" \
  "$([ "$wait_status" = 0 ] && [ "$(answered '/actions/runs/[0-9]+$')" = "0.000 200" ] \
    && [ "$(no_refused)" = true ] && [ "$(off "$wait_end")" = 0.000 ] && echo true || echo false)"
check "route EREs keep the literal question mark when matching the real jobs request's query" \
  "$(is "$(requests '/jobs\?filter=latest&per_page=30&page=1$')" 0.000)"
fi

if case_; then
echo "case S1, S15, R11: the scheduled full read at 60 is the last, then the verdict and the reconcile step, one sleep in the tail"
r11_data() {
  gh_row r11 "$T0"
  serve_run 'pad(37)'
  rules "[{route: \"/actions/runs/[0-9]+/jobs\\\\?\", latency: 5}, $chain_rules]"
  echo 1 > "$srv/replace-seconds"
  chain_costs
}
r11_data
run_wait --dir "$chain" r11
check "R11: the wait exits 0, writes needs and no refused" "$([ "$wait_status" = 0 ] && [ -s "$mg/needs" ] && no_refused)"
check "S1: it reads its run first, then every jobs page, four of 30, then calls the script once" \
  "$(is "$(lines "$(awk -F'\t' '$1 - '"$T0"' < 21 { sub(/\?.*/, "", $3); print $2 " " $3 }' "$srv/log")") | calls: $(jq -s --argjson t0 "$T0" '[.[] | select(.entry - $t0 < 60)] | length' "$srv/replace-calls")" \
  "GET /repos/cybermonklabs/legion/actions/runs/47066326538 GET /repos/cybermonklabs/legion/actions/runs/47066326538/jobs GET /repos/cybermonklabs/legion/actions/runs/47066326538/jobs GET /repos/cybermonklabs/legion/actions/runs/47066326538/jobs GET /repos/cybermonklabs/legion/actions/runs/47066326538/jobs | calls: 1")"
check "S1: the script's jobs file is one JSON array of the 119 jobs created by then, each object as the stand-in served it" \
  "$(jq -e -n --slurpfile j "$srv/replace-jobs-1.json" --slurpfile all "$srv/jobs-$run_id.json" --argjson t0 "$T0" '
    ($j[0] | type) == "array" and ($j[0] | length) == 119
    and ($j[0] | map(.id)) == [$all[0][] | select(.created_at <= ($t0 + 20 | todate)) | .id]
    and ($j[0][] | select(.name == "changes")) == ($all[0][] | select(.name == "changes"))
    and ($j[0][] | select(.name == "envoy-go / envoy-go") | .status == "queued" and .steps == [])' > /dev/null && echo true || echo false)"
check "S1: t0 is the second the first full read starts in" "$(is "$(<"$mg/t0")" "$T0")"
check "R11: full reads start at 0 and 60, the poll at 30" \
  "$(is "$(lines "$(first_pages) | $(polls queued) $(polls in_progress)")" "0.000 60.000 | 30.000 30.000")"
check "R11: the job ends at 31, and one sleep, the one in progress then, overlaps the tail, 29 s of it" \
  "$(one_tail_sleep 31)"
check "R11: no sleep starts at or after 60, the start of the last full read" \
  "$(is "$(sleeps | awk '$1 >= 60' | wc -l)" 0)"
check "S15: the last full read reads no artifact: the one list and the one download come in the first" \
  "$(is "$(lines "$(requests '/artifacts')")" "21.000 21.000")"
check "R11: NEEDS is the captured toJSON(needs) of the run, changes' outputs among it" \
  "$(needs_is ". == $captured_needs")"
check "R11: the wait ends at 81, and its whole time is its sleeps, its requests' latencies and its two script calls" \
  "$([ "$(off "$wait_end")" = 81.000 ] && whole_time "$T0")"
job_after_wait r11
check "R11: the verdict step runs ci-ok.sh once, at 81, over the wait's NEEDS and classes, SELECTED_BY and MERGE_GROUP_ONLY among them, with EVENT, HEAD_SHA and the run's bound, and it passes" \
  "$([ "$verdict_status" = 0 ] && spied ci-ok "length == 1 and (.[0].at - $T0) == 81 and (.[0].env.NEEDS | fromjson) == $captured_needs
    and (.[0].env.SELECTED_BY | fromjson) == $(sed -n 's/^selected_by=//p' "$mg/classes")
    and (.[0].env.MERGE_GROUP_ONLY | fromjson) == $(sed -n 's/^merge_group_only=//p' "$mg/classes")
    and .[0].env.EVENT == \"merge_group\" and .[0].env.HEAD_SHA == \"$head\" and .[0].env.GH_READ_DEADLINE == \"$(<"$mg/deadline")\"")"
check "R11: the reconcile step runs ci-ok-reconcile.sh at 82 with the run's bound and CONCLUSION success, its list answers at 87, and it sets the posted ci-ok to success" \
  "$([ "$reconcile_status" = 0 ] && [ "$(spied ci-ok-reconcile "length == 1 and (.[0].at - $T0) == 82 and .[0].env.CONCLUSION == \"success\"
      and .[0].env.GH_READ_DEADLINE == \"$(<"$mg/deadline")\" and .[0].env.CHECK_RUN_ID == \"$own_check_run\"")" = true ] \
    && [ "$(lines "$(answered 'check-runs\?check_name=ci-ok&')")" = "87.000 200" ] \
    && [ "$(awk -F'\t' 'NF >= 3 { print $2 }' "$srv/patches")" = 880100 ] && grep -q '"conclusion": *"success"' "$srv/patches" \
    && echo true || echo false)"
check "R11: the job concludes success, and the reconcile step, 5 s, warns of nothing" \
  "$([ "$job_conclusion" = success ] && [ "$hold_status" = skipped ] && ! grep -q '::warning::' <<<"$reconcile_out" && echo true || echo false)"
check "R11: through the end of the reconcile step, one sleep overlaps the tail from 31, and none starts at or after 60" \
  "$(chain_held 31 60)"
check "R11: the chain ends at 87, and its whole time is its sleeps, its requests' latencies, its two script calls and ci-ok.sh's 1 s" \
  "$([ "$(off "$job_end")" = 87.000 ] && whole_time "$T0" "$job_end")"
fi

# The mutations of the NC rows below, each one line of ci-ok-merge-group.sh or gh-read.sh.
# A poll that finds no judged job unfinished starts no full read: the wait sleeps to the grid's next.
poll_finds_none_sleeps=(ci-ok-merge-group.sh '        full:*) judge "started by the poll" ;;' '        full:*) : ;;')
# A sleep to a time split into two sleeps.
split_sleep=(ci-ok-merge-group.sh '    sleep "$(gh_read_secs $((target - now)))"'
  '    sleep "$(gh_read_secs $(((target - now) / 2)))"; sleep "$(gh_read_secs $((target - now - (target - now) / 2)))"')
# The next full read scheduled 60 s after a read ends rather than on the t0 grid.
due_after_read=(ci-ok-merge-group.sh '    due_full_ms=$((t0_ms + (k + 1) * full_ms))' '    due_full_ms=$(($(gh_read_now_ms) + full_ms))')

r11h_held() { chain_held 61 90; }
r11h_data() {
  gh_row r11h "$T0"
  serve_run 'pad(37) | last(24; 61)'
  rules '[{route: "/actions/runs/[0-9]+/jobs\\?", attempts: [5, 6, 7, 8], latency: 0}, {route: "/actions/runs/[0-9]+/jobs\\?", latency: 5}, '"$chain_rules"']'
  printf '1\n0\n1\n' > "$srv/replace-seconds"
  chain_costs
}
if case_; then
echo "case S3, R11h (+NC): the poll at 90 finds the job that ended at 61 gone, the last full read starts at once, then the verdict and the reconcile step"
r11h_data
run_job r11h
check "R11h: full reads start at 0, 60 and 90, polls at 30 and 90" \
  "$(is "$(lines "$(first_pages) | $(polls queued) | $(polls in_progress)")" "0.000 60.000 90.000 | 30.000 90.000 | 30.000 90.000")"
check "S3, R11h: the last full read starts in the fake second the poll's answers arrive" \
  "$(is "$(lines "$(answered 'status=in_progress' | tail -n 1 | cut -d' ' -f1) $(first_pages | tail -n 1)")" "90.000 90.000")"
check "R11h: the wait ends at 111, its whole time its sleeps, latencies and script calls" \
  "$([ "$(off "$wait_end")" = 111.000 ] && whole_time "$T0")"
check "R11h: the verdict step runs ci-ok.sh at 111 and passes, and the reconcile step at 112 sets the posted ci-ok to success" \
  "$([ "$job_conclusion" = success ] && [ "$(spied ci-ok "length == 1 and (.[0].at - $T0) == 111")" = true ] \
    && [ "$(spied ci-ok-reconcile "length == 1 and (.[0].at - $T0) == 112 and .[0].env.CONCLUSION == \"success\"")" = true ] \
    && [ "$(awk -F'\t' 'NF >= 3 { print $2 }' "$srv/patches")" = 880100 ] && echo true || echo false)"
check "R11h: through the end of the reconcile step, one sleep, 60 to 90, overlaps the tail from 61, 29 s of it, and none comes after the poll at 90" \
  "$(r11h_held)"
check "R11h: the chain ends at 117, its whole time its sleeps, latencies, script calls and ci-ok.sh's 1 s" \
  "$([ "$(off "$job_end")" = 117.000 ] && whole_time "$T0" "$job_end")"
r11h_data
run_job --dir "$(chain_copy "${poll_finds_none_sleeps[@]}")" r11h-nc1
check "R11h NC: a wait that sleeps to its next 60-second deadline after the poll records a sleep after it" \
  "$(fails_there "$(r11h_held)")"
r11h_data
run_job --dir "$(chain_copy "${split_sleep[@]}")" r11h-nc2
check "R11h NC: a wait that sleeps from 60 to 75 and again from 75 to 90 records two sleeps in the tail" \
  "$(fails_there "$(r11h_held)")"
fi

r11a_held() { [ "$(one_tail_sleep 75)" = true ] && [ "$(first_pages | tail -n 1)" = 90.000 ] && echo true || echo false; }
r11a_data() {
  gh_row r11a "$T0"
  serve_run 'last(24; 75)'
}
if case_; then
echo "case R11a (+NC): the job ends between two polls, and the next poll's empty answer starts the last full read"
r11a_data
run_wait r11a
check "R11a: the poll at 90 finds none, the last full read starts at 90, and one sleep overlaps the tail" "$(r11a_held)"
check "R11a: the wait ends at 90" "$(is "$(off "$wait_end")" 90.000)"
r11a_data
run_wait --dir "$(mutant_copy "${poll_finds_none_sleeps[@]}")" r11a-nc
check "R11a NC: a wait that sleeps to its next 60-second deadline after the poll records a sleep past 30 s after the end" \
  "$(fails_there "$(r11a_held)")"
fi

if case_; then
echo "case R11b: each page answers in 7 fake seconds"
gh_row r11b "$T0"
serve_run 'pad(37) | last(24; 89)'
rules '[{route: "/actions/runs/[0-9]+/jobs\\?", latency: 7}]'
run_wait r11b
check "R11b: the job ends at 89, and one sleep overlaps the tail" "$(one_tail_sleep 89)"
check "R11b: each of the three full reads logs one ::warning:: naming its four slow pages and their 7 s, and nothing else warns" \
  "$([ "$(grep -c '^::warning::' <<<"$wait_out")" = 3 ] \
    && [ "$(grep '^::warning::full read [123]: ' <<<"$wait_out" | grep -o 'jobs page [1-4] of run [0-9]* took 7.000 s' | wc -l)" = 12 ] \
    && echo true || echo false)"
fi

if case_; then
echo "case R11c: a listing of five pages of 5 fake seconds"
gh_row r11c "$T0"
serve_run 'pad(39) | last(24; 89)'
rules '[{route: "/actions/runs/[0-9]+/jobs\\?", latency: 5}]'
run_wait r11c
check "R11c: the job ends at 89, and one sleep overlaps the tail" "$(one_tail_sleep 89)"
check "R11c: each full read reads five pages and logs one ::warning:: naming the fifth page's 5 s, and no other page" \
  "$([ "$(requests '/jobs\?.*[?&]page=5$' | wc -l)" = 3 ] && [ "$(grep -c '^::warning::' <<<"$wait_out")" = 3 ] \
    && [ "$(grep -c '^::warning::full read [123]: jobs page 5 of run [0-9]* took 5.000 s$' <<<"$wait_out")" = 3 ] \
    && echo true || echo false)"
fi

r11e_held() { [ "$(lines "$(first_pages) | $(polls queued)")" = "0.000 60.000 120.000 | 35.000 95.000" ] && echo true || echo false; }
r11e_data() {
  gh_row r11e "$T0"
  serve_run 'pad(39) | last(24; 100)'
  rules '[{route: "/actions/runs/[0-9]+/jobs\\?", latency: 7}]'
}
if case_; then
echo "case R11e (+NC): a full read of 35 s moves neither the poll's turn nor the grid"
r11e_data
run_wait r11e
check "R11e: the poll due at 30 runs at 35 with no sleep, the next full read starts at 60, the poll due at 90 at 95" "$(r11e_held)"
check "R11e: no sleep comes between the first read's end at 35 and the poll" "$(is "$(sleeps | head -n 1)" "35.000 60.000")"
check "R11e: no excess is logged" "$(is "$(grep -c ' late, ' <<<"$wait_out")" 0)"
r11e_data
run_wait --dir "$(mutant_copy "${due_after_read[@]}")" r11e-nc
check "R11e NC: a wait that schedules the next full read 60 s after a read ends starts it at 95" \
  "$([ "$(fails_there "$(r11e_held)")" = true ] && first_pages | grep -qx 95.000 && echo true || echo false)"
fi

# R12's run: envoy-go / envoy-go runs from -10 to 215 and daemon-go / daemon-go-race from -5 to 100,
# and a check run of another suite is queued throughout.
r12_data() {
  gh_row "$1" "$T0"
  serve_run 'last(-10; 215) | runs("daemon-go / daemon-go-race"; -5; 100)'
  jq '[.body.check_runs[] | select(.name == "changes")]' \
    "$data/commit-check-runs-29e7d6fb7b509fc2a441f8d99cca60cb925b9554-queued-1.json" > "$srv/check-runs-extra.json"
}
# inm <status>: the If-None-Match of each request of that poll route.
inm() { ROUTE_RE="check-runs\\?status=$1&" awk -F'\t' '$3 ~ ENVIRON["ROUTE_RE"] { print $4 }' "$srv/log"; }
# poll_window: the most poll requests any 30-second window holds.
poll_window() {
  { polls queued; polls in_progress; } | sort -n | awk '{ t[NR] = $1 } END {
    for (i = 1; i <= NR; i++) { c = 0; for (j = 1; j <= NR; j++) if (t[j] >= t[i] && t[j] < t[i] + 30) c++; if (c > m) m = c }
    print m + 0 }'
}
if case_; then
echo "case S2, S4, S12, R12, R14: full reads on the grid whatever the polls show; one request per route a poll"
r12_data r12
run_wait r12
check "R12, S4: full reads start at 0, 60, 120, 180 and 240 and at no other time" \
  "$(is "$(lines "$(first_pages)")" "0.000 60.000 120.000 180.000 240.000")"
check "S2, R14: each poll at 30 + 60k sends one request to each route, and no poll request falls at any other time" \
  "$(is "$(lines "$(polls queued) | $(polls in_progress)")" "30.000 90.000 150.000 210.000 | 30.000 90.000 150.000 210.000")"
check "R14: the polls see change and no change: 200 and 304 answers on both routes" \
  "$(is "$(lines "$(answered 'check-runs\?status=' | cut -d' ' -f2)")" "200 200 200 304 200 200 304 304")"
check "R14: each route's first request carries no If-None-Match and each later one carries the ETag kept for it" \
  "$([ "$(inm queued | head -n 1)" = - ] && [ "$(inm in_progress | head -n 1)" = - ] \
    && [ "$(inm queued | tail -n +2 | grep -c -v '^-$')" = 3 ] && [ "$(inm in_progress | tail -n +2 | grep -c -v '^-$')" = 3 ] \
    && echo true || echo false)"
check "R14: the two routes keep two ETags" \
  "$(is "$(comm -12 <(inm queued | sort -u) <(inm in_progress | sort -u) | grep -c -v '^-$')" 0)"
check "R14: no 30-second window holds more than 2 poll requests" "$(is "$(poll_window)" 2)"
check "S12: at 90 the in_progress route answers 304, its kept answer shows the judged jobs still running, and no full read starts" \
  "$(is "$(lines "$(answered 'check-runs\?status=' | awk '$1 == "90.000" { print $2 }') $(first_pages | grep -c '^90\.')")" "200 304 0")"
fi

if case_; then
echo "case S13, R14b: a poll route refused with ETags kept: 2 requests, the kept answer intact, no early full read"
r12_data r14b
rules '[{route: "check-runs\\?status=queued&", attempts: [2], answer: "502"}]'
run_wait r14b
check "R14b: the poll at 90 sends exactly 2 requests, the queued route answered 502 and the in_progress route 304" \
  "$(is "$(lines "$(answered 'check-runs\?status=' | awk '$1 >= 90 && $1 < 120')")" "90.000 502 90.000 304")"
check "R14b: the wait warns of the refused poll and starts no full read before 120" \
  "$(grep -q '^::warning::the poll at t0+90.000 s: the queued poll was refused' <<<"$wait_out" \
    && [ "$(lines "$(first_pages)")" = "0.000 60.000 120.000 180.000 240.000" ] && echo true || echo false)"
check "R14b: the queued route's kept ETag and answer stay: the poll at 150 sends the ETag sent at 90 and gets 304" \
  "$([ "$(inm queued | sed -n 2p)" = "$(inm queued | sed -n 3p)" ] \
    && [ "$(answered 'check-runs\?status=queued' | sed -n 3p)" = "150.000 304" ] && echo true || echo false)"
check "R14b: no 30-second window holds more than 2 poll requests" "$(is "$(poll_window)" 2)"
fi

if case_; then
echo "case S14, R13: a full read retried past the next full read's time warns once and the grid resumes"
gh_row r13 "$T0"
serve_run 'last(-10; 190)'
rules '[{route: "/jobs\\?.*[?&]page=1$", attempts: [2], latency: 45, answer: "502"}, {route: "/jobs\\?.*[?&]page=1$", attempts: [3], latency: 10}]'
run_wait r13
check "R13: the read at 60 is retried and ends at 125, and the log holds one ::warning:: naming its page and delay" \
  "$([ "$(grep -c '^::warning::' <<<"$wait_out")" = 1 ] \
    && grep -q '^::warning::full read 2: jobs page 1 of run [0-9]* took 65.000 s in 2 runs, retried' <<<"$wait_out" && echo true || echo false)"
check "R13, S14c: the read due at 120 starts at 125, 5 s late, which the log names, and the grid resumes at 180" \
  "$(grep -q 'the full read due at t0+120.000 s starts 5.000 s late' <<<"$wait_out" \
    && [ "$(lines "$(first_pages)")" = "0.000 60.000 115.000 125.000 180.000 210.000" ] \
    && [ "$(lines "$(polls queued)")" = "30.000 150.000 210.000" ] && echo true || echo false)"
check "R13: and the wait concludes" "$([ "$wait_status" = 0 ] && [ -s "$mg/needs" ] && no_refused)"
fi

# R13c's run: every judged job has ended but envoy-go / envoy-go, which runs from 24 to 31, and
# each sleep runs 0.020 s past its time, as a runner's sleep does by some milliseconds.
r13c_data() {
  gh_row "$1" "$T0"
  serve_run
  echo 0.020 > "$srv/sleep-overshoot"
}
# r13c_held: the poll due at 30 runs at 30.020 and the full read due at 60 starts at 60.020, each
# after a sleep that ran past its time, and no line of the log names a full read as late.
r13c_held() {
  [ "$(lines "$(polls queued) | $(first_pages)")" = "30.020 | 0.000 60.020" ] \
    && ! grep -q ' starts [0-9.]* s late' <<<"$wait_out" && echo true || echo false
}
# The full read's lateness read off the clock after the sleep, as the wait read it before: any
# sleep past its time is a late start.
late_after_sleep=(ci-ok-merge-group.sh '    if [ "$read_end" -gt "$due_full_ms" ]; then' '    if [ "$late" -gt 0 ]; then')
if case_; then
echo "case R13c (+NC): a sleep that runs 0.020 s past its time makes no full read late, and the log names none"
r13c_data r13c
run_wait r13c
check "R13c: each sleep runs 0.020 s past its time, the poll ends before 60, the full read due at 60 starts at 60.020, and the log names no late start" \
  "$(r13c_held)"
r13c_data r13c-nc
run_wait --dir "$(mutant_copy "${late_after_sleep[@]}")" r13c-nc
check "R13c NC: a wait that reads the lateness after the sleep logs the full read due at 60 as starting 0.020 s late" \
  "$([ "$(fails_there "$(r13c_held)")" = true ] \
    && grep -q 'the full read due at t0+60.000 s starts 0.020 s late' <<<"$wait_out" && echo true || echo false)"
fi

if case_; then
echo "case S14b, R13b: a page answers 502, gh_read's 10 s pause, and the grid holds"
gh_row r13b "$T0"
serve_run 'last(-10; 190)'
rules '[{route: "/jobs\\?.*[?&]page=2$", attempts: [2], answer: "502"}]'
run_wait r13b
check "R13b: one ::warning:: names page 2 and its delay of 10 s" \
  "$([ "$(grep -c '^::warning::' <<<"$wait_out")" = 1 ] \
    && grep -q '^::warning::full read 2: jobs page 2 of run [0-9]* took 10.000 s in 2 runs' <<<"$wait_out" && echo true || echo false)"
check "R13b: the next poll and the next full read fall at their grid times" \
  "$(is "$(lines "$(polls queued) | $(first_pages)")" "30.000 90.000 150.000 210.000 | 0.000 60.000 120.000 180.000 210.000")"
fi

if case_; then
echo "case S14c, R37: a first read of 70 s delays the read due at 60, which hands the cancel at 2 to the script"
gh_row r37 "$T0"
serve_run 'runs("typecheck / typecheck"; -100; 2) | edit("typecheck / typecheck"; .conclusion = "cancelled") | last(-10; 130)'
rules '[{route: "/jobs\\?.*[?&]page=1$", attempts: [1], latency: 1}, {route: "/jobs\\?.*[?&]page=2$", attempts: [1], latency: 35},
  {route: "/jobs\\?.*[?&]page=3$", attempts: [1], latency: 34}]'
run_wait r37
check "R37: the read due at 60 starts at 70, when the first ends, and the log names the 10 s excess" \
  "$(grep -q 'the full read due at t0+60.000 s starts 10.000 s late' <<<"$wait_out" \
    && [ "$(lines "$(first_pages)")" = "0.000 70.000 120.000 150.000" ] && echo true || echo false)"
check "R37: the first read saw typecheck running; the script gets its cancel at the end of the delayed read, at 70" \
  "$(jq -e -n --slurpfile a "$srv/replace-jobs-1.json" --slurpfile b "$srv/replace-jobs-2.json" '
    ($a[0][] | select(.name == "typecheck / typecheck") | .status == "in_progress")
    and ($b[0][] | select(.name == "typecheck / typecheck") | .status == "completed" and .conclusion == "cancelled")' > /dev/null \
    && [ "$(off "$(jq -s '.[1].end' "$srv/replace-calls")")" = 70.000 ] && echo true || echo false)"
check "R37: the reads after it fall on the t0 grid: the poll at 90 and the full read at 120" \
  "$(is "$(lines "$(polls queued)")" "90.000 150.000")"
fi

# A page of 100 check runs, all of another suite, on the queued route.
hundred_others() {
  jq '[.body.check_runs[] | select(.name == "changes")][0] as $c | [range(101) as $i | $c | .id = 880000 + $i | .name = "other \($i)"]' \
    "$data/commit-check-runs-29e7d6fb7b509fc2a441f8d99cca60cb925b9554-queued-1.json" > "$srv/check-runs-extra.json"
}
r14c_held() { [ "$(lines "$(first_pages)")" = "0.000 30.000" ] && [ "$(lines "$(polls queued) $(polls in_progress)")" = "30.000 30.000" ] && echo true || echo false; }
r14c_data() {
  gh_row r14c "$T0"
  serve_run 'last(-10; 1)'
  hundred_others
}
page_of_100_unfinished=(ci-ok-merge-group.sh '        "full: a page of 100 check runs holds no judged job still unfinished, and no later page is read"'
  '        "unfinished: a page of 100"')
if case_; then
echo "case S13b, R14c (+NC): a page of 100 check runs, none counted, starts the full read at once"
r14c_data
run_wait r14c
check "R14c: the poll at 30 answers 100 check runs of another suite, and the full read starts at 30 with no third poll request" "$(r14c_held)"
check "R14c: the job ends at 1, and one sleep overlaps the tail" "$(one_tail_sleep 1)"
r14c_data
run_wait --dir "$(mutant_copy "${page_of_100_unfinished[@]}")" r14c-nc
check "R14c NC: a wait that reads a page of 100 as unfinished sleeps to 60" \
  "$([ "$(fails_there "$(r14c_held)")" = true ] && first_pages | grep -qx 60.000 && echo true || echo false)"
fi

r14e_held() {
  [ "$(polls in_progress | wc -l)" = 1 ] && [ "$(requests '/moved' | wc -l)" = 0 ] && [ "$(poll_window)" -le 2 ] \
    && [ "$(lines "$(first_pages)")" = "0.000 60.000" ] && echo true || echo false
}
r14e_data() {
  gh_row r14e "$T0"
  serve_run 'last(-10; 1)'
  rules '[{route: "check-runs\\?status=in_progress&", answer: "redirect", location: "http://api.github.localhost/repos/cybermonklabs/legion/moved"}]'
}
conditional_with_gh_api=(ci-ok-merge-group.sh 'gh_read_conditional "$1" "$2"' 'gh api "$2"')
if case_; then
echo "case R14e (+NC): a poll route answers 301: one request, none to its Location, read as unfinished"
r14e_data
run_wait r14e
check "R14e: one request to the in_progress route, none to the redirect's destination, the poll unfinished, the full read at 60" "$(r14e_held)"
check "R14e: the wait warns of the poll" "$(contains "$wait_out" '^::warning::the poll at t0+30.000 s: the in_progress poll was refused')"
r14e_data
run_wait --dir "$(mutant_copy "${conditional_with_gh_api[@]}")" r14e-nc
check "R14e NC: a conditional read with gh api, which follows the redirect, makes three requests" \
  "$([ "$(fails_there "$(r14e_held)")" = true ] && [ "$(requests 'check-runs\?status=|/moved' | wc -l)" = 3 ] && echo true || echo false)"
fi

if case_; then
echo "case S16, R16: the verdict's own ci-ok, the skipped twin and the exempt jobs are waited for by none"
gh_row r16 "$T0"
twin=$(yq '.jobs["ci-ok"].name' "$wf/ci.yaml")
serve_run
jq --argjson t0 "$T0" --arg twin "$twin" "$listing_lib"'
  (first(.[] | select(.name == "ci-ok"))) as $own
  | last(-5; 10)
  | edit("pr-title"; .started_at = at(-50) | .completed_at = at(100000))
  | edit("ci-ok"; .name = $twin | .created_at = at(-60) | .started_at = at(-60) | .completed_at = at(-61) | .conclusion = "skipped" | .steps = [])
  | . + [$own | .id = 990100 | .created_at = at(-60) | .started_at = at(-50) | .completed_at = at(100000)]' \
  "$data/jobs-$run_id.json" > "$srv/jobs-$run_id.json"
run_wait r16
check "R16: the poll at 30 shows the own ci-ok and pr-title in progress, counts neither, and the full read it starts is the last" \
  "$([ "$(lines "$(first_pages)")" = "0.000 30.000" ] && [ "$(off "$wait_end")" = 30.000 ] && echo true || echo false)"
check "R16: the last jobs file holds the own ci-ok, the skipped twin and pr-title, and NEEDS names none of them" \
  "$(jq -e -n --slurpfile j "$srv/replace-jobs-2.json" --slurpfile n "$mg/needs" --arg twin "$twin" '
    any($j[0][]; .id == 990100 and .status == "in_progress") and any($j[0][]; .name == $twin and .conclusion == "skipped")
    and any($j[0][]; .name == "pr-title" and .status == "in_progress")
    and ($n[0] | has("ci-ok") or has("pr-title") or has("private-names") or has("cancel-started") | not)' > /dev/null && echo true || echo false)"
fi

if case_; then
echo "case R5 (the wait's part), S5: at the run's start most judged jobs are not listed, and each empty poll reads in full"
gh_row r5 "$T0"
serve_run 'map(if .name == "changes" then .created_at = at(-2) | .started_at = at(5) | .completed_at = at(20)
  else .created_at = at(100) | if .conclusion == "skipped" then .started_at = at(100) | .completed_at = at(100)
    else .started_at = at(101) | .completed_at = at(105) end end)' $((T0 - 2))
jq -n --argjson t0 "$T0" '[{id: 900001, name: "changes-outputs", created_at: ($t0 + 19 | todate)}]' > "$srv/artifacts-$run_id.json"
run_wait r5
check "R5: the first full read lists changes queued and not priority-conflicts, and the wait goes on" \
  "$(jq -e '(.[] | select(.name == "changes") | .status == "queued") and all(.[]; .name != "priority-conflicts")' \
    "$srv/replace-jobs-1.json" > /dev/null && [ "$(first_pages | wc -l)" -gt 1 ] && echo true || echo false)"
check "S5: each poll that shows none starts a full read at once, the jobs not listed stay unfinished, and the next poll starts another" \
  "$(is "$(lines "$(first_pages) | $(polls queued)")" "0.000 30.000 60.000 90.000 120.000 | 30.000 90.000")"
check "R5, S5: the wait ends once every job is listed and ended, at 120, and reads changes' outputs at 30" \
  "$([ "$(off "$wait_end")" = 120.000 ] && [ "$(lines "$(requests '/artifacts')")" = "30.000 30.000" ] \
    && needs_is '.changes.outputs.typecheck == "true" and .["priority-conflicts"].result == "success"' | grep -q true && echo true || echo false)"
fi

if case_; then
echo "case S15b (this run's own changes): changes and every other job end between two full reads, and the last read keeps the outputs"
gh_row s15b "$T0"
serve_run 'map(if .name == "changes" then .created_at = at(-30) | .started_at = at(-25) | .completed_at = at(10)
  else .created_at = at(-20) | if .conclusion == "skipped" then .started_at = at(-20) | .completed_at = at(-20)
    else .started_at = at(-19) | .completed_at = at(20) end end)'
jq -n --argjson t0 "$T0" '[{id: 900001, name: "changes-outputs", created_at: ($t0 + 9 | todate)}]' > "$srv/artifacts-$run_id.json"
run_wait s15b
check "S15b: the read the empty poll at 30 starts finds every job ended, and lists and downloads the outputs on that read, with no sleep after it" \
  "$([ "$(lines "$(first_pages)")" = "0.000 30.000" ] && [ "$(lines "$(requests '/artifacts')")" = "30.000 30.000" ] \
    && [ "$(off "$wait_end")" = 30.000 ] && [ "$(sleeps | awk '$1 >= 30' | wc -l)" = 0 ] && echo true || echo false)"
check "S15b: and NEEDS carries those outputs" "$(needs_is '.changes.outputs.typecheck == "true" and .lint.result == "success"')"
fi

if case_; then
echo "case S9: ci-ok-replace.sh exits non-zero: the wait ends on that read and names it"
gh_row s9 "$T0"
serve_run 'last(-10; -5)'
echo 3 > "$srv/replace-exit"
run_wait s9
check "S9: refused names the script's call, an ::error:: names it, and every job it could not judge is unread" \
  "$([ "$(<"$mg/refused")" = "the call of ci-ok-replace.sh verdict, which exited 3" ] \
    && contains "$wait_out" '^::error::this wait could not read the call of ci-ok-replace.sh verdict' | grep -q true \
    && needs_is 'all(.[]; .result == "unread")' | grep -q true && echo true || echo false)"
fi

if case_; then
echo "case S9b (+NC): ci-ok-replace.sh prints a replacing line whose run id is outside GitHub's form: the wait ends on that read, naming ci-ok-replace-lines.jq"
s9b_data() {
  gh_row "$1" "$T0"
  serve_run 'last(-10; -5)'
  printf 'typecheck / typecheck\treplacing\t47500000001x\n' > "$srv/replace-stdout"
}
s9b_held() {
  [ "$(cat "$mg/refused" 2> /dev/null)" = "the lines ci-ok-replace.sh verdict printed, which ci-ok-replace-lines.jq could not read" ] \
    && contains "$wait_out" '^::error::this wait could not read the lines ci-ok-replace.sh verdict printed, which ci-ok-replace-lines.jq could not read' | grep -q true \
    && echo true || echo false
}
s9b_data s9b
run_wait s9b
check "S9b: refused and an ::error:: name ci-ok-replace-lines.jq's refusal of the script's lines, on the first read, with no read of a replacement run" \
  "$([ "$(s9b_held)" = true ] && [ -z "$(requests '/attempts/1|/actions/workflows/ci.yaml/runs')" ] && echo true || echo false)"
s9b_data s9b-nc
run_wait --dir "$(mutant_copy "${replacing_any_run[@]}")" s9b-nc
check "S9b NC: a parse with no digit test of replacing's run id reads the line, and the wait sends 47500000001x to GitHub in a route" \
  "$([ "$(fails_there "$(s9b_held)")" = true ] && [ -n "$(requests '/actions/runs/47500000001x/attempts/1$')" ] && echo true || echo false)"
fi

if case_; then
echo "case S9, R18: a jobs page refused at every attempt ends the wait on that read"
gh_row r18 "$T0"
serve_run 'last(-10; 100)'
rules '[{route: "/jobs\\?.*[?&]page=2$", attempts: [2, 3, 4], answer: "502"}]'
run_wait r18
check "R18: three attempts at 60, 70 and 90, then refused names the page, with no script call on that read" \
  "$([ "$(lines "$(requests '/jobs\?.*[?&]page=2$')")" = "0.000 60.000 70.000 90.000" ] \
    && [ "$(<"$mg/refused")" = "jobs page 2 of run 47066326538" ] && [ "$(wc -l < "$srv/replace-calls")" = 1 ] && echo true || echo false)"
check "R18: the jobs the first read judged keep their results, and envoy-go, still unfinished there, is unread" \
  "$(needs_is '.changes.result == "success" and .lint.result == "success" and .["envoy-go"].result == "unread"')"
check "R18: an ::error:: names the refused page" "$(contains "$wait_out" '^::error::this wait could not read jobs page 2 of run 47066326538,')"
fi

if case_; then
echo "case S9, R18b: only the changes-outputs download refused at every attempt, every judged job green"
gh_row r18b "$T0"
serve_run 'last(-10; -5)'
rules '[{route: "/zip$", answer: "502"}]'
run_wait r18b
check "R18b: refused names the artifact read, changes is unread, and the other jobs keep their results" \
  "$([ "$(<"$mg/refused")" = "the changes-outputs artifact 900001 of run 47066326538" ] \
    && needs_is '.changes.result == "unread" and .lint.result == "success" and .["envoy-go"].result == "success"' | grep -q true \
    && [ "$(requests '/zip$' | wc -l)" = 3 ] && echo true || echo false)"
run_step --dir "$chain" r18b verdict
check "R18b: the consumer verdict fails on the exhausted download before ci-ok.sh can report success" \
  "$([ "$step_status" = 1 ] && [ ! -s "$srv/ci-ok-calls" ] \
    && contains "$step_out" '^::error::this verdict fails without judging the jobs.*the changes-outputs artifact 900001 of run 47066326538')"
fi

if case_; then
echo "case S9, R22: only the run's own read refused at every attempt, every judged job green: no fallback"
gh_row r22 "$T0"
serve_run 'last(-10; -5)'
rules '[{route: "^GET /repos/[^/]+/[^/]+/actions/runs/[0-9]+$", answer: "502"}]'
run_wait r22
check "R22: three requests of the run, no jobs page, no script call, and refused names the run's read" \
  "$([ "$(requests '/actions/runs/[0-9]+$' | wc -l)" = 3 ] && [ "$(requests '/jobs' | wc -l)" = 0 ] \
    && [ "$(wc -l < "$srv/replace-calls")" = 0 ] && grep -q '^actions/runs/47066326538, the read of this run' "$mg/refused" \
    && echo true || echo false)"
check "R22: every judged job is unread, and an ::error:: names the run's read" \
  "$([ "$(needs_is 'all(.[]; .result == "unread") and length == 53')" = true ] \
    && contains "$wait_out" '^::error::this wait could not read actions/runs/47066326538' | grep -q true && echo true || echo false)"
fi

# The rows of the run's 170-minute bound (10,200 s after its creation): each moves the run's creation
# so that T0 falls at the run age it names.
bound=10200
# behind_front: the remote the hold's git ls-remote reads, the queue's branch at a commit that is
# not the group's base and the group's branch at its head: the group stands behind the front.
behind_front() { printf '%s %s\n' 1111111111111111111111111111111111111111 "$head" > "$srv/remote"; }
# hold_on_bound <end>: the hold ran once the verdict failed, read the refs once at <end> (an offset),
# found the group behind the front at its age bound, and let the failing verdict go up at once,
# sleeping nothing, with the job failure.
hold_on_bound() {
  [ "$hold_status" = 0 ] && [ "$(lines "$(git_calls)")" = "$1" ] && [ "$(sleeps | awk -v t="$1" '$2 > t' | wc -l)" = 0 ] \
    && [ "$(off "$job_end")" = "$1" ] && grep -q '^::warning::This group still stands behind the front of the queue after 0 s, at its deadline' <<<"$hold_out" \
    && [ "$job_conclusion" = failure ] && echo true || echo false
}
no_deadline_export=(ci-ok-merge-group.sh '  deadline_ms=$((deadline * 1000))' '  deadline_ms=$((deadline * 1000)); return')
r28_held() {
  [ "$(off "$wait_end")" = 8700.000 ] && [ ! -s "$srv/sleeps" ] && grep -q 'jobs page 1 of run 47066326538' "$mg/refused" \
    && grep -q "the run's 170-minute bound" "$mg/refused" && echo true || echo false
}
r28_data() {
  gh_row r28 "$T0"
  serve_run 'last(-10; 100000)' $((T0 - 1200))
  rules '[{route: "/jobs\\?.*[?&]page=1$", attempts: [1], latency: 8700, answer: "spent", reset: ($t0 - 1200 + 10800)}]'
}
if case_; then
echo "case S11, R28 (+NC): a spent budget at run age 165 whose reset falls at 180 ends the wait at 165, and the hold holds to 170:00"
r28_data
run_wait --worker --dir "$chain" r28 JOB_TIMEOUT_MINUTES=359 STEP_TIMEOUT_MINUTES=170
check "R28: the wait ends at run age 165:00 with no sleep, refused naming the page and the 170-minute bound" "$(r28_held)"
check "R28: an ::error:: names the refused read and the bound" \
  "$(contains "$wait_out" "^::error::this verdict reached the run's 170-minute bound.*jobs page 1 of run 47066326538")"
behind_front
job_after_wait --worker r28
check "R28: the verdict step fails on refused, naming the page and the bound, and never runs ci-ok.sh" \
  "$([ "$verdict_status" = 1 ] && grep -q "^::error::this verdict fails without judging the jobs, because the wait did not see this run through: the run's 170-minute bound.*jobs page 1 of run 47066326538" <<<"$verdict_out" \
    && [ ! -s "$srv/ci-ok-calls" ] && echo true || echo false)"
check "R28: the hold step runs ci-ok-hold.sh with the hold's age bound, the run's creation the wait kept, no run bound and no GH_READ_DEADLINE" \
  "$(spied ci-ok-hold "length == 1 and (.[0].at - $T0) == 8700 and .[0].env.CI_OK_HOLD_AGE_SECONDS == \"10200\"
    and .[0].env.CI_OK_HOLD_CREATED_AT == $(jq .created_at "$srv/run-$run_id.json") and .[0].env.CI_OK_HOLD_RUN_SECONDS == null
    and .[0].env.GH_READ_DEADLINE == null and .[0].env.STEP_TIMEOUT_MINUTES == \"175\"")"
check "R28: ci-ok-hold.sh enters the hold at 165:00 and reads the refs every 30 s until its own age bound ends it at 170:00, not at 165" \
  "$([ "$hold_status" = 0 ] && [ "$(lines "$(git_calls)")" = "$(lines "$(seq -f '%.3f' 8700 30 9000)")" ] \
    && [ "$(lines "$(sleeps)")" = "$(lines "$(seq 8700 30 8970 | awk '{ printf "%.3f %.3f\n", $1, $1 + 30 }')")" ] \
    && [ "$(off "$job_end")" = 9000.000 ] && [ "$(grep -c '^This group stands behind the front' <<<"$hold_out")" = 1 ] \
    && grep -q '^::warning::This group still stands behind the front of the queue after 300 s, at its deadline' <<<"$hold_out" \
    && echo true || echo false)"
check "R28: the job concludes failure" "$(is "$job_conclusion" failure)"
r28_data
run_wait --worker --dir "$(mutant_copy "${no_deadline_export[@]}")" r28-nc JOB_TIMEOUT_MINUTES=359 STEP_TIMEOUT_MINUTES=170
check "R28 NC: without GH_READ_DEADLINE the wait sleeps to run age 180" \
  "$([ "$(fails_there "$(r28_held)")" = true ] && sleeps | awk -v t="$(off $((T0 - 1200 + 10800)))" '$2 >= t' | grep -q . && echo true || echo false)"
fi

pause_unchecked=(gh-read.sh '    _gh_read_pause_fits "$pause" || return "$GH_READ_DEADLINE_STATUS"' '    : || return "$GH_READ_DEADLINE_STATUS"')
r29_held() { [ "$(off "$wait_end")" = 55.000 ] && [ ! -s "$srv/sleeps" ] && grep -q "170-minute bound" "$mg/refused" && echo true || echo false; }
r29_data() {
  gh_row r29 "$T0"
  serve_run 'last(-10; 100000)' $((T0 - bound + 60))
  rules '[{route: "/jobs\\?.*[?&]page=1$", attempts: [1], latency: 55, answer: "502"}]'
}
if case_; then
echo "case S11, R29 (+NC): a page answers 502 at run age 169:55, and no retry pause runs past 170:00"
r29_data
run_wait r29
check "R29: the wait ends at 169:55 on the bound, sleeping no pause" "$(r29_held)"
r29_data
run_wait --dir "$(mutant_copy "${pause_unchecked[@]}")" r29-nc
check "R29 NC: without the check before the pause it sleeps to 170:05" \
  "$([ "$(fails_there "$(r29_held)")" = true ] && [ "$(off "$wait_end")" = 65.000 ] && echo true || echo false)"
fi

if case_; then
echo "case S11, R33: a jobs page still in flight at 170:00 is cut there"
gh_row r33 "$T0"
serve_run 'last(-10; 100000)' $((T0 - bound + 20))
rules '[{route: "/jobs\\?.*[?&]page=1$", attempts: [1], answer: "hold", until: null}]'
run_wait r33
check "R33: the request is cut at 170:00 (timeout 20 s from 169:40), and the wait ends on the bound" \
  "$([ "$(awk -F'\t' '$3 == "yes" { print $2 }' "$srv/timeouts")" = 20.000 ] && [ "$(off "$wait_end")" = 20.000 ] \
    && grep -q 'jobs page 1 of run 47066326538 was cut' "$mg/refused" && echo true || echo false)"
fi

whole_seconds_left=(gh-read.sh '  now=$(date +%s.%N) || return 1' '  now=$(date +%s).000000000 || return 1')
r33b_held() {
  [ "$(awk -F'\t' '$3 == "yes" { print $2 }' "$srv/timeouts")" = 0.200 ] && [ "$(off "$wait_end")" = 1.000 ] && echo true || echo false
}
r33b_data() {
  gh_row r33b "$T0.8"
  serve_run 'last(-10; 100000)' $((T0 - bound + 1))
  rules '[{route: "/jobs\\?.*[?&]page=1$", attempts: [1], answer: "hold", until: null}]'
}
if case_; then
echo "case S11, R33b (+NC): a page requested at run age 169:59.8 is given 0.2 s and cut at 170:00.0"
r33b_data
run_wait r33b
check "R33b: the stand-in timeout is given 0.200 s, and the request is cut at 170:00.000" "$(r33b_held)"
r33b_data
run_wait --dir "$(mutant_copy "${whole_seconds_left[@]}")" r33b-nc
check "R33b NC: a wait that computes the time left from date +%s gives it 1 s, and the cut falls at 170:00.8" \
  "$([ "$(fails_there "$(r33b_held)")" = true ] && [ "$(off "$wait_end")" = 1.800 ] && echo true || echo false)"
fi

bound_needs_alone=(ci-ok-merge-group.sh '  wait_end "$ended" "$bound"' '  wait_end "$ended" ""')
r44_held() {
  [ "$(off "$wait_end")" = 60.000 ] && grep -q 'the changes-outputs artifact 900001 of run 47066326538 was cut' "$mg/refused" 2> /dev/null \
    && grep -q "the run's 170-minute bound" "$mg/refused" && [ -s "$mg/needs" ] && echo true || echo false
}
r44_data() {
  gh_row r44 "$T0"
  serve_run 'last(-10; -5) | edit("typecheck / typecheck"; .conclusion = "skipped")' $((T0 - bound + 60))
  rules '[{route: "/artifacts\\?", latency: 45}, {route: "/zip$", answer: "hold", until: null}]'
}
if case_; then
echo "case S11, R44 (+NC): every job ended, and the outputs' download held open past 170:00 is cut there; the verdict fails and the hold runs"
r44_data
run_wait --dir "$chain" r44
check "R44: the download is cut at 170:00, and refused names the artifact and the bound" "$(r44_held)"
behind_front
job_after_wait r44
check "R44: the verdict step fails on refused, naming the artifact and the bound, before ci-ok.sh runs" \
  "$([ "$verdict_status" = 1 ] && grep -q '^::error::this verdict fails without judging the jobs.*the changes-outputs artifact 900001 of run 47066326538 was cut' <<<"$verdict_out" \
    && [ ! -s "$srv/ci-ok-calls" ] && echo true || echo false)"
check "R44: the hold runs, and ends at once on its age bound" "$(hold_on_bound 60.000)"
r44_data
run_job --dir "$(chain_copy "${bound_needs_alone[@]}")" r44-nc
check "R44 NC: a case 6 that writes needs alone lets ci-ok.sh pass the skipped typecheck, which the missing outputs selected, and the job concludes success" \
  "$([ "$(fails_there "$(r44_held)")" = true ] && [ "$(spied ci-ok 'length == 1')" = true ] && [ "$verdict_status" = 0 ] \
    && [ "$job_conclusion" = success ] && echo true || echo false)"
fi

# R44-real: the fake timeout kills whole groups and cannot expose a shell that leaves its gh behind.
# These runs use the same HTTP server with no simulated deadline registered, but the real clock,
# timeout and gh. Each copy adds only an observer right after mg_read's gh_read: on a 79 it records
# the real time, the state and sockets of the real download and the spy's log so far, with no
# grace period or cleanup before the reading. The gh first on PATH, the spy, records its own pid,
# starts the real gh as its child and records that pid; on a TERM it keeps that download, and its
# socket, open for half a second, then sends it the TERM and reaps it, logging each step by the
# real clock. So a helper that returns before its child is reaped returns while the download still
# holds its socket. The timeout first on PATH logs each timeout's arguments and status.
artifact_read_line='  gh_read "${counted[@]}" "$tmp/runs" "$@" > "$out" || status=$?'
artifact_observed=$artifact_read_line$'\n  if [ "$status" -eq "$GH_READ_DEADLINE_STATUS" ]; then bash "$ARTIFACT_OBSERVER" "$status" > "$ARTIFACT_OBSERVATIONS"; fi'
# A helper that waits once: the wait a trapped signal ends is its last, so it returns while its
# child still runs, as the helper's loop would if its completion test always broke out of it.
waits_once=(gh-read.sh '    if [ "$status" -le 128 ] || [ -n "${waited:-}" ]; then' '    if :; then')
# artifact_run <name> <copy>: the wait of <copy>, a copy with the observer, against a zip held
# open, with its bound 10 real seconds off. Its files are <copy>'s: out, the wait's output;
# timeouts, each timeout's arguments and then its status; pids, the real download's pid and
# arguments; spy, the spy's log; observed, the observation at gh_read's 79. Sets artifact_status.
artifact_run() {
  local copy=$2 now
  mkdir "$copy/bin" "$copy/temp" "$copy/runner"
  printf '#!/usr/bin/env bash\nexit 0\n' > "$copy/replace"
  {
    printf '#!/usr/bin/env bash\nreal=%q\nsleep=%q\n' "$(type -P gh)" "$real_sleep"
    cat <<'SH'
[[ $* == *"/actions/artifacts/"*"/zip"* ]] || exec "$real" "$@"
termed=''
trap 'termed=yes' TERM
printf 'spy %s\n' "$$" >> "$ARTIFACT_SPY"
"$real" "$@" &
download=$!
printf '%s %s\n' "$download" "$*" >> "$ARTIFACT_PIDS"
status=0
[ -n "$termed" ] || wait "$download" || status=$?
if [ -n "$termed" ]; then
  printf 'term %s\n' "${EPOCHREALTIME//[!0-9]/}" >> "$ARTIFACT_SPY"
  "$sleep" 0.5
  kill -s TERM "$download" 2> /dev/null
  status=0
  wait "$download" || status=$?
  printf 'reaped %s %s\n' "$status" "${EPOCHREALTIME//[!0-9]/}" >> "$ARTIFACT_SPY"
fi
exit "$status"
SH
  } > "$copy/bin/gh"
  {
    printf '#!/usr/bin/env bash\nreal=%q\n' "$(type -P timeout)"
    cat <<'SH'
printf '%s\n' "$*" >> "$ARTIFACT_TIMEOUTS"
status=0
"$real" "$@" || status=$?
printf 'status %s %s\n' "$status" "$*" >> "$ARTIFACT_TIMEOUTS"
exit "$status"
SH
  } > "$copy/bin/timeout"
  cat > "$copy/observe" <<'SH'
printf 'return %s\n' "$1"
printf 'at %s\n' "${EPOCHREALTIME//[!0-9]/}"
while read -r pid arguments; do
  state=gone sockets=0
  if read -r stat 2> /dev/null < "/proc/$pid/stat"; then
    stat=${stat##*) }
    state=${stat%% *}
    for fd in "/proc/$pid/fd/"*; do
      [ ! -S "$fd" ] || sockets=$((sockets + 1))
    done
  fi
  printf 'pid %s %s %s %s\n' "$pid" "$state" "$sockets" "$arguments"
done < "$ARTIFACT_PIDS"
while read -r line; do
  printf 'spy %s\n' "$line"
done < "$ARTIFACT_SPY"
SH
  chmod +x "$copy/bin/gh" "$copy/bin/timeout" "$copy/replace"
  : > "$copy/pids"
  : > "$copy/spy"
  : > "$copy/timeouts"
  now=$("$real_date" +%s)
  gh_row "$1" "$now"
  serve_run 'last(-10; -5)' $((now - bound + 10))
  rules '[{route: "/zip$", answer: "hold", until: null}]'
  artifact_status=0
  env -u JOB_TIMEOUT_MINUTES -u STEP_TIMEOUT_MINUTES -u GH_READ_DEADLINE -u GH_READ_NO_BUDGET_WAIT \
    -u GITHUB_TOKEN -u GH_READ_GH -u CI_OK_FAKE_SCOPE \
    PATH="$copy/bin:$PATH" GH_HOST=github.localhost GH_TOKEN=t GITHUB_API_URL=http://api.github.localhost \
    GH_CONFIG_DIR="$work/gh-config" GH_NO_UPDATE_NOTIFIER=1 GH_PROMPT_DISABLED=1 GH_RETRY_SECONDS=0 \
    HTTP_PROXY="http://127.0.0.1:$port" http_proxy="http://127.0.0.1:$port" NO_PROXY= no_proxy= \
    GITHUB_REPOSITORY=cybermonklabs/legion GITHUB_RUN_ID="$run_id" GITHUB_EVENT_PATH="$work/event.json" \
    CI_OK_WORKFLOW="$wf/ci.yaml" CI_OK_REPLACE_SCRIPT="$copy/replace" CI_OK_WAIT_AGE_SECONDS="$bound" \
    RUNNER_TEMP="$copy/runner" TMPDIR="$copy/temp" \
    ARTIFACT_PIDS="$copy/pids" ARTIFACT_SPY="$copy/spy" ARTIFACT_TIMEOUTS="$copy/timeouts" \
    ARTIFACT_OBSERVER="$copy/observe" ARTIFACT_OBSERVATIONS="$copy/observed" \
    timeout --kill-after=1 30 "$copy/ci-ok-merge-group.sh" wait > "$copy/out" 2>&1 || artifact_status=$?
}
# artifact_reaped <copy>: the observation at gh_read's 79 found exactly one real download pid, gone
# or a zombie with no socket.
artifact_reaped() {
  awk '$1 == "pid" { n++; if (($3 != "gone" && $3 != "Z") || $4 != 0) bad++ }
    END { print (n == 1 && !bad) ? "true" : "false" }' "$1/observed"
}
# artifact_closed: the held server observed the client close the zip request's connection, within
# 2 real seconds. Only the server's acknowledgement is awaited: the observation was taken at return.
artifact_closed() {
  local _
  for _ in $(seq 100); do
    if [ "$(answered '/zip$' | awk '$2 == "-" { n++ } END { print n+0 }')" = 1 ]; then
      echo true
      return 0
    fi
    "$real_sleep" 0.02
  done
  echo false
}
# pid_state <pid>: the state /proc gives that process, or `gone`.
pid_state() {
  local stat
  if read -r stat 2> /dev/null < "/proc/$1/stat"; then
    stat=${stat##*) }
    echo "${stat%% *}"
  else
    echo gone
  fi
}
# artifact_end <copy>: waits up to 5 real seconds for each pid the spy of <copy> recorded, its own
# and its download's, to end (gone, or a zombie its parent has not reaped yet), and sends KILL at 3
# to one still running whose command line holds the artifact's route; prints whether each ended.
artifact_end() {
  local pid n ended=true
  for pid in $(awk '$1 == "spy" { print $2 }' "$1/spy") $(awk '{ print $1 }' "$1/pids"); do
    for n in $(seq 250); do
      case $(pid_state "$pid") in gone | Z) break ;; esac
      if [ "$n" = 150 ] && grep -aqF /zip "/proc/$pid/cmdline" 2> /dev/null; then
        kill -KILL "$pid" 2> /dev/null || true
      fi
      "$real_sleep" 0.02
    done
    case $(pid_state "$pid") in gone | Z) ;; *) ended=false ;; esac
  done
  echo "$ended"
}
if case_; then
echo "case R44-real (+NC): the actual artifact caller's foreground deadline reaps the real gh and closes its held HTTP connection"
artifact_caller=$(mutant_copy ci-ok-merge-group.sh "$artifact_read_line" "$artifact_observed")
artifact_run r44-real "$artifact_caller"
check "R44-real: the actual changes_outputs download reaches gh_read's 79, not the outer guard" \
  "$([ "$artifact_status" = 0 ] && [ "$(head -n 1 "$artifact_caller/observed")" = 'return 79' ] \
    && [ "$(requests '/zip$' | wc -l)" = 1 ] && echo true || echo false)"
check "R44-real: the spy got the TERM, held its download half a second, then sent it the TERM and reaped it, all before gh_read returned; the artifact's timeout kept --foreground --kill-after=1 and ended on its TERM, 124" \
  "$([ "$(awk '$1 == "spy" && $2 == "term" { t = $3 } $1 == "spy" && $2 == "reaped" { r = $4 } $1 == "at" { a = $2 }
      END { print (t && r && r - t >= 450000 && a >= r) ? "true" : "false" }' "$artifact_caller/observed")" = true ] \
    && grep -q '^status 124 --foreground --kill-after=1 [0-9.]* bash -c ' "$artifact_caller/timeouts" && echo true || echo false)"
check "R44-real: exactly one real download pid was observed on return, gone or a socket-free zombie" \
  "$(artifact_reaped "$artifact_caller")"
check "R44-real: the held server observed the client close its connection" "$(artifact_closed)"
check "R44-real: the wait records the artifact deadline as a verdict refusal" \
  "$(contains "$(cat "$artifact_caller/runner/ci-ok-merge-group/refused" 2> /dev/null || true)" 'the changes-outputs artifact 900001 of run 47066326538 was cut')"
check "R44-real: the spy and its download have ended" "$(artifact_end "$artifact_caller")"
artifact_once=$(mutant_copy "${waits_once[@]}")
mutate "$artifact_once" ci-ok-merge-group.sh "$artifact_read_line" "$artifact_observed"
artifact_run r44-real-nc "$artifact_once"
artifact_once_ended=$(artifact_end "$artifact_once")
check "R44-real NC: a helper that returns after the first wait a trapped signal ends reaches gh_read's 79 while the held download still runs with its socket, and fails the observation above" \
  "$([ "$artifact_status" = 0 ] && [ "$(head -n 1 "$artifact_once/observed")" = 'return 79' ] \
    && [ "$(requests '/zip$' | wc -l)" = 1 ] && [ "$(fails_there "$(artifact_reaped "$artifact_once")")" = true ] \
    && [ "$(awk '$1 == "pid" { n++; if ($3 != "gone" && $3 != "Z" && $4 > 0) live++ } $1 == "spy" && $2 == "reaped" { r++ }
      END { print (n == 1 && live == 1 && !r) ? "true" : "false" }' "$artifact_once/observed")" = true ] && echo true || echo false)"
check "R44-real NC: its spy got the TERM and reaped the download half a second later, after gh_read had returned; the server then saw the connection close, and the spy and its download have ended" \
  "$([ "$artifact_once_ended" = true ] && [ "$(artifact_closed)" = true ] \
    && [ "$(awk -v a="$(awk '$1 == "at" { print $2 }' "$artifact_once/observed")" '$1 == "term" { t = $2 } $1 == "reaped" { r = $3 }
      END { print (t && r && r - t >= 450000 && r > a) ? "true" : "false" }' "$artifact_once/spy")" = true ] && echo true || echo false)"
clock_op drain || exit 1
fi

sleeps_past_bound=(ci-ok-merge-group.sh '  [ "$target" -le "$deadline_ms" ] || target=$deadline_ms' '  :')
r16c_held() {
  [ "$(sleeps | tail -n 1 | cut -d' ' -f2)" = 45.000 ] && [ "$(off "$wait_end")" = 45.000 ] \
    && [ "$(requests . | tail -n 1)" = 30.000 ] && echo true || echo false
}
r16c_data() {
  gh_row r16c "$T0"
  serve_run 'last(-10; 100000)' $((T0 - bound + 45))
}
if case_; then
echo "case S11, R16b, R16c (+NC), R28c: a poll at 169:45 shows the job running, the wait wakes at 170:00, the verdict fails, and the hold ends at once"
r16c_data
run_wait --dir "$chain" r16c
check "R16c: the wait sleeps to 170:00, not to the full read due at 170:15, and makes no request after the poll" "$(r16c_held)"
check "R16b: exit case 6 writes needs, the unfinished job keeping its live status, and refused naming the bound and the job" \
  "$([ "$wait_status" = 0 ] && needs_is '.["envoy-go"].result == "in_progress" and .changes.result == "success"' | grep -q true \
    && grep -q "170-minute bound.*still unfinished: envoy-go" "$mg/refused" && contains "$wait_out" "^::error::this verdict reached the run's 170-minute bound" | grep -q true \
    && echo true || echo false)"
behind_front
job_after_wait r16c
check "R16b: the verdict step fails naming the 170-minute bound, with zero calls of ci-ok.sh" \
  "$([ "$verdict_status" = 1 ] && grep -q "^::error::this verdict fails without judging the jobs, because the wait did not see this run through: the run's 170-minute bound.*still unfinished: envoy-go" <<<"$verdict_out" \
    && [ ! -s "$srv/ci-ok-calls" ] && echo true || echo false)"
check "R16b, R28c: the hold enters ci-ok-hold.sh at run age 170:00 with the run's creation the wait kept and the group behind the front, reads no creation of its own, makes its one git ls-remote, and exits 0 at once on its age bound with no sleep" \
  "$([ "$(hold_on_bound 45.000)" = true ] && [ "$(lines "$(requests "^GET /repos/[^/]+/[^/]+/actions/runs/[0-9]+$")")" = 0.000 ] \
    && grep -q '^This run was created at .*, so the hold ends at the latest at' <<<"$hold_out" && echo true || echo false)"
r16c_data
run_wait --dir "$(mutant_copy "${sleeps_past_bound[@]}")" r16c-nc
check "R16c NC: a wait that sleeps to its next grid time wakes at 170:15" \
  "$([ "$(fails_there "$(r16c_held)")" = true ] && [ "$(off "$wait_end")" = 60.000 ] && echo true || echo false)"
fi

poll_bound_full_only=(ci-ok-merge-group.sh '    [ "$deadline_ms" -ge "$end" ] || end=$deadline_ms' '    :')
r16d_held() {
  [ "$(awk -F'\t' '$3 == "yes" { print $2 }' "$srv/timeouts")" = 15.000 ] && [ "$(off "$wait_end")" = 45.000 ] \
    && [ "$(lines "$(polls queued) | $(polls in_progress)")" = "30.000 | " ] && [ "$(requests . | tail -n 1)" = 30.000 ] \
    && echo true || echo false
}
r16d_data() {
  gh_row r16d "$T0"
  serve_run 'last(-10; 100000)' $((T0 - bound + 45))
  rules '[{route: "check-runs\\?status=queued&", attempts: [1], answer: "hold", until: null}]'
}
if case_; then
echo "case S11, R16d (+NC): a poll at 169:45 held open is cut at 170:00, and no request follows"
r16d_data
run_wait r16d
check "R16d: the poll's first request is cut at 170:00, its second is not made, and the wait ends on the bound" "$(r16d_held)"
r16d_data
run_wait --dir "$(mutant_copy "${poll_bound_full_only[@]}")" r16d-nc
check "R16d NC: a poll bounded only by the next full read is cut at 170:15" \
  "$([ "$(fails_there "$(r16d_held)")" = true ] && [ "$(off "$wait_end")" = 60.000 ] && echo true || echo false)"
fi

# The rows of the run's own read: each attempt cut at 30 s, and no wait for a spent budget.
budget_wait_restored=(ci-ok-merge-group.sh 'unset JOB_TIMEOUT_MINUTES STEP_TIMEOUT_MINUTES; GH_READ_NO_BUDGET_WAIT=1 ' '')
no_budget_wait_unset=(ci-ok-merge-group.sh 'GH_READ_NO_BUDGET_WAIT=1 gh_read' 'gh_read')
no_attempt_timeout=(ci-ok-merge-group.sh '"$tmp/runs" timeout 30 gh api' '"$tmp/runs" gh api')
refusal_probe_kept=(gh-read.sh 'reset=$(_gh_read_reset ${code#unread } 2> /dev/null)' 'reset=$(GH_READ_NO_BUDGET_WAIT= _gh_read_reset ${code#unread } 2> /dev/null)')
run_read='^GET /repos/[^/]+/[^/]+/actions/runs/[0-9]+$'
run_refused() {
  grep -q '^actions/runs/47066326538, the read of this run' "$mg/refused" 2> /dev/null \
    && needs_is 'all(.[]; .result == "unread")' | grep -q true && echo true || echo false
}
r34_held() {
  [ "$(lines "$(requests "$run_read")")" = "0.000 10.000 30.000" ] && [ "$(requests rate_limit | wc -l)" = 0 ] \
    && [ "$(lines "$(sleeps)")" = "0.000 10.000 10.000 30.000" ] && [ "$(run_refused)" = true ] && echo true || echo false
}
r34_data() {
  gh_row r34 "$T0"
  serve_run 'last(-10; -5)' $((T0 - 3600))
  rules '[{route: "^GET /repos/[^/]+/[^/]+/actions/runs/[0-9]+$", answer: "spent", reset: ($t0 + 1200)}]'
}
if case_; then
echo "case S9, R34 (+NC): the run's read answers a spent budget with a reset 20 minutes ahead, and waits for none"
r34_data
run_wait --worker r34 JOB_TIMEOUT_MINUTES=359 STEP_TIMEOUT_MINUTES=170
check "R34: three attempts, each refused at once, gh_read's two pauses, no rate_limit read, and refused names the run's read" "$(r34_held)"
r34_data
run_wait --worker --dir "$(mutant_copy "${budget_wait_restored[@]}")" r34-nc JOB_TIMEOUT_MINUTES=359 STEP_TIMEOUT_MINUTES=170
check "R34 NC: a first read with budget waiting restored sleeps to the reset" \
  "$([ "$(fails_there "$(r34_held)")" = true ] && sleeps | awk '$2 >= 1200' | grep -q . && echo true || echo false)"
fi

r34b_held() {
  [ "$(lines "$(requests "$run_read")")" = "0.000 40.000 90.000" ] \
    && [ "$(lines "$(awk -F'\t' -v t0="$T0" '$3 == "yes" { printf "%.3f+%s\n", $1 - t0, $2 }' "$srv/timeouts")")" = "0.000+30 40.000+30 90.000+30" ] \
    && [ "$(run_refused)" = true ] && echo true || echo false
}
r34b_data() {
  gh_row r34b "$T0"
  serve_run 'last(-10; -5)'
  rules '[{route: "^GET /repos/[^/]+/[^/]+/actions/runs/[0-9]+$", answer: "hold", until: null}]'
}
if case_; then
echo "case S9, R34b (+NC): the run's read held open at every attempt: each cut at 30 s, then refused"
r34b_data
run_wait r34b
check "R34b: three requests, each cut 30 fake seconds after it starts, and refused names the run's read" "$(r34b_held)"
r34b_data
run_wait --limit 15 --dir "$(mutant_copy "${no_attempt_timeout[@]}")" r34b-nc
check "R34b NC: with no timeout on an attempt the wait hangs on the first: its own 15 s limit expires with one request held" \
  "$([ "$wait_status" = 124 ] && [ "$(requests "$run_read" | wc -l)" = 1 ] \
    && ! answered '/actions/runs/[0-9]+$' | grep -qv ' -$' && echo true || echo false)"
fi

r34c_held() {
  [ "$(lines "$(requests "$run_read")")" = "0.000 39.000 88.000" ] && [ "$(requests rate_limit | wc -l)" = 0 ] \
    && [ "$(answered '/actions/runs/[0-9]+$' | cut -d' ' -f1 | tr '\n' ' ')" = "29.000 68.000 117.000 " ] \
    && [ "$(run_refused)" = true ] && echo true || echo false
}
r34c_data() {
  gh_row "$1" "$T0"
  serve_run 'last(-10; -5)'
  rules '[{route: "^GET /repos/[^/]+/[^/]+/actions/runs/[0-9]+$", latency: 29, answer: "'"$2"'"},
    {route: "^GET /rate_limit", answer: "hold", until: null}]'
}
if case_; then
echo "case S9, R34c (+NC): a spent budget with no readable reset at an attempt's 29th second: no rate_limit read"
r34c_data r34c spent-no-reset
run_wait r34c
check "R34c: each attempt ends at its 29th second, the next starts after gh_read's pause, and no rate_limit request is made" "$(r34c_held)"
r34c_data r34c-nc spent-no-reset
run_wait --dir "$(mutant_copy "${no_budget_wait_unset[@]}")" r34c-nc
check "R34c NC: without GH_READ_NO_BUDGET_WAIT the probe holds the attempt to 59 s" \
  "$([ "$(fails_there "$(r34c_held)")" = true ] && [ "$(requests "$run_read" | sed -n 2p)" = 69.000 ] && echo true || echo false)"
fi

if case_; then
echo "case S9, R34d (+NC): the connection of an attempt closed with no headers at its 29th second: no rate_limit read"
r34c_data r34d close
run_wait r34d
check "R34d: each attempt ends at its 29th second, the next starts after gh_read's pause, and no rate_limit request is made" "$(r34c_held)"
r34c_data r34d-nc close
run_wait --dir "$(mutant_copy "${refusal_probe_kept[@]}")" r34d-nc
check "R34d NC: with the probe of _gh_read_refusal left in, the attempt lasts 59 s" \
  "$([ "$(fails_there "$(r34c_held)")" = true ] && [ "$(requests "$run_read" | sed -n 2p)" = 69.000 ] && echo true || echo false)"
fi

outputs_at_last_read=(ci-ok-merge-group.sh '  [ -n "$changes" ] || return 0'
  '  [ -n "$changes" ] && [ "$read_state" = ended ] || return 0')
r35f_held() {
  [ "$(lines "$(requests '/artifacts')")" = "30.000 30.000" ] && [ "$(requests '/zip$' | wc -l)" = 1 ] \
    && [ "$(lines "$(first_pages)")" = "0.000 30.000 60.000 120.000 180.000" ] && echo true || echo false
}
r35f_data() {
  gh_row r35f "$T0"
  serve_run 'map(if .name == "changes" then .created_at = at(-30) | .started_at = at(-25) | .completed_at = at(10)
    else .created_at = at(10) | if .conclusion == "skipped" then .started_at = at(10) | .completed_at = at(10)
      else .started_at = at(11) | .completed_at = at(20) end end)
    | runs("typecheck / typecheck"; 12; 170)'
  jq -n --argjson t0 "$T0" '[{id: 900001, name: "changes-outputs", created_at: ($t0 + 9 | todate)}]' > "$srv/artifacts-$run_id.json"
}
if case_; then
echo "case R35f (+NC): changes ends at 10; the poll at 30 finds typecheck, not listed yet, and the read it starts keeps the outputs"
r35f_data
run_wait r35f
check "R35f: the read the poll at 30 starts lists the artifacts and downloads the one by its id; no later read does" "$(r35f_held)"
check "R35f: and NEEDS carries those outputs" "$(needs_is '.changes.outputs.typecheck == "true" and .typecheck.result == "success"')"
r35f_data
run_wait --dir "$(mutant_copy "${outputs_at_last_read[@]}")" r35f-nc
check "R35f NC: a wait that reads the artifact at the last full read logs the download at 60 or later" \
  "$([ "$(fails_there "$(r35f_held)")" = true ] && [ "$(requests '/zip$')" = 180.000 ] && echo true || echo false)"
fi

if case_; then
echo "case S13, R39: a poll whose first route would answer at 70 is cut at 60, and the full read starts then"
gh_row r39 "$T0"
serve_run 'last(-10; 1)'
rules '[{route: "check-runs\\?status=queued&", attempts: [1], answer: "hold", until: ($t0 + 70)}]'
run_wait r39
check "R39: the queued request is cut at 60, the in_progress route is not asked, and no poll is retried" \
  "$([ "$(lines "$(polls queued) | $(polls in_progress)")" = "30.000 | " ] \
    && [ "$(awk -F'\t' -v t0="$T0" '$3 == "yes" { printf "%.3f %s %.3f\n", $1 - t0, $2, $4 - t0 }' "$srv/timeouts")" = "30.000 30.000 60.000" ] \
    && echo true || echo false)"
check "R39: the poll counts as a job still unfinished, the full read starts at 60, and a ::warning:: names the cut" \
  "$([ "$(lines "$(first_pages)")" = "0.000 60.000" ] && contains "$wait_out" '^::warning::the poll at t0+30.000 s: the queued poll was refused or cut' | grep -q true \
    && echo true || echo false)"
fi

top_level_head=(ci-ok-merge-group.sh 'HEAD_SHA=$(read_event .merge_group.head_sha)' 'HEAD_SHA=$(read_event .head_sha)')
event47406532943=$data/event-merge-group-47406532943.json
r49_held() {
  jq -e -n --slurpfile c "$srv/replace-calls" --slurpfile e "$event47406532943" '
    $c[0].env == ($c[0].env + ($e[0].merge_group | {BASE_SHA: .base_sha, BASE_REF: .base_ref, HEAD_SHA: .head_sha, HEAD_REF: .head_ref}))
    and $c[0].env.HEAD_SHA == "79db2b6d3e7d85379d067c633e805f5844d48734"' > /dev/null 2>&1 && echo true || echo false
}
# r49_hold_held: the hold step passed ci-ok-hold.sh the event's four fields, as parsed under
# .merge_group, the hold's age bound, the run's creation the wait kept, no run bound and no
# GH_READ_DEADLINE, and its git ls-remote read those two refs.
r49_hold_held() {
  [ "$hold_status" = 0 ] && [ "$(spied ci-ok-hold "length == 1 and (.[0].env | {BASE_SHA, BASE_REF, HEAD_SHA, HEAD_REF})
      == ($(jq -c '.merge_group | {BASE_SHA: .base_sha, BASE_REF: .base_ref, HEAD_SHA: .head_sha, HEAD_REF: .head_ref}' "$event47406532943"))
    and .[0].env.HEAD_SHA == \"79db2b6d3e7d85379d067c633e805f5844d48734\" and .[0].env.CI_OK_HOLD_AGE_SECONDS == \"10200\"
    and .[0].env.CI_OK_HOLD_CREATED_AT == $(jq .created_at "$srv/run-$run_id.json") and .[0].env.CI_OK_HOLD_RUN_SECONDS == null
    and .[0].env.GH_READ_DEADLINE == null")" = true ] \
    && [ "$(cut -f2 "$srv/git-calls")" = "ls-remote https://github.com/cybermonklabs/legion.git $(jq -r '.merge_group | "\(.base_ref) \(.head_ref)"' "$event47406532943")" ] \
    && echo true || echo false
}
# The run with lint failed, so the verdict fails and the hold runs, and the group at the front.
r49_data() {
  gh_row r49 "$T0"
  serve_run 'last(-10; -5) | edit("lint / lint"; .conclusion = "failure")'
  jq -r '.merge_group | "\(.base_sha) \(.head_sha)"' "$event47406532943" > "$srv/remote"
}
if case_; then
echo "case R49 (+NC): the event's four fields are read under .merge_group and reach the script and the hold"
r49_data
run_job r49 GITHUB_EVENT_PATH="$event47406532943" GITHUB_SHA=79db2b6d3e7d85379d067c633e805f5844d48734
check "R49: wait passes the exact BASE_SHA, BASE_REF, HEAD_SHA and HEAD_REF of the event to ci-ok-replace.sh" "$(r49_held)"
check "R49: the verdict fails on lint, and hold passes the exact four fields, CI_OK_HOLD_AGE_SECONDS=10200 and the run's creation the wait kept to ci-ok-hold.sh" \
  "$([ "$verdict_status" = 1 ] && [ "$(r49_hold_held)" = true ] && grep -q '^This group is the front of the queue after 0 s' <<<"$hold_out" \
    && echo true || echo false)"
r49_data
run_job --dir "$(chain_copy "${top_level_head[@]}")" r49-nc GITHUB_EVENT_PATH="$event47406532943" GITHUB_SHA=79db2b6d3e7d85379d067c633e805f5844d48734
check "R49 NC: parsing .head_sha at the top level leaves it empty and fails the row, in the wait and in the hold" \
  "$([ "$(fails_there "$(r49_held)")" = true ] && [ "$wait_status" != 0 ] && [ "$(fails_there "$(r49_hold_held)")" = true ] \
    && echo true || echo false)"
fi

# R49b: the creation the wait kept in its state directory is no REST API time but one GNU date reads,
# tomorrow. r49b_data <name>: the state directory of a wait that kept it, and the group at the front
# of the queue, so a hold that read the refs would end at once, its step passing.
r49b_data() {
  gh_row "$1" "$T0"
  rm -rf -- "$work/runs/$1"
  mkdir -p "$work/runs/$1/ci-ok-merge-group"
  printf 'tomorrow\n' > "$work/runs/$1/ci-ok-merge-group/created_at"
  jq -r '.merge_group | "\(.base_sha) \(.head_sha)"' "$event47406532943" > "$srv/remote"
}
# r49b_held: the hold step handed tomorrow to the real ci-ok-hold.sh as CI_OK_HOLD_CREATED_AT, with
# no run bound, and it failed naming it before any read: no git ls-remote and no request to GitHub.
r49b_held() {
  [ "$step_status" = 1 ] \
    && [ "$(spied ci-ok-hold 'length == 1 and .[0].env.CI_OK_HOLD_CREATED_AT == "tomorrow" and .[0].env.CI_OK_HOLD_RUN_SECONDS == null')" = true ] \
    && grep -qxF "::error::ci-ok-hold.sh's CI_OK_HOLD_CREATED_AT is not a time: tomorrow; the failing ci-ok goes up now" <<<"$step_out" \
    && [ ! -s "$srv/git-calls" ] && [ ! -s "$srv/log" ] && echo true || echo false
}
hold_reads_any_date=(ci-ok-hold.sh '{ ! [[ $created =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ ]] \' '{ false \')
if case_; then
echo "case R49b (+NC): the creation the wait kept is no REST API time, tomorrow: the hold step hands it to the real hold, which fails before any read"
r49b_data r49b
run_step r49b hold GITHUB_EVENT_PATH="$event47406532943"
check "R49b: ci-ok-hold.sh gets CI_OK_HOLD_CREATED_AT=tomorrow and no run bound, fails naming it, and makes no git ls-remote and no request to GitHub" \
  "$(r49b_held)"
r49b_data r49b-nc
run_step --dir "$(chain_copy "${hold_reads_any_date[@]}")" r49b-nc hold GITHUB_EVENT_PATH="$event47406532943"
check "R49b NC: a hold that takes any time GNU date reads counts from tomorrow, reads the refs, finds the group at the front and passes its step" \
  "$([ "$(fails_there "$(r49b_held)")" = true ] && [ "$step_status" = 0 ] && [ -s "$srv/git-calls" ] && echo true || echo false)"
fi

# --- The steps after the wait: the refusal, the verdict, the hold and the reconcile ---

if case_; then
echo "case: the refusal step, and the verdict step of a re-run attempt"
gh_row refuse "$T0"
rm -rf -- "$work/runs/refuse"
run_step refuse refuse GITHUB_RUN_ATTEMPT=2
check "refuse prints the ci-ok job's refusal of a re-run attempt, naming attempt 2, as an ::error::, and exits 1" \
  "$([ "$step_status" = 1 ] && [ "$step_out" = "::error::ci-ok is failure on attempt 2 of this merge-group run, whatever the jobs of it did: a merge group is tested once, the queue builds a new group rather than re-running one, and this attempt judges a tree the queue is no longer waiting on." ] \
    && echo true || echo false)"
run_step refuse verdict GITHUB_RUN_ATTEMPT=2
check "the verdict step of attempt 2 fails at once, reading nothing and running no ci-ok.sh" \
  "$([ "$step_status" = 1 ] && grep -q '^::error::this is attempt 2 of this merge-group run, not its first' <<<"$step_out" \
    && [ ! -s "$srv/log" ] && [ ! -s "$srv/ci-ok-calls" ] && echo true || echo false)"
fi

# The request of the reconcile step's list, and of runner-shutdown.sh's read of the check runs.
reconcile_list='check-runs\?check_name=ci-ok&'
shutdown_read='check-runs\?filter=all&'
# cuts: `<entry> <duration> <end>` of each command the stand-in timeout cut, offsets from T0.
cuts() { awk -F'\t' -v t0="$T0" '$3 == "yes" { printf "%.3f %s %.3f\n", $1 - t0, $2, $4 - t0 }' "$srv/timeouts"; }
# reconcile_refused: the reconcile step took ci-ok-reconcile.sh's path for a refused list, a
# warning and exit 0, and the job concluded success.
reconcile_refused() {
  [ "$reconcile_status" = 0 ] && grep -q "^::warning::GitHub refused this head's ci-ok check runs at every attempt gh-read.sh made" <<<"$reconcile_out" \
    && [ "$job_conclusion" = success ] && echo true || echo false
}

reconcile_fails_on_refusal=(ci-ok-reconcile.sh "is this attempt's verdict\"" "is this attempt's verdict\"; exit 1")
r26_held() { [ "$(requests "$reconcile_list" | wc -l)" = 3 ] && [ "$(reconcile_refused)" = true ] && echo true || echo false; }
r26_data() {
  gh_row r26 "$T0"
  serve_run 'last(-10; -5)'
  rules '[{route: "check-runs\\?check_name=ci-ok&", answer: "502"}]'
}
if case_; then
echo "case R26 (+NC): every judged job green, and the reconcile step's list refused at every attempt: a warning, and success"
r26_data
run_job r26
check "R26: ci-ok-reconcile.sh, unchanged, is refused three times, warns and exits 0, and the job concludes success" "$(r26_held)"
r26_data
run_job --dir "$(chain_copy "${reconcile_fails_on_refusal[@]}")" r26-nc
check "R26 NC: a reconcile wired to fail the step on that refusal turns the job red" \
  "$([ "$(fails_there "$(r26_held)")" = true ] && [ "$job_conclusion" = failure ] && echo true || echo false)"
fi

if case_; then
echo "case R30: a passing verdict, and the reconcile step's list refused at 169:50 with a spent budget whose reset falls at 175:00"
gh_row r30 "$T0"
serve_run 'last(-10; -5)' $((T0 - bound + 60))
rules '[{route: "check-runs\\?check_name=ci-ok&", latency: 50, answer: "spent", reset: ($t0 + 360)}]'
run_job r30
check "R30: given GH_READ_DEADLINE, the step waits for no reset past 170:00: one request, no sleep, gh-read.sh names the run's limit" \
  "$([ "$(lines "$(answered "$reconcile_list")")" = "50.000 403" ] && [ ! -s "$srv/sleeps" ] && [ "$(off "$job_end")" = 50.000 ] \
    && grep -q "^::error::the API budget is spent until .*, past this run's limit at" <<<"$reconcile_out" && echo true || echo false)"
check "R30: ci-ok-reconcile.sh warns and exits 0, and the job concludes success" "$(reconcile_refused)"
fi

if case_; then
echo "case R31: every judged job green, and the reconcile step's list answers in 7 fake seconds"
gh_row r31 "$T0"
serve_run 'last(-10; -5)'
rules '[{route: "check-runs\\?check_name=ci-ok&", latency: 7}]'
run_job r31
check "R31: the step prints one ::warning:: with its time, and the job concludes success" \
  "$([ "$job_conclusion" = success ] && [ "$(grep -c '^::warning::' <<<"$reconcile_out")" = 1 ] \
    && grep -q '^::warning::the reconcile step took 7.000 s, more than 5 s' <<<"$reconcile_out" && echo true || echo false)"
fi

if case_; then
echo "case R32: the reconcile step's list answers 502 once, then 200 after gh_read's 10-second pause"
gh_row r32 "$T0"
serve_run 'last(-10; -5)'
rules '[{route: "check-runs\\?check_name=ci-ok&", attempts: [1], answer: "502"}]'
run_job r32
check "R32: the step prints one ::warning:: with its time, and the job concludes success" \
  "$([ "$job_conclusion" = success ] && [ "$(lines "$(answered "$reconcile_list")")" = "0.000 502 10.000 200" ] \
    && [ "$(grep -c '^::warning::' <<<"$reconcile_out")" = 1 ] \
    && grep -q '^::warning::the reconcile step took 10.000 s, more than 5 s' <<<"$reconcile_out" && echo true || echo false)"
fi

# A gh_wait_reset that runs its command with no bound on the request.
request_unbounded=(gh-read.sh '    set -- timeout --foreground --kill-after=1 "$left" "$@"' '    :')
r36_held() {
  [ "$(lines "$(answered "$reconcile_list" | awk '$2 != "-"')")" = "48.000 502" ] && [ "$(cuts)" = "58.000 2.000 60.000" ] \
    && [ "$(off "$job_end")" = 60.000 ] && [ "$(reconcile_refused)" = true ] && echo true || echo false
}
r36_data() {
  gh_row r36 "$T0"
  serve_run 'last(-10; -5)' $((T0 - bound + 60))
  rules '[{route: "check-runs\\?check_name=ci-ok&", attempts: [1], latency: 48, answer: "502"},
    {route: "check-runs\\?check_name=ci-ok&", attempts: [2], latency: 4, answer: "slow"}]'
}
if case_; then
echo "case R36 (+NC): the reconcile step's list answers 502 at 169:48, and its retry, from 169:58, would take 4 s"
r36_data
run_job r36
check "R36: the retry is cut at 170:00 by gh-read.sh's bound, ci-ok-reconcile.sh warns and exits 0, and the job concludes success" "$(r36_held)"
r36_data
run_job --dir "$(chain_copy "${request_unbounded[@]}")" r36-nc
check "R36 NC: a gh_wait_reset with no bound on the request lets the retry end at 170:02" \
  "$([ "$(fails_there "$(r36_held)")" = true ] && grep -qx '62.000 200' <<<"$(answered "$reconcile_list")" && echo true || echo false)"
fi

reconcile_unbounded=(ci-ok-merge-group.sh '  "$script_dir/ci-ok-reconcile.sh" || status=$?' '  env -u GH_READ_DEADLINE "$script_dir/ci-ok-reconcile.sh" || status=$?')
# r36b_held <start>: the reconcile step started at <start> and made no request.
r36b_held() {
  [ "$(requests "$reconcile_list" | wc -l)" = 0 ] && [ "$(spied ci-ok-reconcile "length == 1 and (.[0].at - $T0) == $1")" = true ] \
    && [ "$(reconcile_refused)" = true ] && echo true || echo false
}
# last_read_at <s>: run 47066326538 at run age 169:00 at T0, every judged job ended (with the
# listing program given second, if any), and the wait's last read, the download of changes'
# outputs, answering at T0 + <s>. This puts a following step a second or two before the run's
# bound without making the subprocess race a fraction of real time.
last_read_at() {
  serve_run "last(-10; -5)${2:-}" $((T0 - bound + 60))
  rules "[{route: \"/zip$\", latency: $1}]"
}
# r36b_data <name> <seconds>: the wait's last read ends at 169:59, and ci-ok.sh judges in <seconds>.
r36b_data() {
  gh_row "$1" "$T0"
  last_read_at 59
  echo "$2" > "$srv/ci-ok-seconds"
}
if case_; then
echo "case R36b (+NC): the wait's last read ends at 169:59, and the reconcile step starts at 170:00, or at 170:01"
r36b_data r36b 1
run_job r36b
check "R36b: from 170:00, gh_read makes no request past GH_READ_DEADLINE, ci-ok-reconcile.sh warns and exits 0, and the job concludes success" \
  "$(r36b_held 60)"
r36b_data r36b-late 2
run_job r36b-late
check "R36b: from 170:01, the same" "$(r36b_held 61)"
r36b_data r36b-nc 1
run_job --dir "$(chain_copy "${reconcile_unbounded[@]}")" r36b-nc
check "R36b NC: a reconcile whose reads ignore GH_READ_DEADLINE makes the request" \
  "$([ "$(fails_there "$(r36b_held 60)")" = true ] && [ "$(requests "$reconcile_list" | wc -l)" = 1 ] && echo true || echo false)"
fi

# A wait for a spent budget refused at once, as one past every limit is.
budget_wait_refused=(gh-read.sh '        if [ $((wake + GH_WAIT_MARGIN)) -gt "$deadline" ]; then' '        if :; then')
r43_held() {
  [ "$(lines "$(answered "$reconcile_list")")" = "0.000 403 121.000 200" ] \
    && grep -q "^::warning::the API budget is spent until .*; waiting 121 s for it, within this .*'s limit" <<<"$reconcile_out" \
    && grep -q '^::warning::the reconcile step took 121.000 s, more than 5 s' <<<"$reconcile_out" \
    && [ "$reconcile_status" = 0 ] && [ "$job_conclusion" = success ] && echo true || echo false
}
r43_data() {
  gh_row r43 "$T0"
  serve_run 'last(-10; -5)' $((T0 - 6000))
  rules '[{route: "check-runs\\?check_name=ci-ok&", attempts: [1], answer: "spent", reset: ($t0 + 120)}]'
}
if case_; then
echo "case R43 (+NC): a passing verdict at run age 100:00, and the reconcile step's list refused with a spent budget whose reset falls 2 minutes ahead"
r43_data
run_job --worker r43
check "R43: one refused request, none before the reset, one after it that answers 200, gh_wait_reset's warning and the step's, and success" \
  "$(r43_held)"
r43_data
run_job --worker --dir "$(chain_copy "${budget_wait_refused[@]}")" r43-nc
check "R43 NC: a reconcile that warns and returns at once on a spent budget sends no request after the reset" \
  "$([ "$(fails_there "$(r43_held)")" = true ] && [ "$(lines "$(answered "$reconcile_list")")" = "0.000 403" ] \
    && [ "$(reconcile_refused)" = true ] && echo true || echo false)"
fi

r47_held() {
  ! grep -q ' 200$' <<<"$(answered "$shutdown_read")" && [ "$(cuts)" = "58.000 2.000 60.000" ] \
    && [ "$verdict_status" = 1 ] && grep -q '^::error::lint ended failure' <<<"$verdict_out" \
    && [ "$hold_status" = 0 ] && [ "$job_conclusion" = failure ] && echo true || echo false
}
r47_data() {
  gh_row r47 "$T0"
  serve_run 'last(-10; -5) | edit("lint / lint"; .conclusion = "failure")' $((T0 - bound + 60))
  rules '[{route: "/zip$", latency: 58}, {route: "check-runs\\?filter=all&", latency: 7, answer: "slow"}]'
  behind_front
}
if case_; then
echo "case R47 (+NC): lint failed, and the verdict step, entered at 169:58, reads the check runs for a runner shutdown, which would answer at 170:05"
r47_data
run_job r47
check "R47: the read is cut at 170:00 by gh-read.sh's bound, ci-ok.sh keeps the failure, the step fails, and the hold runs" "$(r47_held)"
r47_data
run_job --dir "$(chain_copy "${request_unbounded[@]}")" r47-nc
check "R47 NC: a gh_wait_reset with no bound on the request gets that answer at 170:05, past 170:00" \
  "$([ "$(fails_there "$(r47_held)")" = true ] && grep -qx '65.000 200' <<<"$(answered "$shutdown_read")" && echo true || echo false)"
fi

verdict_fails_past_bound=(ci-ok-merge-group.sh '  exec "$script_dir/ci-ok.sh"'
  '  [ -z "${GH_READ_DEADLINE:-}" ] || gh_read_left "$GH_READ_DEADLINE" > /dev/null || exit 1; exec "$script_dir/ci-ok.sh"')
r47b_held() {
  [ "$verdict_status" = 0 ] && [ "$(spied ci-ok "length == 1 and (.[0].at - $T0) == 61")" = true ] \
    && [ "$(requests . | awk '$1 > 0' | wc -l)" = 0 ] && [ "$job_conclusion" = success ] && echo true || echo false
}
# r47b_data <name> [<listing edit>]: every judged job ended (with the edit) when the wait's last
# read ends at 169:59; the verdict step starts 2 s after the wait ends.
r47b_data() {
  gh_row "$1" "$T0"
  last_read_at 59 "${2:-}"
  behind_front
}
if case_; then
echo "case R47b (+NC): every judged job green, the wait ends at 169:59, and the verdict step starts at 170:01"
r47b_data r47b
run_job --gap verdict=2 r47b
check "R47b: ci-ok.sh runs at 170:01, makes no request, and the job concludes success" "$(r47b_held)"
r47b_data r47b-nc
run_job --dir "$(chain_copy "${verdict_fails_past_bound[@]}")" --gap verdict=2 r47b-nc
check "R47b NC: a step that fails whenever the bound has passed turns this green group red" \
  "$([ "$(fails_there "$(r47b_held)")" = true ] && [ "$job_conclusion" = failure ] && echo true || echo false)"
r47b_data r47b-failed ' | edit("lint / lint"; .conclusion = "failure")'
run_job --gap verdict=2 r47b-failed
check "R47b: the same timing with lint failed: the runner-shutdown read makes no request, ci-ok.sh keeps the failure, and the hold runs" \
  "$([ "$verdict_status" = 1 ] && [ "$(requests "$shutdown_read" | wc -l)" = 0 ] && grep -q '^::error::lint ended failure' <<<"$verdict_out" \
    && [ "$hold_status" = 0 ] && [ "$job_conclusion" = failure ] && echo true || echo false)"
fi

verdict_under_timeout=(ci-ok-merge-group.sh '  exec "$script_dir/ci-ok.sh"' '  exec timeout "$(gh_read_left "$GH_READ_DEADLINE")" "$script_dir/ci-ok.sh"')
r47c_held() {
  [ "$verdict_status" = 0 ] && [ "$(awk -F'\t' -v t0="$T0" '/judging/ { printf "%.3f %.3f\n", $1 - t0, $2 - t0 }' "$srv/steps")" = "59.000 62.000" ] \
    && [ "$(requests . | awk '$1 > 0' | wc -l)" = 0 ] && [ "$job_conclusion" = success ] && echo true || echo false
}
r47c_data() {
  gh_row "$1" "$T0"
  last_read_at 59
  echo 3 > "$srv/ci-ok-seconds"
  behind_front
}
if case_; then
echo "case R47c (+NC): every judged job green, the verdict step starts at 169:59, and its own judging, 3 s, crosses 170:00"
r47c_data r47c
run_job r47c
check "R47c: ci-ok.sh judges from 169:59 to 170:02 with no request, and the job concludes success" "$(r47c_held)"
r47c_data r47c-nc
run_job --dir "$(chain_copy "${verdict_under_timeout[@]}")" r47c-nc
check "R47c NC: a step that wraps ci-ok.sh in timeout of the seconds left kills it and turns the group red" \
  "$([ "$(fails_there "$(r47c_held)")" = true ] && [ "$verdict_status" = 124 ] && [ "$job_conclusion" = failure ] && echo true || echo false)"
fi

probe_fixed_30=(gh-read.sh '    [ "$left" -ge 30000 ] || bound=$(gh_read_secs "$left")' '    :')
r48_held() { [ "$(cuts)" = "59.000 1.000 60.000" ] && [ "$(reconcile_refused)" = true ] && echo true || echo false; }
r48_data() {
  gh_row r48 "$T0"
  serve_run 'last(-10; -5)' $((T0 - bound + 60))
  rules '[{route: "check-runs\\?check_name=ci-ok&", latency: 59, answer: "spent-no-reset"}, {route: "^GET /rate_limit", answer: "hold", until: null}]'
}
if case_; then
echo "case R48 (+NC): a passing verdict, and the reconcile step's list refused at 169:59 with a spent budget and no readable reset, rate_limit held open"
r48_data
run_job r48
check "R48: the budget probe is cut at 170:00, ci-ok-reconcile.sh warns and exits 0, and the job concludes success" "$(r48_held)"
r48_data
run_job --dir "$(chain_copy "${probe_fixed_30[@]}")" r48-nc
check "R48 NC: a _gh_read_reset with its fixed timeout 30 probes until 170:29" \
  "$([ "$(fails_there "$(r48_held)")" = true ] && [ "$(cuts)" = "59.000 30 89.000" ] && echo true || echo false)"
fi

# zip_of <file name> <JSON>: a zip of one file holding the JSON, as changes-outputs.zip is built.
zip_of() {
  local z
  z=$(mktemp -d "$work/zip.XXXXXX")
  printf '%s\n' "$2" > "$z/$1"
  (cd "$z" && python3 -m zipfile -c "$srv/zip-900001.zip" "$1")
}
outputs_case() {
  gh_row "$1" "$T0"
  serve_run 'last(-10; -5)'
}
outputs_refused() {
  [ "$wait_status" = 0 ] && grep -q "^the changes-outputs artifact: $1" "$mg/refused" 2> /dev/null \
    && needs_is '.changes.result == "failure" and .changes.outputs == {} and .lint.result == "success"' | grep -q true \
    && contains "$wait_out" "^::error::$1" | grep -q true && echo true || echo false
}
if case_; then
echo "case S10, N3: changes succeeded and its outputs are missing or not as they must be: changes is a failure"
outputs_case n3-none
jq -n '[{id: 900001, name: "changes-outputs", created_at: "2026-12-03T08:29:00Z"}]' > "$srv/artifacts-$run_id.json"
run_wait n3-none
check "N3: no artifact created while changes ran (from 08:28:01 to 08:28:51): changes fails, refused and an ::error:: name it, no download" \
  "$([ "$(outputs_refused 'no changes-outputs artifact of run 47066326538 was created while its changes job ran')" = true ] \
    && [ "$(requests '/zip$' | wc -l)" = 0 ] && echo true || echo false)"
outputs_case n3-nofile
zip_of other.json '{}'
run_wait n3-nofile
check "N3: an artifact with no changes-outputs.json: changes fails and refused names it" \
  "$(outputs_refused 'the changes-outputs artifact 900001 of run 47066326538 holds no changes-outputs.json')"
outputs_case n3-invalid
zip_of changes-outputs.json '{"typecheck": true}'
run_wait n3-invalid
check "N3: a changes-outputs.json that is not a JSON object of strings: changes fails and refused names it" \
  "$(outputs_refused 'changes-outputs.json of the changes-outputs artifact 900001 of run 47066326538 is not a JSON object of strings')"
outputs_case n3-key
zip_of changes-outputs.json "$(jq -c 'del(.typecheck)' "$changes_outputs_47066")"
run_wait n3-key
check "N3: a changes-outputs.json missing an output SELECTED_BY reads: changes fails and refused names the output" \
  "$(outputs_refused 'changes-outputs.json of the changes-outputs artifact 900001 of run 47066326538 lacks the outputs typecheck,')"
fi

if case_; then
echo "case R18f: a transient artifact-download failure retries the whole attempt and keeps the outputs"
outputs_case r18f
rules '[{route: "/zip$", attempts: [1], answer: "502"}]'
run_wait r18f
check "R18f: the second download succeeds, and NEEDS has the real artifact's outputs with no refusal" \
  "$([ "$(requests '/zip$' | wc -l)" = 2 ] && [ "$(no_refused)" = true ] \
    && needs_is ".changes.result == \"success\" and .changes.outputs == $(jq -c . "$changes_outputs_47066")")"
run_step --dir "$chain" r18f verdict
check "R18f: the consumer verdict still passes a valid artifact downloaded before the deadline" \
  "$([ "$step_status" = 0 ] && [ "$(spied ci-ok 'length == 1')" = true ] && echo true || echo false)"
fi

if case_; then
echo "case R18d: an extraction failure retries preparation and download too, then the consumer can pass"
outputs_case r18d
mkdir "$work/unzip-retry"
{
  printf '#!/usr/bin/env bash\nreal=%q\nstate=%q\n' "$(type -P unzip)" "$work/unzip-retry"
  cat <<'SH'
if [ ! -e "$state/failed" ]; then
  touch "$state/failed"
  "$real" "$@" || exit $?
  # Even a failed extraction that left a valid file must not bypass the retry.
  echo stale > "$4/stale"
  exit 9
fi
[ ! -e "$4/stale" ] || exit 42
exec "$real" "$@"
SH
} > "$work/unzip-retry/unzip"
chmod +x "$work/unzip-retry/unzip"
run_wait r18d PATH="$work/unzip-retry:$fake:$PATH"
check "R18d: failed unzip caused a second download into a fresh directory, not a stale-file success" \
  "$([ -e "$work/unzip-retry/failed" ] && [ "$(requests '/zip$' | wc -l)" = 2 ] && [ "$(no_refused)" = true ] \
    && needs_is ".changes.result == \"success\" and .changes.outputs == $(jq -c . "$changes_outputs_47066")")"
run_step --dir "$chain" r18d verdict
check "R18d: the consumer verdict passes only after the whole retry succeeded" \
  "$([ "$step_status" = 0 ] && [ "$(spied ci-ok 'length == 1')" = true ] && echo true || echo false)"
fi

if case_; then
echo "case R18e: an invalid ZIP fails extraction on all three downloads and the consumer verdict fails"
outputs_case r18e
printf 'not a ZIP archive\n' > "$srv/zip-900001.zip"
run_wait r18e
check "R18e: three successful HTTP downloads with refused extraction leave changes unread, not passed" \
  "$([ "$wait_status" = 0 ] && [ "$(requests '/zip$' | wc -l)" = 3 ] \
    && [ "$(answered '/zip$' | awk '$2 == 200 { n++ } END { print n+0 }')" = 3 ] \
    && [ "$(<"$mg/refused")" = "the changes-outputs artifact 900001 of run 47066326538" ] \
    && needs_is '.changes.result == "unread" and .changes.outputs == {} and .lint.result == "success"')"
run_step --dir "$chain" r18e verdict
check "R18e: the consumer verdict fails on the artifact refusal before ci-ok.sh can report success" \
  "$([ "$step_status" = 1 ] && [ ! -s "$srv/ci-ok-calls" ] \
    && contains "$step_out" '^::error::this verdict fails without judging the jobs.*the changes-outputs artifact 900001 of run 47066326538')"
fi
if case_; then
echo "case S15c, N3: changes failed: no artifact read, and NEEDS carries its failure and no outputs"
gh_row n3-failed "$T0"
serve_run 'last(-10; -5) | edit("changes"; .conclusion = "failure")'
run_wait n3-failed
check "S15c: the wait ends on its first read with no artifact request, none of ci-filters either, and no refused" \
  "$([ "$(requests 'artifacts|ci-filters' | wc -l)" = 0 ] && [ "$(first_pages | wc -l)" = 1 ] && no_refused)"
check "S15c: NEEDS carries changes' failure and no outputs, which ci-ok.sh fails on, as it does in the ci-ok job" \
  "$(needs_is '.changes == {outputs: {}, result: "failure"}')"
fi

artifacts_every_page=(ci-ok-merge-group.sh "mg_pages --for changes --stop 'length > 0' \"the changes-outputs" 'mg_pages --for changes "the changes-outputs')
n3d_held() {
  [ "$wait_status" = 0 ] && [ "$(no_refused)" = true ] && [ "$(requests 'artifacts\?.*[?&]page=2' | wc -l)" = 0 ] \
    && [ "$(needs_is ".changes.outputs == $(jq -c . "$changes_outputs_47066")")" = true ] && echo true || echo false
}
n3d_data() {
  gh_row n3d "$T0"
  serve_run 'last(-10; -5)'
  echo 1 > "$srv/artifacts-page-size"
  jq -n '[{id: 900001, name: "changes-outputs", created_at: "2026-12-03T08:28:45Z"},
    {id: 900003, name: "changes-outputs", created_at: "2026-12-03T08:29:30Z"}]' > "$srv/artifacts-$run_id.json"
  rules '[{route: "artifacts\\?.*[?&]page=2", answer: "502"}]'
}
if case_; then
echo "case N3d (+NC): the artifact in changes' interval is on page 1, whose Link names a page 2 the stand-in would refuse"
n3d_data
run_wait n3d
check "N3d: the wait takes the page-1 artifact, requests no page 2, and NEEDS carries its outputs" "$(n3d_held)"
n3d_data
run_wait --dir "$(mutant_copy "${artifacts_every_page[@]}")" n3d-nc
check "N3d NC: a wait that reads every page of the list, not stopping at the one that holds the artifact, meets the refused page 2 and fails the verdict" \
  "$([ "$(fails_there "$(n3d_held)")" = true ] && [ -s "$mg/refused" ] && echo true || echo false)"
fi

# --- The adapter's call, and the tail of a read in progress (run 47066326538) ---

# script_calls: `<entry> <end>` of each call of the stand-in script, offsets from T0.
script_calls() { jq -r -s --argjson t0 "$T0" '.[] | "\(.entry - $t0) \(.end - $t0)"' "$srv/replace-calls" | awk '{ printf "%.3f %.3f\n", $1, $2 }'; }
# class_lines: the class lines the stand-in printed on stderr, read off the jobs files it was given,
# call by call, as the canned stand-in prints them.
class_lines() {
  local n
  for n in $(seq "$(wc -l < "$srv/replace-calls")"); do
    jq -r '.[] | select(.status == "completed") | "ci-ok-replace: \(.name): \(.conclusion)"' "$srv/replace-jobs-$n.json"
  done
}
# served_whole: each jobs file the script was given is the listing the stand-in served at that
# call's entry, every job object whole.
served_whole() {
  local n entry
  for n in $(seq "$(wc -l < "$srv/replace-calls")"); do
    entry=$(jq -s ".[$((n - 1))].entry" "$srv/replace-calls")
    as_of "$srv/jobs-$run_id.json" "$entry" "$work/served-$n.json"
    jq -e -n --slurpfile have "$srv/replace-jobs-$n.json" --slurpfile want "$work/served-$n.json" '$have[0] == $want[0]' > /dev/null \
      || { echo false; return; }
  done
  echo true
}
r15_held() {
  [ "$(wc -l < "$srv/replace-calls")" = "$(first_pages | wc -l)" ] && [ "$(served_whole)" = true ] \
    && [ "$(jq -s 'all(.[]; .env.GH_TOKEN == "t")' "$srv/replace-calls")" = true ] && echo true || echo false
}
r15_data() {
  gh_row "$1" "$T0"
  serve_run 'last(-10; 50)'
}
objects_cut=(ci-ok-merge-group.sh "'.jobs[]' \"\$tmp/jobs.ndjson\""
  "'.jobs[] | {id, name, status, conclusion}' \"\$tmp/jobs.ndjson\"")
if case_; then
echo "case R15 (+NC): one call of the script a whole full read, over each job object as the stand-in served it, with the step's GH_TOKEN"
r15_data r15
run_wait r15
check "R15: full reads at 0 and 60, one call at the end of each, each jobs file the listing served then, whole (run_id and each step's times), and GH_TOKEN the step's" \
  "$([ "$(lines "$(first_pages)")" = "0.000 60.000" ] && [ "$(r15_held)" = true ] \
    && jq -e '.[0] | has("run_id") and (.steps | length) > 0 and (.steps[0] | has("started_at") and has("completed_at"))' "$srv/replace-jobs-1.json" > /dev/null \
    && echo true || echo false)"
check "R15: the script's class lines reach the log as it printed them, none dropped or added" \
  "$(is "$(grep '^ci-ok-replace: ' <<<"$wait_out")" "$(class_lines)")"
r15_data r15-nc
run_wait --dir "$(mutant_copy "${objects_cut[@]}")" r15-nc
check "R15 NC: a full read that cuts the job objects hands the script objects the stand-in did not serve" "$(fails_there "$(r15_held)")"
gh_row r15-refused "$T0"
serve_run 'last(-10; 50)'
rules '[{route: "/jobs\\?.*[?&]page=2$", answer: "502"}]'
run_job r15-refused
check "R15: a page of the first read refused at every attempt: no call of the script, and the verdict fails naming that page (exit case 4)" \
  "$([ ! -s "$srv/replace-calls" ] && [ "$(<"$mg/refused")" = "jobs page 2 of run 47066326538" ] && [ "$verdict_status" = 1 ] \
    && grep -q '^::error::this verdict fails without judging the jobs, because the wait did not see this run through: jobs page 2 of run 47066326538$' <<<"$verdict_out" \
    && [ "$hold_status" = 0 ] && echo true || echo false)"
fi

if case_; then
echo "case R18c: the script exits non-zero, as for a read of its own refused at every attempt: the verdict fails naming its call"
gh_row r18c "$T0"
serve_run 'last(-10; -5)'
echo 3 > "$srv/replace-exit"
run_job r18c
check "R18c: the wait ends on the first read, and the verdict fails naming the call, with no call of ci-ok.sh, and the hold runs" \
  "$([ "$(<"$mg/refused")" = "the call of ci-ok-replace.sh verdict, which exited 3" ] && [ "$verdict_status" = 1 ] \
    && grep -q '^::error::this verdict fails without judging the jobs, because the wait did not see this run through: the call of ci-ok-replace.sh verdict, which exited 3$' <<<"$verdict_out" \
    && [ ! -s "$srv/ci-ok-calls" ] && [ "$hold_status" = 0 ] && [ "$job_conclusion" = failure ] && echo true || echo false)"
fi

# R11f's runs: envoy-go / envoy-go, the last judged job, first in the listing, so page 1 lists it.
envoy_first='(map(select(.name == "envoy-go / envoy-go")) + map(select(.name != "envoy-go / envoy-go")))'
# r11f_held <wait end>: no sleep at all, the poll that fell due during the first read at its end,
# the last full read at once after it, and the whole time the reads, the latencies and the calls.
r11f_held() {
  [ ! -s "$srv/sleeps" ] && [ "$(off "$wait_end")" = "$1" ] && [ "$(whole_time "$T0")" = true ] && echo true || echo false
}
skips_call_after_due_poll=(ci-ok-merge-group.sh '  replace_states "$state/jobs.json" "$tmp/lines" "$tmp/records.json"'
  '  if [ "$read_n" = 1 ] && [ "$(gh_read_now_ms)" -ge $((t0_ms + poll_ms)) ]; then : > "$tmp/lines"; echo "[]" > "$tmp/records.json"; else replace_states "$state/jobs.json" "$tmp/lines" "$tmp/records.json"; fi')
r11f_data() {
  gh_row "$1" "$T0"
  serve_run "$envoy_first | pad(37) | last(-10; 2)"
  rules '[{route: "/jobs\\?.*[?&]page=1$", attempts: [1], latency: 1}, {route: "/jobs\\?.*[?&]page=[234]$", attempts: [1, 2, 3], latency: 13}]'
  echo 1 > "$srv/replace-seconds"
}
if case_; then
echo "case R11f (+NC): a full read in progress when the last judged job ends, the call that closes it, the poll due during it, and the last read"
r11f_data r11f
run_wait r11f
check "R11f: page 1 at 1 lists envoy-go running, the job ends at 2, the listing ends at 40, and the script's call over it runs from 40 to 41" \
  "$(jq -e '.[] | select(.name == "envoy-go / envoy-go") | .status == "in_progress"' "$srv/replace-jobs-1.json" > /dev/null \
    && [ "$(script_calls | head -n 1)" = "40.000 41.000" ] && echo true || echo false)"
check "R11f: the poll due at 30 runs at 41 with no sleep and finds none, the last full read starts at 41, and its call ends at 42" \
  "$([ "$(lines "$(polls queued) | $(first_pages)")" = "41.000 | 0.000 41.000" ] && [ "$(script_calls | tail -n 1)" = "41.000 42.000" ] \
    && echo true || echo false)"
check "R11f: no sleep after the job's end, and the tail is the read in progress, its call, the poll, the last read and its call, with no unexplained time" \
  "$(r11f_held 42.000)"
r11f_data r11f-nc1
run_wait --dir "$(mutant_copy "${skips_call_after_due_poll[@]}")" r11f-nc1
check "R11f NC: a wait that skips the script's call over a listing after which a poll fell due makes no call at 40" \
  "$([ "$(script_calls | grep -c '^40\.000 ')" = 0 ] && echo true || echo false)"
r11f_data r11f-nc2
run_wait --dir "$(mutant_copy "${poll_finds_none_sleeps[@]}")" r11f-nc2
check "R11f NC: a wait that sleeps to the next 60-second grid time after the deferred poll records a sleep after the job's end" \
  "$(fails_there "$(r11f_held 42.000)")"
fi
if case_; then
echo "case R11f: a call of the script in progress when the last judged job ends"
gh_row r11f-call "$T0"
serve_run 'last(-10; 2)'
printf '40\n1\n' > "$srv/replace-seconds"
run_wait r11f-call
check "R11f: the call runs from 0 to 40 across the job's end at 2, the poll due at 30 runs at 40, the last read at once, its call to 41, and no sleep" \
  "$([ "$(lines "$(script_calls)")" = "0.000 40.000 40.000 41.000" ] && [ "$(lines "$(polls queued) | $(first_pages)")" = "40.000 | 0.000 40.000" ] \
    && [ "$(r11f_held 41.000)" = true ] && echo true || echo false)"
fi

# --- The job's steps as the repository's ci.yaml starts them: R40, the queue's table, R50 ---
# The steps of the repository's own ci.yaml's ci-ok-merge-group job, in their order, the two
# aliases resolved as the YAML loader resolves them (yq reads them so), and `starts <step or job>
# <context>`, which prints {"runs": <bool>, "env": {...}}: whether GitHub's runner starts that step
# (or a job of ci.yaml), its `if:` read with ci_router_outputs.Evaluator over the context it starts
# in, with GitHub's implicit success() in front of a condition that names no status function and
# success() alone where it has no `if:`, and, where it starts, its env as the runner evaluates it
# there. The context is a merge group's: the run's attempt and commit, the job's status, which a
# failed step makes failure, its check run, and each step's outcome, conclusion and outputs (null
# and empty for a step not started yet). cancelled() is false: the runner starts no step of a run it
# stopped, so a row of a force-cancel asks no `if:` at all.
real_ci=$repo/.github/workflows/ci.yaml
mg_steps=$(yq -o=json -I0 '.jobs["ci-ok-merge-group"].steps' "$real_ci")
read -r -d '' starts_py <<'PY' || true
import json
import re
import sys

from ci_router_outputs import Evaluator, expression_of, interpolate, text_of, truthy

holder, state = json.loads(sys.argv[1]), json.loads(sys.argv[2])
failed = state["failed"]
STATUS = re.compile(r"\b(?:success|failure|cancelled|always)\s*\(", re.I)
known = {"github.event_name": "merge_group", "github.run_attempt": state["attempt"], "github.sha": state["sha"],
         "github.token": "t", "github.event.pull_request.head.sha": None,
         "job.status": "failure" if failed else "success", "job.check_run_id": state["check_run_id"]}
for step_id, step in state["steps"].items():
    known[f"steps.{step_id}.outcome"] = step.get("outcome")
    known[f"steps.{step_id}.conclusion"] = step.get("conclusion")
runner = Evaluator({"steps": {i: {"outputs": s.get("outputs") or {}} for i, s in state["steps"].items()}}, known=known,
                   status={"success": not failed, "failure": failed, "cancelled": False, "always": True})

condition = holder.get("if", "success()")
if isinstance(condition, bool):
    runs = condition
else:
    text = str(condition).strip()
    inner = expression_of(text)
    expression = text if inner is None else inner
    if not STATUS.search(expression):
        expression = f"success() && ({expression})"
    runs = truthy(runner.evaluate(expression))
env = {str(k): text_of(interpolate(v, runner)) for k, v in (holder.get("env") or {}).items()} if runs else {}
print(json.dumps({"runs": runs, "env": env}))
PY
starts() { PYTHONPATH=$script_dir python3 -c "$starts_py" "$1" "$2"; }
# step_context <outcomes> <attempt> <failed>: the context `starts` reads, each step id of the job
# with what <outcomes> (a JSON object by step id) holds of it.
step_context() {
  jq -n -c --argjson steps "$mg_steps" --argjson o "$1" --arg a "$2" --argjson f "$3" --arg sha "$head" --arg c "$own_check_run" \
    '{steps: ([$steps[] | .id // empty | {(.): ($o[.] // {})}] | add), attempt: $a, failed: $f, sha: $sha, check_run_id: $c}'
}

# job_by_ifs [--attempt <n>] [--upload <s>:<outcome>] [--limit <subcommand>=<s>]... [--wait-env
# <VAR=value>]... [--cancel-in <subcommand>] <name> [<VAR=value>...]: <name>'s ci-ok-merge-group
# job as GitHub's runner runs it on a merge group's attempt <n> (1 by default), in a fresh
# RUNNER_TEMP: each step of the repository's ci.yaml in its order, started where `starts` says.
# The checkout is done; a step whose run: is `.github/scripts/ci-ok-merge-group.sh <subcommand>`
# runs that subcommand through run_step from $chain, with its env as `starts` evaluated it (but its
# limit names, which run_step's steps run without, and GH_TOKEN, the stand-in GitHub's), the row's
# <VAR=value>s, for the wait its --wait-env too, and under a simulated limit of --limit's seconds
# where one is given, a step cut there being one the runner killed at its timeout-minutes, a failure; the
# upload of merge-group-work is made as job_after_wait makes it, <s> fake seconds (8 by default)
# ending <outcome> (success by default; continue-on-error, so its failure is a success of the job).
# A step whose conclusion is failure makes the job's status failure for every step after it.
# --cancel-in names the step during which the run is force-cancelled, as cancel-started-act.sh
# stops it through /force-cancel: that step runs under a simulated limit of 3 s and is cancelled, and no
# step after it starts, whatever its `if:` says. Sets steps_seen, what became of each step (refuse,
# wait, upload, verdict, hold and reconcile: success, failure, skipped, cancelled or unstarted)
# and then the job's conclusion, on one line; mg, the state directory; and refuse_out, wait_out,
# verdict_out, hold_out and reconcile_out.
job_by_ifs() {
  local attempt=1 upload=8:success cancel='' cancelled='' failed=false outcomes='{}' conclusion name rt index count
  local step plan run_line label st outputs id
  local -a wait_env=() env_args=() opts=()
  local -A limit=() seen=()
  while :; do
    case $1 in
      --attempt) attempt=$2; shift 2 ;;
      --upload) upload=$2; shift 2 ;;
      --limit) limit[${2%%=*}]=${2#*=}; shift 2 ;;
      --wait-env) wait_env+=("$2"); shift 2 ;;
      --cancel-in) cancel=$2; shift 2 ;;
      *) break ;;
    esac
  done
  name=$1
  shift
  rt=$work/runs/$name
  rm -rf -- "$rt"
  mkdir -p "$rt"
  mg=$rt/ci-ok-merge-group
  refuse_out='' wait_out='' verdict_out='' hold_out='' reconcile_out=''
  count=$(jq length <<<"$mg_steps")
  for ((index = 0; index < count; index++)); do
    step=$(jq -c ".[$index]" <<<"$mg_steps")
    run_line=$(jq -r '.run // ""' <<<"$step")
    case $run_line in
      ".github/scripts/ci-ok-merge-group.sh "*) label=${run_line##* } ;;
      *) label=checkout; [[ $(jq -r '.uses // ""' <<<"$step") != actions/upload-artifact@* ]] || label=upload ;;
    esac
    if [ -n "$cancelled" ]; then
      seen[$label]=unstarted
      continue
    fi
    plan=$(starts "$step" "$(step_context "$outcomes" "$attempt" "$failed")")
    st=skipped outputs='{}'
    if [ "$(jq -r .runs <<<"$plan")" = true ]; then
      case $label in
        checkout) st=success ;;
        upload)
          step_gap "${upload%%:*}" "the upload of merge-group-work"
          st=${upload#*:}
          ;;
        *)
          mapfile -t env_args < <(jq -r '.env | to_entries[]
            | select(.key | IN("STEP_TIMEOUT_MINUTES", "JOB_TIMEOUT_MINUTES", "GH_TOKEN") | not) | "\(.key)=\(.value)"' <<<"$plan")
          [ "$label" != wait ] || env_args+=("${wait_env[@]}")
          opts=()
          [ -z "${limit[$label]:-}" ] || opts=(--limit "${limit[$label]}")
          [ "$label" != "$cancel" ] || opts=(--limit 3)
          run_step "${opts[@]}" "$name" "$label" "GITHUB_RUN_ATTEMPT=$attempt" "${env_args[@]}" "$@"
          st=$([ "$step_status" = 0 ] && echo success || echo failure)
          case $label in
            refuse) refuse_out=$step_out ;;
            wait) wait_out=$step_out ;;
            verdict) verdict_out=$step_out ;;
            hold) hold_out=$step_out ;;
            reconcile) reconcile_out=$step_out ;;
          esac
          if [ "$label" = "$cancel" ]; then
            st=cancelled cancelled=yes
          elif [ "$label" = wait ]; then
            outputs=$({ cat "$rt/github-output" 2> /dev/null || true; } \
              | jq -R -s -c '[split("\n")[] | select(test("^[A-Za-z_][A-Za-z0-9_]*=")) | capture("^(?<k>[^=]+)=(?<v>.*)$") | {(.k): .v}] | add // {}')
          fi
          ;;
      esac
    fi
    conclusion=$st
    [ "$st" != failure ] || [ "$(jq -r '."continue-on-error" // false' <<<"$step")" != true ] || conclusion=success
    [ "$conclusion" != failure ] || failed=true
    id=$(jq -r '.id // empty' <<<"$step")
    [ -z "$id" ] || outcomes=$(jq -c --arg id "$id" --arg o "$st" --arg c "$conclusion" --argjson out "$outputs" \
      '.[$id] = {outcome: $o, conclusion: $c, outputs: $out}' <<<"$outcomes")
    seen[$label]=$st
  done
  conclusion=success
  [ "$failed" = false ] || conclusion=failure
  [ -z "$cancelled" ] || conclusion=cancelled
  steps_seen="${seen[refuse]} ${seen[wait]} ${seen[upload]} ${seen[verdict]} ${seen[hold]} ${seen[reconcile]} $conclusion"
}
# front_of_queue: the remote the hold's git ls-remote reads holds the group of the event, its base
# group_base and its head the run's head, at the front of the queue, so a hold that runs ends at
# its first read.
front_of_queue() { printf '%s %s\n' "$group_base" "$head" > "$srv/remote"; }

if case_; then
echo "case R40: a re-run attempt of a merge group: a selective re-run selects no verdict, and attempt 2's steps start as ci.yaml's if:s say"
# GitHub re-runs a job with every job that needs it, through needs: alone. A re-run of changes
# selects ci-ok, which needs it, and ci-ok's if: skips it on a merge group, so its check run
# carries its name expression's text and no new ci-ok; ci-ok-merge-group needs no job, so no
# re-run of another job selects it, and attempt 1's verdict stands. A re-run of every job, of the
# failed jobs where the verdict failed, or of ci-ok-merge-group itself starts its steps on attempt
# 2: the refusal fails with the ci-ok job's refusal text, the wait and the upload are skipped
# (success() is false after it), the verdict step fails at once with no request, the hold is
# skipped, and the reconcile step runs ci-ok-reconcile.sh with no deadline in the state,
# CONCLUSION=failure and no timeout around it.
jobs_json=$(yq -o=json -I0 '.jobs' "$real_ci")
selected=$(jq -c '(map_values((.needs // []) | if type == "string" then [.] else . end)) as $needs
  | def closure($s): ([$needs | to_entries[] | select(any(.value[]; . as $n | $s | index($n))) | .key] + $s | unique) as $t
      | if $t == $s then $s else closure($t) end;
    closure(["changes"])' <<<"$jobs_json")
check "R40: ci-ok-merge-group needs no job, and a re-run of changes selects ci-ok and not ci-ok-merge-group" \
  "$(is "$(jq -c '.["ci-ok-merge-group"].needs' <<<"$jobs_json") $(jq -c '[index("ci-ok") != null, index("ci-ok-merge-group") != null]' <<<"$selected")" \
    'null [true,false]')"
check "R40: on that attempt ci-ok's if: skips it, and its name is an expression, so its check run is named by the expression's text, never ci-ok" \
  "$(is "$(starts "$(jq -c '.["ci-ok"]' <<<"$jobs_json")" "$(step_context '{}' 2 false)" | jq -r .runs) $(jq -r '.["ci-ok"].name | test("^\\$\\{\\{")' <<<"$jobs_json")" \
    'false true')"
gh_row r40 "$T0"
serve_run 'last(-10; -5)'
job_by_ifs --attempt 2 r40
check "R40: the refusal fails, the wait and the upload are skipped, the verdict fails, the hold is skipped, the reconcile runs, and the job fails" \
  "$(is "$steps_seen" 'failure skipped skipped failure skipped success failure')"
check "R40: the refusal prints the ci-ok job's refusal text, naming attempt 2" \
  "$(is "$refuse_out" "::error::ci-ok is failure on attempt 2 of this merge-group run, whatever the jobs of it did: a merge group is tested once, the queue builds a new group rather than re-running one, and this attempt judges a tree the queue is no longer waiting on.")"
check "R40: the verdict step fails at once, reading nothing and running no ci-ok.sh" \
  "$(grep -q '^::error::this is attempt 2 of this merge-group run, not its first' <<<"$verdict_out" && [ ! -s "$srv/ci-ok-calls" ] \
    && [ -z "$(awk -F'\t' '$3 !~ /check-runs/' "$srv/log")" ] && echo true || echo false)"
check "R40: the reconcile step runs ci-ok-reconcile.sh once, with CONCLUSION=failure, no GH_READ_DEADLINE and no timeout around it" \
  "$([ "$(spied ci-ok-reconcile 'length == 1 and .[0].env.CONCLUSION == "failure" and .[0].env.GH_READ_DEADLINE == null')" = true ] \
    && [ ! -s "$srv/timeouts" ] && [ ! -e "$mg/deadline" ] && echo true || echo false)"
fi

# queue_row <row> <steps_seen wanted> <the row's own facts, true or false>: one row of the plan's
# table "How each end of the wait reaches the queue": each step's fate and the job's conclusion as
# the repository's ci.yaml starts the steps, and what the row says beside them.
queue_row() {
  check "the queue's table, $1: $2" "$([ "$steps_seen" = "$2" ] && [ "$3" = true ] && echo true || echo false)"
  [ "$steps_seen" = "$2" ] || echo "      the steps went: $steps_seen"
}
if case_; then
echo "case: the queue's table, the rows on run 47066326538: each end of the wait, and the steps ci.yaml's if:s start after it"
# Each row runs the job with job_by_ifs, so the steps the repository's ci.yaml's if:s start after
# each end of the wait are the steps that run, each the subcommand its run: names, which decides
# the rest inside the step. A step's fate reads refuse, wait, upload, verdict, hold, reconcile, then
# the job's conclusion. The rows of a replacement and of the verdict step killed are on run
# 47251097814, below.
gh_row qt-green "$T0"
serve_run 'last(-10; -5)'
job_by_ifs qt-green
queue_row "every judged job succeeded or was skipped, no replacement" 'skipped success skipped success skipped success success' \
  "$([ -s "$mg/needs" ] && [ ! -e "$mg/upload_dir" ] && [ ! -e "$mg/refused" ] && echo true || echo false)"
gh_row qt-failed "$T0"
serve_run 'last(-10; -5) | edit("lint / lint"; .conclusion = "failure")'
front_of_queue
job_by_ifs qt-failed
queue_row "a judged job failed, attempt 1, no replacement: the hold, and failure once the group is the front" \
  'skipped success skipped failure success skipped failure' \
  "$([ "$(needs_is '.lint.result == "failure"')" = true ] && grep -q '^This group is the front of the queue after 0 s' <<<"$hold_out" && echo true || echo false)"
gh_row qt-refused "$T0"
serve_run 'last(-10; -5)'
rules '[{route: "^GET /repos/[^/]+/[^/]+/actions/runs/[0-9]+$", answer: "502"}]'
front_of_queue
job_by_ifs qt-refused
queue_row "an authoritative read refused at every attempt: needs unread, and failure" 'skipped success skipped failure success skipped failure' \
  "$([ "$(needs_is 'all(.[]; .result == "unread")')" = true ] && [ -s "$mg/refused" ] && echo true || echo false)"
r16c_data
behind_front
job_by_ifs qt-bound
queue_row "the run's 170-minute bound reached in the wait: no call of ci-ok.sh, and the hold ends at once on its age bound" \
  'skipped success skipped failure success skipped failure' \
  "$(grep -q "170-minute bound" "$mg/refused" && [ ! -s "$srv/ci-ok-calls" ] \
    && grep -q '^::warning::This group still stands behind the front of the queue after 0 s, at its deadline' <<<"$hold_out" && echo true || echo false)"
gh_row qt-crash "$T0"
serve_run 'last(-10; -5)'
front_of_queue
job_by_ifs --wait-env CI_OK_WORKFLOW="$work/no-such-dir/ci.yaml" qt-crash
queue_row "the wait crashes before it writes its state: ci-ok.sh fails on an empty NEEDS, and the hold runs" \
  'skipped failure skipped failure success skipped failure' \
  "$([ ! -e "$mg/needs" ] && [ ! -e "$mg/refused" ] && [ "$(spied ci-ok 'length == 1 and .[0].env.NEEDS == ""')" = true ] \
    && echo true || echo false)"
r26_data
job_by_ifs qt-reconcile-refused
queue_row "every judged job succeeded and the reconcile step's read refused at every attempt: a warning, and success" \
  'skipped success skipped success skipped success success' \
  "$(grep -q "^::warning::GitHub refused this head's ci-ok check runs at every attempt gh-read.sh made" <<<"$reconcile_out" && echo true || echo false)"
gh_row qt-attempt-2 "$T0"
serve_run 'last(-10; -5)'
job_by_ifs --attempt 2 qt-attempt-2
queue_row "attempt 2: the refusal, the verdict at once, the reconcile with no deadline, and failure" \
  'failure skipped skipped failure skipped success failure' \
  "$([ "$(spied ci-ok-reconcile 'length == 1 and .[0].env.CONCLUSION == "failure" and .[0].env.GH_READ_DEADLINE == null')" = true ] \
    && echo true || echo false)"
gh_row qt-force-cancel "$T0"
serve_run 'last(-10; -5)'
rules '[{route: "^GET /repos/[^/]+/[^/]+/actions/runs/[0-9]+$", answer: "hold", until: null}]'
job_by_ifs --cancel-in wait qt-force-cancel
queue_row "the group removed, the run force-cancelled during the wait: the wait cut there, no step after it starts, and cancelled" \
  'skipped cancelled unstarted unstarted unstarted unstarted cancelled' \
  "$([ "$step_status" = 124 ] && [ ! -s "$srv/ci-ok-calls" ] && [ ! -s "$srv/ci-ok-hold-calls" ] && [ ! -s "$srv/ci-ok-reconcile-calls" ] \
    && echo true || echo false)"
fi

# R50: main-bypass-check.yaml's step, the reader of a merge group's ci-ok on main's push, read from
# that workflow with yq and run as its `shell: bash` runs it, from the repository's root, with the
# real gh against the stand-in GitHub at 08:52:00Z, after every job of run 47066326538 ended. gh run
# list finds the merge-group run of the head, success, through ci.yaml's workflow; the commit's
# check runs, which the stand-in filters by check_name as GitHub does, hold that run's ci-ok,
# success (on a merge group the check run of ci-ok-merge-group), beside the skipped twin's, named by
# ci-ok's name expression's text, as GitHub names a job it skips.
bypass_text=$(yq -r '.jobs["bypass-check"].steps[] | select(.name == "Start ci.yaml when this push'"'"'s head was never tested") | .run' \
  "$repo/.github/workflows/main-bypass-check.yaml")
r50_data() {
  gh_row "$1" "$(date -u -d 2026-12-03T08:52:00Z +%s)"
  serve_run
  jq --arg branch "gh-readonly-queue/main/pr-6838-ab9c434a19de6d9bbae0a01fe60678d23fe9adab" \
    '[. + {name: "CI", path: ".github/workflows/ci.yaml", workflow_id: 397779729, head_branch: $branch, status: "completed", conclusion: "success"}]' \
    "$data/run-$run_id.json" > "$srv/workflow-runs.json"
  jq -n --arg name "$(yq -r '.jobs["ci-ok"].name' "$real_ci")" --arg head "$head" '[{id: 144126999999, name: $name, head_sha: $head,
    status: "completed", conclusion: "skipped", check_suite: {id: 127289822707}, app: {id: 15368, slug: "github-actions"}}]' \
    > "$srv/check-runs-extra.json"
}
# r50_run <name> <the step's run: text>: that text run as the step's shell runs it, in the env the
# step gives it; sets r50_status and r50_out (its stdout and stderr, the reasoning among them).
r50_run() {
  local rt=$work/runs/$1
  rm -rf -- "$rt"
  mkdir -p "$rt"
  set +e
  (cd "$repo" && env -u JOB_TIMEOUT_MINUTES -u STEP_TIMEOUT_MINUTES -u GH_READ_DEADLINE -u GITHUB_TOKEN \
    PATH="$fake:$PATH" GH_HOST=github.localhost GH_TOKEN=t GH_CONFIG_DIR="$work/gh-config" GH_NO_UPDATE_NOTIFIER=1 \
    GH_PROMPT_DISABLED=1 HTTP_PROXY="http://127.0.0.1:$port" http_proxy="http://127.0.0.1:$port" NO_PROXY= no_proxy= \
    GITHUB_REPOSITORY=cybermonklabs/legion GITHUB_REF_NAME=main RUNNER_TEMP="$rt" GITHUB_STEP_SUMMARY="$rt/summary" \
    HEAD_SHA="$head" HEAD_MESSAGE="Merge pull request 6838 through the queue" BASE_SHA="$group_base" \
    "$work/step" - bash --noprofile --norc -eo pipefail -c "$2") > "$rt/out" 2>&1
  r50_status=$?
  set -e
  if [ -s "$clock_error" ]; then
    cat "$clock_error" >&2
    exit 1
  fi
  clock_op drain || exit 1
  r50_out=$(<"$rt/out")
}
# r50_held: the step read the check runs by check_name=ci-ok, found the head the head of one passing
# merge-group run and its one ci-ok passing, decided the push needs no run, and started none.
r50_held() {
  [ "$r50_status" = 0 ] && grep -qF "commit $head (Merge pull request 6838 through the queue): it is the head of 1 ci.yaml merge-group run(s) (CI success) and its 1 ci-ok check run(s) concluded success: tested" <<<"$r50_out" \
    && grep -qF "this push's head was tested on the merge queue: no run is started" <<<"$r50_out" \
    && [ -z "$(awk -F'\t' '$2 != "GET"' "$srv/log")" ] && echo true || echo false
}
if case_; then
echo "case R50 (+NC): main-bypass-check.yaml's step reads the merge group's ci-ok by name, beside its skipped twin"
r50_data r50
r50_run r50 "$bypass_text"
check "R50: gh run list reads ci.yaml's workflow and its merge-group runs at the head, and gh api the check runs named ci-ok, every one" \
  "$([ "$(requests "^GET /repos/cybermonklabs/legion/actions/workflows/ci.yaml\$" | wc -l)" = 1 ] \
    && [ "$(requests "^GET /repos/cybermonklabs/legion/actions/workflows/397779729/runs\\?.*event=merge_group.*head_sha=$head" | wc -l)" = 1 ] \
    && [ "$(requests "^GET /repos/cybermonklabs/legion/commits/$head/check-runs\\?check_name=ci-ok&filter=all&per_page=100\$" | wc -l)" = 1 ] \
    && echo true || echo false)"
check "R50: CI_OK holds the one passing ci-ok, and the step decides the push needs no run" "$(r50_held)"
r50_data r50-nc
r50_run r50-nc "${bypass_text/check_name=ci-ok&/"check_name=wrong&"}"
check "R50 NC: the same text with check_name=wrong gets an empty list and does not decide that the push needs no run" \
  "$([ "$(fails_there "$(r50_held)")" = true ] && grep -qF "it carries no ci-ok check run: not tested" <<<"$r50_out" && echo true || echo false)"
fi

# --- The replacement path: rows on merge-group run 47251097814 ---
# The rows below read run 47251097814, whose test / test (job 144773559520) was cancelled from
# outside its run (step 74 cancelled at 02:55:53Z, the job listed completed at 02:56:01Z), through
# jobs-47251097814-recovery.json (the fixture README), with the workflow files of its head. The
# stand-in ci-ok-replace.sh runs the stand-in GitHub's `replace` over the row's replace-plan.json:
# each replacement run it dispatches is made from a template, a JSON array of job objects of the
# captured shapes whose times are seconds after the dispatch, so a dispatch made later makes a run
# that ends later. T0 is 02:55:57Z, the full read that sees test / test running with step 74
# cancelled, and the run's own event has its head and the group's branch.
run_id=47251097814
head=$(jq -r .head_sha "$data/run-$run_id.json")
wf=$data/workflows-$head
created=$(jq -r '.created_at | fromdate' "$data/run-$run_id.json")
T0=$(date -u -d 2026-12-04T02:55:57Z +%s)
own_check_run=$(jq -r '.[] | select(.name == "ci-ok") | .id' "$data/jobs-$run_id-recovery.json")
jq -n --arg head "$head" --arg base "$group_base" '{action: "checks_requested", merge_group: {base_sha: $base,
  base_ref: "refs/heads/main", head_sha: $head, head_ref: "refs/heads/gh-readonly-queue/main/pr-6921-\($base)"}}' > "$work/event.json"
group_branch=gh-readonly-queue/main/pr-6921-$group_base
# The run's changes-outputs.json: an output of SELECTED_BY is "true" where every job it selects ran
# in the recovery listing (none ended skipped), else "false", so a NEEDS of a recovered run passes
# ci-ok.sh; in a zip, as changes-outputs.zip is built, served as artifact 900011, created at
# 02:38:00Z, while changes ran (02:37:13Z to 02:38:06Z).
# The declared set is read here again, for every part: I2, which wrote it, runs in one part alone.
mkdir -p "$work/outputs-47251"
"$script_dir/ci-ok-merge-group.sh" judged "$wf" > "$work/outputs-47251/declared.json"
"$script_dir/ci-ok-merge-group.sh" ended "$work/outputs-47251/declared.json" "$data/jobs-$run_id-recovery.json" > "$work/outputs-47251/ended.json"
"$script_dir/ci-ok-merge-group.sh" needs "$work/outputs-47251/ended.json" > "$work/outputs-47251/needs.json"
"$script_dir/ci-ok-classes.sh" "$wf/ci.yaml" --outputs | sed -n 's/^selected_by=//p' \
  | jq --slurpfile n "$work/outputs-47251/needs.json" 'to_entries | group_by(.value)
    | map({key: .[0].value, value: (if all(.[]; $n[0][.key].result != "skipped") then "true" else "false" end)}) | from_entries' \
  > "$work/outputs-47251/changes-outputs.json"
(cd "$work/outputs-47251" && python3 -m zipfile -c "$work/outputs-47251/changes-outputs.zip" changes-outputs.json)

# The jq of a row's listing of run 47251097814, beside listing_lib: upto(s), every job, and each of
# its steps, that would be created, start or end after T0 + s does so at T0 + s, so the run's other
# jobs end by then; cancel(name; s), that job cancelled from outside at T0 + s (its run ends there);
# bare_shard(s), dispatch-browser / shard as GitHub lists a matrix job cancelled before its legs were
# made, run 47376410725's dispatch-browser-pr / shard (job 145204519983), the same job of the same
# file under the other caller, in place of the six legs, cancelled at T0 + s; test_ok, test / test
# ended success, for a row whose work is another one.
read -r -d '' recovery_lib <<'JQ' || true
def clamp($c): if . != null and . > $c then $c else . end;
def upto($s): at($s) as $c
  | map(.created_at |= clamp($c) | .started_at |= clamp($c) | .completed_at |= clamp($c)
        | .steps |= map(.started_at |= clamp($c) | .completed_at |= clamp($c)));
def cancel($n; $s): at($s) as $c | edit($n; .conclusion = "cancelled" | .completed_at = $c | .started_at |= clamp($c)
  | .steps |= map(.started_at |= clamp($c) | .completed_at |= clamp($c)));
def bare_shard($s): (.[0] | {run_id, run_url, head_sha, head_branch}) as $run
  | map(select(.name | test("^dispatch-browser / shard \\(") | not))
  + [$bare[0][] | select(.id == 145204519983) | . + $run | .id = 144781099999 | .name = "dispatch-browser / shard"
     | .created_at = at($s) | .started_at = at($s) | .completed_at = at($s)];
def test_ok: edit("test / test"; .conclusion = "success" | .steps |= map(if .conclusion == "cancelled" then .conclusion = "success" else . end));
JQ
# The jq of a replacement's template: job(id; name; created; started; completed), the job of that
# name in the source listing with that id, its times and its steps' as seconds after the dispatch;
# ended(c), the job ended with conclusion c, a step its run cancelled ended so too; work(id; prefix;
# created; started; completed), each job whose name starts with the prefix, so, ended success.
read -r -d '' template_lib <<'JQ' || true
def job($id; $n; $c; $s; $e): first(.[] | select(.name == $n)) | .id = $id
  | .created_at = $c | .started_at = $s | .completed_at = $e | .steps |= map(.started_at = $s | .completed_at = $e);
def ended($c): .status = "completed" | .conclusion = $c | .steps |= map(if .conclusion == "cancelled" then .conclusion = $c else . end);
def work($id; $p; $c; $s; $e): [.[] | select(.name | startswith($p))] | to_entries
  | map(.key as $k | .value | .id = $id + $k | .created_at = $c | .started_at = $s | .completed_at = $e
        | .steps |= map(.started_at = $s | .completed_at = $e) | ended("success"));
JQ

# serve_recovery [<listing program>] [<created>]: run 47251097814 on the stand-in GitHub: its object,
# created at <created> (by default its own creation), the recovery listing through the program, and
# its changes-outputs artifact (above).
serve_recovery() {
  jq --argjson c "${2:-$created}" '.created_at = ($c | todate)' "$data/run-$run_id.json" > "$srv/run-$run_id.json"
  jq --argjson t0 "$T0" --slurpfile bare "$data/jobs-47376410725.json" "$listing_lib $recovery_lib ${1:-.}" \
    "$data/jobs-$run_id-recovery.json" > "$srv/jobs-$run_id.json"
  echo '[{"id": 900011, "name": "changes-outputs", "created_at": "2026-12-04T02:38:00Z"}]' > "$srv/artifacts-$run_id.json"
  cp "$work/outputs-47251/changes-outputs.zip" "$srv/zip-900011.zip"
}
# template <file> <source listing> <jq program> [<jq option>...]: a replacement's template, written
# to the stand-in GitHub's state, the program run over the source listing with template_lib.
template() {
  local file=$1 source=$2 program=$3
  shift 3
  jq "$@" "$template_lib $program" "$source" > "$srv/$file"
}
# plan <jq program>: the row's replace-plan.json, each dispatched run made from the first run of
# wfruns-dispatch-completed.json and each of its artifacts from the one of artifacts-47251097814.json;
# the program run with $t0 (T0).
plan() {
  jq -n --argjson t0 "$T0" --arg shape "$data/wfruns-dispatch-completed.json" --arg artifact "$data/artifacts-47251097814.json" \
    "{run_shape: \$shape, artifact_shape: \$artifact} + ($1)" > "$srv/replace-plan.json"
}
# dispatches: `<offset> <work> <attempt> <run id> <id|pending>` of each dispatch the stand-in made.
dispatches() { awk -F'\t' -v t0="$T0" '{ printf "%.3f %s %s %s %s\n", $1 - t0, $2, $3, $4, $5 }' "$srv/replace-dispatches"; }
# call_lines <n>: the lines call <n> of the script printed, one a line.
call_lines() { jq -r -s ".[$(($1 - 1))].lines // [] | .[]" "$srv/replace-calls"; }
# job_lines <job name> <first call> [<last call>]: those calls' answers for exactly that job name,
# without the job-name field, one a line.
job_lines() {
  jq -r -s --arg job "$1" --argjson first "$2" --argjson last "${3:-$2}" \
    '.[$first - 1:$last][].lines[] | split("\t") | select(.[0] == $job) | .[1:] | join("\t")' "$srv/replace-calls"
}
# call_env <n> <var>: that variable of call <n>'s env.
call_env() { jq -r -s ".[$(($1 - 1))].env.$2 // \"\"" "$srv/replace-calls"; }
# call_at <offset>: the number of the call that started at that offset.
call_at() { script_calls | awk -v t="$1" '$1 == t { print NR; exit }'; }
# calls_in <from> <to>: the number of calls of the script that started at or after <from> and before
# <to> (offsets).
calls_in() { script_calls | awk -v a="$1" -v b="$2" '$1 >= a - 0.0005 && $1 < b - 0.0005' | wc -l; }
# replaced_read <run id>: the start of the full read whose call of the stand-in script first printed
# `replaced` naming that run, by the lines replace-calls logs of each call; nothing where none did.
replaced_read() {
  local entry
  entry=$(jq -r -s --arg id "$1" --argjson t0 "$T0" \
    'first(.[] | select(any(.lines[]; split("\t") | .[1] == "replaced" and .[3] == $id))) | .entry - $t0' "$srv/replace-calls")
  [ -z "$entry" ] || first_pages | awk -v e="$entry" '$1 <= e + 0.0005' | tail -n 1
}
# replaced_without_sleep <run id> <offset>: the stand-in first answered replaced on the full read
# starting at that exact offset, and no sleep follows that start.
replaced_without_sleep() {
  [ "$(replaced_read "$1")" = "$2" ] && [ "$(no_sleep_from "$2")" = true ] && echo true || echo false
}
# read_offset <offset from T0>: that time relative to the wait's grid, whose base is independently
# the whole second of the first jobs-page request. Floor negative fixture offsets, too, and read
# every request so the producer never meets a closed pipe.
read_offset() {
  first_pages | awk -v at="$1" '
    NR == 1 { base = int($1); if ($1 < base) base-- }
    END { if (NR) printf "%.3f\n", at - base }'
}
# call_saw_completed <n> <run id>: call <n> of the stand-in script read that run's attempts/1 as
# completed, by the reads replace-calls logs of it: a read inside the script, which starts no bound.
call_saw_completed() {
  jq -e -s --argjson n "$1" --arg id "$2" \
    '.[$n - 1].reads | any(.[]; (.route | test("actions/runs/\($id)/attempts/1$")) and .run_status == "completed")' \
    "$srv/replace-calls" > /dev/null 2>&1 && echo true || echo false
}
# run_log <run id> [<text>]: the line the wait logged at its end for that replacement run, from
# <text> (by default the wait's output).
run_log() { grep -o "replacement run $1 (work .*" <<<"${2:-$wait_out}" | tail -n 1; }
# bound_logged <run id> <n>: the wait's line for that run names, first, full read <n>, starting where
# replaced_read says (converted to the wait's grid by read_offset), as its end for
# the 30-second bound.
bound_logged() {
  local at
  at=$(replaced_read "$1")
  [ -n "$at" ] && grep -qF "): its end for the 30-second bound is full read $2 (t0+$(read_offset "$at") s), the first on which ci-ok-replace.sh answered that its work is replaced (" <<<"$(run_log "$1")" \
    && echo true || echo false
}
# logged_at <run id> [end|raw|shown]: the offset from t0, without its unit, of a time the wait's line
# for that run gives: its end for the 30-second bound (end, the default), or, for the log readers of
# the NCs of R35j, the completion GitHub gives the run (raw) or the start of the wait's own full read
# that first showed it completed (shown), both of which the line gives as starting no bound.
logged_at() {
  local pattern
  case ${2:-end} in
    end) pattern='its end for the 30-second bound is full read [0-9]+ \(t0\+([0-9.]+) s\)' ;;
    raw) pattern='GitHub gives its completion as [^ ]+ \(t0\+([0-9.]+) s\)' ;;
    shown) pattern="first shown completed by the wait's own read on full read [0-9]+ \\(t0\\+([0-9.]+) s\\)" ;;
  esac
  run_log "$1" | sed -nE "s/.*$pattern.*/\\1/p"
}
# logged_end_held <run id> [end|raw|shown]: the time logged_at reads off the wait's line is the start
# of the full read on which the stand-in first answered replaced (replaced_read, from t0): what a
# reader of the log, such as the production check, takes as the run's end.
logged_end_held() {
  local at got
  at=$(replaced_read "$1")
  got=$(logged_at "$1" "${2:-end}")
  [ -n "$at" ] && [ -n "$got" ] && [ "$got" = "$(read_offset "$at")" ] \
    && echo true || echo false
}

# rep_test <file> <test / test's end> [<its conclusion>] [<first id>]: the template of a replacement
# of the work test: its changes, 0 to 5, and its test / test, 5 to <end>, of the recovery listing's
# own shapes (test / test with the step its cancel ended ended as the job does).
rep_test() {
  template "$1" "$data/jobs-$run_id-recovery.json" \
    '[job($id; "changes"; 0; 1; 5), (job($id + 1; "test / test"; 5; 6; $e) | ended($c))]' \
    --argjson id "${4:-47500000002}" --argjson e "$2" --arg c "${3:-success}"
}
# rep_work <file> <first id> <prefix> <end> [<jq edit>]: the template of a replacement of a work of
# a caller: its changes, 0 to 5, and each job of the recovery listing whose name starts with
# <prefix>, 5 to <end>, ended success, then the edit.
rep_work() {
  template "$1" "$data/jobs-$run_id-recovery.json" "([job(\$id; \"changes\"; 0; 1; 5)] + work(\$id + 1; \$p; 5; 6; \$e)) | ${5:-.}" \
    --argjson id "$2" --arg p "$3" --argjson e "$4"
}
# marked <producer> <jq selection>: each job of the row's listing the selection picks failed on the
# marker of a cancel from outside upstream, naming <producer>: its check run's annotations, in the
# shape GitHub gives a failure annotation.
marked() {
  local id
  for id in $(jq -r ".[] | select($2) | .id" "$srv/jobs-$run_id.json"); do
    jq -n --arg p "$1" --arg id "$id" '[{path: ".github", blob_href: "https://github.com/cybermonklabs/legion/blob/\($id)/.github",
      start_line: 1, start_column: null, end_line: 1, end_column: null, annotation_level: "failure",
      title: "", message: "cancelled from outside, upstream: \($p)", raw_details: ""}]' > "$srv/annotations-$id.json"
  done
}
# stand_in_copy <old> <new>: a copy of the stand-in GitHub's script with one exact substring
# replaced, for a row that mutates the stand-in of the replacement script; prints its path, which
# the row writes to replace-stand-in.
stand_in_copy() {
  local dir content
  dir=$(mktemp -d "$work/stand-in.XXXXXX")
  content=$(<"$script_dir/ci-ok-merge-group-stand-in.py")
  if [ "$(grep -F -c -- "$1" <<<"$content")" != 1 ]; then
    echo "stand_in_copy: expected 1 match for the mutation target" >&2
    return 1
  fi
  printf '%s\n' "${content/"$1"/"$2"}" > "$dir/stand-in.py"
  printf '%s\n' "$dir/stand-in.py"
}
# requests_by <User-Agent ERE> <ERE>: requests() of the requests whose User-Agent matches.
requests_by() { AGENT_RE=$1 ROUTE_RE=$2 awk -F'\t' -v t0="$T0" '$5 ~ ENVIRON["AGENT_RE"] && ($2 " " $3) ~ ENVIRON["ROUTE_RE"] { printf "%.3f\n", $1 - t0 }' "$srv/log"; }
# The User-Agent of the wait's own requests to GitHub (gh's, never the stand-in script's).
gh_agent='^GitHub CLI'

# R6's run: test / test cancelled from outside at 4 (its own times), the run's other jobs ended by
# 20, the group's record not uploaded yet, and the replacement of test, run 47500000001, its
# test / test 5 to 30 s after its dispatch, ending <conclusion>.
r6_data() {
  gh_row "$1" "$T0"
  serve_recovery 'upto(20)'
  rep_test rep-test.json 30 "$2"
  plan '{works: {test: [{run: 47500000001, jobs: "rep-test.json"}]}}'
  front_of_queue
}
# r6_held: the cancel was handed to the script by the full read the empty poll at 30 started, which
# asked for the upload and dispatched nothing; the wait wrote upload_dir and no needs; the upload
# ran; the resumed wait's first full read, at 38, passed MERGE_GROUP_WORK_UPLOAD=success, and the
# script dispatched once there; the job concluded success.
r6_held() {
  [ "$wait_status" = 0 ] && [ "$(call_lines 2 | cut -f2 | sort -u)" = upload ] \
    && [ "$(sed -n 's/^upload_dir=//p' "$mg/../github-output" 2> /dev/null)" = "$mg/merge-group-work" ] \
    && [ "$upload_status" = success ] && [ "$(call_env 3 MERGE_GROUP_WORK_UPLOAD)" = success ] && [ "$(lines "$(dispatches)")" = "38.000 test 1 47500000001 id" ] \
    && [ "$job_conclusion" = success ] && echo true || echo false
}
never_calls_script=(ci-ok-merge-group.sh '    timeout "$left" "$replace_script" verdict "$1" > "$2" || status=$?' '    : > "$2" || status=$?')
lines_ignored=(ci-ok-merge-group.sh '(cmd_ended "$state/declared.json" "$state/jobs.json" "$tmp/lines")' '(cmd_ended "$state/declared.json" "$state/jobs.json")')
if case_; then
echo "case S7, S17, S18, R6 (+NC): the group's first cancel from outside: the upload, the resumed wait, one dispatch, and the replacement's result"
r6_data r6 success
run_wait --dir "$chain" r6
check "R6: the read at 0 sees test / test running and the script prints nothing; the poll at 30 starts the read that hands it, listed cancelled" \
  "$([ "$(lines "$(first_pages)")" = "0.000 30.000" ] && [ -z "$(call_lines 1)" ] \
    && jq -e '.[] | select(.name == "test / test") | .status == "completed" and .conclusion == "cancelled"' "$srv/replace-jobs-2.json" > /dev/null \
    && echo true || echo false)"
check "S17, R6: the script prints upload for each job of the work test and dispatches nothing; the wait writes upload_dir and no needs, and keeps t0" \
  "$([ "$(call_lines 2)" = "$(printf 'test / test\tupload\t%s\ntest / tooling-checks\tupload\t%s' "$mg/merge-group-work" "$mg/merge-group-work")" ] \
    && [ ! -s "$srv/replace-dispatches" ] && [ "$(<"$work/runs/r6/github-output")" = "upload_dir=$mg/merge-group-work" ] \
    && [ ! -e "$mg/needs" ] && [ ! -e "$mg/refused" ] && [ "$(<"$mg/t0")" = "$T0" ] && echo true || echo false)"
check "R6: the script's class lines, test / test's among them, reach the log as it printed them" \
  "$(contains "$wait_out" '^ci-ok-replace: test / test: CL7 (outside)$')"
job_after_wait r6
check "S18, R6: the upload runs 30 to 38, and the resumed wait's first full read starts at 38 with MERGE_GROUP_WORK_UPLOAD=success, where the script dispatches once" \
  "$([ "$upload_status" = success ] && [ "$(lines "$(first_pages)")" = "0.000 30.000 38.000 60.000 90.000" ] \
    && [ "$(call_env 3 MERGE_GROUP_WORK_UPLOAD)" = success ] && [ "$(lines "$(dispatches)")" = "38.000 test 1 47500000001 id" ] \
    && echo true || echo false)"
check "S7, R6: the replacement's test / test ends at 68 and its run at 70; the read at 90 gets replaced success, and the job concludes success" \
  "$([ "$(call_lines "$(call_at 90.000)" | grep '^test / test	')" = "test / test	replaced	success	47500000001" ] \
    && [ "$(needs_is '.test.result == "success"')" = true ] && [ "$verdict_status" = 0 ] && [ "$job_conclusion" = success ] \
    && echo true || echo false)"
r6_data r6-failure failure
run_job r6-failure
check "R6: the same run with the replacement's test / test failed: the verdict fails on it, and the hold runs" \
  "$([ "$(lines "$(dispatches)")" = "38.000 test 1 47500000001 id" ] && [ "$(needs_is '.test.result == "failure"')" = true ] \
    && grep -q '^::error::test / test is a failure of this group: the group fails already: test / test of replacement run 47500000001 ended failure$' <<<"$verdict_out" \
    && [ "$verdict_status" = 1 ] && [ "$hold_status" = 0 ] && [ "$job_conclusion" = failure ] && echo true || echo false)"
r6_data r6-nc1 success
run_job --dir "$(chain_copy "${lines_ignored[@]}")" r6-nc1
check "R6 NC: a rule that reads cancelled as ended concludes without a dispatch" \
  "$([ "$(fails_there "$(r6_held)")" = true ] && [ ! -s "$srv/replace-dispatches" ] && [ -s "$mg/needs" ] && echo true || echo false)"
r6_data r6-nc2 success
run_job --dir "$(chain_copy "${never_calls_script[@]}")" r6-nc2
check "R6 NC: a wait that never calls the script concludes without a dispatch" \
  "$([ "$(fails_there "$(r6_held)")" = true ] && [ ! -s "$srv/replace-calls" ] && [ -s "$mg/needs" ] && echo true || echo false)"
fi

if case_; then
echo "case R6b: the same cancel in a group whose record is already uploaded and that has dispatched for another work: the dispatch comes at the end of the first full read after it, with no upload"
gh_row r6b "$T0"
serve_recovery 'upto(20) | cancel("docs / build"; -50)' $((T0 - bound + 120))
rep_test rep-test.json 300 success 47500000302
rep_work rep-docs.json 47500000292 "docs / " 1000
plan '{initial: {uploaded: true, dispatched: [{work: "docs", attempt: 1, at: ($t0 - 100)}]},
  works: {docs: [{run: 47500000291, jobs: "rep-docs.json"}], test: [{run: 47500000301, jobs: "rep-test.json"}]}}'
run_wait r6b
check "R6b: the read at 0 sees test / test running beside the replacement of docs; the read at 60, the first after its cancel, dispatches it, and no call prints upload" \
  "$([ "$(lines "$(dispatches)")" = "60.000 test 1 47500000301 id" ] && [ "$(call_at 60.000)" = 2 ] \
    && [ "$(call_lines 2 | grep '^test / test	')" = "test / test	replacing	47500000301" ] \
    && [ "$(jq -s '[.[].lines[] | select(split("\t")[1] == "upload")] | length' "$srv/replace-calls")" = 0 ] && echo true || echo false)"
fi

if case_; then
echo "case S19, R24: the upload fails: the resumed wait gets no-replacement naming it, ends on that read, and the hold runs"
r6_data r24 success
run_job --upload 8:failure r24
check "R24: the resumed wait's first read, at 38, passes MERGE_GROUP_WORK_UPLOAD=failure, gets no-replacement naming the failed upload, and ends there with no dispatch" \
  "$([ "$(call_env 3 MERGE_GROUP_WORK_UPLOAD)" = failure ] && [ "$(lines "$(first_pages)")" = "0.000 30.000 38.000" ] \
    && [ ! -s "$srv/replace-dispatches" ] && [ "$(needs_is '.test.result == "failure"')" = true ] && echo true || echo false)"
check "R24: the verdict fails naming the failed upload, and the hold runs" \
  "$(grep -q '^::error::test / test is a failure of this group: the upload of merge-group-work failed$' <<<"$verdict_out" \
    && [ "$verdict_status" = 1 ] && [ "$hold_status" = 0 ] && [ "$job_conclusion" = failure ] && echo true || echo false)"
fi

# R27's run: R6's, and docs / private-names created at 31 and cancelled from outside at 33, during
# the upload (30 to 38); the replacement of docs, run 47500000011, its jobs 5 to 40 s after its
# dispatch.
r27_data() {
  r6_data "$1" success
  serve_recovery 'upto(20) | edit("docs / private-names"; .created_at = at(31) | .started_at = at(31)) | cancel("docs / private-names"; 33)'
  rep_work rep-docs.json 47500000012 "docs / " 40
  plan '{works: {test: [{run: 47500000001, jobs: "rep-test.json"}], docs: [{run: 47500000011, jobs: "rep-docs.json"}]}}'
}
# r27_held: the resumed wait's first read, at 38, the second the verdict step started in, got the
# cancel of docs / private-names and dispatched both works there.
r27_held() {
  [ "$(lines "$(dispatches)")" = "38.000 test 1 47500000001 id 38.000 docs 1 47500000011 id" ] && [ "$(call_at 38.000)" = 3 ] \
    && jq -e '.[] | select(.name == "docs / private-names") | .conclusion == "cancelled"' "$srv/replace-jobs-3.json" > /dev/null \
    && echo true || echo false
}
resume_waits_for_grid=(ci-ok-merge-group.sh '  wait_loop "the first after the upload"'
  '  sleep_until $((t0_ms + full_ms)); wait_loop "the first after the upload"')
if case_; then
echo "case S20, R23, R27 (+NC): a second job cancelled from outside during the upload is handed to the script at the resumed wait's first read, at once, with no second upload"
r27_data r27
run_job r27
check "R27, S20: the upload runs 30 to 38, and the resumed wait's first full read starts at 38 and hands the cancel of docs / private-names, made at 33, to the script" \
  "$(r27_held)"
check "R23: the first cancel asked for the upload, the second asks for none, both works dispatch inside the resumed wait, and no call after the upload prints upload" \
  "$([ "$(call_lines 2 | cut -f2 | sort -u)" = upload ] \
    && [ "$(jq -s '[.[2:][] | .lines[] | select(split("\t")[1] == "upload")] | length' "$srv/replace-calls")" = 0 ] && echo true || echo false)"
check "R27: the full reads after it keep t0's grid, at 60 and at 90 the poll starts, and both replacements give the job success" \
  "$([ "$(lines "$(first_pages)")" = "0.000 30.000 38.000 60.000 90.000" ] && [ "$(needs_is '.test.result == "success" and .docs.result == "success"')" = true ] \
    && [ "$job_conclusion" = success ] && echo true || echo false)"
r27_data r27-nc
run_job --dir "$(chain_copy "${resume_waits_for_grid[@]}")" r27-nc
check "R27 NC: a resumed wait that waits for its next t0 + 60k deadline before its first read hands that cancel over late, at 60" \
  "$([ "$(fails_there "$(r27_held)")" = true ] && [ "$(dispatches | cut -d' ' -f1 | sort -u)" = 60.000 ] && echo true || echo false)"
fi

r41_data() {
  gh_row "$1" "$T0"
  serve_recovery 'upto(-10) | edit("changes"; .created_at = at(-150) | .started_at = at(-120)) | cancel("changes"; -90)' $((T0 - bound + 40))
  template rep-changes.json "$data/jobs-$run_id-recovery.json" '[job(47500000022; "changes"; 0; 1; 300)]'
  plan '{works: {changes: [{run: 47500000021, jobs: "rep-changes.json"}]}}'
  behind_front
}
# r41_held: the first call of the script, at 0, got the cancel of changes and asked for the upload.
r41_held() {
  [ "$(script_calls | head -n 1)" = "0.000 0.000" ] && [ "$(call_lines 1 | head -n 1)" = "changes	upload	$mg/merge-group-work" ] \
    && jq -e '.[] | select(.name == "changes") | .status == "completed" and .conclusion == "cancelled"' "$srv/replace-jobs-1.json" > /dev/null \
    && echo true || echo false
}
first_read_late=(ci-ok-merge-group.sh '  wait_run' '  wait_run; sleep_until $((t0_ms + poll_ms))')
if case_; then
echo "case S0, R41 (+NC): changes cancelled from outside while the verdict waits for its runner is handed over by the first full read, at once"
r41_data r41
run_wait --dir "$chain" r41
check "S0, R41: the run's read, then the first full read at once, with no sleep before it, whose call gets the cancel and asks for the upload, for every job of the group" \
  "$([ "$(lines "$(requests "$run_read") | $(first_pages)")" = "0.000 | 0.000" ] && [ ! -s "$srv/sleeps" ] && [ "$(r41_held)" = true ] \
    && [ "$(call_lines 1 | cut -f2 | sort -u)" = upload ] && echo true || echo false)"
check "R41: no dispatch before the upload ends" "$(is "$(cat "$srv/replace-dispatches")" "")"
job_after_wait r41
check "R41: one dispatch, on the read that resumes after the upload, at 8" "$(is "$(lines "$(dispatches)")" "8.000 changes 1 47500000021 id")"
r41_data r41-nc
run_wait --dir "$(mutant_copy "${first_read_late[@]}")" r41-nc
check "R41 NC: a wait that sleeps before its first full read hands the cancel later" "$(fails_there "$(r41_held)")"
fi

if case_; then
echo "case S8, R8: the script answers no-replacement with a cause while other jobs still run: the wait ends on that read, and the hold runs"
gh_row r8 $((T0 + 8))
serve_recovery 'upto(200)'
plan '{initial: {uploaded: true}, works: {test: [{run: 47500000031, refuse: "422 Unprocessable Entity: Workflow does not have workflow_dispatch trigger"}]}}'
front_of_queue
run_job r8
check "R8: the first read, at 8, hands the cancel, GitHub refuses the dispatch, and the script answers no-replacement while other jobs still run" \
  "$([ "$(lines "$(dispatches)")" = "8.000 test 1 47500000031 id" ] && [ "$(lines "$(first_pages)")" = "8.000" ] \
    && [ "$(needs_is '.test.result == "failure" and any(.[]; .result == "in_progress")')" = true ] && echo true || echo false)"
check "S8, R8: an ::error:: names the job and the cause, the verdict fails, and the hold runs" \
  "$(grep -q '^::error::test / test is a failure of this group: GitHub refused the dispatch: 422 Unprocessable Entity: Workflow does not have workflow_dispatch trigger$' <<<"$wait_out" \
    && [ "$verdict_status" = 1 ] && [ "$hold_status" = 0 ] && [ "$job_conclusion" = failure ] && echo true || echo false)"
fi

if case_; then
echo "case: the queue's table, the rows on run 47251097814: a replacement, its upload, no-replacement, and the verdict step killed"
# As the rows on run 47066326538 above: each runs the job with job_by_ifs. The table's column of
# the resumed wait is the first part of the verdict step, which resumes the wait after the upload.
r6_data qt-replaced success
job_by_ifs qt-replaced
queue_row "the first replacement, its upload and the replacement pass: the resumed wait judges it, and success" \
  'skipped success success success skipped success success' \
  "$([ "$(<"$work/runs/qt-replaced/github-output")" = "upload_dir=$mg/merge-group-work" ] && [ "$(call_env 3 MERGE_GROUP_WORK_UPLOAD)" = success ] \
    && [ "$(needs_is '.test.result == "success"')" = true ] && echo true || echo false)"
r6_data qt-replacement-fails failure
job_by_ifs qt-replacement-fails
queue_row "the first replacement, its upload passes and the replacement fails: the hold, and failure" \
  'skipped success success failure success skipped failure' \
  "$([ "$(call_env 3 MERGE_GROUP_WORK_UPLOAD)" = success ] && [ "$(needs_is '.test.result == "failure"')" = true ] && echo true || echo false)"
r6_data qt-upload-fails success
job_by_ifs --upload 8:failure qt-upload-fails
queue_row "the first replacement and its upload fails: the resumed wait gets no-replacement, the hold, and failure" \
  'skipped success failure failure success skipped failure' \
  "$([ "$(call_env 3 MERGE_GROUP_WORK_UPLOAD)" = failure ] && [ ! -s "$srv/replace-dispatches" ] \
    && grep -q '^::error::test / test is a failure of this group: the upload of merge-group-work failed$' <<<"$verdict_out" && echo true || echo false)"
gh_row qt-no-replacement $((T0 + 8))
serve_recovery 'upto(200)'
plan '{initial: {uploaded: true}, works: {test: [{run: 47500000031, refuse: "422 Unprocessable Entity: Workflow does not have workflow_dispatch trigger"}]}}'
front_of_queue
job_by_ifs qt-no-replacement
queue_row "no-replacement while other jobs still run: the hold on that read, and failure" \
  'skipped success skipped failure success skipped failure' \
  "$([ "$(needs_is '.test.result == "failure" and any(.[]; .result == "in_progress")')" = true ] && echo true || echo false)"
r6_data qt-verdict-killed success
rules '[{route: "/actions/runs/47251097814/jobs\\?", from: ($t0 + 38), answer: "hold", until: null}]'
job_by_ifs --limit verdict=5 qt-verdict-killed
queue_row "the runner kills the verdict step, the resumed wait held past its limit: the hold, and failure" \
  'skipped success success failure success skipped failure' \
  "$([ "$(<"$work/runs/qt-verdict-killed/github-output")" = "upload_dir=$mg/merge-group-work" ] && [ ! -e "$mg/needs" ] \
    && [ ! -s "$srv/ci-ok-calls" ] && echo true || echo false)"
fi

r9_data() {
  gh_row "$1" $((T0 + 8))
  serve_recovery 'upto(20)' "${2:-$created}"
  template rep-test-a1.json "$data/jobs-$run_id-recovery.json" \
    '[job(47500000043; "changes"; 0; 1; 3), (job(47500000044; "test / test"; 3; 4; 10) | ended("cancelled"))]'
  template rep-test-a2.json "$data/jobs-$run_id-recovery.json" \
    '[job(47500000045; "changes"; 0; 1; 3), (job(47500000046; "test / test"; 3; 4; 10) | ended("cancelled"))]'
  plan '{initial: {uploaded: true}, works: {test: [{run: 47500000041, jobs: "rep-test-a1.json"}, {run: 47500000042, jobs: "rep-test-a2.json"}]}}'
  front_of_queue
}
r9_held() { [ "$(off "$wait_end")" = 68.000 ] && [ ! -e "$mg/refused" ] && [ "$(needs_is '.test.result == "failure"')" = true ] && echo true || echo false; }
waits_whatever_it_answers=(ci-ok-merge-group.sh '    wait_end_failed' '    :')
if case_; then
echo "case R9 (+NC): the third cancel from outside of one work: no-replacement naming the work, on that read"
r9_data r9
run_job r9
check "R9: replacement 1's test / test is cancelled from outside, so the read at 38 dispatches attempt 2, whose test / test is cancelled too" \
  "$(is "$(lines "$(dispatches)")" "8.000 test 1 47500000041 id 38.000 test 2 47500000042 id")"
check "R9: the read at 68 gets no-replacement naming the work and its third cancel, the wait ends there, the verdict fails, and the hold runs" \
  "$([ "$(r9_held)" = true ] && grep -q '^::error::test / test is a failure of this group: the third cancel from outside of test in this group$' <<<"$wait_out" \
    && [ "$verdict_status" = 1 ] && [ "$hold_status" = 0 ] && echo true || echo false)"
r9_data r9-nc $((T0 - bound + 100))
run_wait --dir "$(mutant_copy "${waits_whatever_it_answers[@]}")" r9-nc
check "R9 NC: a wait that waits for the dispatched run whatever the script returns does not conclude before the run's bound" \
  "$([ "$(fails_there "$(r9_held)")" = true ] && [ "$(off "$wait_end")" = 100.000 ] && grep -q "170-minute bound" "$mg/refused" && echo true || echo false)"
fi

if case_; then
echo "case R25: the replacement lists the legs of a matrix job the run before listed once, cancelled: their replaced lines end it"
gh_row r25 $((T0 + 8))
serve_recovery 'upto(20) | test_ok | bare_shard(2)'
rep_work rep-browser.json 47500000052 "dispatch-browser / " 15
plan '{initial: {uploaded: true}, works: {"dispatch-browser": [{run: 47500000051, jobs: "rep-browser.json"}]}}'
run_job r25
check "R25: the read at 38 gets replaced success for the six legs of dispatch-browser / shard, which the run before never listed, and none for the bare entry" \
  "$([ "$(call_lines "$(call_at 38.000)" | grep -c '^dispatch-browser / shard ([1-6])	replaced	success	47500000051$')" = 6 ] \
    && ! call_lines "$(call_at 38.000)" | grep -q '^dispatch-browser / shard	' && echo true || echo false)"
check "R25: those lines end dispatch-browser / shard, leg by leg, and the job concludes success" \
  "$(jq -e '.jobs[] | select(.id == "dispatch-browser") | .jobs[] | select(.id == "shard") | .state == "ended" and .result == "success" and (.legs | length) == 6' "$mg/ended.json" > /dev/null \
    && [ "$(needs_is '.["dispatch-browser"].result == "success"')" = true ] && [ "$job_conclusion" = success ] && echo true || echo false)"
fi

# R7's run: dispatch-browser's binaries and dashboard cancelled from outside at 2 and 3, each leg of
# shard and alone failed at 5 on the marker naming binaries, and multiprocess, embedder and visual
# on the marker naming dashboard (CL9); merge failed at 7 only by those lost legs, CL9b, which the
# plan's classes give, since the stand-in reads no log; and <leg> failed on its own, with no marker
# (CL10), where the row names one.
r7_data() {
  gh_row "$1" $((T0 + 8))
  serve_recovery 'upto(20) | test_ok | cancel("dispatch-browser / binaries"; 2) | cancel("dispatch-browser / dashboard"; 3)
    | map(if .name | test("^dispatch-browser / (shard|alone|multiprocess|embedder|visual)") then .conclusion = "failure"
          | .completed_at = at(5) | .started_at |= clamp(at(5)) | .created_at |= clamp(at(5))
          | .steps |= map(.started_at |= clamp(at(5)) | .completed_at |= clamp(at(5))) else . end)
    | edit("dispatch-browser / merge"; .conclusion = "failure" | .created_at = at(5) | .started_at = at(6) | .completed_at = at(7)
          | .steps |= map(.started_at = at(6) | .completed_at = at(7)))'
  marked "dispatch-browser / binaries" "(.name | test(\"^dispatch-browser / (shard|alone) \")) and .name != \"$2\""
  marked "dispatch-browser / dashboard" '.name | test("^dispatch-browser / (multiprocess|embedder|visual)$")'
  rep_work rep-browser.json 47500000062 "dispatch-browser / " 15
  plan '{initial: {uploaded: true}, classes: {"144787000001": "CL9b"}, works: {"dispatch-browser": [{run: 47500000061, jobs: "rep-browser.json"}]}}'
  front_of_queue
}
r7_held() {
  [ "$(lines "$(dispatches)")" = "8.000 dispatch-browser 1 47500000061 id" ] \
    && [ "$(call_lines "$(call_at 38.000)" | cut -f2 | sort -u)" = replaced ] && [ "$job_conclusion" = success ] && echo true || echo false
}
reads_marker_as_failure=('            code, producer = ("CL9", markers[0]) if len(markers) == 1 else ("CL10", None)'
  '            code, producer = ("CL10", None)')
if case_; then
echo "case R7 (+NC): browser legs ended on the marker of a producer cancelled from outside wait for the replacement, not fail the group"
r7_data r7 ''
run_job r7
check "R7: the script classes each marked leg cancelled from outside (CL9), not by its conclusion, failure" \
  "$([ "$(grep -c '^ci-ok-replace: dispatch-browser / \(shard\|alone\|multiprocess\|embedder\|visual\)[^:]*: CL9 (outside)$' <<<"$wait_out")" -ge 13 ] \
    && echo true || echo false)"
check "R7: the work dispatches at 8, the legs wait for the replacement, and the read at 38 gets replaced success for every job of the work: the job concludes success" \
  "$(r7_held)"
r7_data r7-own 'dispatch-browser / shard (2)'
run_job r7-own
check "R7: the same with shard (2) failed on its own, with no marker (CL10): no dispatch, no-replacement naming it, the verdict fails, and the hold runs" \
  "$([ ! -s "$srv/replace-dispatches" ] && [ "$(lines "$(first_pages)")" = "8.000" ] \
    && grep -q '^::error::dispatch-browser / binaries is a failure of this group: the group fails already: dispatch-browser / shard (2) failed$' <<<"$wait_out" \
    && [ "$verdict_status" = 1 ] && [ "$hold_status" = 0 ] && echo true || echo false)"
r7_data r7-nc ''
stand_in_copy "${reads_marker_as_failure[@]}" > "$srv/replace-stand-in"
run_job r7-nc
check "R7 NC: a stand-in that reads GitHub's failure of a marked leg as a failure of the entry fails the recovering case" \
  "$([ "$(fails_there "$(r7_held)")" = true ] && [ "$job_conclusion" = failure ] && echo true || echo false)"
fi

# The runs from T0 + 8 on: the read at 8 is the first after test / test's cancel, at 4.
# r11f_upload_data <name>: the run's other jobs end at 12, during the upload (8 to 16) the cancel
# asked for; the replacement's test / test ends 52 s after its dispatch, at 68, and its run at 70.
r11f_upload_data() {
  gh_row "$1" $((T0 + 8))
  serve_recovery 'upto(12)'
  rep_test rep-test.json 52
  plan '{works: {test: [{run: 47500000071, jobs: "rep-test.json"}]}}'
}
# r11f_upload_held: the read the poll at 98 starts is the first whose call answers replaced, the end
# of the replaced work, and from its start through the reconcile step no sleep; the job succeeds.
r11f_upload_held() {
  [ "$(replaced_without_sleep 47500000071 98.000)" = true ] && [ "$job_conclusion" = success ] \
    && echo true || echo false
}
if case_; then
echo "case R11f (+NC): the last other judged job ends during the upload, and the tail counts from the replaced work's end, the read whose call first answers replaced"
r11f_upload_data r11f-upload
run_job r11f-upload
check "R11f: the upload runs 8 to 16, the other jobs end at 12, the resumed wait reads in full at once at 16, where the script dispatches, and the poll at 38 finds the replacement's new test / test by name" \
  "$([ "$(lines "$(first_pages)")" = "8.000 16.000 38.000 68.000 98.000" ] && [ "$(lines "$(dispatches)")" = "16.000 test 1 47500000071 id" ] \
    && grep -q 'poll: full: test / test, not listed by the last full read' <<<"$wait_out$verdict_out" && echo true || echo false)"
check "R11f: the read at 68 still gets replacing, its run completing at 70, and the read the poll at 98 starts gets replaced success" \
  "$([ "$(call_lines "$(call_at 68.000)" | grep '^test / test	')" = "test / test	replacing	47500000071" ] \
    && [ "$(call_lines "$(call_at 98.000)" | grep '^test / test	')" = "test / test	replaced	success	47500000071" ] && echo true || echo false)"
check "R11f: the read the poll at 98 starts, the first whose call answers replaced, ends the replaced work, and from its start through the reconcile step no sleep, and the job concludes success" \
  "$(r11f_upload_held)"
r11f_upload_data r11f-upload-nc
run_job --dir "$(chain_copy "${poll_finds_none_sleeps[@]}")" r11f-upload-nc
check "R11f NC: a wait that sleeps to the next 60-second grid time when the poll at 98 finds no judged job unfinished starts no full read at 98, and the stand-in answers replaced only on a later read" \
  "$([ "$(fails_there "$(r11f_upload_held)")" = true ] && ! first_pages | grep -qx 98.000 && [ -n "$(replaced_read 47500000071)" ] && echo true || echo false)"
fi

if case_; then
echo "case S11, R16b (in the resumed wait): the run's bound reached in the resumed wait, inside the verdict step: the verdict fails naming it, with no call of ci-ok.sh, and the hold ends at once"
gh_row r16b-resumed $((T0 + 8))
serve_recovery 'upto(12)' $((T0 - bound + 60))
rep_test rep-test.json 300
plan '{works: {test: [{run: 47500000081, jobs: "rep-test.json"}]}}'
behind_front
run_wait --dir "$chain" r16b-resumed
job_after_wait r16b-resumed
check "R16b: the resumed wait, from 16, wakes at 170:00 with the replacement still running, writes needs and refused naming the bound, and the verdict fails on it with zero calls of ci-ok.sh" \
  "$([ -s "$mg/needs" ] && grep -q "the run's 170-minute bound.*still unfinished: test" "$mg/refused" && [ "$verdict_status" = 1 ] \
    && grep -q "^::error::this verdict fails without judging the jobs, because the wait did not see this run through: the run's 170-minute bound" <<<"$verdict_out" \
    && [ ! -s "$srv/ci-ok-calls" ] && echo true || echo false)"
check "R16b: the hold runs, and ends at once on its age bound" "$(hold_on_bound 60.000)"
fi

r28b_data() {
  gh_row "$1" $((T0 + 8))
  serve_recovery 'upto(12)' $((T0 - 1200))
  rep_test rep-test.json 300
  plan '{works: {test: [{run: 47500000091, jobs: "rep-test.json"}]}}'
  rules '[{route: "/actions/runs/[0-9]+/jobs\\?.*[?&]page=1$", agent: "^GitHub CLI", attempts: [2], latency: 8684, answer: "spent", reset: ($t0 - 1200 + 10800)}]'
  behind_front
}
r28b_held() {
  [ "$(off "$(jq -s 'map(.at) | max' "$srv/ci-ok-hold-calls")")" = 8700.000 ] && [ "$(sleeps | awk '$1 < 8700' | wc -l)" = 0 ] \
    && grep -q 'jobs page 1 of run 47251097814' "$mg/refused" && grep -q "the run's 170-minute bound" "$mg/refused" && echo true || echo false
}
if case_; then
echo "case S11, R28b (+NC): in the resumed wait, a spent budget at run age 165 whose reset falls at 180 ends the wait at 165, and the hold holds to 170:00"
r28b_data r28b
run_job --worker r28b
check "R28b: the resumed wait's first page, asked at 16, is refused at run age 165:00 on the run's bound with no sleep, and the verdict fails naming it" \
  "$([ "$(r28b_held)" = true ] && [ "$verdict_status" = 1 ] \
    && grep -q "^::error::this verdict fails without judging the jobs, because the wait did not see this run through: the run's 170-minute bound.*jobs page 1 of run 47251097814" <<<"$verdict_out" \
    && echo true || echo false)"
check "R28b: ci-ok-hold.sh enters the hold at 165:00 and reads the refs every 30 s until its own age bound ends it at 170:00" \
  "$([ "$hold_status" = 0 ] && [ "$(lines "$(git_calls)")" = "$(lines "$(seq -f '%.3f' 8700 30 9000)")" ] && [ "$(off "$job_end")" = 9000.000 ] \
    && [ "$job_conclusion" = failure ] && echo true || echo false)"
r28b_data r28b-nc
run_job --worker --dir "$(chain_copy "${no_deadline_export[@]}")" r28b-nc
check "R28b NC: without GH_READ_DEADLINE the resumed wait sleeps to run age 180" \
  "$([ "$(fails_there "$(r28b_held)")" = true ] && sleeps | awk -v t="$(off $((T0 - 1200 + 10800)))" '$2 >= t' | grep -q . && echo true || echo false)"
fi

if case_; then
echo "case R49 (the resumed wait's part): the resumed wait after the upload passes the event's fields to the script, and its run list asks for the branch's short name"
gh_row r49-resumed $((T0 + 8))
serve_recovery 'upto(12)'
rep_test rep-test.json 30
plan '{works: {test: [{run: 47500000101, jobs: "rep-test.json"}]}}'
jq -r '.merge_group | "\(.base_sha) \(.head_sha)"' "$event47406532943" > "$srv/remote"
run_job r49-resumed GITHUB_EVENT_PATH="$event47406532943" GITHUB_SHA=79db2b6d3e7d85379d067c633e805f5844d48734
check "R49: every call of the script, in the wait and in the resumed wait after the upload, gets the exact BASE_SHA, BASE_REF, HEAD_SHA and HEAD_REF of the event" \
  "$([ "$(wc -l < "$srv/replace-calls")" -ge 3 ] && [ "$(call_env 2 MERGE_GROUP_WORK_UPLOAD)" = success ] \
    && jq -e -s --slurpfile e "$event47406532943" '($e[0].merge_group | {BASE_SHA: .base_sha, BASE_REF: .base_ref, HEAD_SHA: .head_sha, HEAD_REF: .head_ref}) as $want
      | all(.[]; .env | {BASE_SHA, BASE_REF, HEAD_SHA, HEAD_REF} == $want)' "$srv/replace-calls" > /dev/null && echo true || echo false)"
check "R49: the resumed wait's run list asks for the branch's short name, never its refs/heads/ form" \
  "$([ -n "$(requests_by "$gh_agent" "/actions/workflows/ci.yaml/runs\\?event=workflow_dispatch&branch=gh-readonly-queue/main/pr-6961-8f4a89d1[0-9a-f]+&per_page=100&page=1$")" ] \
    && [ -z "$(requests 'branch=refs/heads/')" ] && echo true || echo false)"
fi

# R6c's and R17's runs: daemon-go / daemon-go (leg 3) runs for 15 minutes, so only the full read due
# at 60 hands a cancel made after 0; the group's record already uploaded unless the row says
# otherwise; the run's bound at <bound offset>, which ends the row.
r6c_held() {
  [ "$(lines "$(dispatches)")" = "60.000 test 1 47500000111 id" ] && [ -z "$(call_lines 1)" ] \
    && jq -e '.[] | select(.name == "test / test") | .status == "in_progress" and any(.steps[]; .number == 74 and .conclusion == "cancelled")' \
      "$srv/replace-jobs-1.json" > /dev/null && echo true || echo false
}
r6c_data() {
  gh_row "$1" "$T0"
  serve_recovery 'upto(20) | runs("daemon-go / daemon-go (leg 3)"; -100; 900)' $((T0 - bound + 120))
  rep_test rep-test.json 300
  plan '{initial: {uploaded: true}, works: {test: [{run: 47500000111, jobs: "rep-test.json"}]}}'
}
ended_on_cancelled_step=(ci-ok-merge-group.sh '  jq -s . "$tmp/jobs.ndjson" > "$state/jobs.json"'
  '  jq -s '\''map(if any(.steps[]?; .conclusion == "cancelled") then .status = "completed" | .conclusion = "cancelled" else . end)'\'' "$tmp/jobs.ndjson" > "$state/jobs.json"')
if case_; then
echo "case R6c (+NC): a job whose step was cancelled is handed over by the first full read after GitHub lists it completed, not before"
r6c_data r6c
run_wait r6c
check "R6c: the read at 0 sees test / test in_progress with step 74 cancelled, the script prints nothing and dispatches nothing; the read at 60 hands it, and the dispatch comes then" \
  "$(r6c_held)"
r6c_data r6c-nc
run_wait --dir "$(mutant_copy "${ended_on_cancelled_step[@]}")" r6c-nc
check "R6c NC: a wait that takes a job as ended on its first cancelled step makes the script dispatch on the read at 0" \
  "$([ "$(fails_there "$(r6c_held)")" = true ] && [ "$(dispatches | cut -d' ' -f1)" = 0.000 ] && echo true || echo false)"
fi

r17_data() {
  gh_row "$1" "$T0"
  serve_recovery 'upto(20) | runs("daemon-go / daemon-go (leg 3)"; -100; 900)
    | edit("test / test"; .created_at = at(35) | .started_at = at(36)) | cancel("test / test"; 40)' "${3:-$((T0 - bound + 150))}"
  rep_test rep-test.json 300
  plan "{initial: {uploaded: $2}, works: {test: [{run: 47500000121, jobs: \"rep-test.json\"}]}}"
  front_of_queue
}
r17_held() { [ "$(lines "$(dispatches)")" = "60.000 test 1 47500000121 id" ] && echo true || echo false; }
full_reads_only_on_change=(ci-ok-merge-group.sh '    sleep_until "$due_full_ms"'
  '    sleep_until "$due_full_ms"; k=$(((due_full_ms - t0_ms) / full_ms)); continue')
if case_; then
echo "case R17 (+NC): a job created and cancelled from outside between two polls, while another job runs 15 minutes, is handed over by the next full read"
r17_data r17 true
run_wait r17
check "R17: test / test, created at 35 and listed cancelled at 40, is handed to the script at the read at 60, which dispatches, while daemon-go leg 3 still runs" \
  "$([ "$(r17_held)" = true ] && [ "$(call_at 60.000)" = 2 ] \
    && jq -e '.[] | select(.name == "daemon-go / daemon-go (leg 3)") | .status == "in_progress"' "$srv/replace-jobs-2.json" > /dev/null \
    && echo true || echo false)"
r17_data r17-first false
run_job r17-first
check "R17: the same cancel as the group's first: handed over at 60 too, it asks for the upload, and its dispatch follows the upload step, at 68" \
  "$([ "$(call_lines 2 | cut -f2 | sort -u)" = upload ] && [ "$(lines "$(dispatches)")" = "68.000 test 1 47500000121 id" ] && echo true || echo false)"
r17_data r17-nc true
run_wait --dir "$(mutant_copy "${full_reads_only_on_change[@]}")" r17-nc
check "R17 NC: a wait that reads in full only when a poll shows a change hands the script no cancel while the other job runs" \
  "$([ "$(fails_there "$(r17_held)")" = true ] && [ ! -s "$srv/replace-dispatches" ] && echo true || echo false)"
fi

if case_; then
echo "case R17b: a job read running on page 1 of a five-page full read and cancelled at 2 is handed over by the read at 60, at 65"
gh_row r17b "$T0"
serve_recovery 'upto(20) | runs("daemon-go / daemon-go (leg 3)"; -100; 900) | runs("test / test"; -100; 2) | cancel("test / test"; 2) | pad(24)' \
  $((T0 - bound + 120))
rules '[{route: "/actions/runs/[0-9]+/jobs\\?", latency: 1}]'
rep_test rep-test.json 300
plan '{initial: {uploaded: true}, works: {test: [{run: 47500000131, jobs: "rep-test.json"}]}}'
run_wait r17b
check "R17b: page 1 at 1 lists test / test running, the read ends at 5 with a call that dispatches nothing, and the read at 60 ends at 65, where the script gets the cancel and dispatches" \
  "$([ "$(lines "$(script_calls | head -n 2 | cut -d' ' -f1)")" = "5.000 65.000" ] && [ "$(lines "$(dispatches)")" = "65.000 test 1 47500000131 id" ] \
    && jq -e '.[] | select(.name == "test / test") | .status == "in_progress"' "$srv/replace-jobs-1.json" > /dev/null \
    && jq -e '.[] | select(.name == "test / test") | .status == "completed" and .conclusion == "cancelled"' "$srv/replace-jobs-2.json" > /dev/null \
    && echo true || echo false)"
fi

r14f_data() {
  gh_row "$1" "$T0"
  serve_recovery 'upto(-10) | edit("changes"; .created_at = at(-200) | .started_at = at(-180)) | cancel("changes"; -150)' $((T0 - bound + 65))
  template rep-changes.json "$data/jobs-$run_id-recovery.json" '[job(47500000142; "changes"; 0; 1; 5)]'
  plan '{initial: {uploaded: true, dispatched: [{work: "changes", attempt: 1, at: ($t0 - 100)}]},
    works: {changes: [{run: 47500000141, returns_id: false, listed_after: 100000, jobs: "rep-changes.json"}]}}'
  rules '[{route: "check-runs\\?status=queued&", attempts: [1], answer: "502"}]'
}
r14f_held() {
  [ "$(lines "$(polls queued) | $(polls in_progress) | $(first_pages)")" = "30.000 | 30.000 | 0.000 30.000 60.000" ] && echo true || echo false
}
refused_poll_waits=(ci-ok-merge-group.sh '    if [ "$(jq -r .nori_only "$state/poll-sets.json")" = true ]; then' '    if false; then')
if case_; then
echo "case R14f (+NC): a work waits for changes' replacement dispatched with no run id, nothing else unfinished, and a poll route answers 502"
r14f_data r14f
run_wait r14f
check "R14f: every line says replacing pending, the poll at 30 sends one request a route, the queued one refused, and the full read starts at 30" \
  "$([ "$(call_lines 1 | cut -f2- | sort -u)" = "replacing	pending" ] && [ "$(r14f_held)" = true ] && echo true || echo false)"
r14f_data r14f-nc
run_wait --dir "$(mutant_copy "${refused_poll_waits[@]}")" r14f-nc
check "R14f NC: a wait that reads the refused poll as a job still unfinished sleeps to 60" \
  "$([ "$(fails_there "$(r14f_held)")" = true ] && [ "$(lines "$(first_pages)")" = "0.000 60.000" ] && echo true || echo false)"
fi

# The rows whose replacement was dispatched before the wait: test / test cancelled from outside at
# -50 (or the row's job at its time), every other job of the run ended by -10, and the record
# uploaded.
r11g_data() {
  gh_row "$1" "$T0"
  serve_recovery 'upto(-10) | cancel("test / test"; -20)'
  rep_test rep-test.json 159
  plan '{initial: {uploaded: true, dispatched: [{work: "test", attempt: 1, at: ($t0 - 100)}]},
    works: {test: [{run: 47500000151, jobs: "rep-test.json", complete_after: 161}]}}'
}
r11g_held() {
  [ "$(lines "$(first_pages)")" = "0.000 60.000 90.000" ] && [ "$(off "$wait_end")" = 90.000 ] \
    && [ "$(call_lines "$(call_at 90.000)" | grep '^test / test	')" = "test / test	replaced	success	47500000151" ] \
    && [ "$(replaced_without_sleep 47500000151 90.000)" = true ] && echo true || echo false
}
IFS= read -r -d '' ends_work_on_its_jobs <<'SH' || true
    replacements_read; for f in "$state"/replacement-*.json; do jq -r --rawfile l "$tmp/lines" '. as $r | $l | split("\n") | map(select(. != "") | split("\t") | . as $p | if $p[1] == "replacing" and $p[2] == ($r.id | tostring) and all($r.jobs[]; .status == "completed") then [$p[0], "replaced", (first($r.jobs[] | select(.name == $p[0]) | .conclusion) // "success"), $p[2]] else $p end | join("\t")) | join("\n")' "$f" > "$tmp/l2" && mv "$tmp/l2" "$tmp/lines"; done; jq -L "$script_dir" -R -s -c 'include "ci-ok-replace-lines"; replace_records' "$tmp/lines" > "$tmp/records.json"; rule
SH
ends_work_on_jobs=(ci-ok-merge-group.sh '    replacements_read' "${ends_work_on_its_jobs%$'\n'}")
if case_; then
echo "case R11g (+NC): every job of the work has ended at 59 and the replacement's attempt completes at 61: the verdict waits for that"
r11g_data r11g
run_wait r11g
check "R11g: the read at 60 gets replacing, the poll at 90 finds none and starts the read that gets replaced success, the first whose call answers replaced, and no sleep follows its start" \
  "$(r11g_held)"
check "R11g: the log names the read at 90 as <run2>'s end for the 30-second bound, and its completion at 61 beside it, starting no bound" \
  "$([ "$(bound_logged 47500000151 3)" = true ] \
    && grep -qF '; GitHub gives its completion as 2026-12-04T02:56:58Z (t0+61.000 s);' <<<"$(run_log 47500000151)" && echo true || echo false)"
r11g_data r11g-nc
run_wait --dir "$(mutant_copy "${ends_work_on_jobs[@]}")" r11g-nc
check "R11g NC: a wait that ends the work once every attempt-1 job of its replacement has ended, without the script's lines, concludes at 60" \
  "$([ "$(fails_there "$(r11g_held)")" = true ] && [ "$(off "$wait_end")" = 60.000 ] && echo true || echo false)"
fi

# A plan of the rows whose replacement was dispatched before the wait: the record uploaded, the
# dispatches given (each `{work, attempt, at}`), and the works.
before_plan() { plan "{initial: {uploaded: true, dispatched: [$1]}, works: $2}"; }
# rep_page2 <file> <first id> <test / test's end>: the template of a replacement of test whose
# attempt 1 lists 101 jobs, test / test the last, on its second page of 100: its changes, 99 jobs of
# a name no workflow declares, and test / test, 5 to <end>.
rep_page2() {
  template "$1" "$data/jobs-$run_id-recovery.json" \
    '[job($id; "changes"; 0; 1; 5)] + [range(99) as $i | job($id + 2 + $i; "private-names"; 0; 1; 5) | .name = "padding \($i)"]
     + [job($id + 1; "test / test"; 5; 6; $e) | ended("success")]' --argjson id "$2" --argjson e "$3"
}

if case_; then
echo "case R14d (+NC): a re-run attempt of the replacement makes new check runs under the same names: the poll counts none of them"
r14d_data() {
  gh_row "$1" "$T0"
  serve_recovery 'upto(-10) | cancel("test / test"; -50)'
  # Run 47327695112's attempt 1 (F-r), every job of it but test, which that pull-request run
  # skipped whole, ended 1 to 50 s after the dispatch, 15 jobs of a name no workflow declares, and
  # this run's own test / test last, on the listing's second page, ending at 101 (T0 + 1); its
  # attempt 2, re-run by a person, its jobs with new ids from 105 on, still running at T0 + 30.
  template rep-fr-1.json "$data/jobs-47327695112-attempt1.json" \
    '[.[] | select(.name != "test") | .created_at = 0 | .started_at = 1 | .completed_at = 50 | .steps |= map(.started_at = 1 | .completed_at = 50)]
     + [range(15) as $i | .[0] | .id = 47500000170 + $i | .name = "padding \($i)" | .created_at = 0 | .started_at = 1 | .completed_at = 50]
     + [$src[0] | job(47500000169; "test / test"; 0; 1; 101) | ended("success")]' --slurpfile src "$data/jobs-$run_id-recovery.json"
  template rep-fr-2.json "$data/jobs-47327695112-latest.json" \
    '[.[] | select(.name != "test") | .created_at = 105 | .started_at = 110 | .completed_at = 1000 | .steps |= map(.started_at = 110 | .completed_at = 1000)]
     + [$src[0] | job(47500000168; "test / test"; 105; 110; 1000) | ended("success")]' --slurpfile src "$data/jobs-$run_id-recovery.json"
  before_plan '{work: "test", attempt: 1, at: ($t0 - 100)}' \
    '{test: [{run: 47327695112, suite: 127986082551, jobs: "rep-fr-1.json", latest: "rep-fr-2.json", complete_after: 103}]}'
}
r14d_held() {
  [ "$(lines "$(first_pages) | $(polls queued) | $(polls in_progress)")" = "0.000 30.000 | 30.000 | 30.000" ] && [ "$(off "$wait_end")" = 30.000 ] \
    && echo true || echo false
}
polls_by_suite_and_name=(ci-ok-merge-group.sh '    | [$runs[] | select(.id as $i | $sets.ids | index([$i]))] as $counted'
  '    | [$runs[] | select((.check_suite.id | tostring) as $s | ($sets.names | has($s)) and (.name as $n | $sets.judged | index([$n])))] as $counted')
r14d_data r14d
run_wait r14d
check "R14d: the read at 0 reads both pages of the replacement's attempt 1, test / test on the second; at 30 its attempt 2's test / test, a new id, runs" \
  "$([ "$(lines "$(requests_by "$gh_agent" '/actions/runs/47327695112/attempts/1/jobs\?per_page=100&page=[12]$' | awk '$1 == 0')")" = "0.000 0.000" ] \
    && as_of "$srv/jobs-47327695112.json" $((T0 + 30)) "$work/r14d-latest.json" \
    && jq -e '.[] | select(.name == "test / test") | .id == 47500000168 and .status == "in_progress"' "$work/r14d-latest.json" > /dev/null \
    && echo true || echo false)"
check "R14d: the poll at 30 counts none of attempt 2's check runs, starts the full read at 30, sends no third poll request, and that read gets replaced" \
  "$([ "$(r14d_held)" = true ] && [ "$(call_lines 2 | grep '^test / test	')" = "test / test	replaced	success	47327695112" ] && echo true || echo false)"
r14d_data r14d-nc
run_wait --dir "$(mutant_copy "${polls_by_suite_and_name[@]}")" r14d-nc
check "R14d NC: a poll that matches by suite and name sleeps to 60" \
  "$([ "$(fails_there "$(r14d_held)")" = true ] && first_pages | grep -qx 60.000 && echo true || echo false)"
fi

if case_; then
echo "case S6, S6b, R42 (+NC): a job of this run and the replacement's test / test, on the second page of its attempt 1, unfinished: the poll counts both suites"
r42_data() {
  gh_row "$1" "$T0"
  serve_recovery 'upto(-10) | cancel("test / test"; -50) | runs("typecheck / typecheck"; -100; 20)'
  rep_page2 rep-test.json 47500000182 170
  before_plan '{work: "test", attempt: 1, at: ($t0 - 100)}' '{test: [{run: 47500000181, jobs: "rep-test.json"}]}'
}
r42_held() {
  [ "$(lines "$(first_pages) | $(polls queued)")" = "0.000 60.000 90.000 | 30.000 90.000" ] && [ "$(poll_window)" -le 2 ] \
    && echo true || echo false
}
IFS= read -r -d '' first_page_only <<'SH' || true
mg_page1() { mg_read "$1, page 1" "$tmp/pages" gh api -i "$2&page=1"; mg_http "$tmp/pages"; jq -c "$3" "$tmp/pages.body" > "$4"; }; mg_page1 "the jobs of replacement run $id's attempt 1"
SH
attempt_jobs_page1=(ci-ok-merge-group.sh 'mg_pages "the jobs of replacement run $id'"'"'s attempt 1, page %s"' "${first_page_only%$'\n'}")
polls_this_suite=(ci-ok-merge-group.sh '    | [$runs[] | select(.id as $i | $sets.ids | index([$i]))] as $counted'
  '    | [$runs[] | select(.check_suite.id == 127785866916 and (.id as $i | $sets.ids | index([$i])))] as $counted')
r42_data r42
run_wait r42
check "R42: the read at 0 reads both pages of the replacement's attempt 1 for test / test's id, with no added poll request" \
  "$([ "$(lines "$(requests_by "$gh_agent" '/attempts/1/jobs\?per_page=100&page=[12]$' | awk '$1 == 0')")" = "0.000 0.000" ] \
    && echo true || echo false)"
check "S6b, R42: the poll at 30 holds the replacement's test / test alone, counted by its id, so no full read starts early; after typecheck's end the read still waits on it" \
  "$([ "$(r42_held)" = true ] && grep -q 'poll: unfinished: test / test in_progress' <<<"$wait_out" && echo true || echo false)"
r42_data r42-nc1
run_wait --dir "$(mutant_copy "${attempt_jobs_page1[@]}")" r42-nc1
check "R42 NC: a wait that reads only page 1 of the replacement's attempt-1 jobs misses test / test's id and starts a full read early" \
  "$([ "$(fails_there "$(r42_held)")" = true ] && first_pages | grep -qx 30.000 && echo true || echo false)"
r42_data r42-nc2
run_wait --dir "$(mutant_copy "${polls_this_suite[@]}")" r42-nc2
check "R42 NC: a wait that counts the check runs of this run's suite alone misses test / test and starts a full read early" \
  "$([ "$(fails_there "$(r42_held)")" = true ] && first_pages | grep -qx 30.000 && echo true || echo false)"
fi

if case_; then
echo "case S6b, R42b: two replacement runs unfinished at once: both suites counted, still 2 requests a poll"
gh_row r42b-two "$T0"
serve_recovery 'upto(-10) | cancel("test / test"; -50) | cancel("daemon-go / daemon-go (leg 3)"; -50)'
rep_test rep-test.json 140 success 47500000192
rep_work rep-daemon.json 47500000195 "daemon-go / " 170
before_plan '{work: "test", attempt: 1, at: ($t0 - 100)}, {work: "daemon-go", attempt: 1, at: ($t0 - 100)}' \
  '{test: [{run: 47500000191, jobs: "rep-test.json"}], "daemon-go": [{run: 47500000194, jobs: "rep-daemon.json"}]}'
run_wait r42b-two
check "R42b: the poll at 30 counts the running jobs of both replacements, no full read starts early, and the window holds 2 poll requests" \
  "$(grep -q 'poll: unfinished: .*daemon-go / daemon-go.* in_progress.*test / test in_progress' <<<"$wait_out" \
    && [ "$(lines "$(first_pages) | $(polls queued) | $(polls in_progress)")" = "0.000 60.000 90.000 | 30.000 90.000 | 30.000 90.000" ] \
    && [ "$(poll_window)" = 2 ] && [ "$(needs_is '.test.result == "success" and .["daemon-go"].result == "success"')" = true ] && echo true || echo false)"
fi

# R42b's runs of the list: a running dispatch of the group's branch at its head by a person, and one
# by github-actions[bot] whose title names another run, each from the shape of
# wfruns-dispatch-short.json's run, with a judged job of its own running at the head.
others_listed() {
  local run id
  jq --arg branch "$group_branch" --arg head "$head" --argjson t0 "$T0" '.workflow_runs[0] as $r
    | [($r | .id = 47500000196 | .actor.login = "monalisa" | .triggering_actor.login = "monalisa" | .display_title = "CI"),
       ($r | .id = 47500000197 | .actor.login = "github-actions[bot]" | .triggering_actor.login = "github-actions[bot]"
         | .display_title = "CI replacement: run 47000000000, work test, attempt 1, head \($head)")]
    | map(.head_branch = $branch | .head_sha = $head | .event = "workflow_dispatch" | .status = "in_progress"
          | .created_at = ($t0 - 300 | todate) | .check_suite_id = .id + 1)' "$data/wfruns-dispatch-short.json" > "$srv/workflow-runs.json"
  while IFS= read -r run; do
    id=$(jq -r .id <<<"$run")
    jq '{id, event, run_attempt, created_at, head_sha, check_suite_id, status, conclusion}' <<<"$run" > "$srv/run-$id.json"
    jq --argjson t0 "$T0" --argjson id "$id" '[.[] | select(.name == "lint / lint") | .id = $id * 10 | .run_id = $id
      | .started_at = ($t0 - 200 | todate) | .completed_at = ($t0 + 1000 | todate)]' "$data/jobs-$run_id-recovery.json" > "$srv/jobs-$id.json"
  done < <(jq -c '.[]' "$srv/workflow-runs.json")
}
r42b_list_data() {
  gh_row "$1" "$T0"
  serve_recovery 'upto(-10) | cancel("test / test"; -50)'
  rep_test rep-test.json 101 success 47500000199
  before_plan '{work: "test", attempt: 1, at: ($t0 - 100)}' '{test: [{run: 47500000198, jobs: "rep-test.json"}]}'
  others_listed
}
r42b_list_held() { [ "$(lines "$(first_pages)")" = "0.000 30.000" ] && [ "$(off "$wait_end")" = 30.000 ] && echo true || echo false; }
keeps_every_run=(ci-ok-merge-group.sh 'select(.actor.login == "github-actions[bot]" and .head_sha == $head) | (title // empty) as $t | select($t.run == $run and $t.head == $head)'
  '([title] | first // {}) as $t')
no_title_match=(ci-ok-merge-group.sh 'select($t.run == $run and $t.head == $head)' 'select(true)')
if case_; then
echo "case R42b (+NC): the list's other runs, a person's dispatch and the bot's dispatch for another run, both running at the head, are counted by no poll"
r42b_list_data r42b-list
run_wait r42b-list
check "R42b: the replacement's last job ends at 1, and the poll at 30 counts neither other run's running job: the full read starts at 30 and gets replaced" \
  "$([ "$(r42b_list_held)" = true ] && [ "$(jq -r 'keys | join(" ")' "$mg/replacements.json")" = 47500000198 ] && echo true || echo false)"
check "R42b: the list is read at /repos/cybermonklabs/legion/actions/workflows/ci.yaml/runs with event=workflow_dispatch and the branch's short name" \
  "$([ "$(requests_by "$gh_agent" "^GET /repos/cybermonklabs/legion/actions/workflows/ci.yaml/runs\\?event=workflow_dispatch&branch=$group_branch&per_page=100&page=1$" | head -n 1)" = 0.000 ] \
    && echo true || echo false)"
r42b_list_data r42b-list-nc1
run_wait --dir "$(mutant_copy "${keeps_every_run[@]}")" r42b-list-nc1
check "R42b NC: a wait that keeps every run of the list holds the poll open on the other runs' running job and sleeps to 60" \
  "$([ "$(fails_there "$(r42b_list_held)")" = true ] && first_pages | grep -qx 60.000 && echo true || echo false)"
r42b_list_data r42b-list-nc2
run_wait --dir "$(mutant_copy "${no_title_match[@]}")" r42b-list-nc2
check "R42b NC: a wait without the title match holds the poll open on the bot's dispatch for another run and sleeps to 60" \
  "$([ "$(fails_there "$(r42b_list_held)")" = true ] && first_pages | grep -qx 60.000 && echo true || echo false)"
fi

if case_; then
echo "case R42b (+NC): one work replaced twice: replacement 1's shard (4) still runs when replacement 2 has completed, and its failure fails the group"
# r42b_twice_data <name> [<seconds a call of the script takes>]
r42b_twice_data() {
  gh_row "$1" "$T0"
  serve_recovery 'upto(-10) | test_ok | cancel("dispatch-browser / visual"; -250)'
  [ -z "${2:-}" ] || echo "$2" > "$srv/replace-seconds"
  rep_work rep-browser-1.json 47500000202 "dispatch-browser / " 50 \
    'map(if .name == "dispatch-browser / visual" then ended("cancelled") elif .name == "dispatch-browser / shard (4)" then .completed_at = 245 | ended("failure") else . end)'
  rep_work rep-browser-2.json 47500000232 "dispatch-browser / " 60
  before_plan '{work: "dispatch-browser", attempt: 1, at: ($t0 - 200)}, {work: "dispatch-browser", attempt: 2, at: ($t0 - 100)}' \
    '{"dispatch-browser": [{run: 47500000201, jobs: "rep-browser-1.json"}, {run: 47500000231, jobs: "rep-browser-2.json"}]}'
  front_of_queue
}
r42b_twice_held() { [ "$(lines "$(first_pages) | $(polls queued)")" = "0.000 60.000 | 30.000" ] && echo true || echo false; }
newest_run_only=(ci-ok-merge-group.sh 'for id in $(jq -r '\''.[].id'\'' "$state/replacements.json"); do'
  'for id in $(jq -r '\''[.[]] | group_by(.work) | map(max_by(.attempt))[] | .id'\'' "$state/replacements.json"); do')
r42b_twice_data r42b-twice
run_job r42b-twice
check "R42b: the lines name replacement 2 alone, and the wait keeps replacement 1 too, off the list" \
  "$([ "$(call_lines 1 | cut -f2- | sort -u)" = "replacing	47500000231" ] && [ "$(jq -r 'keys | join(" ")' "$mg/replacements.json")" = "47500000201 47500000231" ] \
    && echo true || echo false)"
check "R42b: the poll at 30 counts replacement 1's running shard (4) by its id, so no full read starts early, and the next full read, at 60, comes on the grid" \
  "$([ "$(r42b_twice_held)" = true ] && grep -q 'poll: unfinished: dispatch-browser / shard (4)' <<<"$wait_out" && echo true || echo false)"
check "R42b: shard (4) of replacement 1 fails at 45: the read at 60 gets no-replacement naming it alone, with one call on that read, the verdict fails, and the hold runs" \
  "$(grep -q '^::error::dispatch-browser / binaries is a failure of this group: the group fails already: dispatch-browser / shard (4) of replacement run 47500000201 ended failure$' <<<"$wait_out" \
    && [ "$(wc -l < "$srv/replace-calls")" = 2 ] && [ "$verdict_status" = 1 ] && [ "$hold_status" = 0 ] && echo true || echo false)"
r42b_twice_data r42b-twice-nc
run_wait --dir "$(mutant_copy "${newest_run_only[@]}")" r42b-twice-nc
check "R42b NC: a wait whose poll counts only the newest run of a work starts a full read at the poll" \
  "$([ "$(fails_there "$(r42b_twice_held)")" = true ] && first_pages | grep -qx 30.000 && echo true || echo false)"
# The calls on one full read (the header's): a replacing that may be stale is one whose run and
# every other run of its work have ended on the wait's own reads.
others_unchecked=(ci-ok-merge-group.sh '       | select(all($k[] | select(.id != $n and (.work as $w | $works | index([$w]))); done(.id)))' '       | .')
r42b_twice_data r42b-twice-nc2 5
run_wait --dir "$(mutant_copy "${others_unchecked[@]}")" r42b-twice-nc2
check "R42b NC: a wait that repeats the call once <run3> and the original jobs have ended makes a call beyond the first on the read at 0, three calls there, the bound's, then polls at 30 and reads at 60" \
  "$([ "$(fails_there "$([ "$(calls_in 0 30)" = 1 ] && echo true || echo false)")" = true ] \
    && [ "$(lines "$(script_calls | cut -d' ' -f1)")" = "0.000 5.000 10.000 60.000" ] && [ "$(lines "$(polls queued) | $(first_pages)")" = "30.000 | 0.000 60.000" ] \
    && echo true || echo false)"
fi

# r42b_lost_data <name>: R42b's work replaced twice, replacement 1's shard (4) running to 200 and
# the run's bound at 125. The read at 0 sees replacement 2 completed, so no later read rewrites its
# replacement-47500000231.json, which call 2, on the read at 60, removes: the state a read refused
# partway leaves.
r42b_lost_data() {
  gh_row "$1" "$T0"
  serve_recovery 'upto(-10) | test_ok | cancel("dispatch-browser / visual"; -250)' $((T0 - bound + 125))
  rep_work rep-browser-1.json 47500000202 "dispatch-browser / " 50 \
    'map(if .name == "dispatch-browser / visual" then ended("cancelled") elif .name == "dispatch-browser / shard (4)" then .completed_at = 400 else . end)'
  rep_work rep-browser-2.json 47500000232 "dispatch-browser / " 60
  before_plan '{work: "dispatch-browser", attempt: 1, at: ($t0 - 200)}, {work: "dispatch-browser", attempt: 2, at: ($t0 - 100)}' \
    '{"dispatch-browser": [{run: 47500000201, jobs: "rep-browser-1.json"}, {run: 47500000231, jobs: "rep-browser-2.json"}]}'
  echo replacement-47500000231.json > "$srv/replace-remove-2"
}
r42b_lost_held() {
  [ "$(lines "$(first_pages) | $(polls queued)")" = "0.000 60.000 120.000 | 30.000 90.000" ] \
    && [ "$(grep -c 'poll: unfinished: dispatch-browser / shard (4)' <<<"$wait_out")" = 2 ] && echo true || echo false
}
kept_runs_all_or_none=(ci-ok-merge-group.sh '    kept_runs "$tmp/kept-runs.json"'
  '    mapfile -t kept < <(jq -r --arg d "$state" '\''.[] | "\($d)/replacement-\(.id).json"'\'' "$state/replacements.json"); jq -s '\''.'\'' "${kept[@]}" < /dev/null > "$tmp/kept-runs.json" 2> /dev/null || echo '\''[]'\'' > "$tmp/kept-runs.json"')
if case_; then
echo "case R42b, R15b (+NC): replacement 2 has completed and its replacement-<id>.json is lost after the read at 0 while replacement 1's shard (4) runs: each poll still counts shard (4)"
r42b_lost_data r42b-lost
run_wait r42b-lost
check "R42b: replacement 2's file is gone and replacement 1's kept, the polls at 30 and 90 count shard (4) by its id, so no full read starts early, and the wait ends at the run's bound, 125" \
  "$([ "$(r42b_lost_held)" = true ] && [ ! -e "$mg/replacement-47500000231.json" ] && [ -s "$mg/replacement-47500000201.json" ] \
    && [ "$(off "$wait_end")" = 125.000 ] && echo true || echo false)"
r42b_lost_data r42b-lost-nc
run_wait --dir "$(mutant_copy "${kept_runs_all_or_none[@]}")" r42b-lost-nc
check "R42b NC: a poll that reads the kept runs' files all or none drops shard (4) with replacement 2's lost file and starts a full read at the poll at 90" \
  "$([ "$(fails_there "$(r42b_lost_held)")" = true ] && first_pages | grep -qx 90.000 && echo true || echo false)"
fi

# r42b_found_data <name> [<seconds a call of the script takes>] [<the run's creation>]
r42b_found_data() {
  gh_row "$1" "$T0"
  serve_recovery 'upto(-10) | test_ok | cancel("dispatch-browser / visual"; -20)' "${3:-$created}"
  [ -z "${2:-}" ] || echo "$2" > "$srv/replace-seconds"
  rep_work rep-browser-1.json 47500000212 "dispatch-browser / " 20 \
    'map(if .name == "dispatch-browser / visual" then .completed_at = 5 | ended("cancelled") elif .name == "dispatch-browser / shard (4)" then .completed_at = 100 | ended("failure") else . end)'
  rep_work rep-browser-2.json 47500000242 "dispatch-browser / " 5
  plan '{initial: {uploaded: true}, works: {"dispatch-browser": [{run: 47500000211, returns_id: false, listed_after: 10, jobs: "rep-browser-1.json"},
    {run: 47500000241, jobs: "rep-browser-2.json"}]}}'
  # 100 dispatches of the group's branch by a person, each newer than run 2, so it is on page 2.
  jq --arg branch "$group_branch" --arg head "$head" --argjson t0 "$T0" '.workflow_runs[0] as $r
    | [range(100) as $i | $r | .id = 47500000500 + $i | .actor.login = "monalisa" | .display_title = "CI" | .head_branch = $branch
       | .head_sha = $head | .event = "workflow_dispatch" | .status = "completed" | .conclusion = "success"
       | .created_at = ($t0 + 1 | todate) | .listed_from = ($t0 + 1)]' "$data/wfruns-dispatch-short.json" > "$srv/workflow-runs.json"
  front_of_queue
}
r42b_found_held() {
  grep -q 'keeps replacement run 47500000211 (work dispatch-browser, attempt 1), which no line names' <<<"$wait_out" \
    && [ "$(lines "$(first_pages)")" = "0.000 30.000 60.000 90.000 120.000" ] && echo true || echo false
}
holds_poll_on_counted=(ci-ok-merge-group.sh '       nori_only: (($open | length) > 0' '       nori_only: (false')
IFS= read -r -d '' first_list_page_only <<'SH' || true
mg_page1() { mg_read "$1, page 1" "$tmp/pages" gh api -i "$2&page=1"; mg_http "$tmp/pages"; jq -c "$3" "$tmp/pages.body" > "$4"; }; mg_page1 "the list of this group's replacement runs"
SH
list_page1=(ci-ok-merge-group.sh 'mg_pages "the list of this group'"'"'s replacement runs, page %s"' "${first_list_page_only%$'\n'}")
full_ref_branch=(ci-ok-merge-group.sh 'branch=${HEAD_REF#refs/heads/}&per_page=100' 'branch=${HEAD_REF}&per_page=100')
if case_; then
echo "case R42b (+NC): replacement 1 dispatched with no run id is found as run 2 on the list's second page and covered by replacement 2, which alone a line names"
r42b_found_data r42b-found
run_job r42b-found
check "R42b: the read at 0 dispatches replacement 1 with no run id; the poll at 30 starts a read at once, where the script finds it on its list and dispatches replacement 2" \
  "$([ "$(lines "$(dispatches)")" = "0.000 dispatch-browser 1 47500000211 pending 30.000 dispatch-browser 2 47500000241 id" ] \
    && [ "$(call_lines 1 | cut -f2- | sort -u)" = "replacing	pending" ] && [ "$(call_lines 2 | cut -f2- | sort -u)" = "replacing	47500000241" ] \
    && echo true || echo false)"
check "R42b: the wait reads both pages of the list on that read, finds run 2 on page 2, and logs that no line names it" \
  "$([ "$(lines "$(requests_by "$gh_agent" "/actions/workflows/ci.yaml/runs\\?event=workflow_dispatch&branch=$group_branch&per_page=100&page=[12]$" | awk '$1 == 30')")" = "30.000 30.000" ] \
    && [ "$(r42b_found_held)" = true ] && echo true || echo false)"
check "R42b: replacement 2 completes at 37 while run 2's shard runs: each poll starts a full read at once, the work waiting for a run dispatched with no run id, and the script says replacing" \
  "$([ "$(call_lines "$(call_at 90.000)" | cut -f2- | sort -u)" = "replacing	47500000241" ] && echo true || echo false)"
check "R42b: run 2's shard (4) fails at 100: the read at 120 gets no-replacement naming it, the verdict fails, and the hold runs" \
  "$(grep -q '^::error::dispatch-browser / binaries is a failure of this group: the group fails already: dispatch-browser / shard (4) of replacement run 47500000211 ended failure$' <<<"$wait_out" \
    && [ "$verdict_status" = 1 ] && [ "$hold_status" = 0 ] && echo true || echo false)"
r42b_found_data r42b-found-nc1
run_wait --dir "$(mutant_copy "${holds_poll_on_counted[@]}")" r42b-found-nc1
check "R42b NC: a wait that holds the poll on run 2's running shard, counted by its id, sleeps past the poll at 90" \
  "$([ "$(fails_there "$(r42b_found_held)")" = true ] && ! first_pages | grep -qx 90.000 && echo true || echo false)"
# A wait that misses run 2 takes replacement 2's replacing as stale once it completes at 37 and calls
# the script again on that read, to the bound of the header's calls on one full read, and so at the
# next 30-second read: so in each NC below a call takes 5 fake seconds and the run's bound is at 95,
# where the wait ends by itself. The requests and the calls share that simulated timeline; CI load
# supplies no part of a request's allotted time.
r42b_found_data r42b-found-nc2 5 $((T0 - bound + 95))
run_wait --dir "$(mutant_copy "${list_page1[@]}")" r42b-found-nc2
check "R42b NC: a wait that reads only page 1 of the list misses run 2" \
  "$([ "$(fails_there "$(r42b_found_held)")" = true ] && [ "$(off "$wait_end")" = 95.000 ] && echo true || echo false)"
r42b_found_data r42b-found-nc3 5 $((T0 - bound + 95))
run_wait --dir "$(mutant_copy "${full_ref_branch[@]}")" r42b-found-nc3
check "R42b NC: a wait that sends branch=refs/heads/... gets the empty list GitHub gives that form and misses run 2" \
  "$([ "$(fails_there "$(r42b_found_held)")" = true ] && [ "$(off "$wait_end")" = 95.000 ] && [ -n "$(requests_by "$gh_agent" 'branch=refs/heads/')" ] && echo true || echo false)"
found_runs_dropped=(ci-ok-merge-group.sh 'reduce $found[] as $f ($kept[0];' 'reduce [][] as $f ($kept[0];')
# As in nc2 and nc3, the stand-in timeout gives each call to 80 at least 15 fake seconds, a real
# second, before the bound cuts the calls.
r42b_found_data r42b-found-nc4 5 $((T0 - bound + 95))
run_wait --dir "$(mutant_copy "${found_runs_dropped[@]}")" r42b-found-nc4
check "R42b NC: a wait that tracks only the run ids lines name misses <run2>, takes <run3>'s replacing as stale once <run3> and the original jobs have ended, and makes the read at 60's three calls, the bound's, then sleeps to the poll at 90, until the run's bound" \
  "$([ "$(fails_there "$(r42b_found_held)")" = true ] && [ "$(off "$wait_end")" = 95.000 ] && grep -q "the run's 170-minute bound" "$mg/refused" \
    && [ "$(lines "$(script_calls | cut -d' ' -f1 | awk '$1 >= 60 && $1 < 90')")" = "60.000 65.000 70.000" ] && sleeps | grep -qx '75.000 90.000' \
    && echo true || echo false)"
fi

# The lines of read_calls the rows below mutate: the extra call's log line, written just before the
# call, and the line past the caps of the header's calls on one full read. The waits that break
# them: one that makes no call after the first (no_more_calls); one that sleeps a second before
# each extra call (sleep_before_extra); one that makes one call past the cap on each full read, a
# second extra call where the cap is one and a third where it is two (past_cap); and three that
# call on past the caps with no sleep: one that makes the further call in a new full read started
# at once (reads_at_once), one that makes it on the same read (calls_on), and a loop with no sleep
# and no bound (loop_no_sleep): a new full read at once once the one call for a work dispatched
# with no run id was made on the read, else a call on the same read.
read_calls_more='    more=$(calls_more "$more_calls")'
no_more_calls=(ci-ok-merge-group.sh "$read_calls_more" '    more=stop')
extra_call='        mg_log "full read $read_n calls ci-ok-replace.sh again, with no sleep: ${more#*: }"'
sleep_before_extra=(ci-ok-merge-group.sh "$extra_call"
  '        sleep 1; mg_log "full read $read_n calls ci-ok-replace.sh again, after a sleep: ${more#*: }"')
past_bound='      bound:*) mg_log "full read $read_n calls ci-ok-replace.sh no more: ${more#*: }"; break ;;'
past_cap=(ci-ok-merge-group.sh "$past_bound"
  '      bound:*) if [ "${past_read:-}" != "$read_n" ]; then past_read=$read_n; call_again; else break; fi ;;')
reads_at_once=(ci-ok-merge-group.sh "$past_bound"
  '      bound:*) mg_warn; full_read "started at once for a further call of ci-ok-replace.sh"; more_calls=0 ;;')
calls_on=(ci-ok-merge-group.sh "$past_bound" '      bound:*) more_calls=$((more_calls + 1)); call_again ;;')
loop_no_sleep=(ci-ok-merge-group.sh "$read_calls_more"
  '    local loop_extra=${loop_extra:-}; more=$(calls_more "$more_calls"); case $more in extra:*) loop_extra=yes ;; bound:*) if [ -n "$loop_extra" ]; then mg_warn; full_read "started at once for a further call of ci-ok-replace.sh"; loop_extra= more_calls=0; else call_again; fi; continue ;; esac')
# The caps are maxima: past the call due on a full read whose own reads show the run completed, a
# wait may make the further call a cap allows or leave the work to the next 30-second read. Two
# copies take that choice, and the rows that hold a cap run each as a positive control, which must
# pass the row's own predicate: one makes one call after the first for a stale `replacing <run id>`
# and stops there (stale_once), and one keeps a bound of one call after the extra call for a
# `replacing pending` answer, also once that call has learned the run's id (pending_extra_once),
# its flag local to one read_calls call.
stale_once=(ci-ok-merge-group.sh '      elif ($stale | length) > 0 then "again: replacing \($stale | join(", ")), whose run the wait reads completed"'
  '      elif ($stale | length) > 0 and $calls == 0 then "extra: replacing \($stale | join(", ")), whose run the wait reads completed"')
pending_extra_once=(ci-ok-merge-group.sh "$read_calls_more"
  '    local pending_extra=${pending_extra:-}; more=$(calls_more "$more_calls"); if [ "$more_calls" -eq 1 ] && [ "$pending_extra" = yes ] && [ "$more" != stop ]; then more="bound: the call for a work dispatched with no run id was made"; fi; [ "${more%%:*}" != extra ] || pending_extra=yes')
# capped_calls <from> <to>: the calls of the script that started at or after <from> and before
# <to> (offsets) are two or three, each starting where the one before it ended, so with no sleep
# between them: the first call of a full read, the extra call due on it, and at most one more.
capped_calls() {
  script_calls | awk -v a="$1" -v b="$2" '$1 >= a - 0.0005 && $1 < b - 0.0005 {
      if (n && ($1 - e > 0.0005 || e - $1 > 0.0005)) gap++
      n++; e = $2 }
    END { print (n >= 2 && n <= 3 && !gap) ? "true" : "false" }'
}
# answers_in <from> <to> <job name prefix>: the distinct answers, without the job-name field, that
# the calls of the script that started at or after <from> and before <to> gave the jobs whose names
# start with the prefix, one a line.
answers_in() {
  jq -r -s --argjson t0 "$T0" --argjson a "$1" --argjson b "$2" --arg p "$3" \
    '[.[] | select(.entry - $t0 >= $a - 0.0005 and .entry - $t0 < $b - 0.0005) | .lines[] | split("\t")
      | select(.[0] | startswith($p)) | .[1:] | join("\t")] | unique | .[]' "$srv/replace-calls"
}
# replaced_call <run id>: the number of the first call of the stand-in script that printed replaced
# naming that run.
replaced_call() {
  jq -r -s --arg id "$1" \
    'first(to_entries[] | select(any(.value.lines[]; split("\t") | .[1] == "replaced" and .[3] == $id)) | .key + 1)' "$srv/replace-calls"
}
# full_read_at <offset>: the number of the full read that starts at that offset, by first_pages.
full_read_at() { first_pages | awk -v t="$1" '$1 == t { print NR; exit }'; }

# R42c's run: dispatch-browser's replacement, run 47500000251, dispatched at -100, completes at 5,
# while this run's shard (3) (job 144781054449) runs until <end> and ends <conclusion>; merge, which
# needs shard and runs under !cancelled(), is created then, starts 10 s later and ends 60 s after it
# was created, as the recovery listing adds it. r42c_data <name> <end> <conclusion> [<the run's
# creation>] [<seconds each call of the script takes, one a call, the last repeated>]
r42c_data() {
  gh_row "$1" "$T0"
  serve_recovery "upto(-10) | test_ok | cancel(\"dispatch-browser / visual\"; -20)
    | edit(\"dispatch-browser / shard (3)\"; .runner_name = \"GitHub Actions 1001826301\" | .started_at = at(-100) | .completed_at = at($2) | .conclusion = \"$3\")
    | edit(\"dispatch-browser / merge\"; .created_at = at($2) | .started_at = at($2 + 10) | .completed_at = at($2 + 60)
      | .steps |= map(.started_at = at($2 + 10) | .completed_at = at($2 + 60)))" "${4:-$created}"
  [ -z "${5:-}" ] || printf '%s\n' $5 > "$srv/replace-seconds"
  rep_work rep-browser.json 47500000252 "dispatch-browser / " 103
  before_plan '{work: "dispatch-browser", attempt: 1, at: ($t0 - 100)}' \
    '{"dispatch-browser": [{run: 47500000251, jobs: "rep-browser.json", complete_after: 105}]}'
  front_of_queue
}
# r42c_held: R42c's second-40 case. The read at 60 sees the replacement completed while this run's
# merge runs: its calls, the first, the extra call due on it and at most one more (capped_calls),
# all answer replacing for every job of the work; the poll at 90 counts merge, and the read at 120
# is the first whose call answers replaced, with no sleep from its start.
r42c_held() {
  [ "$(capped_calls 60 90)" = true ] && [ "$(answers_in 60 90 'dispatch-browser / ')" = "replacing	47500000251" ] \
    && [ "$(lines "$(first_pages) | $(polls queued)")" = "0.000 60.000 120.000 | 30.000 90.000" ] \
    && [ "$(replaced_without_sleep 47500000251 120.000)" = true ] && echo true || echo false
}
if case_; then
echo "case R42c (+NC): the replacement completes while a job of the work in this run still runs: the lines stay replacing until that job, and the one it makes, have ended"
r42c_data r42c 40 success
run_job r42c
check "R42c: at 0 the script prints replacing for each job of the work, merge among them, never a bare dispatch-browser line, and the poll at 30 counts shard (3) by its id" \
  "$([ "$(call_lines 1 | cut -f2- | sort -u)" = "replacing	47500000251" ] && call_lines 1 | grep -q '^dispatch-browser / merge	' \
    && ! call_lines 1 | grep -q '^dispatch-browser	' && grep -q 'poll: unfinished: dispatch-browser / shard (3) in_progress' <<<"$wait_out" \
    && echo true || echo false)"
check "R42c (a): the read at 60 gets replacing while merge runs, the poll at 90 counts merge, and the read at 120 gets replaced success for every job of the work" \
  "$([ "$(lines "$(first_pages) | $(polls queued)")" = "0.000 60.000 120.000 | 30.000 90.000" ] \
    && [ "$(call_lines "$(call_at 120.000)" | grep -c '^dispatch-browser / \(shard (3)\|merge\)	replaced	success	47500000251$')" = 2 ] \
    && [ "$job_conclusion" = success ] && echo true || echo false)"
check "R42c (a): this run's merge ends at 100, the read at 120 is the first whose call answers replaced, and from its start through the reconcile step no sleep" \
  "$(replaced_without_sleep 47500000251 120.000)"
check "R35i: the read at 60 sees the replacement completed while this run's merge runs: its first call, the extra call due on it and at most one more, with no sleep between them, answer replacing for every job of the work, and the read at 120 decides" \
  "$(r42c_held)"
r42c_data r42c-alt 40 success
run_wait --dir "$(mutant_copy "${stale_once[@]}")" r42c-alt
check "R35i alternate: a wait that makes the extra call due at 60 and no further call holds the same, with two calls at 60" \
  "$([ "$(r42c_held)" = true ] && [ "$(calls_in 60 90)" = 2 ] && echo true || echo false)"
r42c_data r42c-nc2 40 success
run_wait --dir "$(mutant_copy "${past_cap[@]}")" r42c-nc2
check "R35i NC: a wait that calls past R1's bound on the read at 60 makes a fourth call there, while the script still answers replacing" \
  "$([ "$(fails_there "$(r42c_held)")" = true ] && [ "$(calls_in 60 90)" = 4 ] \
    && [ "$(answers_in 60 90 'dispatch-browser / ')" = "replacing	47500000251" ] && echo true || echo false)"
r42c_data r42c-nc3 40 success
run_wait --dir "$(mutant_copy "${no_more_calls[@]}")" r42c-nc3
check "R35i NC: a wait that suppresses the extra call due at 60, once its own read shows the replacement completed, makes one call there" \
  "$([ "$(fails_there "$(r42c_held)")" = true ] && [ "$(calls_in 60 90)" = 1 ] && [ "$(replaced_read 47500000251)" = 120.000 ] \
    && echo true || echo false)"
r42c_data r42c-b 40 failure
run_job r42c-b
check "R42c (b): shard (3) fails at 40: the read at 60, while merge runs, gets no-replacement naming it for each ended job of the work and no line for merge, and the hold runs" \
  "$([ "$(off "$wait_end")" = 60.000 ] && ! call_lines 2 | grep -q '^dispatch-browser / merge	' \
    && [ "$(call_lines 2 | cut -f2- | sort -u)" = "no-replacement	the group fails already: dispatch-browser / shard (3) failed" ] \
    && [ "$verdict_status" = 1 ] && [ "$hold_status" = 0 ] && echo true || echo false)"
r42c_data r42c-70 70 success
run_job r42c-70
check "R42c: shard (3) ends at 70 instead: merge, created at 70, is found by name by the poll at 90, which starts a full read at once that lists it" \
  "$(grep -q 'poll: full: dispatch-browser / merge, not listed by the last full read' <<<"$wait_out" \
    && [ "$(lines "$(first_pages)")" = "0.000 60.000 90.000 120.000 150.000" ] && echo true || echo false)"
check "R42c: merge ends at 130, the read at 120 still gets replacing, and the read the poll at 150 starts, the first whose call answers replaced, decides as (a), with no sleep from its start" \
  "$([ "$(call_lines "$(call_at 150.000)" | grep -c '	replaced	success	47500000251$')" -ge 2 ] && [ "$job_conclusion" = success ] \
    && [ "$(replaced_without_sleep 47500000251 150.000)" = true ] && echo true || echo false)"
r42c_data r42c-70f 70 failure
run_job r42c-70f
check "R42c: with shard (3) failed at 70, the read the poll at 90 starts decides as (b)" \
  "$([ "$(off "$wait_end")" = 90.000 ] && grep -q '^::error::.* is a failure of this group: the group fails already: dispatch-browser / shard (3) failed$' <<<"$wait_out" \
    && [ "$verdict_status" = 1 ] && echo true || echo false)"
r42c_data r42c-nc 70 failure
run_job --dir "$(chain_copy "${ends_work_on_jobs[@]}")" r42c-nc
check "R42c NC: a wait that ends the work at its replacement's end, without the script's lines, concludes at 60 while shard (3) runs, and passes case (b)" \
  "$([ "$(off "$wait_end")" = 60.000 ] && [ "$job_conclusion" = success ] && echo true || echo false)"
fi

# rep_done <file> <first id> [<jq edit>]: a replacement of test that has completed by T0 - 20:
# its changes and its test / test, success, and its own ci-ok, then the edit.
rep_done() {
  template "$1" "$data/jobs-$run_id-recovery.json" \
    "[job(\$id; \"changes\"; 0; 1; 5), (job(\$id + 1; \"test / test\"; 5; 6; 60) | ended(\"success\")),
      (job(\$id + 2; \"ci-ok\"; 60; 61; 70) | ended(\"success\"))] | ${3:-.}" --argjson id "$2"
}
judges_owed_only=('        changes = next((j for j in jobs if j["name"] == "changes"), None)' '        changes = {"conclusion": "success"}')
not_cancelled_read=('        if run.get("conclusion") == "cancelled":' '        if False:')
# done_data <name> <template edit> <run conclusion or "">: a run whose replacement of test, run
# 47500000261, completed at T0 - 20.
done_data() {
  gh_row "$1" "$T0"
  serve_recovery 'upto(-10) | cancel("test / test"; -50)'
  rep_done rep-test.json 47500000262 "$2"
  before_plan '{work: "test", attempt: 1, at: ($t0 - 100)}' \
    "{test: [{run: 47500000261, jobs: \"rep-test.json\", complete_after: 80$([ -z "$3" ] || echo ", conclusion: \"$3\"")}]}"
  front_of_queue
}
# done_failed <cause>: the first read got no-replacement with that cause, the verdict failed and the
# hold ran.
done_failed() {
  [ "$(off "$wait_end")" = 0.000 ] && grep -q "^::error::test / test is a failure of this group: $1\$" <<<"$wait_out" \
    && [ "$verdict_status" = 1 ] && [ "$hold_status" = 0 ] && echo true || echo false
}
if case_; then
echo "case R42d (+NC): the replacement completed with its own jobs green and its run cancelled: no-replacement"
done_data r42d 'map(if .name == "ci-ok" then ended("cancelled") else . end)' cancelled
run_job r42d
check "R42d: the script answers no-replacement, replacement run 47500000261 was cancelled, the verdict fails naming it, and the hold runs" \
  "$(done_failed 'replacement run 47500000261 was cancelled')"
done_data r42d-nc 'map(if .name == "ci-ok" then ended("cancelled") else . end)' cancelled
stand_in_copy "${not_cancelled_read[@]}" > "$srv/replace-stand-in"
run_job r42d-nc
check "R42d NC: a stand-in that ignores the replacement run's own cancelled conclusion answers replaced success and the verdict passes" \
  "$(is "$job_conclusion" success)"
fi
if case_; then
echo "case R42e (+NC): the replacement completed with its test / test green and its own changes skipped, or no changes: no-replacement naming changes"
done_data r42e 'map(if .name == "changes" then ended("skipped") else . end)' ''
run_job r42e
check "R42e: changes skipped: no-replacement, replacement run 47500000261: changes ended skipped, the verdict fails, and the hold runs" \
  "$(done_failed 'replacement run 47500000261: changes ended skipped')"
done_data r42e-none 'map(select(.name != "changes"))' ''
run_job r42e-none
check "R42e: no changes: no-replacement, replacement run 47500000261 has no changes job, the verdict fails, and the hold runs" \
  "$(done_failed 'replacement run 47500000261 has no changes job')"
for case in skipped none; do
  if [ "$case" = skipped ]; then
    done_data "r42e-nc-$case" 'map(if .name == "changes" then ended("skipped") else . end)' ''
  else
    done_data "r42e-nc-$case" 'map(select(.name != "changes"))' ''
  fi
  stand_in_copy "${judges_owed_only[@]}" > "$srv/replace-stand-in"
  run_job "r42e-nc-$case"
  check "R42e NC: a stand-in that judges only the owed jobs answers replaced success where changes is $case, and the verdict passes" \
    "$(is "$job_conclusion" success)"
done
fi

if case_; then
echo "case R46 (+NC): no-replacement while the replacement still runs ends the wait on that read, before any read of the replacements"
r46_data() {
  gh_row "$1" "$T0"
  serve_recovery 'upto(-10) | cancel("test / test"; -50) | runs("lint / lint"; -100; 45) | edit("lint / lint"; .conclusion = "failure")'
  rep_test rep-test.json 300
  before_plan '{work: "test", attempt: 1, at: ($t0 - 100)}' '{test: [{run: 47500000271, jobs: "rep-test.json"}]}'
  rules '[{route: "/attempts/1/jobs\\?", from: ($t0 + 50), answer: "502"}]'
  front_of_queue
}
r46_held() {
  [ "$(off "$wait_end")" = 60.000 ] && [ ! -e "$mg/refused" ] \
    && grep -q '^::error::test / test is a failure of this group: the group fails already: lint / lint failed$' <<<"$wait_out" && echo true || echo false
}
replacements_before_failure=(ci-ok-merge-group.sh '  if [ "$read_state" = failed ]; then' '  [ "$read_state" != failed ] || replacements_read; if [ "$read_state" = failed ]; then')
r46_data r46
run_job r46
check "R46: lint fails at 45: the read at 60 gets no-replacement naming it, the wait ends there (exit case 3), the verdict fails, and the hold runs" \
  "$([ "$(r46_held)" = true ] && [ "$verdict_status" = 1 ] && [ "$hold_status" = 0 ] && echo true || echo false)"
check "R46: the request log holds no run-list or attempt-1 request of the wait after that call" \
  "$(is "$(requests_by "$gh_agent" '/actions/workflows/ci.yaml/runs|/attempts/1' | awk '$1 >= 60')" "")"
r46_data r46-nc
run_wait --dir "$(mutant_copy "${replacements_before_failure[@]}")" r46-nc
check "R46 NC: a wait that reads the replacements before applying no-replacement fails naming the refused page instead of the cause" \
  "$([ "$(fails_there "$(r46_held)")" = true ] && grep -q "the jobs of replacement run 47500000271's attempt 1, page 1" "$mg/refused" && echo true || echo false)"
fi

if case_; then
echo "case R15b (+NC): page 2 of the replacement's attempt-1 jobs refused at every attempt fails the verdict on that read"
r15b_data() {
  gh_row "$1" "$T0"
  serve_recovery 'upto(-10) | cancel("test / test"; -50)' "${2:-$created}"
  rep_page2 rep-test.json 47500000282 300
  before_plan '{work: "test", attempt: 1, at: ($t0 - 100)}' '{test: [{run: 47500000281, jobs: "rep-test.json"}]}'
  rules '[{route: "/actions/runs/47500000281/attempts/1/jobs\\?.*[?&]page=2$", agent: "^GitHub CLI", answer: "502"}]'
  front_of_queue
}
r15b_held() { [ "$(cat "$mg/refused" 2> /dev/null)" = "the jobs of replacement run 47500000281's attempt 1, page 2" ] && echo true || echo false; }
IFS= read -r -d '' refused_page_waits <<'SH' || true
mg_soft() { gh_read gh api --paginate "$2" --jq "$3" > "$4" || : > "$4"; }; mg_soft "the jobs of replacement run $id's attempt 1"
SH
attempt_jobs_soft=(ci-ok-merge-group.sh 'mg_pages "the jobs of replacement run $id'"'"'s attempt 1, page %s"' "${refused_page_waits%$'\n'}")
r15b_data r15b
run_job r15b
check "R15b: one call of the script on that read, three requests of page 2 by the wait, and refused names the page" \
  "$([ "$(wc -l < "$srv/replace-calls")" = 1 ] && [ "$(requests_by "$gh_agent" '/attempts/1/jobs\?per_page=100&page=2$' | wc -l)" = 3 ] \
    && [ "$(r15b_held)" = true ] && echo true || echo false)"
check "R15b: the verdict fails naming the refused page, and the hold runs" \
  "$(grep -q "^::error::this verdict fails without judging the jobs, because the wait did not see this run through: the jobs of replacement run 47500000281's attempt 1, page 2$" <<<"$verdict_out" \
    && [ "$hold_status" = 0 ] && echo true || echo false)"
r15b_data r15b-nc $((T0 - bound + 65))
run_wait --dir "$(mutant_copy "${attempt_jobs_soft[@]}")" r15b-nc
check "R15b NC: a wait that treats the refused replacement page as a job still unfinished keeps waiting, to the run's bound" \
  "$([ "$(fails_there "$(r15b_held)")" = true ] && grep -q "the run's 170-minute bound" "$mg/refused" && echo true || echo false)"
fi

# --- The replacement's changes outputs, and the calls on one full read (run 47251097814) ---
# The rows below replace the work changes, the group's whole required work, or the work test,
# daemon-go or dispatch-browser, with runs of the stand-in script's plan. Where a row has the
# stand-in script's reads of GitHub trail the wait's, a rule's lag gives them the answer GitHub
# would have given that many fake seconds before, as one of GitHub's answers can trail another's;
# where it has them trail by the time a call takes, a run is listed, or completes, inside the call.

# changes_lost [<listing program>] [<s>]: run 47251097814 with its changes cancelled from outside at
# -50 and every other job ended by <s> (-10 by default), then the program; its own changes-outputs
# artifact 900011 holds test "false", so a NEEDS that selects test read no outputs of this run.
changes_lost() {
  serve_recovery "upto(${2:--10}) | cancel(\"changes\"; -50)${1:+ | $1}"
  outputs_zip 900011 '.test = "false"'
}
# outputs_zip <artifact id> <jq edit>: that artifact's zip on the stand-in GitHub: run 47251097814's
# changes-outputs.json (above), edited, zipped as changes-outputs.zip is built.
outputs_zip() {
  local z
  z=$(mktemp -d "$work/zip.XXXXXX")
  jq "$2" "$work/outputs-47251/changes-outputs.json" > "$z/changes-outputs.json"
  (cd "$z" && python3 -m zipfile -c "$srv/zip-$1.zip" changes-outputs.json)
}
# rep_changes <file> <first id> <test / test's end> [<changes' end>]: the template of a replacement
# of the work changes: its changes, 0 to <changes' end> (5 by default), and its test / test, 5 to
# <end>, both ended success.
rep_changes() {
  template "$1" "$data/jobs-$run_id-recovery.json" \
    '[(job($id; "changes"; 0; 1; $c) | ended("success")), (job($id + 1; "test / test"; 5; 6; $e) | ended("success"))]' \
    --argjson id "$2" --argjson e "$3" --argjson c "${4:-5}"
}
# changes_plan <run> <artifact> [<attempt fields>]: the plan of a replacement of changes, run <run>,
# dispatched at -100 from rep-changes.json, the record uploaded, its changes-outputs artifact
# <artifact> created 3 s after the dispatch, while its changes ran, holding test "true".
changes_plan() {
  before_plan '{work: "changes", attempt: 1, at: ($t0 - 100)}' \
    "{changes: [{run: $1, jobs: \"rep-changes.json\", artifacts: [{id: $2, created_after: 3}]${3:+, $3}}]}"
  outputs_zip "$2" '.test = "true"'
}
# listed_before <n>: a jobs page of this run comes in the request log after call <n> - 1 of the
# script ended and before the first request of call <n>.
listed_before() {
  local prev entry
  prev=$(script_calls | sed -n "$(($1 - 1))p" | cut -d' ' -f2)
  entry=$(script_calls | sed -n "$1p" | cut -d' ' -f1)
  awk -F'\t' -v t0="$T0" -v from="$prev" -v at="$entry" -v run="$run_id" '
    !s && $1 - t0 >= at - 0.0005 && $5 ~ /ci-ok-replace-stand-in/ { s = NR }
    !j && $1 - t0 >= from - 0.0005 && index($3, "/actions/runs/" run "/jobs?") { j = NR }
    END { print (j && s && j < s) ? "true" : "false" }' "$srv/log"
}

# R35's run: the replacement of changes, run 47500000401, dispatched at -100 with its run id, its
# changes ended at -95 and its test / test running until 31, when the run completes, on R11's clock:
# a first listing of 120 jobs, four pages of 5 fake seconds each, 1 s for each call of the script and
# for ci-ok.sh, and 5 s for the reconcile step's list read.
r35_data() {
  gh_row "$1" "$T0"
  changes_lost 'pad(20)'
  rep_changes rep-changes.json 47500000402 131
  changes_plan 47500000401 900401 'complete_after: 131'
  rules "[{route: \"/actions/runs/$run_id/jobs\\\\?\", latency: 5}, $chain_rules]"
  echo 1 > "$srv/replace-seconds"
  chain_costs
}
r35_held() { [ "$(requests '/artifacts|/zip$' | awk '$1 > 31' | wc -l)" = 0 ] && echo true || echo false; }
prefetch_off=(ci-ok-merge-group.sh '  [ -f "$state/replacements.json" ] || return 0' '  return 0')
if case_; then
echo "case R35 (+NC): the replacement of changes completes at 31 on R11's clock: its outputs are read when its changes ends, and no sleep follows the read whose call first answers replaced"
r35_data r35
run_job r35
check "R35: the read at 0 gets changes replacing <run2>, its call reading <run2> through the stand-in GitHub, and lists and downloads <run2>'s outputs at 21, its changes ended" \
  "$([ "$(call_lines 1 | grep '^changes	')" = "changes	replacing	47500000401" ] \
    && [ -n "$(requests_by 'ci-ok-replace-stand-in' '/actions/runs/47500000401/attempts/1/jobs\?')" ] \
    && [ "$(lines "$(requests '/actions/runs/47500000401/artifacts|/actions/artifacts/900401/zip$')")" = "21.000 21.000" ] && echo true || echo false)"
check "R35: the read at 60 gets replaced success for changes and test / test, NEEDS takes <run2>'s outputs, and the job concludes success" \
  "$([ "$(call_lines 2 | grep -c '	replaced	success	47500000401$')" = 2 ] \
    && [ "$(needs_is '.changes.result == "success" and .changes.outputs.test == "true" and .test.result == "success"')" = true ] \
    && [ "$verdict_status" = 0 ] && [ "$job_conclusion" = success ] && echo true || echo false)"
check "R35: no artifact request after the completion at 31; the read at 60 is the first whose call answers replaced, and from its start through the reconcile step no sleep" \
  "$([ "$(r35_held)" = true ] && [ "$(replaced_without_sleep 47500000401 60.000)" = true ] && echo true || echo false)"
check "R35: the chain ends at 87, its whole time its sleeps, latencies, script calls and ci-ok.sh's 1 s" \
  "$([ "$(off "$job_end")" = 87.000 ] && whole_time "$T0" "$job_end")"
r35_data r35-nc
run_job --dir "$(chain_copy "${prefetch_off[@]}")" r35-nc
check "R35 NC: a wait that reads the artifact only after replaced records an artifact request after the completion, at 81" \
  "$([ "$(fails_there "$(r35_held)")" = true ] && [ "$(requests '/zip$')" = 81.000 ] && echo true || echo false)"
fi

if case_; then
echo "case R35b: a replacement of the whole work, its run completing at 85, on a four-page listing: no sleep follows the read whose call first answers replaced"
gh_row r35b "$T0"
changes_lost 'pad(20)'
template rep-changes.json "$data/jobs-$run_id-recovery.json" \
  '[job($id; "changes"; 0; 1; 5) | ended("success")] + ([.[] | select(.name != "changes")] | to_entries
    | map(.key as $k | .value | .id = $id + 1 + $k | .created_at = 5 | .started_at = 6 | .completed_at = 183
          | .steps |= map(.started_at = 6 | .completed_at = 183) | ended(if .conclusion == "skipped" then "skipped" else "success" end)))' \
  --argjson id 47500000412
changes_plan 47500000411 900411
rules "[{route: \"/actions/runs/$run_id/jobs\\\\?\", latency: 5}, $chain_rules]"
echo 1 > "$srv/replace-seconds"
chain_costs
run_job r35b
check "R35b: full reads at 0, 60 and 90, polls at 30 and 90; the read at 60 still gets replacing, and the read the poll at 90 starts gets replaced for every job of the work" \
  "$([ "$(lines "$(first_pages) | $(polls queued)")" = "0.000 60.000 90.000 | 30.000 90.000" ] \
    && [ "$(call_lines 2 | grep '^changes	')" = "changes	replacing	47500000411" ] && [ "$(call_lines 3 | grep -c '	replaced	')" -gt 50 ] \
    && echo true || echo false)"
check "R35b: the run completes at 85, the read the poll at 90 starts is the first whose call answers replaced, and from its start through the reconcile step no sleep" \
  "$(replaced_without_sleep 47500000411 90.000)"
check "R35b: the chain's whole time is its sleeps, latencies, script calls and ci-ok.sh's 1 s, and the job concludes success" \
  "$([ "$job_conclusion" = success ] && whole_time "$T0" "$job_end")"
fi

# R35c's run: the replacement of changes, run 47500000421, dispatched at -100 with no run id, on the
# run list from 2, its test / test ending at -1 and its run completing at 1.
r35c_data() {
  gh_row "$1" "$T0"
  changes_lost
  rep_changes rep-changes.json 47500000422 99
  changes_plan 47500000421 900421 'returns_id: false, listed_after: 102, complete_after: 101'
}
r35c_held() { [ "$(lines "$(first_pages)")" = "0.000 30.000" ] && [ "$(off "$wait_end")" = 30.000 ] && echo true || echo false; }
pending_waits=(ci-ok-merge-group.sh '        "full: a work waits for a replacement dispatched with no run id, and no other judged job is unfinished"'
  '        "unfinished: a work waits for a replacement dispatched with no run id"')
if case_; then
echo "case R35c, S15b, N3b (+NC): changes' replacement dispatched with no run id completes at 1: the read the poll at 30 starts gets replaced, and reads its outputs then"
r35c_data r35c
run_job r35c
check "R35c, N3b: the read at 0 gets changes replacing pending, the list shows no replacement run, and the poll at 30, both pages empty, starts the read at once" \
  "$([ "$(call_lines 1 | grep '^changes	')" = "changes	replacing	pending" ] && [ "$(r35c_held)" = true ] \
    && [ "$(lines "$(polls queued) | $(polls in_progress)")" = "30.000 | 30.000" ] && echo true || echo false)"
check "R35c, S15b: the read at 30 gets changes replaced success <run2>, reads <run2>'s attempt 1, lists and downloads its outputs, logs that read, and no sleep follows" \
  "$([ "$(call_lines 2 | grep '^changes	')" = "changes	replaced	success	47500000421" ] \
    && [ "$(lines "$(requests_by "$gh_agent" '/actions/runs/47500000421/attempts/1$|/actions/runs/47500000421/artifacts|/actions/artifacts/900421/zip$')")" = "30.000 30.000 30.000" ] \
    && [ "$(sleeps | awk '$1 >= 30' | wc -l)" = 0 ] && grep -q 'were not read ahead: full read 2 read them in 0.000 s' <<<"$wait_out" \
    && echo true || echo false)"
check "R35c: the log names the read at 30, the first whose call answers replaced, as <run2>'s end for the 30-second bound, and beside it, starting no bound, its dispatch with no run id, that read as the first to name it and the first own read to show it completed, and its completion at 1" \
  "$([ "$(replaced_read 47500000421)" = 30.000 ] && [ "$(bound_logged 47500000421 2)" = true ] \
    && grep -qF '; beside it, starting no bound: its dispatch returned no run id; first named by ci-ok-replace.sh on full read 2 (t0+30.000 s), by the call at t0+30.000 s; first shown completed by the wait'\''s own read on full read 2 (t0+30.000 s); GitHub gives its completion as 2026-12-04T02:55:58Z (t0+1.000 s);' <<<"$(run_log 47500000421)" \
    && echo true || echo false)"
check "N3b: the verdict judges test selected by <run2>'s outputs, never reading this run's artifact, and passes" \
  "$([ -z "$(requests "/actions/runs/$run_id/artifacts")" ] && [ "$(needs_is '.changes.outputs.test == "true" and .test.result == "success"')" = true ] \
    && [ "$verdict_status" = 0 ] && [ "$job_conclusion" = success ] && echo true || echo false)"
r35c_data r35c-nc
run_wait --dir "$(mutant_copy "${pending_waits[@]}")" r35c-nc
check "R35c NC: a wait that starts no full read early while a job is replacing pending sleeps to 60" \
  "$([ "$(fails_there "$(r35c_held)")" = true ] && first_pages | grep -qx 60.000 && echo true || echo false)"
fi
names_any_suite=(ci-ok-merge-group.sh '    | if $sets.nori_only then'
  '    | if any($runs[]; .name as $n | $sets.judged | index([$n])) then "unfinished: a check run named as a judged job" elif $sets.nori_only then')
# other_suite_changes: a check run named changes of a suite the wait does not know, running.
other_suite_changes() {
  jq '[.body.check_runs[] | select(.name == "changes")][0] | [.id = 880500 | .status = "in_progress" | .conclusion = null | .check_suite.id = 999999]' \
    "$data/commit-check-runs-29e7d6fb7b509fc2a441f8d99cca60cb925b9554-queued-1.json" > "$srv/check-runs-extra.json"
}
if case_; then
echo "case R35c (+NC): the same with a running check run named changes of a suite the wait does not know"
r35c_data r35c-other
other_suite_changes
run_wait r35c-other
check "R35c: the poll at 30 holds the other suite's running changes, and the full read still starts at 30" \
  "$([ "$(r35c_held)" = true ] && grep -q -l '"id":880500,' "$mg/poll/"* && echo true || echo false)"
r35c_data r35c-other-nc
other_suite_changes
run_wait --dir "$(mutant_copy "${names_any_suite[@]}")" r35c-other-nc
check "R35c NC: a poll that counts a judged job's name in a suite it does not know sleeps to 60" \
  "$([ "$(fails_there "$(r35c_held)")" = true ] && first_pages | grep -qx 60.000 && echo true || echo false)"
fi

# R35c's lag case: the wait starts at -30, so full reads fall at -30, 30 and 90 and polls at 0 and
# 60; the replacement, dispatched with no run id, completes at 1, and the run list first shows it at
# 60.
r35c_lag_data() {
  gh_row "$1" $((T0 - 30))
  changes_lost '' -40
  rep_changes rep-changes.json 47500000432 99
  changes_plan 47500000431 900431 'returns_id: false, listed_after: 160, complete_after: 101'
}
r35c_lag_held() {
  [ "$(lines "$(first_pages) | $(polls queued)")" = "-30.000 0.000 30.000 60.000 | 0.000 60.000" ] && [ "$(off "$wait_end")" = 60.000 ] \
    && [ "$(sleeps | awk '$1 >= 60' | wc -l)" = 0 ] && echo true || echo false
}
if case_; then
echo "case R35c (+NC): the lag case: each poll starts a full read while the work waits for a run the list does not show, and the read at 60 decides"
r35c_lag_data r35c-lag
run_wait r35c-lag
check "R35c: the polls at 0 and 60 each start a full read; the list first shows <run2>, completed at 1, at the read at 60, which gets replaced, reads its outputs and ends, no sleep after its start" \
  "$([ "$(r35c_lag_held)" = true ] && [ "$(call_lines "$(call_at 60.000)" | grep '^changes	')" = "changes	replaced	success	47500000431" ] \
    && [ "$(lines "$(requests '/actions/artifacts/900431/zip$')")" = 60.000 ] && echo true || echo false)"
check "R35c: the log names the read at 60 (t0+90), the first whose call answers replaced, as the run's end for the 30-second bound, and its completion at 1 (t0+31) beside it, starting no bound" \
  "$([ "$(replaced_read 47500000431)" = 60.000 ] && [ "$(bound_logged 47500000431 4)" = true ] \
    && grep -qF '; first shown completed by the wait'\''s own read on full read 4 (t0+90.000 s); GitHub gives its completion as 2026-12-04T02:55:58Z (t0+31.000 s);' <<<"$(run_log 47500000431)" \
    && echo true || echo false)"
r35c_lag_data r35c-lag-nc
run_wait --dir "$(mutant_copy "${pending_waits[@]}")" r35c-lag-nc
check "R35c NC: a wait that sleeps to its grid time while a work is pending and nothing else is unfinished sleeps from 60 to 90, past that read" \
  "$([ "$(fails_there "$(r35c_lag_held)")" = true ] && sleeps | grep -qx '60.000 90.000' && echo true || echo false)"
fi

if case_; then
echo "case R35d, S15b: run 42's changes runs at the read at 0, and it and the whole run end before the next, which gets replaced and reads its outputs then"
gh_row r35d "$T0"
changes_lost
template rep-changes.json "$data/jobs-$run_id-recovery.json" \
  '[(job($id; "changes"; 0; 1; 105) | ended("success")), (job($id + 1; "test / test"; 5; 6; 108) | ended("success"))]' --argjson id 47500000442
changes_plan 47500000441 900441 'complete_after: 110'
run_wait r35d
check "R35d: the read at 0 gets changes replacing 42 while its changes runs, and reads no artifact" \
  "$([ "$(call_lines 1 | grep '^changes	')" = "changes	replacing	47500000441" ] && [ -z "$(requests '/artifacts|/zip$' | awk '$1 < 30')" ] \
    && echo true || echo false)"
check "S15b, R35d: the read the empty poll at 30 starts gets replaced, reads 42's attempt-1 jobs again and its outputs, with no sleep before, never this run's, and ends" \
  "$([ "$(call_lines 2 | grep '^changes	')" = "changes	replaced	success	47500000441" ] \
    && [ "$(lines "$(requests_by "$gh_agent" '/actions/runs/47500000441/attempts/1/jobs\?')")" = "0.000 30.000" ] \
    && [ "$(lines "$(requests '/artifacts|/zip$')")" = "30.000 30.000" ] && [ -z "$(requests "/actions/runs/$run_id/artifacts")" ] \
    && [ "$(off "$wait_end")" = 30.000 ] && echo true || echo false)"
check "R35d: NEEDS judges with 42's outputs, not this run's; 42 completes at 10, the read at 30 is the first whose call answers replaced, and the wait ends on it with no sleep from its start" \
  "$([ "$(needs_is '.changes.outputs.test == "true"')" = true ] && [ "$(replaced_without_sleep 47500000441 30.000)" = true ] \
    && echo true || echo false)"
fi

# R35e's run: the replacement of changes, run 47500000451, dispatched at -100 with no run id, its
# changes ended at -95 and its test / test running until 40, its run completing at 42; on the run
# list from 0.5, inside the first call, so the wait's list shows it at once, while the stand-in
# script's list read trails by 59.5 s and shows it first at 60.
r35e_data() {
  gh_row "$1" "$T0"
  changes_lost
  rep_changes rep-changes.json 47500000452 140
  changes_plan 47500000451 900451 'returns_id: false, listed_after: 100.5'
  rules '[{route: "/actions/workflows/ci.yaml/runs", agent: "ci-ok-replace-stand-in", lag: 59.5}]'
  echo 1 > "$srv/replace-seconds"
}
r35e_held() { [ "$(lines "$(requests '/zip$')")" = 1.000 ] && echo true || echo false; }
r35e_poll_held() { first_pages | grep -qx 30.000 && echo true || echo false; }
prefetch_named_only=(ci-ok-merge-group.sh 'select(.work == "changes")' 'select(.work == "changes" and .named)')
if case_; then
echo "case R35e, S6b (+NC): the wait's list shows the replacement with its changes ended while the script still says pending: its outputs are read then, and reused"
r35e_data r35e
run_wait r35e
check "R35e: the reads at 0 and 30 get changes replacing pending and the read at 60 replaced success <run2>" \
  "$([ "$(lines "$(call_lines 1 | grep '^changes	'; call_lines 2 | grep '^changes	'; call_lines 3 | grep '^changes	')")" \
    = "$(lines "$(printf 'changes\treplacing\tpending\nchanges\treplacing\tpending\nchanges\treplaced\tsuccess\t47500000451')")" ] && echo true || echo false)"
check "R35e: the read at 0 keeps <run2> off the list and downloads its outputs at 1; the read at 60 reuses them: one download in all, and NEEDS carries them" \
  "$([ "$(r35e_held)" = true ] && grep -q 'keeps replacement run 47500000451 (work changes, attempt 1), which no line names' <<<"$wait_out" \
    && [ "$(needs_is '.changes.outputs.test == "true"')" = true ] && echo true || echo false)"
check "S6b, R35c: the poll at 30 holds <run2>'s running test / test, which the wait counts by its id, and starts a full read at once, the work waiting for a run dispatched with no run id" \
  "$([ "$(r35e_poll_held)" = true ] && grep -q 'poll: full: a work waits for a replacement dispatched with no run id' <<<"$wait_out" \
    && as_of "$srv/jobs-47500000451-attempt1.json" $((T0 + 30)) "$work/r35e-30.json" \
    && jq -e '.[] | select(.name == "test / test") | .status == "in_progress"' "$work/r35e-30.json" > /dev/null \
    && grep -q -l "\"id\":$(jq '.[] | select(.name == "test / test") | .id' "$work/r35e-30.json")," "$mg/poll/"* \
    && echo true || echo false)"
r35e_data r35e-nc
run_wait --dir "$(mutant_copy "${prefetch_named_only[@]}")" r35e-nc
check "R35e NC: a wait that reads ahead only the outputs of a run a line names downloads them on the replaced line, at 61, after the run's end" \
  "$([ "$(fails_there "$(r35e_held)")" = true ] && [ "$(lines "$(requests '/zip$')")" = 61.000 ] && echo true || echo false)"
r35e_data r35e-nc2
run_wait --dir "$(mutant_copy "${holds_poll_on_counted[@]}")" r35e-nc2
check "S6b NC: a poll that counts the pending replacement's running check run by its id sleeps to 60" \
  "$([ "$(fails_there "$(r35e_poll_held)")" = true ] && first_pages | grep -qx 60.000 && echo true || echo false)"
fi

# own_attempt_trigger <run id> <n> <read offsets>: the wait's own attempts/1 reads came at exactly
# those offsets (space-separated), the state keeps the run completed from the last, and full read
# <n> called the script again for a line's `replacing <run id>` whose run the wait reads completed:
# the trigger of the calls on a read for a run a line names.
own_attempt_trigger() {
  [ "$(lines "$(requests_by "$gh_agent" "/actions/runs/$1/attempts/1\$")")" = "$3" ] \
    && [ "$(jq -r .status "$mg/replacement-$1.json" 2> /dev/null)" = completed ] \
    && grep -q "full read $2 calls ci-ok-replace.sh again, with no sleep: replacing $1, whose run the wait reads completed" <<<"$wait_out" && echo true || echo false
}

# R35h's runs: the replacement of changes, run 47500000461, dispatched at -100 with no run id, its
# test / test ending at 48, the attempt's fields given; each call of the script takes 1 s.
r35h_data() {
  gh_row "$1" "$T0"
  changes_lost
  rep_changes rep-changes.json 47500000462 148
  changes_plan 47500000461 900461 "returns_id: false, $2"
  echo 1 > "$srv/replace-seconds"
}
r35h_held() { [ "$(calls_in 60 62)" = 2 ] && [ "$(off "$wait_end")" = 62.000 ] && [ "$(replaced_without_sleep 47500000461 60.000)" = true ] && echo true || echo false; }
if case_; then
echo "case R35h (+NC): at the read at 60 the script's list omits the completed replacement and the wait's, after the call, shows it: one call more, on that read"
r35h_data r35h 'listed_after: 160.5, complete_after: 150'
run_wait r35h
check "R35h: the call at 60 says pending, the wait's list at 61 shows <run2> completed, the call at 61 gets replaced, and the wait ends on that read with no sleep after its start" \
  "$([ "$(r35h_held)" = true ] && [ "$(call_lines "$(call_at 60.000)" | grep '^changes	')" = "changes	replacing	pending" ] \
    && [ "$(call_lines "$(call_at 61.000)" | grep '^changes	')" = "changes	replaced	success	47500000461" ] && echo true || echo false)"
check "R35h: that read holds three run-list requests, the script's, the wait's, which finds <run2>, whose attempts/1 the wait then reads completed at 61, starting the extra call, and the script's again, and two calls, and the log names it, the first whose call answers replaced, as <run2>'s end for the 30-second bound" \
  "$([ "$(requests '/actions/workflows/ci.yaml/runs\?' | awk '$1 >= 60 && $1 < 62' | wc -l)" = 3 ] \
    && [ "$(lines "$(requests_by "$gh_agent" '/actions/runs/47500000461/attempts/1$')")" = 61.000 ] \
    && grep -q 'full read 3 calls ci-ok-replace.sh again, with no sleep: replacement run 47500000461 of pending work changes completed' <<<"$wait_out" \
    && [ "$(replaced_read 47500000461)" = 60.000 ] && [ "$(bound_logged 47500000461 3)" = true ] \
    && [ "$(needs_is '.changes.outputs.test == "true"')" = true ] && echo true || echo false)"
r35h_data r35h-nc 'listed_after: 160.5, complete_after: 150'
run_wait --dir "$(mutant_copy "${no_more_calls[@]}")" r35h-nc
check "R35h NC: a wait that sleeps after its own list shows the awaited run completed while the line says pending sleeps to the next 30-second read" \
  "$([ "$(fails_there "$(r35h_held)")" = true ] && first_pages | grep -qx 90.000 && echo true || echo false)"
r35h_data r35h-nc2 'listed_after: 160.5, complete_after: 150'
run_wait --dir "$(mutant_copy "${sleep_before_extra[@]}")" r35h-nc2
check "R35h NC: a wait that sleeps before the extra call sleeps from 61 to 62, and its call at 62 gets replaced only after that sleep" \
  "$([ "$(fails_there "$(r35h_held)")" = true ] && sleeps | grep -qx '61.000 62.000' \
    && [ "$(call_lines "$(call_at 62.000)" | grep '^changes	')" = "changes	replaced	success	47500000461" ] && echo true || echo false)"
fi
if case_; then
echo "case R35h (+NC): the same with the script's own list showing <run2> running, so it says replacing <run2>, and the wait's after the call showing it completed"
r35h_data r35h-named 'listed_after: 159, complete_after: 160.5'
run_wait r35h-named
check "R35h: the call at 60 says replacing <run2>, the wait's reads at 61 show it completed, the call at 61 gets replaced, and the wait ends on that read" \
  "$([ "$(r35h_held)" = true ] && [ "$(call_lines "$(call_at 60.000)" | grep '^changes	')" = "changes	replacing	47500000461" ] \
    && [ "$(call_lines "$(call_at 61.000)" | grep '^changes	')" = "changes	replaced	success	47500000461" ] && echo true || echo false)"
check "R35h: the extra call's trigger is the wait's own read of <run2>'s attempts/1 at 61, which answers it completed, not a list" \
  "$(own_attempt_trigger 47500000461 3 61.000)"
r35h_data r35h-named-nc 'listed_after: 159, complete_after: 160.5'
run_wait --dir "$(mutant_copy "${no_more_calls[@]}")" r35h-named-nc
check "R35h NC: a wait that sleeps after its own reads show the awaited run completed while the line says replacing <run2> sleeps to the next 30-second read" \
  "$([ "$(fails_there "$(r35h_held)")" = true ] && first_pages | grep -qx 90.000 && echo true || echo false)"
fi

# R35o uses R35h's no-run-id changes replacement: the script's list omits it at 60 and shows it
# completed at 61, as the wait's list and attempts/1 do at 61. Only the script's attempts/1 lags,
# by 12 s: the run completes at 50, so that read says running at 61 and completed from 62. So the
# call at 60 answers pending, and the extra call due at 61 learns the run's id and still answers
# replacing <run2>. A further call on that read, at 62, answers replaced; a wait that leaves the
# work to the next 30-second read gets replaced on the read at 90.
r35o_data() {
  r35h_data "$1" 'listed_after: 160.5, complete_after: 150'
  rules '[{route: "/actions/runs/47500000461/attempts/1$", agent: "ci-ok-replace-stand-in", lag: 12}]'
}
# r35o_held: calls at 0 and 30; at 60 the call that answers pending and the extra call at 61 that
# names the run and still reads its attempt running, with at most one call more and no sleep
# between them; the wait ends on the first full read whose call answers replaced, with no sleep
# after its start, and the log names that read: the read at 60, whose call at 62 answers replaced,
# or else the read at 90.
r35o_held() {
  local at
  at=$(replaced_read 47500000461)
  [ "$(capped_calls 60 90)" = true ] && [ "$(lines "$(script_calls | cut -d' ' -f1 | awk '$1 < 62')")" = "0.000 30.000 60.000 61.000" ] \
    && [ "$(answers_in 60 61 changes)" = "replacing	pending" ] && [ "$(answers_in 61 62 changes)" = "replacing	47500000461" ] \
    && [ "$(call_saw_completed "$(call_at 61.000)" 47500000461)" = false ] \
    && { { [ "$at" = 60.000 ] && [ "$(calls_in 60 90)" = 3 ] && [ "$(lines "$(first_pages)")" = "0.000 30.000 60.000" ] \
        && [ "$(off "$wait_end")" = 63.000 ]; } \
      || { [ "$at" = 90.000 ] && [ "$(calls_in 60 90)" = 2 ] && [ "$(lines "$(first_pages)")" = "0.000 30.000 60.000 90.000" ] \
        && [ "$(off "$wait_end")" = 91.000 ]; }; } \
    && [ "$(replaced_without_sleep 47500000461 "$at")" = true ] && [ "$(bound_logged 47500000461 "$(full_read_at "$at")")" = true ] \
    && echo true || echo false
}
if case_; then
echo "case R35o: the extra call for pending work learns its run id but its attempt read is stale: one call more on that full read answers replaced, and a wait may make it or leave the work to the next 30-second read"
r35o_data r35o
run_wait r35o
check "R35o: at 60 the call answers pending and the extra call at 61 names <run2> but reads its attempt running, with at most one call more and no sleep; the wait ends on the first full read whose call answers replaced, with no sleep after its start, and the log names that read" \
  "$([ "$(r35o_held)" = true ] && [ "$(needs_is '.changes.result == "success" and .changes.outputs.test == "true"')" = true ] \
    && [ "$(no_refused)" = true ] && echo true || echo false)"
check "R35o: the wait's own attempts/1 read at 61 shows <run2> completed and triggers the extra call, and the first call that answers replaced read that attempt completed" \
  "$([ "$(lines "$(requests_by "$gh_agent" '/actions/runs/47500000461/attempts/1$')")" = 61.000 ] \
    && grep -q 'full read 3 calls ci-ok-replace.sh again, with no sleep: replacement run 47500000461 of pending work changes completed' <<<"$wait_out" \
    && [ "$(call_saw_completed "$(replaced_call 47500000461)" 47500000461)" = true ] && echo true || echo false)"
r35o_data r35o-alt
run_wait --dir "$(mutant_copy "${pending_extra_once[@]}")" r35o-alt
check "R35o alternate: a wait that keeps the bound of one call after the pending extra, which learned the run's id, holds the same: it sleeps from 62 to 90 and first answers replaced on the read at 90" \
  "$([ "$(r35o_held)" = true ] && [ "$(calls_in 60 90)" = 2 ] && sleeps | grep -qx '62.000 90.000' \
    && grep -qF 'full read 3 calls ci-ok-replace.sh no more: the call for a work dispatched with no run id was made' <<<"$wait_out" \
    && echo true || echo false)"
fi

# R35q reuses R35h's run with the script's attempts/1 read 20 s behind: the run completes at 50, so
# that read says running until 70. The call at 60 answers pending, the extra call due at 61 learns
# the run's id and answers replacing <run2>, and a further call at 62, where the wait makes it,
# still answers replacing: the cap of two calls after the first ends that read, and the read the
# poll at 90 starts answers replaced.
r35q_data() {
  r35h_data "$1" 'listed_after: 160.5, complete_after: 150'
  rules '[{route: "/actions/runs/47500000461/attempts/1$", agent: "ci-ok-replace-stand-in", lag: 20}]'
}
# r35q_held: at 60 the call that answers pending, the extra call at 61 that learns the run's id and
# at most one call more, with no sleep between them, each after the first answering replacing
# <run2>; by the request log the script reads the run's attempts/1 once in each of those calls and
# in no other on that read; then one sleep, from the end of the last of those calls to 90, whose
# read is the first that answers replaced and ends the wait, with no sleep after its start.
r35q_held() {
  local n
  n=$(calls_in 60 90)
  [ "$(capped_calls 60 90)" = true ] && [ "$(lines "$(script_calls | cut -d' ' -f1 | awk '$1 < 62')")" = "0.000 30.000 60.000 61.000" ] \
    && [ "$(answers_in 60 61 changes)" = "replacing	pending" ] && [ "$(answers_in 61 90 changes)" = "replacing	47500000461" ] \
    && [ "$(requests_by ci-ok-replace-stand-in '/actions/runs/47500000461/attempts/1$' | awk '$1 >= 60 && $1 < 90' | wc -l)" = $((n - 1)) ] \
    && [ "$(lines "$(first_pages)")" = "0.000 30.000 60.000 90.000" ] && [ "$(lines "$(sleeps | awk '$1 >= 60')")" = "$((60 + n)).000 90.000" ] \
    && [ "$(replaced_without_sleep 47500000461 90.000)" = true ] && [ "$(off "$wait_end")" = 91.000 ] && echo true || echo false
}
if case_; then
echo "case R35q (+NC): the extra call for pending work learns its run id and the further call still answers replacing: at most one call follows the learned id on that full read"
r35q_data r35q
run_wait r35q
check "R35q: at 60 the pending call and the extra call at 61 that learns <run2>, at most one call more, all without sleep and still replacing; the read at 90 decides, with no sleep after its start, and the log names it" \
  "$([ "$(r35q_held)" = true ] && [ "$(lines "$(requests_by "$gh_agent" '/actions/runs/47500000461/attempts/1$')")" = 61.000 ] \
    && grep -q 'full read 3 calls ci-ok-replace.sh again, with no sleep: replacement run 47500000461 of pending work changes completed' <<<"$wait_out" \
    && [ "$(bound_logged 47500000461 4)" = true ] && [ "$(needs_is '.changes.result == "success" and .changes.outputs.test == "true"')" = true ] \
    && [ "$(no_refused)" = true ] && echo true || echo false)"
r35q_data r35q-alt
run_wait --dir "$(mutant_copy "${pending_extra_once[@]}")" r35q-alt
check "R35q alternate: a wait that makes no call after the extra call that learned the run's id holds the same, with two calls at 60" \
  "$([ "$(r35q_held)" = true ] && [ "$(calls_in 60 90)" = 2 ] && echo true || echo false)"
r35q_data r35q-nc
run_wait --dir "$(mutant_copy "${past_cap[@]}")" r35q-nc
check "R35q NC: a wait that calls past the cap makes a fourth call on the read at 60, at 63, while the script still answers replacing <run2>, and the script reads the run's attempts/1 a third time there" \
  "$([ "$(fails_there "$(r35q_held)")" = true ] && [ "$(lines "$(script_calls | cut -d' ' -f1 | awk '$1 >= 60 && $1 < 90')")" = "60.000 61.000 62.000 63.000" ] \
    && [ "$(answers_in 61 90 changes)" = "replacing	47500000461" ] \
    && [ "$(lines "$(requests_by ci-ok-replace-stand-in '/actions/runs/47500000461/attempts/1$' | awk '$1 >= 60 && $1 < 90')")" = "61.000 62.000 63.000" ] \
    && echo true || echo false)"
fi

# R35i's runs: test / test's replacement, run 47500000471, dispatched at -100 with its run id, its
# test / test ending at -1 and its run completing at 1; the stand-in script's read of its attempt 1
# trails by <lag> s, so a call at t reads the run completed from t = 1 + <lag> on. The call at 0
# takes no time, each later one 1 s. r35i_data <name> <lag>
r35i_data() {
  gh_row "$1" "$T0"
  serve_recovery 'upto(-10) | cancel("test / test"; -50)'
  rep_test rep-test.json 99 success 47500000472
  before_plan '{work: "test", attempt: 1, at: ($t0 - 100)}' '{test: [{run: 47500000471, jobs: "rep-test.json", complete_after: 101}]}'
  rules '[{route: "/actions/runs/47500000471/attempts/1$", agent: "ci-ok-replace-stand-in", lag: '"$2"'}]'
  printf '0\n1\n' > "$srv/replace-seconds"
}
# r35i_now_held: the empty poll at 30 starts the read, whose extra call at 31, after the first, at
# 30, with no sleep between them, is the first that answers replaced; the wait ends on that read,
# with no sleep from 30 on.
r35i_now_held() {
  [ "$(lines "$(script_calls | cut -d' ' -f1)")" = "0.000 30.000 31.000" ] && [ "$(off "$wait_end")" = 32.000 ] \
    && [ "$(replaced_without_sleep 47500000471 30.000)" = true ] && echo true || echo false
}
if case_; then
echo "case R35i (+NC): a replacement dispatched with its run id is completed on the wait's read: the first call says replacing, and the extra call on that read, with no sleep, replaced"
r35i_data r35i-now 30
run_wait r35i-now
check "R35i: the call at 30 gets replacing <run2> and the call at 31 replaced success, the wait ends on that read, and the log names it as <run2>'s end for the 30-second bound" \
  "$([ "$(r35i_now_held)" = true ] && [ "$(lines "$(job_lines 'test / test' 2 3)")" = "$(lines "$(printf 'replacing\t47500000471\nreplaced\tsuccess\t47500000471')")" ] \
    && [ "$(bound_logged 47500000471 2)" = true ] && echo true || echo false)"
r35i_data r35i-now-nc 30
run_wait --dir "$(mutant_copy "${no_more_calls[@]}")" r35i-now-nc
check "R35i NC: a wait that omits the extra call sleeps from 31 to 60, and the stand-in first answers replaced on the read at 60" \
  "$([ "$(fails_there "$(r35i_now_held)")" = true ] && sleeps | grep -qx '31.000 60.000' && [ "$(replaced_read 47500000471)" = 60.000 ] \
    && echo true || echo false)"
r35i_data r35i-now-nc2 30
run_wait --dir "$(mutant_copy "${sleep_before_extra[@]}")" r35i-now-nc2
check "R35i NC: a wait that sleeps before the extra call sleeps from 31 to 32, and its call at 32 gets replaced only after that sleep" \
  "$([ "$(fails_there "$(r35i_now_held)")" = true ] && sleeps | grep -qx '31.000 32.000' \
    && [ "$(job_lines 'test / test' "$(call_at 32.000)")" = "$(printf 'replaced\tsuccess\t47500000471')" ] && echo true || echo false)"
fi

# r35i_capped_held: the empty poll at 30 starts the read; its call at 30 and the extra call due at
# 31, with at most one call more, follow one another with no sleep (capped_calls); the wait ends on
# the first full read whose call answers replaced, with no sleep after its start, and the log names
# that read: the read at 30, where a call there answered replaced, or else the full read at 60.
r35i_capped_held() {
  local at
  at=$(replaced_read 47500000471)
  [ "$(capped_calls 30 60)" = true ] && [ "$(lines "$(script_calls | cut -d' ' -f1 | awk '$1 < 32')")" = "0.000 30.000 31.000" ] \
    && { { [ "$at" = 30.000 ] && [ "$(lines "$(first_pages)")" = "0.000 30.000" ]; } \
      || { [ "$at" = 60.000 ] && [ "$(lines "$(first_pages)")" = "0.000 30.000 60.000" ]; }; } \
    && [ "$(replaced_without_sleep 47500000471 "$at")" = true ] && [ "$(bound_logged 47500000471 "$(full_read_at "$at")")" = true ] \
    && echo true || echo false
}
if case_; then
echo "case R35i (+NC): the same with the script's read trailing by 31 s: the third call on that read answers replaced, and a wait may make it or leave the work to the full read at 60"
r35i_data r35i 31
run_wait r35i
check "R35i: the empty poll at 30 starts the read, whose calls at 30 and 31 get replacing <run2>, with at most one call more and no sleep between them, and the wait ends on the first full read whose call answers replaced, with no sleep after its start" \
  "$([ "$(r35i_capped_held)" = true ] \
    && [ "$(lines "$(job_lines 'test / test' 2 3)")" = "$(lines "$(printf 'replacing\t47500000471\nreplacing\t47500000471')")" ] \
    && echo true || echo false)"
r35i_data r35i-alt 31
run_wait --dir "$(mutant_copy "${stale_once[@]}")" r35i-alt
check "R35i alternate: a wait that makes one call after the first for the stale replacing <run2> holds the same: it sleeps from 32 to 60, and the read at 60 answers replaced" \
  "$([ "$(r35i_capped_held)" = true ] && [ "$(calls_in 30 60)" = 2 ] && sleeps | grep -qx '32.000 60.000' \
    && [ "$(replaced_read 47500000471)" = 60.000 ] && echo true || echo false)"
r35i_data r35i-nc 31
run_wait --dir "$(mutant_copy "${sleep_before_extra[@]}")" r35i-nc
check "R35i NC: a wait that sleeps before the extra call sleeps from 31 to 32, and its call at 32 answers replaced on the read at 30 only after that sleep" \
  "$([ "$(fails_there "$(r35i_capped_held)")" = true ] && sleeps | grep -qx '31.000 32.000' && [ "$(replaced_read 47500000471)" = 30.000 ] \
    && echo true || echo false)"
r35i_data r35i-cap 32
run_wait r35i-cap
check "R35i: with the script's read trailing by 32 s the calls at 30 and 31, and the one at 32 where the wait makes it, all answer replacing, the read at 60 decides, and the same predicate holds" \
  "$([ "$(r35i_capped_held)" = true ] && [ "$(answers_in 30 60 'test / test')" = "replacing	47500000471" ] \
    && echo true || echo false)"
r35i_data r35i-cap-alt 32
run_wait --dir "$(mutant_copy "${stale_once[@]}")" r35i-cap-alt
check "R35i alternate: with the script's read trailing by 32 s, a wait that makes one call after the first for the stale replacing <run2> holds the same: it makes two calls on the read at 30, at 30 and 31, sleeps from 32 to 60, and the read at 60 answers replaced" \
  "$([ "$(r35i_capped_held)" = true ] && [ "$(calls_in 30 60)" = 2 ] && sleeps | grep -qx '32.000 60.000' \
    && [ "$(replaced_read 47500000471)" = 60.000 ] && echo true || echo false)"
r35i_data r35i-cap-nc 32
run_wait --dir "$(mutant_copy "${past_cap[@]}")" r35i-cap-nc
check "R35i NC: there a wait that calls past R1's bound makes a fourth call on the read at 30, at 33, after the third still answered replacing, and the same predicate fails it" \
  "$([ "$(fails_there "$(r35i_capped_held)")" = true ] \
    && [ "$(lines "$(script_calls | cut -d' ' -f1 | awk '$1 >= 30 && $1 < 60')")" = "30.000 31.000 32.000 33.000" ] \
    && [ "$(job_lines 'test / test' "$(call_at 32.000)")" = "$(printf 'replacing\t47500000471')" ] && echo true || echo false)"
fi

# R35i's no-run-id case: changes' replacement, run 47500000481, dispatched at -100 with no run id, its
# test / test ending at 48 and its run completing at 50, on the run list from 55; the stand-in
# script's list trails by 31 s, so it shows the run first to the call at 86. Each call takes 1 s.
r35i_omit_data() {
  gh_row "$1" "$T0"
  changes_lost
  rep_changes rep-changes.json 47500000482 148
  changes_plan 47500000481 900481 'returns_id: false, listed_after: 155, complete_after: 150'
  rules '[{route: "/actions/workflows/ci.yaml/runs", agent: "ci-ok-replace-stand-in", lag: 31}]'
  echo 1 > "$srv/replace-seconds"
}
# r35i_omit_held: the read at 60 makes two calls and sleeps; the read the poll at 90 starts is the
# first whose call answers replaced, and ends the wait, with no sleep after its start.
r35i_omit_held() {
  [ "$(calls_in 60 90)" = 2 ] && [ "$(lines "$(first_pages)")" = "0.000 30.000 60.000 90.000" ] \
    && [ "$(call_lines "$(call_at 90.000)" | grep '^changes	')" = "changes	replaced	success	47500000481" ] \
    && [ "$(replaced_without_sleep 47500000481 90.000)" = true ] && [ "$(off "$wait_end")" = 91.000 ] \
    && echo true || echo false
}
if case_; then
echo "case R35i (+NC): changes' replacement dispatched with no run id, whose second call on the read at 60 still omits it: the read the poll at 90 starts decides"
r35i_omit_data r35i-omit
run_wait r35i-omit
check "R35i: the read at 60 makes two calls, both pending, and sleeps; the read the poll at 90 starts gets replaced and ends, with no sleep after its start" \
  "$([ "$(r35i_omit_held)" = true ] && [ "$(call_lines "$(call_at 60.000)" | grep '^changes	')" = "changes	replacing	pending" ] \
    && [ "$(call_lines "$(call_at 61.000)" | grep '^changes	')" = "changes	replacing	pending" ] && echo true || echo false)"
check "R35i: the log names the read at 90, the first whose call answers replaced, as <run2>'s end for the 30-second bound, not the read at 60, whose own list showed <run2> completed" \
  "$(bound_logged 47500000481 4)"
r35i_omit_data r35i-omit-nc
run_wait --dir "$(mutant_copy "${past_cap[@]}")" r35i-omit-nc
check "R35i NC: a wait that makes a second extra call on the read at 60 calls at 62, where the stand-in still answers replacing pending" \
  "$([ "$(fails_there "$(r35i_omit_held)")" = true ] && [ "$(calls_in 60 90)" = 3 ] \
    && [ "$(call_lines "$(call_at 62.000)" | grep '^changes	')" = "changes	replacing	pending" ] && echo true || echo false)"
fi

# R35j's runs: dispatch-browser's replacement, run 47500000491, dispatched at -100 with no run id, its
# jobs ended by -1 and its run completed at 1 unless the attempt's fields say otherwise; this run's
# dispatch-browser / visual cancelled from outside at -20 and its merge running until <merge's end>.
# r35j_data <name> <merge's end> <attempt fields> [<rules>]
r35j_data() {
  gh_row "$1" "$T0"
  serve_recovery "upto(-10) | test_ok | cancel(\"dispatch-browser / visual\"; -20)
    | edit(\"dispatch-browser / merge\"; .created_at = at(-20) | .started_at = at(-15) | .completed_at = at($2)
      | .steps |= map(.started_at = at(-15) | .completed_at = at($2)))"
  rep_work rep-browser.json 47500000492 "dispatch-browser / " 99
  before_plan '{work: "dispatch-browser", attempt: 1, at: ($t0 - 100)}' \
    "{\"dispatch-browser\": [{run: 47500000491, jobs: \"rep-browser.json\", returns_id: false, $3}]}"
  rules "${4:-[]}"
}
# r35j_line <n>: the state call <n> gave every job of the work, when one.
r35j_line() { call_lines "$1" | cut -f2- | sort -u; }
# r35j_a_held: the read the poll at 90 starts is the first whose call answers replaced, and no sleep
# follows its start.
r35j_a_held() { replaced_without_sleep 47500000491 90.000; }
if case_; then
echo "case R35j (+NC): (a) the script's list shows the replacement completed at 60 while this run's merge runs until 70; the poll at 90 starts the read that decides"
r35j_data r35j-a 70 'listed_after: 150'
run_wait r35j-a
check "R35j (a): pending at 0 and 30; at 60 replacing <run2>, where the script's own reads show it completed, on the first call, on the extra call due once the wait's own reads show it completed and on at most one call more, with no sleep between them; replaced at the read the poll at 90 starts" \
  "$([ "$(lines "$(first_pages)")" = "0.000 30.000 60.000 90.000" ] && [ "$(r35j_line 1)" = "replacing	pending" ] && [ "$(r35j_line 2)" = "replacing	pending" ] \
    && [ "$(capped_calls 60 90)" = true ] && [ "$(answers_in 60 90 'dispatch-browser / ')" = "replacing	47500000491" ] \
    && [ "$(call_saw_completed 3 47500000491)" = true ] && [ "$(r35j_line "$(call_at 90.000)")" = "replaced	success	47500000491" ] \
    && echo true || echo false)"
check "R35j (a): merge ends at 70; the read the poll at 90 starts, the first whose call answers replaced, is the end the log names, not the read at 60, and no sleep follows its start" \
  "$([ "$(r35j_a_held)" = true ] && [ "$(bound_logged 47500000491 4)" = true ] && echo true || echo false)"
r35j_data r35j-a-nc 70 'listed_after: 150'
run_wait --dir "$(mutant_copy "${poll_finds_none_sleeps[@]}")" r35j-a-nc
check "R35j NC (a): a wait that sleeps to the grid's full read at 120 instead of taking the poll at 90 gets its first replaced answer only there" \
  "$([ "$(fails_there "$(r35j_a_held)")" = true ] && first_pages | grep -qx 120.000 && echo true || echo false)"
fi
r35j_b_held() { [ "$(replaced_without_sleep 47500000491 90.000)" = true ] && [ "$(off "$wait_end")" = 90.000 ] && echo true || echo false; }
r35j_b_rules='[{route: "/actions/workflows/ci.yaml/runs", lag: 89}, {route: "/actions/runs/47500000491/attempts/1$", lag: 89}]'
if case_; then
echo "case R35j (+NC): (b) the replacement completes at 1, every job of the work in this run ended, but GitHub answers it running to both until 90"
r35j_data r35j-b -12 'listed_after: 20, complete_after: 101' "$r35j_b_rules"
run_wait r35j-b
check "R35j (b): replacing <run2> at 30 and 60, replaced at 90, the first replaced answer, and no sleep after that read's start" \
  "$([ "$(lines "$(first_pages)")" = "0.000 30.000 60.000 90.000" ] && [ "$(r35j_line 2)" = "replacing	47500000491" ] && [ "$(r35j_line 3)" = "replacing	47500000491" ] \
    && [ "$(r35j_line 4)" = "replaced	success	47500000491" ] && [ "$(r35j_b_held)" = true ] && echo true || echo false)"
check "R35j (b): the log names the read at 90 as the run's end for the 30-second bound, and beside it, starting no bound, its dispatch with no run id, the read at 30 that first named it, the read at 90 that first showed it completed and its completion at 1" \
  "$([ "$(bound_logged 47500000491 4)" = true ] \
    && grep -qF '; beside it, starting no bound: its dispatch returned no run id; first named by ci-ok-replace.sh on full read 2 (t0+30.000 s), by the call at t0+30.000 s; first shown completed by the wait'\''s own read on full read 4 (t0+90.000 s); GitHub gives its completion as 2026-12-04T02:55:58Z (t0+1.000 s);' <<<"$(run_log 47500000491)" \
    && echo true || echo false)"
check "R35j (b): a reader of the log takes the run's end at t0+90, the start of the read whose call first answers replaced" \
  "$(logged_end_held 47500000491)"
check "R35j NC (b): a log reader that takes the completion GitHub gives the run as its end reads t0+1, before the read at 90" \
  "$([ "$(fails_there "$(logged_end_held 47500000491 raw)")" = true ] && [ "$(logged_at 47500000491 raw)" = 1.000 ] && echo true || echo false)"
r35j_data r35j-b-nc -12 'listed_after: 20, complete_after: 101' "$r35j_b_rules"
run_wait --dir "$(mutant_copy "${pending_waits[@]}")" r35j-b-nc
check "R35j NC (b): a wait that sleeps to its grid time while the work waits for a run dispatched with no run id sleeps past 90" \
  "$([ "$(fails_there "$(r35j_b_held)")" = true ] && ! first_pages | grep -qx 90.000 && echo true || echo false)"
fi
r35j_c_rules='[{route: "/actions/runs/47251097814/jobs\\?.*[?&]page=1$", from: ($t0 + 30), attempts: [1], latency: 6}]'
if case_; then
echo "case R35j (+NC): (c) the read starting at 30 is in progress at the replacement's completion at 32; the script's list at 36 sees it, and merge runs until 45"
r35j_data r35j-c 45 'listed_after: 133, complete_after: 132' "$r35j_c_rules"
run_wait r35j-c
check "R35j (c): the call at 36 gets replacing <run2> though its own reads show <run2> completed, as do the extra call due on that read and at most one call more, with no sleep between them, and the read at 60 replaced" \
  "$([ "$(lines "$(first_pages)")" = "0.000 30.000 60.000" ] && [ "$(call_lines "$(call_at 36.000)" | cut -f2- | sort -u)" = "replacing	47500000491" ] \
    && [ "$(call_saw_completed "$(call_at 36.000)" 47500000491)" = true ] && [ "$(capped_calls 36 60)" = true ] \
    && [ "$(answers_in 36 60 'dispatch-browser / ')" = "replacing	47500000491" ] \
    && [ "$(r35j_line "$(call_at 60.000)")" = "replaced	success	47500000491" ] && echo true || echo false)"
check "R35j (c): merge ends at 45; the log names the read at 60, the first whose call answers replaced, as the run's end for the 30-second bound, not the read at 30 whose call saw it completed, and no sleep follows its start" \
  "$([ "$(replaced_without_sleep 47500000491 60.000)" = true ] && [ "$(bound_logged 47500000491 3)" = true ] \
    && echo true || echo false)"
check "R35j (c): a reader of the log takes the run's end at t0+60, the start of the read whose call first answers replaced" \
  "$(logged_end_held 47500000491)"
check "R35j NC (c): a log reader that takes the wait's own first read that showed the run completed as its end reads the read at 30, before the read at 60" \
  "$([ "$(fails_there "$(logged_end_held 47500000491 shown)")" = true ] && [ "$(logged_at 47500000491 shown)" = 30.000 ] && echo true || echo false)"
fi

# R35k's runs: test's replacement, run 47500000501, dispatched at -100 with no run id, its test / test
# ending at 40 and its run completing at 42, on the list from 45; with the attempt fields given,
# daemon-go's, run 47500000511, its legs ending at 48 and its run completing at 50. The stand-in
# script's run list trails by 16.5 s and its read of run 47500000511's attempt 1 by 11.5 s, so its
# calls see both completed only from 62 on. Each call of the script takes 1 s.
r35k_data() {
  gh_row "$1" "$T0"
  if [ -n "$2" ]; then
    serve_recovery 'upto(-10) | cancel("test / test"; -50) | cancel("daemon-go / daemon-go (leg 3)"; -50)'
    rep_work rep-daemon.json 47500000512 "daemon-go / " 148
    before_plan '{work: "test", attempt: 1, at: ($t0 - 100)}, {work: "daemon-go", attempt: 1, at: ($t0 - 100)}' \
      "{test: [{run: 47500000501, jobs: \"rep-test.json\", returns_id: false, listed_after: 145}],
        \"daemon-go\": [{run: 47500000511, jobs: \"rep-daemon.json\"$2}]}"
  else
    serve_recovery 'upto(-10) | cancel("test / test"; -50)'
    before_plan '{work: "test", attempt: 1, at: ($t0 - 100)}' \
      '{test: [{run: 47500000501, jobs: "rep-test.json", returns_id: false, listed_after: 145}]}'
  fi
  rep_test rep-test.json 140 success 47500000502
  rules '[{route: "/actions/workflows/ci.yaml/runs", agent: "ci-ok-replace-stand-in", lag: 16.5},
    {route: "/actions/runs/47500000511/attempts/1$", agent: "ci-ok-replace-stand-in", lag: 11.5}]'
  echo 1 > "$srv/replace-seconds"
}
# r35k_held <calls>: the calls started at those offsets, the last in the full read the poll at 90
# starts, whose jobs listing comes before it and which gets replaced for both works, the first
# replaced answer for each; after the read at 60's calls, one sleep, to that poll, and none from 90
# on.
r35k_held() {
  [ "$(lines "$(script_calls | cut -d' ' -f1)")" = "$1" ] && first_pages | grep -qx 90.000 && [ "$(listed_before "$(wc -l < "$srv/replace-calls")")" = true ] \
    && [ "$(call_lines "$(wc -l < "$srv/replace-calls")" | cut -f2- | sort -u)" = "$(printf 'replaced\tsuccess\t47500000501\nreplaced\tsuccess\t47500000511')" ] \
    && [ "$(replaced_without_sleep 47500000501 90.000)" = true ] && [ "$(replaced_without_sleep 47500000511 90.000)" = true ] \
    && [ "$(lines "$(sleeps | awk '$1 >= 60')")" = "62.000 90.000" ] && echo true || echo false
}
if case_; then
echo "case R35k (+NC): two works, test's replacement dispatched with no run id and daemon-go's with its run id, both completed at the read at 60 while the script's reads trail"
r35k_data r35k ', complete_after: 150'
run_wait r35k
check "R35k: the calls at 60 and 61 get test pending and daemon-go replacing <run3>; the third, after <run2> stays pending, comes in the full read the poll at 90 starts, its listing first, and decides both" \
  "$([ "$(r35k_held "0.000 60.000 61.000 90.000")" = true ] \
    && [ "$(lines "$(call_lines 2 | grep -e '^test / test	' -e '^daemon-go / daemon-go (leg 3)	' | cut -f2-)")" = "$(lines "$(printf 'replacing\tpending\nreplacing\t47500000511')")" ] \
    && [ "$(lines "$(call_lines 3 | grep -e '^test / test	' -e '^daemon-go / daemon-go (leg 3)	' | cut -f2-)")" = "$(lines "$(printf 'replacing\tpending\nreplacing\t47500000511')")" ] \
    && echo true || echo false)"
check "R35k: the log names the read at 90, the first whose call answers replaced, as the end of both <run2> and <run3> for the 30-second bound, and beside it <run3>'s dispatch with its run id and <run2>'s with none" \
  "$([ "$(bound_logged 47500000501 3)" = true ] && [ "$(bound_logged 47500000511 3)" = true ] \
    && grep -qF '; beside it, starting no bound: its dispatch returned its id;' <<<"$(run_log 47500000511)" \
    && grep -qF '; beside it, starting no bound: its dispatch returned no run id;' <<<"$(run_log 47500000501)" && echo true || echo false)"
r35k_data r35k-nc1 ', complete_after: 150'
run_wait --dir "$(mutant_copy "${loop_no_sleep[@]}")" r35k-nc1
check "R35k NC: a loop with no sleep makes the third call in a new full read started at once, at 62, with no sleep after 60" \
  "$([ "$(fails_there "$(r35k_held "0.000 60.000 61.000 90.000")")" = true ] && first_pages | grep -qx 62.000 && [ "$(calls_in 62 63)" = 1 ] \
    && [ "$(sleeps | awk '$1 >= 60' | wc -l)" = 0 ] && echo true || echo false)"
r35k_data r35k-nc3 ', complete_after: 150'
run_wait --dir "$(mutant_copy "${calls_on[@]}")" r35k-nc3
check "R35k NC: a wait that makes the third call on the read at 60, with no new jobs listing before it, decides <run2> on the read where its run was omitted" \
  "$([ "$(fails_there "$(r35k_held "0.000 60.000 61.000 90.000")")" = true ] && [ "$(listed_before 4)" = false ] && [ "$(calls_in 62 63)" = 1 ] \
    && echo true || echo false)"
fi
if case_; then
echo "case R35k (+NC): the same with daemon-go's replacement dispatched with no run id, its id learned at the read at 30: the third call still comes in a new full read"
r35k_data r35k-later ', complete_after: 150, returns_id: false, listed_after: 105'
run_wait r35k-later
check "R35k: the read at 30 gets daemon-go replacing <run3>, found on the script's list; at 60 two calls, then the full read the poll at 90 starts, whose call decides both" \
  "$([ "$(r35k_held "0.000 30.000 60.000 61.000 90.000")" = true ] \
    && [ "$(call_lines 2 | grep '^daemon-go / daemon-go (leg 3)	' | cut -f2-)" = "replacing	47500000511" ] \
    && grep -qF '; beside it, starting no bound: its dispatch returned no run id; first named by ci-ok-replace.sh on full read 2 (t0+30.000 s), by the call at t0+30.000 s;' <<<"$(run_log 47500000511)" \
    && echo true || echo false)"
fi
# A wait whose stop for a work still pending is gone, so that an id the extra call learns lets a
# further call come on the same read.
pending_stop_dropped=(ci-ok-merge-group.sh '      elif $calls >= 1 and ($pending | length) > 0 then "bound: a work dispatched with no run id is pending"'
  '      elif false then "bound: a work dispatched with no run id is pending"')
if case_; then
echo "case R35k (+NC): the same with daemon-go's replacement dispatched with no run id and its id learned on the extra call at 61 while test stays pending: the stop for the pending work wins, and the third call comes in a new full read"
r35k_data r35k-learned ', complete_after: 150, returns_id: false, listed_after: 144'
run_wait r35k-learned
check "R35k: at 60 both works are pending; the extra call at 61 learns daemon-go's <run3> while test stays pending, and no call follows on that read; the full read the poll at 90 starts decides both" \
  "$([ "$(r35k_held "0.000 30.000 60.000 61.000 90.000")" = true ] \
    && [ "$(lines "$(call_lines 3 | grep -e '^test / test	' -e '^daemon-go / daemon-go (leg 3)	' | cut -f2-)")" = "$(lines "$(printf 'replacing\tpending\nreplacing\tpending')")" ] \
    && [ "$(lines "$(call_lines 4 | grep -e '^test / test	' -e '^daemon-go / daemon-go (leg 3)	' | cut -f2-)")" = "$(lines "$(printf 'replacing\tpending\nreplacing\t47500000511')")" ] \
    && grep -qF 'full read 3 calls ci-ok-replace.sh no more: a work dispatched with no run id is pending' <<<"$wait_out" \
    && grep -qF '; beside it, starting no bound: its dispatch returned no run id; first named by ci-ok-replace.sh on full read 3 (t0+60.000 s), by the call at t0+61.000 s;' <<<"$(run_log 47500000511)" \
    && echo true || echo false)"
r35k_data r35k-learned-nc ', complete_after: 150, returns_id: false, listed_after: 144'
run_wait --dir "$(mutant_copy "${pending_stop_dropped[@]}")" r35k-learned-nc
check "R35k NC: a wait that lets the learned id pass the stop for the work still pending makes a third call on the read at 60, at 62, with no new jobs listing before it, and decides <run2> on the read where its run was omitted" \
  "$([ "$(fails_there "$(r35k_held "0.000 30.000 60.000 61.000 90.000")")" = true ] && [ "$(calls_in 62 63)" = 1 ] \
    && [ "$(listed_before 5)" = false ] && [ "$(replaced_read 47500000501)" = 60.000 ] && echo true || echo false)"
fi
r35k_alone_held() { [ "$(lines "$(script_calls | cut -d' ' -f1)")" = "0.000 30.000 60.000 61.000 90.000" ] && echo true || echo false; }
if case_; then
echo "case R35k (+NC): the same with no daemon-go replacement: two calls at the read at 60, then the next 30-second read"
r35k_data r35k-alone ''
run_wait r35k-alone
check "R35k: with <run3> absent, the read at 60 makes two calls, both pending for test, and the read the poll at 90 starts decides it" \
  "$([ "$(r35k_alone_held)" = true ] && [ "$(call_lines 5 | grep '^test / test	' | cut -f2-)" = "replaced	success	47500000501" ] && echo true || echo false)"
r35k_data r35k-alone-nc ''
run_wait --dir "$(mutant_copy "${reads_at_once[@]}")" r35k-alone-nc
check "R35k NC: a wait that keeps calling for <run2> alone makes a third call, at 62, with no work dispatched with its run id" \
  "$([ "$(fails_there "$(r35k_alone_held)")" = true ] && [ "$(calls_in 62 63)" = 1 ] && echo true || echo false)"
fi

# R35l's run: changes' replacement, run 47500000521, dispatched at -100 with no run id, its
# test / test ending at -1 and its run completing at 1, on the run list from 2. The script learns
# its id on the read at 30, whose list shows it completed, but its attempts/1 reads trail by 130 s:
# they show it running until 131. Thus the learned read at 30 and the next three reads at 60, 90
# and 120 all answer replacing; the first replaced answer comes on the read at 150. Each call
# takes 1 s. The wait prefetches the replacement's authoritative changes outputs on the read at 30.
r35l_data() {
  gh_row "$1" "$T0"
  changes_lost
  rep_changes rep-changes.json 47500000522 99
  changes_plan 47500000521 900521 'returns_id: false, listed_after: 102, complete_after: 101'
  rules '[{route: "/actions/runs/47500000521/attempts/1$", agent: "ci-ok-replace-stand-in", lag: 130}]'
  echo 1 > "$srv/replace-seconds"
}
# r35l_held: pending at 0; each of the reads at 30, 60, 90 and 120 makes its first call at its start,
# the extra call due on it and at most one more, with no sleep between them (capped_calls), all
# answering replacing <run2>; one sleep after each read, to the next 30-second read, which starts a
# full read at once; replaced first on the read at 150, with no sleep after its start.
r35l_held() {
  local at held=true
  for at in 30 60 90 120; do
    [ "$(capped_calls "$at" $((at + 30)))" = true ] && [ "$(answers_in "$at" $((at + 30)) changes)" = "replacing	47500000521" ] \
      || held=false
  done
  [ "$held" = true ] && [ "$(answers_in 0 30 changes)" = "replacing	pending" ] \
    && [ "$(lines "$(script_calls | cut -d' ' -f1 | awk '$1 == int($1) && $1 % 30 == 0')")" = "0.000 30.000 60.000 90.000 120.000 150.000" ] \
    && [ "$(lines "$(first_pages)")" = "0.000 30.000 60.000 90.000 120.000 150.000" ] \
    && [ "$(lines "$(sleeps | cut -d' ' -f2)")" = "30.000 60.000 90.000 120.000 150.000" ] \
    && [ "$(replaced_without_sleep 47500000521 150.000)" = true ] && [ "$(off "$wait_end")" = 151.000 ] && echo true || echo false
}
# A wait that keeps a learned id under the pending cap, one call after the first on each read: a
# choice the caps allow (the paragraph above stale_once), so R35l runs it as a positive control.
listed_as_pending=(ci-ok-merge-group.sh '      [$records[0][] | select(.state == "replacing") | . + {top: $top[.job]}] as $rep'
  '      [$records[0][] | select(.state == "replacing") | . + {top: $top[.job]} | if (.job as $j | $nori | index([$j])) then .run = null | .detail = "pending" else . end] as $rep')
# A wait that ends a work once its own run list shows the run of a `replacing <run id>` line
# completed, without the script's `replaced` line.
IFS= read -r -d '' ends_work_on_its_list <<'SH' || true
    replacements_read; jq -n -r --slurpfile runs "$tmp/listed.json" --rawfile l "$tmp/lines" '$l | split("\n") | map(select(. != "") | split("\t") | . as $p | (first($runs[0][] | select((.id | tostring) == $p[2] and .status == "completed")) // null) as $run | if $p[1] == "replacing" and $run != null then [$p[0], "replaced", ($run.conclusion // "success"), $p[2]] else $p end | join("\t")) | join("\n")' > "$tmp/l2" && mv "$tmp/l2" "$tmp/lines"; jq -L "$script_dir" -R -s -c 'include "ci-ok-replace-lines"; replace_records' "$tmp/lines" > "$tmp/records.json"; rule
SH
concludes_on_list=(ci-ok-merge-group.sh '    replacements_read' "${ends_work_on_its_list%$'\n'}")
if case_; then
echo "case R35l (+NC): changes' replacement dispatched with no run id is learned at 30 on a completed list, stays replacing at 30, 60, 90 and 120, and first answers replaced on the read at 150"
r35l_data r35l
run_wait r35l
check "R35l: pending at 0; the learned read at 30 and the next three reads at 60, 90 and 120 each get replacing <run2> on the first call, the extra call due and at most one more, without sleep; replaced first on the read at 150, with no sleep after its start" \
  "$([ "$(r35l_held)" = true ] \
    && jq -e -s '.[1].reads | any(.[]; any(.runs[]?; .id == 47500000521 and .status == "completed"))
      and any(.[]; (.route | test("47500000521/attempts/1$")) and .run_status == "in_progress")' "$srv/replace-calls" > /dev/null \
    && echo true || echo false)"
check "R35l: the wait's own attempts/1 read at 31, its only one, shows <run2> completed, and all three polls start full reads" \
  "$([ "$(lines "$(requests_by "$gh_agent" '/actions/runs/47500000521/attempts/1$')")" = 31.000 ] \
    && [ "$(jq -r .status "$mg/replacement-47500000521.json" 2> /dev/null)" = completed ] \
    && [ "$(grep -c 'poll: full: a work waits for a replacement dispatched with no run id' <<<"$wait_out")" = 3 ] && echo true || echo false)"
r35l_after=$(script_calls | awk '$1 >= 29.9995 && $1 < 59.9995 { e = $2 } END { printf "%.3f\n", e }')
check "R35l: the read at 30 prefetches <run2>'s changes outputs at the end of its last call; the read at 150 reuses them, one artifact list and download in all, never this run's outputs, and NEEDS judges test selected and successful" \
  "$([ "$(lines "$(requests '/actions/runs/47500000521/artifacts|/actions/artifacts/900521/zip$')")" = "$r35l_after $r35l_after" ] \
    && [ "$(requests '/artifacts|/zip$' | wc -l)" = 2 ] && [ -z "$(requests "/actions/runs/$run_id/artifacts")" ] \
    && [ "$(<"$mg/changes-outputs.run")" = 47500000521 ] \
    && grep -qF 'kept the outputs of changes from the changes-outputs artifact 900521 of run 47500000521, read ahead' <<<"$wait_out" \
    && [ "$(needs_is '.changes.result == "success" and .changes.outputs.test == "true" and .test.result == "success"')" = true ] \
    && [ "$(no_refused)" = true ] && echo true || echo false)"
check "R35l: the log names exactly the first replaced read at 150 as <run2>'s end for the 30-second bound; the naming and own-completed read at 30 and raw completion at 1 start no bound" \
  "$([ "$(bound_logged 47500000521 6)" = true ] \
    && grep -qF '; beside it, starting no bound: its dispatch returned no run id; first named by ci-ok-replace.sh on full read 2 (t0+30.000 s), by the call at t0+30.000 s; first shown completed by the wait'\''s own read on full read 2 (t0+30.000 s); GitHub gives its completion as 2026-12-04T02:55:58Z (t0+1.000 s);' <<<"$(run_log 47500000521)" \
    && echo true || echo false)"
r35l_data r35l-nc
run_wait --dir "$(mutant_copy "${concludes_on_list[@]}")" r35l-nc
check "R35l NC: a wait that concludes from its completed run list ends on the read at 30, where the stand-in still answers replacing <run2>, and never gets replaced" \
  "$([ "$(fails_there "$(r35l_held)")" = true ] && [ "$(off "$wait_end")" = 31.000 ] \
    && [ "$(job_lines changes "$(call_at 30.000)")" = "$(printf 'replacing\t47500000521')" ] \
    && [ -z "$(replaced_read 47500000521)" ] && [ "$(needs_is '.changes.result == "success" and .changes.outputs.test == "true"')" = true ] \
    && echo true || echo false)"
r35l_data r35l-nc2
run_wait --dir "$(mutant_copy "${past_cap[@]}")" r35l-nc2
check "R35l NC: a wait that makes a third extra call on a read calls at 33, where the stand-in still answers replacing <run2>" \
  "$([ "$(fails_there "$(r35l_held)")" = true ] && [ "$(calls_in 30 60)" = 4 ] \
    && [ "$(job_lines changes "$(call_at 33.000)")" = "$(printf 'replacing\t47500000521')" ] && echo true || echo false)"
r35l_data r35l-alt
run_wait --dir "$(mutant_copy "${listed_as_pending[@]}")" r35l-alt
check "R35l alternate: a wait that keeps a learned id under the pending cap, the extra call due and no further call on each read, holds the same: two calls on each of the reads at 30, 60, 90 and 120, a sleep from 32 to 60, and replaced first on the read at 150" \
  "$([ "$(r35l_held)" = true ] && [ "$(calls_in 30 150)" = 8 ] && sleeps | grep -qx '32.000 60.000' && echo true || echo false)"
fi

# R35n's run: test / test's replacement, run 47500000571, dispatched at -100 WITH its run id.
# Its test / test ends at 43 and the run completes at 45; only the script's attempts/1 reads lag,
# by 46 s, so they first answer completed at 91. The call at 0 takes no fake time and every later
# call 1 s. So the read at 60 makes its first call and the extra call due on it at 60 and 61, and,
# where the wait makes it, a third at 62, all replacing; it then waits until 90, whose first call
# still answers replacing and whose extra call at 91 answers replaced.
r35n_data() {
  gh_row "$1" "$T0"
  serve_recovery 'upto(-10) | cancel("test / test"; -50)'
  rep_test rep-test.json 143 success 47500000572
  before_plan '{work: "test", attempt: 1, at: ($t0 - 100)}' \
    '{test: [{run: 47500000571, jobs: "rep-test.json", complete_after: 145}]}'
  rules '[{route: "/actions/runs/47500000571/attempts/1$", agent: "ci-ok-replace-stand-in", lag: 46}]'
  printf '0\n1\n' > "$srv/replace-seconds"
}
# r35n_held: the call at 0 and, on the read at 60, the first call, the extra call due at 61 and at
# most one call more, with no sleep between them, all replacing <run2>; one sleep from the end of
# those calls to the poll at 90, which starts the next full read; its call at 90 answers replacing
# and its extra call at 91 replaced, the first replaced answer, with no sleep from 90 on.
r35n_held() {
  local end
  end=$(script_calls | awk '$1 >= 59.9995 && $1 < 89.9995 { e = $2 } END { printf "%.3f\n", e }')
  [ "$(capped_calls 60 90)" = true ] \
    && [ "$(lines "$(script_calls | cut -d' ' -f1 | awk '$1 < 61.5 || $1 >= 90')")" = "0.000 60.000 61.000 90.000 91.000" ] \
    && [ "$(answers_in 0 91 'test / test')" = "replacing	47500000571" ] \
    && [ "$(answers_in 91 92 'test / test')" = "replaced	success	47500000571" ] \
    && [ "$(lines "$(first_pages)")" = "0.000 60.000 90.000" ] && [ "$(lines "$(sleeps)")" = "0.000 30.000 30.000 60.000 $end 90.000" ] \
    && [ "$(replaced_without_sleep 47500000571 90.000)" = true ] && [ "$(off "$wait_end")" = 92.000 ] && echo true || echo false
}
# A wait that treats reaching the call cap as a reason to skip this grid interval's poll and wait
# for the next 60-second full read, rather than the next 30-second read.
cap_to_grid=(ci-ok-merge-group.sh "$past_bound"
  '      bound:*) poll_k=$k; break ;;')
if case_; then
echo "case R35n (+NC): a replacement dispatched with its run id completes at 45; the read at 60's calls, the extra call due at 61 and at most one more, stay replacing, then the next 30-second read at 90 answers replacing at 90 and replaced on its extra call at 91"
r35n_data r35n
run_wait r35n
check "R35n: the wait's attempts/1 read at 61 shows completion and triggers the extra call on the read at 60, whose calls all answer replacing; the poll at 90 counts none and starts a new read, whose call at 91 is the first replaced answer" \
  "$([ "$(r35n_held)" = true ] && [ "$(own_attempt_trigger 47500000571 2 "0.000 61.000")" = true ] \
    && [ "$(lines "$(polls queued)")" = "30.000 90.000" ] \
    && grep -qF 'poll: full: no judged job queued or in progress' <<<"$wait_out" \
    && [ "$(listed_before "$(call_at 90.000)")" = true ] \
    && [ "$(needs_is '.test.result == "success"')" = true ] && [ "$(no_refused)" = true ] && echo true || echo false)"
check "R35n: the log names exactly the first replaced read at 90, full read 3, as the bound start, with the dispatch id and raw completion at 45 beside it, starting no bound" \
  "$([ "$(bound_logged 47500000571 3)" = true ] \
    && grep -qF '; beside it, starting no bound: its dispatch returned its id; first named by ci-ok-replace.sh on full read 1 (t0+0.000 s), by the call at t0+0.000 s; first shown completed by the wait'\''s own read on full read 2 (t0+60.000 s); GitHub gives its completion as 2026-12-04T02:56:42Z (t0+45.000 s);' <<<"$(run_log 47500000571)" \
    && echo true || echo false)"
r35n_data r35n-alt
run_wait --dir "$(mutant_copy "${stale_once[@]}")" r35n-alt
check "R35n alternate: a wait that makes the extra call due at 61 and no further call holds the same: it sleeps from 62 to 90, and the read at 90 answers replacing at 90 and replaced on its extra call at 91" \
  "$([ "$(r35n_held)" = true ] && [ "$(calls_in 60 90)" = 2 ] && sleeps | grep -qx '62.000 90.000' && echo true || echo false)"
r35n_data r35n-nc
run_wait --dir "$(mutant_copy "${past_cap[@]}")" r35n-nc
check "R35n NC: a wait that makes a third extra call on the read at 60 makes a fourth call there, at 63, still answering replacing <run2>" \
  "$([ "$(fails_there "$(r35n_held)")" = true ] && [ "$(calls_in 60 90)" = 4 ] \
    && [ "$(script_calls | awk 'NR == 5 { print $1 }')" = 63.000 ] \
    && [ "$(job_lines 'test / test' 5)" = "$(printf 'replacing\t47500000571')" ] && echo true || echo false)"
r35n_data r35n-nc2
run_wait --dir "$(mutant_copy "${cap_to_grid[@]}")" r35n-nc2
check "R35n NC: a wait that falls back to the 60-second grid after the cap sleeps from 63 to 120, skips the read at 90 and first answers replaced on the read at 120" \
  "$([ "$(fails_there "$(r35n_held)")" = true ] && sleeps | grep -qx '63.000 120.000' \
    && ! first_pages | grep -qx 90.000 && [ "$(replaced_read 47500000571)" = 120.000 ] && echo true || echo false)"
fi

# R35p's test replacement, run 47500000591, was dispatched at -100 with its run id and completes
# at 1. This run's daemon-go leg 3 stays running until 95, so the polls at 30 and 90 count it.
# Full read 2 at 60 first answers replaced for test; full read 3 at 120 answers replaced again and
# ends the wait at 121. The bound's log must keep read 2, not the last read.
r35p_data() {
  gh_row "$1" "$T0"
  serve_recovery 'upto(-10) | cancel("test / test"; -50) | runs("daemon-go / daemon-go (leg 3)"; -20; 95)'
  rep_test rep-test.json 99 success 47500000592
  before_plan '{work: "test", attempt: 1, at: ($t0 - 100)}' \
    '{test: [{run: 47500000591, jobs: "rep-test.json", complete_after: 101}]}'
  printf '0\n1\n' > "$srv/replace-seconds"
}
r35p_held() {
  [ "$(bound_logged 47500000591 2)" = true ] && [ "$(off "$wait_end")" = 121.000 ] && echo true || echo false
}
last_replaced_read=(ci-ok-merge-group.sh
  '      (first($cs[] | select(any(.records[]; decides))) // null) as $decided'
  '      (last($cs[] | select(any(.records[]; decides))) // null) as $decided')
if case_; then
echo "case R35p (+NC): test first answers replaced on full read 2 while daemon-go stays unfinished: the final read answers replaced again but starts no new bound"
r35p_data r35p
run_wait r35p
check "R35p: test is replaced on the read at 60 and again at 120, daemon-go leg 3 runs at 60 and ends at 95, and the wait ends at 121 after full read 3" \
  "$([ "$(lines "$(first_pages)")" = "0.000 60.000 120.000" ] \
    && [ "$(lines "$(script_calls | cut -d' ' -f1)")" = "0.000 60.000 120.000" ] \
    && [ "$(lines "$(job_lines 'test / test' 1 3)")" = "$(lines "$(printf 'replacing\t47500000591\nreplaced\tsuccess\t47500000591\nreplaced\tsuccess\t47500000591')")" ] \
    && jq -e '.[] | select(.name == "daemon-go / daemon-go (leg 3)") | .status == "in_progress"' "$srv/replace-jobs-2.json" > /dev/null \
    && [ "$(replaced_read 47500000591)" = 60.000 ] && [ "$(one_tail_sleep 95)" = true ] \
    && [ "$(needs_is '.test.result == "success" and .["daemon-go"].result == "success"')" = true ] && [ "$(no_refused)" = true ] && echo true || echo false)"
check "R35p: the bound's log keeps the first replaced full read, read 2 at 60, though read 3 at 120 also answers replaced" \
  "$(r35p_held)"
r35p_data r35p-nc
run_wait --dir "$(mutant_copy "${last_replaced_read[@]}")" r35p-nc
check "R35p NC: a log that chooses the last replaced answer names full read 3 at 120 instead of the first replaced read 2 at 60" \
  "$([ "$(fails_there "$(r35p_held)")" = true ] && [ "$(replaced_read 47500000591)" = 60.000 ] \
    && [ "$(off "$wait_end")" = 121.000 ] && [ "$(logged_at 47500000591)" = 120.000 ] \
    && grep -qF '): its end for the 30-second bound is full read 3 (t0+120.000 s),' <<<"$(run_log 47500000591)" \
    && echo true || echo false)"
fi

# R35m's run: run 47251097814 with ci.yaml cut to changes, test, daemon-go and ci-ok (r35m_wf), so
# its listing is one jobs page of 11 jobs, its test / test and daemon-go / daemon-go (leg 3)
# cancelled from outside at -50 and every other job ended by -10. test's replacement, run
# 47500000531, dispatched at -100 with no run id, its jobs ended by -10 and its run completed at -5,
# is on no run list until 615; daemon-go's, run 47500000541, dispatched at -100 with its run id, ends
# so too, and the stand-in script's read of its attempt 1 trails by 620 s, so it reads it running
# until 615. So every call to 615 gets test replacing pending and daemon-go replacing <run3>, which
# the wait's own reads show stale: the case a loop with no sleep (loop_no_sleep) calls on until
# the script decides. Each call of the script takes 5 s. The figure the row holds is the
# Design's for one verdict, 4 polls and 5 pages a minute, 9 requests: the wait's every request
# counts, each poll and each page, and the run lists, attempt reads and artifact reads too. Each
# minute here holds the poll's 2 requests and two full reads, R1's, each one jobs page and the run
# list after each of its two calls, 8 requests, beside the reads made once, of the run, of <run3>'s
# attempt 1 and its jobs, and of changes' outputs. On the whole listing's four pages, two full reads
# a minute would be 8 pages alone: so the cut.
r35m_wf=$work/workflows-r35m
r35m_data() {
  gh_row "$1" "$T0"
  serve_recovery 'upto(-10) | cancel("test / test"; -50) | cancel("daemon-go / daemon-go (leg 3)"; -50)
    | map(select(.name == "changes" or .name == "ci-ok" or (.name | startswith("test / ") or startswith("daemon-go / "))))'
  rep_test rep-test.json 90 success 47500000532
  rep_work rep-daemon.json 47500000542 "daemon-go / " 90
  before_plan '{work: "test", attempt: 1, at: ($t0 - 100)}, {work: "daemon-go", attempt: 1, at: ($t0 - 100)}' \
    '{test: [{run: 47500000531, jobs: "rep-test.json", returns_id: false, listed_after: 715, complete_after: 95}],
      "daemon-go": [{run: 47500000541, jobs: "rep-daemon.json", complete_after: 95}]}'
  rules '[{route: "/actions/runs/47500000541/attempts/1$", agent: "ci-ok-replace-stand-in", lag: 620}]'
  echo 5 > "$srv/replace-seconds"
}
# r35m_calls: the most calls of the script in one 30-second read from 0 to 600.
r35m_calls() {
  script_calls | awk '$1 < 599.9995 { n[int(($1 + 0.0005) / 30)]++ } END { m = 0; for (w in n) if (n[w] > m) m = n[w]; print m }'
}
# r35m_requests: the wait's own requests at the stand-in GitHub from 0 to 600, gh's and the poll's
# curl's, each whose User-Agent is not the stand-in script's.
r35m_requests() { awk -F'\t' -v t0="$T0" '$5 !~ /ci-ok-replace-stand-in/ && $1 - t0 >= 0 && $1 - t0 < 600' "$srv/log" | wc -l; }
r35m_held() { [ "$(r35m_calls)" -le 2 ] && [ "$(r35m_requests)" -le 90 ] && echo true || echo false; }
if case_; then
echo "case R35m (+NC): a dispatch with no run id that never shows in any run list beside a stale replacing <run id>, nothing else unfinished, for 10 minutes"
mkdir -p "$r35m_wf"
cp "$wf/ci-job-test.yaml" "$wf/ci-job-daemon-go.yaml" "$r35m_wf/"
yq '.jobs |= with_entries(select(.key == "changes" or .key == "test" or .key == "daemon-go" or .key == "ci-ok"))
  | .env.CI_OK_EXEMPT = "[\"ci-ok\"]"' "$wf/ci.yaml" > "$r35m_wf/ci.yaml"
r35m_data r35m
run_wait r35m CI_OK_WORKFLOW="$r35m_wf/ci.yaml"
check "R35m: to 600 each call gets test replacing pending and daemon-go replacing <run3>; each 30-second read starts a full read at once, whose two calls start 5 s apart, and the wait logs each third call it does not make" \
  "$([ "$(jq -r -s --argjson t0 "$T0" '[.[] | select(.entry < $t0 + 600) | .lines[] | split("\t")
      | select(.[0] == "test / test" or .[0] == "daemon-go / daemon-go (leg 3)") | .[1:] | join(" ")] | unique | join(", ")' "$srv/replace-calls")" \
      = "replacing 47500000541, replacing pending" ] \
    && [ "$(lines "$(first_pages | awk '$1 < 600')")" = "$(lines "$(seq -f '%.3f' 0 30 570)")" ] \
    && [ "$(lines "$(script_calls | cut -d' ' -f1 | awk '$1 < 600')")" = "$(lines "$(awk 'BEGIN { for (j = 0; j < 20; j++) printf "%.3f\n%.3f\n", 30 * j, 30 * j + 5 }')")" ] \
    && [ "$(grep -c 'calls ci-ok-replace.sh no more: a work dispatched with no run id is pending' <<<"$wait_out")" -ge 20 ] \
    && echo true || echo false)"
check "R35m: to 600 the script is called at most twice a 30-second read, and the wait's own requests at the stand-in GitHub, by their User-Agent, are at most 90, 9 a minute" \
  "$(r35m_held)"
check "R35m: <run2> is on the run list from 615, and the read the poll at 630 starts gets replaced for both works and ends the wait at 635, not at the run's bound" \
  "$([ "$(lines "$(call_lines "$(wc -l < "$srv/replace-calls")" | grep -e '^test / test	' -e '^daemon-go / daemon-go (leg 3)	' | cut -f2- | sort)")" \
      = "replaced	success	47500000531 replaced	success	47500000541" ] \
    && [ "$(lines "$(first_pages | awk '$1 >= 600')")" = "600.000 630.000" ] && [ "$(off "$wait_end")" = 635.000 ] \
    && [ -s "$mg/needs" ] && [ "$(no_refused)" = true ] && echo true || echo false)"
r35m_data r35m-nc
run_wait --dir "$(mutant_copy "${loop_no_sleep[@]}")" r35m-nc CI_OK_WORKFLOW="$r35m_wf/ci.yaml"
check "R35m NC: a loop with no sleep calls the script on the read at 0, with no sleep, until it decides at 615: more than twice a 30-second read and more than 90 requests of the wait's own to 600" \
  "$([ "$(fails_there "$(r35m_held)")" = true ] && [ "$(r35m_calls)" -gt 2 ] && [ "$(r35m_requests)" -gt 90 ] && [ "$(lines "$(first_pages)")" = 0.000 ] \
    && [ -z "$(sleeps)" ] && echo true || echo false)"
fi

r38_held() {
  [ "$(cat "$mg/refused" 2> /dev/null)" = "the changes-outputs artifact 900421 of run 47500000421" ] && [ "$verdict_status" = 1 ] && [ ! -s "$srv/ci-ok-calls" ] \
    && grep -q '^::error::this verdict fails without judging the jobs, because the wait did not see this run through: the changes-outputs artifact 900421 of run 47500000421$' <<<"$verdict_out" \
    && [ "$hold_status" = 0 ] && echo true || echo false
}
refused_ignored=(ci-ok-merge-group.sh '  refused=$(state_read refused)' "  refused=''")
if case_; then
echo "case R38 (+NC): R35c's case with <run2>'s changes-outputs download refused at every attempt: the verdict fails naming it before ci-ok.sh runs, and the hold runs"
r35c_data r38
rules '[{route: "/actions/artifacts/900421/zip$", answer: "502"}]'
front_of_queue
run_job r38
check "R38: refused names <run2>'s artifact, the verdict step fails naming it with no call of ci-ok.sh, and the hold runs" "$(r38_held)"
r35c_data r38-nc
rules '[{route: "/actions/artifacts/900421/zip$", answer: "502"}]'
front_of_queue
run_job --dir "$(chain_copy "${refused_ignored[@]}")" r38-nc
check "R38 NC: a verdict step that runs ci-ok.sh whatever refused holds calls it" \
  "$([ "$(fails_there "$(r38_held)")" = true ] && [ -s "$srv/ci-ok-calls" ] && echo true || echo false)"
fi

if case_; then
echo "case N3b: changes' replacement attempt 1 is cancelled too, and attempt 2, <run3>, succeeds: the outputs come from <run3>, never from this run or attempt 1"
gh_row n3b "$T0"
changes_lost
template rep-changes-1.json "$data/jobs-$run_id-recovery.json" '[job($id; "changes"; 0; 1; 3) | ended("cancelled")]' --argjson id 47500000532
rep_changes rep-changes-2.json 47500000542 10
before_plan '{work: "changes", attempt: 1, at: ($t0 - 100)}' \
  '{changes: [{run: 47500000531, jobs: "rep-changes-1.json", returns_id: false, listed_after: 102, artifacts: [{id: 900531, created_after: 2}]},
    {run: 47500000541, jobs: "rep-changes-2.json", artifacts: [{id: 900541, created_after: 3}]}]}'
outputs_zip 900531 '.test = "false"'
outputs_zip 900541 '.test = "true"'
run_wait n3b
check "N3b: the read at 30 finds attempt 1 cancelled and dispatches attempt 2, <run3>; the read at 60 gets changes replaced success <run3>" \
  "$([ "$(lines "$(dispatches)")" = "30.000 changes 2 47500000541 id" ] && [ "$(call_lines 2 | grep '^changes	')" = "changes	replacing	47500000541" ] \
    && [ "$(call_lines 3 | grep '^changes	')" = "changes	replaced	success	47500000541" ] && echo true || echo false)"
check "N3b: every artifact request is of <run3>, the one download its artifact's, never this run's or attempt 1's, and the verdict judges test selected" \
  "$([ "$(requests '/actions/runs/[0-9]+/artifacts' | wc -l)" -ge 1 ] && [ -z "$(requests '/actions/runs/(47251097814|47500000531)/artifacts')" ] \
    && [ "$(lines "$(awk -F'\t' '$3 ~ /\/zip$/ { print $3 }' "$srv/log")")" = /repos/cybermonklabs/legion/actions/artifacts/900541/zip ] \
    && [ "$(needs_is '.changes.outputs.test == "true" and .test.result == "success"')" = true ] && echo true || echo false)"
fi

# N3c's run: the replacement of changes is run 47327695112 (F-r), dispatched at -400 with its run id,
# re-run by a person: its attempt 1 is F-r's attempt-1 changes, 1 to 60 s after the dispatch, and
# this run's test / test after it; its attempt 2 is F-r's latest changes, 106 to 160, and test / test
# after it. Its artifact list gives the artifacts given, one a page.
n3c_data() {
  gh_row "$1" "$T0"
  changes_lost
  template rep-fr-1.json "$data/jobs-47327695112-attempt1.json" \
    '[.[] | select(.name == "changes") | .created_at = 0 | .started_at = 1 | .completed_at = 60 | .steps |= map(.started_at = 1 | .completed_at = 60)]
     + [$src[0] | job(47500000552; "test / test"; 60; 61; 100) | ended("success")]' --slurpfile src "$data/jobs-$run_id-recovery.json"
  template rep-fr-2.json "$data/jobs-47327695112-latest.json" \
    '[.[] | select(.name == "changes") | .created_at = 105 | .started_at = 106 | .completed_at = 160 | .steps |= map(.started_at = 106 | .completed_at = 160)]
     + [$src[0] | job(47500000553; "test / test"; 160; 161; 200) | ended("success")]' --slurpfile src "$data/jobs-$run_id-recovery.json"
  before_plan '{work: "changes", attempt: 1, at: ($t0 - 400)}' \
    "{changes: [{run: 47327695112, suite: 127986082551, jobs: \"rep-fr-1.json\", latest: \"rep-fr-2.json\", artifacts: $2}]}"
  echo 1 > "$srv/artifacts-page-size"
  outputs_zip 900561 '.test = "true"'
  outputs_zip 900562 '.test = "false"'
  outputs_zip 900563 '.test = "false"'
}
n3c_artifacts='[{id: 900562, created_after: 150}, {id: 900561, created_after: 30}]'
n3c_held() { [ "$(needs_is '.changes.outputs.test == "true"')" = true ] && [ "$(no_refused)" = true ] && echo true || echo false; }
latest_jobs=(ci-ok-merge-group.sh '"repos/$GITHUB_REPOSITORY/actions/runs/$id/attempts/1/jobs?per_page=100"'
  '"repos/$GITHUB_REPOSITORY/actions/runs/$id/jobs?filter=latest&per_page=100"')
artifact_by_name=(ci-ok-merge-group.sh 'select(.name == "changes-outputs" and .created_at >= $from and .created_at <= $to)' 'select(.name == "changes-outputs")')
artifacts_page1=(ci-ok-merge-group.sh "--stop 'length > 0'" '--stop true')
if case_; then
echo "case N3c (+NC): changes replaced by a run a person re-ran: the outputs of its attempt 1's changes, on page 2 of its artifact list, never attempt 2's"
n3c_data n3c "$n3c_artifacts"
run_wait n3c
check "N3c: the read at 0 gets changes replaced success 47327695112, reads its attempt-1 jobs and never its latest attempt's" \
  "$([ "$(call_lines 1 | grep '^changes	')" = "changes	replaced	success	47327695112" ] \
    && [ -n "$(requests_by "$gh_agent" '/actions/runs/47327695112/attempts/1/jobs\?')" ] && [ -z "$(requests '/actions/runs/47327695112/jobs\?')" ] \
    && echo true || echo false)"
check "N3c: it reads pages 1 and 2 of the artifact list and downloads the artifact in attempt 1's changes interval, never attempt 2's, and judges test as selected" \
  "$([ "$(lines "$(requests '/actions/runs/47327695112/artifacts\?.*[?&]page=[12]$')")" = "0.000 0.000" ] \
    && [ "$(lines "$(awk -F'\t' '$3 ~ /\/zip$/ { print $3 }' "$srv/log")")" = /repos/cybermonklabs/legion/actions/artifacts/900561/zip ] \
    && [ "$(n3c_held)" = true ] && echo true || echo false)"
n3c_data n3c-nc1 "$n3c_artifacts"
run_wait --dir "$(mutant_copy "${latest_jobs[@]}")" n3c-nc1
check "N3c NC: a wait that reads jobs?filter=latest takes attempt 2's changes and judges test as not selected" \
  "$([ "$(fails_there "$(n3c_held)")" = true ] && [ "$(needs_is '.changes.outputs.test == "false"')" = true ] && echo true || echo false)"
n3c_data n3c-nc2 "$n3c_artifacts"
run_wait --dir "$(mutant_copy "${artifact_by_name[@]}")" n3c-nc2
check "N3c NC: a wait that takes the artifact by its name, or the newest as first, takes attempt 2's, which page 1 lists first, and judges test as not selected" \
  "$([ "$(fails_there "$(n3c_held)")" = true ] && [ "$(needs_is '.changes.outputs.test == "false"')" = true ] && echo true || echo false)"
n3c_data n3c-nc3 "$n3c_artifacts"
run_wait --dir "$(mutant_copy "${artifacts_page1[@]}")" n3c-nc3
check "N3c NC: a wait that reads one page of the artifact list finds no artifact in the interval and fails on exit case 5" \
  "$([ "$(fails_there "$(n3c_held)")" = true ] && grep -q '^the changes-outputs artifact: no changes-outputs artifact of run 47327695112 was created while its changes job ran' "$mg/refused" \
    && echo true || echo false)"
fi
if case_; then
echo "case N3c: no artifact of the replacement in its changes interval: page 2, the last, names no next page, no page 3 is read, and changes is a failure"
n3c_data n3c-none '[{id: 900562, created_after: 150}, {id: 900563, created_after: 200}]'
run_wait n3c-none
check "N3c: pages 1 and 2 of the list, no page 3, no download, and refused names the missing artifact (exit case 5)" \
  "$([ "$(lines "$(requests '/actions/runs/47327695112/artifacts\?')")" = "0.000 0.000" ] && [ -z "$(requests '/zip$')" ] \
    && grep -q '^the changes-outputs artifact: no changes-outputs artifact of run 47327695112 was created while its changes job ran' "$mg/refused" \
    && [ "$(needs_is '.changes.result == "failure"')" = true ] && echo true || echo false)"
fi

# The part's end: its counts and its stand-in GitHub's errors, which the first process reads.
cases_done
cp "$work/server.err" "$cases_dir/part-$part.server.err"
echo "$PASS $FAIL" > "$cases_dir/part-$part.counts"
