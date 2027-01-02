// Which CODEGRAPH_* names in the engine's own source change what an index holds (INFRA-6812 R12). The engine hash
// covers ENGINE_SETTINGS (engine.mjs); every other name that the engine's lib/dist holds is listed here with the reason
// it changes no stored row. coverage() scans the engine source itself, so the gate refuses an engine that reads a
// name that neither list holds (an upgrade that added a setting) or no longer reads an engine-affecting one: the hash
// then always covers every setting that the source reads and that changes an index.
import fs from "node:fs";
import path from "node:path";
import { ENGINE_SETTINGS } from "./engine.mjs";

const UI = "terminal or viewer output only";
const MCP = "MCP server, daemon or proxy behaviour; reads an index, never writes rows";
const INSTALL = "installer, upgrade or agent-instruction text; never indexes";
const TELEMETRY = "telemetry; never indexes";
const WORKERS = "worker count, pool size, batching or a wait; the rows written are the same";
const DEBUG = "debug or timing output only";
const WAL = "write-ahead-log checkpoint tuning; the committed rows are the same";
const WATCH = "file watching between commands; a full build or sync writes the same rows";
const LOCATION =
  "where the index lives, not what it holds (CODEGRAPH_DIR names the index directory)";
const PROCESS = "process supervision or relaunch guard; the rows written are the same";

// Reviewed against @colbymchenry/codegraph 1.6.4's lib/dist (INFRA-6812 f3, 2027-01-02).
export const OTHER_SETTINGS = {
  CODEGRAPH_ADAPTIVE_EXPLORE: MCP,
  CODEGRAPH_ALLOW_UNSAFE_NODE: PROCESS,
  CODEGRAPH_ASCII: UI,
  CODEGRAPH_BIN_DIR: INSTALL,
  CODEGRAPH_BROWSER: UI,
  CODEGRAPH_CATCHUP_GATE_TIMEOUT_MS: MCP,
  CODEGRAPH_DAEMON_CLIENT_SWEEP_MS: MCP,
  CODEGRAPH_DAEMON_HANDOVER: MCP,
  CODEGRAPH_DAEMON_IDLE_TIMEOUT_MS: MCP,
  CODEGRAPH_DAEMON_INSTALL_CHECK_MS: MCP,
  CODEGRAPH_DAEMON_INTERNAL: MCP,
  CODEGRAPH_DAEMON_MAX_IDLE_MS: MCP,
  CODEGRAPH_DAEMON_RETRY_MAX_MS: MCP,
  CODEGRAPH_DAEMON_RETRY_MS: MCP,
  CODEGRAPH_DAEMON_ROOT_CHECK_MS: MCP,
  CODEGRAPH_DAEMON_ROOT_GRACE_MS: MCP,
  CODEGRAPH_DEBUG: DEBUG,
  CODEGRAPH_DIR: LOCATION,
  CODEGRAPH_END: INSTALL,
  CODEGRAPH_EXPLORE_DEBUG: DEBUG,
  CODEGRAPH_EXPLORE_DEDUP: MCP,
  CODEGRAPH_EXPLORE_LINENUMS: MCP,
  CODEGRAPH_EXPLORE_ONE_SYMBOL: MCP,
  CODEGRAPH_FORCE_WATCH: WATCH,
  CODEGRAPH_HOST_PPID: PROCESS,
  CODEGRAPH_INSTALL_DIR: INSTALL,
  CODEGRAPH_INSTRUCTIONS_BLOCK: INSTALL,
  CODEGRAPH_KERNEL_DEBUG: DEBUG,
  CODEGRAPH_MAX_DIR_WATCHES: WATCH,
  CODEGRAPH_MCP_DEBUG: DEBUG,
  CODEGRAPH_MCP_LOG_ATTACH: MCP,
  CODEGRAPH_MCP_TOOLS: MCP,
  CODEGRAPH_NO_DAEMON: MCP,
  CODEGRAPH_NO_FAST_INIT: WORKERS,
  CODEGRAPH_NO_INSTALL_REFRESH: INSTALL,
  CODEGRAPH_NO_PARALLEL_RESOLVE: WORKERS,
  CODEGRAPH_NO_PROMPT_HOOK: INSTALL,
  CODEGRAPH_NO_REBIND: WORKERS,
  CODEGRAPH_NO_RELAUNCH: PROCESS,
  CODEGRAPH_NO_STORE_WORKER: WORKERS,
  CODEGRAPH_NO_UPDATE_CHECK: INSTALL,
  CODEGRAPH_NO_WAL_DEFER: WAL,
  CODEGRAPH_NO_WATCH: WATCH,
  CODEGRAPH_NO_WATCHDOG: MCP,
  CODEGRAPH_PARALLEL_RESOLVE_MIN: WORKERS,
  CODEGRAPH_PARSE_WORKERS: WORKERS,
  CODEGRAPH_PPID_POLL_MS: PROCESS,
  CODEGRAPH_PROCESS_LOOKUP_TIMEOUT_MS: MCP,
  CODEGRAPH_PROJECT_IDLE_TIMEOUT_MS: MCP,
  CODEGRAPH_PROMPT_HOOK: INSTALL,
  CODEGRAPH_PROMPT_HOOK_DAEMON_TIMEOUT_MS: MCP,
  CODEGRAPH_QUERY_BUSY_TIMEOUT_MS: MCP,
  CODEGRAPH_QUERY_POOL_SIZE: MCP,
  CODEGRAPH_QUERY_WORKER_ALLOW_TEST_CRASH: MCP,
  CODEGRAPH_RANK_NO_MULTITERM: MCP,
  CODEGRAPH_RESOLVER_CACHE_SIZE: WORKERS,
  CODEGRAPH_RESOLVE_PROFILE: DEBUG,
  CODEGRAPH_RESOLVE_WORKERS: WORKERS,
  CODEGRAPH_SECTION_END: INSTALL,
  CODEGRAPH_SECTION_START: INSTALL,
  CODEGRAPH_START: INSTALL,
  CODEGRAPH_STARTUP_HANDSHAKE_TIMEOUT_MS: MCP,
  CODEGRAPH_SYNTH_MIN_INTERVAL_MS: WORKERS,
  CODEGRAPH_SYNTH_TIMINGS: DEBUG,
  CODEGRAPH_TELEMETRY: TELEMETRY,
  CODEGRAPH_TELEMETRY_DEBUG: TELEMETRY,
  CODEGRAPH_TELEMETRY_ENDPOINT: TELEMETRY,
  CODEGRAPH_UI: UI,
  CODEGRAPH_UNICODE: UI,
  CODEGRAPH_VERSION: INSTALL,
  CODEGRAPH_VIEWER_PATH: UI,
  CODEGRAPH_WAL_HEAL_MB: WAL,
  CODEGRAPH_WAL_VALVE_DEBUG: DEBUG,
  CODEGRAPH_WAL_VALVE_MB: WAL,
  CODEGRAPH_WASM_RELAUNCHED: PROCESS,
  CODEGRAPH_WATCHDOG_TIMEOUT_MS: MCP,
  CODEGRAPH_WATCH_DEBOUNCE_MS: WATCH,
};

const TOKEN = /\bCODEGRAPH_[A-Z0-9_]*[A-Z0-9]\b/g;

// Every CODEGRAPH_* token in the engine's lib/dist/**/*.js: process.env.X, env.X through an alias, and constants that
// name a variable all hold the name as a token.
export function settingsInSource(root) {
  const found = new Set();
  const walk = (dir) => {
    for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
      const file = path.join(dir, entry.name);
      if (entry.isDirectory()) walk(file);
      else if (entry.isFile() && /\.(c|m)?js$/.test(entry.name))
        for (const match of fs.readFileSync(file, "utf8").matchAll(TOKEN)) found.add(match[0]);
    }
  };
  walk(path.join(root, "lib", "dist"));
  return [...found].sort();
}

// { read, engine, unclassified, stale } for the engine at root: read is what its source holds, engine the
// engine-affecting ones among them, unclassified those in neither list, stale the engine-affecting ones it no longer
// holds. ok when both of the last are empty.
export function coverage(root, { engineSettings = ENGINE_SETTINGS, other = OTHER_SETTINGS } = {}) {
  const read = settingsInSource(root);
  const engine = read.filter((name) => engineSettings.includes(name));
  const unclassified = read.filter((name) => !engineSettings.includes(name) && !(name in other));
  const stale = engineSettings.filter((name) => !read.includes(name));
  // An engine whose source holds no CODEGRAPH_ name at all reads no setting: the stale list then says nothing.
  const staleNow = read.length === 0 ? [] : stale;
  return {
    read,
    engine,
    unclassified,
    stale: staleNow,
    ok: unclassified.length === 0 && staleNow.length === 0,
  };
}
