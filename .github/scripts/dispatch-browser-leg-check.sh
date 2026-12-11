#!/usr/bin/env bash
# The two checks each shard and alone leg of .github/workflows/dispatch-browser.yaml makes at its
# end, after its uploads: whether the leg's own output is whole, and whether the shard legs
# together ran each row of their selection exactly once. Each leg decides its own verdict with
# them, so no other job of the workflow has to join the legs' reports before anything fails.
#
#   .github/scripts/dispatch-browser-leg-check.sh own <leg> <job>
#   .github/scripts/dispatch-browser-leg-check.sh rows <job>
#
# <leg> is this leg's name as its artifacts carry it (shard-3, alone-webkit-alone), and <job> is
# the id of the job that calls dispatch-browser.yaml, the workflow's `${{ inputs.job }}`: every
# artifact of one call is named under it, so callers that share a run read only their own.
#
# `own` reads the run's artifacts (the artifacts mode of dispatch-browser-run-reads.sh) and fails
# where any of these holds, with one `::error::` line for each, naming each artifact and file:
# - the list lacks this leg's blob report artifact of this attempt, `<job>-blob-<leg>-<attempt>`;
# - a shard leg's list lacks its row lists artifact of this attempt, `<job>-rows-<leg>-<attempt>`
#   (an alone leg is not sharded and uploads no lists);
# - the count the leg's suite script wrote, $RUNNER_TEMP/leg-report/rows/<leg>.txt, is absent or
#   no whole number, so the leg cannot read back what it printed;
# - the leg's blob report, $RUNNER_TEMP/leg-report/blob-report/report-<leg>.zip, cannot be read;
# - the rows that blob holds differ from the count.
# Every fault is looked for whatever an earlier one found, so one run names them all. The
# artifacts are read back from the run's list, not taken from the upload steps' outcome, so the
# check sees what the other legs and the report job will find. The blob's rows are read by
# `bunx playwright merge-reports --reporter=json`, run from packages/dispatch, whose Playwright is
# the one the leg ran, over a scratch directory that holds this leg's one zip and no other leg's:
# the sum of expected, unexpected, flaky and skipped in the JSON report's stats, which counts each
# row once whatever its outcome and its retries. Its exit is not read: a failed row is the browser
# step's to fail the leg on, and an unreadable blob shows as a JSON report that is not written or
# whose stats are not whole numbers. It prints the file it read and both counts.
#
# `rows` compares every owed shard leg's row lists through packages/dispatch/e2e/tools/leg-rows.ts,
# in each leg that finds them all uploaded. It reads this attempt's jobs first (the jobs mode of
# dispatch-browser-run-reads.sh) and the run's artifacts after. The legs owed are the shard job's
# matrix, read from the workflow in this leg's own checkout with yq, as
# `packages/dispatch/e2e/__tests__/shard-split.test.ts#shardLegs` reads it, less the legs this
# attempt's jobs list as skipped. A matrix leg the jobs list does not hold at all is a failed read
# of the jobs, and the step fails naming it rather than compare a subset of the legs.
#
# An owed leg has uploaded when the list holds a rows artifact of it, `<job>-rows-shard-<n>-<a>`,
# that has not expired and is usable: one of this attempt (a = GITHUB_RUN_ATTEMPT), which only
# this attempt's run of that leg can make, whatever the jobs read said of its job; or one of an
# earlier attempt created at or after the started_at of the leg's job in this attempt's list,
# where that job has started (in_progress or completed). A leg carried forward from an earlier
# attempt keeps that attempt's started_at on the attempt endpoint (run 42468236584: shard (1) at
# attempt 6 carries attempt 1's, 2026-11-08T09:41:30Z), so its older artifact counts; a leg this
# attempt runs again has a new started_at, so its older artifact does not; and a leg that has not
# started (queued, waiting, pending) has not uploaded in this attempt, whatever its started_at
# holds. Of a leg's usable artifacts the highest attempt is taken, and of two of one attempt the
# highest id, which is the one dispatch-browser-fetch-artifact.sh reads under that name.
#
# A leg that has not uploaded and whose job is completed will not upload in this attempt. Where
# its conclusion is success, it was carried from an earlier attempt and runs no own check in this
# one, so the comparison is what fails for it: the step fails, naming each such leg, its
# conclusion and the artifact it lacks, and names beside them the legs still open and the legs
# that ended otherwise. Where its conclusion is any other, its own result already fails the call
# and its own check, where it ran, names what it lacks, so the step does not fail for it and a
# re-run of the failed jobs re-runs that leg alone: the step prints a notice naming it, its
# conclusion and the artifact it lacks, saying that its own result decides the call. Where no leg
# fails the step and a leg that has not uploaded is still open, each such leg can still upload,
# and its own check fails it where it does not: the step prints one notice naming each and the
# artifact it waits for, compares nothing and exits 0, and a leg that finds them all uploaded
# compares them. Where no leg fails the step and none is open, but a leg ended otherwise without
# its lists, the step compares nothing and exits 0. The jobs are read before the artifacts, so a
# leg that ends without its lists between the two reads is read as open.
#
# Otherwise it prints the artifact it took for each leg, downloads each by its exact name with
# dispatch-browser-fetch-artifact.sh into a directory of its own, copies that leg's
# shard-<n>.selection.jsonl and shard-<n>.ran.jsonl and nothing else into one directory, with
# cp -R so that a directory in a list's place reaches leg-rows.ts and is named there, and runs
# leg-rows.ts over that directory and every owed leg; its status is the step's. It downloads no
# blob report.
#
# The downloads run at once, each fetch in the background with its output in a log of its own,
# and the step waits for every one before it reads any list. The step's budget then holds one
# artifact's bound, the fetch's list read and its eight attempts, and not the sum of six such
# bounds: .github/ci-notes/dispatch-browser.md#the-comparison-of-the-shard-legs-row-ids-and-its-budget
# gives the arithmetic. After the wait it prints each fetch's log in leg order, so the step's log
# reads as six downloads one after another, and names each download that failed; any failed
# download fails the step before leg-rows.ts runs.
#
# Before any read it runs `gh --version` and `yq --version` and prints the first line of each:
# the legs run in a container that has the runner's gh and yq only through the job's
# container.volumes, and a tool that does not run there fails the step at once, naming the tool,
# with no other call made.
#
# Everything it reads beside its arguments comes from the process environment: GH_TOKEN,
# GITHUB_REPOSITORY, GITHUB_RUN_ID and GITHUB_RUN_ATTEMPT for the reads (dispatch-browser-run-reads.sh
# says why never an argument); RUNNER_TEMP for the leg's own files; GITHUB_API_URL for the
# downloads; GITHUB_WORKSPACE for the checkout whose packages/dispatch runs Playwright and
# leg-rows.ts, this file's own tree where it is unset.
#
# Run from anywhere: .github/scripts/dispatch-browser-leg-check.sh own <leg> <job>, or
# .github/scripts/dispatch-browser-leg-check.sh rows <job>
# CI runs it in each shard and alone leg of dispatch-browser.yaml: the own mode at the step "Check
# this leg's own blob report and row lists" and the rows mode at the step "Compare the shard legs'
# row ids". Its tests (dispatch-browser-leg-check.test.sh) run in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/../.." && pwd)
workspace=${GITHUB_WORKSPACE:-$repo_root}
run_reads="$script_dir/dispatch-browser-run-reads.sh"

usage() {
  echo "::error::dispatch-browser-leg-check.sh takes a mode and its arguments:" \
    ".github/scripts/dispatch-browser-leg-check.sh own <leg> <job>, which checks this leg's own" \
    "blob report and row lists, or .github/scripts/dispatch-browser-leg-check.sh rows <job>," \
    "which compares every owed shard leg's row lists. It was given: $*"
  exit 1
}

case "${1:-}" in
  own) [ "$#" -eq 3 ] && [ -n "$2" ] && [ -n "$3" ] || usage "$@" ;;
  rows) [ "$#" -eq 2 ] && [ -n "$2" ] || usage "$@" ;;
  *) usage "$@" ;;
esac
mode=$1

for tool in gh yq; do
  if ! version=$("$tool" --version 2>&1); then
    [ -z "$version" ] || printf '%s\n' "$version"
    echo "::error::dispatch-browser-leg-check.sh cannot run $tool (--version failed): check" \
      "container.volumes in .github/workflows/dispatch-browser.yaml"
    exit 1
  fi
  printf '%s\n' "${version%%$'\n'*}"
done

scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT

case "$mode" in
  own)
    leg=$2
    job=$3
    "$run_reads" artifacts "$scratch/artifacts.json" "$job" || exit 1
    faults=0

    blob_artifact="$job-blob-$leg-$GITHUB_RUN_ATTEMPT"
    if ! jq -e --arg n "$blob_artifact" 'any(.[]; .name == $n)' "$scratch/artifacts.json" > /dev/null; then
      echo "::error::leg $leg is missing its blob report artifact $blob_artifact in run" \
        "$GITHUB_RUN_ID attempt $GITHUB_RUN_ATTEMPT"
      faults=$((faults + 1))
    fi
    if [[ $leg =~ ^shard-[0-9]+$ ]]; then
      rows_artifact="$job-rows-$leg-$GITHUB_RUN_ATTEMPT"
      if ! jq -e --arg n "$rows_artifact" 'any(.[]; .name == $n)' "$scratch/artifacts.json" > /dev/null; then
        echo "::error::leg $leg is missing its row lists artifact $rows_artifact in run" \
          "$GITHUB_RUN_ID attempt $GITHUB_RUN_ATTEMPT"
        faults=$((faults + 1))
      fi
    fi

    count_file="$RUNNER_TEMP/leg-report/rows/$leg.txt"
    printed_rows=$(cat "$count_file" 2>/dev/null || true)
    if ! [[ $printed_rows =~ ^[0-9]+$ ]]; then
      echo "::error::leg $leg cannot read its own count back from $count_file"
      printed_rows=""
      faults=$((faults + 1))
    fi

    blob_file="$RUNNER_TEMP/leg-report/blob-report/report-$leg.zip"
    blob_rows=""
    if [ -f "$blob_file" ]; then
      mkdir "$scratch/blob"
      cp "$blob_file" "$scratch/blob/"
      (cd "$workspace/packages/dispatch" &&
        PLAYWRIGHT_JSON_OUTPUT_NAME="$scratch/report.json" \
          bunx playwright merge-reports --reporter=json "$scratch/blob") || true
      blob_rows=$(jq -r '.stats | [.expected, .unexpected, .flaky, .skipped]
        | if all(type == "number") then add else empty end' "$scratch/report.json" 2>/dev/null ||
        true)
    fi
    if ! [[ $blob_rows =~ ^[0-9]+$ ]]; then
      echo "::error::leg $leg cannot read its blob report $blob_file"
      blob_rows=""
      faults=$((faults + 1))
    fi

    if [ -n "$blob_rows" ] && [ -n "$printed_rows" ]; then
      echo "leg $leg: read $blob_file ($blob_rows rows) against $count_file ($printed_rows printed)"
      if [ "$blob_rows" -ne "$printed_rows" ]; then
        echo "::error::leg $leg blob report $blob_file holds $blob_rows rows, against" \
          "$printed_rows printed in $count_file"
        faults=$((faults + 1))
      fi
    fi
    [ "$faults" -eq 0 ] || exit 1
    ;;
  rows)
    job=$2
    "$run_reads" jobs "$scratch/jobs.json" "$job" || exit 1
    "$run_reads" artifacts "$scratch/artifacts.json" "$job" || exit 1

    workflow="$repo_root/.github/workflows/dispatch-browser.yaml"
    matrix_text=$(yq -r '.jobs.shard.strategy.matrix.shard[]' "$workflow")
    mapfile -t matrix <<<"$matrix_text"
    for n in "${matrix[@]}"; do
      if ! [[ $n =~ ^[0-9]+$ ]]; then
        echo "::error::the shard matrix of $workflow reads \"$matrix_text\", which is not a list" \
          "of leg numbers, so the legs owed are unknown"
        exit 1
      fi
    done

    # One line per matrix leg the jobs list does not skip, saying what the header says of it:
    # `absent <n>`, `use <n> <name> <id> <attempt>`, `ended <n> <conclusion> <started_at>` or
    # `open <n>`. No field holds a space: names are ids and digits, and the times are ISO 8601.
    legs=$(jq -r -n --slurpfile jobs "$scratch/jobs.json" \
      --slurpfile artifacts "$scratch/artifacts.json" --arg job "$job" \
      --argjson attempt "$GITHUB_RUN_ATTEMPT" '
      $ARGS.positional[] as $n | "shard-\($n)" as $leg
      | ([$jobs[0][] | select(.leg == $leg)] | first) as $j
      | "\($job)-rows-\($leg)-" as $prefix
      | ([$artifacts[0][]
          | select(.expired == false and (.name | startswith($prefix)))
          | (.name | ltrimstr($prefix)) as $a | select($a | test("^[0-9]+$"))
          | .attempt = ($a | tonumber)
          | select(.attempt == $attempt or (.attempt < $attempt
              and ($j.status == "in_progress" or $j.status == "completed")
              and $j.started_at != null and .created_at >= $j.started_at))]
        | max_by([.attempt, .id])) as $use
      | if $j == null then "absent \($n)"
        elif $j.conclusion == "skipped" then empty
        elif $use != null then "use \($n) \($use.name) \($use.id) \($use.attempt)"
        elif $j.status == "completed" then
          "ended \($n) \($j.conclusion // "none") \($j.started_at // "unknown")"
        else "open \($n)" end' --args "${matrix[@]}")

    absent=0 ended_success=0 ended_other=0 waits="" owed=() used=()
    while read -r kind n a b c; do
      case $kind in
        absent)
          echo "::error::shard ($n) is in dispatch-browser.yaml's shard matrix but absent from" \
            "this attempt's jobs list (failed read of the jobs)"
          absent=$((absent + 1))
          ;;
        use)
          owed+=("shard-$n")
          used+=("$n $a $b $c")
          ;;
        ended)
          owed+=("shard-$n")
          # This attempt's name, and each earlier attempt's, which counts only where it was
          # made at or after this attempt's start of the leg.
          expected="$job-rows-shard-$n-$GITHUB_RUN_ATTEMPT"
          if [ "$GITHUB_RUN_ATTEMPT" -gt 1 ]; then
            earlier=""
            for ((k = 1; k < GITHUB_RUN_ATTEMPT; k++)); do
              earlier="$earlier${earlier:+, }$job-rows-shard-$n-$k"
            done
            [ "$GITHUB_RUN_ATTEMPT" -eq 2 ] || earlier="one of $earlier"
            expected="$expected, or $earlier created at or after $b"
          fi
          # A leg that ended success with no lists was carried from an earlier attempt and runs no
          # own check in this one, so it fails here or nowhere. A leg that ended otherwise already
          # fails the call by its own result, and its own check, where it ran, names what it lacks.
          if [ "$a" = success ]; then
            echo "::error::shard ($n) ended completed (conclusion: $a) with no usable rows" \
              "artifact (expected $expected)"
            ended_success=$((ended_success + 1))
          else
            echo "::notice::shard ($n) ended completed (conclusion: $a) with no usable rows" \
              "artifact (expected $expected); shard ($n)'s own result decides the call, so this" \
              "step compares nothing and does not fail for it"
            ended_other=$((ended_other + 1))
          fi
          ;;
        open)
          owed+=("shard-$n")
          waits="$waits${waits:+; }shard ($n) waits for $job-rows-shard-$n-$GITHUB_RUN_ATTEMPT"
          ;;
      esac
    done <<<"$legs"
    [ "$absent" -eq 0 ] || exit 1
    if [ "${#owed[@]}" -eq 0 ]; then
      echo "::notice::no shard legs are owed for $job"
      exit 0
    fi
    if [ "$ended_success" -gt 0 ]; then
      [ -z "$waits" ] || echo "::notice::not uploaded yet either, and still open: $waits"
      exit 1
    fi
    if [ -n "$waits" ]; then
      echo "::notice::not every owed shard leg has uploaded its row lists yet, so this leg" \
        "compares nothing: $waits. Each can still upload, and a leg that finds them all" \
        "uploaded compares them."
      exit 0
    fi
    [ "$ended_other" -eq 0 ] || exit 0

    for entry in "${used[@]}"; do
      read -r n name id attempt <<<"$entry"
      echo "using $name (id $id, attempt $attempt)"
    done
    lists="$scratch/lists"
    mkdir "$lists"
    # Every download at once, each into a directory and a log of its own; the header says why.
    mkdir "$scratch/fetched" "$scratch/logs"
    pids=()
    for entry in "${used[@]}"; do
      read -r _ name id _ <<<"$entry"
      "$script_dir/dispatch-browser-fetch-artifact.sh" "$scratch/fetched/$name" "$name" "$id" \
        > "$scratch/logs/$name" 2>&1 &
      pids+=("$!")
    done
    fetch_status=()
    for pid in "${pids[@]}"; do
      code=0
      wait "$pid" || code=$?
      fetch_status+=("$code")
    done
    failed=0
    for i in "${!used[@]}"; do
      read -r n name _ _ <<<"${used[$i]}"
      cat "$scratch/logs/$name"
      if [ "${fetch_status[$i]}" -ne 0 ]; then
        echo "::error::failed to download rows artifact $name"
        failed=$((failed + 1))
        continue
      fi
      fetched="$scratch/fetched/$name"
      for list in "shard-$n.selection.jsonl" "shard-$n.ran.jsonl"; do
        if [ -e "$fetched/$list" ] || [ -L "$fetched/$list" ]; then cp -R "$fetched/$list" "$lists/"; fi
      done
    done
    [ "$failed" -eq 0 ] || exit 1
    status=0
    bun "$workspace/packages/dispatch/e2e/tools/leg-rows.ts" "$lists" "${owed[@]}" || status=$?
    exit "$status"
    ;;
esac
