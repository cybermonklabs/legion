#!/usr/bin/env bash
# The replacement of a merge-group job lost from outside its run: the one rule that classes an
# ended job of a run, and the modes that act on its classes. A job cancelled
# from outside its run, or ended by a lost runner, is run again in a replacement run rather than
# removing the group's entry; every other ended job keeps the result it ended with.
#
# The rule. Each job of a jobs file that has ended is classed by the first of these rows that fits,
# in this order (.github/ci-notes/ci-job-ci-ok.md#the-classification-rule). The class line names the
# row and its kind; `classify` answers the kind as success, outside or failure.
#
#   CL1   the job has not ended                                    unfinished: no class
#   CL2   conclusion success                                       success
#   CL3   conclusion skipped                                       skipped (classify: failure)
#   CL4   a failure annotation starts "The run was canceled", or is
#         "Canceling since a higher priority waiting request for <group> exists" with a <group> of
#         ci.yaml's own, which starts `ci-`: the whole run was cancelled  failure
#   CL5   cancelled, and an annotation starts "The job has exceeded the maximum execution time of"
#                                                                  its own limit: failure
#   CL6   cancelled, it ran on a runner, and its run time reaches its limit
#                                                                  its own limit: failure
#   CL6b  cancelled, and the limit reader finds no one limit for its name     failure
#   CL6c  cancelled, not CL9, and a failure marker stands before the cancel   failure
#   CL7   cancelled, and none of the rows above                    cancelled from outside: outside
#   CL8   failure, and runner-shutdown.sh reads a lost runner's form 1, 2 or 3   outside
#   CL9   failure, or cancelled after its wait failed: its one failed step wrote the marker
#         `cancelled from outside, upstream: <producer>` for a producer it waits for, which this
#         rule classes CL7, CL8 or CL9                             outside
#   CL9b  failure of a job that runs after a failed need, whose every failed step wrote only the
#         lines a lost leg makes it write, and whose failed needs hold only lost leaves   outside
#   CL10  any other ended job                                      failure
#
# The run time of a cancelled job runs from its `started_at` to the `completed_at` of its first step
# that concluded `cancelled`, or to the job's `completed_at` when no step did: the cancel's cleanup
# (its `always()` steps) does not count. The same moment is the cancel moment of CL6c.
#
# The failure markers of a cancelled job (CL6c), read off its record and its log:
#   - a step that started before the cancel moment concluded `failure`: one numbered before the
#     first step that concluded `cancelled`, since steps run in their order and GitHub gives their
#     times in whole seconds that steps share; where no step with a number concluded `cancelled`,
#     or the failed step has no number, one that started in a second before the cancel moment, or
#     whose start or cancel moment the record does not give, since a time not read proves no step
#     was cleanup after the cancel;
#   - before the cancel's own line (the paragraph after this list says which line that is), an
#     `##[error]` line that is none of the lines of the three lost-runner forms;
#   - before the cancel's own line, a failure line of a test runner that a required job of ci.yaml
#     runs, or Bazel's line of a target that failed, as runner-shutdown.sh lists them ("The
#     failure markers"), each read after the line's time with its ANSI escape sequences removed,
#     and none with a count of 0: Bazel's `FAIL: //<label>` line (not that of a try a later try
#     may pass), its `TIMEOUT: //<label>` line, its `//<label> ... FAILED in` and `... TIMEOUT
#     in` summaries, its count `Executed <n> out of <m> tests` with 1 or more that failed, and its
#     `ERROR: ` lines; Bun's `(fail)` line and its `<n> fail` summary; go test's and gotestsum's
#     `--- FAIL:`, `=== FAIL:` and `FAIL<tab><package>` lines and gotestsum's `DONE <n> tests,
#     <m> failure(s)` line; Playwright's `✘` line and its `<n> failed` summary; and a pytest or
#     vitest summary with 1 or more failed;
#   - a log that holds no line of text, or, where a step concluded `cancelled`, no cancel line
#     (`##[error]The operation was canceled.`) in the seconds of the first such step: such a log
#     shows no proof that nothing failed, as a 404 does not.
# The cancel's own line is the first `##[error]The operation was canceled.` line in the seconds of
# the first step that concluded `cancelled`, or, where no step did, the log's first such line. A
# cancel line before it ends no reading of markers: it is an `##[error]` line like any other, and
# so a marker.
# A job that never ran on a runner (no `runner_name`, no step) has no log to read. A cancelled job
# that ran and whose log GitHub answers 404 for shows no proof that nothing failed, so it is CL6c.
# A test runner that a later change adds to a required job needs its own marker in
# runner-shutdown.sh, whose markers the lost-runner forms 1 and 2 read too, before the shutdown
# message (CL8).
#
# The limit of a job and the names it is listed under come from the workflow files of the
# checkout, which is the group's tree: ci.yaml and each file its jobs call. A job of ci.yaml has
# its own `timeout-minutes`; a job of a called file, listed `<caller> / <name>`, has the limit of
# the job of that file whose name renders as <name>. A `name:` with no expression renders as
# itself; one that is a single expression renders as each string literal in it that is no operand
# of `==` or `!=`; one with text around `${{ matrix.<key> }}` renders once for each leg of a
# literal matrix; no `name:` renders as the id, and as `<id> (<values>)` for each leg of a literal
# matrix. The whole `name:` text of a job with an expression, and the bare id of a matrix job, are
# names of it too, as GitHub lists a job it skipped or ended before its legs were made.
# A matrix that is no literal one, as ci.yaml's shard, browser and lint take theirs from
# `fromJSON(needs.changes.outputs.<job>)`, has entries the reader cannot list: its job renders as
# its whole `name:` text, or as its id where it has no `name:`, and each entry as a template does,
# a name of that job made of its `name:` with any value in place of its one `${{ matrix.<key> }}`
# expression (`shard (x86-64-1)` for `shard (${{ matrix.entry.entry }})`), or, for a job with no
# `name:` or a `name:` with no expression, of `<id> (<any value>)` (`lint (lint)`), as for a leg of
# a literal matrix.
# A job that sets no limit has 360. A name that two jobs with two limits render, by their names or
# their templates, or no job, has no limit.
# The reader leaves out every job that CI_OK_EXEMPT names but pr-title, and ci-ok-merge-group.
#
# The producers a job waits for (CL9): the failed step is the step of the consumer's job, in the
# file that defines it, whose `name:` is the failed step's name in the record; its `run:`, `with:`
# and `env:` text must name the producer as a whole word. A producer of the same caller is named
# by its job id in that file. A producer of another caller, or a job of ci.yaml, is named by its
# ci.yaml id, and .github/wait-in-place-producers.yaml of the checkout must list that id for the
# consumer's ci.yaml id; with no such file no such consumer is CL9.
#
# What it reads, and from where:
#   <jobs file>  one JSON array of the job objects of a run's latest attempt, steps included (the
#                jobs route's `.jobs[]` of every page). The run is the jobs' own `run_id`.
#   the workflow files: CI_OK_WORKFLOW, else .github/workflows/ci.yaml beside this script; the files
#                its jobs call by `./.github/workflows/<file>`, from the same tree; and that tree's
#                .github/wait-in-place-producers.yaml (each waiting ci.yaml job id mapped to the
#                producer job ids it waits for), where the tree holds it. They are read once for
#                each run of the script.
#   GitHub, through runner-shutdown.sh, which reads each job's failure annotations and its log
#                through gh-read.sh's ladder and reads the lost-runner forms (CL8). It keeps what it
#                read in RUNNER_SHUTDOWN_CACHE, a directory of this run of the script unless the
#                caller names one: only ended jobs are read, so a kept read stays true. Each file
#                is written there under a name of its own and moved into place, so several calls
#                that share one cache at the same moment each read whole files.
#
# Its environment: GH_TOKEN (`actions: read`, `checks: read`), GITHUB_REPOSITORY, and the optional
# CI_OK_WORKFLOW, RUNNER_SHUTDOWN_CACHE and GH_RETRY_SECONDS (gh-read.sh's delay, the tests' knob).
#
# Its modes, one on the first argument:
#   classify <jobs file> <producer job name>
#     writes one line on stdout, `<producer job name>\t<class>`, the class `success`, `outside` or
#     `failure`, and the job's class line on stderr. It makes no dispatch, no upload and no write.
#     Exits 0 when it classed the job; 1 when it did not: the jobs file lists no one job of that
#     name, the job has not ended, or GitHub refused a read it needed at every attempt. A usage
#     error exits 2.
#   verdict <jobs file>
#     the merge group's verdict: one line on stdout for each job whose state is not its own listed
#     conclusion (`upload`, `replacing`, `replaced` or `no-replacement`), dispatching the
#     replacement runs of the works of the jobs this rule classes outside (WK1 to WK22).
#   wait
#     the ci-ok job's wait for those replacement runs, which calls `verdict` every minute.
#   ci-ok-replace-work.sh, which this script sources, says what each of the two reads, writes and
#   prints.
#
# The class line, on stderr for each ended job it classes: `ci-ok-replace: <job name>: <row>
# (<kind>)`, the kind success, skipped, outside or failure. No caller parses it.
#
# Sourced, it defines its functions, runs no mode, reads nothing, writes nothing and sets no shell
# option of its caller's: sourcing it sources runner-shutdown.sh and gh-read.sh, which define
# functions alone. A caller that sources it sets `replace_scratch` to a directory of its own before
# it calls a function that reads the workflow files, which keep what they read there for the
# caller's run, and sets RUNNER_SHUTDOWN_CACHE where it wants runner-shutdown.sh's reads kept.
# The workflow files are those of the checkout, as for the modes: CI_OK_WORKFLOW at the first such
# call, else .github/workflows/ci.yaml beside this script. These are for such a caller:
#   replace_limit <listed name>: prints the limit in minutes of the job a run lists under that
#     name (`<caller> / <leaf>` for a job of a called file, `<job> (<entry>)` for an entry of a
#     matrix the reader cannot list), and nothing when the name has no one limit. Returns 1,
#     having said why, when a workflow file cannot be read.
#   replace_def <listed name>: prints the one job definition the name leads to, one JSON object,
#     and nothing when it leads to none or to more than one: its `caller` (the ci.yaml id of the
#     job that calls its file, null for a job of ci.yaml), `id`, `limit`, `needs` (job ids of its
#     own file) and `after_failed_need` (true when its `if:` runs it after a need that failed),
#     among the fields the reader below names. Returns 1 as replace_limit does.
#   replace_cancel_moment <job JSON> [<now>]: prints the cancel moment of a job object of the jobs
#     route, in epoch seconds: the `completed_at` of its first step that concluded `cancelled`,
#     else the job's own `completed_at`, else <now> where it is given (a job still running, as a
#     job sees itself); nothing when none of them is.
#   replace_run_seconds <job JSON> [<now>]: prints the run time of a cancelled job in seconds,
#     from its `started_at` to that cancel moment; nothing when it has none.
#   replace_failed_before_cancel <job JSON> [<now>]: prints true when a step that started before
#     that cancel moment concluded `failure` (the first failure marker of CL6c), else false: a step
#     numbered before the first step that concluded `cancelled`; where no step with a number
#     concluded `cancelled`, or the failed step has no number, a step that started in a second
#     before the cancel moment, or whose `started_at` or cancel moment is not known.
#   replace_class <job JSON>, with `replace_jobs` the path of the jobs file: prints `<row> <kind>`
#     of the job (row CL1 to CL10, CL6b, CL6c or CL9b; kind unfinished, success, skipped, outside
#     or failure), and returns 1 when GitHub refused a read it needed at every attempt.
#   replace_producer <job JSON>: prints the producer a CL9 job's marker names.
#   replace_waits_for <consumer job name> <step name> <producer job name>: prints true when that
#     step of the consumer's job definition waits for the producer, else false; it reads the
#     workflow files alone, no log or annotation.
#   replace_class_line <job name> <row> <kind>: prints the class line.
#   replace_inventory: prints the path of the inventory of the workflow files.
#
# Run from anywhere: .github/scripts/ci-ok-replace.sh classify <jobs file> <producer job name>
#   (and `verdict <jobs file>`, `wait`, with the environment ci-ok-replace-work.sh names)
# Its tests are in ci-ok-replace.test.sh, which Bazel runs as
# `//.github/scripts:ci_ok_replace_test`; the verdict's and the wait's are in
# ci-ok-replace-work.test.sh.
if [ "${BASH_SOURCE[0]}" = "$0" ]; then
  set -euo pipefail
  shopt -s inherit_errexit
fi

replace_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/runner-shutdown.sh
source "$replace_dir/runner-shutdown.sh"

# The jq definitions every program below shares, after runner-shutdown.sh's (its
# runner_shutdown_seconds is a time in whole seconds): whether a job ran on a runner, the cancel
# moment of a job and the run time of a cancelled job (null where the job has no cancel moment
# yet), and whether a step failed before the cancel moment.
_replace_jq="$_runner_shutdown_jq"'
def replace_ran: ((.runner_name // "") != "") or (((.steps // []) | length) > 0);
def replace_cancel_moment($now):
  (first((.steps // []) | sort_by(.number)[] | select(.conclusion == "cancelled") | .completed_at // empty)
    // .completed_at) | if . == null then $now else runner_shutdown_seconds end;
def replace_run_seconds($now):
  replace_cancel_moment($now) as $moment
  | if $moment == null or .started_at == null then null else $moment - (.started_at | runner_shutdown_seconds) end;
def replace_run_seconds: replace_run_seconds(null);
def replace_failed_before_cancel($now):
  (first((.steps // []) | sort_by(.number)[] | select(.conclusion == "cancelled") | .number | numbers) // null) as $cancelled
  | replace_cancel_moment($now) as $moment
  | any((.steps // [])[]; .conclusion == "failure"
      and (if $cancelled != null and (.number | type) == "number" then .number < $cancelled
           else .started_at == null or $moment == null or (.started_at | runner_shutdown_seconds) < $moment end));
'

# _replace_now <now or empty>: the jq value of an optional <now>, null where none is given.
_replace_now() {
  if [ -n "${1:-}" ]; then printf '%s\n' "$1"; else echo null; fi
}

replace_cancel_moment() {
  jq -r --argjson now "$(_replace_now "${2:-}")" "$_replace_jq"'replace_cancel_moment($now) // empty' <<<"$1"
}

replace_run_seconds() {
  jq -r --argjson now "$(_replace_now "${2:-}")" "$_replace_jq"'replace_run_seconds($now) // empty' <<<"$1"
}

replace_failed_before_cancel() {
  jq -r --argjson now "$(_replace_now "${2:-}")" "$_replace_jq"'replace_failed_before_cancel($now)' <<<"$1"
}

# The reader of the workflow files: given {ci, ci_path, files, map}, ci.yaml's document, its path,
# each called file's document by the `uses:` that names it (null where the tree holds none), and
# the producers map (null where the tree holds none), it prints the inventory:
#   defs      one object for each job: its caller (the ci.yaml id of the job that calls its file,
#             null for a job of ci.yaml), file, id, the names it renders as (`rendered`) and every
#             name it is listed under (`names`), its templates (`templates`, each the text before
#             and after the value of an entry of a matrix that is not literal, `pre` and `post`;
#             none for any other job), its limit (null for an expression), its instances (one, or
#             one for each leg of a literal matrix, each with the names it is listed under; null
#             for a matrix that is not literal), its needs, whether it runs after a failed need,
#             its job-level concurrency group, its steps (name and definition text) and whether
#             the reader leaves it out;
#   by_name   each name of a job the reader keeps, mapped to the indices of the defs it names (a
#             template's names are matched by replace_at below, as they cannot be listed);
#   map       the producers map; ci_jobs, the ids of ci.yaml's jobs; exempt, CI_OK_EXEMPT.
_replace_inventory_jq='
def literal_legs:
  (.strategy.matrix // null) as $m
  | if $m == null then null
    elif ($m | type) == "object" and ($m | length) > 0
      and all($m | to_entries[]; .key != "include" and .key != "exclude"
        and (.value | type) == "array" and (.value | length) > 0
        and all(.value[]; type == "string" or type == "number" or type == "boolean"))
    then reduce ($m | to_entries[]) as $e ([{}]; [.[] as $leg | $e.value[] | $leg + {($e.key): tostring}])
    else "unexpandable" end;
def expressions($n): [$n | scan("\\$\\{\\{")] | length;
def literal_names($n):
  [$n | match("\u0027([^\u0027]*)\u0027"; "g")
   | select(($n[0:.offset] | test("(==|!=)\\s*$") | not)
       and ($n[(.offset + .length):] | test("^\\s*(==|!=)") | not))
   | .captures[0].string];
def matrix_name: "^(?<pre>.*)\\$\\{\\{\\s*matrix\\.(?<key>[A-Za-z0-9_-]+(\\.[A-Za-z0-9_-]+)*)\\s*\\}\\}(?<post>.*)$";
def rendered($id; $job; $legs):
  ($job.name // null) as $n
  | if $n == null then
      (if ($legs | type) == "array" then [$legs[] | "\($id) (\(to_entries | map(.value) | join(", ")))"]
       else [$id] end)
    elif ($n | type) != "string" then []
    elif expressions($n) == 0 then [$n]
    elif expressions($n) == 1 and ($n | test(matrix_name)) then
      ($n | capture(matrix_name)) as $c
      | if ($legs | type) == "array" and all($legs[]; has($c.key)) then [$legs[] | $c.pre + .[$c.key] + $c.post]
        elif $legs == "unexpandable" then [$n]
        else [] end
    elif expressions($n) == 1 and ($n | test("^\\$\\{\\{.*\\}\\}$")) then literal_names($n)
    else [] end;
# The templates of a job whose matrix is not literal: its `name:` around its one matrix expression,
# or `<id> (` and `)` where it has no `name:` or one with no expression.
def templates($id; $job; $legs):
  ($job.name // null) as $n
  | if $legs != "unexpandable" then []
    elif $n == null or (($n | type) == "string" and expressions($n) == 0) then [{pre: "\($id) (", post: ")"}]
    elif ($n | type) == "string" and expressions($n) == 1 and ($n | test(matrix_name)) then
      [$n | capture(matrix_name) | {pre, post}]
    else [] end;
def needs_of: (.needs // []) | if type == "array" then . else [.] end;
def after_failed_need:
  ((.if // "") | tostring) as $if
  | needs_of as $needs
  | ($needs | length) > 0
    and ($if | test("always\\(\\)|cancelled\\(\\)|failure\\(\\)"))
    and any($needs[]; . as $need | $if | test("needs\\.\($need)\\.result\\s*==\\s*\u0027success\u0027") | not);
def step_text:
  [(.run // "" | tostring),
   ((.with // {}) | to_entries[] | "\(.key): \(.value)"),
   ((.env // {}) | to_entries[] | "\(.key): \(.value)")] | join("\n");
def def_of($caller; $file; $id; $job; $left_out):
  ($job | literal_legs) as $legs
  | {caller: $caller, file: $file, id: $id, left_out: $left_out,
     rendered: rendered($id; $job; $legs),
     templates: templates($id; $job; $legs),
     extra: ([if (($job.name // "") | tostring | contains("${{")) then $job.name else empty end]
       + [if $legs != null then $id else empty end]),
     instances: (if $legs == null then [{names: rendered($id; $job; null)}]
       elif ($legs | type) == "array" then
         [$legs[] as $leg | {names: ([rendered($id; $job; [$leg])[], "\($id) (\($leg | to_entries | map(.value) | join(", ")))"] | unique)}]
       else null end),
     limit: (($job["timeout-minutes"] // 360) | if type == "number" then . else null end),
     needs: ($job | needs_of),
     after_failed_need: ($job | after_failed_need),
     group: (($job.concurrency // null) | if type == "object" then .group elif type == "string" then . else null end),
     steps: [($job.steps // [])[] | {name: (.name // null), text: step_text}]};
def under($prefixes):
  .rendered = [$prefixes[] as $p | .rendered[] | "\($p) / \(.)"]
  | .extra = [$prefixes[] as $p | .extra[] | "\($p) / \(.)"]
  | .templates = [$prefixes[] as $p | .templates[] | {pre: "\($p) / \(.pre)", post}]
  | .instances |= (if . == null then null else map(.names = [$prefixes[] as $p | .names[] | "\($p) / \(.)"]) end);
.files as $files
| (.ci.env.CI_OK_EXEMPT // "[]" | fromjson) as $exempt
| ([$exempt[] | select(. != "pr-title")] + ["ci-ok-merge-group"]) as $out
| .ci_path as $ci_path
| [.ci.jobs | to_entries[] | .key as $cid | .value as $cjob | ($out | index($cid) != null) as $left
   | def_of(null; $ci_path; $cid; $cjob; $left) as $own
   | $own,
     (if ($cjob.uses // "" | tostring | startswith("./")) and $files[$cjob.uses] != null then
        $files[$cjob.uses].jobs | to_entries[] | def_of($cid; $cjob.uses; .key; .value; $left) | under($own.rendered)
      else empty end)]
| map(.names = (.rendered + .extra | unique)) as $defs
| {defs: $defs,
   by_name: (reduce range(0; $defs | length) as $i ({};
     if $defs[$i].left_out then . else reduce $defs[$i].names[] as $n (.; .[$n] += [$i]) end)),
   map: $map, ci_jobs: [$ci.jobs | keys_unsorted[]], exempt: $exempt}
'

# replace_inventory: prints the path of the inventory of the checkout's workflow files, read once
# for each run of the script. Returns 1, having said why, when a file cannot be read.
replace_inventory() {
  local file workflow root uses ci map
  if [ -z "${replace_scratch:-}" ] || [ ! -d "$replace_scratch" ]; then
    echo "::error::ci-ok-replace.sh: a caller that sources it sets replace_scratch to a directory of its own first" >&2
    return 1
  fi
  file=$replace_scratch/inventory.json
  if [ -e "$file" ]; then
    printf '%s\n' "$file"
    return 0
  fi
  workflow=${CI_OK_WORKFLOW:-$replace_dir/../workflows/ci.yaml}
  ci=$replace_scratch/ci.json
  if ! root=$(cd "$(dirname "$workflow")/../.." && pwd) || ! yq -o=json '.' "$workflow" > "$ci"; then
    echo "::error::ci-ok-replace.sh could not read $workflow, so it cannot read any job's names or limit" >&2
    return 1
  fi
  # Each file ci.yaml calls from its own tree, read in one run of yq, one document a line.
  local paths=() path
  while IFS= read -r path; do
    [ -n "$path" ] || continue
    if [ -e "$root/${path#./}" ]; then
      paths+=("${path#./}")
    fi
  done < <(jq -r '[.jobs[].uses // empty | select(startswith("./"))] | unique[]' "$ci")
  uses=$replace_scratch/uses.jsonl
  : > "$uses"
  if [ "${#paths[@]}" -gt 0 ] && ! (cd "$root" && yq -o=json -I=0 '{"file": ("./" + filename), "doc": .}' "${paths[@]}") > "$uses"; then
    echo "::error::ci-ok-replace.sh could not read the workflow files ci.yaml calls, so it cannot read their jobs' names or limits" >&2
    return 1
  fi
  map=$replace_scratch/producers.json
  if [ -e "$root/.github/wait-in-place-producers.yaml" ]; then
    if ! yq -o=json '.' "$root/.github/wait-in-place-producers.yaml" > "$map"; then
      echo "::error::ci-ok-replace.sh could not read $root/.github/wait-in-place-producers.yaml, so it cannot read which producers a job waits for" >&2
      return 1
    fi
  else
    echo null > "$map"
  fi
  if ! jq -c -n --slurpfile ci "$ci" --arg ci_path "$workflow" --slurpfile map "$map" --slurpfile uses "$uses" \
    '{ci: $ci[0], ci_path: $ci_path, map: $map[0], files: ($uses | map({key: .file, value: .doc}) | from_entries)}
     | .ci as $ci | .map as $map | '"$_replace_inventory_jq" > "$file.part"; then
    echo "::error::ci-ok-replace.sh could not read the jobs of the workflow files" >&2
    return 1
  fi
  mv "$file.part" "$file"
  printf '%s\n' "$file"
}

# The lookup of a listed name in the inventory (the input): replace_at($name) is the indices of the
# defs the reader keeps that the name names, by one of their names or as one of their templates
# renders it, with any value, the empty one too, between the template's two parts.
_replace_lookup_jq='
def replace_at($name):
  ((.by_name[$name] // [])
   + [.defs | to_entries[] | select((.value.left_out | not)
        and any((.value.templates // [])[]; . as $t
          | ($name | startswith($t.pre)) and ($name | endswith($t.post))
            and ($name | length) >= ($t.pre | length) + ($t.post | length)))
      | .key])
  | unique;
'

# replace_def <listed name>: prints the one job definition the name leads back to, and nothing
# when it leads to none or to more than one.
replace_def() {
  local inventory
  inventory=$(replace_inventory) || return 1
  jq -c --arg name "$1" "$_replace_lookup_jq"'replace_at($name) as $at | if ($at | length) == 1 then .defs[$at[0]] else empty end' "$inventory"
}

# replace_limit <listed name>: prints the limit in minutes of the job listed under that name, and
# nothing when the name has no limit: it names no job, or jobs with two limits.
replace_limit() {
  local inventory
  inventory=$(replace_inventory) || return 1
  jq -r --arg name "$1" "$_replace_lookup_jq"'replace_at($name) as $at | [.defs[$at[]].limit] | unique
    | if length == 1 and (.[0] | type) == "number" then .[0] else empty end' "$inventory"
}

# replace_class_line <job name> <row> <kind>: the class line of an ended job, which the verdict
# prints on stderr for each one.
replace_class_line() {
  printf 'ci-ok-replace: %s: %s (%s)\n' "$1" "$2" "$3"
}

# _replace_kind <row>: the kind of a row's class.
_replace_kind() {
  case $1 in
    CL1) echo unfinished ;;
    CL2) echo success ;;
    CL3) echo skipped ;;
    CL7 | CL8 | CL9 | CL9b) echo outside ;;
    *) echo failure ;;
  esac
}

# replace_class <job JSON>: prints `<row> <kind>` for one job object of the jobs file
# ($replace_jobs), and returns 1, having warned, when GitHub refused a read it needed at every
# attempt. The class of an ended job is kept for the rest of the run of the script, by its id; a
# job that has not ended (CL1) is classed again at each call.
replace_class() {
  local job=$1 id memo row
  id=$(jq -r '.id' <<<"$job") || return 1
  memo=$replace_scratch/classes/$id
  if [ ! -e "$memo" ]; then
    row=$(_replace_row "$job") || return 1
    if [ "$row" = CL1 ]; then
      printf '%s %s\n' "$row" "$(_replace_kind "$row")"
      return 0
    fi
    mkdir -p "$replace_scratch/classes" || return 1
    printf '%s %s\n' "$row" "$(_replace_kind "$row")" > "$memo" || return 1
  fi
  cat "$memo"
}

# _replace_row <job JSON>: the row of the rule that classes the job.
_replace_row() {
  local job=$1 facts id status conclusion annotations
  facts=$(jq -r '[.id, .status, (.conclusion // "")] | @tsv' <<<"$job") || return 1
  IFS=$'\t' read -r id status conclusion <<<"$facts"
  # CL1, CL2, CL3: what the record says alone.
  if [ "$status" != completed ]; then
    echo CL1
    return 0
  fi
  case $conclusion in
    success)
      echo CL2
      return 0
      ;;
    skipped)
      echo CL3
      return 0
      ;;
  esac
  annotations=$(runner_shutdown_annotations "$id") || return 1
  # CL4: the whole run was cancelled, by a person, by force, or by a newer run of ci.yaml's own
  # concurrency group; a job-level group, which never starts `ci-`, cancels one job (CL7).
  if [ "$(jq -r 'any(.[]; startswith("The run was canceled")
      or (((capture("^Canceling since a higher priority waiting request for \u0027?(?<group>[^\u0027 ]+)\u0027? exists") // {group: ""}).group) | startswith("ci-")))' <<<"$annotations")" = true ]; then
    echo CL4
    return 0
  fi
  case $conclusion in
    cancelled) _replace_cancelled "$job" "$annotations" ;;
    failure) _replace_failure "$job" "$annotations" ;;
    *) echo CL10 ;;
  esac
}

# _replace_cancelled <job JSON> <annotations>: the row of a job concluded `cancelled`.
_replace_cancelled() {
  local job=$1 annotations=$2 name limit answer
  # CL5: its own limit, as GitHub's service says it.
  if [ "$(jq -r 'any(.[]; startswith("The job has exceeded the maximum execution time of"))' <<<"$annotations")" = true ]; then
    echo CL5
    return 0
  fi
  name=$(jq -r '.name' <<<"$job") || return 1
  limit=$(replace_limit "$name") || return 1
  # CL6b: no one limit, so no cancel can be told from the job's own limit.
  if [ -z "$limit" ]; then
    echo CL6b
    return 0
  fi
  # CL6: it ran on a runner, to its limit, measured to the cancel and not to its cleanup.
  answer=$(jq -r --argjson limit "$limit" "$_replace_jq"'replace_ran and (replace_run_seconds // -1) >= $limit * 60' <<<"$job") || return 1
  if [ "$answer" = true ]; then
    echo CL6
    return 0
  fi
  # CL6c, but not for CL9: a wait that wrote a valid marker and was then cancelled in a later step.
  answer=$(_replace_waited "$job" "$annotations") || return 1
  if [ "$answer" = yes ]; then
    echo CL9
    return 0
  fi
  answer=$(_replace_markers "$job") || return 1
  if [ "$answer" = yes ]; then
    echo CL6c
    return 0
  fi
  echo CL7
}

# _replace_failure <job JSON> <annotations>: the row of a job concluded `failure`.
_replace_failure() {
  local job=$1 annotations=$2 form answer
  # CL8: runner-shutdown.sh's one reading of a lost runner.
  form=$(runner_shutdown_form "$job") || return 1
  if [ -n "$form" ]; then
    echo CL8
    return 0
  fi
  answer=$(_replace_waited "$job" "$annotations") || return 1
  if [ "$answer" = yes ]; then
    echo CL9
    return 0
  fi
  answer=$(_replace_lost_legs "$job" "$annotations") || return 1
  if [ "$answer" = yes ]; then
    echo CL9b
    return 0
  fi
  echo CL10
}

# _replace_segments <job id> <log>: prints the path of the log's segments as
# runner_shutdown_log_segments cuts them, one JSON object a line.
_replace_segments() {
  local file=$replace_scratch/$1.segments
  if [ ! -e "$file" ]; then
    runner_shutdown_log_segments "$2" > "$file.part" || return 1
    mv "$file.part" "$file"
  fi
  printf '%s\n' "$file"
}

# _replace_waited <job JSON> <annotations>: prints yes when the job is CL9, a consumer that ended
# on the marker of a producer it waits for, which is lost; no otherwise.
_replace_waited() {
  local job=$1 annotations=$2 facts producer step pjob answer log status=0 segments id
  facts=$(jq -c --argjson notes "$annotations" '
    [(.steps // [])[] | select(.conclusion == "failure")] as $failed
    | [$notes[] | capture("^cancelled from outside, upstream: (?<p>.+)$").p] as $markers
    | ([$notes[] | select(test("^Process completed with exit code [0-9]+\\.$"))] | length) as $exits
    | ([$notes[] | select(. == "The operation was canceled.")] | length) as $cancels
    | {ok: (($failed | length) == 1 and ($markers | length) == 1 and $exits <= 1
        and (if .conclusion == "cancelled" then $cancels <= 1 else $cancels == 0 end)
        and ($notes | length) == 1 + $exits + $cancels),
       producer: ($markers[0] // null), step: ($failed[0] // null)}' <<<"$job") || return 1
  if [ "$(jq -r '.ok' <<<"$facts")" != true ]; then
    echo no
    return 0
  fi
  producer=$(jq -r '.producer' <<<"$facts")
  step=$(jq -c '.step' <<<"$facts")
  # The producer is one job of the same jobs file, of the same run.
  pjob=$(jq -c --arg p "$producer" --argjson run "$(jq '.run_id' <<<"$job")" \
    '[.[] | select(.name == $p)] | if length == 1 and .[0].run_id == $run then .[0] else empty end' "$replace_jobs") || return 1
  # The failed step is a wait for the producer, as its definition in the workflow files says.
  answer=$(replace_waits_for "$(jq -r '.name' <<<"$job")" "$(jq -r '.name' <<<"$step")" "$producer") || return 1
  if [ -z "$pjob" ] || [ "$answer" != true ]; then
    echo no
    return 0
  fi
  # The step that wrote the marker is the failed step: one marker line, the job's one exit-code
  # line after it with no step's start between them, at a time inside the failed step.
  id=$(jq -r '.id' <<<"$job")
  log=$(runner_shutdown_log_file "$id") || status=$?
  case $status in
    0) ;;
    2)
      echo no
      return 0
      ;;
    *) return 1 ;;
  esac
  segments=$(_replace_segments "$id" "$log") || return 1
  answer=$(jq -R -n --arg marker "##[error]cancelled from outside, upstream: $producer" "$_runner_shutdown_jq"'
    [inputs | runner_shutdown_line | select(.text == $marker)] | length == 1' "$log") || return 1
  if [ "$answer" != true ] ||
    [ "$(jq -r -s --arg marker "cancelled from outside, upstream: $producer" \
      'length == 1 and any(.[0].errors[]; .text == $marker)' "$segments")" != true ] ||
    [ "$(runner_shutdown_step_segments "$step" < "$segments" | jq -s 'length')" != 1 ]; then
    echo no
    return 0
  fi
  # The producer is lost: CL7, CL8 or CL9 of the same rule. A wait for a job that waits for it in
  # turn proves nothing.
  if [ -e "$replace_scratch/classes/$id.waiting" ]; then
    echo no
    return 0
  fi
  mkdir -p "$replace_scratch/classes" || return 1
  : > "$replace_scratch/classes/$id.waiting" || return 1
  status=0
  answer=$(replace_class "$pjob") || status=$?
  rm -f "$replace_scratch/classes/$id.waiting"
  [ "$status" -eq 0 ] || return 1
  case ${answer%% *} in
    CL7 | CL8 | CL9) echo yes ;;
    *) echo no ;;
  esac
}

# replace_waits_for <consumer job name> <step name> <producer job name>: prints true when the step
# of that name of the consumer's job definition waits for the producer, else false (CL9, "The
# producers that a job waits for"): its `run:`, `with:` and `env:` text names the producer as a
# whole word, by its job id in the same called file for a producer of the same caller, else by its
# ci.yaml id, which .github/wait-in-place-producers.yaml must then list for the consumer's ci.yaml
# id. Names are as the jobs list gives them. It reads the workflow files alone.
replace_waits_for() {
  local cdef pdef
  cdef=$(replace_def "$1") || return 1
  pdef=$(replace_def "$3") || return 1
  if [ -z "$cdef" ] || [ -z "$pdef" ]; then
    echo false
    return 0
  fi
  jq -r -n --argjson c "$cdef" --argjson p "$pdef" --arg step "$2" --slurpfile inventory "$(replace_inventory)" '
    ($c.caller != null and $c.caller == $p.caller) as $same
    | (if $same then $p.id else ($p.caller // $p.id) end) as $word
    | [$c.steps[] | select(.name == $step)] as $defined
    | ($defined | length) == 1
      and ($defined[0].text | test("(^|[^A-Za-z0-9_-])" + ($word | gsub("(?<c>[.*+?^${}()|\\[\\]\\\\])"; "\\\(.c)")) + "($|[^A-Za-z0-9_-])"))
      and ($same or ((($inventory[0].map // {})[$c.caller // $c.id] // []) | if type == "array" then . else [.] end | index($word) != null))'
}

# replace_producer <job JSON>: prints the producer that the job's one failure annotation
# `cancelled from outside, upstream: <producer>` names, as the jobs list names it, and nothing
# when its annotations hold no one such marker. For a job replace_class classes CL9. Returns 1
# when GitHub refused its annotations at every attempt; through RUNNER_SHUTDOWN_CACHE, a job
# already classed costs no read.
replace_producer() {
  local id annotations
  id=$(jq -r '.id' <<<"$1") || return 1
  annotations=$(runner_shutdown_annotations "$id") || return 1
  jq -r '[.[] | capture("^cancelled from outside, upstream: (?<p>.+)$").p] | if length == 1 then .[0] else empty end' <<<"$annotations"
}

# _replace_markers <job JSON>: prints yes when a failure marker stands before the cancel of a job
# concluded `cancelled` (CL6c), or its log shows no proof that nothing failed; no otherwise.
_replace_markers() {
  local job=$1 answer id log status=0
  answer=$(replace_failed_before_cancel "$job") || return 1
  if [ "$answer" = true ]; then
    echo yes
    return 0
  fi
  # A job that never ran on a runner ran no step that could fail, and has no log.
  if [ "$(jq -r "$_replace_jq"'replace_ran' <<<"$job")" != true ]; then
    echo no
    return 0
  fi
  id=$(jq -r '.id' <<<"$job")
  log=$(runner_shutdown_log_file "$id") || status=$?
  case $status in
    0) ;;
    2)
      echo yes
      return 0
      ;;
    *) return 1 ;;
  esac
  # The first step that concluded `cancelled`, the one the cancel ended, whose cancel line the log
  # must hold in its seconds; null where no step did. The cancel's own line, which ends the reading
  # of markers, is the first cancel line in that step's seconds, or the log's first where $step is
  # null; a cancel line before it is an `##[error]` line like any other. Before it, an `##[error]`
  # line that no lost-runner form writes is a marker, and so is a test runner's or Bazel's line of
  # a failure (runner_shutdown_marker).
  answer=$(jq -R -n --argjson job "$job" "$_runner_shutdown_jq"'
    (first(($job.steps // []) | sort_by(.number)[] | select(.conclusion == "cancelled")) // null) as $step
    | first(foreach ((inputs | runner_shutdown_line), null) as $line (
        {text: false, before: true, marker: false, cancel: false, end: false};
        if $line == null then .end = true
        else
          $line.text as $t
          | .text = (.text or $line.time != null or ($t | test("\\S")))
          | ($t == "##[error]The operation was canceled.") as $cancel
          | ($cancel and $step != null and ($line | runner_shutdown_tied($step))) as $tied
          | (if $tied then .cancel = true else . end)
          | if .before | not then .
            elif $cancel and ($step == null or $tied) then .before = false
            elif ($t | startswith("##[error]")) and ($t | ltrimstr("##[error]") | runner_shutdown_form_line | not) then .marker = true
            elif ($t | runner_shutdown_marker) then .marker = true
            else . end
        end;
        if .marker then true
        elif .end then (.text | not) or ($step != null and (.cancel | not))
        else empty end))' "$log") || return 1
  if [ "$answer" = true ]; then
    echo yes
  else
    echo no
  fi
}

# The forms of the lines a lost leg makes dispatch-browser.yaml's merge job write in a failed step
# (CL9b), each with the leaves it must name lost, read off the caller's leaves in the jobs file:
#   no blob report arrived from: <legs>; ...                     each leg named lost
#   this run's jobs hold no shard or alone leg, so there is nothing to hold the merged report
#   against                                    every shard and alone leg skipped, dashboard or
#                                              binaries lost
#   the <job> job's result is <failure|cancelled>, which is neither success nor skipped
#                                              every leaf of <job> that did not succeed or skip lost
#   the dashboard job's result is <result>, and every job that runs rows serves what that job
#   built: ...                                 dashboard lost
#   no leg uploaded a blob report, so there is nothing to merge; ...
#                                              no shard or alone leg succeeded, and each that was
#                                              not skipped lost
_replace_lost_leg_forms='
def leg: (.leaf | capture("^shard \\((?<n>[0-9]+)\\)$") | "shard-\(.n)")
  // (.leaf | capture("^alone \\((?<p>[^)]*)\\)$") | "alone-\(.p)") // null;
def of($ids): [$leaves[] | select(.def as $d | $ids | index($d) != null)];
def all_lost($these): ($these | map(select(.conclusion != "success" and .conclusion != "skipped"))) as $ended
  | ($ended | length) > 0 and all($ended[]; .lost);
def lost_leg_form:
  if test("^no blob report arrived from: (?<legs>.+?); ") then
    (capture("^no blob report arrived from: (?<legs>.+?); ").legs | split(", ")) as $named
    | all($named[]; . as $name | any($leaves[]; leg == $name and .lost))
  elif . == "this run\u0027s jobs hold no shard or alone leg, so there is nothing to hold the merged report against" then
    all(of(["shard", "alone"])[]; .conclusion == "skipped") and any(of(["dashboard", "binaries"])[]; .lost)
  elif test("^the [A-Za-z0-9_-]+ job\u0027s result is (failure|cancelled), which is neither success nor skipped$") then
    all_lost(of([capture("^the (?<job>[A-Za-z0-9_-]+) job").job]))
  elif test("^the dashboard job\u0027s result is [^,]*, and every job that runs rows serves what that job built: ") then
    all_lost(of(["dashboard"]))
  elif test("^no leg uploaded a blob report, so there is nothing to merge; ") then
    of(["shard", "alone"]) as $legs
    | all($legs[]; .conclusion != "success") and all($legs[]; .conclusion == "skipped" or .lost)
  else false end;
'

# _replace_lost_legs <job JSON> <annotations>: prints yes when the job is CL9b, a job that runs
# after a failed need whose failure follows only from lost legs; no otherwise.
_replace_lost_legs() {
  local job=$1 annotations=$2 def caller inventory leaves leaf answer id log segments status=0 step lines=() failed_steps
  def=$(replace_def "$(jq -r '.name' <<<"$job")") || return 1
  if [ -z "$def" ] || [ "$(jq -r '.after_failed_need and .caller != null' <<<"$def")" != true ]; then
    echo no
    return 0
  fi
  caller=$(jq -r '.caller' <<<"$def")
  inventory=$(replace_inventory) || return 1
  # The caller's leaves in the jobs file that are jobs this one needs, each with its job id in the
  # called file; those that ended neither success nor skipped are classed.
  leaves=$(jq -c --slurpfile inventory "$inventory" --arg caller "$caller" --argjson needs "$(jq -c '.needs' <<<"$def")" "$_replace_lookup_jq"'
    $inventory[0] as $i
    | [.[] | . as $job | ($i | replace_at($job.name)) as $at | select(($at | length) == 1)
       | $i.defs[$at[0]] as $d | select($d.caller == $caller and ($needs | index($d.id) != null))
       | {id, name, status, conclusion, def: $d.id,
          leaf: ($job.name | split(" / ") | .[1:] | join(" / ")), lost: false}]' "$replace_jobs") || return 1
  local index=0 count class
  count=$(jq 'length' <<<"$leaves")
  while [ "$index" -lt "$count" ]; do
    leaf=$(jq -c --argjson at "$index" '.[$at]' <<<"$leaves")
    if [ "$(jq -r '.status == "completed" and .conclusion != "success" and .conclusion != "skipped"' <<<"$leaf")" = true ]; then
      class=$(replace_class "$(jq -c --argjson id "$(jq '.id' <<<"$leaf")" 'first(.[] | select(.id == $id))' "$replace_jobs")") || return 1
      case ${class%% *} in
        CL7 | CL8 | CL9) leaves=$(jq -c --argjson at "$index" '.[$at].lost = true' <<<"$leaves") ;;
      esac
    fi
    index=$((index + 1))
  done
  # Every need that ended neither success nor skipped holds only lost leaves, and one need does.
  if [ "$(jq -r 'map(select(.conclusion != "success" and .conclusion != "skipped"))
      | length > 0 and all(.[]; .lost)' <<<"$leaves")" != true ]; then
    echo no
    return 0
  fi
  failed_steps=$(jq -c '[(.steps // [])[] | select(.conclusion == "failure")] | sort_by(.number)' <<<"$job")
  if [ "$(jq 'length' <<<"$failed_steps")" -eq 0 ]; then
    echo no
    return 0
  fi
  id=$(jq -r '.id' <<<"$job")
  log=$(runner_shutdown_log_file "$id") || status=$?
  case $status in
    0) ;;
    2)
      echo no
      return 0
      ;;
    *) return 1 ;;
  esac
  segments=$(_replace_segments "$id" "$log") || return 1
  # Each exit-code line closes one failed step, in the order of the log and of the steps: the log
  # closes as many as failed, each at a time inside its step, and the error lines of each but the
  # exit-code line are one or more lines of the forms above, each naming lost leaves.
  count=$(jq 'length' <<<"$failed_steps")
  if [ "$(wc -l < "$segments")" -ne "$count" ]; then
    echo no
    return 0
  fi
  index=0
  while [ "$index" -lt "$count" ]; do
    step=$(jq -c --argjson at "$index" '.[$at]' <<<"$failed_steps")
    answer=$(sed -n "$((index + 1))p" "$segments" | runner_shutdown_step_segments "$step" |
      jq -s -c --argjson leaves "$leaves" "$_replace_lost_leg_forms"'
      [.[].errors[].text | select(test("^Process completed with exit code [0-9]+\\.$") | not)] as $lines
      | if length == 1 and ($lines | length) > 0 and all($lines[]; lost_leg_form) then $lines else null end') || return 1
    if [ "$answer" = null ]; then
      echo no
      return 0
    fi
    lines+=("$answer")
    index=$((index + 1))
  done
  # Its failure annotations are those lines, exit-code lines, and the report action's own line.
  answer=$(jq -r -n --argjson notes "$annotations" --arg caller "$caller" --argjson lines "$(printf '%s\n' "${lines[@]}" | jq -s -c 'add')" '
    all($notes[]; test("^Process completed with exit code [0-9]+\\.$")
      or startswith($caller + " ended failure, but changes selected it")
      or (. as $note | $lines | index($note) != null))') || return 1
  if [ "$answer" = true ]; then
    echo yes
  else
    echo no
  fi
}

# replace_classify <jobs file> <job name>: the classify mode.
replace_classify() {
  local name=$2 job class row kind
  replace_jobs=$1
  if ! job=$(jq -c --arg name "$name" 'if type != "array" then error("not an array") else . end
      | [.[] | select(.name == $name)] | if length == 1 then .[0] else empty end' "$replace_jobs" 2> /dev/null); then
    echo "::error::ci-ok-replace.sh classify: $replace_jobs holds no JSON array of a run's jobs" >&2
    return 1
  fi
  if [ -z "$job" ]; then
    echo "::error::ci-ok-replace.sh classify: the jobs file lists no one job named $name" >&2
    return 1
  fi
  class=$(replace_class "$job") || return 1
  row=${class%% *}
  kind=${class#* }
  if [ "$row" = CL1 ]; then
    echo "::error::ci-ok-replace.sh classify: $name has not ended, so it has no class yet" >&2
    return 1
  fi
  replace_class_line "$name" "$row" "$kind" >&2
  case $kind in
    success | outside) printf '%s\t%s\n' "$name" "$kind" ;;
    *) printf '%s\t%s\n' "$name" failure ;;
  esac
}

# shellcheck source=.github/scripts/ci-ok-replace-work.sh
source "$replace_dir/ci-ok-replace-work.sh"

_replace_usage() {
  echo "ci-ok-replace.sh: usage: ci-ok-replace.sh classify <jobs file> <producer job name> | verdict <jobs file> | wait" >&2
  exit 2
}

# The modes, one on the first argument; the verdict and the wait join classify here.
_replace_main() {
  replace_scratch=$(mktemp -d)
  trap 'rm -rf "$replace_scratch"' EXIT
  export RUNNER_SHUTDOWN_CACHE=${RUNNER_SHUTDOWN_CACHE:-$replace_scratch/cache}
  case ${1:-} in
    classify)
      [ "$#" -eq 3 ] || _replace_usage
      replace_classify "$2" "$3"
      ;;
    verdict)
      [ "$#" -eq 2 ] || _replace_usage
      replace_verdict "$2"
      ;;
    wait)
      [ "$#" -eq 1 ] || _replace_usage
      replace_wait
      ;;
    *) _replace_usage ;;
  esac
}

if [ "${BASH_SOURCE[0]}" = "$0" ]; then
  _replace_main "$@"
fi
