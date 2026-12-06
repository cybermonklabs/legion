# The jobs of .github/workflows/ci.yaml that a request of one job starts, whether a request may
# name a job at all, and the flags a request writes, read off each job's own `needs:` and `if:`,
# and each job's native wait steps. Selection facts come only from the caller formulas, including
# forwarded step gates; this library is the closed reader shared by classes, rules and scope
# discovery.
#
# A library, included and never run alone:
#   jq -L .github/scripts 'include "ci-job-graph"; prerequisites("tool-fallback")'
# Its input is {workflow: <ci.yaml>, documents: {<repository-relative called workflow path>:
# <document>, ...}}, each document as `yq -o=json` prints it. Supply every local workflow ci.yaml's
# jobs call.
#
#   wait_producers         {each router job with waits: its sorted, unique producer-job list},
#                          read from WAIT_IN_PLACE_PRODUCERS in step env, including called jobs.
#                          In a shared called file a sub-job named for a caller belongs only to
#                          that caller; any other sub-job belongs to every caller.
#   prerequisites($job)    the jobs a request of $job starts beside it, sorted: its `needs:` jobs
#                          but changes, and its native wait producers, each followed the same way
#                          until nothing is added. The request's closure is $job and these.
#   needs_prerequisites($job) the same closure over `needs:` alone, without wait edges.
#   dispatch_reason($job)  why a request may not name $job, or null when it may: named_reason($job)
#                          when it gives one. Any other job is ruled out when its `if:` admits no
#                          workflow_dispatch, read in two forms alone, with GitHub's precedence
#                          (`&&` binds tighter than `||`), split as conjuncts($job) splits it. An
#                          event test is an `||` of `github.event_name == '<event>'` tests,
#                          parenthesized or not, each with an optional `&& github.run_attempt ==
#                          '1'`, none of them workflow_dispatch. The job is ruled out when the whole
#                          condition is an event test (the form of private-names), or when the
#                          condition holds no top-level `||` and one of its top-level `&&`
#                          conjuncts is an event test or one `github.event_name !=
#                          'workflow_dispatch'` test alone. No other form is read: a top-level `||`
#                          that mixes other terms in, which GitHub starts on a dispatch, is not ruled
#                          out here.
#   named_reason($job)     why a request may not name $job by its name alone, or null: changes,
#                          ci-ok, cancel-started and pr-title, since what rules them out is their
#                          role or their steps, which no `if:` shows.
#   conjuncts($job)        $job's `if:` split at the top level, {or, parts}: the condition, `${{ }}`
#                          and the parentheses that enclose all of it taken off, is split at its
#                          top-level `||`, outside parentheses and quotes, as split_top in
#                          check-image-trigger-paths.sh splits it; with more than one part, `or` is
#                          true and the one part is the whole condition, else `or` is false and the
#                          parts are its top-level `&&` conjuncts, each with its enclosing
#                          parentheses taken off.
#   selection_formula     one complete D5 formula, or null. Returns its key, hold and schedule
#                          facts and its exact expression, never an evaluation of that expression.
#   selection_condition   approved positive tests and negative scope tests in a condition, plus
#                          text left unread. Only conjuncts and the existing fail-open OR are read.
#   selection_sources     every approved selection in a caller if or forwarded with value.
#   flags                  selection keys from those sources, including exempt jobs.
#   read_flags($flags)     scope/filter keys read by the input condition or forwarded value.
#   step_gates($flags)     {key: callers reading it outside their if}, including forwarded gates.
#
# Read by .github/scripts/ci-scope.sh, whose harness, ci-scope.test.sh, holds what it selects, and
# by rule 29 of .github/scripts/check-ci-filters.sh (GRAPH_PROGRAM in ci_workflow_rules.py), so the
# rule and the selector read one program.

def _strip: sub("^\\s+"; "") | sub("\\s+$"; "");

def _list: if . == null then [] elif type == "array" then . else [.] end;

def _needs($job): .workflow.jobs[$job].needs | _list;

# The same source rows drive the aggregate and rule 28's source-attributed refusals.
def _wait_steps:
  . as $graph
  | (.workflow.jobs // {}) as $jobs
  | (reduce ($jobs | to_entries[]) as $job ({};
      ($job.value.uses // "") as $uses
      | if $uses | startswith("./.github/workflows/") then
          .[$uses | ltrimstr("./")] += [$job.key]
        else . end)) as $callers
  | (($jobs | to_entries[]
      | {owners: [.key], path: ".github/workflows/ci.yaml", job: .key, steps: .value.steps}),
     ($callers | to_entries[] as $called
      | ($graph.documents[$called.key].jobs // {} | to_entries[])
      | .key as $subjob
      | {owners: (if ($called.value | length) > 1 and ($called.value | index($subjob)) != null
                  then [$subjob] else $called.value end),
         path: $called.key, job: $subjob, steps: .value.steps})) as $source
  | ($source.steps // [] | to_entries[])
  | select(.value.env | type == "object")
  | select(.value.env | has("WAIT_IN_PLACE_PRODUCERS"))
  | {owners: $source.owners, path: $source.path, job: $source.job, step: (.key + 1),
     producers: ([.value.env.WAIT_IN_PLACE_PRODUCERS | tostring | splits("\\s+")
                  | select(length > 0)] | unique)};

def wait_producers:
  reduce (_wait_steps | select(.producers | length > 0)) as $wait ({};
    reduce $wait.owners[] as $owner (.;
      .[$owner] = ((.[$owner] // []) + $wait.producers | unique)));

def _closure($job; $producers):
  . as $graph
  | def grow: (. + [.[] as $member
      | ($graph | _needs($member)[]), ($producers[$member] // [])[]
      | select(. != "changes")]) | unique;
    [$job] | until(grow == .; grow) | . - [$job];

def prerequisites($job): wait_producers as $producers | _closure($job; $producers);

def needs_prerequisites($job): _closure($job; {});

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

# _event_test: whether the input is an event test (the header says what one is).
def _event_test:
  _unwrap
  | _split_top("||") as $either
  | if ($either | length) > 1 then all($either[]; _event_test)
    else (_split_top("&&") | map(_unwrap)) as $both
      | (($both | length) == 1 and ($both[0] | _event_equal))
        or (($both | length) == 2
          and ((($both[0] | _event_equal) and ($both[1] | _attempt_one))
            or (($both[1] | _event_equal) and ($both[0] | _attempt_one))))
    end;

def named_reason($job):
  if $job == "changes" then "it is the router, which every run has"
  elif $job == "ci-ok" then "it is the run's verdict, which every run has"
  elif $job == "cancel-started" then "it is the merge queue's control, which runs only on a merge group"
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

# The only aggregate property spelling this cutover permits. No arbitrary fromJSON expression
# becomes a gate merely because it mentions an aggregate.
def _selection_key($aggregate):
  ("^fromJSON\\(\\s*needs\\.changes\\.outputs\\." + $aggregate
    + "\\s*\\|\\|\\s*'\\{\\}'\\s*\\)\\.(?<key>[A-Za-z0-9_-]+)$") as $pattern
  | if test($pattern) then capture($pattern).key else null end;

def selection_formula:
  _unwrap as $expression
  | ($expression | _split_top("||")) as $either
  | ($either[0] | _split_top("&&")) as $start
  | ($start[0] | _unwrap | _split_top("||")) as $scope
  | ($scope[0] | _selection_key("scope")) as $key
  | (($scope | length) == 2) as $scheduled
  | (($either | length) == 3) as $held
  | ($either[1] // "" | _split_top("&&")) as $filter
  | if $key != null and ($start | length) == 2 and $start[1] == "'true'"
      and (($scope | length) == 1 or
        ($scheduled and $key == "tool_fallback"
          and ($scope[1] | _selection_key("schedule")) == "every_job"))
      and ((($either | length) == 2 and ($filter | length) == 1)
        or ($held and $either[2] == "'false'" and ($filter | length) == 2
          and $filter[0] == "github.event_name != 'pull_request'"))
      and ($filter[-1] | _selection_key("filter_verdicts")) == $key
      and ($scheduled and $held | not)
      and ($scheduled == ($key == "tool_fallback"))
    then {key: $key, hold: $held, schedule: $scheduled, expression: $expression}
    else null end;

def selection_test:
  _unwrap as $text
  | if ($text | startswith("(")) and ($text | test("\\)\\s*==\\s*'true'$")) then
      ($text | sub("\\s*==\\s*'true'$"; "") | selection_formula) as $formula
      | if $formula == null then null else $formula + {text: $text} end
    else null end;

def _negative_selection:
  _unwrap as $text
  | if $text | test("\\s*!=\\s*'true'$") then
      ($text | sub("\\s*!=\\s*'true'$"; "") | _selection_key("scope")) as $key
      | if $key == null then null else {key: $key, text: $text} end
    else null end;

# This reads structure, not truth values. In particular it never turns a negation or a mixed OR
# containing a valid selector into a positive selection.
def _selection_terms:
  _unwrap as $text
  | ($text | selection_test) as $positive
  | ($text | _negative_selection) as $negative
  | if $positive != null then {positive: $positive}
    elif $negative != null then {negative: $negative}
    else ($text | _split_top("||")) as $either
      | if ($either | length) > 1 then
          if ($either | length) == 2 and $either[0] == "needs.changes.result != 'success'"
          then $either[1] | _selection_terms else empty end
        else ($text | _split_top("&&")) as $both
          | if ($both | length) > 1 then $both[] | _selection_terms else empty end
        end
    end;

def selection_condition:
  tostring as $text
  | [$text | _selection_terms] as $terms
  | {selectors: [$terms[] | .positive // empty],
     negative: [$terms[] | .negative // empty],
     remainder: (reduce $terms[] as $term ($text;
       split(($term.positive // $term.negative).text) | join("")))};

def selection_sources:
  [.workflow.jobs // {} | to_entries[] as $job
   | (($job.value.if // "" | selection_condition | .selectors[]
       | . + {job: $job.key, place: "if"}),
      (($job.value.with // {}) | to_entries[]
       | .key as $input | .value | tostring | selection_formula
       | select(. != null) | . + {job: $job.key, place: ("with." + $input)}))];

def flags:
  [selection_sources[].key] | unique;

def read_flags($flags):
  tostring
  | [match("fromJSON\\(\\s*needs\\.changes\\.outputs\\.(?:scope|filter_verdicts)\\s*\\|\\|\\s*'\\{\\}'\\s*\\)\\.([A-Za-z0-9_-]+)"; "g")
     | .captures[0].string]
  | map(select(IN($flags[]))) | unique;

def step_gates($flags):
  reduce (.workflow.jobs // {} | to_entries[]) as $job ({};
    reduce ($job.value | del(.if) | .. | strings | read_flags($flags)[]) as $gate
      (.; .[$gate] = ((.[$gate] // []) + [$job.key] | unique)));
