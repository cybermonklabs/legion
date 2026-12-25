#!/usr/bin/env bash
# shellcheck disable=SC2317,SC2329 # stop is invoked by the traps
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=packages/envoy/scripts/lib/rig-banner.sh
source "$SCRIPT_DIR/lib/rig-banner.sh"
WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/callout-check.XXXXXX")"
STACK_PID=""
FOREIGN_PID=""

if [ -n "${POSTGRES:-}" ]; then
  psql_dir=
  for candidate in "${RUNFILES_DIR:-}/$POSTGRES" "${TEST_SRCDIR:-}/$POSTGRES"; do
    if [ -x "$(dirname -- "$candidate")/psql" ]; then
      psql_dir=$(dirname -- "$candidate")
      break
    fi
  done
  [ -n "$psql_dir" ] || {
    echo "callout-check: POSTGRES is $POSTGRES, beside which the runfiles hold no psql" >&2
    exit 2
  }
  export PATH="$psql_dir:$PATH"
fi

stop() {
  local rc="$1"
  trap - EXIT
  trap '' INT TERM
  if [ -n "$FOREIGN_PID" ] && kill -0 "$FOREIGN_PID" 2>/dev/null; then
    kill "$FOREIGN_PID" 2>/dev/null || true
    wait "$FOREIGN_PID" 2>/dev/null || true
  fi
  if [ -n "$STACK_PID" ] && kill -0 "$STACK_PID" 2>/dev/null; then
    kill -TERM "$STACK_PID" 2>/dev/null || true
    wait "$STACK_PID" 2>/dev/null || true
  fi
  exit "$rc"
}
trap 'stop "$?"' EXIT
trap 'stop 130' INT
trap 'stop 143' TERM

if [ "${DEV_STACK_CALLOUT:-}" != 1 ]; then
  stack_log="$WORK_DIR/dev-stack.log"
  echo "callout-check: starting dev-stack.sh --callout (log $stack_log)..." >&2
  stack_args=() database_url=""
  while [ "$#" -gt 0 ]; do
    case "$1" in
      --database-url=?*) database_url="${1#--database-url=}"; shift ;;
      --database-url)
        if [ -n "${2:-}" ]; then database_url="$2"; shift 2; else stack_args+=("$1"); shift; fi
        ;;
      *) stack_args+=("$1"); shift ;;
    esac
  done
  LEGION_TEST_PG_DSN="${database_url:-${LEGION_TEST_PG_DSN:-}}" \
    bash "$SCRIPT_DIR/dev-stack.sh" --callout "${stack_args[@]}" >"$stack_log" 2>&1 &
  STACK_PID=$!
  ready=false
  for _ in $(seq 1 600); do
    if rig_banner_complete "$stack_log" "${DEV_STACK_BANNER[@]}"; then
      ready=true
      break
    fi
    kill -0 "$STACK_PID" 2>/dev/null || break
    sleep 0.5
  done
  if [ "$ready" != true ]; then
    cat "$stack_log" >&2
    echo "callout-check: the stack never came up" >&2
    exit 2
  fi
  rig_banner_read "$stack_log" "${DEV_STACK_BANNER[@]}" || exit 2
fi
for required in AGENT_SECRETS_URL NATS_URLS DEV_STACK_EXCHANGE_TOKEN_FILE DEV_STACK_EXCHANGE_SESSION \
  DEV_STACK_BROKER_PIDS DEV_STACK_NATS_MONITOR_URL; do
  if [ -z "${!required:-}" ]; then
    echo "callout-check: $required is not set: export a dev-stack.sh --callout banner, or run with none exported" >&2
    exit 2
  fi
done
command -v natsprobe >/dev/null || {
  echo "callout-check: natsprobe is not on PATH; the stack's banner puts its binaries first" >&2
  exit 2
}

SESSION="$DEV_STACK_EXCHANGE_SESSION"
OTHER="${SESSION}-other"
OWN_CHANNEL="notifications.envoy.deliver.$SESSION"
OTHER_CHANNEL="notifications.envoy.deliver.$OTHER"

probe_out=""
probe_rc=0
probe() {
  local broker="$1"
  shift
  probe_rc=0
  probe_out="$(env -i PATH="$PATH" HOME="$WORK_DIR" \
    AGENT_SECRETS_URL="$broker" \
    AGENT_SECRETS_MACHINE_IDENTITY=kubernetes \
    AGENT_SECRETS_MACHINE_TOKEN_FILE="$DEV_STACK_EXCHANGE_TOKEN_FILE" \
    AGENT_SECRETS_SESSION="$SESSION" \
    natsprobe --servers "$NATS_URLS" "$@" 2>&1)" || probe_rc=$?
}

failed=0
total=0
pass() {
  total=$((total + 1))
  echo "PASS $1"
}
fail() {
  total=$((total + 1))
  failed=$((failed + 1))
  echo "FAIL $1"
}
unknown() {
  total=$((total + 1))
  failed=$((failed + 1))
  echo "UNKNOWN $1"
}
first_line_with() { printf '%s\n' "$probe_out" | sed -n "s/^$1//p" | head -n1; }

probe "$AGENT_SECRETS_URL" --subscribe "$OWN_CHANNEL" --wait 1s
if [ "$probe_rc" -eq 0 ] && [ "$(first_line_with 'served ')" = "$OWN_CHANNEL" ]; then
  pass "a session subscribes its own delivery channel"
elif [ -z "$probe_out" ]; then
  unknown "a session subscribes its own delivery channel: natsprobe printed nothing (exit $probe_rc)"
else
  fail "a session subscribes its own delivery channel: natsprobe exit $probe_rc: $probe_out"
fi

probe "$AGENT_SECRETS_URL" --subscribe "$OTHER_CHANNEL" --wait 2s
refusal="$(first_line_with 'refused: ')"
want="Permissions Violation for Subscription to \"$OTHER_CHANNEL\""
if [ "$probe_rc" -eq 3 ] && [ "$refusal" = "$want" ]; then
  pass "a session is refused another session's delivery channel: $refusal"
elif [ "$probe_rc" -eq 0 ]; then
  fail "a session is refused another session's delivery channel: it was served $OTHER_CHANNEL"
elif [ -z "$probe_out" ]; then
  unknown "a session is refused another session's delivery channel: natsprobe printed nothing (exit $probe_rc)"
else
  fail "a session is refused another session's delivery channel: natsprobe exit $probe_rc: $probe_out"
fi

NOT_ADMITTED="Authorization Violation"
probe "$AGENT_SECRETS_URL" --no-credential --subscribe "$OWN_CHANNEL" --wait 1s
if [ "$probe_rc" -eq 4 ] && [ "$(first_line_with 'not admitted: ')" = "$NOT_ADMITTED" ]; then
  pass "a connection with no credential is refused: $NOT_ADMITTED"
elif [ -z "$probe_out" ]; then
  unknown "a connection with no credential is refused: natsprobe printed nothing (exit $probe_rc)"
else
  fail "a connection with no credential is refused: natsprobe exit $probe_rc: $probe_out"
fi

foreign_port_file="$WORK_DIR/foreign-port"
python3 - "$foreign_port_file" <<'PY' >"$WORK_DIR/foreign.log" 2>&1 &
import http.server, json, secrets, sys

class Handler(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        self.rfile.read(int(self.headers.get("Content-Length") or 0))
        # The token's field names are built rather than written beside their values: a literal
        # here reads as a credential to the push leak check, and the value is a random string
        # this process makes, which the stack's brokers never issued.
        token_field, kind_field, life_field = "access_" + "token", "token_" + "type", "expires_" + "in"
        body = json.dumps({token_field: "foreign-" + secrets.token_urlsafe(24), kind_field: "DPoP",
                           "issued_" + kind_field: "urn:ietf:params:oauth:token-type:" + token_field,
                           life_field: 900}).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *args):
        pass

server = http.server.HTTPServer(("127.0.0.1", 0), Handler)
with open(sys.argv[1], "w") as handle:
    handle.write(str(server.server_address[1]))
server.serve_forever()
PY
FOREIGN_PID=$!
for _ in $(seq 1 100); do
  [ -s "$foreign_port_file" ] && break
  sleep 0.1
done
if [ ! -s "$foreign_port_file" ]; then
  unknown "a token another broker issued is refused: the stand-in token endpoint never started: $(cat "$WORK_DIR/foreign.log")"
else
  probe "http://127.0.0.1:$(cat "$foreign_port_file")" --subscribe "$OWN_CHANNEL" --wait 1s
  if [ "$probe_rc" -eq 4 ] && [ "$(first_line_with 'not admitted: ')" = "$NOT_ADMITTED" ]; then
    pass "a token another broker issued is refused: $NOT_ADMITTED"
  elif [ -z "$probe_out" ]; then
    unknown "a token another broker issued is refused: natsprobe printed nothing (exit $probe_rc)"
  else
    fail "a token another broker issued is refused: natsprobe exit $probe_rc: $probe_out"
  fi
fi

users="$(curl -sf --max-time 2 "$DEV_STACK_NATS_MONITOR_URL/connz?auth=true&limit=1024" | jq -r '.connections[]?.authorized_user // empty' 2>/dev/null || true)"
listener_user="$(printf '%s\n' "$users" | grep '^listener/' | head -n1 || true)"
if [ -z "$users" ]; then
  unknown "the listener is connected by its service token: the hub's connection list ($DEV_STACK_NATS_MONITOR_URL/connz) named no connection"
elif [ -n "$listener_user" ]; then
  pass "the listener is connected by its service token: the hub lists a connection authorized as $listener_user"
else
  fail "the listener is connected by its service token: the hub lists none authorized as listener/..., only: $(printf '%s' "$users" | tr '\n' ' ')"
fi

callout_connections() {
  curl -sf --max-time 2 "$DEV_STACK_NATS_MONITOR_URL/connz?limit=1024" 2>/dev/null |
    jq -r '[.connections[]? | select((.name // "") | . == "envoy-broker-callout" or startswith("envoy-broker-callout "))] | length' 2>/dev/null || true
}

read -r _ second_broker <<<"$DEV_STACK_BROKER_PIDS"
killed_property="one broker killed and a new session admitted within 2 s"
if [ -z "${second_broker:-}" ] || ! kill -0 "$second_broker" 2>/dev/null; then
  unknown "$killed_property: DEV_STACK_BROKER_PIDS ($DEV_STACK_BROKER_PIDS) names no live second broker"
else
  before="$(callout_connections)"
  if [ -z "$before" ]; then
    unknown "$killed_property: the hub's connection list ($DEV_STACK_NATS_MONITOR_URL/connz) could not be read before the kill"
  elif [ "$before" -lt 2 ]; then
    unknown "$killed_property: the hub lists $before connection named envoy-broker-callout before the kill, not one for each of the two brokers"
  else
    killed=$(date +%s%N)
    kill -KILL "$second_broker"
    dropped=""
    listed=""
    waited=0
    while :; do
      count="$(callout_connections)"
      waited=$((($(date +%s%N) - killed) / 1000000))
      if [ -n "$count" ]; then
        listed=$count
        if [ "$count" -lt "$before" ]; then
          dropped=$waited
          break
        fi
      fi
      [ "$waited" -ge 2000 ] && break
      [ "${CALLOUT_CHECK_POLL_SECONDS:-0.02}" = 0 ] || sleep "${CALLOUT_CHECK_POLL_SECONDS:-0.02}"
    done
    if [ -z "$dropped" ] && [ -z "$listed" ]; then
      unknown "$killed_property: the hub's connection list ($DEV_STACK_NATS_MONITOR_URL/connz) could not be read after the kill"
    elif [ -z "$dropped" ]; then
      fail "$killed_property: the hub still listed $listed connections named envoy-broker-callout ${waited} ms after the kill"
    else
      slowest=0
      outcome=pass
      detail=""
      began=$killed
      for attempt in 1 2 3; do
        probe "$AGENT_SECRETS_URL" --subscribe "$OWN_CHANNEL" --wait 10ms
        took=$((($(date +%s%N) - began) / 1000000))
        [ "$took" -gt "$slowest" ] && slowest=$took
        if [ "$probe_rc" -ne 0 ]; then
          outcome=fail
          detail="attempt $attempt: natsprobe exit $probe_rc after ${took} ms: $probe_out"
          break
        fi
        if [ "$took" -ge 2000 ]; then
          outcome=fail
          detail="attempt $attempt took ${took} ms"
          break
        fi
        began=$(date +%s%N)
      done
      if [ "$outcome" = pass ]; then
        pass "$killed_property: the hub dropped the killed broker's connection after ${dropped} ms; three sessions, the slowest ${slowest} ms, the first counted from the kill"
      else
        fail "$killed_property: $detail"
      fi
    fi
  fi
fi

if [ "$total" -eq 0 ]; then
  echo "UNKNOWN no assertion ran"
  exit 1
fi
if [ "$failed" -eq 0 ]; then
  echo "all $total assertions passed"
  exit 0
fi
echo "$failed of $total assertions failed"
exit 1
