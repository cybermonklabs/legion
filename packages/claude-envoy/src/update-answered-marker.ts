import { existsSync, mkdirSync, rmSync, writeFileSync } from "node:fs"
import { join } from "node:path"

/**
 * The mark a Claude Code Legion pane leaves once its `legion` tool's `ready_for_update` answered:
 * the pod is about to be replaced, so whatever a continued turn did would go with it, and the
 * daemon would see no turn end. The turn-end stale-ask check (`hooks/session-hook.ts`
 * `stop-open-asks`) continues no turn of a session that holds it.
 *
 * The tool runs in the pane's MCP server and the check in a hook process Claude Code starts at
 * each `Stop`, so the mark is a file both reach, in the session's Dispatch state directory
 * (`sessionDirectory`, `@legion/envoy-client/dispatch-session-directory`), rather than the
 * in-process record the Oh My Pi host keeps (`@legion/pi-shared/update-answered`). The server
 * clears it at the session's next `UserPromptSubmit` (`./legion-phase-hook`), the start of a run
 * the check may continue again. Only `node:fs` is imported, so the hook's bundle stays light.
 */

/** The marker's name in the session's Dispatch state directory. */
export const UPDATE_ANSWERED_MARKER = "update-answered"

/** Leaves the marker in `dir`, making the directory owner-only where it is missing. The file holds
 *  the time it was written, for a person reading the directory; only its presence decides. */
export function markUpdateAnswered(dir: string): void {
  mkdirSync(dir, { recursive: true, mode: 0o700 })
  writeFileSync(join(dir, UPDATE_ANSWERED_MARKER), `${new Date().toISOString()}\n`, { mode: 0o600 })
}

/** Whether `dir` holds the marker. */
export function updateAnsweredMarked(dir: string): boolean {
  return existsSync(join(dir, UPDATE_ANSWERED_MARKER))
}

/** Removes the marker from `dir`; a directory that holds none, or does not exist, is left as it
 *  was. */
export function clearUpdateAnswered(dir: string): void {
  rmSync(join(dir, UPDATE_ANSWERED_MARKER), { force: true })
}
