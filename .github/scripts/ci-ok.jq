# The configured planner's validated held projection distinguishes measured held work from
# unrelated work. Mixed callers still must succeed for every admitted producer and receipt.
# PULL_REQUEST_ON_SCHEDULE admits the centrally classified exception to the pull-request gate.
#
# These outputs are selected only by the download-retry input, never by the configured plan.
# An unselected manual caller is not work held back for the merge queue.
def hand_run: ["download_retry", "download_retry_sites", "download_retry_images"];

def queue_runs:
  "the merge group requests every required eligible target; native Bazel caches decide reuse";
def selection($job; $map; $out; $pr; $pr_schedule; $mg; $event):
  $map[$job] as $output
  | ($out[$output] // "unset") as $value
  | ($pr | any(. == $job)) as $pr_only
  | ($pr_schedule | any(. == $job)) as $on_schedule
  | ($mg | any(. == $job)) as $mg_only
  | (($out.held_back | try (fromjson | objects) catch empty) // {}) as $held
  | if $value != "true" then
      if hand_run | any(. == $output) then
        {selected: false,
         why: "needs.changes.outputs.\($output) is \($value): only a run started by hand with download-retry=true selects it"}
      elif $event == "pull_request" and ($held | has($job)) then
        {selected: false,
         why: "reached by the tool, held back on a pull request: \(queue_runs)"}
      else {selected: false, why: "needs.changes.outputs.\($output) is \($value)"}
      end
    elif $pr_only and $event != "pull_request" and ($event != "schedule" or ($on_schedule | not)) then
      {selected: false, why: "it runs only on pull_request\(if $on_schedule then " or schedule" else "" end), and this run is \($event)"}
    elif $mg_only and $event != "merge_group" and $event != "schedule" then
      {selected: false, why: "it runs only on merge_group or schedule, and this run is \($event)"}
    else {selected: true,
          why: "needs.changes.outputs.\($output) is true\(if $pr_only or $mg_only then " on a \($event)" else "" end)"}
    end;
