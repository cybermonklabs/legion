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
# the next attempt at the byte the last one reached (curl's --range), on a new connection.
#
# Both of its reads go through retry_fetch, .github/scripts/ci-retry.sh, the one retry every
# download of this repository's CI goes through (dispatch://INFRA-1545, R2): the read of the
# run's artifact list, and the attempts at the zip. So the zip is read in at most five attempts,
# with the helper's waits of 10, 20, 40 and 80 s between them. Each attempt is one run of the
# `bash -c` text below, which holds one curl and no loop.
#
# Each attempt prints one line: curl's exit status, the HTTP status, the bytes it read and at
# what speed, the bytes on disk against the artifact's size, and the TCP segments this network
# namespace retransmitted during it (/proc/net/snmp), so a stalled read says whether the
# connection was silent or slow and whether packets were lost. The line goes to standard error,
# because retry_fetch withholds a failed attempt's standard output, and a failed attempt's line
# is the one a stalled read needs. The finished zip is held to the artifact's own sha256 digest
# before it is unzipped. An artifact whose record carries no sha256 digest is refused before any
# byte of it is read, since nothing could then show that the bytes read are the bytes uploaded;
# each of the 56 artifacts of run 46566060205, its binaries and its dashboard among them, carries
# one. An attempt that cannot be continued (a range answered with the whole object, curl's exit
# 33, or more bytes on disk than the artifact's size) and an attempt whose resumed zip fails the
# digest delete the zip, so the next attempt starts again from byte 0.
#
# AN ANSWER NO RETRY CHANGES ends a read at the attempt that got it (dispatch://INFRA-1545, R1):
# each read sets its own CI_RETRY_PERMANENT_ERROR, in place of retry_fetch's default. The list's
# is curl -f's 401, 404 or 410. Its 403, which GitHub's REST API also answers a rate limit with,
# is read by the list's own attempt, which writes the file CI_RETRY_PERMANENT_ANSWER names.
# The zip's reads this script's own attempt line, whose HTTP status is curl's `-w` and no
# server's text: a 401, 404 or 410 of the artifact's address, and an attempt that read the whole
# zip from byte 0 and found it of another sha256, which is one download. On either read a 403 is
# permanent unless gh-read.sh's shared header/message test names a rate limit. curl keeps the
# final headers and error body for that test; no error body reaches the log, the list's JSON or
# the zip. A rate-limit 403, a 5xx, a stall and a resumed zip that fails the digest are retried.
#
# Each step's `timeout-minutes` holds the ladders of both reads, and the step's own comment
# derives it. DISPATCH_BROWSER_FETCH_SPEED_LIMIT (1048576) and DISPATCH_BROWSER_FETCH_SPEED_TIME
# (10) are read for .github/scripts/dispatch-browser-fetch-binaries.test.sh, which runs them at a
# stand-in server's scale; the workflow sets neither.
#
# Every line this script prints goes to standard error, where it stays in order with the lines
# and the stop-commands blocks of retry_fetch (ci-retry.sh's header, its third stated limit).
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
    ".github/scripts/dispatch-browser-fetch-artifact.sh <out-dir> <artifact-name>" >&2
  exit 1
fi
out=$1
name=$2
# Matched in the C locale, where each range holds ASCII characters alone whatever locale the
# runner sets.
if ! (LC_ALL=C && [[ $name =~ ^[A-Za-z0-9_][A-Za-z0-9_-]*$ ]]); then
  echo "::error::dispatch-browser-fetch-artifact.sh reads an artifact whose name is ASCII letters," \
    "digits, '_' and '-' and does not start with '-', and was given $(printf '%q' "$name")" >&2
  exit 1
fi
api=${GITHUB_API_URL:?GITHUB_API_URL must name the REST API}
repository=${GITHUB_REPOSITORY:?GITHUB_REPOSITORY must name the repository as owner/repo}
run=${GITHUB_RUN_ID:?GITHUB_RUN_ID must name this run}
: "${GH_TOKEN:?GH_TOKEN must hold the token of this run, which reads its artifacts}"
speed_limit=${DISPATCH_BROWSER_FETCH_SPEED_LIMIT:-1048576}
speed_time=${DISPATCH_BROWSER_FETCH_SPEED_TIME:-10}

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/ci-retry.sh
. "$script_dir/ci-retry.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
(umask 077 && printf 'Authorization: Bearer %s\n' "$GH_TOKEN" > "$work/auth")
mkdir -p "$out"
if [ -n "$(find "$out" -mindepth 1 -print -quit)" ]; then
  echo "::error::$out already holds files, and this read unzips only into an empty directory," \
    "so that no file another attempt left there mixes with the artifact's own" >&2
  exit 1
fi

# TCP segments this network namespace has retransmitted so far, or `unknown` where /proc gives
# no count: an awk program over /proc/net/snmp, which each attempt runs before and after its
# curl. A job in a container has a namespace of its own, so the count is the leg's.
# shellcheck disable=SC2016 # awk's fields, not the shell's
retransmitted='$1 == "Tcp:" { if (!seen) { for (i = 2; i <= NF; i++) if ($i == "RetransSegs") at = i; seen = 1 }
    else if (at) { print $at; found = 1 } }
  END { if (!found) print "unknown" }'

# The headers of an answer's final response, with no carriage return: an awk program over curl's
# --dump-header file, which holds a block for each response curl read (a redirect, a proxy's
# CONNECT). Each read writes them under the HTTP status and the address it asked for, the answer
# format gh-read.sh's _gh_read_header and _gh_read_rate_limit read.
# shellcheck disable=SC2016 # awk's fields, not the shell's
final_headers='/^HTTP\// { headers = ""; next }
  { sub(/\r$/, ""); headers = headers $0 "\n" }
  END { printf "%s", headers }'

# The artifact actions/download-artifact reads under the name: the one with the highest id among
# the run's artifacts of that name. A re-run uploads the artifact again under the same name, and
# the first read, given a name and no run id, lists the run's artifacts of that name and takes
# the highest id (@actions/artifact's getArtifactInternal, "returning newest"); run 45306887784
# held three by its attempt 3. This read takes that same artifact, and its address, size and
# digest all come from that one selection. One read of the run's artifact list, at 30 s an
# attempt: .github/ci-budgets.md's Retries note gives that bound to a `gh api` read, and this is
# the same read of the same REST API.
# Each attempt is one run of the `bash -c` text below, which holds one curl and no loop. It gets
# the work directory, the list's address, the headers program above and gh-read.sh as $1 to $4.
# Only a successful answer's body becomes artifacts.json; --fail-with-body keeps an error body in
# a part file for the 403 test, never in the log or the JSON. curl's `-w` status goes to a file,
# so the text writes nothing on standard output. A 403 whose headers and message name no rate
# limit writes the file CI_RETRY_PERMANENT_ANSWER names, and retry_fetch ends the read at that
# attempt.
# shellcheck disable=SC2016 # the shell retry_fetch runs expands $1 to $4 and its own variables
CI_RETRY_PERMANENT_ERROR='^curl: \(22\) The requested URL returned error: (401|404|410)([^0-9]|$)' \
  CI_RETRY_PERMANENT_ANSWER="$work/list-permanent" \
  retry_fetch "run $run's list of artifacts named $name" 30 -- bash -c '
  : > "$1/list-part"
  status=0
  curl -sS --fail-with-body --connect-timeout 10 -H @"$1/auth" \
    -H "Accept: application/vnd.github+json" -w "%{http_code}\n" \
    --dump-header "$1/list-headers" -o "$1/list-part" "$2" > "$1/list-written" || status=$?
  read -r code < "$1/list-written" || code=
  if [ "$status" -eq 0 ]; then
    mv "$1/list-part" "$1/artifacts.json" || exit "$?"
  elif [ "$status" -eq 22 ] && [ "$code" = 403 ]; then
    { printf "%s\n%s\n" "$code" "$2"; awk "$3" "$1/list-headers"; } > "$1/list-answer"
    source "$4" || exit "$?"
    if ! _gh_read_rate_limit "$1/list-answer" "$1/list-part"; then
      echo "HTTP 403, and neither its headers nor its message name a rate limit" \
        > "$CI_RETRY_PERMANENT_ANSWER"
    fi
  fi
  exit "$status"
' list-attempt "$work" "$api/repos/$repository/actions/runs/$run/artifacts?name=$name&per_page=100" \
  "$final_headers" "$script_dir/gh-read.sh"
jq --arg name "$name" '[.artifacts[] | select(.name == $name)] | sort_by(.id) | last // empty' \
  "$work/artifacts.json" > "$work/artifact.json"
if [ ! -s "$work/artifact.json" ]; then
  echo "::error::run $run holds no artifact named $name, so there is nothing to read again" >&2
  exit 1
fi
held=$(jq --arg name "$name" '[.artifacts[] | select(.name == $name)] | length' "$work/artifacts.json")
id=$(jq -r '.id' "$work/artifact.json")
if [ "$(jq -r '.expired' "$work/artifact.json")" != false ]; then
  echo "::error::the newest artifact named $name in run $run, id $id, has expired, so there is" \
    "nothing to read again" >&2
  exit 1
fi
url=$(jq -r '.archive_download_url' "$work/artifact.json")
size=$(jq -r '.size_in_bytes' "$work/artifact.json")
digest=$(jq -r '.digest // ""' "$work/artifact.json")
if ! (LC_ALL=C && [[ $digest =~ ^sha256:[0-9a-f]{64}$ ]]); then
  echo "::error::the newest artifact named $name in run $run, id $id, carries no sha256 digest," \
    "so nothing could show that the bytes read are the bytes uploaded; it is not read" >&2
  exit 1
fi
echo "artifact $name, id $id, the highest of the $held the run holds under that name: $size bytes," \
  "digest $digest" >&2

# The attempts at the zip. retry_fetch runs the `bash -c` text below as its program, so the
# attempts are the helper's five and no more. The text gets the work directory, the zip's path,
# the artifact's address, size and digest, the two low-speed settings and the retransmission
# program above as $1 to $8, gh-read.sh as $9 and the headers program as ${10}. It counts its
# own attempt in $work/attempts, because retry_fetch tells its command nothing of which attempt
# it is. --location follows the API's redirect to the blob's signed address; curl sends a header
# given with -H to the host it was given for and to no other, so the token stays with the API.
# Each answer goes to a part file: --range asks for the bytes after the archive on disk, but,
# unlike --continue-at, does not replace a resumed HTTP error with curl's range-refusal 33
# before its body can be read. Only archive bytes (a 200 from byte 0 or a 206) join the zip;
# --fail-with-body keeps an error body separate for the 403 test, never in the log or archive.
# A resumed request answered 200 cannot be continued and the next attempt starts from byte 0.
# The text writes nothing on standard output: its line goes to standard error.
#
# THE BOUND, 150 s AN ATTEMPT, IS READ OFF THE BINARIES' SIZE. Their zip is about 107 MB. A read
# held just above the speed limit of 1 MiB a second, which the low-speed bound never ends, takes
# 107,000,000 / 1,048,576 = 102 s. curl opens two connections, to the API and then to the blob's
# host, and each may spend its 10 s connect timeout, so such a read takes 122 s at most. curl's
# own --max-time 140 ends the transfer above that, so an attempt that reaches it still prints its
# line and leaves its bytes on disk. retry_fetch's 150 s is the backstop 10 s above it, for the
# attempt's own work after curl, the digest of the zip and the second read of /proc, as
# dispatch-browser-run-reads.sh keeps its ladder's bound 10 s above its inner one. An attempt that
# either bound ends loses nothing, since the next attempt resumes at the byte it reached. The
# dashboard's zip is read with the same bound, which holds any zip up to the binaries' size.
printf '0' > "$work/attempts"
zip="$work/$name.zip"
zip_permanent='^attempt [0-9]+: curl exit 22, HTTP (401|404|410), |^attempt [0-9]+ read all [0-9]+ bytes from byte 0, and their sha256 is not the one the artifact names|^attempt [0-9]+: HTTP 403, and neither its headers nor its message name a rate limit$'
# shellcheck disable=SC2016 # the shell retry_fetch runs expands $1 to ${10} and its own variables
if ! CI_RETRY_PERMANENT_ERROR=$zip_permanent retry_fetch "the $name artifact" 150 -- bash -c '
  attempt=$(( $(cat "$1/attempts") + 1 ))
  printf "%s" "$attempt" > "$1/attempts"
  before=$(awk "$8" /proc/net/snmp 2> /dev/null) || before=unknown
  from=$(stat -c %s "$2" 2> /dev/null || echo 0)
  range=()
  [ "$from" -eq 0 ] || range=(--range "$from-")
  : > "$1/part"
  status=0
  curl -sS --fail-with-body --location --connect-timeout 10 --max-time 140 \
    --speed-limit "$6" --speed-time "$7" "${range[@]}" -H @"$1/auth" \
    -w "%{http_code} %{size_download} %{speed_download} %{time_total}\n" \
    --dump-header "$1/headers" -o "$1/part" "$3" > "$1/written" 2> "$1/error" || status=$?
  after=$(awk "$8" /proc/net/snmp 2> /dev/null) || after=unknown
  read -r code got speed took < "$1/written"
  {
    printf "%s\n%s\n" "${code:-none}" "$3"
    awk "${10}" "$1/headers"
  } > "$1/answer"
  source "$9" || exit "$?"
  continued=yes
  if [ "${code:-}" = 206 ]; then
    content_range=$(_gh_read_header content-range "$1/answer")
    if ! [[ $content_range =~ ^[Bb][Yy][Tt][Ee][Ss]\ ([0-9]+)-[0-9]+/([0-9]+|\*)$ ]] ||
      ! [ "${BASH_REMATCH[1]}" -eq "$from" ]; then
      continued=
      echo "attempt $attempt: HTTP 206 has no Content-Range starting at byte $from" >&2
    fi
  fi
  if [ -n "$continued" ] && { { [ "${code:-}" = 200 ] && [ "$from" -eq 0 ]; } || [ "${code:-}" = 206 ]; }; then
    if [ "$from" -eq 0 ]; then
      mv "$1/part" "$2" || exit "$?"
    else
      cat "$1/part" >> "$2" || exit "$?"
    fi
  fi
  have=$(stat -c %s "$2" 2> /dev/null || echo 0)
  lost=unknown
  [ "$before" = unknown ] || [ "$after" = unknown ] || lost=$((after - before))
  echo "attempt $attempt: curl exit $status, HTTP ${code:-none}, ${got:-0} bytes in ${took:-0} s" \
    "(${speed:-0} bytes/s), $have of $4 bytes on disk, $lost TCP segments retransmitted" \
    "$(head -c 300 "$1/error" | tr "\n" " ")" >&2
  if [ "${code:-}" = 403 ] && [ "$status" -eq 22 ]; then
    if ! _gh_read_rate_limit "$1/answer" "$1/part"; then
      echo "attempt $attempt: HTTP 403, and neither its headers nor its message name a rate limit" >&2
    fi
  fi
  failed=$status
  [ "$failed" -ne 0 ] || failed=1
  if [ "$have" -gt "$4" ] || [ "$status" -eq 33 ] || [ "${code:-}" = 416 ] ||
    [ -z "$continued" ] || { [ "$from" -gt 0 ] && [ "${code:-}" = 200 ]; }; then
    echo "attempt $attempt cannot be continued from byte $have;" \
      "the next attempt starts again from byte 0" >&2
    rm -f "$2"
    exit "$failed"
  fi
  [ "$have" -eq "$4" ] || exit "$failed"
  if [ "sha256:$(sha256sum "$2" | cut -d " " -f 1)" != "$5" ]; then
    rm -f "$2"
    if [ "$from" -eq 0 ]; then
      echo "attempt $attempt read all $4 bytes from byte 0, and their sha256 is not the one the" \
        "artifact names, $5: the artifact serves other bytes, so no attempt follows" >&2
    else
      echo "attempt $attempt read all $4 bytes, and their sha256 is not the one the artifact" \
        "names, $5; the next attempt starts again from byte 0" >&2
    fi
    exit 1
  fi
' fetch-attempt "$work" "$zip" "$url" "$size" "$digest" "$speed_limit" "$speed_time" \
  "$retransmitted" "$script_dir/gh-read.sh" "$final_headers"; then
  echo "::error::the $name artifact was not read whole in $(cat "$work/attempts") attempts" \
    "($(stat -c %s "$zip" 2> /dev/null || echo 0) of $size bytes on disk, each attempt's line" \
    "above says how it ended): a failed read of the run's artifact, not a failed browser row" >&2
  exit 1
fi
unzip -q -o "$zip" -d "$out"
echo "unzipped $name into $out: $(find "$out" -type f | wc -l) files" >&2
