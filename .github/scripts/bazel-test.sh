#!/usr/bin/env bash
# The shell of .github/actions/bazel-test: it reads the targets of one leg of a unit, runs them
# with Bazel or queues that run in the job's harness pool, and keeps the leg's evidence beside its
# Build Event Protocol file. The action's description says what a leg is and how its targets are
# chosen; the code is here, in one file, so that a leg collected after the pool's wait keeps its
# evidence with the same code as a leg that ran in its own step.
#
# MODE is the action's `mode` input; unset or empty, it is run.
#   run      Selects the leg's targets and runs `bazel <startup flags> <command> --config=ci
#            <flags>` on them, waiting for it.
#   start    Selects the same targets, with the same failures, the same printed list and the same
#            evidence written before Bazel starts, then queues the same command with
#            .github/scripts/harness-pool.sh under the entry name `bazel <job>/<unit> leg <leg>`,
#            with no bound of its own, and returns. The command inherits this process's
#            environment and working directory, as the pool's header says. A leg with no target
#            queues nothing. Either way it writes `<leg's directory>.queued` beside the leg's
#            directory, holding the entry's name or nothing, the record collect reads, so that a
#            start that failed before it chose is never collected as one that chose nothing.
#   collect  Downloads, selects and runs nothing. It keeps the evidence of whatever that entry's
#            Bazel left in the leg's directory, a partial BEP file included, and then judges the
#            entry, found by its name in the pool's directory (HARNESS_POOL_DIR, default
#            $RUNNER_TEMP/harness-pool): exit status 0 passes; another status, no status (the
#            entry still runs, still waits for a slot, or lost its recorder) or no entry fails.
#            A leg whose start queued nothing passes. Collection never runs Bazel or queues again,
#            so the evidence it keeps is that of the one execution start queued.
# An unknown mode, and list-only with a mode other than run, are refused: either would otherwise
# run nothing and pass.
#
# The argument says which part of the mode to do:
#   (none)    All of it: run keeps the evidence after Bazel, whatever Bazel's status.
#   execute   Selection and Bazel (run), or selection and the queueing (start): the action's run step.
#   evidence  The evidence alone (run), or the evidence and the judgement (collect): the action's
#             step under always(), so a run that failed or was cancelled keeps what it left.
#             With start or list-only, it does nothing: start's evidence is kept by collect.
#
# The evidence: provenance.json identifying the leg's head, run and attempt; and, for each test
# result of the BEP file, the result's testlogs directory (test.xml, test.log and the test's own
# outputs), test-results.jsonl, which says whether Bazel executed the result or reused one, and
# for each executed Go result its test2json events under $RUNNER_TEMP/go-test-events, named in
# the leg's executed.jsonl there. Provenance is kept even when no BEP file was written.
# Keeping it twice gives the same files: each pass replaces what the one before it wrote.
#
# Env: JOB, UNIT, LEG, MODE, COMMAND, LIST_ONLY, and for execution WORKFLOW_FILE, CHANGES, FLAGS,
# STARTUP_FLAGS, GO_CPU_EXEC and DOWNLOAD (the download step's outcome), as the action passes its
# inputs; HEAD, the pull-request head or otherwise github.sha, for evidence; RUNNER_TEMP,
# GITHUB_WORKSPACE, GITHUB_OUTPUT, GITHUB_RUN_ID and GITHUB_RUN_ATTEMPT as the runner sets them.
# It runs from the root of the checkout, which holds the two pin files the runtime identity hashes.
# Its harnesses are bazel-test.test.sh beside it, over real Bazel and the real pool, and
# bazel/bazel-select.test.sh, over the action's run step.
set -euo pipefail
# No OIDC request variable in this script's Bazel commands, its queries and a started unit's
# pooled command among them: Bazel writes its client's whole environment into the build events
# the job uploads.
unset ACTIONS_ID_TOKEN_REQUEST_TOKEN ACTIONS_ID_TOKEN_REQUEST_URL

mode=${MODE:-run}
case "$mode" in
  run | start | collect) ;;
  *)
    echo "::error::bazel-test: mode is '$mode', and a leg is run, started or collected (run, start or collect)" >&2
    exit 1
    ;;
esac
if [ "${LIST_ONLY:-false}" = true ] && [ "$mode" != run ]; then
  echo "::error::bazel-test: list-only reads a leg's targets for a later run step, so it takes mode run, not $mode" >&2
  exit 1
fi
part=${1:-}
case "$part" in
  "" | execute | evidence) ;;
  *)
    echo "usage: bazel-test.sh [execute | evidence]" >&2
    exit 2
    ;;
esac

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
select="$script_dir/../../bazel/bazel-select.sh"
out="$RUNNER_TEMP/bazel-test/$JOB-$UNIT-$LEG"
queued="$out.queued"
entry_name="bazel $JOB/$UNIT leg $LEG"

# On a pull request GITHUB_SHA is the merge commit. The action passes the actual head as HEAD;
# artifact names carry no attempt and the upload overwrites, so consumers need this identity
# even when the run failed or was cancelled before Bazel wrote a BEP file.
keep_provenance() {
  mkdir -p "$out"
  jq -nc --arg job "$JOB" --arg unit "$UNIT" --arg leg "$LEG" --arg head "$HEAD" \
    --arg run_id "$GITHUB_RUN_ID" --arg run_attempt "$GITHUB_RUN_ATTEMPT" \
    '{schema: 1, kind: "bazel-leg", job: $job, unit: $unit, leg: $leg, head: $head,
      run_id: $run_id, run_attempt: $run_attempt}' > "$out/provenance.json"
}

# Each target's testlogs directory, found by the test.log the BEP file names for it, so the path
# holds whatever configuration the unit's flags chose. Bazel leaves its testlogs read-only, so a
# copy that an earlier pass made is made writable and removed before it is copied again.
keep_testlogs() {
  [ -f "$out/bep.json" ] || return 0
  # Keep raw BEP evidence beside execution events for the CPU reader. targets.txt was
  # written before Bazel started, so a missing or truncated BEP cannot prove an empty run.
  if [ "$COMMAND" = test ]; then
    evidence="$RUNNER_TEMP/go-test-events/bazel/$(basename "$out")"
    mkdir -p "$evidence"
    cp "$out/bep.json" "$evidence/bep.json"
  fi
  jq -c 'select(.id.testResult) |
    {id: .id.testResult, status: .testResult.status,
     execution: (if .testResult.cachedLocally then "reused-local"
                 elif .testResult.executionInfo.cachedRemotely then "reused-remote"
                 else "executed" end)}' "$out/bep.json" > "$out/test-results.jsonl"
  if [ -d "$out/testlogs" ]; then
    chmod -R u+w "$out/testlogs"
    rm -rf "$out/testlogs"
  fi
  jq -r 'select(.id.testResult) | .testResult.testActionOutput[]? | select(.name == "test.log") | .uri' "$out/bep.json" |
    sed 's|^file://||' | while IFS= read -r log; do
      dir=$(dirname -- "$log")
      [ -d "$dir" ] || continue
      relative=${dir#*/testlogs/}
      mkdir -p "$out/testlogs/$relative"
      cp -RL -- "$dir/." "$out/testlogs/$relative/"
    done
}

# Only results executed in this invocation become current-run events. The original logs and
# cache provenance remain in the BEP artifact. Read each result's own log, so shards and
# attempts stay distinct rather than borrowing another result's top-level test.log, and record
# each file under the result's BEP id in the leg's executed.jsonl, which go_cpu_record.py reads;
# start left that list empty, and each pass writes it whole, so a second pass lists no result
# twice. test2json -t keeps each test's Elapsed. Use the result's BEP time for package Elapsed
# and drop conversion-time Time stamps, so go_cpu_record.py still takes its window from CPU rows.
keep_go_events() {
  [ -f "$out/bep.json" ] || return 0
  grep -qF 'go_test rule' "$out/bep.json" || return 0
  events="$RUNNER_TEMP/go-test-events"
  mkdir -p "$events"
  executed="$events/bazel/$(basename "$out")/executed.jsonl"
  [ ! -f "$executed" ] || : > "$executed"
  jq -rs '
    [ .[] | select(.id.targetConfigured and .configured.targetKind == "go_test rule") |
      .id.targetConfigured.label ] as $go |
    .[] | select(.id.testResult) |
    select(.id.testResult.label as $label | $go | index($label)) |
    select((.testResult.cachedLocally // false) == false and
           (.testResult.executionInfo.cachedRemotely // false) == false) |
    .id.testResult as $id |
    .testResult as $res |
    ($res.testActionOutput[]? | select(.name == "test.log")) as $log |
    (if $res.testAttemptDurationMillis != null then
       $res.testAttemptDurationMillis | tonumber / 1000
     elif ($res.testAttemptDuration // "" | test("^[0-9]+(\\.[0-9]+)?s$")) then
       $res.testAttemptDuration | rtrimstr("s") | tonumber
     else
       "::error::bazel-test: executed result \($id.label) (\($id.run // 1)/\($id.shard // 0)/\($id.attempt // 1)) has no testAttemptDurationMillis or testAttemptDuration\n" | halt_error(1)
     end) as $elapsed |
    [$id.label, ($id.run // 1), ($id.shard // 0), ($id.attempt // 1), $log.uri, ($id | tojson), $elapsed] | @tsv
  ' "$out/bep.json" |
    while IFS=$'\t' read -r label run shard attempt uri id elapsed; do
      target=${label#"${label%%//*}"}
      target=${target#//}
      package=${target%%:*}
      name=${target#*:}
      log=${uri#file://}
      if [ ! -f "$log" ]; then
        echo "::error::bazel-test: executed result $label ($run/$shard/$attempt) has no test.log at $log" >&2
        exit 1
      fi
      module=$package
      while [ -n "$module" ] && [ ! -f "$GITHUB_WORKSPACE/$module/go.mod" ]; do
        case "$module" in
          */*) module=${module%/*} ;;
          *) module= ;;
        esac
      done
      [ -n "$module" ] || continue
      path=$(awk '$1 == "module" { print $2; exit }' "$GITHUB_WORKSPACE/$module/go.mod")
      if ! command -v go > /dev/null; then
        echo "::error::bazel-test: converting $label/test.log requires go on PATH. Run actions/setup-go before bazel-test." >&2
        exit 1
      fi
      file="bazel-$UNIT-$LEG-${package//\//-}-$name-$run-$shard-$attempt.jsonl"
      go tool test2json -t -p "$path${package#"$module"}" < "$log" |
        jq -c --argjson elapsed "$elapsed" '
          del(.Time) |
          if (.Test | not) and (.Action == "pass" or .Action == "fail" or .Action == "skip")
          then .Elapsed = $elapsed else . end
        ' > "$events/$file"
      jq -nc --argjson id "$id" --arg events "$file" '{id: $id, events: $events}' >> "$executed"
    done
}

# keep_evidence: runs each pass and sets evidence_status to the first failure, or 0.
# Each pass runs in a subshell with errexit, as each ran in a step of its own, and later passes
# run after an earlier failure, as those always() steps did. Call it as a command of its own, never
# in an `||` or `&&` list: bash turns errexit off inside such a list, subshells included.
keep_evidence() {
  local pass status
  evidence_status=0
  set +e
  for pass in keep_provenance keep_testlogs keep_go_events; do
    (set -e; "$pass")
    status=$?
    if [ "$status" != 0 ] && [ "$evidence_status" = 0 ]; then
      evidence_status=$status
    fi
  done
  set -e
}

# judge_entry: the verdict of collect on the execution start queued for this leg.
judge_entry() {
  local pool=${HARNESS_POOL_DIR:-$RUNNER_TEMP/harness-pool} entry base="" status
  if [ ! -f "$queued" ]; then
    echo "::error::bazel-test: $JOB/$UNIT leg $LEG has no record of a start that chose its targets (its start step failed before it queued anything, or did not run), so there is no execution to collect" >&2
    return 1
  fi
  if [ ! -s "$queued" ]; then
    echo "bazel-test: $JOB/$UNIT leg $LEG took no target, so its start queued nothing and there is nothing to collect"
    return 0
  fi
  for entry in "$pool"/*.name; do
    [ -f "$entry" ] || continue
    [ "$(< "$entry")" = "$entry_name" ] || continue
    if [ -n "$base" ]; then
      echo "::error::bazel-test: the pool under $pool holds more than one entry named '$entry_name', so $JOB/$UNIT leg $LEG cannot tell which is its execution" >&2
      return 1
    fi
    base=${entry%.name}
  done
  if [ -z "$base" ]; then
    echo "::error::bazel-test: $JOB/$UNIT leg $LEG took targets and its start queued '$entry_name', but the pool under $pool holds no entry of that name" >&2
    return 1
  fi
  if [ ! -f "$base.exit" ]; then
    echo "::error::bazel-test: $JOB/$UNIT leg $LEG is unfinished: its pool entry ${base##*/} has no exit status, so it still runs, still waits for a slot, or its recorder ended without writing one" >&2
    return 1
  fi
  status=$(< "$base.exit")
  if [ "$status" != 0 ]; then
    echo "::error::bazel-test: $JOB/$UNIT leg $LEG failed: its Bazel command, pool entry ${base##*/}, exited $status" >&2
    return 1
  fi
  echo "bazel-test: $JOB/$UNIT leg $LEG passed: its Bazel command, pool entry ${base##*/}, exited 0"
}

if [ "$mode" = collect ]; then
  keep_evidence
  judge_entry || exit 1
  exit "$evidence_status"
fi
if [ "$part" = evidence ]; then
  if [ "$mode" = start ] || [ "${LIST_ONLY:-false}" = true ]; then
    exit 0
  fi
  keep_evidence
  exit "$evidence_status"
fi

if [ ! -f "$WORKFLOW_FILE" ] || [ ! -s "$WORKFLOW_FILE" ]; then
  echo "::error::bazel-test: workflow must name a non-empty file: $WORKFLOW_FILE" >&2
  exit 1
fi
# The calling workflow and central image/tool pins identify its service runtime.
# Another workflow's setup must not invalidate this job's cached test results.
LEGION_TEST_RUNTIME_ID=$(sha256sum -- "$WORKFLOW_FILE" .github/ci-images.yaml .github/ci-tools.yaml | sha256sum)
LEGION_TEST_RUNTIME_ID=${LEGION_TEST_RUNTIME_ID%% *}
case "$COMMAND" in
  test | build) ;;
  *) echo "::error::bazel-test: command is $COMMAND, and a unit is run with test or build" >&2; exit 1 ;;
esac
mkdir -p "$out"
result=
if [ -n "$CHANGES" ] && ! result=$(jq -er '.result | strings' <<<"$CHANGES" 2>/dev/null); then
  echo "::error::bazel-test: the input changes holds no toJSON(needs.changes) with a result, so this leg cannot tell whether the first job succeeded" >&2
  exit 1
fi
listed="$out/listed.txt"
if [ "$LIST_ONLY" != true ] && [ -f "$listed" ]; then
  # A list-only step of this leg read its targets, and the job decided from them: run those.
  cp "$listed" "$out/targets.txt"
  legs=$(cat "$out/listed-legs.txt")
  echo "bazel-test: $JOB/$UNIT leg $LEG runs the targets its list-only step read"
else
  reached="$RUNNER_TEMP/bazel-reached/$JOB"
  file="$reached/$UNIT.$LEG.txt"
  whole=
  if [ -n "$result" ] && [ "$result" != success ]; then
    whole="ci.yaml's first job (changes) ended $result"
  elif [ "$DOWNLOAD" != success ] && [ -n "$result" ]; then
    echo "::error::bazel-test: the download of the artifact bazel-reached ended ${DOWNLOAD:-unknown} while ci.yaml's first job succeeded, so this leg cannot read its targets, and its share of $JOB/$UNIT whole could leave out a target another leg does not run" >&2
    exit 1
  elif [ "$DOWNLOAD" != success ]; then
    whole="no changes was handed in and the artifact bazel-reached did not download"
  elif [ ! -f "$file" ]; then
    whole="the artifact bazel-reached holds no $JOB/$UNIT.$LEG.txt"
  fi
  # Every leg of the unit has a file, so the files say how many legs the unit spreads over.
  # The leg is a number, so the files of a unit named this one's name, a dot and more
  # (foo.bar beside foo) are not counted. A loop rather than an extglob, so the script parses
  # without extglob (bash -n, the job-steps check).
  legs=0
  shopt -s nullglob
  for leg_file in "$reached/$UNIT".*.txt; do
    leg_number=${leg_file#"$reached/$UNIT".}
    if [[ ${leg_number%.txt} =~ ^[0-9]+$ ]]; then
      legs=$((legs + 1))
    fi
  done
  shopt -u nullglob
  if [ -n "$whole" ]; then
    # Fail-open: the unit whole, as the first job writes a whole unit's file (the line
    # `whole` and the unit's patterns) over the unit's legs, both as the workflows write them.
    unit=$("$select" units | jq -c --arg job "$JOB" --arg unit "$UNIT" '.[$job][$unit] // empty')
    if [ -z "$unit" ]; then
      echo "::error::bazel-test: $whole, and no BAZEL_UNIT of the workflows names $JOB/$UNIT, so this leg has no patterns to run whole" >&2
      exit 1
    fi
    legs=$(jq -r .legs <<<"$unit")
    file="$out/whole.txt"
    { echo whole; jq -r '.patterns[]' <<<"$unit"; } > "$file"
    echo "::warning::bazel-test: $whole, so $JOB/$UNIT runs whole: leg $LEG takes its share of the unit's $legs leg(s)"
  fi
  "$select" leg "$file" "$legs" "$LEG" "$COMMAND" > "$out/targets.txt"
  if [ "$LIST_ONLY" = true ]; then
    cp "$out/targets.txt" "$listed"
    echo "$legs" > "$out/listed-legs.txt"
    labels=$(jq -R . "$out/targets.txt" | jq -sc .)
    echo "labels=$labels" >> "$GITHUB_OUTPUT"
    echo "bazel-test: $JOB/$UNIT leg $LEG of $legs takes $labels, and list-only runs none of them"
    exit 0
  fi
fi
if [ ! -s "$out/targets.txt" ]; then
  echo "bazel-test: the unit's patterns expand to fewer targets than its $legs legs, and leg $LEG of $JOB/$UNIT takes none of them"
  if [ "$mode" = start ]; then
    : > "$queued"
  fi
  exit 0
fi
echo "bazel-test: $JOB/$UNIT leg $LEG of $legs runs $(wc -l < "$out/targets.txt") target(s):"
cat "$out/targets.txt"
read -r -a startup <<<"$STARTUP_FLAGS"
read -r -a flags <<<"$FLAGS"
extra=()
[ "$COMMAND" != test ] || extra+=(--nozip_undeclared_test_outputs)
export LEGION_TEST_RUNTIME_ID
if [ "$COMMAND" = test ]; then
  evidence="$RUNNER_TEMP/go-test-events/bazel/$JOB-$UNIT-$LEG"
  mkdir -p "$evidence"
  cp "$out/targets.txt" "$evidence/targets.txt"
  : > "$evidence/executed.jsonl"
  jq -nc --arg name "$JOB-$UNIT-$LEG" '{name: $name}' >> "$RUNNER_TEMP/go-test-events/bazel/invocations.jsonl"
fi
if [ -n "$GO_CPU_EXEC" ]; then
  cpu="$RUNNER_TEMP/go-test-events/cpu"
  mkdir -p "$cpu"
  extra+=("--run_under=$GITHUB_WORKSPACE/$GO_CPU_EXEC --bazel" "--test_env=GO_CPU_DIR=$cpu" --test_env=GITHUB_JOB --test_env=GITHUB_ACTION "--sandbox_writable_path=$cpu")
fi
# The evidence part reads each test.log the BEP file names from the runner's disk. With the
# remote cache, Bazel's default names it by a bytestream:// URI, not a file:// path.
bazel=(bazel "${startup[@]}" "$COMMAND" --config=ci "${flags[@]}" "${extra[@]}"
  --build_event_json_file="$out/bep.json" --nobuild_event_json_file_path_conversion
  --target_pattern_file="$out/targets.txt")
if [ "$mode" = start ]; then
  "$script_dir/harness-pool.sh" start "$entry_name" "${bazel[@]}"
  printf '%s\n' "$entry_name" > "$queued"
  exit 0
fi
if [ "$part" = execute ]; then
  exec "${bazel[@]}"
fi
status=0
"${bazel[@]}" || status=$?
keep_evidence
if [ "$status" = 0 ]; then
  status=$evidence_status
fi
exit "$status"
