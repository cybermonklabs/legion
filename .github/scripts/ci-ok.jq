# ci-ok's one reading of whether `changes` selected a job, so no reading of it disagrees with
# another.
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
# head, and a request of it runs it there, or, for the two browser previews, a request of
# `dispatch-browser` runs the full lane, which supplies their rows.

# `and_list` is a list of names written as a sentence names them: "a", "a and b", "a, b and c". It
# is read by ci-ok.sh's request line and its pass line.
def and_list: if length > 1 then (.[:-1] | join(", ")) + " and " + .[-1] else .[0] end;

# `queue_runs` is where a suite a pull request held back runs, in the one wording `selection`'s
# why and ci-ok.sh's not-run line both give it.
def queue_runs:
  "the merge queue runs the suites its own generator selects against its own base, which may be fewer than this head's selection";
# `not_run` is ci-ok.sh's line for such a job. The two browser previews start on no event, so their
# line requests `dispatch-browser`, whose full lane supplies their rows, for a check that names
# `dispatch-browser / <leg>`.
def not_run($job):
  "not run at this head: \($job) (selected by paths, held back on a pull request; \(queue_runs), and "
  + if $job == "dispatch-browser-pr" or $job == "dispatch-references" then
      "`gh workflow run ci.yaml --ref <branch> -f job=dispatch-browser -f pull-request=<n> -f head-sha=<sha> -f issue=<key> -f check=<id>` runs the full lane, which supplies its rows, here only for a check that names `dispatch-browser / <leg>`)"
    else
      "`gh workflow run ci.yaml --ref <branch> -f job=\($job) -f pull-request=<n> -f head-sha=<sha> -f issue=<key> -f check=<id>` runs it here only for a check that names it)"
    end;
# An output the changes job left empty or did not write reads `unset`, whether `changes`' outputs
# omit it, as a plain job's do, give it null, or give it the empty string a call hands on for it
# (.github/ci-notes/ci-job-changes.md#the-outputs-that-ciyaml-reads).
def selection($job; $map; $out; $pr; $mg; $event):
  $map[$job] as $output
  | ($out[$output] // "" | if . == "" then "unset" else . end) as $value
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
