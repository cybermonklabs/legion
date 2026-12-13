# ci-ok's four classes of the router's jobs, read off each job's own `if:`, so that the only lists
# of jobs written beside the jobs are ci-ok's needs: and CI_OK_EXEMPT, and two pull requests that
# each add a job beside a different one edit no line in common.
#
# Its input is ci.yaml as JSON (`yq -o=json`, or a loaded document dumped as JSON); its output one
# object:
#   selected_by        each job, but those CI_OK_EXEMPT names, whose `if:` tests exactly one output
#                      of `changes` for 'true', apart from pull_request and the train of
#                      train_rerun_term, mapped to that output:
#                      ci-ok.sh holds the job to success when the output is 'true' (ci-ok.jq);
#   pull_request_only  those of them whose `if:` also holds `needs.changes.outputs.pull_request ==
#                      'true'`: selected on an actual pull_request event, or on schedule when
#                      pull_request_on_schedule names the job;
#   pull_request_on_schedule
#                      the pull_request_only jobs whose grouped `(pull_request == 'true' ||
#                      github.event_name == 'schedule')` term also admits a scheduled run;
#   merge_group_only   those of them whose `if:` also holds `github.event_name == 'merge_group'`,
#                      the test rule 13 of check-workflow-files.sh reads a merge-group-only job by
#                      (`.github/scripts/ci_workflow_rules.py#MERGE_GROUP_ONLY`), which an `if:`
#                      holding only `github.event_name != 'merge_group'` does not pass: selected
#                      on a merge_group, daily schedule or owner's merge-train run;
#   always_run         each job, but those CI_OK_EXEMPT names, whose `if:` tests no output of
#                      `changes` (`changes` itself among them): it runs on every change, and ci-ok
#                      holds it to success on every run;
#   unclassified       each job, but the exempt ones, whose `if:` tests more than one output, or
#                      tests one for NOT 'true', with the outputs it tests: ci-ok cannot say which
#                      class judges it, so ci-ok.sh fails its result and check-workflow-files.sh
#                      refuses the file (rule 16).
#   exempt             CI_OK_EXEMPT's jobs, including verdict dependencies whose own required
#                      checks decide their result independently of ci-ok's accounting.
# Every test of an output counts, a test that it is NOT 'true' among them: such a term skips the job
# on a run that selects that output, where ci-ok, reading the job as selected by it or by another,
# or as running on every change, would fail the skip (a job with such a term is CI_OK_EXEMPT's).
# No reader works the classes out a second way: check-workflow-files.sh refuses each job this program
# leaves unclassified, and ci-ok-report.test.sh holds the program to each shape of `if:`.
#
# Read by ci-ok-classes.sh (the ci-ok job and ci-ok-report.sh) and by ci_ok_classes.py
# (ci_workflow_rules.py, bazel/coverage-list.py, ci-bazel-jobs.test.sh and the placement reader).
# The configured planner projects caller admission through this same classification.

def exempt: (.env.CI_OK_EXEMPT // "[]") | fromjson;

# The term that admits a job only on a pull-request run. It names the changes output
# pull_request, which is 'true' only on a pull_request event and selects no job, so it is no output
# a job is selected by.
def pull_request_term: "needs\\.changes\\.outputs\\.pull_request\\s*==\\s*'[Tt][Rr][Uu][Ee]'";

# The grouped alternative to the pull-request gate, not an independent schedule term elsewhere
# in the condition. This is an exception within that class, not another selector.
def pull_request_schedule_term:
  "\\(\\s*" + pull_request_term + "\\s*\\|\\|\\s*github\\.event_name\\s*==\\s*'schedule'\\s*\\)";

# The term identifying merge-group work, also required on the daily schedule.
def merge_group_term: "github\\.event_name\\s*==\\s*'merge_group'";

# A partial re-run can retain changes' latest outputs, so authorizing only the scope step would
# let another account run selected work. This term authorizes the current attempt as well.
# train identifies the run, not a selecting output.
def train_rerun_term:
  "\\(\\s*needs\\.changes\\.outputs\\.train\\s*!=\\s*'true'\\s*\\|\\|\\s*github\\.triggering_actor\\s*==\\s*'sjawhar'"
  + "\\s*\\|\\|\\s*github\\.triggering_actor\\s*==\\s*'sjawhar-agent\\[bot\\]'\\s*\\)";

def condition: (.if // "") | tostring | gsub(train_rerun_term; "");

def tested_outputs:
  condition
  | ([match("needs\\.changes\\.outputs\\.([A-Za-z0-9_-]+)"; "g") | .captures[0].string]
     - [match(pull_request_term; "g") | "pull_request"])
  | unique;

# The outputs the `if:` tests for NOT 'true', in any case of 'true'.
def not_true_outputs:
  condition
  | [match("needs\\.changes\\.outputs\\.([A-Za-z0-9_-]+)\\s*!=\\s*'[Tt][Rr][Uu][Ee]'"; "g") | .captures[0].string];

exempt as $exempt
| [(.jobs // {}) | to_entries[] | select(.key as $job | $exempt | index($job) | not)
   | {job: .key, outputs: (.value | tested_outputs),
      classed: ((.value | tested_outputs | length) <= 1 and (.value | not_true_outputs | length) == 0),
      pull_request: ((.value.if // "") | tostring | test(pull_request_term)),
      pull_request_on_schedule: ((.value.if // "") | tostring | test(pull_request_schedule_term)),
      merge_group: ((.value.if // "") | tostring | test(merge_group_term))}]
| {selected_by: (map(select(.classed and (.outputs | length) == 1) | {key: .job, value: .outputs[0]}) | from_entries),
   pull_request_only: [.[] | select(.classed and (.outputs | length) == 1 and .pull_request) | .job],
   pull_request_on_schedule: [.[] | select(.classed and (.outputs | length) == 1 and .pull_request_on_schedule) | .job],
   merge_group_only: [.[] | select(.classed and (.outputs | length) == 1 and .merge_group) | .job],
   always_run: [.[] | select(.classed and (.outputs | length) == 0) | .job],
   unclassified: (map(select(.classed | not) | {key: .job, value: .outputs}) | from_entries),
   exempt: $exempt}
