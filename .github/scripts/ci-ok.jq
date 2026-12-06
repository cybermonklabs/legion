# ci-ok's one reading of whether `changes` selected a job, of a caller's result from its jobs, and
# of which listed jobs are a ci.yaml job's, so no reading of any of them disagrees with another.
#
# `selection` is read by ci-ok.sh, the verdict ci.yaml's ci-ok job reaches over every job's result
# and ci-ok-report.sh posts at once on a merge-group run one job's failure has decided. $map is
# SELECTED_BY (job to the `changes` output its `if:` tests), $out is `changes`' outputs, $pr is
# PULL_REQUEST_ONLY, $mg is MERGE_GROUP_ONLY and $event is `github.event_name`. A job is selected
# when its output is 'true' and, for a PULL_REQUEST_ONLY job, the run is a pull_request run, and
# for a MERGE_GROUP_ONLY job a merge_group run; `why` says which. ci-ok.sh reads this file with
# `jq -L .github/scripts 'include "ci-ok"; …'`.
#
# `$out.filter_verdicts` is the paths filter's own answer for every filter, which the `changes`
# job publishes beside the outputs
# (.github/ci-notes/ci.md#the-paths-filters-own-verdict-for-every-filter-before-the-hold-term
# says why). It is what tells a job a pull request held back from one its paths never selected:
# a slow suite's output is written `false` on every pull-request push whether the filter said yes
# or no, so the output alone reads the same in both cases. Only a pull request can hold a job back
# that way - on every other event the hold term of those expressions is already true, so the
# output is the filter's verdict and this reading never fires. The verdict itself does not move:
# such a job was not selected, and ci-ok accepts its skip exactly as before. `gated` marks it, so
# ci-ok.sh can name it apart from the jobs that ran: its paths chose it and it did not run at this
# head, and a request of it runs it there.

# `and_list` is a list of names written as a sentence names them: "a", "a and b", "a, b and c". It
# is read by ci-ok.sh's request line and its pass line.
def and_list: if length > 1 then (.[:-1] | join(", ")) + " and " + .[-1] else .[0] end;

# `queue_runs` is where a suite a pull request held back runs, in the one wording `selection`'s
# why and ci-ok.sh's not-run line both give it.
def queue_runs:
  "the merge queue runs the suites its own generator selects against its own base, which may be fewer than this head's selection";
def selection($job; $map; $out; $pr; $mg; $event):
  $map[$job] as $output
  | ($out[$output] // "unset") as $value
  | ($pr | any(. == $job)) as $pr_only
  | ($mg | any(. == $job)) as $mg_only
  | (($out.filter_verdicts | try (fromjson | objects) catch empty) // {}) as $verdicts
  | if $value != "true" then
      if $event == "pull_request" and $verdicts[$output] == "true" then
        {selected: false, gated: true,
         why: "selected by paths, held back on a pull request: \(queue_runs)"}
      else {selected: false, why: "needs.changes.outputs.\($output) is \($value)"}
      end
    elif $pr_only and $event != "pull_request" then
      {selected: false, why: "it runs only on pull_request, and this run is \($event)"}
    elif $mg_only and $event != "merge_group" then
      {selected: false, why: "it runs only on merge_group, and this run is \($event)"}
    else {selected: true,
          why: "needs.changes.outputs.\($output) is true\(if $pr_only or $mg_only then " on a \($event)" else "" end)"}
    end;

# `request_only` is ci-ok's one reading of a job that starts only on a request naming it
# (ci-ok-classes.jq's request_only class: its `if:` holds the request term with its own id) on a
# run that is no request. ci-ok.sh judges a request by requested_jobs, whatever a job's class, so
# this reading is for every other run, where such a job never starts: it is never selected, its
# output notwithstanding (a merge group's filter, or a scheduled run's every job, turns it on). $ro
# is REQUEST_ONLY (job to the output its `if:` tests, or null), $out `changes`' outputs and $event
# `github.event_name`. `gated` marks one a pull request's paths selected, as `selection`'s does,
# so ci-ok.sh names it as not run at this head with the request that runs it.
def request_only($job; $ro; $out; $event):
  ($ro[$job] // "") as $output
  | (($out.filter_verdicts | try (fromjson | objects) catch empty) // {}) as $verdicts
  | {selected: false, gated: ($event == "pull_request" and $output != "" and $verdicts[$output] == "true"),
     why: "it starts only on a request naming it, and this \($event) run is no request"};

# `ended` is a caller's result from the conclusions of its jobs, an array, as GitHub gives a
# caller's `needs.<caller>.result`: a job that ended in any way but success, skipped or cancelled
# fails the caller, else a cancelled job cancels it, else one success passes it, and only jobs that
# were all skipped skip it. ci-ok.sh takes a job's result from its `replaced` lines with it,
# ci-ok-report.sh a job's result from the jobs the route lists under its name, and
# ci-ok-replace-work.sh a replacement run's result for an owed job.
def ended:
  if any(. == "success" or . == "skipped" or . == "cancelled" | not) then "failure"
  elif any(. == "cancelled") then "cancelled"
  elif any(. == "success") then "success"
  else "skipped" end;

# `of_job($job)` is whether a listed job (an object with a `name`, the input) is the ci.yaml job
# $job or one of the jobs it calls: a called workflow's jobs are listed `<caller> / <job>`.
def of_job($job): .name == $job or (.name | startswith($job + " / "));
