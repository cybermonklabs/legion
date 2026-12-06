#!/usr/bin/env bash
# The `verdict` and `wait` modes of ci-ok-replace.sh: what happens to the work of a merge-group job
# that was cancelled from outside its run, or ended by a lost runner (rows WK1 to WK22 of
# .github/ci-notes/ci-job-ci-ok.md#the-work-and-its-states), and the observer that the ci-ok job
# runs.
#
# Sourced, never run: ci-ok-replace.sh sources it after its rule that classes an ended job, and
# its `_replace_main` runs `replace_verdict` and `replace_wait`. Sourcing defines functions and
# one jq prelude, and reads, writes and runs nothing. It uses the classifier of ci-ok-replace.sh
# and reads no class itself: `replace_class` (a job's row, CL2 to CL10, and kind),
# `replace_producer` (CL9's producer), `replace_class_line` (the class line), `replace_inventory`
# (the names, instances, limits and needs of every job definition of the group's tree, and the
# producers map `.github/wait-in-place-producers.yaml`), with `replace_dir` and `replace_scratch`.
# A caller's result from its jobs is `.github/scripts/ci-ok.jq#ended`, and whether `changes`
# selected a job is `.github/scripts/ci-ok.jq#selection` over the classes ci-ok-classes.sh reads,
# so no reading of either disagrees with ci-ok.sh's.
#
# verdict <jobs file>
#   The jobs file is one JSON array of the job objects of the merge-group run's latest attempt,
#   steps included (every page of `actions/runs/<id>/jobs?filter=latest&per_page=30`). It writes a
#   class line for each ended job on stderr, `ci-ok-replace: <job>: <row> (<kind>)`, which no
#   caller parses, and on stdout one tab-separated line for each job whose state is not its own
#   listed conclusion:
#     <job>\tupload\t<directory>         the record of the group is in <directory>: the caller
#                                         uploads it as the artifact merge-group-work and calls
#                                         again with MERGE_GROUP_WORK_UPLOAD set to that step's
#                                         outcome; the job has not ended.
#     <job>\treplacing\t<run id|pending>  a replacement runs, or GitHub accepted a dispatch whose
#                                         run is not listed yet; the job has not ended.
#     <job>\treplaced\t<conclusion>\t<run id>  the job ended with the conclusion that the
#                                         completed replacement run gives the job of that name.
#     <job>\tno-replacement\t<cause>     the job ended as a failure of the group, for that cause.
#   It exits 0 when it read and classed every ended job, and 1 when it could not (a read GitHub
#   refused at every attempt of gh-read.sh, an incomplete environment, or a lock of the state it
#   could not take in time, below), with nothing on stdout: the caller counts that read as
#   refused. A read of the run's changes-base that ends in an unknown state is no refused read but
#   a cause of no-replacement (the record, below). Exit 2 is a wrong command line.
#
#   Its environment: GITHUB_REPOSITORY, GITHUB_SERVER_URL, GITHUB_RUN_ID (the merge-group run, which
#   is the replaced run), BASE_SHA, HEAD_SHA, HEAD_REF (the merge_group event's fields),
#   CI_OK_REPLACE_STATE (a directory that lasts for the whole verdict job), MERGE_GROUP_WORK_UPLOAD
#   (empty, success or failure), CI_OK_WORKFLOW (optional, as for the classifier: the group's
#   ci.yaml, by default the one beside this script) and RUNNER_SHUTDOWN_CACHE (optional: where the
#   annotations and logs it reads are kept, replace/cache below says where else). gh reads and
#   dispatches with the identity it is given, in CI the job's GH_TOKEN with `actions: write` (the
#   run's jobs and artifacts, the dispatch) and `checks: read` (the annotations); the group's
#   branch is read with `git ls-remote` of the public repository. A read gh is refused is no
#   class: the verdict exits 1. Its clock is `date -u +%s`. CI_OK_REPLACE_POST_SECONDS (30) bounds
#   the one request of a dispatch. One verdict at a time works on one state: each holds the lock
#   replace/lock (flock(1), of util-linux) from its first read of the state to its last write, so
#   two calls made at once never make two dispatches, and the second reads what the first wrote.
#   It takes a free lock at once, waits for one another call holds until a minute before the
#   earlier of the job's and the step's limits (JOB_TIMEOUT_MINUTES and STEP_TIMEOUT_MINUTES, read
#   as gh-read.sh reads them), and exits 1 when that comes first; with no limit it can read, it
#   waits as long as the other call holds the lock.
#
# wait
#   The first step of the ci-ok job's action .github/actions/ci-ok-replace, called once before
#   and once after the upload of merge-group-work. It reads the run's jobs, every page, and calls
#   `verdict` on them again every CI_OK_REPLACE_POLL_SECONDS (60) while a line says `replacing`.
#   It stops at an `upload` line, at the first read with a `no-replacement` line (WK22 has then
#   ended every other work on that read), when no line says `replacing`, when the group is
#   CI_OK_HOLD_AGE_SECONDS old (from its run's creation, read as ci-ok-hold.sh reads it, else from
#   the wait's own start less CI_OK_HOLD_RUN_SECONDS), when HEAD_REF no longer names HEAD_SHA, and
#   at a read it could not make (the failing verdict goes up, as every refusal of the ci-ok steps
#   prefers it). It then writes the lines of its last read to
#   $RUNNER_TEMP/ci-ok-replace/replacements, in place of any earlier copy, and, when the work
#   `changes` was replaced, the replacement's changes result and outputs to
#   $RUNNER_TEMP/ci-ok-replace/replaced-changes.json (it removes that file otherwise), which
#   ci-ok.sh reads; and gives the step outputs `upload` (the record's directory, at an upload
#   line) and `lines` in $GITHUB_OUTPUT. It takes verdict's environment and RUNNER_TEMP.
#
# The state directory, $CI_OK_REPLACE_STATE, every file of which is written under a name of its
# own in its directory (mktemp) and then moved into place, so no reader sees part of one:
#   merge-group-work/merge-group-work.json  the record of the group
#                        (.github/ci-notes/ci-job-ci-ok.md#the-callers-contract):
#                        {"base_sha", "base_source", "event_base_sha", "head_sha", "changes":
#                        {"result", "outputs"}}, `outputs` only for a changes that succeeded,
#                        whole from its changes-outputs.json. `base_sha` is the commit the run
#                        before's changes measured its change against (its base step's sha,
#                        main's commit under the group), and `base_source` where it was read:
#                        `changes-outputs`, its nonempty output `base`, where changes succeeded;
#                        else `changes-base`, the commit of the changes-base artifact that a
#                        complete read of the run's artifact list
#                        holds (the newest, where it holds several), whenever it was made and
#                        whatever the step that uploads it concluded: the list is the boundary;
#                        else `none`, with null, where that complete list holds no changes-base.
#                        The script finds no base of its own. Four states are unknown, no proof
#                        that changes committed no base, and write no record: the work's lines
#                        are no-replacement with the cause base-read (the read of the list
#                        failed), base-download (a listed changes-base is expired or has no URL,
#                        so no download is requested; its download failed at every attempt; or its
#                        zip is no zip), base-file (its zip holds no changes-base.txt) or base-sha
#                        (that file holds no commit sha) of replace_work_cause.
#                        A successful changes whose outputs hold no base, missing or empty, is
#                        also unknown: outputs-base gives no replacement and writes no record.
#                        `event_base_sha` is the merge_group event's base, BASE_SHA, which changes
#                        does not measure against: for a group behind the queue's front it is the
#                        head of the group ahead.
#   replace/lock         the lock each verdict holds while it works on the state.
#   replace/state.json   the upload's outcome, each work's dispatches (attempt, time, answer, run
#                        id), its cause once it has none, the work a consumer's work was folded
#                        into, and the cause the group fails on. A dispatch is written there as
#                        sent before its request goes, so a process that ends before the answer
#                        leaves a pending dispatch, never a second POST.
#   replace/runs/<id>.*  each replacement run's attempt 1 and its jobs, kept once it completed,
#                        and the outputs of its changes-outputs artifact.
#   replace/cache        RUNNER_SHUTDOWN_CACHE, the annotations and logs of ended jobs, where the
#                        verdict runs with no cache named. The ci-ok job names one cache for its
#                        two wait steps and its verdict step instead, and a wait run with none
#                        hands its own to each verdict it runs, for that wait alone.
#   replace/classes/<job id>  the classifier's row, kind and CL9 producer of each ended job but
#                        those that ended success or skipped, whose CL2 or CL3 the record gives.
#   replace/tree         what the group's tree says, read once: the inventory, ci-ok's classes and
#                        the inputs ci.yaml lacks, beside the path of the ci.yaml read.
#   replace/replaced-changes.json  the replaced changes of the last read, for `wait`.
#
# Run as `ci-ok-replace.sh verdict <jobs file>` and `ci-ok-replace.sh wait`; tests in
# ci-ok-replace-work.test.sh, which ci.yaml's test job runs.

# The jq definitions every program below starts with, after `include "ci-ok";` (ci-ok.jq beside
# this file, through `jq -L "$replace_dir"`) and runner-shutdown.sh's. A job of a jobs file is
# first made a fact object (rw_enrich): its index `i`, name, id, status, conclusion and times, its
# ci.yaml job id `cid` (its caller's for a job of a called workflow), the index `def` of its
# definition in the inventory, whether the verdict classes it (`classed`) and judges it
# (`judged`), and once classed its `row`, `kind`, and for CL9 its producer and the producer's
# `pcid`.
_replace_work_jq='
include "ci-ok";
'"$_runner_shutdown_jq"'
def rw_arr: if . == null then [] elif type == "array" then . else [.] end;
def rw_lost: .kind == "outside";
def rw_failure: (.row // "") | IN("CL5", "CL6", "CL6b", "CL6c", "CL10");
def rw_epoch: if . == null then null else runner_shutdown_seconds end;
def rw_def($inv): if .def == null then null else $inv.defs[.def] end;
# The set (the input) grown by f until f adds nothing to it.
def rw_fix(f): f as $n | if ($n | length) == length then . else ($n | rw_fix(f)) end;
# The first of the lines `[<name>, ...]` (the input) of each name, in their order.
def rw_first_lines: reduce .[] as $l ([]; if any(.[]; .[0] == $l[0]) then . else . + [$l] end);
# Whether the outputs $out of a changes that succeeded select the ci.yaml job (the input).
def rw_selected($classes; $out):
  selection(.; $classes.selected_by; $out; $classes.pull_request_only; $classes.merge_group_only; "merge_group").selected;
# The first name of each instance of the definitions $cdefs (each leg of a literal matrix) that no
# name of $by lists, where a matrix job listed once under its bare id stands for every leg.
def rw_missing($cdefs; $by):
  [$cdefs[] | . as $cd | (.instances // [{names: .names}])[]
   | select((any(.names[]; $by[.] != null) or any(($cd.extra // [])[]; $by[.] != null)) | not) | .names[0]];
# The replacement title, as ci.yaml writes it and the removal act parses it.
def rw_title: capture("^CI replacement: run (?<run>[0-9]+), work (?<work>[a-z0-9_-]+), attempt (?<attempt>[12]), head (?<head>[0-9a-f]{40})$");
# Every name a definition renders, the left-out ones too, to its ci.yaml job id and definition.
def rw_names($inv):
  reduce ($inv.defs | to_entries[]) as $e ({};
    reduce (($e.value.names // []) | .[]) as $n (.;
      if has($n) and (.[$n].left_out | not) then .
      else .[$n] = {cid: ($e.value.caller // $e.value.id), def: $e.key, left_out: ($e.value.left_out == true)} end));
# In the run before, pr-title alone of CI_OK_EXEMPT is classed (WK18). In a replacement run
# ($replacement) every job is classed, its own ci-ok and pr-title (dispatch) among them, since a CL4
# on any job of it proves the run was cancelled whole (WK12d); such a job counts nothing else. No
# exempt job, and no job the limit reader leaves out (the second verdict job among them), is judged.
def rw_enrich($inv; $replacement):
  rw_names($inv) as $names
  | ($inv.exempt // []) as $exempt
  | to_entries | map(.key as $i | .value as $j
    | ($names[$j.name] // null) as $n
    | ($n.cid // ($j.name | split(" / ") | .[0])) as $cid
    | (($n.left_out // false) or ($cid | IN($exempt[])) or $cid == "ci-ok-merge-group") as $out
    | {i: $i, name: $j.name, id: $j.id, status: $j.status, conclusion: $j.conclusion,
       started_at: $j.started_at, completed_at: $j.completed_at, cid: $cid, def: ($n.def // null),
       classed: ($replacement or ($out | not) or $cid == "pr-title"), judged: (($out or $cid == "pr-title") | not)});
def rw_needs($inv): [$inv.defs[] | select(.caller == null) | {key: .id, value: .needs}] | from_entries;
def rw_waits($inv): ($inv.map // {}) | with_entries(.value |= rw_arr);
# The ci.yaml jobs that the outputs of a changes that succeeded do not select (none without them).
def rw_unselected($classes; $out):
  if $out == null then []
  else [$classes.selected_by | keys[] | select(rw_selected($classes; $out) | not)] end;
# The ids of a file that the needs of some of its definitions lead to, transitively.
def rw_file_closure($inv; $caller; $ids):
  [$inv.defs[] | select(.caller == $caller)] as $defs
  | def grow: . as $s | ($s + [$defs[] | select(.id | IN($s[])) | .needs[]]) | unique;
  $ids | unique | rw_fix(grow);
# The lost jobs of a jobs file, by index: each judged job that CL7, CL8, CL9 or CL9b classes, and
# each judged job that ended skipped because of one of them: by the needs of its definition in its
# caller file, or, for a job listed under its ci.yaml id, by the needs of ci.yaml or the producers
# map, unless the outputs of the changes that succeeded do not select it (its own condition skips
# it then, and ci-ok.sh accepts its skip).
def rw_lost_set($jobs; $inv; $unselected):
  rw_needs($inv) as $needs | rw_waits($inv) as $waits
  | [$jobs[] | select(.judged)] as $judged
  | def step: . as $set
      | [$judged[] | select(.i | IN($set[]))] as $lost
      | ($lost | map(.cid) | unique) as $lcids
      | ($set + [$judged[] | select(.conclusion == "skipped" and (.i | IN($set[]) | not)) | . as $s
          | ($s | rw_def($inv)) as $d
          | select(
              ($d != null and $d.caller != null
               and (rw_file_closure($inv; $d.caller; $d.needs) as $cl
                    | any($lost[]; (rw_def($inv)) as $ld | $ld != null and $ld.caller == $d.caller and ($ld.id | IN($cl[])))))
              or ($s.name == $s.cid and ($s.cid | IN($unselected[]) | not)
                  and any(((($needs[$s.cid] // []) + ($waits[$s.cid] // []))[]); . != $s.cid and IN($lcids[]))))
          | .i]) | unique;
  [$judged[] | select(rw_lost) | .i] | unique | rw_fix(step);
# The producers of each lost ci.yaml job that are lost too: by ci.yaml needs, by the producers
# map, and by a CL9 marker.
def rw_producers($jobs; $inv; $lcids):
  rw_needs($inv) as $needs | rw_waits($inv) as $waits
  | reduce $lcids[] as $x ({};
      .[$x] = ([((($needs[$x] // []) + ($waits[$x] // []) + [$jobs[] | select(.cid == $x and .row == "CL9" and .pcid != null) | .pcid])[])
                | select(. != $x and IN($lcids[]))] | unique));
def rw_root($x; $prod; $seen):
  ([($prod[$x] // [])[] | select(IN($seen[]) | not)] | first) as $p
  | if $p == null then $x else rw_root($p; $prod; $seen + [$x]) end;
# The owed ci.yaml jobs of a work from its own ids: every job that needs one of them in ci.yaml,
# that the producers map maps to one of them, or whose CL9 marker names one of them,
# transitively. Every judged job for changes.
def rw_owed($w; $start; $judged_ids; $inv; $cl9):
  rw_needs($inv) as $needs | rw_waits($inv) as $waits
  | if $w == "changes" then $judged_ids
    else
      def grow: . as $s | ($s + [$judged_ids[] | . as $y
        | select((($needs[$y] // []) + ($waits[$y] // []) + [$cl9[] | select(.[0] == $y) | .[1]]) | any(.[]; IN($s[])))]) | unique;
      $start | unique | rw_fix(grow)
    end;
# The works of the run before (its jobs, the input): the work of each lost job, in the order of
# the jobs file, with its own ids, owed ids, owed jobs and lost jobs; the works of the state that
# are folded into another; the owed ids of each work of the state; and the failures of the entry
# (WK2), each as the words of its cause (replace_work_cause): each judged job that failed
# (`failed <job>`), and pr-title, which no work owes but which the ruleset of main requires, so a
# pr-title that ended neither success nor skipped fails the group as surely, by its conclusion and
# not its class: `failed pr-title` where it ended failure, else `ended pr-title <conclusion>`, a
# cancel from outside among them. A pr-title still running stops nothing, and a CL4 one is WK19.
def rw_plan($inv; $classes; $out; $stored):
  . as $jobs
  | [$jobs[] | select(.judged)] as $judged
  | rw_lost_set($jobs; $inv; rw_unselected($classes; $out)) as $lostset
  | [$judged[] | select(.i | IN($lostset[]))] as $lost
  | ($lost | map(.cid) | unique) as $lcids
  | rw_producers($jobs; $inv; $lcids) as $prod
  | (if any($lost[]; .name == "changes" and rw_lost) then ($lcids | map({key: ., value: "changes"}) | from_entries)
     else ($lcids | map({key: ., value: rw_root(.; $prod; [])}) | from_entries) end) as $work
  | ($judged | map(.cid) | unique) as $judged_ids
  | [$judged[] | select(.row == "CL9" and .pcid != null) | [.cid, .pcid]] as $cl9
  | (reduce $lost[] as $l ([]; . as $seen | if ($work[$l.cid] | IN($seen[])) then . else . + [$work[$l.cid]] end)) as $order
  | {works: [$order[] as $w
      | [$lcids[] | select($work[.] == $w)] as $ids
      | rw_owed($w; $ids + [$w]; $judged_ids; $inv; $cl9) as $owed_ids
      | {work: $w, ids: $ids, owed_ids: $owed_ids,
         owed: [$judged[] | select(.cid | IN($owed_ids[])) | .name],
         lost: [$lost[] | select($work[.cid] == $w) | .name],
         running: [$judged[] | select((.cid | IN($owed_ids[])) and .status != "completed") | .name]}],
     folded: ($stored | with_entries(
       .key as $name
       | (.value.ids // [] | map($work[.] // empty) | first) as $into
       | select(.value.dispatches != null and $into != null and $into != $name and ($name | IN($order[]) | not))
       | .value = $into)),
     stored_owed: ($stored | with_entries(.value = rw_owed(.key; ((.value.ids // []) + [.key]); $judged_ids; $inv; $cl9))),
     failures: [$jobs[]
       | if .judged and rw_failure then ["failed", .name]
         elif .cid == "pr-title" and .status == "completed" and (.conclusion | IN("success", "skipped") | not) then
           (if .conclusion == "failure" then ["failed", .name] else ["ended", .name, .conclusion] end)
         else empty end],
     changes: ([$jobs[] | select(.name == "changes")] | first)};
# How the jobs of a replacement run stand for an owed job of the run before ($b): the job of the
# same name; for a caller listed under its own id, its leaves, whose result is ended over them, and
# each definition of its called file (each leg of a literal matrix) that it does not list; for a
# leaf whose caller the replacement lists under its own id alone and skipped (the `if:` of the
# caller skipped it whole), that skip, while a caller that must run is judged by rw_ran, so one
# that the outputs of the replacement select still fails as not run (WK13); for a matrix job
# listed under its bare id, its legs, each by its own name; for one leg, its job listed once under
# its bare id. `lines` are the replaced lines it gives, the job itself among them.
def rw_match($b; $r; $inv):
  ($b | rw_def($inv)) as $d
  | (reduce $r[] as $j ({}; .[$j.name] //= $j)) as $by
  | [$inv.defs[] | select(.caller == $b.cid and (.left_out | not))] as $cdefs
  | [$r[] | select(.name | startswith($b.cid + " / "))] as $leaves
  | if $b.name == $b.cid and ($cdefs | length) > 0 and ($leaves | length) > 0 then
      ([$leaves[].conclusion] | ended) as $c
      | {listed: true, conclusion: $c, lines: ([$leaves[] | [.name, .conclusion]] + [[$b.name, $c]]),
         missing: rw_missing($cdefs; $by)}
    elif $by[$b.name] != null then
      {listed: true, conclusion: $by[$b.name].conclusion, lines: [[$b.name, $by[$b.name].conclusion]], missing: []}
    elif $b.name != $b.cid and ($by[$b.cid].conclusion // "") == "skipped" and ($leaves | length) == 0 then
      {listed: true, conclusion: "skipped", lines: [[$b.name, "skipped"]], missing: []}
    elif $d != null and ($d.instances | type) == "array" and ($b.name | IN(($d.extra // [])[])) then
      [$d.instances[] | {names: .names, job: ([.names[] | $by[.] // empty] | first)}] as $legs
      | [$legs[] | select(.job != null) | .job] as $listed
      | if ($listed | length) == 0 then {listed: false, conclusion: null, lines: [], missing: [$legs[].names[0]]}
        else ([$listed[].conclusion] | ended) as $c
          | {listed: true, conclusion: $c, lines: ([$listed[] | [.name, .conclusion]] + [[$b.name, $c]]),
             missing: [$legs[] | select(.job == null) | .names[0]]} end
    elif $d != null and ([($d.extra // [])[] | $by[.] // empty] | first) != null then
      ([($d.extra // [])[] | $by[.] // empty] | first) as $bare
      | {listed: true, conclusion: $bare.conclusion, lines: [[$b.name, $bare.conclusion]], missing: []}
    else {listed: false, conclusion: null, lines: [], missing: [$b.name]} end;
# How a replacement run ran a ci.yaml job that must run for the work changes ($x): its jobs there
# (the job of that name, or the leaves of a caller), their result as ended takes it, and each
# definition of the file of the caller (each leg of a literal matrix) it lists none of, where a matrix
# job listed once under its bare id stands for every leg. A caller listed under its own id alone
# ran none of its leaves.
def rw_ran($x; $r; $inv):
  (reduce $r[] as $j ({}; .[$j.name] //= $j)) as $by
  | [$r[] | select(of_job($x))] as $mine
  | [$inv.defs[] | select(.caller == $x and (.left_out | not))] as $cdefs
  | if ($mine | length) == 0 then {listed: false, conclusion: null, missing: [$x]}
    else {listed: true, conclusion: ([$mine[].conclusion] | ended),
          missing: (if ($cdefs | length) > 0 and any($mine[]; .name != $x) then rw_missing($cdefs; $by) else [] end)} end;
# What one replacement run (its jobs, the input) holds for a work: its first owed job, or changes,
# that is lost (the run is spent, WK14 and WK15) and that failed as an entry (WK14b), its first job
# of any kind that is CL4, its own ci-ok and pr-title (dispatch) among them (the run was cancelled
# whole, WK12d), its changes, its lost jobs (for attempt 2), how it stands for each owed job of the
# run before, and how it ran each owed ci.yaml job (rw_ran).
def rw_analysis($inv; $owed_ids; $before; $owed; $classes; $out):
  . as $r
  | [$r[] | select(.judged and ((.cid | IN($owed_ids[])) or .name == "changes"))] as $rel
  | rw_lost_set($r; $inv; rw_unselected($classes; $out)) as $rlost
  | {spent: ([$rel[] | select(.status == "completed" and rw_lost)] | first),
     failure: ([$rel[] | select(.status == "completed" and rw_failure)] | first),
     whole: ([$r[] | select(.status == "completed" and .row == "CL4")] | first),
     changes: ([$r[] | select(.name == "changes")] | first),
     lost: [$rel[] | select(.i | IN($rlost[])) | .name],
     match: [$owed[] as $n | ([$before[] | select(.name == $n)] | first) as $b | select($b != null)
             | {name: $n, cid: $b.cid} + rw_match($b; $r; $inv)],
     ran: [$owed_ids[] as $x | {cid: $x} + rw_ran($x; $r; $inv)]};
# The instances of a caller that the run before lists by at least one leaf and does not list yet
# (WK12b): each definition of its called file, and each leg of a literal matrix, that no name of
# the run lists, where a matrix job listed once under its bare id stands for every leg.
def rw_unlisted($before; $inv; $owed_ids):
  (reduce $before[] as $j ({}; .[$j.name] = $j)) as $by
  | [$owed_ids[] as $x
     | select(any($before[]; .name | startswith($x + " / ")))
     | rw_missing([$inv.defs[] | select(.caller == $x and (.left_out | not))]; $by)[]];
'

# _replace_work_say <text>...: one line of the verdict's own account on stderr. It never starts
# `ci-ok-replace: `, which a class line starts with.
_replace_work_say() { printf 'ci-ok-replace verdict: %s\n' "$*" >&2; }

# _replace_work_jqr <program> <jq argument>...: jq with ci-ok.jq on its path and the prelude above
# in front of the program.
_replace_work_jqr() {
  local program=$1
  shift
  jq -L "$replace_dir" "$_replace_work_jq$program" "$@"
}

# _replace_work_need <mode> <variable>...: returns 1, having said which, when one is empty.
_replace_work_need() {
  local mode=$1 input
  shift
  for input in "$@"; do
    if [ -z "${!input:-}" ]; then
      echo "::error::ci-ok-replace.sh $mode needs $input in its environment" >&2
      return 1
    fi
  done
}

# replace_work_cause <cause> <argument>...: the one line of text each cause of `no-replacement`
# gives, so each cause has words of its own. The causes of a replacement that cannot be made are
# `inputs`, `upload`, `outputs`, `outputs-base`, `base-read`, `base-download`, `base-file`,
# `base-sha` and `refused`, and the third cancel is `third`. Returns 1, printing nothing, for a
# cause it has no words for.
replace_work_cause() {
  case ${1:-} in
    inputs) echo "the group's ci.yaml declares no workflow_dispatch input $2, which a replacement run needs" ;;
    upload) echo "the upload of merge-group-work failed, so no replacement run was dispatched" ;;
    outputs) echo "changes succeeded on run $2 with no changes-outputs artifact, so no replacement run was dispatched" ;;
    outputs-base) echo "changes succeeded on run $2 with no base output, so the base it measured against is unknown" ;;
    base-read) echo "the read of run $2's artifacts failed, so whether changes committed its base is unknown" ;;
    base-download) echo "the download of run $2's changes-base artifact failed, so the base changes committed is unknown" ;;
    base-file) echo "run $2's changes-base artifact holds no changes-base.txt, so the base changes committed is unknown" ;;
    base-sha) echo "the changes-base.txt of run $2 holds no commit sha, so the base changes committed is unknown" ;;
    refused) echo "GitHub refused the dispatch: $2 $3" ;;
    third) echo "the third cancel from outside of $2 in this group" ;;
    queue) echo "the queue no longer holds this group" ;;
    cancelled) echo "replacement run $2 was cancelled" ;;
    changes) echo "replacement run $2: changes ended $3" ;;
    no-changes) echo "replacement run $2 has no changes job" ;;
    not-run) echo "replacement run $2 did not run $3" ;;
    no-artifact) echo "replacement run $2 has no changes-outputs artifact" ;;
    failed) echo "the group fails already: $2 failed" ;;
    ended) echo "the group fails already: $2 ended $3" ;;
    replacement-failed) echo "the group fails already: $2 of replacement run $3 ended $4" ;;
    replacement-changes) echo "the group fails already: changes of replacement $2 ended $3" ;;
    lost) echo "the group fails already: $2 has no replacement: $3" ;;
    *) return 1 ;;
  esac
}

# replace_title_fields <title>: prints `<run> <work> <attempt> <head>` when the title is a
# replacement title, and nothing otherwise (a dispatch's own run name, say).
replace_title_fields() {
  _replace_work_jqr '$title | rw_title? // empty | "\(.run) \(.work) \(.attempt) \(.head)"' -n -r --arg title "$1"
}

# replace_work_ids '<listed job name>': prints each ci.yaml job id a definition that renders the
# name belongs to (its caller's for a job of a called workflow), one a line: one id is the job's
# work when no producer of it is lost (`inventory: every job of a whole run has one work`).
replace_work_ids() {
  local inv
  inv=$(replace_inventory) || return 1
  jq -r --arg name "$1" '[.defs[] | select((.names // []) | index([$name])) | .caller // .id] | unique[]' "$inv"
}

# replace_work_two_producers: prints each judged ci.yaml job with two producers or more other than
# changes, by ci.yaml's needs and the producers map, with them (`inventory: no judged job is owed
# by two works`): the rule "one work for each job" has no answer for such a job.
replace_work_two_producers() {
  local inv
  inv=$(replace_inventory) || return 1
  _replace_work_jqr '
    $inv[0] as $inv | rw_needs($inv) as $needs | rw_waits($inv) as $waits | ($inv.exempt // []) as $exempt
    | $needs | keys[] | select(IN($exempt[]) | not) as $x
    | [(($needs[$x] // []) + ($waits[$x] // []))[] | select(. != "changes" and . != $x)] | unique
    | select(length > 1) | "\($x): \(join(", "))"' -r --slurpfile inv "$inv" -n
}

# Every file the verdict writes under CI_OK_REPLACE_STATE goes through
# `.github/scripts/runner-shutdown.sh#_runner_shutdown_write`, sourced before this module.

# _replace_work_put <jq argument>... <program>: one change of the state file, whole or not at all.
_replace_work_put() { _runner_shutdown_write "$_rw_state" jq -c "$@" "$_rw_state"; }

# _replace_work_lock <lock file>: takes the lock of the state, flock(1) on that file, on a
# descriptor (_rw_lock) that the verdict keeps open until it returns. So one verdict at a time
# reads the state, decides, dispatches and records what it did: a call made beside another waits
# for it and then reads what it wrote, and two calls never make two dispatches. A free lock is
# taken at once. A lock another call holds is waited for until a minute before the earlier of the
# job's and the step's limits, as `.github/scripts/gh-read.sh#_gh_read_deadline` reads them from
# JOB_TIMEOUT_MINUTES and STEP_TIMEOUT_MINUTES, so that the caller can still write what it read;
# the wait is measured on the real clock ($EPOCHSECONDS), as flock waits. With no limit it can read
# (none named, a value that is no whole number, or no Runner.Worker among its parents), it waits as
# long as the other call holds the lock. flock exits 1 where another call holds the lock (-n) or
# held it to the end of the wait (-w), and 64 or more where it fails itself. Returns 1, having said
# which, when it did not take the lock: as after a read GitHub refused, the call then reads and
# writes nothing, and it never goes on unlocked.
_replace_work_lock() {
  local limit left status why
  exec {_rw_lock}>> "$1" || return 1
  flock -n "$_rw_lock" && return 0
  status=$?
  why="flock could not take the lock of $CI_OK_REPLACE_STATE"
  if [ "$status" -eq 1 ] && ! limit=$(_gh_read_deadline); then
    flock "$_rw_lock" && return 0
  elif [ "$status" -eq 1 ]; then
    left=$((${limit%% *} - EPOCHSECONDS - 60))
    if [ "$left" -le 0 ]; then
      why="another verdict holds the lock of $CI_OK_REPLACE_STATE, and this ${limit#* }'s limit is a minute away or less, too near to wait for it"
    else
      status=0
      flock -w "$left" "$_rw_lock" || status=$?
      [ "$status" -ne 0 ] || return 0
      [ "$status" -ne 1 ] || why="another verdict held the lock of $CI_OK_REPLACE_STATE until a minute before this ${limit#* }'s limit"
    fi
  fi
  echo "::warning::$why, so this verdict reads nothing and leaves the state as it is" >&2
  exec {_rw_lock}>&-
  return 1
}

# _replace_work_classes <jobs file> <facts file> [<run id>]: the facts of every job of the file
# (rw_enrich), each ended job that the verdict classes with its class: in the run before those
# rw_enrich names, in a replacement run (<run id>) every one. The class line of a job of the run
# before goes to stderr; a replacement run's jobs get a line of the verdict's own account instead,
# its own ci-ok among them. A job that ended success or skipped is CL2 or CL3 by its record alone.
# The class of any other ended job does not change (a re-run gets a job id of its own), so the
# classifier's answer for it (its row and kind, and a CL9 job's producer) is kept in
# replace/classes/<job id> for every later read, as the classifier keeps it within one. Returns 1
# when the classifier could not read a job.
_replace_work_classes() {
  local file=$1 facts=$2 run=${3:-} i id name conclusion job class row kind producer pcid memo
  local replace_jobs=$file
  local -a objects=()
  _replace_work_jqr 'rw_enrich($inv[0]; $run != "")' -c --slurpfile inv "$_rw_inv" --arg run "$run" "$file" > "$facts.base" || return 1
  mapfile -t objects < <(jq -c '.[]' "$file")
  mkdir -p "$_rw_dir/classes" || return 1
  : > "$facts.rows"
  while IFS=$'\t' read -r i id name conclusion; do
    memo=$_rw_dir/classes/$id
    producer=
    case $conclusion in
      success) class='CL2 success' ;;
      skipped) class='CL3 skipped' ;;
      *)
        if [ -s "$memo" ]; then
          IFS=$'\t' read -r class producer < "$memo"
        else
          job=${objects[$i]}
          class=$(replace_class "$job") || return 1
          [ "${class%% *}" != CL9 ] || producer=$(replace_producer "$job") || return 1
          _runner_shutdown_write "$memo" printf '%s\t%s\n' "$class" "$producer" || return 1
        fi
        ;;
    esac
    row=${class%% *} kind=${class#* }
    pcid=
    [ -z "$producer" ] || pcid=$(_replace_work_jqr '(rw_names($inv[0])[$p].cid) // ($p | split(" / ") | .[0])' \
      -r -n --slurpfile inv "$_rw_inv" --arg p "$producer")
    if [ -z "$run" ]; then
      replace_class_line "$name" "$row" "$kind" >&2
    else
      _replace_work_say "replacement run $run: $name is $row ($kind)"
    fi
    printf '%s\t%s\t%s\t%s\t%s\n' "$i" "$row" "$kind" "$producer" "$pcid" >> "$facts.rows"
  done < <(jq -r '.[] | select(.classed and .status == "completed") | [.i, .id, .name, (.conclusion // "")] | @tsv' "$facts.base")
  jq -c --rawfile rows "$facts.rows" '
    (reduce ($rows | split("\n")[] | select(. != "") | split("\t")) as $r ({};
      .[$r[0]] = {row: $r[1], kind: $r[2], producer: (if $r[3] == "" then null else $r[3] end),
                  pcid: (if $r[4] == "" then null else $r[4] end)})) as $by
    | map(. + ($by[(.i | tostring)] // {}))' "$facts.base" > "$facts"
}

# _replace_work_artifact <name> <run id> [<changes job JSON>]: prints what the run's artifact of
# that name holds, as one JSON value, or `null` where the run lists none, and returns 0.
#   changes-outputs  the one made within that changes job of GitHub's run attempt 1, at or after
#                    its start and at or before its end, and not expired: GitHub lists a run's
#                    artifacts for the run and not for an attempt, so one a later attempt
#                    uploaded is never read. It prints its changes-outputs.json, an object of
#                    strings, or `null` where the file is missing or holds no such object.
#   changes-base     any one the complete list holds, whenever it was made and whatever the step
#                    that uploads it concluded, which is never read: the list is the boundary
#                    (.github/ci-notes/ci-job-ci-ok.md#the-callers-contract). It takes no job. An
#                    expired one or one with no URL gives return 3 without a download request;
#                    otherwise it prints the commit its changes-base.txt holds, as a JSON string.
# Returns 1 when GitHub refused the list at every attempt gh-read.sh made, and 3 when it refused
# the zip at every attempt, the zip is no zip that could be read, or a listed changes-base is
# expired or has no download URL; for changes-base, 4 when the zip holds no changes-base.txt,
# and 5 when that file holds no commit sha: exactly 40 lower-case hex digits, optionally a newline.
_replace_work_artifact() {
  local name=$1 run=$2 changes=${3:-null} list artifact url zip status=0 value
  if ! list=$(gh_read gh api --paginate "repos/$GITHUB_REPOSITORY/actions/runs/$run/artifacts?name=$name&per_page=100" \
    --jq '.artifacts[]'); then
    echo "::warning::GitHub refused the $name artifacts of run $run at every attempt gh-read.sh made" >&2
    return 1
  fi
  # Several changes-base are not expected on attempt 1, where one step uploads it once: where the
  # list holds several, the newest by created_at is the one read.
  artifact=$(_replace_work_jqr '
    ($job.started_at | rw_epoch) as $from | ($job.completed_at | rw_epoch) as $to
    | [.[] | select(.name == $name)]
    | if $name == "changes-base" then max_by(.created_at | rw_epoch)
      else [.[] | select((.expired | not) and $from != null and $to != null
          and ((.created_at | rw_epoch) as $t | $t >= $from and $t <= $to))] | first end' \
    -s -c --argjson job "$changes" --arg name "$name" <<<"$list") || return 1
  url=$(jq -r '.archive_download_url // empty' <<<"$artifact") || return 1
  # A listed changes-base that is expired or has no URL is the download state (3), not absence.
  if [ "$name" = changes-base ] && [ "$artifact" != null ]; then
    if [ "$(jq -r '.expired == true' <<<"$artifact")" = true ]; then
      echo "::warning::the changes-base artifact of run $run is expired" >&2
      return 3
    fi
    if [ -z "$url" ]; then
      echo "::warning::the changes-base artifact of run $run has no archive_download_url" >&2
      return 3
    fi
  fi
  if [ -z "$url" ]; then
    echo null
    return 0
  fi
  zip=$_rw_tmp/$name-$run.zip
  # Keep the bash -c program constant; pass values as positional arguments.
  if ! gh_read bash -c 'gh api "$1" > "$2"' replace-work-zip "$url" "$zip" > /dev/null; then
    echo "::warning::GitHub refused the $name artifact of run $run at every attempt gh-read.sh made" >&2
    return 3
  fi
  # A zip that is no zip is a read that failed (2).
  value=$(python3 - "$zip" "$name" <<'PY'
import json, re, sys, zipfile
try:
    archive = zipfile.ZipFile(sys.argv[1])
except zipfile.BadZipFile:
    sys.exit(2)
name = sys.argv[2]
member = {"changes-outputs": "changes-outputs.json", "changes-base": "changes-base.txt"}[name]
try:
    data = archive.read(member)
except KeyError:
    data = None
if name == "changes-outputs":
    try:
        value = None if data is None else json.loads(data)
    except ValueError:
        value = None
    if not isinstance(value, dict) or not all(isinstance(item, str) for item in value.values()):
        value = None
else:
    if data is None:
        sys.exit(4)
    match = re.fullmatch(rb"([0-9a-f]{40})\n?", data)
    if not match:
        sys.exit(5)
    value = match.group(1).decode()
print(json.dumps(value, separators=(",", ":")))
PY
) || status=$?
  case $status in
    0) printf '%s\n' "$value" ;;
    4)
      echo "::warning::the $name artifact of run $run holds no changes-base.txt" >&2
      return 4
      ;;
    5)
      echo "::warning::the changes-base.txt of run $run holds no commit sha" >&2
      return 5
      ;;
    *)
      echo "::warning::the $name artifact of run $run is no zip that could be read" >&2
      return 3
      ;;
  esac
}

# _replace_work_run <run id>: the replacement run at GitHub's run attempt 1, its run object and its
# jobs, in replace/runs/<id>.run.json and .jobs.json. A run read completed is kept and not read
# again; a re-run of it is never read (WK14c). Returns 1 when GitHub refused a read.
_replace_work_run() {
  local id=$1 run jobs
  [ ! -e "$_rw_dir/runs/$id.done" ] || return 0
  if ! run=$(gh_read gh api "repos/$GITHUB_REPOSITORY/actions/runs/$id/attempts/1") ||
    ! jobs=$(gh_read gh api --paginate "repos/$GITHUB_REPOSITORY/actions/runs/$id/attempts/1/jobs?per_page=30" --jq '.jobs[]'); then
    echo "::warning::GitHub refused replacement run $id at attempt 1, or its jobs, at every attempt gh-read.sh made" >&2
    return 1
  fi
  _runner_shutdown_write "$_rw_dir/runs/$id.run.json" jq -c . <<<"$run" || return 1
  _runner_shutdown_write "$_rw_dir/runs/$id.jobs.json" jq -s -c . <<<"$jobs" || return 1
  if [ "$(jq -r .status "$_rw_dir/runs/$id.run.json")" = completed ]; then
    _runner_shutdown_write "$_rw_dir/runs/$id.done" true || return 1
  fi
}

# _replace_work_find <work> <attempt>: prints the id of the run that answers a dispatch with no run
# id yet, or nothing while the run list shows none: a run of ci.yaml on HEAD_REF at HEAD_SHA
# whose title is the replacement title of this run, work and attempt and whose `actor` is
# github-actions[bot], the account of the dispatch. `actor` is the account of the original
# dispatch, which a re-run does not change; `triggering_actor` is never read. Returns 1 when
# GitHub refused the list.
_replace_work_find() {
  local branch=${HEAD_REF#refs/heads/} list query
  query=$(jq -n -r --arg branch "$branch" --arg sha "$HEAD_SHA" '"event=workflow_dispatch&branch=\($branch | @uri)&head_sha=\($sha)&per_page=100"')
  if ! list=$(gh_read gh api --paginate "repos/$GITHUB_REPOSITORY/actions/workflows/ci.yaml/runs?$query" --jq '.workflow_runs[]'); then
    echo "::warning::GitHub refused the dispatch runs of ci.yaml on $branch at every attempt gh-read.sh made" >&2
    return 1
  fi
  _replace_work_jqr '
    [.[] | select(.head_sha == $sha and .head_branch == $branch and .actor.login == "github-actions[bot]")
     | (.display_title | rw_title?) as $t
     | select($t.run == $run and $t.work == $work and $t.attempt == $attempt and $t.head == $sha)]
    | sort_by(.id) | first | .id // empty' -s -r --arg run "$GITHUB_RUN_ID" --arg work "$1" --arg attempt "$2" \
    --arg sha "$HEAD_SHA" --arg branch "$branch" <<<"$list"
}

# _replace_work_head: prints the commit HEAD_REF names, or nothing when the branch is gone; 1 when
# GitHub refused the read. One `git ls-remote`, which spends no REST budget, as ci-ok-hold.sh reads.
_replace_work_head() {
  local refs
  if ! refs=$(GIT_TERMINAL_PROMPT=0 gh_read timeout 30 git ls-remote "$GITHUB_SERVER_URL/$GITHUB_REPOSITORY.git" "$HEAD_REF"); then
    echo "::warning::GitHub refused the ref $HEAD_REF at every attempt gh-read.sh made" >&2
    return 1
  fi
  awk -v ref="$HEAD_REF" '$2 == ref { print $1 }' <<<"$refs"
}

# _replace_work_post <work> <attempt> <ids JSON>: the one dispatch of a replacement run (WK7,
# WK14), on HEAD_REF, naming the replaced run, the work and the attempt; <ids JSON> is the work's
# own ci.yaml job ids, which the state keeps beside its dispatches. The dispatch is written to the
# state as sent before the request goes, so it is made once whatever happens to its answer, and
# the answer after it: `run` (200 with a run id), `accepted` (another 2xx: the run list shows the
# run later, WK8), `refused` (4xx, WK9) or `unanswered` (5xx or no answer: the request may have
# made a run, WK10). Never repeated: no ladder, and a refusal for the rate limit is a refusal.
_replace_work_post() {
  local work=$1 attempt=$2 status=0 code body answer run='' message=''
  _replace_work_put --arg w "$work" --argjson a "$attempt" --argjson at "$_rw_now" --argjson ids "$3" \
    '.works[$w].ids = $ids | .works[$w].dispatches += [{attempt: $a, at: $at, answer: "sent", run: null}]' || return 1
  _replace_work_say "dispatching attempt $attempt of the work $work on $HEAD_REF"
  timeout "${CI_OK_REPLACE_POST_SECONDS:-30}" gh api -i --method POST "repos/$GITHUB_REPOSITORY/actions/workflows/ci.yaml/dispatches" \
    -f "ref=$HEAD_REF" -f "inputs[replaces-run]=$GITHUB_RUN_ID" -f "inputs[job]=$work" -f "inputs[attempt]=$attempt" \
    -F return_run_details=true > "$_rw_tmp/post.out" 2> "$_rw_tmp/post.err" || status=$?
  cat "$_rw_tmp/post.err" >&2
  code=$(sed -n '1s/\r$//; 1s|^HTTP/[0-9.]* \([0-9][0-9][0-9]\).*|\1|p' "$_rw_tmp/post.out")
  body=$(awk 'started { print } /^\r?$/ { started = 1 }' "$_rw_tmp/post.out")
  case $code in
    200)
      run=$(jq -r '.workflow_run_id // empty' <<<"$body" 2> /dev/null || true)
      answer=accepted
      [ -z "$run" ] || answer=run
      ;;
    2??) answer=accepted ;;
    4??)
      answer=refused
      message=$(jq -r '.message // empty' <<<"$body" 2> /dev/null || true)
      [ -n "$message" ] || message=$(sed -n '1s/\r$//; 1s|^HTTP/[0-9.]* [0-9]* *||p' "$_rw_tmp/post.out")
      ;;
    *) answer=unanswered ;;
  esac
  _replace_work_say "the dispatch of attempt $attempt of $work was answered ${code:-nothing} (exit $status): $answer${run:+, run $run}"
  _replace_work_put --arg w "$work" --arg answer "$answer" --arg code "$code" --arg message "$message" --arg run "$run" \
    '.works[$w].dispatches[-1] += {answer: $answer, status: $code, message: $message, run: (if $run == "" then null else ($run | tonumber) end)}'
}

# _replace_work_no <work> <cause>: the work has no replacement, for that cause, which the state
# keeps as the work's cause and this read's results give as its result.
_replace_work_no() {
  _replace_work_put --arg w "$1" --arg c "$2" '.works[$w].cause = $c' || return 1
  jq -n -c --arg w "$1" --arg c "$2" '{work: $w, state: "no", cause: $c}' >> "$_rw_tmp/results"
}

# _replace_work_first <work> <ids JSON> <state>: a work before its first dispatch, in
# replace_verdict's scope: WK1, WK4, then WK5 and WK6; WK3 is read just before the dispatch
# itself. Its result goes to this read's results, or its dispatch waits in `posts`. Where changes
# did not succeed, the run's changes-base artifact is read once, before the record is written. A
# complete list that holds none is `none`; a failed list read, a listed changes-base that is
# expired, has no URL or whose zip could not be read, one with no changes-base.txt and one whose
# file holds no commit sha are unknown, so each gives its own no-replacement cause and no record.
_replace_work_first() {
  local work=$1 ids=$2 state=$3 cause='' upload_outcome record base=null base_status=0
  record=$(jq -r '.record // false' <<<"$state")
  if [ -n "$missing" ]; then
    cause=$(replace_work_cause inputs "$missing")
  elif [ "$changes_result" = success ] && [ "$outputs" = null ]; then
    cause=$(replace_work_cause outputs "$GITHUB_RUN_ID")
  elif [ "$changes_result" = success ] && [ -z "$(jq -r '.base // ""' <<<"$outputs")" ]; then
    cause=$(replace_work_cause outputs-base "$GITHUB_RUN_ID")
  elif [ "$record" != true ] && [ "$changes_result" != success ]; then
    base=$(_replace_work_artifact changes-base "$GITHUB_RUN_ID") || base_status=$?
    case $base_status in
      0) ;;
      1) cause=$(replace_work_cause base-read "$GITHUB_RUN_ID") ;;
      3) cause=$(replace_work_cause base-download "$GITHUB_RUN_ID") ;;
      4) cause=$(replace_work_cause base-file "$GITHUB_RUN_ID") ;;
      5) cause=$(replace_work_cause base-sha "$GITHUB_RUN_ID") ;;
      *) return 1 ;;
    esac
  fi
  if [ -z "$cause" ]; then
    upload_outcome=$(jq -r '.upload // empty' <<<"$state")
    if [ -z "$upload_outcome" ] && [ -n "${MERGE_GROUP_WORK_UPLOAD:-}" ] && [ "$record" = true ]; then
      upload_outcome=$MERGE_GROUP_WORK_UPLOAD
      _replace_work_put --arg u "$upload_outcome" '.upload = $u' || return 1
    fi
    if [ "$record" != true ]; then
      mkdir -p "$record_dir" || return 1
      # base_sha is the commit the run before's changes measured its change against, and
      # base_source where it was read: the output `base` where changes succeeded
      # (changes-outputs), else the commit of the changes-base artifact the run's complete list
      # holds (changes-base), else null where that list holds none (none). The script finds no
      # base of its own. event_base_sha is the event's own base (the header says why the two
      # differ).
      _runner_shutdown_write "$record_dir/merge-group-work.json" jq -n -c --arg event "$BASE_SHA" --arg head "$HEAD_SHA" \
        --arg result "$changes_result" --argjson out "$outputs" --argjson base "$base" '
        (if $result == "success" and $out != null then $out else null end) as $out
        | {base_sha: (($out.base // $base // "") | if . == "" then null else . end),
           base_source: (if $result == "success" then "changes-outputs" elif $base != null then "changes-base" else "none" end),
           event_base_sha: $event, head_sha: $head,
           changes: ({result: $result} + (if $out != null then {outputs: $out} else {} end))}' || return 1
      _replace_work_put '.record = true' || return 1
      upload_outcome=
    fi
    case $upload_outcome in
      '')
        jq -n -c --arg w "$work" '{work: $w, state: "upload"}' >> "$_rw_tmp/results"
        return
        ;;
      failure) cause=$(replace_work_cause upload) ;;
      success)
        posts+=("$work"$'\t'1$'\t'"$ids")
        return 0
        ;;
    esac
  fi
  _replace_work_no "$work" "$cause"
}

# replace_verdict <jobs file>: the `verdict` mode (the header says what it prints), under the lock
# of the state (_replace_work_lock), which it gives back when it returns.
replace_verdict() {
  if [ "$#" -ne 1 ] || [ ! -f "$1" ]; then
    echo "ci-ok-replace.sh: usage: ci-ok-replace.sh verdict <jobs file>" >&2
    return 2
  fi
  local jobs_file=$1
  _replace_work_need verdict GITHUB_REPOSITORY GITHUB_SERVER_URL GITHUB_RUN_ID BASE_SHA HEAD_SHA HEAD_REF \
    CI_OK_REPLACE_STATE || return 1
  case ${MERGE_GROUP_WORK_UPLOAD:-} in
    '' | success | failure) ;;
    *)
      echo "::error::ci-ok-replace.sh verdict reads MERGE_GROUP_WORK_UPLOAD as empty, success or failure, and was given $MERGE_GROUP_WORK_UPLOAD" >&2
      return 1
      ;;
  esac
  if ! jq -e 'type == "array"' "$jobs_file" > /dev/null 2>&1; then
    echo "::error::ci-ok-replace.sh verdict was given $jobs_file, which holds no JSON array of the run's jobs" >&2
    return 1
  fi
  local _rw_dir=$CI_OK_REPLACE_STATE/replace _rw_tmp _rw_state _rw_inv _rw_now _rw_workflow _rw_lock status
  local record_dir=$CI_OK_REPLACE_STATE/merge-group-work
  _rw_state=$_rw_dir/state.json
  _rw_workflow=${CI_OK_WORKFLOW:-$replace_dir/../workflows/ci.yaml}
  mkdir -p "$_rw_dir/runs" || return 1
  _replace_work_lock "$_rw_dir/lock" || return 1
  _replace_work_verdict "$jobs_file"
  status=$?
  exec {_rw_lock}>&-
  return "$status"
}

# _replace_work_verdict <jobs file>: the verdict itself, in replace_verdict's scope and under its
# lock: every read and write of the state, the decision and the dispatch.
_replace_work_verdict() {
  local jobs_file=$1
  [ -s "$_rw_state" ] || _runner_shutdown_write "$_rw_state" echo '{"works": {}}' || return 1
  _rw_tmp=$(mktemp -d "$replace_scratch/verdict.XXXXXX") || return 1
  # What the group's tree says does not change during the verdict job, so it is read once for the
  # whole job and kept in replace/tree beside the path of the ci.yaml it was read from: the
  # inventory, given to the classifier as its own for this run of the script; that inventory
  # without the steps' text, which only the classifier reads; ci-ok's classes (ci-ok-classes.sh);
  # and the inputs a replacement run needs that ci.yaml does not declare (WK1).
  local tree_key tree=$_rw_dir/tree classes missing inputs
  tree_key=$(readlink -f "$_rw_workflow" 2> /dev/null || printf '%s' "$_rw_workflow")
  if [ "$(cat "$tree/for" 2> /dev/null)" = "$tree_key" ]; then
    cp "$tree/inventory.json" "$replace_scratch/inventory.json" || return 1
  else
    rm -rf "$tree"
    mkdir -p "$tree" || return 1
    _rw_inv=$(replace_inventory) || return 1
    if ! classes=$("$replace_dir/ci-ok-classes.sh" "$_rw_workflow"); then
      echo "::error::ci-ok-replace.sh could not read ci-ok's classes off $_rw_workflow" >&2
      return 1
    fi
    inputs=$(yq -o=json '.on.workflow_dispatch.inputs // {} | keys' "$_rw_workflow") || return 1
    { _runner_shutdown_write "$tree/inventory.json" cat "$_rw_inv" &&
      _runner_shutdown_write "$tree/slim.json" jq -c 'del(.defs[].steps)' "$_rw_inv" &&
      _runner_shutdown_write "$tree/classes.json" printf '%s\n' "$classes" &&
      _runner_shutdown_write "$tree/missing" jq -r '["replaces-run", "job", "attempt"] - . | join(", ")' <<<"$inputs" &&
      _runner_shutdown_write "$tree/for" printf '%s\n' "$tree_key"; } || return 1
  fi
  _rw_inv=$tree/slim.json
  classes=$(<"$tree/classes.json")
  missing=$(<"$tree/missing")
  _rw_now=$(date -u +%s) || return 1
  # Annotations and logs of ended jobs do not change, so a verdict keeps them for its later calls:
  # in the cache its caller names (the ci-ok job names one for both waits and its verdict step, and
  # a wait that names none hands each verdict it runs its own), else in replace/cache, since a cache
  # under this run's own scratch would end with this call.
  case ${RUNNER_SHUTDOWN_CACHE:-} in
    '' | "$replace_scratch"/*) export RUNNER_SHUTDOWN_CACHE=$_rw_dir/cache ;;
  esac

  # The class of every ended job of the run before; WK19: a CL4 on any job the verdict classes,
  # pr-title among them, is a whole run cancelled: no job gets a line, and nothing is dispatched.
  _replace_work_classes "$jobs_file" "$_rw_tmp/before.json" || return 1
  if jq -e 'any(.[]; .row == "CL4")' "$_rw_tmp/before.json" > /dev/null; then
    _replace_work_say "the whole run was cancelled (CL4), so no job gets a line (WK19)"
    rm -f "$_rw_dir/replaced-changes.json"
    return 0
  fi

  local state plan outputs=null changes_json changes_result
  state=$(<"$_rw_state")
  plan=$(_replace_work_jqr 'rw_plan($inv[0]; $classes; $state.before_outputs.outputs; ($state.works // {}))' -c \
    --slurpfile inv "$_rw_inv" --argjson classes "$classes" --argjson state "$state" "$_rw_tmp/before.json") || return 1
  local works_count failures_count group_now has_outputs
  IFS=$'\t' read -r works_count failures_count changes_result has_outputs group_now < <(jq -r --argjson state "$state" \
    '[(.works | length), (.failures | length), (.changes.conclusion // "absent"), ($state | has("before_outputs")),
      ($state.group_cause // "")] | @tsv' <<<"$plan")
  changes_json=$(jq -c '.changes // {}' <<<"$plan")

  # The run before's changes-outputs, read once, before any record is written (WK4), when a work
  # could still be dispatched.
  if [ "$works_count" -gt 0 ] && [ "$changes_result" = success ] && [ -z "$missing" ] && [ -z "$group_now" ] &&
    [ "$failures_count" -eq 0 ] && [ "$has_outputs" = false ]; then
    outputs=$(_replace_work_artifact changes-outputs "$GITHUB_RUN_ID" "$changes_json") || return 1
    _replace_work_put --argjson o "$outputs" '.before_outputs = {outputs: $o}' || return 1
    state=$(<"$_rw_state")
    plan=$(_replace_work_jqr 'rw_plan($inv[0]; $classes; $state.before_outputs.outputs; ($state.works // {}))' -c \
      --slurpfile inv "$_rw_inv" --argjson classes "$classes" --argjson state "$state" "$_rw_tmp/before.json") || return 1
  fi
  outputs=$(jq -c '.before_outputs.outputs // null' <<<"$state")

  # A failure of the entry in the run before, or a pr-title that ended neither success nor
  # skipped, fails the group (WK2, WK22), on this read and every later one; a consumer's work whose
  # producer is now found lost is folded into the producer's work.
  local first_failure group_failure=''
  local -a failure_words=()
  first_failure=$(jq -r '.failures[0] // empty | @tsv' <<<"$plan")
  if [ -n "$first_failure" ]; then
    IFS=$'\t' read -r -a failure_words <<<"$first_failure"
    group_failure=$(replace_work_cause "${failure_words[@]}") || return 1
  fi
  _replace_work_put --argjson folded "$(jq -c .folded <<<"$plan")" --arg c "$group_failure" \
    'reduce ($folded | to_entries[]) as $f (.; .works[$f.key].folded_into = $f.value)
     | if $c != "" and (.group_cause // "") == "" then .group_cause = $c else . end' || return 1

  # Every replacement run the state knows, of every work, folded ones too: a dispatch with no run
  # id is looked for in the run list, and each run is read at GitHub's attempt 1 and classed.
  local work attempt run_id found
  while IFS=$'\t' read -r work attempt; do
    found=$(_replace_work_find "$work" "$attempt") || return 1
    if [ -n "$found" ]; then
      _replace_work_say "the dispatch of attempt $attempt of $work is answered by run $found"
      _replace_work_put --arg w "$work" --argjson a "$attempt" --argjson run "$found" \
        '.works[$w].dispatches |= map(if .attempt == $a then .run = $run else . end)' || return 1
    fi
  done < <(jq -r '.works | to_entries[] | .key as $w | .value.dispatches[]?
    | select(.run == null and (.answer == "sent" or .answer == "accepted" or .answer == "unanswered")) | [$w, .attempt] | @tsv' "$_rw_state")
  while IFS= read -r run_id; do
    _replace_work_run "$run_id" || return 1
    _replace_work_classes "$_rw_dir/runs/$run_id.jobs.json" "$_rw_tmp/run-$run_id.json" "$run_id" || return 1
  done < <(jq -r '[.works[].dispatches[]? | .run | numbers] | unique[]' "$_rw_state")

  # The analysis of each known run for the work it serves: for an active work by its owed jobs of
  # this read, for a folded one by its own.
  state=$(<"$_rw_state")
  local analyses='{}' owed_ids owed analysis
  while IFS=$'\t' read -r work run_id; do
    owed_ids=$(jq -c --arg w "$work" '([.works[] | select(.work == $w) | .owed_ids] | first) // .stored_owed[$w] // []' <<<"$plan")
    owed=$(jq -c --arg w "$work" '([.works[] | select(.work == $w) | .owed] | first) // []' <<<"$plan")
    if [ "$owed" = '[]' ]; then
      owed=$(jq -c --argjson ids "$owed_ids" '[.[] | select(.judged and (.cid as $c | $ids | index([$c]))) | .name]' "$_rw_tmp/before.json")
    fi
    analysis=$(_replace_work_jqr 'rw_analysis($inv[0]; $ids; $before[0]; $owed; $classes; $out)' -c --slurpfile inv "$_rw_inv" \
      --argjson ids "$owed_ids" --slurpfile before "$_rw_tmp/before.json" --argjson owed "$owed" --argjson classes "$classes" \
      --argjson out "$outputs" "$_rw_tmp/run-$run_id.json") || return 1
    analyses=$(jq -c --arg w "$work" --arg r "$run_id" --argjson a "$analysis" '.[$w][$r] = $a' <<<"$analyses")
  done < <(jq -r '.works | to_entries[] | .key as $w | .value.dispatches[]? | .run | numbers | [$w, .] | @tsv' <<<"$state")

  # WK14b: a failure of the entry in any replacement run of the group, a spent one or a folded
  # consumer's among them, fails the group before anything else of this read.
  local failure_cause
  if [ "$(jq -r '.group_cause // empty' <<<"$state")" = '' ]; then
    failure_cause=$(jq -r -n --argjson a "$analyses" --argjson state "$state" '
      [$state.works | to_entries[] | .key as $w | .value.dispatches[]? | select(.run != null)
       | ($a[$w][(.run | tostring)].failure // empty) as $f | {run: .run, f: $f}] | first // empty
      | if .f.name == "changes" then ["replacement-changes", (.run | tostring), .f.conclusion]
        else ["replacement-failed", .f.name, (.run | tostring), .f.conclusion] end | @tsv')
    if [ -n "$failure_cause" ]; then
      local -a parts
      IFS=$'\t' read -r -a parts <<<"$failure_cause"
      _replace_work_put --arg c "$(replace_work_cause "${parts[@]}")" '.group_cause = $c' || return 1
    fi
  fi

  # Each active work, in the order of its first lost job: the rows of
  # .github/ci-notes/ci-job-ci-ok.md#the-work-and-its-states. A dispatch this read would make waits
  # in `posts` until every work has been read, so that a cause found for one work stops every
  # dispatch of this read (WK22).
  : > "$_rw_tmp/results"
  local -a posts=()
  local entry cause dispatches wjson ids
  while IFS= read -r wjson; do
    work=$(jq -r .work <<<"$wjson")
    ids=$(jq -c .ids <<<"$wjson")
    state=$(<"$_rw_state")
    cause=$(jq -r --arg w "$work" '.works[$w].cause // empty' <<<"$state")
    if [ -z "$cause" ]; then
      cause=$(jq -r '.group_cause // empty' <<<"$state")
    fi
    if [ -n "$cause" ]; then
      jq -n -c --arg w "$work" --arg c "$cause" '{work: $w, state: "no", cause: $c}' >> "$_rw_tmp/results"
      continue
    fi
    dispatches=$(jq -c --arg w "$work" '.works[$w].dispatches // []' <<<"$state")
    if [ "$dispatches" = '[]' ]; then
      _replace_work_first "$work" "$ids" "$state" || return 1
      continue
    fi
    entry=$(_replace_work_decide "$work" "$wjson" "$dispatches" "$analyses" "$classes") || return 1
    case $entry in
      post\ 2) posts+=("$work"$'\t'2$'\t'"$ids") ;;
      *)
        printf '%s\n' "$entry" >> "$_rw_tmp/results"
        if [ "$(jq -r .state <<<"$entry")" = no ]; then
          _replace_work_put --arg w "$work" --arg c "$(jq -r .cause <<<"$entry")" '.works[$w].cause //= $c' || return 1
        elif [ "$(jq -r '.bad // empty' <<<"$entry")" != '' ]; then
          _replace_work_put --arg c "$(jq -r .bad <<<"$entry")" '.group_cause //= $c' || return 1
        fi
        ;;
    esac
  done < <(jq -c '.works[]' <<<"$plan")

  # The dispatches of this read, each just after its WK3 read of HEAD_REF, unless a work has no
  # replacement or the group fails already (WK22): then none.
  local post head answer_json
  for post in "${posts[@]}"; do
    IFS=$'\t' read -r work attempt ids <<<"$post"
    if [ "$(jq -r '.group_cause // empty' "$_rw_state")" != '' ] || jq -e -s 'any(.[]; .state == "no")' "$_rw_tmp/results" > /dev/null; then
      _replace_work_say "the group fails on this read, so attempt $attempt of $work is not dispatched"
      jq -n -c --arg w "$work" '{work: $w, state: "no", cause: null}' >> "$_rw_tmp/results"
      continue
    fi
    head=$(_replace_work_head) || return 1
    if [ "$head" != "$HEAD_SHA" ]; then
      cause=$(replace_work_cause queue)
      _replace_work_say "$HEAD_REF is ${head:-gone}, not $HEAD_SHA: $cause (WK3)"
      _replace_work_no "$work" "$cause" || return 1
      continue
    fi
    _replace_work_post "$work" "$attempt" "$ids" || return 1
    answer_json=$(jq -c --arg w "$work" '.works[$w].dispatches[-1]' "$_rw_state")
    if [ "$(jq -r .answer <<<"$answer_json")" = refused ]; then
      cause=$(replace_work_cause refused "$(jq -r .status <<<"$answer_json")" "$(jq -r .message <<<"$answer_json")")
      _replace_work_no "$work" "$cause" || return 1
    else
      jq -n -c --arg w "$work" --arg run "$(jq -r '.run // "pending"' <<<"$answer_json")" \
        '{work: $w, state: "replacing", run: $run}' >> "$_rw_tmp/results"
    fi
  done

  _replace_work_render "$plan" || return 1
}

# _replace_work_decide <work> <plan work> <dispatches> <analyses> <classes>: prints the result of a
# work with a dispatch, one JSON object ({work, state, run, cause, lines, bad, replaced_changes}),
# or `post 2` for attempt 2 (WK14). The rows: WK12d first, whenever its latest run holds a CL4 job;
# then WK14 and WK15 while that run is spent; WK11 while it runs; once it completed, WK12c, WK13b,
# WK12b, WK13 and WK12, in that order.
_replace_work_decide() {
  local work=$1 wjson=$2 dispatches=$3 analyses=$4 classes=$5
  local last attempt run analysis spent runjson changes cause must waits='' extra outcome out_r
  last=$(jq -c '.[-1]' <<<"$dispatches")
  attempt=$(jq -r .attempt <<<"$last")
  run=$(jq -r '.run // empty' <<<"$last")
  if [ -z "$run" ]; then
    jq -n -c --arg w "$work" '{work: $w, state: "replacing", run: "pending"}'
    return 0
  fi
  analysis=$(jq -c --arg w "$work" --arg r "$run" '.[$w][$r]' <<<"$analyses")
  # WK12d: the run was cancelled whole, a job of it CL4, its own ci-ok and pr-title (dispatch)
  # among them, which the work does not owe and which count nothing else. It decides before WK14
  # and WK15, since a run cancelled whole often holds a lost owed job too, and no attempt 2 is
  # dispatched for it. Its conclusion `cancelled` is no such proof: GitHub concludes a run
  # `cancelled` when one job of it was cancelled and none failed.
  if [ "$(jq '.whole != null' <<<"$analysis")" = true ]; then
    jq -n -c --arg w "$work" --arg c "$(replace_work_cause cancelled "$run")" '{work: $w, state: "no", cause: $c}'
    return 0
  fi
  # An owed job cancelled from outside spends the run (WK14, WK15); one the work does not owe (the
  # replacement's own pr-title (dispatch) or ci-ok) counts nothing: the owed jobs decide.
  spent=$(jq -r '.spent.name // empty' <<<"$analysis")
  if [ -n "$spent" ]; then
    if [ "$attempt" -eq 1 ]; then
      _replace_work_say "replacement run $run of $work is spent: $spent was lost in it (WK14)"
      echo "post 2"
    else
      jq -n -c --arg w "$work" --arg c "$(replace_work_cause third "$work")" '{work: $w, state: "no", cause: $c}'
    fi
    return 0
  fi
  runjson=$_rw_dir/runs/$run.run.json
  if [ "$(jq -r .status "$runjson")" != completed ]; then
    jq -n -c --arg w "$work" --arg run "$run" '{work: $w, state: "replacing", run: $run}'
    return 0
  fi
  changes=$(jq -c '.changes // null' <<<"$analysis")
  cause=
  if [ "$changes" = null ]; then
    cause=$(replace_work_cause no-changes "$run")
  elif [ "$(jq -r .conclusion <<<"$changes")" != success ]; then
    cause=$(replace_work_cause changes "$run" "$(jq -r '.conclusion // .status' <<<"$changes")")
  fi
  # The outputs of the replacement's changes: what it selects for the work changes (WK13b), and
  # the replaced changes that ci-ok.sh judges the run by.
  out_r=null
  if [ -z "$cause" ] && [ "$work" = changes ]; then
    if [ ! -e "$_rw_dir/runs/$run.outputs.json" ]; then
      out_r=$(_replace_work_artifact changes-outputs "$run" "$changes") || return 1
      _runner_shutdown_write "$_rw_dir/runs/$run.outputs.json" printf '%s\n' "$out_r" || return 1
    fi
    out_r=$(<"$_rw_dir/runs/$run.outputs.json")
    [ "$out_r" != null ] || cause=$(replace_work_cause no-artifact "$run")
  fi
  if [ -n "$cause" ]; then
    jq -n -c --arg w "$work" --arg c "$cause" '{work: $w, state: "no", cause: $c}'
    return 0
  fi
  # WK12b: an owed job of the run before still running or not listed yet, another run of the work
  # (a spent attempt 1, a folded consumer's) still running, or a dispatch of them with no run yet.
  local before_running unlisted others
  before_running=$(jq -r '.running | join(", ")' <<<"$wjson")
  unlisted=$(_replace_work_jqr 'rw_unlisted($before[0]; $inv[0]; $ids) | join(", ")' -r -n --slurpfile inv "$_rw_inv" \
    --slurpfile before "$_rw_tmp/before.json" --argjson ids "$(jq -c .owed_ids <<<"$wjson")") || return 1
  # The other dispatches of the work and of the works folded into it: a run not yet completed at
  # its attempt 1, or a dispatch GitHub did not refuse whose run is not listed yet.
  local other
  others=
  while IFS= read -r other; do
    if [ "$other" = pending ]; then
      others+="${others:+, }a dispatch with no run yet"
    elif [ ! -e "$_rw_dir/runs/$other.done" ]; then
      others+="${others:+, }run $other"
    fi
  done < <(jq -r --arg w "$work" --arg run "$run" '
    .works | to_entries[] | select(.key == $w or .value.folded_into == $w) | .value.dispatches[]?
    | select(.answer != "refused" and ((.run // "") | tostring) != $run) | .run // "pending"' "$_rw_state")
  if [ -n "$before_running" ] || [ -n "$unlisted" ] || [ -n "$others" ]; then
    waits="${before_running:+still running in the run before: $before_running; }${unlisted:+not listed yet in the run before: $unlisted; }${others:+still open: $others}"
    _replace_work_say "replacement run $run of $work has completed, and its lines stay replacing (WK12b): $waits"
    jq -n -c --arg w "$work" --arg run "$run" '{work: $w, state: "replacing", run: $run}'
    return 0
  fi
  # The jobs that must run: for changes, the ci.yaml jobs the replacement's changes selects and
  # ALWAYS_RUN, each judged as a whole (a caller ran when the replacement lists each instance of
  # its file, and its result is ended's over them, so a leaf its own condition skips counts as
  # GitHub counts it); for any other work, its lost jobs, and in attempt 2 the jobs attempt 1 lost
  # too, each by its name.
  local must_ids='[]'
  must='[]'
  if [ "$work" = changes ]; then
    must_ids=$(_replace_work_jqr '$classes.always_run + [$classes.selected_by | keys[] | select(rw_selected($classes; $out))]' \
      -c -n --argjson classes "$classes" --argjson out "$out_r") || return 1
  else
    extra='[]'
    if [ "$attempt" -eq 2 ]; then
      local first
      first=$(jq -r '.[0].run // empty' <<<"$dispatches")
      [ -z "$first" ] || extra=$(jq -c --arg w "$work" --arg r "$first" '.[$w][$r].lost // []' <<<"$analyses")
    fi
    must=$(jq -c --argjson extra "$extra" '(.lost + $extra) | unique' <<<"$wjson")
  fi
  outcome=$(_replace_work_jqr '
    def notrun: select((.listed | not) or (.missing | length) > 0 or .conclusion == "skipped")
      | if (.missing | length) > 0 then .missing[] else (.name // .cid) end;
    ([.match[] | select(.name | IN($must[])) | notrun] + [.ran[] | select(.cid | IN($must_ids[])) | notrun]) as $notrun
    | ([.match[] | select(.listed) | .lines[]] | rw_first_lines) as $lines
    | {notrun: $notrun, lines: $lines,
       bad: ([$lines[] | select(.[1] != "success" and .[1] != "skipped")] | first)}' \
    -c --argjson must "$must" --argjson must_ids "$must_ids" <<<"$analysis")
  if [ "$(jq '.notrun | length' <<<"$outcome")" -gt 0 ]; then
    jq -n -c --arg w "$work" --arg c "$(replace_work_cause not-run "$run" "$(jq -r '.notrun | join(", ")' <<<"$outcome")")" \
      '{work: $w, state: "no", cause: $c}'
    return 0
  fi
  local bad=''
  if [ "$(jq '.bad != null' <<<"$outcome")" = true ]; then
    bad=$(replace_work_cause replacement-failed "$(jq -r '.bad[0]' <<<"$outcome")" "$run" "$(jq -r '.bad[1]' <<<"$outcome")")
  fi
  jq -c --arg w "$work" --arg run "$run" --argjson changes "$changes" --argjson out "$out_r" --arg bad "$bad" '
    {work: $w, state: "replaced", run: $run, lines: .lines, bad: (if $bad == "" then null else $bad end),
     replaced_changes: (if $w == "changes" then {result: $changes.conclusion, outputs: $out} else null end)}' <<<"$outcome"
}

# _replace_work_render <plan>: the lines of this read, from each work's result. When a work has no
# replacement, or the group fails (WK22), every line of every work is `no-replacement`, with that
# work's own cause or the group's, for each owed job that ended in the run before and is no
# failure of the entry itself (that one keeps its own conclusion); a job still running gets no
# line. Otherwise each work's lines: `upload` and `replacing` for each owed job, `replaced` as its
# replacement gives them. Writes or removes replace/replaced-changes.json for `wait`.
_replace_work_render() {
  local plan=$1 group lines nowork lost=''
  group=$(jq -r '.group_cause // empty' "$_rw_state")
  # The first work of the plan with no replacement, whose cause every line takes when the group
  # has none of its own.
  if [ -z "$group" ]; then
    nowork=$(jq -c -s --argjson plan "$plan" '(map({key: .work, value: .}) | from_entries) as $of
      | [$plan.works[] | select(($of[.work].state // "") == "no" and $of[.work].cause != null)] | first
      | if . == null then null else [.lost[0] // .work, $of[.work].cause] end' "$_rw_tmp/results") || return 1
    [ "$nowork" = null ] || lost=$(replace_work_cause lost "$(jq -r '.[0]' <<<"$nowork")" "$(jq -r '.[1]' <<<"$nowork")")
  fi
  lines=$(_replace_work_jqr '
    . as $results
    | ($before[0] | map({key: .name, value: .}) | from_entries) as $by
    | ($results | map({key: .work, value: .}) | from_entries) as $of
    | (if $group != "" then $group elif $lost != "" then $lost else null end) as $fails
    | [$plan.works[] | . as $w | ($of[$w.work] // {state: "replacing", run: "pending"}) as $r
       | if $fails != null then
           ((if $r.state == "no" and $r.cause != null then $r.cause else $fails end)) as $cause
           | $w.owed[] | $by[.] | select(.status == "completed" and (rw_failure | not)) | [.name, "no-replacement", $cause]
         elif $r.state == "upload" then $w.owed[] | [., "upload", $dir]
         elif $r.state == "replacing" then $w.owed[] | [., "replacing", ($r.run | tostring)]
         else $r.lines[] | [.[0], "replaced", .[1], ($r.run | tostring)] end]
    | rw_first_lines
    | .[] | @tsv' -r -s --argjson plan "$plan" --arg group "$group" --arg lost "$lost" --arg dir "$record_dir" \
    --slurpfile before "$_rw_tmp/before.json" "$_rw_tmp/results") || return 1
  # The replaced changes, when the work changes was replaced on this read and no work has no
  # replacement: else ci-ok.sh would judge the group by a changes WK22 has just failed.
  if [ -z "$group" ] && ! jq -e -s 'any(.[]; .state == "no")' "$_rw_tmp/results" > /dev/null &&
    jq -e -s 'any(.[]; .work == "changes" and .state == "replaced" and .replaced_changes != null)' "$_rw_tmp/results" > /dev/null; then
    _runner_shutdown_write "$_rw_dir/replaced-changes.json" jq -s -c '[.[] | select(.work == "changes")][0].replaced_changes' "$_rw_tmp/results" || return 1
  else
    rm -f "$_rw_dir/replaced-changes.json"
  fi
  [ -z "$lines" ] || printf '%s\n' "$lines"
}

# replace_wait: the `wait` mode (the header says when it stops and what it writes).
replace_wait() {
  if [ "$#" -ne 0 ]; then
    echo "ci-ok-replace.sh: usage: ci-ok-replace.sh wait" >&2
    return 2
  fi
  _replace_work_need wait GITHUB_REPOSITORY GITHUB_SERVER_URL GITHUB_RUN_ID BASE_SHA HEAD_SHA HEAD_REF \
    CI_OK_REPLACE_STATE CI_OK_HOLD_AGE_SECONDS CI_OK_HOLD_RUN_SECONDS RUNNER_TEMP || return 1
  local poll=${CI_OK_REPLACE_POLL_SECONDS:-60} input
  for input in CI_OK_HOLD_AGE_SECONDS CI_OK_HOLD_RUN_SECONDS poll; do
    if ! [[ ${!input} =~ ^[0-9]+$ ]]; then
      echo "::error::ci-ok-replace.sh wait's $input is not a whole number of seconds: ${!input}" >&2
      return 1
    fi
  done
  local out=$RUNNER_TEMP/ci-ok-replace start created created_at deadline now head
  local jobs=$replace_scratch/wait-jobs.json new=$replace_scratch/wait-lines status lines='' read_any='' upload='' answer
  mkdir -p "$out" "$CI_OK_REPLACE_STATE" || return 1
  start=$(date -u +%s)
  # The deadline, from the run's creation, read as ci-ok-hold.sh reads it.
  if created=$(unset JOB_TIMEOUT_MINUTES STEP_TIMEOUT_MINUTES
    gh_read gh api "repos/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID" --jq .created_at) &&
    created_at=$(date -u -d "$created" +%s 2> /dev/null); then
    deadline=$((created_at + CI_OK_HOLD_AGE_SECONDS))
  else
    deadline=$((start + CI_OK_HOLD_AGE_SECONDS - CI_OK_HOLD_RUN_SECONDS))
    echo "::warning::GitHub did not give this run's creation time, so the wait counts from its own start: it ends at the latest $((deadline - start)) s from now" >&2
  fi
  while :; do
    if ! answer=$(gh_read gh api --paginate "repos/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID/jobs?filter=latest&per_page=30" \
      --jq '.jobs[]') || ! jq -s -c . <<<"$answer" > "$jobs"; then
      echo "::warning::GitHub refused this run's jobs at every attempt gh-read.sh made, so the wait ends on the lines of its last read, and ci-ok.sh judges each job they do not name by its result in this run" >&2
      break
    fi
    status=0
    "$replace_dir/ci-ok-replace.sh" verdict "$jobs" > "$new" || status=$?
    if [ "$status" -ne 0 ]; then
      echo "::warning::ci-ok-replace.sh verdict exited $status, so the wait ends on the lines of its last read, and ci-ok.sh judges each job they do not name by its result in this run" >&2
      break
    fi
    lines=$(<"$new")
    read_any=yes
    upload=$(awk -F '\t' '$2 == "upload" { print $3; exit }' <<<"$lines")
    if [ -n "$upload" ]; then
      echo "ci-ok-replace wait: the record of this group is in $upload, to be uploaded as merge-group-work" >&2
      break
    fi
    if grep -q $'\tno-replacement\t' <<<"$lines"; then
      echo "ci-ok-replace wait: a job of this group has no replacement, so the group fails on this read" >&2
      break
    fi
    if ! grep -q $'\treplacing\t' <<<"$lines"; then
      echo "ci-ok-replace wait: no job of this group waits for a replacement run" >&2
      break
    fi
    now=$(date -u +%s)
    if [ "$now" -ge "$deadline" ]; then
      echo "::warning::The group reached its age bound with a replacement still running or pending, so its jobs stay replacing and ci-ok.sh fails them (WK21)" >&2
      break
    fi
    if ! head=$(_replace_work_head); then
      echo "::warning::the wait cannot tell whether the queue still holds this group, so it ends now" >&2
      break
    fi
    if [ "$head" != "$HEAD_SHA" ]; then
      echo "ci-ok-replace wait: the queue no longer holds this group: $HEAD_REF is ${head:-gone}, not $HEAD_SHA, so the wait ends" >&2
      break
    fi
    sleep "$((deadline - now < poll ? deadline - now : poll))"
  done
  printf '%s' "$lines" > "$out/replacements"
  [ -z "$lines" ] || printf '\n' >> "$out/replacements"
  if [ -n "$read_any" ] && [ -s "$CI_OK_REPLACE_STATE/replace/replaced-changes.json" ]; then
    cp "$CI_OK_REPLACE_STATE/replace/replaced-changes.json" "$out/replaced-changes.json"
  else
    rm -f "$out/replaced-changes.json"
  fi
  if [ -n "${GITHUB_OUTPUT:-}" ]; then
    local delimiter
    delimiter=lines_$(date -u +%s)_$RANDOM$RANDOM
    {
      [ -z "$upload" ] || echo "upload=$upload"
      echo "lines<<$delimiter"
      [ -z "$lines" ] || printf '%s\n' "$lines"
      echo "$delimiter"
    } >> "$GITHUB_OUTPUT"
  fi
  printf '%s\n' "$lines"
}
