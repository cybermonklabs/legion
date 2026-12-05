# The merge-group verdict's one rule deciding whether every judged job of a run has ended.
# No second reader works out "ended" a different way.
#
# Inputs (run with `jq -n -f`):
#   --slurpfile declared <file>  the JSON array `ci-ok-judged.jq` produced for this run's workflows
#   --slurpfile jobs     <file>  one full read of this run's jobs (JSON array, or `{jobs: [...]}`)
#   --rawfile   lines    <file>  stdout of the replacement script (`ci-ok-replace.sh`, owned by
#                                the merge-group replacement work, not yet on main): zero or more
#                                tab-separated lines:
#                                  <job name>\tupload\t<dir>
#                                  <job name>\treplacing\t<run id|pending>
#                                  <job name>\treplaced\t<conclusion>\t<run id>
#                                  <job name>\tno-replacement\t<cause>
#
# Output: one JSON object:
#   {
#     "state": "ended" | "unfinished" | "failed",
#     "upload_dir": "<dir>" | null,
#     "failed": [{"job": "<top-level id>", "name": "<job name>", "cause": "<cause>"}, ...],
#     "jobs": [<per-judged-job answer in ci.yaml order>, ...]
#   }
# Each top-level job answer carries `id`, `state`, `result` (folded conclusion when ended,
# `"failure"` when failed, null when unfinished), `live` (live status when unfinished, null
# otherwise), `why` (when unfinished), `cause`/`causes` (when failed), `run_id` (replacement run
# id when ended via `replaced`), and either `legs`/`not_listed` (step job) or `jobs` (caller).
#
# Cases, in order:
#   1. A caller listed (after overlay) under its own name as `skipped` has ended, skipped, and its
#      called jobs are not expected (unless a called job carries a replacement overlay line).
#   2. Any declared job of ci.yaml, or any called job of a running caller, not listed (after
#      overlay) has not ended. A matrix job is listed when every leg its declaration counts is
#      listed, or when it is listed once under a whole-job name (bare id or unevaluated `name:`
#      text), which stands for every leg and keeps its own conclusion.
#   3. Overlay lines from the replacement script apply by job name (updating listed jobs and adding
#      jobs listed only by the replacement): `upload` and `replacing` are unfinished; `replaced
#      <conclusion> <run id>` is ended with `<conclusion>`; `no-replacement <cause>` is failed.
#   4. Any other job is ended if and only if its `status` is `"completed"` (never decided from
#      timestamps), with its `conclusion`. A caller's result folds its called jobs' results as
#      GitHub Actions' `toJSON(needs)` folds them.
#
# Read by `.github/scripts/ci-ok-merge-group.sh#cmd_ended` and tested by
# `.github/scripts/ci-ok-merge-group.test.sh` (R1-R5b, R10, N1, N2, overlay cases).

def parse_lines:
  split("\n")
  | map(rtrimstr("\r") | select(. != ""))
  | map(
      split("\t") as $p
      | if ($p | length) == 3 and $p[1] == "upload" then
          {key: $p[0], value: {name: $p[0], state: "upload", dir: $p[2]}}
        elif ($p | length) == 3 and $p[1] == "replacing" then
          {key: $p[0], value: {name: $p[0], state: "replacing", run_id: $p[2]}}
        elif ($p | length) == 4 and $p[1] == "replaced" then
          {key: $p[0], value: {name: $p[0], state: "replaced", conclusion: $p[2], run_id: $p[3]}}
        elif ($p | length) >= 3 and $p[1] == "no-replacement" then
          {key: $p[0], value: {name: $p[0], state: "no-replacement", cause: ($p[2:] | join("\t"))}}
        else
          error("invalid replacement line: \(.)")
        end
    )
  | from_entries;

def job_is_ended($j): $j.status == "completed";

def caller_is_skipped($w): $w != null and $w.state == "ended" and $w.result == "skipped";

def whole_entry_state($w): $w;

def legs_ended($states): all($states[]; .state == "ended");

def caller_jobs_ended($cresults): all($cresults[]; .state == "ended");

def fold_results($rs):
  if ($rs | length) == 0 then "skipped"
  elif any($rs[]; . == "success" or . == "skipped" or . == "cancelled" | not) then "failure"
  elif any($rs[]; . == "cancelled") then "cancelled"
  elif any($rs[]; . == "success") then "success"
  else "skipped" end;

def live_status($states):
  if any($states[]; .why == "upload") then "upload"
  elif any($states[]; .why == "replacing") then "replacing"
  else ([$states[] | select(.state == "unfinished" and .why != "not listed") | .why] | first // "unlisted")
  end;

def caller_live($cresults):
  if any($cresults[]; .why == "upload") then "upload"
  elif any($cresults[]; .why == "replacing") then "replacing"
  else ([$cresults[] | select(.state == "unfinished" and .live != null and .live != "unlisted") | .live] | first // "unlisted")
  end;

def strip_prefix($p): if $p != "" then ltrimstr($p) else . end;

def overlaid($n; $listed; $overlay):
  if ($overlay | has($n)) then
    $overlay[$n] as $ov
    | ($listed[$n].id // null) as $id
    | if $ov.state == "upload" then
        {name: $n, id: $id, state: "unfinished", why: "upload", dir: $ov.dir, overlay: "upload"}
      elif $ov.state == "replacing" then
        {name: $n, id: $id, state: "unfinished", why: "replacing", run_id: $ov.run_id, overlay: "replacing"}
      elif $ov.state == "replaced" then
        {name: $n, id: $id, state: "ended", result: $ov.conclusion, run_id: $ov.run_id, overlay: "replaced"}
      else
        {name: $n, id: $id, state: "failed", result: "failure", cause: $ov.cause, overlay: "no-replacement"}
      end
  elif ($listed | has($n)) then
    $listed[$n] as $j
    | if job_is_ended($j) then
        {name: $n, id: $j.id, state: "ended", result: ($j.conclusion // "failure")}
      else
        {name: $n, id: $j.id, state: "unfinished", why: ($j.status // "unknown")}
      end
  else
    null
  end;

def judge_leaf($prefix; $e; $listed; $overlay):
  any($e.legs[]; . as $l | $overlay | has($l)) as $legs_overlaid
  | ([$e.whole[] | overlaid(.; $listed; $overlay) | select(. != null)] | first // null) as $whole_hit
  | if ($legs_overlaid | not) and $whole_hit != null then
      whole_entry_state($whole_hit) as $w
      | if $w.state == "failed" then
          {id: $e.id, state: "failed", result: "failure", live: null, whole: true,
           cause: $w.cause, causes: [{name: $w.name, cause: $w.cause}],
           run_id: null, not_listed: [], legs: [$w]}
        elif $w.state == "ended" then
          {id: $e.id, state: "ended", result: $w.result, live: null, whole: true,
           run_id: ($w.run_id // null), not_listed: [], legs: [$w]}
        else
          {id: $e.id, state: "unfinished", result: null, live: $w.why, whole: true,
           why: $w.why, dir: ($w.dir // null), run_id: null, not_listed: [], legs: [$w]}
        end
    else
      [$e.legs[] | . as $l | (overlaid($l; $listed; $overlay) // {name: $l, id: null, state: "unfinished", why: "not listed"})] as $states
      | [$states[] | select(.why == "not listed") | .name] as $missing
      | if any($states[]; .state == "failed") then
          [$states[] | select(.state == "failed") | {name, cause}] as $cs
          | {id: $e.id, state: "failed", result: "failure", live: null, whole: false,
             cause: $cs[0].cause, causes: $cs, run_id: null, not_listed: $missing, legs: $states}
        elif legs_ended($states) then
          [$states[] | select(.state == "ended") | .result] as $rs
          | ([$states[] | .run_id // empty] | unique) as $rids
          | {id: $e.id, state: "ended", result: fold_results($rs), live: null, whole: false,
             run_id: (if ($rids | length) == 1 then $rids[0] else null end),
             not_listed: [], legs: $states}
        else
          ([$states[] | select(.why == "upload") | .dir] | first // null) as $dir
          | (if $dir != null then "upload"
             elif any($states[]; .why == "replacing") then "replacing"
             elif ($missing | length) > 0 then
               "not listed: \($missing | map(strip_prefix($prefix)) | join(", "))"
             else
               [$states[] | select(.state != "ended") | .why] | unique | join(", ")
             end) as $why
          | {id: $e.id, state: "unfinished", result: null, live: live_status($states), whole: false,
             why: $why, dir: $dir, run_id: null, not_listed: $missing, legs: $states}
        end
    end;

def caller_has_child_overlay($e; $overlay):
  any($e.jobs[]; any(.legs[], .whole[]; . as $n | $overlay | has($n)));

def caller_has_child_listed($e; $listed):
  any($e.jobs[]; any(.legs[], .whole[]; . as $n | $listed | has($n)));

def judge_caller($e; $listed; $overlay):
  ($e.whole[0] + " / ") as $prefix
  | ([$e.whole[] | overlaid(.; $listed; $overlay) | select(. != null)] | first // null) as $w
  | if caller_is_skipped($w) and (caller_has_child_overlay($e; $overlay) | not) then
      {id: $e.id, state: "ended", result: "skipped", live: null, skipped_caller: true,
       run_id: ($w.run_id // null), jobs: []}
    elif $w != null and $w.state == "failed" and (caller_has_child_overlay($e; $overlay) | not) then
      {id: $e.id, state: "failed", result: "failure", live: null, skipped_caller: false,
       cause: $w.cause, causes: [{name: $w.name, cause: $w.cause}], run_id: null, jobs: []}
    elif $w != null and $w.state == "ended" and (caller_has_child_overlay($e; $overlay) | not) and (caller_has_child_listed($e; $listed) | not) then
      {id: $e.id, state: "ended", result: $w.result, live: null, skipped_caller: false,
       run_id: ($w.run_id // null), jobs: []}
    else
      [$e.jobs[] | judge_leaf($prefix; .; $listed; $overlay)] as $cresults
      | if any($cresults[]; .state == "failed") then
          [$cresults[] | select(.state == "failed") | .causes[]] as $cs
          | {id: $e.id, state: "failed", result: "failure", live: null, skipped_caller: false,
             cause: $cs[0].cause, causes: $cs, run_id: null, jobs: $cresults}
        elif caller_jobs_ended($cresults) then
          [$cresults[] | select(.state == "ended") | .result] as $rs
          | {id: $e.id, state: "ended", result: fold_results($rs), live: null, skipped_caller: false,
             run_id: null, jobs: $cresults}
        else
          ([$cresults[] | select(.why == "upload") | .dir] | first // null) as $dir
          | (if $dir != null then "upload"
             elif any($cresults[]; .why == "replacing") then "replacing"
             else [$cresults[] | select(.state != "ended") | "\(.id): \(.why)"] | join("; ")
             end) as $why
          | {id: $e.id, state: "unfinished", result: null, live: caller_live($cresults), skipped_caller: false,
             why: $why, dir: $dir, run_id: null, jobs: $cresults}
        end
    end;

($declared[0]) as $decl
| ($jobs[0] | if type == "object" and has("jobs") then .jobs else . end) as $raw_jobs
| if ($decl | type) != "array" then error("declared set is not a JSON array")
  elif ($raw_jobs | type) != "array" then error("jobs input is not a JSON array")
  else
    ($raw_jobs | map({key: .name, value: .}) | from_entries) as $listed
    | ($lines | parse_lines) as $overlay
    | [$decl[] | if has("jobs") then judge_caller(.; $listed; $overlay)
                 else judge_leaf(""; .; $listed; $overlay) end] as $judged
    | [$judged[] | select(.state == "failed") | .id as $jid | .causes[] | {job: $jid, name, cause}] as $failed
    | ([$overlay[] | select(.state == "upload") | .dir] | first // null) as $upload_dir
    | {
        state: (if ($failed | length) > 0 then "failed"
                elif all($judged[]; .state == "ended") then "ended"
                else "unfinished" end),
        upload_dir: $upload_dir,
        failed: $failed,
        jobs: $judged
      }
  end
