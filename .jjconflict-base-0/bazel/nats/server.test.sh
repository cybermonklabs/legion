#!/usr/bin/env bash
# A NATS service (bazel/go/services.bzl, //bazel/nats:server, :server_jetstream or the
# :server_jetstream_pool group) as a test that names it sees it. The nats service names its one
# server in LEGION_TEST_NATS_URL and LEGION_TEST_NATS_MONITOR_URL, as the Bun suites read it; the
# JetStream services name theirs in LEGION_TEST_NATS_URLS and LEGION_TEST_NATS_MONITOR_URLS,
# comma-separated in the same order, as the daemon's NATS fixture reads them. There must be
# NATS_EXPECT_SERVERS servers, on distinct ports. Each client URL is on 127.0.0.1, and its server
# greets a client as nats-server $NATS_EXPECT_RELEASE, with JetStream exactly when
# NATS_EXPECT_JETSTREAM is 1, and no authentication, and answers a client that presents no
# credential (CONNECT, PING) with PONG; the monitoring URL at the same place is the base URL of that
# same server's monitoring endpoint, whose /varz names the same release and the client URL's port.
# It reads them with bash alone, through /dev/tcp, so the test runs no program the runner provides.
set -euo pipefail

fail() {
  echo "server.test.sh: $*" >&2
  exit 1
}

release=${NATS_EXPECT_RELEASE:?NATS_EXPECT_RELEASE names no release for the test to expect}
jetstream=${NATS_EXPECT_JETSTREAM:?NATS_EXPECT_JETSTREAM is neither 0 nor 1}
servers=${NATS_EXPECT_SERVERS:?NATS_EXPECT_SERVERS names no count of servers for the test to expect}
if [ -n "${LEGION_TEST_NATS_URLS:-}${LEGION_TEST_NATS_MONITOR_URLS:-}" ]; then
  IFS=, read -r -a clients <<<"${LEGION_TEST_NATS_URLS:?LEGION_TEST_NATS_URLS is unset beside LEGION_TEST_NATS_MONITOR_URLS}"
  IFS=, read -r -a monitors <<<"${LEGION_TEST_NATS_MONITOR_URLS:?LEGION_TEST_NATS_MONITOR_URLS is unset beside LEGION_TEST_NATS_URLS}"
else
  clients=("${LEGION_TEST_NATS_URL:?neither LEGION_TEST_NATS_URLS nor LEGION_TEST_NATS_URL is set: the target starts no nats service}")
  monitors=("${LEGION_TEST_NATS_MONITOR_URL:?LEGION_TEST_NATS_MONITOR_URL is unset: the target starts no nats service}")
fi
[ "${#clients[@]}" = "$servers" ] || fail "the variables name ${#clients[@]} client URLs (${clients[*]}), want $servers"
[ "${#monitors[@]}" = "$servers" ] || fail "the variables name ${#monitors[@]} monitoring URLs (${monitors[*]}), want $servers"

declare -A seen=()
for i in "${!clients[@]}"; do
  client=${clients[$i]}
  monitor=${monitors[$i]}
  [[ $client =~ ^nats://127\.0\.0\.1:([0-9]+)$ ]] || fail "client URL $((i + 1)) is $client, want nats://127.0.0.1:<port>"
  client_port=${BASH_REMATCH[1]}
  [[ $monitor =~ ^http://127\.0\.0\.1:([0-9]+)$ ]] || fail "monitoring URL $((i + 1)) is $monitor, want http://127.0.0.1:<port>"
  monitor_port=${BASH_REMATCH[1]}
  [ -z "${seen[$client_port]:-}" ] || fail "client URL $((i + 1)), $client, repeats the port of an earlier server"
  seen[$client_port]=1

  # A client's first line from the server is its INFO, which names its release and, only when it
  # runs JetStream or asks for a credential, "jetstream":true or "auth_required":true. A client that
  # then presents none is answered PONG to its PING, or -ERR when the server refuses it.
  exec 3<>"/dev/tcp/127.0.0.1/$client_port" || fail "nothing answers at $client"
  IFS= read -r -t 10 info <&3 || fail "the server at $client sent no line within 10 s"
  [[ $info == INFO\ * ]] || fail "the server at $client greeted a client with $info, not its INFO"
  [[ $info == *"\"version\":\"$release\""* ]] || fail "the server at $client is not nats-server $release: $info"
  if [ "$jetstream" = 1 ]; then
    [[ $info == *'"jetstream":true'* ]] || fail "the server at $client runs no JetStream: $info"
  else
    [[ $info != *'"jetstream":true'* ]] || fail "the server at $client runs JetStream, which the job's NATS service did not: $info"
  fi
  [[ $info != *'"auth_required":true'* ]] || fail "the server at $client asks for a credential: $info"
  printf 'CONNECT {"verbose":false,"pedantic":false}\r\nPING\r\n' >&3
  IFS= read -r -t 10 answer <&3 || fail "the server at $client did not answer a PING within 10 s"
  answer=${answer%$'\r'}
  exec 3<&-
  [ "$answer" = PONG ] || fail "the server at $client answered a client with no credential with $answer, not PONG"

  # HTTP/1.0, so the monitoring endpoint closes the connection once it has answered.
  exec 4<>"/dev/tcp/127.0.0.1/$monitor_port" || fail "nothing answers at $monitor"
  printf 'GET /varz HTTP/1.0\r\nHost: 127.0.0.1\r\n\r\n' >&4
  varz=
  while IFS= read -r -t 10 line <&4 || [ -n "$line" ]; do
    varz+=$line$'\n'
  done
  exec 4<&-
  [[ $varz == "HTTP/1.0 200"* || $varz == "HTTP/1.1 200"* ]] || fail "GET $monitor/varz did not answer 200: ${varz%%$'\n'*}"
  [[ $varz == *"\"version\": \"$release\""* || $varz == *"\"version\":\"$release\""* ]] || fail "$monitor/varz names no version $release:"$'\n'"$varz"
  [[ $varz =~ \"port\":\ ?([0-9]+) ]] || fail "$monitor/varz names no client port:"$'\n'"$varz"
  [ "${BASH_REMATCH[1]}" = "$client_port" ] || fail "$monitor/varz is the monitor of a server on port ${BASH_REMATCH[1]}, not of the one at $client"
  echo "server.test.sh: $client is nats-server $release (JetStream $jetstream), and $monitor is its monitoring endpoint"
done
