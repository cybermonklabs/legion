#!/usr/bin/env bash
# The Bazel-evidence branch of .github/actions/go-test-events-check: whether a job's directory of
# go test events holds complete evidence of every Bazel test invocation .github/actions/bazel-test
# listed in it, before .github/actions/go-test-events-upload publishes the directory.
#
#   .github/scripts/go-test-events-check.sh <events directory>
#
# The directory is the job's $RUNNER_TEMP/go-test-events, and the action runs this script when it
# holds bazel/invocations.jsonl. bazel-test writes, for each test invocation and before Bazel
# starts, one line of that ledger with the invocation's identity, and its selected labels as
# bazel/<name>/targets.txt; after Bazel, the BEP file as bazel/<name>/bep.json, one events file
# beside the ledger for each Go result Bazel executed, and bazel/<name>/executed.jsonl, which maps
# each such result's whole BEP id to its events file (docs/testing/which-tests-a-ci-job-ran.md).
#
# It holds, and refuses with the code where one fails, for the ledger and each invocation it lists:
#   ledger-unreadable    bazel/invocations.jsonl is a file of JSON lines of objects; where it is
#                        not, the check reads nothing else;
#   ledger-empty         the ledger lists an invocation;
#   identity             the line holds the name <job>-<unit>-<leg>, the command test, the workflow
#                        file, a 64-digit runtime identity, the run and its attempt as numbers, and
#                        the flags and startup flags as lists of words;
#   identity-run         where GITHUB_RUN_ID or GITHUB_RUN_ATTEMPT is set, the line's run and
#                        attempt are this run's;
#   identity-bep         the BEP's command, explicit startup options, explicit command options
#                        (--config=ci, then the unit's flags) and client environment
#                        (GITHUB_RUN_ID, GITHUB_RUN_ATTEMPT, LEGION_TEST_RUNTIME_ID) are the line's;
#   invocation-*         each name is listed once (-duplicate), and every directory under bazel/
#                        is listed (-unlisted);
#   selection            targets.txt holds a label, and the BEP's target patterns are its labels;
#   bep-missing, bep-unreadable, bep-incomplete, bep-duplicate, bep-aborted
#                        bep.json is there and is JSON lines of build events, has its last message
#                        and its buildFinished event, posts every event it announces, posts no
#                        event id twice, and aborts no target or test of the invocation;
#   target-unconfigured  every selected label is a configured target of the BEP;
#   result-missing       every configured go_test target has, in each configuration, one test
#                        summary and as many test results as it counts;
#   log-missing          each executed Go result names its test.log;
#   duration-invalid     each executed Go result's duration is testAttemptDurationMillis, a whole
#                        number of milliseconds (a string of digits or a JSON integer), or, where
#                        that is absent, proto3's testAttemptDuration, <seconds>[.<up to 9 digits>]s,
#                        both from 0 to 315576000000 s, the largest google.protobuf.Duration; no
#                        other value, no fallback from a bad millis value, and no default of 0;
#   mapping-*            every executed Go result has one {id, events} record (-missing) whose id
#                        is its whole BEP id and whose events file is the name bazel-test gives it,
#                        bazel-<unit>-<leg>-<package with / as ->-<name>-<run>-<shard>-<attempt>.jsonl
#                        (-name); no two records share an id (-duplicate); no two results share a
#                        name, in one invocation or across two (-collision); no reused result has
#                        one (-reused); every line is a record of an id and the name of a .jsonl
#                        file beside the ledger (-malformed) for a Go result of the BEP (-unknown);
#   events-*             each mapped events file is there (-missing), is JSON lines (-unreadable)
#                        of one package (-packages), keeps no conversion-time Time (-timed), and
#                        has one package terminal, a pass or a fail (-no-terminal), whose Elapsed
#                        is the result's BEP duration (-elapsed) and which is a pass exactly where
#                        the BEP's status is PASSED (-status);
#   events-orphan        every bazel-*.jsonl beside the ledger is a mapped events file.
# A failed result is evidence as a passed one is: neither the BEP nor its tests need to pass, and
# an absent finished.exitCode.code reads as 0, as proto3 leaves out a zero. A complete invocation
# whose Go results were all reused, or that selected no go_test target, needs no events file: its
# ledger and BEP are the provenance, and it claims no execution.
#
# It prints each refusal as `::error::go-test-events-check: <invocation>: <code>: <reason>`, then
# for each Go result one tab-separated line
#   result <invocation> <label> <run> <shard> <attempt> <configuration, 12 digits> <execution>
#          <BEP status> <package terminal|-> <seconds|-> <events file|-> <complete|reused|refused>
# where execution is executed, reused-local or reused-remote and seconds is the BEP duration bound
# to the result's package terminal, given for a complete result alone, and for each invocation
#   invocation <name> <complete|refused> <Go results executed> <Go results reused> <other results>
#              <exit code>
# It reads every invocation whole, so a complete one never hides a refused one, and exits 1 when
# anything was refused, 0 otherwise.
set -euo pipefail

dir=${1:?usage: .github/scripts/go-test-events-check.sh <events directory>}
ledger="$dir/bazel/invocations.jsonl"
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT

refused=0
# refuse <invocation or -> <code> <reason>
refuse() {
  printf '::error::go-test-events-check: %s: %s: %s\n' "$1" "$2" "$3"
  refused=$((refused + 1))
}

# jsonl_objects <file>: whether every line of the file is a JSON object.
jsonl_objects() { jq -e -s 'all(type == "object")' "$1" > /dev/null 2>&1; }

# The identity line's own faults, one reason a line; GITHUB_RUN_ID and GITHUB_RUN_ATTEMPT as
# $run and $attempt, empty where unset.
# shellcheck disable=SC2016 # a jq program, which expands nothing of the shell's
identity_program='
def word: type == "string" and length > 0;
(["name", "job", "unit", "leg", "legs", "command", "workflow", "runtime_id", "run_id", "run_attempt"][]
 | select(($line[.] | word) | not) | "identity\tthe line holds no \(.)"),
(["flags", "startup_flags"][]
 | select(($line[.] | type) != "array" or ($line[.] | all(type == "string") | not))
 | "identity\tthe line holds no \(.) as a list of words"),
(if ([$line.job, $line.unit, $line.leg] | all(word)) and $line.name != "\($line.job)-\($line.unit)-\($line.leg)"
 then "identity\tits name is not <job>-<unit>-<leg> of the line (\($line.job)-\($line.unit)-\($line.leg))" else empty end),
(if ($line.command | word) and $line.command != "test" then "identity\tits command is \($line.command | tojson), and bazel-test lists a test invocation alone" else empty end),
(if ($line.runtime_id | word) and ($line.runtime_id | test("^[0-9a-f]{64}$") | not)
 then "identity\tits runtime identity \($line.runtime_id | tojson) is no SHA-256" else empty end),
(["run_id", "run_attempt"][] | select(($line[.] | word) and ($line[.] | test("^[0-9]+$") | not))
 | "identity\tits \(.) \($line[.] | tojson) is no number"),
(if $run != "" and $line.run_id != $run then "identity-run\tit was written in run \($line.run_id | tojson), and this is run \($run)" else empty end),
(if $attempt != "" and $line.run_attempt != $attempt
 then "identity-run\tit was written in attempt \($line.run_attempt | tojson), and this is attempt \($attempt)" else empty end)
'

# The reading of one invocation's BEP, selection and executed.jsonl, as tab-separated lines:
#   refuse <code> <reason>
#   result <label> <run> <shard> <attempt> <configuration> <execution> <status> <events> <seconds> <check|reused|refused>
#   name <events file>     the events file name of each executed Go result
#   mapped <events file>   the events file of each mapping
#   summary <executed> <reused> <other> <exit code>
# shellcheck disable=SC2016 # a jq program
reading_program='
def norm: if startswith("@@//") then .[2:] elif startswith("@//") then .[1:] else . end;
def config: .configuration.id // "";
def short: (config | .[0:12]) | if . == "" then "-" else . end;
def canon: walk(if type == "object" then to_entries | sort_by(.key) | from_entries else . end) | tojson;
def what: "\(.label | norm) run \(.run // 1) shard \(.shard // 0) attempt \(.attempt // 1)";
def execution:
  if .testResult.cachedLocally == true then "reused-local"
  elif .testResult.executionInfo.cachedRemotely == true then "reused-remote"
  else "executed" end;
# The events file name bazel-test gives a result id; null where the line holds no unit or leg.
def events_name:
  (.label | sub("^.*?//"; "")) as $target
  | if ($line.unit | type) == "string" and ($line.leg | type) == "string" then
      "bazel-\($line.unit)-\($line.leg)-\($target | split(":")[0] | gsub("/"; "-"))-\($target | sub("^[^:]*:"; ""))-\(.run // 1)-\(.shard // 0)-\(.attempt // 1).jsonl"
    else null end;
# The seconds of a testResult, or why it has none.
def reading:
  315576000000 as $max
  | if .testAttemptDurationMillis != null then
      .testAttemptDurationMillis as $m
      | if ($m | type) == "string" and ($m | test("^[0-9]{1,15}$")) and ($m | tonumber) <= $max * 1000 then
          {seconds: ($m | tonumber / 1000)}
        elif ($m | type) == "number" and $m >= 0 and $m == ($m | floor) and $m <= $max * 1000 then
          {seconds: ($m / 1000)}
        else {why: "testAttemptDurationMillis \($m | tojson) is no whole number of milliseconds from 0 to \($max * 1000)"} end
    elif .testAttemptDuration != null then
      .testAttemptDuration as $d
      | if ($d | type) == "string" and ($d | test("^[0-9]{1,12}([.][0-9]{1,9})?s$")) and ($d | rtrimstr("s") | tonumber) <= $max then
          {seconds: ($d | rtrimstr("s") | tonumber)}
        else {why: "testAttemptDuration \($d | tojson) is no duration <seconds>[.<up to 9 digits>]s from 0 to \($max)s"} end
    else {why: "it has neither testAttemptDurationMillis nor testAttemptDuration"} end;
def refuse($code; $reason): ["refuse", $code, $reason];
def client($k):
  first($bep[] | select(.id.unstructuredCommandLine) | .unstructuredCommandLine.args[]?
        | select(startswith("--client_env=\($k)=")) | ltrimstr("--client_env=\($k)=")) // null;

($targets | split("\n") | map(select(length > 0))) as $selected
| ($bep | map(.id | canon)) as $ids
| ($ids | map({key: ., value: true}) | from_entries) as $posted
| ([$bep[] | select(.id.targetConfigured) | {key: (.id.targetConfigured.label | norm), value: .}] | from_entries) as $configured
| [$configured | to_entries[] | select(.value.configured.targetKind == "go_test rule") | .key] as $go
| [$bep[] | select(.id.testResult and .testResult)] as $results
| [$bep[] | select(.id.testSummary and .testSummary)] as $summaries
| [$results[] | select(.id.testResult.label | norm | IN($go[]))] as $goresults
| [$goresults[] | select(execution == "executed")] as $executed
| [$mapped[] | select(type == "object" and (.id | type) == "object" and (.events | type) == "string" and (.events | test("^[^/]+[.]jsonl$")))] as $records
| (first($bep[] | select(.id.buildFinished) | .finished) // null) as $finished
| (first($bep[] | select(.id.optionsParsed) | .optionsParsed) // null) as $options
| (first($bep[] | select(.id.started) | .started) // null) as $started
| (
    # The BEP is the one of this invocation.
    (if $started != null and $started.command != $line.command then
       refuse("identity-bep"; "the BEP ran the command \($started.command | tojson), and the line \($line.command | tojson)") else empty end),
    (if $options != null and ($options.explicitStartupOptions // []) != $line.startup_flags then
       refuse("identity-bep"; "the BEP ran with the startup options \($options.explicitStartupOptions // [] | tojson), and the line holds \($line.startup_flags | tojson)") else empty end),
    (if $options != null and ($line.flags | type) == "array"
        and ($options.explicitCmdLine // [])[0:($line.flags | length) + 1] != ["--config=ci"] + $line.flags then
       refuse("identity-bep"; "the BEP ran with the options \(($options.explicitCmdLine // [])[0:($line.flags | length) + 1] | tojson), and bazel-test runs --config=ci, then the flags of the line \($line.flags | tojson)") else empty end),
    (if any($bep[]; .id.unstructuredCommandLine) then
       ([["GITHUB_RUN_ID", "run_id"], ["GITHUB_RUN_ATTEMPT", "run_attempt"], ["LEGION_TEST_RUNTIME_ID", "runtime_id"]][]
        | select(client(.[0]) != $line[.[1]])
        | refuse("identity-bep"; "the BEP ran with \(.[0])=\(client(.[0]) | tojson), and the line holds \($line[.[1]] | tojson)"))
     else empty end),
    # The BEP is whole.
    (if any($bep[]; .lastMessage == true) then empty
     else refuse("bep-incomplete"; "the BEP has no last message: Bazel stopped before it wrote all of it (a cancelled, killed or timed-out invocation)") end),
    (if $finished != null then empty else refuse("bep-incomplete"; "the BEP has no buildFinished event") end),
    ([$bep[] | .children[]? | canon | select($posted[.] | not)] | unique
     | if length > 0 then refuse("bep-incomplete"; "the BEP announces \(length) event(s) it never posted, such as \(.[0])") else empty end),
    ($ids | group_by(.) | map(select(length > 1))
     | if length > 0 then refuse("bep-duplicate"; "the BEP posts \(length) event id(s) more than once, such as \(.[0][0])") else empty end),
    ($bep[] | select(.aborted and (.id.targetConfigured or .id.targetCompleted or .id.testResult or .id.testSummary))
     | refuse("bep-aborted"; "the BEP aborted \(.id | keys[0]) of \(.id[].label | norm): \(.aborted.reason // "") \(.aborted.description // "")")),
    # Every selected target is accounted for.
    (if ($selected | length) == 0 then refuse("selection"; "targets.txt holds no label") else empty end),
    ([$bep[] | select(.id.pattern) | .id.pattern.pattern[]?] | sort
     | if . != ($selected | sort) then
         refuse("selection"; "the BEP target patterns are \(length) labels other than the \($selected | length) of targets.txt")
       else empty end),
    ($selected[] | select($configured[.].configured == null)
     | refuse("target-unconfigured"; "selected target \(.) has no configured target in the BEP")),
    # Every configured Go target has all its results.
    ($go[] as $label
     | [$goresults[] | select(.id.testResult.label | norm == $label)] as $mine
     | [$summaries[] | select(.id.testSummary.label | norm == $label)] as $sums
     | ([$mine[] | .id.testResult | config] + [$sums[] | .id.testSummary | config] | unique) as $configs
     | if ($configs | length) == 0 then refuse("result-missing"; "Go test target \($label) has no test result or summary in the BEP")
       else
         $configs[] as $cfg
         | [$mine[] | select(.id.testResult | config == $cfg)] as $runs
         | [$sums[] | select(.id.testSummary | config == $cfg)] as $sum
         | if ($sum | length) != 1 then
             refuse("result-missing"; "Go test target \($label) (configuration \($cfg[0:12])) has \($sum | length) test summaries, and needs one")
           elif ($sum[0].testSummary.totalRunCount // 0) != ($runs | length) then
             refuse("result-missing"; "Go test target \($label) (configuration \($cfg[0:12])) has \($runs | length) test result(s) of the \($sum[0].testSummary.totalRunCount // 0) its summary counts")
           else empty end
       end),
    # Every mapping is one record for one executed Go result.
    ($mapped | to_entries[] | select(.value as $v | $records | index([$v]) | not)
     | refuse("mapping-malformed"; "executed.jsonl line \(.key + 1) is no {id, events} record")),
    ($records | group_by(.id | canon) | map(select(length > 1))[]
     | refuse("mapping-duplicate"; "executed.jsonl maps \(.[0].id | what) \(length) times")),
    ($records | group_by(.events) | map(select(length > 1))[]
     | refuse("mapping-collision"; "events file \(.[0].events) is mapped to \(length) results (\(map(.id | "\(what) configuration \(short)") | join("; "))), so one wrote over another")),
    ([$goresults[] | .id.testResult | canon] as $known
     | $records[] | select((.id | canon) as $k | $known | index([$k]) | not)
     | refuse("mapping-unknown"; "executed.jsonl maps \(.id | what) configuration \(.id | short), which is no Go result of the BEP")),
    ([$executed[] | select(.id.testResult | events_name != null)] | group_by(.id.testResult | events_name) | map(select(length > 1))[]
     | refuse("mapping-collision"; "results \(map(.id.testResult | "\(what) configuration \(short)") | join(" and ")) both take the events file \(.[0].id.testResult | events_name), whose name holds no configuration and spells / as -")),
    ($records[] | ["mapped", .events]),
    ($executed[] | .id.testResult | events_name | values | ["name", .]),
    # Each Go result: reused provenance, or executed with its duration and its one mapping.
    (([$executed[] | .id.testResult | events_name | values] | group_by(.) | map(select(length > 1) | .[0])) as $taken
     | $goresults[] as $r
     | ($r.id.testResult) as $id
     | ($r | execution) as $execution
     | ($id | canon) as $key
     | [$records[] | select((.id | canon) == $key)] as $maps
     | ($id | events_name) as $name
     | ["result", ($id.label | norm), ($id.run // 1), ($id.shard // 0), ($id.attempt // 1), ($id | short),
        $execution, ($r.testResult.status // "NO_STATUS")] as $fields
     | if $execution != "executed" then
         if ($maps | length) > 0 then
           refuse("mapping-reused"; "\($execution) result \($id | what) has an events mapping, and a reused result ran in no step of this job"),
           ($fields + ["-", "-", "refused"])
         else $fields + ["-", "-", "reused"] end
       else
         ($r.testResult | reading) as $reading
         | [(if any($r.testResult.testActionOutput[]?; .name == "test.log") then empty
             else refuse("log-missing"; "executed result \($id | what) names no test.log") end),
            (if $reading.why then refuse("duration-invalid"; "executed result \($id | what): \($reading.why)") else empty end),
            (if ($maps | length) == 0 then
               refuse("mapping-missing"; "executed result \($id | what) has no events mapping (a missing test.log, Go module or conversion, or a refused one, leaves it none)")
             elif $name != null and ($maps | length) == 1 and $maps[0].events != $name then
               refuse("mapping-name"; "executed result \($id | what) is mapped to \($maps[0].events), and its events file is \($name)")
             else empty end)] as $faults
         | $faults[],
           if ($faults | length) > 0 or ($maps | length) != 1 or ($taken | index($name)) != null then $fields + [$name // $maps[0].events // "-", "-", "refused"]
           else $fields + [$name // $maps[0].events, $reading.seconds, "check"] end
       end),
    ["summary", ($executed | length), ([$goresults[] | select(execution != "executed")] | length),
     (($results | length) - ($goresults | length)), (if $finished == null then "-" else ($finished.exitCode.code // 0) end)]
  )
| @tsv'

# The reading of one mapped events file, given its result's BEP seconds and status: one
# tab-separated `<code> <reason>` line for each fault, then `terminal <pass|fail|->`.
# shellcheck disable=SC2016 # a jq program
events_program='
[.[] | select((.Test // "") == "" and (.Action == "pass" or .Action == "fail" or .Action == "skip"))] as $terminals
| ([.[] | .Package | strings] | unique) as $packages
| (
    (if any(.[]; has("Time")) then ["events-timed", "it keeps conversion-time Time stamps, which bazel-test removes"] else empty end),
    (if ($packages | length) != 1 then ["events-packages", "it names \($packages | length) packages, and one result runs one"] else empty end),
    (if ($terminals | length) == 0 then ["events-no-terminal", "it has no package pass or fail: it ends before the package terminal"]
     elif ($terminals | length) > 1 then ["events-no-terminal", "it has \($terminals | length) package terminals"]
     elif $terminals[0].Action == "skip" then ["events-no-terminal", "its package terminal is a skip, neither a pass nor a fail"]
     else
       (if $terminals[0].Elapsed != $seconds then
          ["events-elapsed", "its package terminal Elapsed is \($terminals[0].Elapsed | tojson), and the result BEP duration is \($seconds) s"]
        else empty end),
       (if ($terminals[0].Action == "pass") != ($status == "PASSED") then
          ["events-status", "its package terminal is a \($terminals[0].Action), and the BEP status is \($status)"]
        else empty end)
     end),
    ["terminal", (if ($terminals | length) == 1 then $terminals[0].Action else "-" end)]
  )
| @tsv'

declare -A listed=() named_by=() mapped=()

# check_invocation <name> <ledger line>
check_invocation() {
  local name=$1 line=$2 leg="$dir/bazel/$1" before=$refused
  local executed=0 reused=0 other=0 exit_code=- kind a b c d e f g h i j reason
  while IFS=$'\t' read -r kind reason; do
    refuse "$name" "$kind" "$reason"
  done < <(jq -rn --argjson line "$line" --arg run "${GITHUB_RUN_ID:-}" --arg attempt "${GITHUB_RUN_ATTEMPT:-}" "$identity_program")

  if [ ! -f "$leg/targets.txt" ]; then
    refuse "$name" selection "bazel/$name holds no targets.txt, the selection bazel-test keeps before Bazel starts"
  elif [ ! -f "$leg/bep.json" ]; then
    refuse "$name" bep-missing "bazel/$name holds no bep.json: Bazel wrote no build event file, so no result of its $(grep -c . "$leg/targets.txt" || true) selected target(s) is known"
  elif ! jq -e -s 'all(type == "object" and (.id | type) == "object")' "$leg/bep.json" > /dev/null 2>&1; then
    refuse "$name" bep-unreadable "bazel/$name/bep.json is not JSON lines of build events: a write cut short leaves a partial line"
  elif [ ! -f "$leg/executed.jsonl" ] || ! jq -e -s . "$leg/executed.jsonl" > /dev/null 2>&1; then
    refuse "$name" mapping-malformed "bazel/$name/executed.jsonl is missing or is not JSON lines"
  elif ! jq -rn --slurpfile bep "$leg/bep.json" --slurpfile mapped "$leg/executed.jsonl" \
      --rawfile targets "$leg/targets.txt" --argjson line "$line" "$reading_program" > "$scratch/reading.tsv" 2> "$scratch/reading.err"; then
    refuse "$name" bep-unreadable "its BEP could not be read: $(tr '\n' ' ' < "$scratch/reading.err" | cut -c1-300)"
  else
    while IFS=$'\t' read -r kind a b c d e f g h i j; do
      case $kind in
        refuse) refuse "$name" "$a" "$b" ;;
        mapped) mapped[$a]=1 ;;
        name)
          if [ -n "${named_by[$a]+x}" ] && [ "${named_by[$a]}" != "$name" ]; then
            refuse "$name" mapping-collision "its events file $a is the name of a result of invocation ${named_by[$a]} too"
          fi
          named_by[$a]=$name
          ;;
        summary) executed=$a reused=$b other=$c exit_code=$d ;;
        result)
          # The columns of reading_program's result line.
          local label=$a run=$b shard=$c attempt=$d config=$e execution=$f status=$g events=$h seconds=$i verdict=$j
          local terminal=- fault text result="$label run $run shard $shard attempt $attempt"
          if [ "$verdict" = check ]; then
            verdict=complete
            if [ ! -f "$dir/$events" ]; then
              refuse "$name" events-missing "executed result $result is mapped to $events, which is not beside the ledger"
              verdict=refused
            elif ! jsonl_objects "$dir/$events"; then
              refuse "$name" events-unreadable "$events of executed result $result is not JSON lines of events: a write cut short leaves a partial line"
              verdict=refused
            else
              while IFS=$'\t' read -r fault text; do
                if [ "$fault" = terminal ]; then
                  terminal=$text
                else
                  refuse "$name" "$fault" "$events of executed result $result: $text"
                  verdict=refused
                fi
              done < <(jq -rs --argjson seconds "$seconds" --arg status "$status" "$events_program" "$dir/$events")
            fi
          fi
          [ "$verdict" = complete ] || seconds=-
          printf 'result\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' \
            "$name" "$label" "$run" "$shard" "$attempt" "$config" "$execution" "$status" "$terminal" "$seconds" "$events" "$verdict"
          ;;
      esac
    done < "$scratch/reading.tsv"
  fi
  local state=complete
  [ "$refused" -eq "$before" ] || state=refused
  printf 'invocation\t%s\t%s\t%s\t%s\t%s\t%s\n' "$name" "$state" "$executed" "$reused" "$other" "$exit_code"
}

if [ ! -f "$ledger" ] || ! jsonl_objects "$ledger"; then
  refuse - ledger-unreadable "bazel/invocations.jsonl is not JSON lines of objects"
  exit 1
fi
mapfile -t lines < <(jq -c . "$ledger")
[ "${#lines[@]}" -gt 0 ] || refuse - ledger-empty "bazel/invocations.jsonl lists no invocation"
for line in "${lines[@]}"; do
  name=$(jq -r '.name | strings' <<< "$line")
  if ! [[ $name =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]]; then
    refuse - identity "bazel/invocations.jsonl holds a line with no plain name: $line"
    continue
  fi
  if [ -n "${listed[$name]+x}" ]; then
    refuse "$name" invocation-duplicate "bazel/invocations.jsonl lists it again: a second run of the leg would write over the first one's evidence"
    continue
  fi
  listed[$name]=1
  if [ ! -d "$dir/bazel/$name" ]; then
    refuse "$name" selection "the ledger lists it, and bazel/$name is no directory"
    printf 'invocation\t%s\trefused\t0\t0\t0\t-\n' "$name"
    continue
  fi
  check_invocation "$name" "$line"
done
shopt -s nullglob
for path in "$dir"/bazel/*/; do
  name=$(basename "$path")
  [ -n "${listed[$name]+x}" ] || refuse "$name" invocation-unlisted "bazel/$name is listed in no line of bazel/invocations.jsonl"
done
for path in "$dir"/bazel-*.jsonl; do
  name=$(basename "$path")
  [ -n "${mapped[$name]+x}" ] || refuse - events-orphan "$name is mapped to no result by any executed.jsonl, so no result's identity binds it"
done
shopt -u nullglob

if [ "$refused" -gt 0 ]; then
  echo "::error::go-test-events-check: $refused refusal(s): this job's Bazel evidence is incomplete, so its events cannot stand for what its invocations ran"
  exit 1
fi
echo "go-test-events-check: the evidence of each of the ${#lines[@]} invocation(s) is complete"
