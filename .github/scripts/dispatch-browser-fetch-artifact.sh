#!/usr/bin/env bash
# The second read of an artifact a job of .github/workflows/dispatch-browser.yaml downloads from
# its own run, run when actions/download-artifact's first read of it did not complete within its
# step's limit. Two artifacts are read this way: the binaries the shard and alone jobs run, and
# the dashboard (packages/dispatch/web/dist) the dashboard job builds once per workflow call,
# which the shard, alone, two-process, embedder and visual jobs serve.
#
# Who runs it, and what it takes:
#
#   GH_TOKEN=<token> .github/scripts/dispatch-browser-fetch-artifact.sh <out-dir> <artifact-name>
#
# <out-dir> is the directory the artifact's files are unzipped into, which the step after it
# places where the job reads them. It must be absent or empty, so that no file another attempt
# left there mixes with the artifact's own: one that holds anything is refused before any
# request. <artifact-name> is the artifact's exact name, as the job that uploads it names it:
# `${{ inputs.job }}-binaries` or `${{ inputs.job }}-dashboard`, `${{ inputs.job }}` being the id
# of the job that calls the workflow. Each caller reads its own artifact, even when several
# callers share a run. The name goes into the artifact list's query and into a file name, so
# only a name of ASCII letters, digits, `_` and `-` that does not start with `-` is read.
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
# three names are read for .github/scripts/dispatch-browser-fetch-binaries.test.sh, which runs
# them at a stand-in server's scale; the workflow sets none of them.
#
# Run from anywhere: .github/scripts/dispatch-browser-fetch-artifact.sh <out-dir> <artifact-name>
# CI runs it in dispatch-browser.yaml at the step "Download the binaries again, after a first
# attempt that did not complete" of the shard and alone jobs, and at the step "Download the
# dashboard again, after a first attempt that did not complete" of each job that serves the
# dashboard; its tests (dispatch-browser-fetch-binaries.test.sh) run in ci.yaml's test job.
set -euo pipefail

if [ "$#" -ne 2 ]; then
  echo "::error::dispatch-browser-fetch-artifact.sh takes the directory to unzip into and the" \
    "artifact's exact name, and was given $# argument(s):" \
    ".github/scripts/dispatch-browser-fetch-artifact.sh <out-dir> <artifact-name>"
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
# digest all come from that one selection. One read of the run's artifact list, under the curl rule
# written above `.github/scripts/ci-tools.sh#ci_tools_curl`: no --fail, and --retry 7
# --retry-all-errors --retry-max-time 120; a 5xx curl does not repeat (501, 505, ...) is tried
# again here within the same 120-s window; any other status, a permanent 4xx after its one request
# among them, prints the line curl's --fail prints for it and returns 22.
fetch_list() {
  local url=$1 dest=$2
  local window=120 waits=(5 10 20 40) retry=0 elapsed=0 wait before status code
  while :; do
    before=$SECONDS
    status=0
    code=$(curl -sS --connect-timeout 10 --max-time 30 --retry 7 --retry-all-errors \
      --retry-max-time "$((window - elapsed))" -w '%{http_code}' \
      -H @"$work/auth" -H 'Accept: application/vnd.github+json' \
      -o "$dest" "$url") || status=$?
    elapsed=$((elapsed + SECONDS - before))
    if [ "$status" -ne 0 ]; then
      rm -f -- "$dest"
      return "$status"
    fi
    case $code in
      2??) return 0 ;;
      408 | 429 | 500 | 502 | 503 | 504) ;;
      5??)
        wait=${waits[retry]:-${waits[-1]}}
        retry=$((retry + 1))
        if [ $((elapsed + wait)) -lt "$window" ]; then
          rm -f -- "$dest"
          sleep "$wait"
          elapsed=$((elapsed + wait))
          continue
        fi
        ;;
    esac
    rm -f -- "$dest"
    printf 'curl: (22) The requested URL returned error: %s\n' "$code" >&2
    return 22
  done
}
fetch_list "$api/repos/$repository/actions/runs/$run/artifacts?name=$name&per_page=100" "$work/artifacts.json"
jq --arg name "$name" '[.artifacts[] | select(.name == $name)] | sort_by(.id) | last // empty' \
  "$work/artifacts.json" > "$work/artifact.json"
if [ ! -s "$work/artifact.json" ]; then
  echo "::error::run $run holds no artifact named $name, so there is nothing to read again"
  exit 1
fi
held=$(jq --arg name "$name" '[.artifacts[] | select(.name == $name)] | length' "$work/artifacts.json")
id=$(jq -r '.id' "$work/artifact.json")
if [ "$(jq -r '.expired' "$work/artifact.json")" != false ]; then
  echo "::error::the newest artifact named $name in run $run, id $id, has expired, so there is" \
    "nothing to read again"
  exit 1
fi
url=$(jq -r '.archive_download_url' "$work/artifact.json")
size=$(jq -r '.size_in_bytes' "$work/artifact.json")
digest=$(jq -r '.digest // ""' "$work/artifact.json")
if ! (LC_ALL=C && [[ $digest =~ ^sha256:[0-9a-f]{64}$ ]]); then
  echo "::error::the newest artifact named $name in run $run, id $id, carries no sha256 digest," \
    "so nothing could show that the bytes read are the bytes uploaded; it is not read"
  exit 1
fi
echo "artifact $name, id $id, the highest of the $held the run holds under that name: $size bytes," \
  "digest $digest"

zip="$work/$name.zip"
done=false
http_waits=(5 10 20 40)
http_retries=0
http_started=$SECONDS
for attempt in $(seq 1 "$attempts"); do
  before=$(retransmitted)
  before_size=$(stat -c %s "$zip" 2>/dev/null || echo 0)
  # --location follows the API's redirect to the blob's signed address; curl sends a header
  # given with -H to the host it was given for and to no other, so the token stays with the
  # API. --continue-at - starts where the file on disk ends, which is 0 on the first attempt.
  # No --fail: permanent 4xx stops after one attempt below, while 416 on an already-whole file
  # falls through to the size and digest checks, and any non-2xx bytes written are truncated back
  # to before_size so a resumable zip is never corrupted by an error body.
  status=0
  curl -sS --location --connect-timeout 10 \
    --speed-limit "$speed_limit" --speed-time "$speed_time" \
    --continue-at - -H @"$work/auth" \
    -w '%{http_code} %{size_download} %{speed_download} %{time_total}\n' \
    -o "$zip" "$url" > "$work/written" 2> "$work/error" || status=$?
  after=$(retransmitted)
  read -r code got speed took < "$work/written" || true
  case ${code:-} in
    200 | 206 | '') ;;
    *)
      if [ -f "$zip" ]; then
        if [ "$before_size" -eq 0 ]; then
          rm -f "$zip"
        else
          truncate -s "$before_size" "$zip"
        fi
      fi
      ;;
  esac
  have=$(stat -c %s "$zip" 2>/dev/null || echo 0)
  if [ "$before" = unknown ] || [ "$after" = unknown ]; then
    lost=unknown
  else
    lost=$((after - before))
  fi
  echo "attempt $attempt: curl exit $status, HTTP ${code:-none}, ${got:-0} bytes in ${took:-0} s" \
    "(${speed:-0} bytes/s), $have of $size bytes on disk, $lost TCP segments retransmitted" \
    "$(head -c 300 "$work/error" | tr '\n' ' ')"
  # A 408, a 429, a 5xx, or no HTTP answer at all (000: a connection refused, reset or never
  # answered) is waited out with growing waits while 120 s have not passed since the first
  # attempt; once they have, or at the last attempt, the attempts end on that answer. A 4xx other
  # than those ends them at once, except a 416 to a resume of a file already whole, which the size
  # and digest checks below judge.
  case ${code:-} in
    408 | 429 | 5?? | 000)
      wait=${http_waits[http_retries]:-${http_waits[-1]}}
      http_retries=$((http_retries + 1))
      if [ "$attempt" -lt "$attempts" ] && [ $((SECONDS - http_started + wait)) -lt 120 ]; then
        sleep "$wait"
        continue
      fi
      break
      ;;
    416)
      if [ "$have" -lt "$size" ]; then
        echo "::error::attempt $attempt answered HTTP 416 with $have of $size bytes on disk; refusing"
        rm -f "$zip"
        exit 1
      fi
      ;;
    4??)
      echo "::error::attempt $attempt answered HTTP $code, which a retry cannot change; refusing"
      rm -f "$zip"
      exit 1
      ;;
  esac
  # curl's 33 is a server that answered a resumed read with the whole object rather than the
  # range asked for: what is on disk cannot be continued, so the next attempt starts from 0.
  if [ "$have" -gt "$size" ] || [ "$status" -eq 33 ]; then
    echo "attempt $attempt cannot be continued from byte $have; the next attempt starts again from byte 0"
    rm -f "$zip"
    continue
  fi
  [ "$have" -eq "$size" ] || continue
  if [ "sha256:$(sha256sum "$zip" | cut -d' ' -f1)" != "$digest" ]; then
    echo "::error::attempt $attempt read all $size bytes, and their sha256 is not the artifact's $digest;" \
      "refusing without downloading again"
    rm -f "$zip"
    exit 1
  fi
  done=true
  break
done
if [ "$done" != true ]; then
  echo "::error::the $name artifact was not read whole in $attempt attempts" \
    "($(stat -c %s "$zip" 2>/dev/null || echo 0) of $size bytes, the last answered HTTP ${code:-none};" \
    "each attempt's line above says how it ended): a failed read of the run's artifact, not a" \
    "failed browser row"
  exit 1
fi
unzip -q -o "$zip" -d "$out"
echo "unzipped $name into $out: $(find "$out" -type f | wc -l) files"
