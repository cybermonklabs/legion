import codexHooks from "../codex/hooks/hooks.json" with { type: "json" }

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

export const SESSION_START_HOOK_TIMEOUT_MS = codexHookTimeoutMs("SessionStart", "session-start")
export const SESSION_END_HOOK_TIMEOUT_MS = codexHookTimeoutMs("SessionEnd", "session-end")
const HOOK_START_MARGIN_MS = 1_000
export const HOOK_WRITES_MS = 500

export function hookDeadline(timeoutMs: number): number {
  return timeoutMs - HOOK_START_MARGIN_MS
}

export function timeLeft(deadline: number): number {
  return Math.max(0, Math.floor(deadline - performance.now()))
}

export const OPEN_ASKS_TIMEOUT_MS = 3_000

export const SHARED_RECORD_TIMEOUT_MS = 3_000

export const AFTER_READS_MS = HOOK_WRITES_MS + SHARED_RECORD_TIMEOUT_MS + OPEN_ASKS_TIMEOUT_MS
