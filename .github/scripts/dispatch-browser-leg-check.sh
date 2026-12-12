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
# GitHub's run-artifacts list can lag an upload that has just finalized: the upload step before
# this one can succeed and the list this step reads not hold its artifact yet. So where the first
# list lacks this leg's own artifacts of this attempt, `own` reads the list again, on a 10 s grid
# from the first read's start, until each is listed or 58 s have passed since that start: the
# visibility window, the one .github/scripts/wait-in-place.sh gives an artifact after its producer
# ends. Before each re-read it prints a line naming the artifacts it waits for. It decides on the
# last list it read, and on the leg's own files as they are then; a line names each artifact
# listed only on a re-read and how long the leg waited for it, and the line of an artifact still
# missing says how long the leg waited too.
#
# `rows` compares every owed shard leg's row lists through packages/dispatch/e2e/tools/leg-rows.ts,
# in each leg that finds them all uploaded. It reads this attempt's jobs first (the jobs mode of
# dispatch-browser-run-reads.sh) and the run's artifacts after. The legs owed are the shard job's
# matrix, read from the workflow in this leg's own checkout with yq, as
# `packages/dispatch/e2e/__tests__/shard-split.test.ts#shardLegs` reads it, less the legs this
# attempt's jobs list as skipped. A matrix leg the jobs list does not hold at all is a failed read
# of the jobs, and the step fails naming it rather than compare a subset of the legs.
#
# Where the caller skipped its whole shard job, as the full caller's shard job skips itself on a
# pull request by its own `if:`, GitHub lists that job once, as skipped, under its unexpanded name
# `shard-share (${{ matrix.shard }})`, and lists no leg of it. The jobs mode reads that record as
# leg `shard`. Where the first jobs read holds it, no shard leg is owed: the step prints one notice
# naming it, reads no artifacts, compares nothing and exits 0. A record of leg `shard` with any
# other conclusion, or none, changes nothing, so the legs of a matrix that did not expand are
# absent from the jobs list and fail the step as above.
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
# highest id. dispatch-browser-fetch-artifact.sh downloads that selected artifact by its exact id.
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
# Before it decides by those rules, `rows` waits in the same visibility window for the lists it
# can expect to find: this leg's own, where this leg is a shard leg, and that of each owed leg
# whose job is completed with conclusion success. This leg is shard <n> where its rows directory,
# $RUNNER_TEMP/leg-report/rows, holds a file of that leg (shard-<n>.txt, shard-<n>.selection.jsonl
# or shard-<n>.ran.jsonl): that directory is what the leg's upload step carries as its rows
# artifact. An alone leg's directory holds no such file, and neither does that of a shard leg
# whose suite wrote nothing there, which then uploaded no artifact to wait for. While one of those
# lists has no usable artifact, it prints a line naming each and reads the jobs and the artifacts
# again on the 10 s grid, until each is usable or the window has closed, and it decides on the
# last two reads. A leg still open other than this one is not waited for: it may take minutes
# yet, and its own check fails it where it does not upload. The line that decides for a leg it
# waited for says how long it waited.
#
# Otherwise it prints the artifact it took for each leg, downloads each by its exact id with
# dispatch-browser-fetch-artifact.sh into a directory of its own, copies that leg's
# shard-<n>.selection.jsonl and shard-<n>.ran.jsonl and nothing else into one directory, with
# cp -R so that a directory in a list's place reaches leg-rows.ts and is named there, and runs
# leg-rows.ts over that directory and every owed leg; its status is the step's. It downloads no
# blob report.
#
# The downloads run concurrently by exact id, each fetch in the background with its output in
# a log of its own. The step waits for every fetch, then prints their logs in leg order and
# names each failed download. Any failed download fails the step before leg-rows.ts runs.
# The step's 15-minute timeout-minutes bounds the jobs/artifacts reads, downloads and comparison
# together; rows mode gives no individual fetch a shorter timeout:
# .github/ci-notes/dispatch-browser.md#leg-checks-and-their-step-guards says what the guards cover.
#
# Each re-read of the visibility window, in either mode, runs under `timeout --kill-after=5`,
# which ends it 30 s after the window closes, one attempt of gh-read.sh's ladder past the window's
# last read. So the reads the window adds end within 93 s of the first read's start, a first read
# that outlasts the window is followed by none, and each mode's reads end within the bound its
# first reads alone have, which its step guard covers. A re-read that is ended or fails fails the
# step, as a failed first read does.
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
# leg-rows.ts, this file's own tree where it is unset. DISPATCH_BROWSER_LEG_CHECK_VISIBILITY_SECONDS
# sets the visibility window's length in seconds, 58 where it is unset: only the harness sets it,
# so that a case decides on its first read or waits a few seconds rather than the whole window.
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
GITHUB_WORKSPACE=${GITHUB_WORKSPACE:-$repo_root}
run_reads="$script_dir/dispatch-browser-run-reads.sh"

usage() {
  echo "::error::dispatch-browser-leg-check.sh takes a mode and its arguments:" \
    ".github/scripts/dispatch-browser-leg-check.sh own <leg> <job>, which checks this leg's own" \
    "blob report and row lists, or .github/scripts/dispatch-browser-leg-check.sh rows <job>," \
    "which compares every owed shard leg's row lists. It was given: $*"
  exit 1
}

# The visibility window's clock, from first_read, the epoch second at which the mode's first read
# started. next_read sleeps to the next point of a 10 s grid from first_read, or to the window's
# close where that comes first, and sets waited to that point's seconds from first_read; where the
# window has closed it returns 1 at once.
next_read() {
  local now next
  now=$(date +%s)
  [ $((now - first_read)) -lt "$window" ] || return 1
  next=$((first_read + ((now - first_read) / 10 + 1) * 10))
  [ "$next" -le $((first_read + window)) ] || next=$((first_read + window))
  sleep $((next - now))
  waited=$((next - first_read))
}

# reread <jobs|artifacts> <out-file>: that read again, ended 30 s after the window closes (the
# header says why). A re-read that is ended or fails fails the step.
reread() {
  local left status=0
  left=$((first_read + window + 30 - $(date +%s)))
  if [ "$left" -gt 0 ]; then
    timeout --kill-after=5 "$left" "$run_reads" "$1" "$2" "$job" || status=$?
  else
    status=124
  fi
  [ "$status" -ne 0 ] || return 0
  if [ "$status" -eq 124 ] || [ "$status" -eq 137 ]; then
    echo "::error::this run's $1 could not be read again within $((window + 30)) s of the first" \
      "read, where the visibility window's re-reads end. This error is a failed read of the $1" \
      "API, not a failed browser row. Re-running this job reads the list again."
  fi
  exit 1
}

# unlisted <name>...: those of the names the last artifacts read does not list, on one line.
unlisted() {
  jq -r '$ARGS.positional - [.[].name] | join(" ")' "$scratch/artifacts.json" --args "$@"
}

case "${1:-}" in
  own) [ "$#" -eq 3 ] && [ -n "$2" ] && [ -n "$3" ] || usage "$@" ;;
  rows) [ "$#" -eq 2 ] && [ -n "$2" ] || usage "$@" ;;
  *) usage "$@" ;;
esac
mode=$1
window=${DISPATCH_BROWSER_LEG_CHECK_VISIBILITY_SECONDS:-58}
if ! [[ $window =~ ^[0-9]+$ ]]; then
  echo "::error::DISPATCH_BROWSER_LEG_CHECK_VISIBILITY_SECONDS is \"$window\", not a whole number" \
    "of seconds"
  exit 1
fi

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
    blob_artifact="$job-blob-$leg-$GITHUB_RUN_ATTEMPT"
    rows_artifact=""
    own_artifacts=("$blob_artifact")
    if [[ $leg =~ ^shard-[0-9]+$ ]]; then
      rows_artifact="$job-rows-$leg-$GITHUB_RUN_ATTEMPT"
      own_artifacts+=("$rows_artifact")
    fi
    first_read=$(date +%s)
    "$run_reads" artifacts "$scratch/artifacts.json" "$job" || exit 1
    # This leg's artifacts the first list lacks, and those the last list lacks: the header says
    # why the list is read again.
    late=$(unlisted "${own_artifacts[@]}")
    missing=$late
    while [ -n "$missing" ] && next_read; do
      echo "leg $leg waits for ${missing// /, } to be listed: reading this run's artifacts again," \
        "$waited s after the first read"
      reread artifacts "$scratch/artifacts.json"
      missing=$(unlisted "${own_artifacts[@]}")
    done
    waited=$(($(date +%s) - first_read))
    for name in $late; do
      [[ " $missing " == *" $name "* ]] || echo "leg $leg: $name listed after waiting $waited s"
    done
    faults=0

    if [[ " $missing " == *" $blob_artifact "* ]]; then
      echo "::error::leg $leg is missing its blob report artifact $blob_artifact in run" \
        "$GITHUB_RUN_ID attempt $GITHUB_RUN_ATTEMPT after waiting $waited s for it"
      faults=$((faults + 1))
    fi
    if [ -n "$rows_artifact" ] && [[ " $missing " == *" $rows_artifact "* ]]; then
      echo "::error::leg $leg is missing its row lists artifact $rows_artifact in run" \
        "$GITHUB_RUN_ID attempt $GITHUB_RUN_ATTEMPT after waiting $waited s for it"
      faults=$((faults + 1))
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
      (cd "$GITHUB_WORKSPACE/packages/dispatch" &&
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
    first_read=$(date +%s)
    "$run_reads" jobs "$scratch/jobs.json" "$job" || exit 1
    # Where the caller skipped its whole shard job in this attempt, no shard leg is owed and
    # nothing is compared; the header says which record of the jobs list says so, and why.
    skipped_shard_job=$(jq -r 'first(.[] | select(.leg == "shard" and .conclusion == "skipped")
      | .name)' "$scratch/jobs.json")
    if [ -n "$skipped_shard_job" ]; then
      echo "::notice::this attempt's jobs list holds $skipped_shard_job skipped, not expanded" \
        "into legs: $job skipped its whole shard job, so no shard leg is owed and this step" \
        "compares nothing"
      exit 0
    fi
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

    # This leg's shard number where its rows directory holds a file of a shard leg, and empty
    # where it holds none; the header says why that directory names the leg.
    own_shard=""
    for file in "$RUNNER_TEMP/leg-report/rows"/shard-*; do
      if [[ ${file##*/} =~ ^shard-([0-9]+)\.(txt|selection\.jsonl|ran\.jsonl)$ ]]; then
        own_shard=${BASH_REMATCH[1]}
      fi
    done

    # Worked out from each pair of reads, until no list the header says it waits for lacks a
    # usable artifact or the visibility window has closed.
    waited_for=""
    while :; do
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
      awaited=""
      while read -r kind n a _; do
        if [ -n "$own_shard" ] && [ "$n" = "$own_shard" ] && [ "$kind" != use ]; then
          awaited="$awaited${awaited:+; }this leg's own $job-rows-shard-$n-$GITHUB_RUN_ATTEMPT"
        elif [ "$kind" = ended ] && [ "$a" = success ]; then
          awaited="$awaited${awaited:+; }a rows artifact of shard ($n), completed (conclusion: success)"
        fi
      done <<<"$legs"
      if [ -z "$awaited" ] || ! next_read; then break; fi
      waited_for=$awaited
      echo "rows: waiting for $awaited to be listed: reading this attempt's jobs and this run's" \
        "artifacts again, $waited s after the first read"
      reread jobs "$scratch/jobs.json"
      reread artifacts "$scratch/artifacts.json"
    done
    waited=$(($(date +%s) - first_read))
    if [ -n "$waited_for" ] && [ -z "$awaited" ]; then
      echo "rows: each list it waited for is listed, after waiting $waited s"
    fi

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
              "artifact (expected $expected) after waiting $waited s for it"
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
          if [ "$n" = "$own_shard" ]; then waits="$waits, which this leg waited $waited s for"; fi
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
    bun "$GITHUB_WORKSPACE/packages/dispatch/e2e/tools/leg-rows.ts" "$lists" "${owed[@]}" || status=$?
    exit "$status"
    ;;
esac
