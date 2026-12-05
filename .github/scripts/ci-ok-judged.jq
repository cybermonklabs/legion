# The declared set of jobs the merge-group verdict judges, read from ci.yaml and every workflow
# file a judged caller calls.
#
# Input: one JSON object `{"ci": <ci.yaml>, "files": {"<f>": <called file>, ...}}`, each workflow
# YAML converted with `yq -o=json`, as `ci-ok-merge-group.sh judged <workflows dir>` builds it.
# Output: one JSON array, in ci.yaml's job order, one entry per judged job of ci.yaml (every job
# but those `.ci.env.CI_OK_EXEMPT` names, which holds both verdict jobs, as check_ci_ok requires):
# - A job that runs steps:
#     {"id": "<job id>", "legs": ["<name>", ...], "whole": ["<name>", ...]}
#   `legs` holds the names GitHub lists the job under (one per static matrix combination, or one
#   name for a non-matrix job); `whole` holds the names GitHub lists a matrix job under once when
#   it ended before its legs were made (its id and its unevaluated `name:` text), or `[]` when it
#   has no matrix.
# - A job that calls a local workflow (`uses: ./.github/workflows/<f>`):
#     {"id": "<job id>", "whole": ["<caller name>"], "calls": "<f>", "jobs": [<step-job entry>, ...]}
#   `whole` holds the caller's own name (its `name:` or its id), which GitHub lists when the whole
#   call was skipped; `jobs` holds one entry per job of `<f>` in file order, every name prefixed
#   with `<caller name> / `.
#
# Refuses (exits with an error naming the job) any judged matrix whose legs cannot be counted from
# a mapping of non-empty static lists of plain values, or any judged caller whose called file is
# missing from `.files`.
#
# Read by `.github/scripts/ci-ok-merge-group.sh#cmd_judged` and tested by
# `.github/scripts/ci-ok-merge-group.test.sh` (I1, I2, R4c).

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
                  $n | gsub("\\$\\{\\{ *matrix\\.(?<k>[A-Za-z0-9_-]+) *\\}\\}";
                    .k as $k
                    | if ($c | has($k)) then ($c[$k] | tostring)
                      else error("\($p)\($id): matrix name references unknown key \($k)") end)
                end));

def legs($p; $id; $job):
  ($job.strategy.matrix // null) as $m | ($job.name // null) as $n
  | if $m == null then
      [$p + ($n // $id)]
    elif ($m | type) == "object" and ($m | length) > 0
      and all($m[]; type == "array" and length > 0 and all(.[]; type == "string" or type == "number" or type == "boolean"))
      and ($n == null or ($n | test("\\$\\{\\{ *matrix\\.[A-Za-z0-9_-]+ *\\}\\}")))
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

if (.ci.jobs | type) != "object" then
  error("ci.yaml has no jobs mapping")
else
  exempt_ids as $exempt
  | .files as $files
  | [.ci.jobs | to_entries[]
     | select(.key as $id | any($exempt[]; . == $id) | not)
     | .key as $id | .value as $job
     | if ($job.uses // null) != null then
         if ($job.uses | type) == "string" and ($job.uses | startswith("./.github/workflows/")) then
           ($job.uses | ltrimstr("./.github/workflows/")) as $f
           | ($job.name // $id) as $cname
           | ($files[$f] // error("\($id): called workflow \($f) not provided")) as $called
           | if ($called.jobs | type) != "object" then
               error("\($id): called workflow \($f) has no jobs mapping")
             else
               {id: $id,
                whole: [$cname],
                calls: $f,
                jobs: [$called.jobs | to_entries[] | leaf_entry($cname + " / "; .key; .value)]}
             end
         else
           error("\($id): unsupported reusable workflow reference: \($job.uses | tojson)")
         end
       else
         leaf_entry(""; $id; $job)
       end]
end
