// The Codex `SessionStart` hook's own bounds, in a module of their own so that a test can import
// them: codex-hook.ts runs the hook when it is the program Bun runs.
import { HOOK_WRITES_MS } from "../src/codex/codex-session-record"

/** How long the open-asks read may take before the summary says it is unavailable. */
export const OPEN_ASKS_TIMEOUT_MS = 3_000

/** Limit gate acquisition so the hook can report failure before Codex's 20-second timeout. */
export const SHARED_RECORD_TIMEOUT_MS = 3_000

/** What `SessionStart`'s reads of the codex process leave for the steps after them at their
 *  least: the record's writes, the shared record's gate and the open-asks read. */
export const AFTER_READS_MS = HOOK_WRITES_MS + SHARED_RECORD_TIMEOUT_MS + OPEN_ASKS_TIMEOUT_MS
