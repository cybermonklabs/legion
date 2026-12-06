# The declared set of jobs the merge-group verdict judges, read from ci.yaml and every workflow
# file a judged caller calls, and the one reading of which jobs are judged (every job of ci.yaml
# but those `.ci.env.CI_OK_EXEMPT` names, which holds both verdict jobs, as check_ci_ok requires)
# and of the files they call.
#
# A module of two definitions, over one JSON object `{"ci": <ci.yaml>, "files": {"<f>": <called
# file>, ...}}`, each workflow YAML converted with `yq -o=json`:
# - `called_files`, which reads `.ci` alone: the local workflow files the judged callers call
#   (`uses: ./.github/workflows/<f>`), each `<f>` once, sorted, one JSON array;
# - `declared_set`: one JSON array, in ci.yaml's job order, one entry per judged job of ci.yaml:
#   - A job that runs steps:
#       {"id": "<job id>", "legs": ["<name>", ...], "whole": ["<name>", ...]}
#     `legs` holds the names GitHub lists the job under (one per static matrix combination, or one
#     name for a non-matrix job); `whole` holds the names GitHub lists a matrix job under once when
#     it ended before its legs were made (its id and its unevaluated `name:` text), or `[]` when it
#     has no matrix.
#   - A job that calls a local workflow (`uses: ./.github/workflows/<f>`):
#       {"id": "<job id>", "whole": ["<caller name>"], "calls": "<f>", "jobs": [<step-job entry>, ...]}
#     `whole` holds the caller's own name (its `name:` or its id), which GitHub lists when the whole
#     call was skipped; `jobs` holds one entry per job of `<f>` in file order, every name prefixed
#     with `<caller name> / `.
#
# Both refuse a CI_OK_EXEMPT that is not a JSON array of job ids and a ci.yaml with no jobs mapping.
# `declared_set` also refuses (exits with an error naming the job) any judged matrix whose legs
# cannot be counted from a mapping of non-empty static lists of plain values, any judged caller
# whose called file is missing from `.files`, and any judged `uses:` of another form. It also
# refuses, naming the job, five shapes GitHub lists under a name the set cannot read, which the
# rule would keep unfinished until the run's bound:
# - a judged job whose `name:` is exactly one `${{ … }}` expression, `${{ matrix.<key> }}`
#   included, since GitHub lists such a job, when it skips it, under the expression's text with no
#   `${{ }}` (run 47226227529 lists its skipped `private-names` so), a name the set does not hold,
#   while a name with text around the expression keeps the delimiters (run 47369406079 lists
#   `envoy-e2e-local / envoy-refill (${{ matrix.scenario }})`);
# - a judged job whose `name:` holds an expression other than `${{ matrix.<key> }}` (any `${{` at
#   all, for a job with no matrix), since GitHub evaluates `github`, `inputs` and `vars` in a
#   `name:` and lists the job under the result (only a skipped job keeps the text);
# - a judged caller whose `name:` holds any `${{`, for the same reason;
# - a judged matrix job, with a `name:` or none, whose matrix holds `${{` in a value, which GitHub
#   evaluates too, naming each leg by the result;
# - a job of a called file that has `uses:`, a call from a called file, whose jobs GitHub lists as
#   `<caller> / <inner caller> / <job>`.
# The set reads no expression in a name but `${{ matrix.<key> }}` with text around it, none in a
# matrix value, and one level of call. So such a job fails I1 on the pull request that adds it,
# rather than every merge group at the bound.
#
# Included with `jq -L <this directory>` by `.github/scripts/ci-ok-merge-group.sh#cmd_judged`,
# which reads the files `called_files` names before it asks for `declared_set`; tested by
# `.github/scripts/ci-ok-merge-group.test.sh` (I1, I2, R4c).

# What each refusal of a name, a matrix value or a call ends with.
def reads_only: "the declared set reads no expression in a name but ${{ matrix.<key> }} with text around it, none in a matrix value, and one level of call";

# The expression in a `name:` the set reads, a leg's value of the job's own matrix.
def matrix_ref: "\\$\\{\\{ *matrix\\.(?<k>[A-Za-z0-9_-]+) *\\}\\}";

# A `name:` that is one `${{ … }}` expression and nothing else.
def one_expression: "^\\$\\{\\{(?:[^}]|\\}(?!\\}))*\\}\\}$";

def exempt_ids:
  (.ci.env.CI_OK_EXEMPT // "[]") as $raw
  | (if ($raw | type) == "string" then ($raw | fromjson) else $raw end) as $list
  | if ($list | type) == "array" and all($list[]; type == "string") then
      $list
    else
      error("CI_OK_EXEMPT is not a JSON array of job ids")
    end;

def matrix_names($p; $id; $n; $m):
  [$m | to_entries | map(.key as $k | .value | map({($k): .})) | combinations | add]
  | map(. as $c
        | $p + (if $n == null then
                  "\($id) (\([$c[] | tostring] | join(", ")))"
                else
                  $n | gsub(matrix_ref;
                    .k as $k
                    | if ($c | has($k)) then ($c[$k] | tostring)
                      else error("\($p)\($id): matrix name references unknown key \($k)") end)
                end));

def legs($p; $id; $job):
  ($job.strategy.matrix // null) as $m | ($job.name // null) as $n
  | if $n != null and ($n | test(one_expression)) then
      error("\($p)\($id): its name \($n | tojson) is one expression and nothing else; GitHub lists a skipped job"
        + " with such a name under the expression's text with no ${{ }}, a name the set does not hold, so the rule"
        + " would keep the job unfinished until the run's bound; \(reads_only)")
    elif $n != null and (if $m == null then $n else $n | gsub(matrix_ref; "") end | test("\\$\\{\\{")) then
      error("\($p)\($id): its name \($n | tojson) holds \(if $m == null then "an expression, and the job has no matrix"
        else "an expression other than ${{ matrix.<key> }}" end); GitHub evaluates it and lists the job under the result,"
        + " never under this text, so the rule would keep the job unfinished until the run's bound; \(reads_only)")
    elif $m == null then
      [$p + ($n // $id)]
    elif ($m | type) == "object" and any($m[] | arrays | .[]; type == "string" and test("\\$\\{\\{")) then
      error("\($p)\($id): its matrix \($m | tojson) holds an expression in a value; GitHub evaluates it and lists each"
        + " leg under a name made of the result, never of this text, so the rule would keep the job unfinished until"
        + " the run's bound; \(reads_only)")
    elif ($m | type) == "object" and ($m | length) > 0
      and all($m[]; type == "array" and length > 0 and all(.[]; type == "string" or type == "number" or type == "boolean"))
      and ($n == null or ($n | test(matrix_ref)))
    then
      matrix_names($p; $id; $n; $m)
    else
      error("\($p)\($id): a matrix whose legs cannot be counted: \($m | tojson)")
    end;

def whole_names($p; $id; $job):
  if ($job.strategy.matrix // null) == null then []
  else ([$p + $id] + [$job.name // empty | $p + .]) | unique end;

def leaf_entry($p; $id; $job):
  {id: $id, legs: legs($p; $id; $job), whole: whole_names($p; $id; $job)};

# called_entry($cname; $f): the entry of one job of the file $f, which a caller named $cname calls,
# from its {key: <job id>, value: <job>}.
def called_entry($cname; $f):
  if (.value.uses // null) != null then
    error("\($cname) / \(.key): it calls \(.value.uses | tojson) from the called file \($f); GitHub lists each job"
      + " of that file as \("\($cname) / \(.key) / <job>" | tojson), never as \("\($cname) / \(.key)" | tojson),"
      + " so the rule would keep the job unfinished until the run's bound; \(reads_only)")
  else
    leaf_entry($cname + " / "; .key; .value)
  end;

def judged_jobs:
  if (.ci.jobs | type) != "object" then
    error("ci.yaml has no jobs mapping")
  else
    exempt_ids as $exempt
    | .ci.jobs | to_entries[] | select(.key as $id | any($exempt[]; . == $id) | not)
  end;

def local_call: select(type == "string" and startswith("./.github/workflows/")) | ltrimstr("./.github/workflows/");

def called_files: [judged_jobs | .value.uses // empty | local_call] | unique;

def declared_set:
  .files as $files
  | [judged_jobs
     | .key as $id | .value as $job
     | if ($job.uses // null) != null then
         (first($job.uses | local_call) // error("\($id): unsupported reusable workflow reference: \($job.uses | tojson)")) as $f
         | ($job.name // $id) as $cname
         | if ($cname | test("\\$\\{\\{")) then
             error("\($id): its name \($cname | tojson) holds an expression; GitHub evaluates it and lists the caller"
               + " and each job it calls under the result, never under this text, so the rule would keep them unfinished"
               + " until the run's bound; \(reads_only)")
           else
             ($files[$f] // error("\($id): called workflow \($f) not provided")) as $called
             | if ($called.jobs | type) != "object" then
                 error("\($id): called workflow \($f) has no jobs mapping")
               else
                 {id: $id,
                  whole: [$cname],
                  calls: $f,
                  jobs: [$called.jobs | to_entries[] | called_entry($cname; $f)]}
               end
           end
       else
         leaf_entry(""; $id; $job)
       end];
