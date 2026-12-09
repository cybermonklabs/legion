# ci-ok's one reading of whether `changes` selected a job, so no reading of it disagrees with
# another.
#
# `selection` is read by ci-ok.sh, the verdict ci.yaml's ci-ok job reaches over every job's result
# and ci-ok-report.sh posts at once on a merge-group run one job's failure has decided. $map is
# SELECTED_BY (job to the `changes` output its `if:` tests), $out is `changes`' outputs, $pr is
# PULL_REQUEST_ONLY, $mg is MERGE_GROUP_ONLY and $event is the event the run is judged as (ci.yaml's
# verdict step hands `pull_request` on a run that selects as a pull request, and
# `github.event_name` on every other run, so `merge_group` on a merge_group run alone). A job is
# selected when its output is 'true' and, for a PULL_REQUEST_ONLY job, the run is a pull_request
# run, and for a MERGE_GROUP_ONLY job a merge_group run; `why` says which. ci-ok.sh reads this file
# with `jq -L .github/scripts 'include "ci-ok"; …'`.
#
# `$out.bazel_units` is the tool's own answer, before the label terms: each job whose units
# bazel-diff's answer reached (or that the first job runs whole) and the legs each runs
# (bazel/bazel-select.sh). It is what tells a job a pull request held back from one the change
# never reached: a slow suite's output is written `false` on a pull request without the job's own
# lane:<output> label whether the tool reached it or not, so the output alone reads the same in
# both cases. Only a pull request can hold a job back that way - on every other event the label
# term of those expressions is already true, so the output is the tool's answer and this reading
# never fires. The verdict itself does not move: such a job was not selected, and ci-ok accepts
# its skip as it accepts the skip of any job changes did not select. `gated` marks it, so ci-ok.sh
# can name it apart from the jobs that ran: the tool reached it and it did not run at this head.
#
# One other output reads `false` while the tool reached its job: dispatch_browser_pr, on a pull
# request whose run selects the full dispatch-browser lane, which runs the subset's rows on the
# same head. `selection` reads that case first, from `$out.dispatch_browser`, so the subset's skip
# is not marked `gated` and its `why` names the full lane's coverage, not the merge queue.
#
# These outputs are selected only by the download-retry input, never by graph reach or labels.
# An unselected manual caller is not a suite held back for the merge queue.
def hand_run: ["download_retry", "download_retry_sites", "download_retry_images"];

# `queue_runs` is where a suite a pull request held back runs, in the one wording `selection`'s
# why and ci-ok.sh's not-run line both give it.
def queue_runs:
  "the merge queue runs the suites bazel-diff reaches from its own base, which may be fewer than this head's selection";
def selection($job; $map; $out; $pr; $mg; $event):
  $map[$job] as $output
  | ($out[$output] // "unset") as $value
  | ($pr | any(. == $job)) as $pr_only
  | ($mg | any(. == $job)) as $mg_only
  | (($out.bazel_units | try (fromjson | objects) catch empty) // {}) as $units
  | if $value != "true" then
      if $event == "pull_request" and $job == "dispatch-browser-pr" and $out.dispatch_browser == "true" then
        {selected: false, why: "the full dispatch-browser lane covers its rows on this head"}
      elif hand_run | any(. == $output) then
        {selected: false,
         why: "needs.changes.outputs.\($output) is \($value): only a run started by hand with download-retry=true selects it"}
      elif $event == "pull_request" and (($units[$job] // {}) | length) > 0 then
        {selected: false, gated: true,
         why: "reached by the tool, held back on a pull request: \(queue_runs)"}
      else {selected: false, why: "needs.changes.outputs.\($output) is \($value)"}
      end
    elif $pr_only and $event != "pull_request" then
      {selected: false, why: "it runs only on pull_request, and this run is \($event)"}
    elif $mg_only and $event != "merge_group" then
      {selected: false, why: "it runs only on merge_group, and this run is \($event)"}
    else {selected: true,
          why: "needs.changes.outputs.\($output) is true\(if $pr_only or $mg_only then " on a \($event)" else "" end)"}
    end;
