#!/usr/bin/env bash
# Download an artifact by exact id for .github/actions/dispatch-browser-builds/action.yml
# (binaries, dashboard and shared placement) and dispatch-browser-leg-check.sh rows (row lists).
#
#   GH_TOKEN=<token> dispatch-browser-fetch-artifact.sh <out-dir> <artifact-name> <artifact-id>
#
# The caller selects the id from a jobs/artifacts snapshot. This script reads that id's REST
# metadata and requires its name and run identity to match. It refuses expired artifacts and
# metadata without a sha256 digest. <out-dir> must be absent or empty; the verified zip is
# extracted there. The exact name must use ASCII letters, digits, `_` and `-`, starting with
# a letter, digit or `_`, because it also names the scratch zip.
#
# GH_TOKEN reaches curl through a mode-0600 header file, never an argument. The runner supplies
# GITHUB_API_URL, GITHUB_REPOSITORY and GITHUB_RUN_ID. Each byte read follows the metadata's
# archive_download_url. A connection below DISPATCH_BROWSER_FETCH_SPEED_LIMIT bytes/s for
# DISPATCH_BROWSER_FETCH_SPEED_TIME seconds is ended; the next attempt resumes at the byte
# reached on a new connection. Each attempt logs curl/HTTP status, bytes, speed, elapsed time
# and retransmitted TCP segments. Extraction requires the metadata's size and sha256 digest.
#
# Each caller bounds the whole read externally: the builds action wraps each download in
# `timeout --kill-after=5 115` (115 s plus a 5 s kill grace), and `dispatch-browser-leg-check.sh
# rows` runs its fetches concurrently under its 15-minute step `timeout-minutes` guard.
# DISPATCH_BROWSER_FETCH_ATTEMPTS (8), DISPATCH_BROWSER_FETCH_SPEED_LIMIT (1048576) and
# DISPATCH_BROWSER_FETCH_SPEED_TIME (10) are overridden only by the stand-in server harness,
# dispatch-browser-fetch-binaries.test.sh.
set -euo pipefail

if [ "$#" -ne 3 ]; then
  echo "::error::dispatch-browser-fetch-artifact.sh takes the directory to unzip into, the artifact's exact name and its id"
  exit 1
fi
out=$1
name=$2
selected_id=$3
if ! [[ $selected_id =~ ^[1-9][0-9]*$ ]]; then
  echo "::error::artifact id is not a positive whole number: $(printf '%q' "$selected_id")"
  exit 1
fi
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

# The caller's selected id is authoritative, even when another artifact has a higher id.
curl -sS --fail --connect-timeout 10 --max-time 30 --retry 3 --retry-all-errors \
  -H @"$work/auth" -H 'Accept: application/vnd.github+json' \
  -o "$work/artifact.json" "$api/repos/$repository/actions/artifacts/$selected_id"
if ! jq -e --arg name "$name" --argjson id "$selected_id" --arg run "$run" \
  '.id == $id and .name == $name and (.workflow_run == null or (.workflow_run.id | tostring) == $run)' \
  "$work/artifact.json" > /dev/null; then
  echo "::error::artifact $selected_id is not the selected artifact named $name for run $run"
  exit 1
fi
id=$(jq -r '.id' "$work/artifact.json")
if [ "$(jq -r '.expired' "$work/artifact.json")" != false ]; then
  echo "::error::artifact $name in run $run, id $id, has expired, so there is nothing to read"
  exit 1
fi
url=$(jq -r '.archive_download_url' "$work/artifact.json")
size=$(jq -r '.size_in_bytes' "$work/artifact.json")
digest=$(jq -r '.digest // ""' "$work/artifact.json")
if ! (LC_ALL=C && [[ $digest =~ ^sha256:[0-9a-f]{64}$ ]]); then
  echo "::error::artifact $name in run $run, id $id, carries no sha256 digest," \
    "so nothing could show that the bytes read are the bytes uploaded; it is not read"
  exit 1
fi
echo "artifact $name, selected id $id: $size bytes, digest $digest"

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
