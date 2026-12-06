# ci-ok's one verdict reading of caller-derived {key, hold, schedule} facts. The caller owns the
# formula; ci-job-graph.jq admits only the D5 forms that this reconstruction implements.
# Scope and schedule use GitHub truthiness, not jq truthiness: the string "false" is truthy,
# whereas null, false, zero and the empty string are false. AND/OR return operands.
def gh_truthy: . != null and . != false and . != 0 and . != "";
def _is_true: type == "string" and ascii_downcase == "true";
def _aggregate($name):
  (.[$name] // "") as $text
  | (if $text == "" then {} else $text | fromjson end)
  | if type == "object" then . else error("changes.outputs.\($name) is not a JSON object") end;

def and_list: if length > 1 then (.[:-1] | join(", ")) + " and " + .[-1] else .[0] end;
def queue_runs:
  "the merge queue runs the suites its own generator selects against its own base, which may be fewer than this head's selection";

def selection($job; $map; $out; $pr; $event):
  $map[$job] as $formula
  | $formula.key as $key
  | try (
      ($out | _aggregate("scope")) as $scope
      | ($out | _aggregate("filter_verdicts")) as $verdicts
      | (if $formula.schedule then $out | _aggregate("schedule") else {} end) as $schedule
      | (($scope[$key] | gh_truthy) or ($formula.schedule and ($schedule.every_job | gh_truthy))) as $forced
      | (if $forced then "true"
         elif $formula.hold and $event == "pull_request" then "false"
         elif $formula.hold and ($verdicts[$key] | gh_truthy | not) then "false"
         else $verdicts[$key] end) as $value
      | ($pr | any(. == $job)) as $pr_only
      | if ($value | _is_true | not) then
          if $formula.hold and $event == "pull_request" and ($verdicts[$key] | _is_true) then
            {selected: false, gated: true,
             why: "selected by paths, held back on a pull request: \(queue_runs)"}
          else {selected: false, why: "selection \($key) is \($value // "unset")"} end
        elif $pr_only and $event != "pull_request" then
          {selected: false, why: "it runs only on pull_request, and this run is \($event)"}
        else {selected: true,
              why: "selection \($key) is true\(if $pr_only then " on a \($event)" else "" end)"}
        end)
    catch {selected: false, error: ., why: "unreadable selection \($key): \(.)"};
