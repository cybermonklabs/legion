#!/usr/bin/env bash
# The browser legs' and exempt report jobs' reads of their own run.
# jobs <out-file> <caller>: this attempt's jobs, with status/start provenance and leg identity.
# artifacts <out-file> <caller>: all attempts' blob/rows artifacts, with creation provenance.
# blobs-refused: explain a failed download without claiming that a browser row failed.
#
# Jobs use the attempt endpoint, not filter=all or latest: carried jobs keep their original
# started_at, and a concurrently started rerun must not move this report to another attempt.
# Thirty jobs per page avoids the jobs API's slow large-page responses. Both list modes read
# every page through gh-read.sh's ladder, with each complete paginated attempt bounded at 30 s.
# The last attempt's own status/stderr decides the diagnostic; earlier differing failures are
# named separately. GH_TOKEN is environment only, never a command-line argument.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/gh-read.sh"

usage() {
  echo "::error::dispatch-browser-run-reads.sh takes a mode and its arguments:" \
    ".github/scripts/dispatch-browser-run-reads.sh jobs <out-file> <job>, which writes this" \
    "run's attempt's jobs under the caller <job>, or artifacts <out-file> <job>, which writes" \
    "that caller's blob and rows artifacts, or blobs-refused, which prints the line for a blob" \
    "download that could not be completed. It was given: $*"
  exit 1
}

need() {
  local input
  for input in "$@"; do
    if [ -z "${!input:-}" ]; then
      echo "::error::dispatch-browser-run-reads.sh needs $input in its environment"
      exit 1
    fi
  done
}

describe_attempt() {
  local dir=$1 attempt=$2 attempt_status http
  attempt_status=$(cat "$dir/status.$attempt" 2>/dev/null || true)
  if [ "$attempt_status" = 124 ]; then
    echo "stopped at its 30 s bound"
    return
  fi
  http=$(grep -o 'HTTP [0-9][0-9][0-9]' "$dir/stderr.$attempt" 2>/dev/null | tail -n 1 || true)
  if [ -n "$http" ]; then
    echo "answered $http"
  elif [ -n "$attempt_status" ]; then
    echo "exited $attempt_status, printing no HTTP status"
  else
    echo "left no exit status on record, printing no HTTP status"
  fi
}

read_pages() {
  local dir=$1 route=$2 unread=$3 api=$4 read_status attempts deciding earlier what n
  printf '0' > "$dir/attempts"
  set +e
  gh_read bash -c '
    attempt=$(( $(cat "$1/attempts") + 1 ))
    printf "%s" "$attempt" > "$1/attempts"
    timeout 30 gh api --paginate --slurp "$2" 2> "$1/stderr.$attempt"
    status=$?
    printf "%s" "$status" > "$1/status.$attempt"
    cat "$1/stderr.$attempt" >&2
    exit "$status"
  ' bash "$dir" "$route" > "$dir/pages"
  read_status=$?
  set -e
  [ "$read_status" -ne 0 ] || return 0
  attempts=$(cat "$dir/attempts")
  deciding=$(describe_attempt "$dir" "$attempts")
  earlier=""
  for ((n = 1; n < attempts; n++)); do
    what=$(describe_attempt "$dir" "$n")
    if [ "$what" != "$deciding" ]; then
      if [ -z "$earlier" ]; then
        earlier="where attempt $n $what"
      else
        earlier="$earlier and attempt $n $what"
      fi
    fi
  done
  [ -z "$earlier" ] || earlier=", $earlier"
  echo "::error::$unread: of GET $route, attempt $attempts, which decided the failure," \
    "$deciding$earlier; the ladder made $attempts attempts, all on run attempt" \
    "$GITHUB_RUN_ATTEMPT. This error is a failed read of the $api API, not a failed browser" \
    "row. Re-running this job reads the list again."
  exit 1
}

[ "$#" -ge 1 ] || usage "$@"
case "$1" in
  jobs | artifacts)
    mode=$1
    [ "$#" -eq 3 ] && [ -n "$3" ] || usage "$@"
    out_file=$2 caller=$3
    need GH_TOKEN GITHUB_REPOSITORY GITHUB_RUN_ID GITHUB_RUN_ATTEMPT
    scratch=$(mktemp -d)
    trap 'rm -rf "$scratch"' EXIT
    route="repos/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID"
    if [ "$mode" = jobs ]; then
      route="$route/attempts/$GITHUB_RUN_ATTEMPT/jobs?per_page=30"
      read_pages "$scratch" "$route" \
        "this run's jobs could not be read, so the legs this lane owed are unknown" jobs
      # Match complete caller segments, under at most one outer caller's name, and complete job
      # suffixes. Keep only the latest execution of each leg/job name.
      # A matrix job GitHub skipped before expanding its matrix, as it skips the full caller's
      # shard job on a pull request by that job's own `if:`, is listed once under its unexpanded
      # name, `shard-share (${{ matrix.shard }})` or `alone-share (${{ matrix.project }})`, and no
      # leg of it is listed. Such a record is kept, whatever its conclusion, with the matrix job's
      # base name, `shard` or `alone`, as its leg: it stands for every leg of that matrix.
      jq --arg caller "$caller" '
        def after_caller: split(" / ") as $segments | (0, 1) as $at
          | select($segments[$at] == $caller) | $segments[$at + 1:] | join(" / ");
        def unexpanded: {"shard-share (${{ matrix.shard }})": "shard",
          "alone-share (${{ matrix.project }})": "alone"};
        [.[].jobs[]
          | first(.name | after_caller
              | select(test("^(binaries|dashboard|multiprocess|embedder|ask-card|visual|shard-share \\([0-9]+\\)|alone-share \\([^)]*\\))$")
                or unexpanded[.] != null)) as $job
          | {id, name, status, conclusion, started_at, created_at,
              leg: (unexpanded[$job]
                // ($job | capture("^shard-share \\((?<n>[0-9]+)\\)$") | "shard-\(.n)")
                // ($job | capture("^alone-share \\((?<p>[^)]*)\\)$") | "alone-\(.p)")
                // null)}]
        | to_entries | group_by(.value.name)
        | map(max_by([.value.started_at // .value.created_at // "", .value.created_at // "", .value.id]))
        | sort_by(.key)
        | map(.value | {id, name, status, conclusion, started_at, leg})' \
        "$scratch/pages" > "$out_file"
    else
      route="$route/artifacts?per_page=100"
      read_pages "$scratch" "$route" "this run's artifacts could not be read" artifacts
      jq --arg caller "$caller" '[.[].artifacts[]
        | select(.name | startswith($caller + "-blob-") or startswith($caller + "-rows-"))
        | {id, name, created_at, expired}]' "$scratch/pages" > "$out_file"
    fi
    ;;
  blobs-refused)
    [ "$#" -eq 1 ] || usage "$@"
    need GITHUB_RUN_ATTEMPT
    echo "::error::the legs' blob report artifacts could not be downloaded: the step" \
      "\"Download every leg's blob report\" failed on run attempt $GITHUB_RUN_ATTEMPT, and" \
      "that step's own error line in this job's log says why. This error is a failed read of the" \
      "run's artifacts, not a failed browser row."
    ;;
  *) usage "$@" ;;
esac
