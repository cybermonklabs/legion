#!/usr/bin/env bash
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
# shellcheck source-path=SCRIPTDIR source=../../../scripts/e2e/lib/nats-server.sh
source "${repo_root}/scripts/e2e/lib/nats-server.sh"
# shellcheck source-path=SCRIPTDIR source=../../../scripts/e2e/lib/host-tools.sh
source "${repo_root}/scripts/e2e/lib/host-tools.sh"

fail() {
  printf 'FAIL: %s\n' "$*" >&2
  [[ -s "${workdir:-}/server.log" ]] && { printf -- '--- channel server log ---\n'; cat "${workdir}/server.log"; } >&2
  exit 1
}

for tool in bun curl jq go git jj; do
  command -v "$tool" >/dev/null 2>&1 || fail "$tool is required"
done

workdir="$(mktemp -d /tmp/claude-session-title.XXXXXX)"
readonly workdir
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

nats_version=$(GOWORK=off go -C "${repo_root}/packages/envoy" list -m -f '{{.Version}}' github.com/nats-io/nats-server/v2) ||
  fail "go list could not read the nats-server version packages/envoy/go.mod requires"
readonly nats_bin="${workdir}/nats-server"
build_nats_server "${repo_root}/packages/envoy" "$nats_version" "$nats_bin" >"${workdir}/nats-build.log" 2>&1 ||
  fail "nats-server ${nats_version}, the module packages/envoy links, did not build: $(cat "${workdir}/nats-build.log")"
floor_verdict=$(go run -C "${repo_root}/packages/envoy" ./natsversion/cmd/natsfloor "$nats_version") ||
  fail "could not ask natsversion whether the listener takes nats-server ${nats_version}"
[[ "$floor_verdict" == taken$'\t'* ]] ||
  fail "nats-server ${nats_version}, the one packages/envoy links: ${floor_verdict##*$'\t'}"

host_bin=$(host_tools "${workdir}/host-bin" bun) || fail "bun has no path of its own; host_tool said why above"
PATH="${host_bin}:${PATH}"

readonly plugin_dir="${workdir}/claude-envoy"
bun "${package_dir}/scripts/build.ts" --out "$plugin_dir" >"${workdir}/build.log" 2>&1 ||
  fail "the plugin did not build: $(cat "${workdir}/build.log")"

claim_nats_host "$workdir" || fail "no loopback address could be claimed for nats-server (above)"

start_nats() {
  local log="${workdir}/$1.log" pid port
  "$nats_bin" -js -a "$nats_host" -p -1 -sd "${workdir}/$1" >"$log" 2>&1 &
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

start_listener() {
  local log="${workdir}/$3.log" pid addr=""
  : >"$log"
  env PORT=0 ENVOY_LISTEN_HOST=127.0.0.1 ENVOY_MACHINE_ID=session-title-smoke NATS_URLS="$2" \
    "$1" >"$log" 2>&1 &
  pid=$!
  service_pids+=("$pid")
  for _ in $(seq 60); do
    addr="$(jq -Rr 'fromjson? | objects | select(.msg == "envoy-listener listening") | .addr' "$log")"
    [[ -n "$addr" ]] && break
    kill -0 "$pid" 2>/dev/null || fail "the listener exited at startup: $(cat "$log")"
    sleep 0.5
  done
  [[ -n "$addr" ]] || fail "the listener reported no address within 30s: $(cat "$log")"
  if [[ "$addr" == *:0 ]]; then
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
  go build $(scripts/nats-server-stamp.sh) -o "${workdir}/fixturebuckets" ./internal/testnats/cmd/fixturebuckets) ||
  fail "the Envoy listener or fixturebuckets did not build"
"${workdir}/fixturebuckets" -url "$nats_url" -private-projects-synced >"${workdir}/fixturebuckets.log" 2>&1 ||
  fail "fixturebuckets could not provision the smoke's nats-server: $(cat "${workdir}/fixturebuckets.log")"
start_listener "${workdir}/envoy-listener" "$nats_url" listener
readonly envoy_url="$started_url"
printf 'nats-server on %s and an Envoy listener built from this tree on %s\n' "${nats_url#nats://}" "${envoy_url#http://}"

readonly config_dir="${workdir}/claude-config"
readonly plugin_data="${workdir}/plugin-data"
readonly dispatch_state="${workdir}/dispatch-state"
readonly project_dir="${workdir}/probe-project"
mkdir -p "$config_dir" "$plugin_data" "$dispatch_state" "$project_dir"
write_envoy_config() {
  mkdir -p "$1"
  jq -n --arg envoy "$2" --arg nats "$3" --arg dispatch "http://127.0.0.1:1" \
    '{dispatch: {enabled: true, serverUrl: $dispatch, token: "session-title-smoke"},
      envoy: {enabled: true, url: $envoy, natsUrls: [$nats]}}' >"$1/envoy.json"
}
write_envoy_config "$config_dir" "$envoy_url" "$nats_url"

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
  wait "$server_pid" "$fifo_pid" 2>/dev/null || true
  server_pid=""
  fifo_pid=""
  rm -f "${workdir}/stdin"
  return 0
}

registered_title() {
  curl -fsS --max-time 5 "$1/v1/sessions" 2>/dev/null |
    jq -r --arg id "$2" '[.. | objects | select(.session_id? == $id)][0].title // empty'
}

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
