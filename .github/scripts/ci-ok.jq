# ci-ok's one reading of whether `changes` selected a job, so no reading of it disagrees with
# another.
#
# `selection` is read by ci-ok.sh, the verdict ci.yaml's ci-ok job reaches over every job's result
# and ci-ok-report.sh posts at once on a merge-group run one job's failure has decided. $map is
# SELECTED_BY (job to the `changes` output its `if:` tests), $out is `changes`' outputs, $pr is
# PULL_REQUEST_ONLY and $event is `github.event_name`. A job is selected when its output is 'true'
# and, for a PULL_REQUEST_ONLY job, the run is a pull_request run; `why` says which. ci-ok.sh
# reads this file with `jq -L .github/scripts 'include "ci-ok"; …'`.
#
# `$out.filter_verdicts` is the paths filter's own answer for every filter, which the `changes`
# job publishes beside the outputs
# (.github/ci-notes/ci.md#the-paths-filters-own-verdict-for-every-filter-before-the-full-ci-term
# says why). It is what tells a job a pull request held back from one its paths never selected:
# a slow suite's output is written `false` on a pull request without the label full-ci or the
# job's own lane:<output> label whether the filter said yes or no, so the output alone reads the
# same in both cases. Only a pull request can hold a job back that way - on every other event the
# label term of those expressions is already true, so the output is the filter's verdict and this
# reading never fires. The verdict itself does not move: such a job was not selected, and ci-ok
# accepts its skip exactly as before. `gated` marks it, so ci-ok.sh can name it apart from the
# jobs that ran: its paths chose it and it did not run at this head.
#
# One other output reads `false` while its filter matched: dispatch_browser_pr, on a pull request
# whose run selects the full dispatch-browser lane, which runs the subset's rows on the same head.
# `selection` reads that case first, from `$out.dispatch_browser`, so the subset's skip is not
# marked `gated` and its `why` names the full lane's coverage, not the merge queue.

# `queue_runs` is where a suite a pull request held back runs, in the one wording `selection`'s
# why and ci-ok.sh's not-run line both give it.
def queue_runs:
  "the merge queue runs the suites its own generator selects against its own base, which may be fewer than this head's selection";
# `held_remedy` is what runs such a suite at this head: its own lane:<output> label, or, for the
# kind output, which no label lifts on a pull request, a dispatch of ci.yaml on the branch with
# its kind input (.github/ci-notes/ci.md#the-kind-job-and-its-legs).
def held_remedy($output):
  if $output == "kind" then
    "a workflow_dispatch of ci.yaml on this branch with the input kind runs it at this head (gh workflow run ci.yaml --ref <branch> -f kind=true), since no label runs it on a pull request"
  else "lane:\($output) runs it here only for a need the pull request names" end;
def selection($job; $map; $out; $pr; $event):
  $map[$job] as $output
  | ($out[$output] // "unset") as $value
  | ($pr | any(. == $job)) as $pr_only
  | (($out.filter_verdicts | try (fromjson | objects) catch empty) // {}) as $verdicts
  | if $value != "true" then
      if $event == "pull_request" and $job == "dispatch-browser-pr" and $out.dispatch_browser == "true" then
        {selected: false, why: "the full dispatch-browser lane covers its rows on this head"}
      elif $event == "pull_request" and $verdicts[$output] == "true" then
        {selected: false, gated: true,
         why: "selected by paths, held back on a pull request: \(queue_runs)"}
      else {selected: false, why: "needs.changes.outputs.\($output) is \($value)"}
      end
    elif $pr_only and $event != "pull_request" then
      {selected: false, why: "it runs only on pull_request, and this run is \($event)"}
    else {selected: true,
          why: "needs.changes.outputs.\($output) is true\(if $pr_only then " on a \($event)" else "" end)"}
    end;

# `check_run_names` is which check runs on a run's commit are one job's, as GitHub names a check
# run after the job's `name:`: {names, prefix}. $defined is the `jobs` mapping of the workflow file
# (yq -o=json '.jobs'), $job a job's id. A job with no `name:`, or one $defined does not hold, is
# its id, and `<id> / ` begins each check run of a workflow it calls (prefix). A job with a literal
# `name:` is that name. One whose `name:` embeds `${{ matrix.<key> }}` is each name the matrix's
# values of that key give it (`kind / <leg>`), and one whose `name:` is another expression is each
# quoted literal of it, beside the text as written, which GitHub gives a job its `if:` skipped.
# ci-ok-report.sh reads a job's results from the jobs route by it, and runner-shutdown.sh a job's
# annotations from its check runs, so the kind-image job's `kind / image` is its own and not the
# kind job's, whose check runs are `kind / <leg>`.
def check_run_names($defined; $job):
  ($defined[$job] // {}) as $def
  | ($def.name // null) as $name
  | if $name == null then {names: [$job], prefix: ($job + " / ")}
    elif ($name | type) != "string" or ($name | contains("${{") | not) then {names: [$name | tostring], prefix: null}
    else
      ([$name | capture("^(?<pre>[^$]*)[$][{][{] *matrix[.](?<key>[A-Za-z0-9_-]+) *[}][}](?<post>[^$]*)$")] | first) as $leg
      | ($def.strategy.matrix // {}) as $matrix
      | {names: ([$name] + if $leg == null then [$name | scan("'([^']*)'") | .[0]]
                           else [(($matrix[$leg.key] // []) | if type == "array" then .[] else empty end),
                                 (($matrix.include // [])[] | .[$leg.key] // empty)
                                 | "\($leg.pre)\(.)\($leg.post)"] end),
         prefix: null}
    end;

# `check_runs_of` is each check run of its input, an array of check runs, that is job $job's of the
# jobs $defined: one whose `name` is one of check_run_names' names, or begins with its prefix.
def check_runs_of($defined; $job):
  check_run_names($defined; $job) as $own
  | .[]
  | .name as $name
  | select(($own.names | any(. == $name)) or ($own.prefix != null and ($name | startswith($own.prefix))));
