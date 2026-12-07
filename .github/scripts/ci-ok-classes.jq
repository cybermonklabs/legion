# ci-ok's class of a router's jobs, read off each job's own `if:`, so that the only lists of jobs
# written beside the jobs are ci-ok's needs: and CI_OK_EXEMPT, and two pull requests that each add
# a job beside a different one edit no line in common.
#
# Its input is ci.yaml as JSON (`yq -o=json`, or a loaded document dumped as JSON); its output one
# object:
#   always_run    each job, but those CI_OK_EXEMPT names, whose `if:` tests no output of `changes`
#                 (`changes` itself among them), whose `if:` holds no skip term (same_head below)
#                 and is not inputs.formal-models-deep: every job runs on every run but a
#                 formal-models-deep dispatch, and ci-ok holds each to success there (ci-ok.sh);
#   same_head     each job, but the exempt ones, whose `if:` tests an output of `changes` only in
#                 the skip term, `!needs.changes.outputs.same_head_run`, a conjunct of the whole
#                 condition (skip_term below), and is not inputs.formal-models-deep: it runs on
#                 every run but a skip run, whose `changes` found another run of the pull request
#                 doing or done with this head's work, so ci-ok holds it to success on every other
#                 run, and on a skip run, where the term holds it back, takes that run's verdict
#                 (ci-ok.sh);
#   deep_run      each job of those two whose `if:` holds no `!inputs.formal-models-deep`, and each
#                 whose `if:` holds inputs.formal-models-deep: the jobs ci-ok holds to success on a
#                 formal-models-deep dispatch, which runs the formal models alone at the depth deep
#                 (.github/ci-notes/ci.md#a-dispatch-can-run-the-formal-models-at-deep-depth), and
#                 which is never a skip run;
#   deep_only     those deep_run names and neither always_run nor same_head does, run on such a
#                 dispatch alone, which ci-ok holds to a skip on every other run;
#   not_deep      those always_run or same_head names and deep_run does not, the jobs of the shard
#                 plan, which holds no target on such a dispatch: ci-ok holds each to a skip there;
#   unclassified  each job, but the exempt ones, whose `if:` tests an output of `changes` in any
#                 other way, with the outputs it tests: no output of `changes` selects a job, since
#                 `changes` plans the run's requested targets into the shard, browser and lint
#                 jobs and the remote cache decides what runs, so ci-ok.sh fails such a job's result
#                 and check-workflow-files.sh refuses the file (rule 16).
# No reader works the class out a second way: check-workflow-files.sh refuses each job this program
# leaves unclassified, and ci-ok-report.test.sh and ci-workflow-rules.test.sh hold the program to
# each shape of `if:`.
#
# Read by .github/scripts/ci-ok-classes.sh (the ci-ok job, ci-ok-report.sh) and
# .github/scripts/ci_ok_classes.py (check-workflow-files.sh's rule 16, bazel/coverage-list.py): one
# reading, so no reader of the class disagrees with another.

def exempt: (.env.CI_OK_EXEMPT // "[]") | fromjson;

# The skip term, which holds a job back on a skip run alone (.github/ci-notes/ci.md#the-same-head-read-and-the-skip-run).
def skip_term: "!needs.changes.outputs.same_head_run";

# The conjuncts of an `if:`: its text without `${{ }}`, split at each `&&` that stands outside
# every parenthesis and quoted string, each trimmed; null where a `||` stands outside every
# parenthesis, since such a condition is no conjunction and no term of it holds the job back alone.
def conjuncts:
  ((.if // "") | tostring | sub("^\\s*\\$\\{\\{"; "") | sub("\\}\\}\\s*$"; "")) as $text
  | reduce ($text | explode | map([.] | implode))[] as $c
      ({depth: 0, quoted: false, or: false, prev: "", parts: [""]};
       if .quoted then .parts[-1] += $c | .quoted = ($c != "'") | .prev = $c
       elif $c == "'" then .parts[-1] += $c | .quoted = true | .prev = $c
       elif $c == "(" then .parts[-1] += $c | .depth += 1 | .prev = $c
       elif $c == ")" then .parts[-1] += $c | .depth -= 1 | .prev = $c
       elif .depth == 0 and $c == "&" and .prev == "&" then .parts[-1] |= .[:-1] | .parts += [""] | .prev = ""
       elif .depth == 0 and $c == "|" and .prev == "|" then .parts[-1] += $c | .or = true | .prev = ""
       else .parts[-1] += $c | .prev = $c end)
  | if .or then null else [.parts[] | sub("^\\s+"; "") | sub("\\s+$"; "")] end;

# Whether the `if:` holds the skip term as one of its conjuncts.
def holds_skip_term: (conjuncts // []) | any(. == skip_term);

# The outputs of `changes` the `if:` tests, its skip-term conjuncts left out.
def tested_outputs:
  (if holds_skip_term then conjuncts | map(select(. != skip_term)) | join(" && ")
   else (.if // "") | tostring end)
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
   | {job: .key, outputs: (.value | tested_outputs), skip: (.value | holds_skip_term), form: (.value | deep_form)}]
| map(select(.outputs | length == 0)) as $classed
| {always_run: [$classed[] | select(.form != "deep" and (.skip | not)) | .job],
   same_head: [$classed[] | select(.form != "deep" and .skip) | .job],
   deep_run: [$classed[] | select(.form != "routine") | .job],
   deep_only: [$classed[] | select(.form == "deep") | .job],
   not_deep: [$classed[] | select(.form == "routine") | .job],
   unclassified: (map(select(.outputs | length > 0) | {key: .job, value: .outputs}) | from_entries)}
