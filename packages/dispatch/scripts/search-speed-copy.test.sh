#!/usr/bin/env bash
# packages/dispatch/scripts/search-speed-copy.test.sh
#
# Tests search-speed-copy.sh against a stand-in build: a Python HTTP server on loopback serves
# /healthz from a file the test writes, and a stand-in bun first on PATH records each call it is
# given, with the DISPATCH_EXPECTED_COMMIT it ran under, and runs no client. Its two rows:
#
#   1. a build that reports another commit, or none (null, which a build without the image's
#      commit stamp reports), stops the wrapper non-zero, naming the commit it read, before it
#      runs the client at all;
#   2. a build that reports COMMIT gets fifteen client runs in this order: --mode keyword,
#      --mode keyword --count none and --mode whole, each with no filter and then with --filter
#      for project, status, author and updated_since, every one under COMMIT, with each run's
#      lines on standard output, and the wrapper exits 0; when the stand-in fails its fourth run,
#      the wrapper still makes all fifteen and then exits 1, naming that run.
#
# It prints a PASS: or FAIL: line per property and then `search-speed-copy.test.sh: passed` or
# `search-speed-copy.test.sh: failed (<n> of <m>)`, and exits 0 or 1.
#
# Usage: bash packages/dispatch/scripts/search-speed-copy.test.sh
#
# Needs python3, curl and jq.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
WRAPPER="$SCRIPT_DIR/search-speed-copy.sh"
COMMIT=0123456789abcdef0123456789abcdef01234567
OTHER=fedcba9876543210fedcba9876543210fedcba98
WORK="$(mktemp -d)"
SERVER_PID=""
cleanup() {
  if [ -n "$SERVER_PID" ]; then kill "$SERVER_PID" 2>/dev/null || true; fi
  rm -rf "$WORK"
}
trap cleanup EXIT

PASSED=0
FAILED=0
judge() { # <0 for a pass> <property> <what was seen>
  if [ "$1" = 0 ]; then
    PASSED=$((PASSED + 1))
    echo "PASS: $2"
  else
    FAILED=$((FAILED + 1))
    echo "FAIL: $2 ($3)"
  fi
}

# The stand-in build. The server binds port 0 and names the port the kernel gave it ("Serving
# HTTP on 127.0.0.1 port <port>"), unbuffered, so no port of its is one this test picked.
mkdir -p "$WORK/site"
(cd "$WORK/site" && exec python3 -u -m http.server 0 --bind 127.0.0.1 >"$WORK/server.log" 2>&1) &
SERVER_PID=$!
PORT=""
for _ in $(seq 1 300); do
  if [[ "$(cat "$WORK/server.log" 2>/dev/null)" =~ Serving\ HTTP\ on\ 127\.0\.0\.1\ port\ ([1-9][0-9]*)\  ]]; then
    PORT="${BASH_REMATCH[1]}"
    break
  fi
  if ! kill -0 "$SERVER_PID" 2>/dev/null; then break; fi
  sleep 0.1
done
if [ -z "$PORT" ]; then
  echo "search-speed-copy.test.sh: the stand-in server named no port in 30 s; its log:" >&2
  cat "$WORK/server.log" >&2
  exit 1
fi
BASE="http://127.0.0.1:$PORT"

# The stand-in client: one line per call, the commit it ran under and then its arguments; one
# line printed, as the client prints its lines; and a failed exit for the call STANDIN_FAIL names.
mkdir -p "$WORK/bin"
cat >"$WORK/bin/bun" <<'EOF'
#!/usr/bin/env bash
printf '%s %s\n' "${DISPATCH_EXPECTED_COMMIT:-unset}" "$*" >>"$STANDIN_CALLS"
call=$(($(wc -l <"$STANDIN_CALLS")))
echo "{\"stand_in_call\":$call}"
[ "$call" != "${STANDIN_FAIL:-}" ]
EOF
chmod +x "$WORK/bin/bun"
echo '{}' >"$WORK/queries.json"
echo stand-in-token >"$WORK/token"

# wrap NAME HEALTH [ENV...]: serves HEALTH at /healthz and runs the wrapper against it, keeping
# its output, its exit status and the stand-in's calls as NAME.
wrap() {
  local name="$1"
  printf '%s' "$2" >"$WORK/site/healthz"
  shift 2
  : >"$WORK/$name.calls"
  set +e
  env PATH="$WORK/bin:$PATH" STANDIN_CALLS="$WORK/$name.calls" \
    DISPATCH_SEARCH_QUERIES="$WORK/queries.json" DISPATCH_TOKEN_FILE="$WORK/token" "$@" \
    bash "$WRAPPER" "$BASE" "$COMMIT" CORE in_progress alice 2026-11-01T00:00:00Z \
    >"$WORK/$name.out" 2>"$WORK/$name.err"
  echo "$?" >"$WORK/$name.exit"
  set -e
}
seen() {
  printf 'exit %s, printed %s, stderr %s, calls %s' "$(cat "$WORK/$1.exit")" \
    "$(tr '\n' '|' <"$WORK/$1.out")" "$(tr '\n' '|' <"$WORK/$1.err")" "$(wc -l <"$WORK/$1.calls")"
}

echo "search-speed-copy.test.sh: row 1, a build that reports another commit" >&2
wrap other "{\"ok\":true,\"commit\":\"$OTHER\"}"
judge "$([ "$(cat "$WORK/other.exit")" != 0 ] && [ ! -s "$WORK/other.calls" ] &&
  grep -qF "reports commit $OTHER, not $COMMIT, so nothing was measured" "$WORK/other.err" && echo 0 || echo 1)" \
  "row 1: a build reporting another commit stops the wrapper before any client run" "$(seen other)"
wrap unstamped '{"ok":true,"commit":null}'
judge "$([ "$(cat "$WORK/unstamped.exit")" != 0 ] && [ ! -s "$WORK/unstamped.calls" ] &&
  grep -qF "reports commit null, not $COMMIT" "$WORK/unstamped.err" && echo 0 || echo 1)" \
  "row 1: a build reporting no commit stops the wrapper before any client run" "$(seen unstamped)"

echo "search-speed-copy.test.sh: row 2, a build that reports COMMIT" >&2
for mode in "--mode keyword" "--mode keyword --count none" "--mode whole"; do
  for filter in "" " --filter project=CORE" " --filter status=in_progress" " --filter author=alice" \
    " --filter updated_since=2026-11-01T00:00:00Z"; do
    echo "$COMMIT $SCRIPT_DIR/search-speed.ts --base $BASE $mode$filter"
  done
done >"$WORK/fifteen.calls"
wrap named "{\"ok\":true,\"commit\":\"$COMMIT\"}"
judge "$([ "$(cat "$WORK/named.exit")" = 0 ] && cmp -s "$WORK/fifteen.calls" "$WORK/named.calls" &&
  [ "$(grep -c '^{"stand_in_call":' "$WORK/named.out")" = 15 ] && echo 0 || echo 1)" \
  "row 2: the build named gets the fifteen runs in order under its commit, their lines on stdout, exit 0" \
  "$(seen named); calls: $(diff "$WORK/fifteen.calls" "$WORK/named.calls" | tr '\n' '|')"
wrap fourth "{\"ok\":true,\"commit\":\"$COMMIT\"}" STANDIN_FAIL=4
judge "$([ "$(cat "$WORK/fourth.exit")" = 1 ] && cmp -s "$WORK/fifteen.calls" "$WORK/fourth.calls" &&
  grep -qxF 'search-speed-copy.sh: 1 of 15 runs failed: run 4' "$WORK/fourth.out" && echo 0 || echo 1)" \
  "row 2: a failed fourth run leaves the other fourteen to run, and the wrapper exits 1 naming it" \
  "$(seen fourth)"

if [ "$FAILED" -ne 0 ]; then
  echo "search-speed-copy.test.sh: failed ($FAILED of $((PASSED + FAILED)))"
  exit 1
fi
echo "search-speed-copy.test.sh: passed"
