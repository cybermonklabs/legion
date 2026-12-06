# ci-ok's five classes of the router's jobs, read off each job's own `if:`, so that the only lists
# of jobs written beside the jobs are ci-ok's needs: and CI_OK_EXEMPT, and two pull requests that
# each add a job beside a different one edit no line in common.
#
# Its input is ci.yaml as JSON (`yq -o=json`, or a loaded document dumped as JSON); its output one
# object:
#   selected_by        each job, but those CI_OK_EXEMPT names and the request-only ones, whose `if:`
#                      tests exactly one output of `changes`, for 'true', mapped to that output:
#                      ci-ok.sh holds the job to success when the output is 'true' (ci-ok.jq);
#   pull_request_only  those of them whose `if:` also holds `github.event_name == 'pull_request'`:
#                      selected only on a pull_request run;
#   merge_group_only   those of them whose `if:` also holds `github.event_name == 'merge_group'`,
#                      the test rule 12 of check-ci-filters.sh reads a merge-group-only job by
#                      (`.github/scripts/ci_workflow_rules.py#MERGE_GROUP_ONLY`), which an `if:`
#                      holding only `github.event_name != 'merge_group'` does not pass: selected
#                      only on a merge_group run;
#   request_only       each job whose `if:` holds the request term with its own id,
#                      `contains(needs.changes.outputs.requested_jobs, '"<id>"')`, as a conjunct of
#                      its own (not the right side of a dispatch term's `||`, which every run but a
#                      request passes), and tests at most one output of `changes`, for 'true',
#                      mapped to that output (null where it tests none): it starts only on a
#                      request naming it, so ci-ok.sh judges it there alone, through requested_jobs,
#                      and never through selected_by (`.github/scripts/ci-ok.jq#request_only`). The one class that
#                      holds a job CI_OK_EXEMPT names too (dispatch-references): whether a job starts
#                      at all is its `if:`'s, whatever ci-ok does with its result, ci-ok.sh gives a
#                      job ci-ok does not need no row, and lane-verdicts.py names each such output's
#                      job by this class;
#   always_run         each job, but those CI_OK_EXEMPT names, whose `if:` tests no output of
#                      `changes` (`changes` itself among them): it runs on every change, and ci-ok
#                      holds it to success on every run;
#   unclassified       each job, but the exempt ones, whose `if:` tests more than one output, or
#                      tests one for NOT 'true', with the outputs it tests: ci-ok cannot say which
#                      class judges it, so ci-ok.sh fails its result and check-ci-filters.sh
#                      refuses the file (rule 7).
# Every test of an output counts, a test that it is NOT 'true' among them: such a term skips the job
# on a run that selects that output, where ci-ok, reading the job as selected by it or by another,
# or as running on every change, would fail the skip (a job with such a term belongs in
# CI_OK_EXEMPT). Six outputs select no job and do not count: the list of matched
# filters, which gates steps, the two a request publishes, `requested_jobs`, which the dispatch
# term of a job's `if:` reads (lint and priority-conflicts still run on every change, and the
# fallbacks stay selected by tool_fallback) and the request term of a request-only job's, and
# `refusal`, and `same_head_run`, which a skip run's
# scope step publishes and whose term `!needs.changes.outputs.same_head_run` holds lint and
# priority-conflicts back on that run alone, and `merge_group_base` and `merge_group_event_base`,
# the two bases the merge queue's replacement run reads from its group's record, whose terms
# admit a job or step of a merge group on that run too. ci-ok.sh judges a request by
# `requested_jobs` itself, and a skip run by `same_head_run`.
# No reader works the classes out a second way: check-ci-filters.sh refuses each job this program
# leaves unclassified, and ci-ok-report.test.sh holds the program to each shape of `if:`.
#
# Read by .github/scripts/ci-ok-classes.sh (the ci-ok job, ci-ok-report.sh) and
# .github/scripts/ci_ok_classes.py (lane-verdicts.py, ci_router_outputs.py's held-back outputs,
# check-ci-filters.sh): one reading, so no reader of the classes disagrees with another.

def exempt: (.env.CI_OK_EXEMPT // "[]") | fromjson;

# The outputs that select no job, which no class counts (the header says why).
def unclassed: IN("matched_filters", "requested_jobs", "refusal", "same_head_run", "merge_group_base",
  "merge_group_event_base", "base");

def tested_outputs:
  ((.if // "") | tostring)
  | [match("needs\\.changes\\.outputs\\.([A-Za-z0-9_-]+)"; "g") | .captures[0].string]
  | map(select(unclassed | not))
  | unique;

# The outputs the `if:` tests for NOT 'true', in any case of 'true'.
def not_true_outputs:
  ((.if // "") | tostring)
  | [match("needs\\.changes\\.outputs\\.([A-Za-z0-9_-]+)\\s*!=\\s*'[Tt][Rr][Uu][Ee]'"; "g") | .captures[0].string]
  | map(select(unclassed | not));

# Whether the `if:` holds the request term with the id $id as a conjunct of its own: the term's
# text, at a place no `||` stands right before.
def own_request_term($id):
  ((.if // "") | tostring) as $if
  | ($if | index("contains(needs.changes.outputs.requested_jobs, '\"\($id)\"')")) as $at
  | $at != null and ($if[:$at] | test("[|][|]\\s*$") | not);

# Whether the `if:` holds `github.event_name == '<event>'`.
def tests_event($event):
  (.if // "") | tostring | test("github\\.event_name\\s*==\\s*'" + $event + "'");

exempt as $exempt
| [(.jobs // {}) | to_entries[] | .key as $job | .value as $if
   | {job: $job, outputs: ($if | tested_outputs),
      exempt: ($exempt | index($job) != null),
      classed: (($if | tested_outputs | length) <= 1 and ($if | not_true_outputs | length) == 0),
      request: ($if | own_request_term($job)),
      pull_request: ($if | tests_event("pull_request")),
      merge_group: ($if | tests_event("merge_group"))}]
| (map(select(.classed and .request))) as $request
| map(select((.exempt | not) and ((.classed and .request) | not)))
| {selected_by: (map(select(.classed and (.outputs | length) == 1) | {key: .job, value: .outputs[0]}) | from_entries),
   pull_request_only: [.[] | select(.classed and (.outputs | length) == 1 and .pull_request) | .job],
   merge_group_only: [.[] | select(.classed and (.outputs | length) == 1 and .merge_group) | .job],
   request_only: ($request | map({key: .job, value: .outputs[0]}) | from_entries),
   always_run: [.[] | select(.classed and (.outputs | length) == 0) | .job],
   unclassified: (map(select(.classed | not) | {key: .job, value: .outputs}) | from_entries)}
