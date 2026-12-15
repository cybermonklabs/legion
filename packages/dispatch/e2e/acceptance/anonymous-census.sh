#!/usr/bin/env bash
# The census of what a Dispatch deployment answers a caller with no credential: every path the
# server mounts outside its route table, and every row the table marks public, asked once with no
# cookie and no token. The server's own test of the same paths
# (packages/envoy/internal/dispatch/routes/mounted_paths_test.go, the census test) holds each to
# the status a test router gives; this script reads a deployment, whose sign-in issuer, dashboard
# build and front door differ, so it holds each answer to a rule instead:
#   a refusal       any 4xx, or 501 or 503, which the server writes for what it does not serve;
#   a redirect      any 3xx, which carries no data;
#   the shell       a 2xx whose body is, byte for byte, what the deployment answers a path it routes
#                   nowhere (the dashboard's page, which every browser route serves);
#   a public row    a 2xx to a row the deployment's own index, GET /api/v1 or GET /api/v2, marks
#                   `"auth": "public"`: the route index, its schemas, the OpenAPI document;
#   a process probe a 2xx from GET /healthz, /livez or /metrics, which report on the process and
#                   label no project, issue or person; a front door that keeps /metrics from the
#                   internet shows here as that path's refusal.
# Any other 2xx is a FAIL: the deployment answered a caller with no credential, outside every
# class above. Another 5xx, no answer, or a 2xx whose body did not arrive whole is UNKNOWN for that
# path: it showed nothing either way.
#
# Its paths are every routing.Mount row, as `envoy-dispatch mounted-paths` prints them (a row with
# no method is asked with GET, and each `{wildcard}` is filled with `x`), and every public row of
# both indexes: the census test's paths, and the process's own /healthz, /livez and /metrics, which
# that test's router does not serve. Both index reads are themselves requests with no credential.
# Each "METHOD PATH" is asked once.
#
# Usage: anonymous-census.sh <origin>
#   <origin>              https://<host>[:<port>]; http:// only to 127.0.0.1, localhost or [::1],
#                         for a local stack.
#   CENSUS_MOUNTED_PATHS  a file holding the output of `envoy-dispatch mounted-paths` of the
#                         release the deployment runs. Unset, the script runs `envoy-dispatch
#                         mounted-paths` itself, where envoy-dispatch is on PATH (as in the
#                         server's own image).
#   CENSUS_CALL_SECONDS   how long one request may take, 1 to 300 (default 20).
# It needs bash 3.2 or later, curl, jq, mktemp, sort, and sha256sum or shasum.
#
# It prints a line about each source, then a line per path, and after /healthz's line
# `healthz commit <commit>, signin <true|false>` where it answered JSON:
#   ok       <METHOD> <path>: <status>, <class>
#   FAIL     <METHOD> <path>: <status> <content type>, ...
#   UNKNOWN  <METHOD> <path>: no answer (curl exit <n>), or a 5xx that is no refusal
# A 2xx names its body by the first 12 digits of its SHA-256, and a redirect its target by its path
# (by origin and path where it leaves the deployment), never its query, so two runs of one release,
# at a private origin and a public one, print alike. Then the verdict:
#   PASS     exit 0: every path answered, and every answer is one of the classes above.
#   FAIL     exit 1: a path answered a 2xx outside them, whatever else the run could not read.
#   UNKNOWN  exit 2: no origin, a tool missing, the mounts or an index unreadable, or a path that
#            gave no answer a rule reads.

# A shell other than bash stops here, before it reads a line it would take another way.
if [ -z "${BASH_VERSION:-}" ]; then
  echo "UNKNOWN: anonymous-census.sh needs bash"
  exit 2
fi
set -u
LC_ALL=C
export LC_ALL

# census_judge STATUS CLASS: the rule above, for one answer. CLASS is what the run knows of the
# path and its body: `public`, `probe`, `shell`, `cut` (a body that did not arrive whole, so it
# cannot be told from the shell) or `other`. It prints the verdict word and why, split by a tab.
census_judge() {
  case $1 in
    2[0-9][0-9])
      case $2 in
        public) printf 'ok\t%s, a public row of the route index\n' "$1" ;;
        probe) printf 'ok\t%s, a process probe\n' "$1" ;;
        shell) printf 'ok\t%s, the static shell\n' "$1" ;;
        cut) printf 'UNKNOWN\t%s, its body cut short\n' "$1" ;;
        *) printf 'FAIL\t%s to a caller with no credential, and it is no public row, process probe or the static shell\n' "$1" ;;
      esac
      ;;
    3[0-9][0-9]) printf 'ok\t%s, a redirect\n' "$1" ;;
    4[0-9][0-9]) printf 'ok\t%s, refused\n' "$1" ;;
    501 | 503) printf 'ok\t%s, not served here\n' "$1" ;;
    000) printf 'UNKNOWN\tno answer\n' ;;
    *) printf 'UNKNOWN\t%s, which is no refusal\n' "$1" ;;
  esac
}

# census_unknown MESSAGE: the verdict of a run that cannot go on.
census_unknown() {
  printf 'UNKNOWN: %s\n' "$1"
  exit 2
}

# census_sha256: the first 12 hex digits of the SHA-256 of stdin.
census_sha256() {
  local digest
  if command -v sha256sum >/dev/null 2>&1; then
    digest=$(sha256sum)
  else
    digest=$(shasum -a 256)
  fi
  printf '%s' "${digest:0:12}"
}

# census_ask METHOD PATH: one request with no credential, its body in $work/body and its headers
# in $work/headers. It sets `status` (000 where none came), `ctype` and `curl_exit`. curl reads no
# ~/.curlrc (-q), uses no proxy, sends the path as written, and stops a body at 64 MiB, above the
# OpenAPI document's size, so no answer fills the disk.
census_ask() {
  local written
  curl_exit=0
  written=$(curl -q -sS --noproxy '*' -g --path-as-is -X "$1" -o "$work/body" -D "$work/headers" \
    -w '%{http_code} %{content_type}' --connect-timeout 5 --max-time "$call_seconds" \
    --max-filesize 67108864 "$origin$2" </dev/null 2>"$work/curl-error") || curl_exit=$?
  status=${written%% *}
  ctype=${written#* }
  [ -n "$status" ] || status=000
  [ "$ctype" != "$written" ] || ctype=''
}

# census_location: where the last redirect in $work/headers points, by origin and path alone.
census_location() {
  local target
  target=$(tr -d '\r' <"$work/headers" | awk 'tolower($1) == "location:" { $1 = ""; sub(/^ /, ""); target = $0 } END { print target }')
  target=${target%%\?*}
  target=${target%%#*}
  case $target in
    "$origin"/*) target=${target#"$origin"} ;;
  esac
  printf '%s' "${target:-no Location}"
}

census_main() {
  local source mounts paths line method path class verdict why digest shell_digest='' shell_path
  local asked=0 failed=0 unread=0 first_failed='' first_unread='' code index
  origin=${1:-}
  origin=${origin%/}
  case $origin in
    '') census_unknown 'no origin: anonymous-census.sh <origin>, https://<host>[:<port>]' ;;
    https://*) authority=${origin#https://} ;;
    http://127.0.0.1:* | http://localhost:* | 'http://[::1]:'*) authority=${origin#http://} ;;
    *) census_unknown "the origin must be https://<host>[:<port>], or http:// to 127.0.0.1, localhost or [::1]: $origin" ;;
  esac
  case $authority in
    '' | *[!]A-Za-z0-9.:[-]*) census_unknown "the origin must be an origin alone, with no path, query or user: $origin" ;;
  esac
  call_seconds=${CENSUS_CALL_SECONDS:-20}
  case $call_seconds in
    '' | *[!0-9]* | 0*) census_unknown "CENSUS_CALL_SECONDS must be a whole number of seconds from 1 to 300: $call_seconds" ;;
  esac
  [ "$call_seconds" -le 300 ] || census_unknown "CENSUS_CALL_SECONDS must be a whole number of seconds from 1 to 300: $call_seconds"
  for tool in curl jq mktemp sort awk tr; do
    command -v "$tool" >/dev/null 2>&1 || census_unknown "$tool is not on PATH"
  done
  command -v sha256sum >/dev/null 2>&1 || command -v shasum >/dev/null 2>&1 ||
    census_unknown 'neither sha256sum nor shasum is on PATH'

  work=$(mktemp -d "${TMPDIR:-/tmp}/anonymous-census.XXXXXXXX") || census_unknown 'mktemp could not make the run directory'
  trap 'rm -rf "$work"' EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM

  if [ -n "${CENSUS_MOUNTED_PATHS:-}" ]; then
    source="the file CENSUS_MOUNTED_PATHS names"
    cp "$CENSUS_MOUNTED_PATHS" "$work/mounts.json" 2>/dev/null ||
      census_unknown "CENSUS_MOUNTED_PATHS names $CENSUS_MOUNTED_PATHS, which could not be read"
  elif command -v envoy-dispatch >/dev/null 2>&1; then
    source='envoy-dispatch mounted-paths'
    envoy-dispatch mounted-paths >"$work/mounts.json" 2>"$work/mounts-error" </dev/null ||
      census_unknown "envoy-dispatch mounted-paths failed: $(head -c 300 "$work/mounts-error")"
  else
    census_unknown "no mounts to ask: set CENSUS_MOUNTED_PATHS to the output of 'envoy-dispatch mounted-paths' of the release the deployment runs, or put envoy-dispatch on PATH"
  fi
  mounts=$(jq -r '.paths[] | select((.pattern | type) == "string" and (.pattern | startswith("/"))) |
    "\(if (.method // "") == "" then "GET" else .method end) \(.pattern | gsub("\\{[^}/]*\\}"; "x"))"' \
    "$work/mounts.json" 2>/dev/null) || mounts=''
  [ -n "$mounts" ] || census_unknown "$source gave no mounted path: no JSON with a .paths list of patterns"
  printf '%s\n' "$mounts" >"$work/paths"
  printf 'census  %s, %s\n' "$origin" "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  printf 'mounts  %s rows from %s\n' "$(printf '%s\n' "$mounts" | wc -l | tr -d ' ')" "$source"

  : >"$work/public"
  for index in /api/v1 /api/v2; do
    census_ask GET "$index"
    [ "$status" = 200 ] ||
      census_unknown "GET $index with no credential answered $status, so its public rows cannot be read"
    jq -r '(.routes // .items // empty)[] | select(.auth == "public") |
      "\(.method) \(.path | gsub("\\{[^}/]*\\}"; "x"))"' "$work/body" >>"$work/public" 2>/dev/null ||
      census_unknown "GET $index answered no route index"
  done
  [ -s "$work/public" ] || census_unknown 'neither index marks a row public, which the server always does for the indexes themselves'
  printf 'index   %s public rows of GET /api/v1 and GET /api/v2\n' "$(sort -u "$work/public" | wc -l | tr -d ' ')"
  cat "$work/public" >>"$work/paths"

  # What the deployment answers a path it routes nowhere: the dashboard's page where it serves
  # one, which every browser route answers alike. The path is fixed, so two runs print alike.
  shell_path=/anonymous-census-routes-nothing
  census_ask GET "$shell_path"
  case $status in
    2[0-9][0-9])
      [ "$curl_exit" = 0 ] ||
        census_unknown "GET $shell_path answered $status and its body was cut short (curl exit $curl_exit), so the static shell cannot be told"
      shell_digest=$(census_sha256 <"$work/body")
      printf 'shell   GET %s: %s %s, sha256 %s\n' "$shell_path" "$status" "${ctype:-no type}" "$shell_digest"
      ;;
    *) printf 'shell   GET %s: %s, so no 2xx is the static shell\n' "$shell_path" "$status" ;;
  esac

  paths=$(sort -u "$work/paths")
  while IFS=' ' read -r method path; do
    [ -n "$method" ] || continue
    asked=$((asked + 1))
    census_ask "$method" "$path"
    class=other
    if grep -q -x -F -e "$method $path" "$work/public"; then
      class=public
    elif [ "$method" = GET ] && { [ "$path" = /healthz ] || [ "$path" = /livez ] || [ "$path" = /metrics ]; }; then
      class=probe
    fi
    digest=''
    case $status in
      2[0-9][0-9])
        digest=$(census_sha256 <"$work/body")
        if [ "$curl_exit" != 0 ]; then
          class='cut'
        elif [ "$class" = other ] && [ -n "$shell_digest" ] && [ "$digest" = "$shell_digest" ]; then
          class=shell
        fi
        ;;
    esac
    line=$(census_judge "$status" "$class")
    verdict=${line%%$'\t'*}
    why=${line#*$'\t'}
    case $status in
      2[0-9][0-9]) why="$why, ${ctype:-no type}, sha256 $digest" ;;
      3[0-9][0-9]) why="$why to $(census_location)" ;;
      000) why="$why (curl exit $curl_exit: $(head -c 200 "$work/curl-error" | tr '\n' ' '))" ;;
    esac
    case $class in
      cut) why="$why (curl exit $curl_exit)" ;;
    esac
    printf '%-8s %s %s: %s\n' "$verdict" "$method" "$path" "$why"
    case $verdict in
      FAIL)
        failed=$((failed + 1))
        [ -n "$first_failed" ] || first_failed="$method $path"
        ;;
      UNKNOWN)
        unread=$((unread + 1))
        [ -n "$first_unread" ] || first_unread="$method $path"
        ;;
    esac
    if [ "$method $path" = 'GET /healthz' ] && [ "$class" = probe ]; then
      code=$(jq -r '"healthz commit \(.commit // "none"), signin \(.signin // "none")"' "$work/body" 2>/dev/null) &&
        printf '%s\n' "$code"
    fi
  done <<EOF
$paths
EOF

  if [ "$failed" -gt 0 ]; then
    printf 'FAIL: %s of %s paths answered a caller with no credential outside the census'"'"'s classes, the first: %s\n' \
      "$failed" "$asked" "$first_failed"
    exit 1
  fi
  [ "$asked" -gt 0 ] || census_unknown 'no path was asked'
  [ "$unread" -lt "$asked" ] || census_unknown "none of the $asked paths gave an answer a rule reads"
  [ "$unread" -eq 0 ] ||
    census_unknown "$unread of $asked paths gave no answer a rule reads, the first: $first_unread"
  printf 'PASS: each of the %s paths answered a caller with no credential with a refusal, a redirect, the static shell, a public row or a process probe\n' "$asked"
  exit 0
}

# Sourced, it defines its functions alone, so its rule can be called by itself.
if [ "${BASH_SOURCE[0]}" = "$0" ]; then
  census_main "$@"
fi
