# ci-ok's three classes of the router's jobs, read off each job's own `if:`, so that no list of
# jobs is written beside the jobs and two pull requests that add a job each edit no line in common.
#
# Its input is ci.yaml as JSON (`yq -o=json`, or a loaded document dumped as JSON); its output one
# object:
#   selected_by        each job, but those CI_OK_EXEMPT names, whose `if:` tests exactly one output
#                      of `changes` for 'true', mapped to that output: ci-ok.sh holds the job to
#                      success when the output is 'true' (ci-ok.jq);
#   pull_request_only  those of them whose `if:` also holds `github.event_name == 'pull_request'`:
#                      selected only on a pull_request run;
#   always_run         each job, but those CI_OK_EXEMPT names, whose `if:` tests no output of
#                      `changes` (`changes` itself among them): it runs on every change, and ci-ok
#                      holds it to success on every run;
#   unclassified       each job, but the exempt ones, whose `if:` tests more than one output, with
#                      those outputs: ci-ok cannot say which one selects it, so ci-ok.sh fails its
#                      result and check-ci-filters.sh refuses the file.
# Every test of an output counts, a test that it is NOT 'true' among them: such a term skips the job
# on a run that selects both outputs, where ci-ok, reading the job as selected by the other, would
# fail the skip (a job with such a term is CI_OK_EXEMPT's, as dispatch-references is). The list of
# matched filters, which gates steps, selects no job and does not count.
# check-ci-filters.sh holds this reading to its own reading of every job's `if:` in the workflow, so a
# defect here fails that check on this tree (rule 7).
#
# Read by .github/scripts/ci-ok-classes.sh (the ci-ok job, ci-ok-report.sh) and
# .github/scripts/ci_ok_classes.py (lane-verdicts.py, check-ci-filters.sh): one reading, so no
# reader of the classes disagrees with another.

def exempt: (.env.CI_OK_EXEMPT // "[]") | fromjson;

def tested_outputs:
  ((.if // "") | tostring)
  | [match("needs\\.changes\\.outputs\\.([A-Za-z0-9_-]+)"; "g") | .captures[0].string]
  | map(select(. != "matched_filters"))
  | unique;

exempt as $exempt
| [(.jobs // {}) | to_entries[] | select(.key as $job | $exempt | index($job) | not)
   | {job: .key, outputs: (.value | tested_outputs),
      pull_request: ((.value.if // "") | tostring | test("github\\.event_name\\s*==\\s*'pull_request'"))}]
| {selected_by: (map(select(.outputs | length == 1) | {key: .job, value: .outputs[0]}) | from_entries),
   pull_request_only: [.[] | select((.outputs | length == 1) and .pull_request) | .job],
   always_run: [.[] | select(.outputs | length == 0) | .job],
   unclassified: (map(select(.outputs | length > 1) | {key: .job, value: .outputs}) | from_entries)}
