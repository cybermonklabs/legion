# The jobs of .github/workflows/ci.yaml that a request of one job starts, whether a request may
# name a job at all, and the flags a request writes, read off each job's own `needs:` and `if:`,
# the changes job's outputs and the producers file, so a job that another pull request adds needs
# no list of this program's.
#
# A library, included and never run alone:
#   jq -L .github/scripts 'include "ci-job-graph"; prerequisites("tool-fallback")'
# Its input is one object, {"workflow": <ci.yaml>, "changes_outputs": <the outputs of the changes
# job, in the file ci.yaml's changes job calls>, "producers": <.github/wait-in-place-producers.yaml>},
# each as `yq -o=json` prints it; with no "producers", no job has a producer.
#
#   prerequisites($job)    the jobs a request of $job starts beside it, sorted: its `needs:` jobs
#                          but changes, and the producers the producers file names for it, each of
#                          those followed the same way until nothing is added. The request's
#                          closure is $job and these.
#   consumers($job)        the jobs a replacement of $job's work starts beside it, sorted: each job
#                          whose `needs:` names $job, or whose entry of the producers file does,
#                          each of those followed the same way until nothing is added, but ci-ok,
#                          which needs every job. The replacement's requested_jobs are $job and
#                          these.
#   work_of($name)         the job of ci.yaml a job of a run, listed under <name>, is the work of:
#                          the job id J for which the name is J or starts with `J / ` (a job of the
#                          workflow J calls), or null when no job id is either.
#   dispatch_reason($job)  why a request may not name $job, or null when it may: named_reason($job)
#                          when it gives one. Any other job is ruled out when its `if:` admits no
#                          workflow_dispatch, read in two forms alone, with GitHub's precedence
#                          (`&&` binds tighter than `||`), split as conjuncts($job) splits it. An
#                          event test is an `||` of `github.event_name == '<event>'` tests,
#                          parenthesized or not, each with an optional `&& github.run_attempt ==
#                          '1'`, none of them workflow_dispatch; beside at least one such test, a
#                          disjunct may be the merge queue's replacement term
#                          `needs.changes.outputs.merge_group_base != ''` (rule 30 of
#                          check-ci-filters.sh), which holds on ci-replacement.sh's run alone, the
#                          one writer of that output, and never on a request (the form of
#                          worker-image). The job is ruled out when the whole
#                          condition is an event test (the form of private-names), or when the
#                          condition holds no top-level `||` and one of its top-level `&&`
#                          conjuncts is an event test or one `github.event_name !=
#                          'workflow_dispatch'` test alone. No other form is read: a top-level `||`
#                          that mixes other terms in, which GitHub starts on a dispatch, is not ruled
#                          out here.
#   named_reason($job)     why a request may not name $job by its name alone, or null: changes,
#                          ci-ok and pr-title, since what rules them out is their role or their
#                          steps, which no `if:` shows.
#   conjuncts($job)        $job's `if:` split at the top level, {or, parts}: the condition, `${{ }}`
#                          and the parentheses that enclose all of it taken off, is split at its
#                          top-level `||`, outside parentheses and quotes, as split_top in
#                          check-image-trigger-paths.sh splits it; with more than one part, `or` is
#                          true and the one part is the whole condition, else `or` is false and the
#                          parts are its top-level `&&` conjuncts, each with its enclosing
#                          parentheses taken off.
#   flags                  the flags of the changes job, read off "changes_outputs" in the file's
#                          order: each output whose expression opens with its own scope output's
#                          term, `${{ steps.scope.outputs.<name> && 'true' || ` (tool_fallback's
#                          also reads the schedule step: `${{ (steps.scope.outputs.tool_fallback ||
#                          steps.schedule.outputs.every_job) && 'true' || `), and reads its own
#                          filter, `steps.filter.outputs.<name>`.
#   read_flags($flags)     the members of $flags that the input names as
#                          `needs.changes.outputs.<name>`, sorted: a job's `if:`, or any part of a
#                          job, read as its JSON text.
#   step_gates($flags)     {a step gate: the jobs that read it}: each member of $flags a job reads by
#                          name outside its `if:`, in its `with:`, `env:` or steps, whether or not
#                          some `if:` tests it too.
#
# Read by .github/scripts/ci-scope.sh and ci-replacement.sh, whose harnesses, ci-scope.test.sh
# and ci-replacement.test.sh, hold what they select, and by rule 29 of
# .github/scripts/check-ci-filters.sh (GRAPH_PROGRAM in ci_workflow_rules.py), so the rule and the
# selector read one program.

def _strip: sub("^\\s+"; "") | sub("\\s+$"; "");

def _list: if . == null then [] elif type == "array" then . else [.] end;

def _needs($job): .workflow.jobs[$job].needs | _list;

def _producers($job): (.producers // {})[$job] | _list;

def prerequisites($job):
  . as $graph
  | def grow: (. + [.[] as $member | $graph | _needs($member)[], _producers($member)[] | select(. != "changes")]) | unique;
    [$job] | until(grow == .; grow) | . - [$job];

def consumers($job):
  . as $graph
  | def grow: . as $members
      | (. + [$graph.workflow.jobs | keys[] | select(. != "ci-ok") | . as $other
          | select(any($graph | _needs($other)[], _producers($other)[]; IN($members[]))) ]) | unique;
    [$job] | until(grow == .; grow) | . - [$job];

def work_of($name):
  first(.workflow.jobs | keys[] | . as $id | select($name == $id or ($name | startswith($id + " / ")))) // null;

# _split_top($operator): the input split at each $operator outside parentheses and quoted strings,
# each part stripped.
def _split_top($operator):
  . as $text
  | ($operator | length) as $width
  | reduce range(0; $text | length) as $at (
      {parts: [], start: 0, depth: 0, quoted: false, skip: 0};
      if .skip > 0 then .skip -= 1
      else $text[$at:$at + 1] as $char
        | if $char == "'" then .quoted |= not
          elif .quoted then .
          elif $char == "(" then .depth += 1
          elif $char == ")" then .depth -= 1
          elif .depth == 0 and $text[$at:$at + $width] == $operator then
            .parts += [$text[.start:$at]] | .start = $at + $width | .skip = $width - 1
          else . end
      end)
  | .parts + [$text[.start:]]
  | map(_strip);

# _encloses: whether the input, which opens with "(" and closes with ")", is one parenthesized whole:
# its inner text never closes more than it opens.
def _encloses:
  .[1:-1]
  | reduce explode[] as $char ({depth: 0, quoted: false, whole: true};
      if .whole | not then .
      elif $char == 39 then .quoted |= not
      elif .quoted then .
      elif $char == 40 then .depth += 1
      elif $char == 41 then .depth -= 1 | .whole = (.depth >= 0)
      else . end)
  | .whole;

# _unwrap: the input without the `${{ }}` and the parentheses that enclose all of it.
def _unwrap:
  _strip
  | if startswith("${{") and endswith("}}") then .[3:-2] | _strip else . end
  | until((startswith("(") and endswith(")") and _encloses) | not; .[1:-1] | _strip);

def _event_equal: test("^github\\.event_name\\s*==\\s*'[^']*'$"; "i") and (test("'workflow_dispatch'$"; "i") | not);

def _attempt_one: test("^github\\.run_attempt\\s*==\\s*'1'$"; "i");

def _not_dispatch: test("^github\\.event_name\\s*!=\\s*'workflow_dispatch'$"; "i");

# _replacement_term: whether the input is the merge queue's replacement term, which holds only on
# the replacement run ci-replacement.sh selects, a dispatch that is no request.
def _replacement_term: test("^needs\\.changes\\.outputs\\.merge_group_base\\s*!=\\s*''$"; "i");

# _event_test: whether the input is an event test (the header says what one is).
def _event_test:
  _unwrap
  | _split_top("||") as $either
  | if ($either | length) > 1 then
      all($either[]; _event_test or (_unwrap | _replacement_term)) and any($either[]; _event_test)
    else (_split_top("&&") | map(_unwrap)) as $both
      | (($both | length) == 1 and ($both[0] | _event_equal))
        or (($both | length) == 2
          and ((($both[0] | _event_equal) and ($both[1] | _attempt_one))
            or (($both[1] | _event_equal) and ($both[0] | _attempt_one))))
    end;

def named_reason($job):
  if $job == "changes" then "it is the router, which every run has"
  elif $job == "ci-ok" then "it is the run's verdict, which every run has"
  elif $job == "pr-title" then "it starts on a workflow_dispatch, but its steps skip on one"
  else null end;

def conjuncts($job):
  .workflow.jobs[$job].if // "" | tostring | _unwrap
  | (_split_top("||") | length > 1) as $or
  | {or: $or, parts: (if $or then [.] else _split_top("&&") | map(_unwrap) end)};

def dispatch_reason($job):
  named_reason($job) as $named
  | if $named != null then $named
    else
      (.workflow.jobs[$job].if // "" | tostring | _unwrap) as $condition
      | if $condition == "" then null
        elif ($condition | _event_test)
          or (conjuncts($job) | (.or | not) and any(.parts[]; _event_test or _not_dispatch))
        then "its `if:` admits no workflow_dispatch"
        else null end
    end;

def flags:
  .changes_outputs // {} | to_entries
  | map(.key as $name | (.value | tostring) as $text
    | select(($text | startswith("${{ steps.scope.outputs.\($name) && 'true' || ")
        or startswith("${{ (steps.scope.outputs.\($name) || steps.schedule.outputs.every_job) && 'true' || "))
      and ($text | test("steps\\.filter\\.outputs\\.\($name)(?![A-Za-z0-9_-])")))
    | $name);

def read_flags($flags):
  [tostring | match("needs\\.changes\\.outputs\\.([A-Za-z0-9_-]+)"; "g").captures[0].string]
  | map(select(IN($flags[]))) | unique;

def step_gates($flags):
  reduce (.workflow.jobs // {} | to_entries[]) as $job ({};
    reduce ($job.value | del(.if) | read_flags($flags))[] as $gate (.; .[$gate] += [$job.key]));
