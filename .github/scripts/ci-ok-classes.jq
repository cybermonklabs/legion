# ci-ok's class of a router's jobs, read off each job's own `if:`, so that the only lists of jobs
# written beside the jobs are ci-ok's needs: and CI_OK_EXEMPT, and two pull requests that each add
# a job beside a different one edit no line in common.
#
# Its input is ci.yaml as JSON (`yq -o=json`, or a loaded document dumped as JSON); its output one
# object:
#   planned       each of the five jobs the plan starts (gated_jobs below), but those CI_OK_EXEMPT
#                 names, whose `if:` holds its own start gate,
#                 `needs.changes.outputs.<its id, each - an _>_planned == 'true'`, as a conjunct of
#                 the whole condition (own_gate below), and tests no other output of `changes` but
#                 in the skip term and the marker term: mapped to that output. `changes` publishes
#                 the gate from the plan (Decision 39), so the job starts exactly where the plan
#                 holds its work, and ci-ok holds it to success where the gate is 'true' and to a
#                 skip everywhere else (ci-ok.sh): a skip run plans nothing, and a
#                 formal-models-deep dispatch plans no Bazel entry, so it sets the gates of shard,
#                 browser, lint and browser-report false, and priority-conflicts' 'true' on main's
#                 deep dispatch alone. A planned job is in no other class;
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
#   not_deep      those always_run or same_head names and deep_run does not, which ci-ok holds to
#                 a skip on such a dispatch;
#   unclassified  each job, but the exempt ones, whose `if:` tests an output of `changes` in any
#                 other way, with the outputs it tests: a gate inside a `||`, under a negation, in
#                 another comparison or another job's gate among them, which can start the job
#                 where its own gate is false, so ci-ok.sh fails such a job's result and
#                 check-workflow-files.sh refuses the file (rule 16).
# The marker term, `needs.changes.outputs.merge_group_base != ''`, is read only beside the merge
# group's own test, `github.event_name == 'merge_group' || <marker term>` (marker_form below): it
# runs a merge-group-only job on the merge queue's validated replacement too, as rule 30 of
# ci_workflow_rules.py asks, and selects no work, so it moves the job to no class. Anywhere else
# merge_group_base is one more output tested.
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

# The marker term beside the merge group's own test, which the program reads as that test alone.
def marker_form: "github\\.event_name\\s*==\\s*'merge_group'\\s*\\|\\|\\s*needs\\.changes\\.outputs\\.merge_group_base\\s*!=\\s*''";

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

# Whether the `if:` holds the skip term as one of its conjuncts (.conjuncts, which the main program
# sets from conjuncts once per job).
def holds_skip_term: (.conjuncts // []) | any(. == skip_term);

# The five jobs a start gate starts: those whose `<id>_planned` output `bazel-shards plan` writes
# (tools/bazelci/cmd/bazel-shards/outputs.go, plannedJobs), pr-title's aside, which CI_OK_EXEMPT
# names and which takes no gate (Decision 41). A gate on any other job is one more output tested.
def gated_jobs: ["shard", "browser", "lint", "browser-report", "priority-conflicts"];

# The job's own start gate, by its id (.id, which the main program sets), and whether the `if:`
# holds it, exactly so, as one of its conjuncts, on one of the five.
def gate_output: "\((.id // "") | gsub("-"; "_"))_planned";
def own_gate: "needs.changes.outputs.\(gate_output) == 'true'";
def holds_own_gate: (.id // "") as $id | own_gate as $gate
  | (gated_jobs | index($id) != null) and ((.conjuncts // []) | any(. == $gate));

# The outputs of `changes` the `if:` tests, its skip-term and own-gate conjuncts and the marker
# term beside the merge group's test left out.
def tested_outputs:
  holds_skip_term as $skip | holds_own_gate as $gated | own_gate as $gate
  | (if $skip or $gated
     then .conjuncts | map(select(. as $c | ($skip and $c == skip_term) or ($gated and $c == $gate) | not)) | join(" && ")
     else (.if // "") | tostring end)
  | gsub(marker_form; "github.event_name == 'merge_group'")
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
   | ((.value // {}) + {id: .key}) as $job
   | ($job + {conjuncts: ($job | conjuncts)}) as $job
   | {job: .key, outputs: ($job | tested_outputs), skip: ($job | holds_skip_term), form: ($job | deep_form),
      gate: (if $job | holds_own_gate then $job | gate_output else null end)}]
| map(select(.outputs | length == 0)) as $classed
| ($classed | map(select(.gate == null))) as $ungated
| {planned: ($classed | map(select(.gate != null) | {key: .job, value: .gate}) | from_entries),
   always_run: [$ungated[] | select(.form != "deep" and (.skip | not)) | .job],
   same_head: [$ungated[] | select(.form != "deep" and .skip) | .job],
   deep_run: [$ungated[] | select(.form != "routine") | .job],
   deep_only: [$ungated[] | select(.form == "deep") | .job],
   not_deep: [$ungated[] | select(.form == "routine") | .job],
   unclassified: (map(select(.outputs | length > 0) | {key: .job, value: .outputs}) | from_entries)}
