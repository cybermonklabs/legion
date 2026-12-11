# ci-ok's one reading of whether `changes` selected a job, so no reading of it disagrees with
# another.
#
# `selection` is read by ci-ok.sh, the verdict ci.yaml's ci-ok job reaches over every job's result
# and ci-ok-report.sh posts at once on a merge-group run one job's failure has decided. $map is
# SELECTED_BY (job to the `changes` output its `if:` tests), $out is `changes`' outputs, $pr is
# PULL_REQUEST_ONLY, $mg is MERGE_GROUP_ONLY and $event is the event the run is judged as (ci.yaml's
# verdict step hands `pull_request` on a pull-request run and `github.event_name` otherwise).
# A job is selected when its output is 'true' and, for a PULL_REQUEST_ONLY job, the run is a
# pull_request run, and for a MERGE_GROUP_ONLY job a merge_group or schedule run; `why` says which.
# ci-ok.sh reads this file with `jq -L .github/scripts 'include "ci-ok"; …'`.
#
# `$out.held_back` is the validated projection of reached callers, jobs and matrix legs that
# the policy holds on a pull request. It distinguishes held work from work the tool never
# reached, including held jobs inside a mixed caller whose fast jobs ran and succeeded.
# The verdict still judges the caller: an admitted mixed caller must succeed, and a held
# caller's unselected skip is accepted. ci-ok.sh names every held concrete job separately.

# `queue_runs` is where work a pull request held back runs, in the wording `selection`'s
# why and ci-ok.sh's not-run line both give it.
def queue_runs:
  "the merge group runs this job when bazel-diff reaches it from the group's own base, or in every group where it has no graph answer";
def selection($job; $map; $out; $pr; $mg; $event):
  $map[$job] as $output
  | ($out[$output] // "unset") as $value
  | ($pr | any(. == $job)) as $pr_only
  | ($mg | any(. == $job)) as $mg_only
  | (($out.held_back | try (fromjson | objects) catch empty) // {}) as $held
  | if $value != "true" then
      if $event == "pull_request" and ($held | has($job)) then
        {selected: false, gated: true,
         why: "reached by the tool, held back on a pull request: \(queue_runs)"}
      else {selected: false, why: "needs.changes.outputs.\($output) is \($value)"}
      end
    elif $pr_only and $event != "pull_request" then
      {selected: false, why: "it runs only on pull_request, and this run is \($event)"}
    elif $mg_only and $event != "merge_group" and $event != "schedule" then
      {selected: false, why: "it runs only on merge_group or schedule, and this run is \($event)"}
    else {selected: true,
          why: "needs.changes.outputs.\($output) is true\(if $pr_only or $mg_only then " on a \($event)" else "" end)"}
    end;
