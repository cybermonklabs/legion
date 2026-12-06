#!/usr/bin/env bash
# A read of an artifact a job of .github/workflows/dispatch-browser.yaml downloads from its own
# run. Two artifacts are read this way a second time, when actions/download-artifact's first read
# of it did not complete within its step's limit: the binaries the shard and alone jobs run, and
# the dashboard (packages/dispatch/web/dist) the dashboard job builds once per workflow call,
# which the shard, alone, two-process, embedder and visual jobs serve. And the shard legs' rows
# artifacts are read this way alone, by each shard and alone leg's comparison of the shard legs'
# row ids, which runs this script once per owed leg, all at once.
#
# Who runs it, and what it takes:
#
#   GH_TOKEN=<token> .github/scripts/dispatch-browser-fetch-artifact.sh \
#     [--id <artifact-id> [--producer <job name>]] <out-dir> <artifact-name>
#
# <out-dir> is the directory the artifact's files are unzipped into, which the step after it
# places where the job reads them. It must be absent or empty, so that no file another attempt
# left there mixes with the artifact's own: one that holds anything is refused before any
# request. <artifact-name> is the artifact's exact name, as the job that uploads it names it:
# `${{ inputs.job }}-binaries`, `${{ inputs.job }}-dashboard` or
# `${{ inputs.job }}-rows-shard-<n>-<attempt>`, `${{ inputs.job }}` being the id of the job that
# calls the workflow. Each caller reads its own artifact, even when several callers share a run.
# The name goes into the artifact list's query and into a file name, so only a name of ASCII
# letters, digits, `_` and `-` that does not start with `-` is read.
# With --id, the read takes the artifact of that id and that name, and no other. A re-run uploads
# the artifact again under the same name, and a later upload can hold a lower id than an earlier
# one: in run 45306887784, the dispatch-browser-pr-binaries made at 02:14:39Z is id 14882677836,
# below id 14883160012, made at 02:03:33Z. So a leg that reads the build its wait step selected
# (.github/scripts/wait-in-place.sh) names that build's id. Without --id, the read takes the
# artifact actions/download-artifact takes under the name: the one with the highest id (below).
# <job name> is the job that uploads the artifact, as the run's jobs list names it, such as
# `${{ inputs.job }} / binaries`, and the refusals name it. An empty --id stands for a producer the
# run skipped: the leg has no build to test, and the read fails, naming that job, before any
# request. An --id that is not a whole number above 0 is refused before any request.
# GH_TOKEN is the run's own `${{ github.token }}`, a key of the step's `env:` and never an
# argument: an argument is on the process's command line, which every process of the runner can
# read in /proc, so the token reaches curl through a header file this script writes with mode
# 0600. The runner sets the other three names it reads for every step: GITHUB_API_URL,
# GITHUB_REPOSITORY and GITHUB_RUN_ID.
#
# Why a script and not the action a second time:
# .github/ci-notes/dispatch-browser.md#why-the-second-read-of-the-binaries-is-a-script. In short:
# a stalled read is the runner's own connection to blob storage going slow or silent while the
# same blob serves other runners in seconds, and the action (v8.0.1 and v8.0.2 alike) ends a
# connection only after 30 s with no byte at all, starts again from byte 0, and takes no input
# that changes either. This script reads the same artifact by its REST address, ends an attempt
# whose connection stays below DISPATCH_BROWSER_FETCH_SPEED_LIMIT bytes a second for
# DISPATCH_BROWSER_FETCH_SPEED_TIME seconds (curl's --speed-limit and --speed-time), and resumes
# the next attempt at the byte the last one reached (curl's --continue-at), on a new connection.
#
# Each attempt prints one line: curl's exit status, the HTTP status, the bytes it read and at
# what speed, the bytes on disk against the artifact's size, and the TCP segments this network
# namespace retransmitted during it (/proc/net/snmp), so a stalled read says whether the
# connection was silent or slow and whether packets were lost. The finished zip is held to the
# artifact's own sha256 digest before it is unzipped. An artifact whose record carries no sha256
# digest is refused before any byte of it is read, since nothing could then show that the bytes
# read are the bytes uploaded; each of the 56 artifacts of run 46566060205, its binaries and its
# dashboard among them, carries one.
#
# The step's `timeout-minutes` bounds the whole read; DISPATCH_BROWSER_FETCH_ATTEMPTS (8) attempts
# of at most DISPATCH_BROWSER_FETCH_SPEED_TIME (10) seconds of a slow connection fit in it. The
# whole bound of one read, its list read and its attempts with their connections, is derived in
# .github/ci-notes/dispatch-browser.md#the-comparison-of-the-shard-legs-row-ids-and-its-budget. The
# three names are read for .github/scripts/dispatch-browser-fetch-binaries.test.sh, which runs
# them at a stand-in server's scale; the workflow sets none of them.
#
# Run from anywhere: .github/scripts/dispatch-browser-fetch-artifact.sh
#   [--id <artifact-id> [--producer <job name>]] <out-dir> <artifact-name>
# CI runs it in dispatch-browser.yaml, with --id, at the steps "Fail the leg when the run skipped
# the binaries job", "Download the binaries by its id, first read" and "Download the binaries
# again, after a first attempt that did not complete" of the shard and alone jobs, and at the
# three steps of the same names for the dashboard in each job that serves the dashboard; and,
# without --id, through .github/scripts/dispatch-browser-leg-check.sh, at the step "Compare the
# shard legs' row ids" of the shard and alone jobs. Its tests
# (dispatch-browser-fetch-binaries.test.sh) run in ci.yaml's test job.
set -euo pipefail

given=$#
by_id=false
wanted=""
producer=""
if [ "${1-}" = --id ] && [ "$#" -ge 2 ]; then
  by_id=true
  wanted=$2
  shift 2
  if [ "${1-}" = --producer ] && [ "$#" -ge 2 ]; then
    producer=$2
    shift 2
  fi
fi
if [ "$#" -ne 2 ]; then
  echo "::error::dispatch-browser-fetch-artifact.sh takes the directory to unzip into and the" \
    "artifact's exact name, and was given $given argument(s):" \
    ".github/scripts/dispatch-browser-fetch-artifact.sh [--id <artifact-id> [--producer <job name>]]" \
    "<out-dir> <artifact-name>"
  exit 1
fi
out=$1
name=$2
# Matched in the C locale, where each range holds ASCII characters alone whatever locale the
# runner sets.
if ! (LC_ALL=C && [[ $name =~ ^[A-Za-z0-9_][A-Za-z0-9_-]*$ ]]); then
  echo "::error::dispatch-browser-fetch-artifact.sh reads an artifact whose name is ASCII letters," \
    "digits, '_' and '-' and does not start with '-', and was given $(printf '%q' "$name")"
  exit 1
fi
if [ "$by_id" = true ] && [ -z "$wanted" ]; then
  echo "::error::no artifact id for $name: its producer${producer:+ $producer} was skipped, so this leg has" \
    "no build to test"
  exit 1
fi
# An id as GitHub writes it: a whole number above 0, with no leading 0, compared as that text.
if [ "$by_id" = true ] && ! (LC_ALL=C && [[ $wanted =~ ^[1-9][0-9]*$ ]]); then
  echo "::error::dispatch-browser-fetch-artifact.sh takes as --id an artifact's id, a whole number" \
    "above 0 with no leading 0, and was given $(printf '%q' "$wanted")"
  exit 1
fi
api=${GITHUB_API_URL:?GITHUB_API_URL must name the REST API}
repository=${GITHUB_REPOSITORY:?GITHUB_REPOSITORY must name the repository as owner/repo}
run=${GITHUB_RUN_ID:?GITHUB_RUN_ID must name this run}
: "${GH_TOKEN:?GH_TOKEN must hold the token of this run, which reads its artifacts}"
speed_limit=${DISPATCH_BROWSER_FETCH_SPEED_LIMIT:-1048576}
speed_time=${DISPATCH_BROWSER_FETCH_SPEED_TIME:-10}
attempts=${DISPATCH_BROWSER_FETCH_ATTEMPTS:-8}

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
(umask 077 && printf 'Authorization: Bearer %s\n' "$GH_TOKEN" > "$work/auth")
mkdir -p "$out"
if [ -n "$(find "$out" -mindepth 1 -print -quit)" ]; then
  echo "::error::$out already holds files, and this read unzips only into an empty directory," \
    "so that no file another attempt left there mixes with the artifact's own"
  exit 1
fi

# TCP segments this network namespace has retransmitted so far, or `unknown` where /proc gives
# no count. A job in a container has a namespace of its own, so the count is the leg's.
retransmitted() {
  awk '$1 == "Tcp:" { if (!seen) { for (i = 2; i <= NF; i++) if ($i == "RetransSegs") at = i; seen = 1 }
         else if (at) { print $at; found = 1 } }
       END { if (!found) print "unknown" }' /proc/net/snmp 2>/dev/null || echo unknown
}

# The artifact actions/download-artifact reads under the name: the one with the highest id among
# the run's artifacts of that name. A re-run uploads the artifact again under the same name, and
# the first read, given a name and no run id, lists the run's artifacts of that name and takes
# the highest id (@actions/artifact's getArtifactInternal, "returning newest"); run 45306887784
# held three by its attempt 3. This read takes that same artifact, and its address, size and
# digest all come from that one selection. One read of the run's artifact list, with curl's own
# retries for a refused connection or a 5xx.
curl -sS --fail --connect-timeout 10 --max-time 30 --retry 3 --retry-all-errors \
  -H @"$work/auth" -H 'Accept: application/vnd.github+json' \
  -o "$work/artifacts.json" \
  "$api/repos/$repository/actions/runs/$run/artifacts?name=$name&per_page=100"
# With --id, the artifact of that id under that name, and never the highest id in its place. Each
# page of the list is read, since the id can be on any; an id the run does not hold under the name
# is refused, naming the ids it does hold there.
if [ "$by_id" = true ]; then
  total=$(jq '.total_count // 0' "$work/artifacts.json")
  pages=$(((total + 99) / 100))
  lists=("$work/artifacts.json")
  for page in $(seq 2 "$pages"); do
    curl -sS --fail --connect-timeout 10 --max-time 30 --retry 3 --retry-all-errors \
      -H @"$work/auth" -H 'Accept: application/vnd.github+json' \
      -o "$work/artifacts-$page.json" \
      "$api/repos/$repository/actions/runs/$run/artifacts?name=$name&per_page=100&page=$page"
    lists+=("$work/artifacts-$page.json")
  done
  jq -s '{artifacts: map(.artifacts[])}' "${lists[@]}" > "$work/listed.json"
  jq --arg name "$name" --arg id "$wanted" \
    'first(.artifacts[] | select(.name == $name and (.id | tostring) == $id)) // empty' \
    "$work/listed.json" > "$work/artifact.json"
  if [ ! -s "$work/artifact.json" ]; then
    ids=$(jq -r --arg name "$name" '[.artifacts[] | select(.name == $name) | .id | tostring] | join(", ")' \
      "$work/listed.json")
    echo "::error::run $run holds no artifact named $name with id $wanted${producer:+ (producer $producer)}," \
      "so nothing is read; the ids it holds under that name: ${ids:-none}"
    exit 1
  fi
else
  jq --arg name "$name" '[.artifacts[] | select(.name == $name)] | sort_by(.id) | last // empty' \
    "$work/artifacts.json" > "$work/artifact.json"
fi
if [ ! -s "$work/artifact.json" ]; then
  echo "::error::run $run holds no artifact named $name, so there is nothing to read again"
  exit 1
fi
id=$(jq -r '.id' "$work/artifact.json")
if [ "$(jq -r '.expired' "$work/artifact.json")" != false ]; then
  echo "::error::the artifact named $name in run $run, id $id, has expired, so there is nothing" \
    "to read"
  exit 1
fi
url=$(jq -r '.archive_download_url' "$work/artifact.json")
size=$(jq -r '.size_in_bytes' "$work/artifact.json")
digest=$(jq -r '.digest // ""' "$work/artifact.json")
if ! (LC_ALL=C && [[ $digest =~ ^sha256:[0-9a-f]{64}$ ]]); then
  echo "::error::the artifact named $name in run $run, id $id, carries no sha256 digest," \
    "so nothing could show that the bytes read are the bytes uploaded; it is not read"
  exit 1
fi
if [ "$by_id" = true ]; then
  echo "artifact $name, id $id, created_at $(jq -r '.created_at' "$work/artifact.json"): $size bytes," \
    "digest $digest"
else
  held=$(jq --arg name "$name" '[.artifacts[] | select(.name == $name)] | length' "$work/artifacts.json")
  echo "artifact $name, id $id, the highest of the $held the run holds under that name: $size bytes," \
    "digest $digest"
fi

zip="$work/$name.zip"
done=false
for attempt in $(seq 1 "$attempts"); do
  before=$(retransmitted)
  # --location follows the API's redirect to the blob's signed address; curl sends a header
  # given with -H to the host it was given for and to no other, so the token stays with the
  # API. --continue-at - starts where the file on disk ends, which is 0 on the first attempt.
  status=0
  curl -sS --fail --location --connect-timeout 10 \
    --speed-limit "$speed_limit" --speed-time "$speed_time" \
    --continue-at - -H @"$work/auth" \
    -w '%{http_code} %{size_download} %{speed_download} %{time_total}\n' \
    -o "$zip" "$url" > "$work/written" 2> "$work/error" || status=$?
  after=$(retransmitted)
  read -r code got speed took < "$work/written" || true
  have=$(stat -c %s "$zip" 2>/dev/null || echo 0)
  if [ "$before" = unknown ] || [ "$after" = unknown ]; then
    lost=unknown
  else
    lost=$((after - before))
  fi
  echo "attempt $attempt: curl exit $status, HTTP ${code:-none}, ${got:-0} bytes in ${took:-0} s" \
    "(${speed:-0} bytes/s), $have of $size bytes on disk, $lost TCP segments retransmitted" \
    "$(head -c 300 "$work/error" | tr '\n' ' ')"
  # curl's 33 is a server that answered a resumed read with the whole object rather than the
  # range asked for: what is on disk cannot be continued, so the next attempt starts from 0.
  if [ "$have" -gt "$size" ] || [ "$status" -eq 33 ]; then
    echo "attempt $attempt cannot be continued from byte $have; the next attempt starts again from byte 0"
    rm -f "$zip"
    continue
  fi
  [ "$have" -eq "$size" ] || continue
  if [ "sha256:$(sha256sum "$zip" | cut -d' ' -f1)" != "$digest" ]; then
    echo "attempt $attempt read all $size bytes, and their sha256 is not the artifact's $digest;" \
      "the next attempt starts again from byte 0"
    rm -f "$zip"
    continue
  fi
  done=true
  break
done
if [ "$done" != true ]; then
  echo "::error::the $name artifact was not read whole in $attempts attempts" \
    "($(stat -c %s "$zip" 2>/dev/null || echo 0) of $size bytes, each attempt's line above says" \
    "how it ended): a failed read of the run's artifact, not a failed browser row"
  exit 1
fi
unzip -q -o "$zip" -d "$out"
echo "unzipped $name into $out: $(find "$out" -type f | wc -l) files"
