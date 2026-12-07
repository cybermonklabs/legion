# ci-ok's class of a router's jobs, read off each job's own `if:`. Its only job lists beside the
# jobs are ci-ok's needs: and CI_OK_EXEMPT, with blank lines between neighbouring entries.
# Two pull requests that change different entries edit neither the same nor adjacent lines.
#
# Its input is ci.yaml as JSON (`yq -o=json`, or a loaded document dumped as JSON); its output one
# object:
#   always_run    each job, but those CI_OK_EXEMPT names, whose `if:` tests no output of `changes`
#                 (`changes` itself among them) and is not inputs.formal-models-deep: every job
#                 runs on every run but a formal-models-deep dispatch, and ci-ok holds each to
#                 success there (ci-ok.sh);
#   deep_run      each such job whose `if:` holds no `!inputs.formal-models-deep`, and each whose
#                 `if:` holds inputs.formal-models-deep: the jobs ci-ok holds to success on a
#                 formal-models-deep dispatch, which runs the formal models alone at the depth deep
#                 (.github/ci-notes/ci.md#a-dispatch-can-run-the-formal-models-at-deep-depth);
#   deep_only     those deep_run names and always_run does not, run on such a dispatch alone, which
#                 ci-ok holds to a skip on every other run;
#   not_deep      those always_run names and deep_run does not, the jobs of the shard plan, which
#                 holds no target on such a dispatch: ci-ok holds each to a skip there;
#   unclassified  each job, but the exempt ones, whose `if:` tests an output of `changes`, with the
#                 outputs it tests: no output of `changes` selects a job, since `changes` plans
#                 the run's requested targets into the shard, browser and lint jobs and the remote cache
#                 decides what runs, so ci-ok.sh fails such a job's result and
#                 check-workflow-files.sh refuses the file (rule 16).
# No reader works the class out a second way: check-workflow-files.sh refuses each job this program
# leaves unclassified, and ci-ok-report.test.sh holds the program to each shape of `if:`.
#
# Read by .github/scripts/ci-ok-classes.sh (the ci-ok job, ci-ok-report.sh) and
# .github/scripts/ci_ok_classes.py (check-workflow-files.sh's rule 16): one reading, so no reader
# of the class disagrees with another.

def exempt: (.env.CI_OK_EXEMPT // "[]") | fromjson;

def tested_outputs:
  ((.if // "") | tostring)
  | [match("needs\\.changes\\.outputs\\.([A-Za-z0-9_-]+)"; "g") | .captures[0].string]
  | unique;

# How the `if:` reads the dispatch input formal-models-deep: `routine` where it holds
# `!inputs.formal-models-deep` (the job skips such a dispatch), `deep` where it holds the input
# alone (the job runs on such a dispatch alone), `every` where it names the input nowhere.
def deep_form:
  ((.if // "") | tostring)
  | if test("!\\s*inputs\\.formal-models-deep") then "routine"
    elif test("inputs\\.formal-models-deep") then "deep"
    else "every" end;

exempt as $exempt
| [(.jobs // {}) | to_entries[] | select(.key as $job | $exempt | index($job) | not)
   | {job: .key, outputs: (.value | tested_outputs), form: (.value | deep_form)}]
| map(select(.outputs | length == 0)) as $classed
| {always_run: [$classed[] | select(.form != "deep") | .job],
   deep_run: [$classed[] | select(.form != "routine") | .job],
   deep_only: [$classed[] | select(.form == "deep") | .job],
   not_deep: [$classed[] | select(.form == "routine") | .job],
   unclassified: (map(select(.outputs | length > 0) | {key: .job, value: .outputs}) | from_entries)}
