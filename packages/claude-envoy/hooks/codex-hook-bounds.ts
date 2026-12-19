/**
 * The Codex hook's whole budget. Codex ends `codex-hook.js session-start` and `session-end` at the
 * `timeout` codex/hooks/hooks.json gives each, and then drops everything the hook printed, so each
 * step of the hook takes its time from that timeout: the reads of the codex process, the record's
 * writes, the shared record's gate, the `!` token command and the open asks read. Only the hook and
 * its tests read these, and the plugin's MCP server loads no module that imports this one, so the
 * read of hooks.json below, which throws at import unless the file names each of the two commands
 * once, runs in the hook alone.
 */
import codexHooks from "../codex/hooks/hooks.json" with { type: "json" }

/** The `timeout` codex/hooks/hooks.json gives `event`'s `codex-hook.js <mode>` command, in ms.
 *  Codex reads the hook's timeout from that one file, so the steps the hook sizes from it
 *  (`hookDeadline`) follow it. */
function codexHookTimeoutMs(event: "SessionStart" | "SessionEnd", mode: string): number {
  const timeouts = codexHooks.hooks[event]
    .flatMap((group) => group.hooks)
    .filter((hook) => hook.command.endsWith(`codex-hook.js" ${mode}`))
    .map((hook) => hook.timeout)
  const [seconds] = timeouts
  if (timeouts.length !== 1 || seconds === undefined) {
    throw new Error(`codex/hooks/hooks.json names ${timeouts.length} codex-hook.js ${mode} hooks`)
  }
  return seconds * 1_000
}

/** The `timeout` codex/hooks/hooks.json gives the `SessionStart` hook, in ms. */
export const SESSION_START_HOOK_TIMEOUT_MS = codexHookTimeoutMs("SessionStart", "session-start")
/** The `timeout` codex/hooks/hooks.json gives the `SessionEnd` hook, in ms. */
export const SESSION_END_HOOK_TIMEOUT_MS = codexHookTimeoutMs("SessionEnd", "session-end")
/** How much earlier than Bun's own clock (`performance.now()`) Codex's clock for a hook starts: it
 *  runs `$SHELL -lc "bun …"`, and a login bash and Bun's start took 135 to 288 ms before Bun's
 *  clock began on the dev box at a load of 1,050, so this keeps over three times that. */
const HOOK_START_MARGIN_MS = 1_000
/** What a hook keeps of its time for the small writes after its reads. */
export const HOOK_WRITES_MS = 500

/** The `performance.now()` reading by which a hook whose Codex timeout is `timeoutMs` ends. */
export function hookDeadline(timeoutMs: number): number {
  return timeoutMs - HOOK_START_MARGIN_MS
}

/** Whole ms left now until `deadline`, a `performance.now()` reading; 0 once it has passed. */
export function timeLeft(deadline: number): number {
  return Math.max(0, Math.floor(deadline - performance.now()))
}

/** How long the open-asks read may take before the summary says it is unavailable. */
export const OPEN_ASKS_TIMEOUT_MS = 3_000

/** Limit gate acquisition so the hook can report failure before Codex's 20-second timeout. */
export const SHARED_RECORD_TIMEOUT_MS = 3_000

/** What `SessionStart`'s reads of the codex process leave for the steps after them at their
 *  least: the record's writes, the shared record's gate and the open-asks read. */
export const AFTER_READS_MS = HOOK_WRITES_MS + SHARED_RECORD_TIMEOUT_MS + OPEN_ASKS_TIMEOUT_MS
