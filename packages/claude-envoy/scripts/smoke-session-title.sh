#!/usr/bin/env bash
# smoke-session-title.sh — the live proof that the name a person gave a Claude Code session is
# what this plugin registers with a real Envoy listener, that a rename replaces it, and that a
# session nobody named keeps the folder-and-short-id fallback (dispatch://INFRA-92).
#
# It runs the bundles, not the TypeScript: a real nats-server, a real Envoy listener built from
# this tree, and a copy of the plugin built from this tree into the scratch directory
# (`scripts/build.ts --out`), whose `dist/session-hook.js` runs for each payload and
# `dist/envoy-channel.js` as the session, read back through the listener's own
# `GET /v1/sessions`. Its negative control runs the same first case on the base revision whole:
# that revision's committed `dist/envoy-channel.js` against a listener built from that revision, on
# a nats-server of its own, which registers the folder name and not the chosen one. A listener of
# this tree refuses a registration from a bundle that old outright, whatever title it carries.
# Each nats-server listens on a loopback address of this run's own, which
# packages/envoy/scripts/lib/nats-host.sh claims (127.0.0.1 off Linux).
#
# WHAT IS SIMULATED. This script does not start Claude Code (a pod can run it from bunx, as
# scripts/e2e/envoy-session-delivery.sh does), so the two
# hook payloads are JSON this script writes, shaped as Claude Code's hooks reference documents
# them (https://code.claude.com/docs/en/hooks: a SessionStart hook receives `session_title`, "the
# session's custom title, present when one is set, for example with `--name`, `/rename` …", and
# "UserPromptSubmit hooks also receive `session_title` …"). The run proves that the real hook
# bundle records what Claude Code would hand it and that the real channel server registers it
# with a real listener. It does not prove that Claude Code sends the field; that rests on Claude
# Code's own documentation.
#
# Like smoke-clear-rebind.sh, this is a manual smoke and never a CI step.
#
#   bash packages/claude-envoy/scripts/smoke-session-title.sh
#
# BASE_REV names the revision the negative control runs: by default the parent of 0306bcbe16df
# (#2154), the last revision without the chosen name, since main has carried it from then on. It
# must be a revision that commits `dist/envoy-channel.js`, which none from 8683e788a7a (#2816) on
# does.
set -euo pipefail

readonly base_rev="${BASE_REV:-0306bcbe16df-}"
readonly heartbeat_ms="${ENVOY_HEARTBEAT_MS:-1000}"
readonly chosen_name="eeny meeny"
readonly renamed="miny moe"
readonly register_timeout=30

package_dir="$(CDPATH='' cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
readonly package_dir
repo_root="$(cd "${package_dir}/../.." && pwd)"
readonly repo_root
# shellcheck source-path=SCRIPTDIR source=../../envoy/scripts/lib/nats-host.sh
source "${repo_root}/packages/envoy/scripts/lib/nats-host.sh"
# shellcheck source-path=SCRIPTDIR source=../../../scripts/e2e/lib/host-tools.sh
source "${repo_root}/scripts/e2e/lib/host-tools.sh"

fail() {
  printf 'FAIL: %s\n' "$*" >&2
  [[ -s "${workdir:-}/server.log" ]] && { printf -- '--- channel server log ---\n'; cat "${workdir}/server.log"; } >&2
  exit 1
}

# GOPATH's bin, which is often off PATH, is searched for nats-server too. nats_build is the command
# each failure about nats-server prints: it builds the version packages/envoy/go.mod pins into that
# bin, in packages/envoy from its go.mod and go.sum. The listener refuses a nats-server below
# natsversion's floor.
if ! command -v nats-server >/dev/null 2>&1; then
  PATH="$(go env GOPATH 2>/dev/null)/bin:${PATH}"
  export PATH
fi
nats_build="GOWORK=off go -C \"${repo_root}/packages/envoy\" build -o \"\$(go env GOPATH)/bin/nats-server\" github.com/nats-io/nats-server/v2"
for tool in bun curl jq go nats-server git jj; do
  command -v "$tool" >/dev/null 2>&1 ||
    fail "$tool is required (nats-server: ${nats_build})"
done
# Whether the listener takes this nats-server is natsversion's own rule, which natsfloor answers
# (packages/envoy/natsversion/cmd/natsfloor), so this smoke holds no copy of it.
nats_version=$(nats-server --version 2>/dev/null | sed -n 's/^nats-server: \(v\{0,1\}[0-9][^[:space:]]*\).*$/\1/p')
[[ -n "$nats_version" ]] || fail "could not read nats-server's version from '$(nats-server --version 2>&1)'"
floor_verdict=$(go run -C "${repo_root}/packages/envoy" ./natsversion/cmd/natsfloor "$nats_version") ||
  fail "could not ask natsversion whether the listener takes nats-server ${nats_version}"
[[ "$floor_verdict" == taken$'\t'* ]] ||
  fail "$(command -v nats-server): ${floor_verdict##*$'\t'}: ${nats_build}"

workdir="$(mktemp -d /tmp/claude-session-title.XXXXXX)"
readonly workdir
# Every nats-server and listener the smoke starts, for cleanup to stop.
service_pids=()
server_pid=""
fifo_pid=""

cleanup() {
  [[ -n "$server_pid" ]] && kill "$server_pid" 2>/dev/null
  [[ -n "$fifo_pid" ]] && kill "$fifo_pid" 2>/dev/null
  if ((${#service_pids[@]})); then kill "${service_pids[@]}" 2>/dev/null || true; fi
  wait 2>/dev/null || true
  release_nats_host
  rm -rf "$workdir"
  return 0
}
trap cleanup EXIT INT TERM

# The channel server and the hooks run under the smoke's own HOME and start bun by name, so bun
# goes first on PATH by its own path (scripts/e2e/lib/host-tools.sh).
host_bin=$(host_tools "${workdir}/host-bin" bun) || fail "bun has no path of its own; host_tool said why above"
PATH="${host_bin}:${PATH}"

# The plugin under test, built from this tree: a pull request's tree carries no fresh `dist/`.
readonly plugin_dir="${workdir}/claude-envoy"
bun "${package_dir}/scripts/build.ts" --out "$plugin_dir" >"${workdir}/build.log" 2>&1 ||
  fail "the plugin did not build: $(cat "${workdir}/build.log")"

# Each nats-server binds port 0 (`-p -1`, on the address claim_nats_host claimed), and so does
# each listener (PORT=0), so the kernel chooses each port and nothing can take it before the server
# serves on it. nats-server reports the port it got on its `Listening for client connections on`
# line, once it logs `Server is ready`, and a listener as the `addr` of its `envoy-listener
# listening` JSON line.
claim_nats_host "$workdir" || fail "no loopback address could be claimed for nats-server (above)"

# start_nats NAME starts a nats-server with JetStream, its store and log NAME in the workdir, and
# leaves the URL it serves in started_url.
start_nats() {
  local log="${workdir}/$1.log" pid port
  nats-server -js -a "$nats_host" -p -1 -sd "${workdir}/$1" >"$log" 2>&1 &
  pid=$!
  service_pids+=("$pid")
  for _ in $(seq 60); do
    grep -q 'Server is ready' "$log" && break
    kill -0 "$pid" 2>/dev/null || fail "nats-server exited at startup: $(cat "$log")"
    sleep 0.5
  done
  grep -q 'Server is ready' "$log" || fail "nats-server was not ready within 30s: $(cat "$log")"
  port="$(awk -F: '/Listening for client connections on/ {print $NF; exit}' "$log")"
  [[ -n "$port" ]] || fail "nats-server logged no client port: $(cat "$log")"
  started_url="nats://${nats_host}:${port}"
}

# start_listener BINARY NATS_URL NAME starts the Envoy listener BINARY on 127.0.0.1, on a port the
# kernel chooses, against the nats-server at NATS_URL, logging to NAME.log in the workdir, and
# leaves the URL of the address it bound in started_url once it is healthy.
start_listener() {
  local log="${workdir}/$3.log" pid addr=""
  : >"$log"
  env PORT=0 ENVOY_LISTEN_HOST=127.0.0.1 ENVOY_MACHINE_ID=session-title-smoke NATS_URLS="$2" \
    "$1" >"$log" 2>&1 &
  pid=$!
  service_pids+=("$pid")
  for _ in $(seq 60); do
    addr="$(jq -Rr 'fromjson? | select(.msg == "envoy-listener listening") | .addr' "$log")"
    [[ -n "$addr" ]] && break
    kill -0 "$pid" 2>/dev/null || fail "the listener exited at startup: $(cat "$log")"
    sleep 0.5
  done
  [[ -n "$addr" ]] || fail "the listener reported no address within 30s: $(cat "$log")"
  if [[ "$addr" == *:0 ]]; then
    # A listener from before it reported its bound port logs the port it was given, 0, so the
    # port is read from the socket its own process holds.
    addr="$(bun -e '
      import { spawnSync } from "node:child_process";
      import { existsSync, readdirSync, readFileSync, readlinkSync } from "node:fs";
      import { endianness } from "node:os";

      const pid = process.argv[1];
      try {
        const ports = [];
        if (existsSync("/proc/net/tcp")) {
          const fdDir = `/proc/${pid}/fd`;
          const inodes = new Set();
          for (const fd of readdirSync(fdDir)) {
            let target;
            try {
              target = readlinkSync(`${fdDir}/${fd}`);
            } catch (error) {
              if (error.code === "ENOENT") continue;
              throw error;
            }
            const match = /^socket:\[(\d+)\]$/.exec(target);
            if (match) inodes.add(match[1]);
          }
          const littleEndian = endianness() === "LE";
          const procAddress = (hex) => hex.match(/.{8}/g).map(word =>
            littleEndian ? word.match(/../g).reverse().join("") : word
          ).join("");
          const tables = [["/proc/net/tcp", procAddress("7F000001")]];
          if (existsSync("/proc/net/tcp6")) {
            tables.push(["/proc/net/tcp6", procAddress("00000000000000000000FFFF7F000001")]);
          }
          for (const [table, address] of tables) {
            for (const line of readFileSync(table, "utf8").trim().split("\n").slice(1)) {
              const fields = line.trim().split(/\s+/);
              const [host, port] = fields[1].split(":");
              if (fields[3] === "0A" && host === address && inodes.has(fields[9])) {
                ports.push(parseInt(port, 16));
              }
            }
          }
        } else {
          const result = spawnSync("lsof", [
            "-nP", "-a", "-p", pid, "-iTCP@127.0.0.1", "-sTCP:LISTEN", "-Fn",
          ], { encoding: "utf8" });
          if (result.error) throw result.error;
          if (result.status !== 0) {
            throw new Error(`lsof exited ${result.status}; found ${result.stdout.trim() || "no listening sockets"}; ${result.stderr.trim()}`);
          }
          for (const line of result.stdout.split("\n")) {
            const match = /^n127\.0\.0\.1:(\d+)$/.exec(line);
            if (match) ports.push(Number(match[1]));
          }
        }
        if (ports.length !== 1 || !Number.isInteger(ports[0]) || ports[0] <= 0) {
          throw new Error(`expected exactly one listening port on 127.0.0.1, found ${JSON.stringify(ports)}`);
        }
        console.log(`127.0.0.1:${ports[0]}`);
      } catch (error) {
        console.error(`could not discover the bound address for listener PID ${pid}: ${error.message}`);
        process.exit(1);
      }
    ' "$pid")" || fail "could not discover the bound address for listener PID ${pid}: $(cat "$log")"
  fi
  for _ in $(seq 60); do
    kill -0 "$pid" 2>/dev/null || fail "the listener exited at startup: $(cat "$log")"
    [[ "$(curl -fsS --max-time 2 "http://${addr}/healthz" 2>/dev/null)" == *healthy* ]] && break
    sleep 0.5
  done
  [[ "$(curl -fsS --max-time 2 "http://${addr}/healthz" 2>/dev/null)" == *healthy* ]] ||
    fail "the listener was not healthy within 30s: $(cat "$log")"
  started_url="http://${addr}"
}

start_nats nats
readonly nats_url="$started_url"
(cd "${repo_root}/packages/envoy" && go build -o "${workdir}/envoy-listener" ./cmd/listener &&
  go build -o "${workdir}/fixturebuckets" ./internal/testnats/cmd/fixturebuckets) ||
  fail "the Envoy listener or fixturebuckets did not build"
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
# No listener creates a bucket it copies: the smoke provisions its own server with
# them before the listener starts.
"${workdir}/fixturebuckets" -url "$nats_url" >"${workdir}/fixturebuckets.log" 2>&1 ||
  fail "fixturebuckets could not provision the smoke's nats-server: $(cat "${workdir}/fixturebuckets.log")"
start_listener "${workdir}/envoy-listener" "$nats_url" listener
readonly envoy_url="$started_url"
printf 'nats-server on %s and an Envoy listener built from this tree on %s\n' "${nats_url#nats://}" "${envoy_url#http://}"
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
# No listener creates a bucket it copies: the smoke provisions its own server with
# them before the listener starts.
"${workdir}/fixturebuckets" -url "nats://${nats_host}:${nats_port}" >"${workdir}/fixturebuckets.log" 2>&1 ||
  fail "fixturebuckets could not provision the smoke's nats-server: $(cat "${workdir}/fixturebuckets.log")"
env PORT=0 ENVOY_LISTEN_HOST=127.0.0.1 ENVOY_MACHINE_ID=session-title-smoke \
  NATS_URLS="nats://${nats_host}:${nats_port}" \
  "${workdir}/envoy-listener" >"${workdir}/listener.log" 2>&1 &
listener_pid=$!
listener_addr=""
for _ in $(seq 60); do
  listener_addr="$(jq -Rr 'fromjson? | select(.msg == "envoy-listener listening") | .addr' "${workdir}/listener.log")"
  [[ -n "$listener_addr" ]] && break
  kill -0 "$listener_pid" 2>/dev/null || fail "the listener exited at startup: $(cat "${workdir}/listener.log")"
  sleep 0.5
done
[[ -n "$listener_addr" ]] || fail "the listener reported no address within 30s: $(cat "${workdir}/listener.log")"
readonly envoy_url="http://${listener_addr}"
printf 'nats-server on %s and an Envoy listener built from this tree on %s\n' "${nats_host}:${nats_port}" "$listener_addr"
for _ in $(seq 60); do
  [[ "$(curl -fsS --max-time 2 "${envoy_url}/healthz" 2>/dev/null)" == *healthy* ]] && break
  sleep 0.5
done
[[ "$(curl -fsS --max-time 2 "${envoy_url}/healthz" 2>/dev/null)" == *healthy* ]] ||
  fail "the listener was not healthy within 30s: $(cat "${workdir}/listener.log")"
=======
# No listener creates a bucket it copies: the smoke applies the topology table to its own server
# before the listener starts, its byte limits capped, since the server sets no file store limit.
"${workdir}/fixturebuckets" -url "nats://${nats_host}:${nats_port}" -max-bytes-cap $((256 << 20)) >"${workdir}/fixturebuckets.log" 2>&1 ||
  fail "fixturebuckets could not apply the topology table to the smoke's nats-server: $(cat "${workdir}/fixturebuckets.log")"
env PORT=0 ENVOY_LISTEN_HOST=127.0.0.1 ENVOY_MACHINE_ID=session-title-smoke \
  NATS_URLS="nats://${nats_host}:${nats_port}" \
  "${workdir}/envoy-listener" >"${workdir}/listener.log" 2>&1 &
listener_pid=$!
listener_addr=""
for _ in $(seq 60); do
  listener_addr="$(jq -Rr 'fromjson? | select(.msg == "envoy-listener listening") | .addr' "${workdir}/listener.log")"
  [[ -n "$listener_addr" ]] && break
  kill -0 "$listener_pid" 2>/dev/null || fail "the listener exited at startup: $(cat "${workdir}/listener.log")"
  sleep 0.5
done
[[ -n "$listener_addr" ]] || fail "the listener reported no address within 30s: $(cat "${workdir}/listener.log")"
readonly envoy_url="http://${listener_addr}"
printf 'nats-server on %s and an Envoy listener built from this tree on %s\n' "${nats_host}:${nats_port}" "$listener_addr"
for _ in $(seq 60); do
  [[ "$(curl -fsS --max-time 2 "${envoy_url}/healthz" 2>/dev/null)" == *healthy* ]] && break
  sleep 0.5
done
[[ "$(curl -fsS --max-time 2 "${envoy_url}/healthz" 2>/dev/null)" == *healthy* ]] ||
  fail "the listener was not healthy within 30s: $(cat "${workdir}/listener.log")"
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551

# The session's own scratch world: the envoy.json Claude Code's rule picks
# (`$CLAUDE_CONFIG_DIR/envoy.json`), the plugin state directory the hook records titles in, the
# `dispatch` command's state directory the registration stamps, and a project directory whose
# name is the fallback title's first half.
readonly config_dir="${workdir}/claude-config"
readonly plugin_data="${workdir}/plugin-data"
readonly dispatch_state="${workdir}/dispatch-state"
readonly project_dir="${workdir}/probe-project"
mkdir -p "$config_dir" "$plugin_data" "$dispatch_state" "$project_dir"
# write_envoy_config DIR ENVOY_URL NATS_URL writes the envoy.json of DIR. Dispatch is enabled
# against port 1, where nothing serves: the session stamps its title for the `dispatch` command
# without this smoke needing a Dispatch server.
write_envoy_config() {
  mkdir -p "$1"
  jq -n --arg envoy "$2" --arg nats "$3" --arg dispatch "http://127.0.0.1:1" \
    '{dispatch: {enabled: true, serverUrl: $dispatch, token: "session-title-smoke"},
      envoy: {enabled: true, url: $envoy, natsUrls: [$nats]}}' >"$1/envoy.json"
}
write_envoy_config "$config_dir" "$envoy_url" "$nats_url"

# The channel server runs as Claude Code runs it, with the config directory `$3`: no
# ENVOY_SESSION_ID, because that QA override also turns the `dispatch` command's title stamp off,
# and this smoke asserts the stamp.
run_channel_server() {
  local bundle="$1" sid="$2" config="$3"
  mkfifo "${workdir}/stdin"
  sleep 600 >"${workdir}/stdin" &
  fifo_pid=$!
  env -i PATH="$PATH" HOME="$workdir" \
    CLAUDE_CONFIG_DIR="$config" CLAUDE_PLUGIN_DATA="$plugin_data" \
    CLAUDE_PROJECT_DIR="$project_dir" CLAUDE_CODE_SESSION_ID="$sid" \
    DISPATCH_STATE_DIR="$dispatch_state" ENVOY_HEARTBEAT_MS="$heartbeat_ms" \
    bun "$bundle" <"${workdir}/stdin" >"${workdir}/server.log" 2>&1 &
  server_pid=$!
}

stop_channel_server() {
  [[ -n "$server_pid" ]] && kill "$server_pid" 2>/dev/null
  [[ -n "$fifo_pid" ]] && kill "$fifo_pid" 2>/dev/null
  # A killed job's status is its signal, which `set -e` would otherwise take for a failure.
  wait "$server_pid" "$fifo_pid" 2>/dev/null || true
  server_pid=""
  fifo_pid=""
  rm -f "${workdir}/stdin"
  return 0
}

# The title the listener at `$1` holds for the session `$2`, or empty when it holds no such session.
registered_title() {
  curl -fsS --max-time 5 "$1/v1/sessions" 2>/dev/null |
    jq -r --arg id "$2" '[.. | objects | select(.session_id? == $id)][0].title // empty'
}

# Waits up to `register_timeout` for the title the listener at `$1` holds for the session `$2` to
# equal `$3`.
await_title() {
  local url="$1" sid="$2" expected="$3" seen=""
  for _ in $(seq $((register_timeout * 2))); do
    seen="$(registered_title "$url" "$sid")"
    [[ "$seen" == "$expected" ]] && return 0
    sleep 0.5
  done
  printf 'the listener holds %q for %s, not %q\n' "$seen" "$sid" "$expected" >&2
  return 1
}

# One hook run, with the environment Claude Code gives a hook and `payload` on its stdin. The
# title hook is a bundle of its own and takes no mode argument: Claude Code blocks the user's
# prompt on it, so it carries none of the SessionStart bundle's weight.
run_hook() {
  local mode="$1" payload="$2"
  local -a command=("${plugin_dir}/dist/session-hook.js" "$mode")
  if [[ "$mode" == session-title ]]; then
    command=("${plugin_dir}/dist/session-title-hook.js")
  fi
  printf '%s' "$payload" | env -i PATH="$PATH" HOME="$workdir" \
    CLAUDE_CONFIG_DIR="$config_dir" CLAUDE_PLUGIN_DATA="$plugin_data" \
    CLAUDE_PROJECT_DIR="$project_dir" \
    bun "${command[@]}" >"${workdir}/hook-${mode}.out" 2>&1 ||
    fail "the ${mode} hook exited non-zero: $(cat "${workdir}/hook-${mode}.out")"
}

readonly session_id="smoke-title-0001"
readonly short_id="${session_id:0:8}"
readonly fallback="probe-project ${short_id}"

printf '\ncase 1: a SessionStart payload carrying the name a person gave the session\n'
run_hook open-asks "$(jq -nc --arg id "$session_id" --arg dir "$project_dir" --arg title "$chosen_name" \
  '{session_id: $id, cwd: $dir, hook_event_name: "SessionStart", source: "startup", session_title: $title}')"
run_channel_server "${plugin_dir}/dist/envoy-channel.js" "$session_id" "$config_dir"
await_title "$envoy_url" "$session_id" "$chosen_name" || fail "the chosen name did not reach the listener"
printf 'the listener holds %q for %s\n' "$chosen_name" "$session_id"

printf '\ncase 2: the session is renamed, and the next registration carries the new name\n'
run_hook session-title "$(jq -nc --arg id "$session_id" --arg title "$renamed" \
  '{session_id: $id, hook_event_name: "UserPromptSubmit", session_title: $title}')"
await_title "$envoy_url" "$session_id" "$renamed" || fail "the rename did not reach the listener"
printf 'the listener holds %q for %s\n' "$renamed" "$session_id"

printf '\ncase 3: the name is taken away, and the folder-and-short-id fallback returns\n'
run_hook session-title "$(jq -nc --arg id "$session_id" \
  '{session_id: $id, hook_event_name: "UserPromptSubmit"}')"
await_title "$envoy_url" "$session_id" "$fallback" || fail "the fallback did not return"
printf 'the listener holds %q for %s\n' "$fallback" "$session_id"

printf '\nthe dispatch command carries the same name on what this session writes\n'
run_hook session-title "$(jq -nc --arg id "$session_id" --arg title "$renamed" \
  '{session_id: $id, hook_event_name: "UserPromptSubmit", session_title: $title}')"
await_title "$envoy_url" "$session_id" "$renamed" || fail "the rename did not reach the listener a second time"
readonly stamp="${dispatch_state}/sessions/${session_id}/title"
[[ -f "$stamp" ]] || fail "no title was stamped for the dispatch command at ${stamp}"
[[ "$(cat "$stamp")" == "$renamed" ]] ||
  fail "the dispatch command's title is $(cat "$stamp"), not ${renamed}"
printf '%s holds %q\n' "$stamp" "$renamed"
stop_channel_server

printf '\nnegative control: the same recorded name against %s whole, its committed dist/envoy-channel.js and its own listener\n' "$base_rev"
base_commit="$(jj -R "$repo_root" log --no-graph -r "$base_rev" -T 'commit_id ++ "\n"')" ||
  fail "could not resolve BASE_REV ${base_rev}"
readonly base_commit
[[ "$base_commit" =~ ^[0-9a-f]{40}$ ]] || fail "BASE_REV ${base_rev} names no single revision: ${base_commit}"
readonly base_tree="${workdir}/base"
mkdir "$base_tree"
git --git-dir="$(jj -R "$repo_root" git root)" archive "$base_commit" \
  packages/envoy packages/claude-envoy/dist/envoy-channel.js | tar -x -C "$base_tree" ||
  fail "could not read packages/envoy and packages/claude-envoy/dist/envoy-channel.js at ${base_rev}"
# The base tree holds packages/envoy alone, which a go.work that GOWORK names would not list.
GOWORK=off go -C "${base_tree}/packages/envoy" build -o "${workdir}/base-envoy-listener" ./cmd/listener \
  >"${workdir}/base-build.log" 2>&1 ||
  fail "the Envoy listener of ${base_rev} did not build: $(cat "${workdir}/base-build.log")"
start_nats base-nats
readonly base_nats_url="$started_url"
start_listener "${workdir}/base-envoy-listener" "$base_nats_url" base-listener
readonly base_envoy_url="$started_url"
printf 'nats-server on %s and an Envoy listener built from %s on %s\n' \
  "${base_nats_url#nats://}" "$base_rev" "${base_envoy_url#http://}"
readonly base_config_dir="${workdir}/claude-config-base"
write_envoy_config "$base_config_dir" "$base_envoy_url" "$base_nats_url"
readonly control_id="smoke-title-0002"
readonly control_fallback="probe-project ${control_id:0:8}"
run_hook open-asks "$(jq -nc --arg id "$control_id" --arg dir "$project_dir" --arg title "$chosen_name" \
  '{session_id: $id, cwd: $dir, hook_event_name: "SessionStart", source: "startup", session_title: $title}')"
run_channel_server "${base_tree}/packages/claude-envoy/dist/envoy-channel.js" "$control_id" "$base_config_dir"
await_title "$base_envoy_url" "$control_id" "$control_fallback" ||
  fail "the base bundle did not register the fallback it is supposed to"
printf 'the base bundle registered %q and not %q\n' "$control_fallback" "$chosen_name"
stop_channel_server

printf '\nPASS: the chosen name registers, a rename replaces it, an unnamed session keeps the fallback, the dispatch command carries the same name, and the base bundle does none of it\n'
