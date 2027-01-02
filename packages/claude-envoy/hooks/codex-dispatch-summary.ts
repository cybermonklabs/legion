import { formatOpenAsksSummary } from "@legion/envoy-client/dispatch-execute"
import { registeredCodexSession } from "@legion/envoy-client/dispatch-session-directory"
import { commandTimeoutMs } from "@legion/envoy-client/envoy-config"
import { sessionConfigFile, sessionDispatchSettings } from "@legion/envoy-client/session-settings"
import { OPEN_ASKS_TIMEOUT_MS, timeLeft } from "./codex-hook-bounds"
import {
  leavesReadToReader,
  openAsksFromReader,
  readerEntryBeside,
  readOpenAsks,
} from "./detached-reader"

export async function codexDispatchSummary(
  input: { readonly session_id: string; readonly cwd: string },
  deadline: number,
  note: string,
  userAgent: string,
  source: string,
): Promise<void> {
  const chosen = sessionConfigFile("codex", process.env)
  const session = registeredCodexSession(process.env) ?? input.session_id
  let commandKept = false
  const { dispatch, warnings } = await sessionDispatchSettings(chosen, process.env, {
    cwd: input.cwd,
    session,
    commands: () => {
      if (timeLeft(deadline) >= commandTimeoutMs(process.env) + OPEN_ASKS_TIMEOUT_MS) return "run"
      commandKept = true
      return "kept"
    },
  })
  for (const warning of warnings) process.stdout.write(`${source}: ${warning}\n`)
  if (!dispatch.enabled) {
    if (dispatch.error !== null) {
      const why = commandKept ? " (too little of this hook's time was left to run a command)" : ""
      process.stdout.write(`Dispatch authored-ask summary unavailable${why}: ${dispatch.error}\n`)
    }
    return
  }
  process.stdout.write(`${note}\n\n`)
  const asksMs = Math.min(OPEN_ASKS_TIMEOUT_MS, timeLeft(deadline))
  if (asksMs === 0) {
    process.stdout.write(
      "Dispatch authored-ask summary unavailable: this hook's time ran out before it could read the open asks\n",
    )
    return
  }
  const read = leavesReadToReader(dispatch)
    ? await openAsksFromReader({
        entry: readerEntryBeside(import.meta.url),
        session,
        cwd: input.cwd,
        host: "codex",
        dispatchUrl: dispatch.url,
        waitMs: asksMs,
      })
    : await readOpenAsks(dispatch, session, {
        deadlineMs: asksMs,
        userAgent,
      })
  process.stdout.write(
    "snapshot" in read
      ? `Dispatch authored-ask summary:\n${formatOpenAsksSummary(read.snapshot, dispatch.publicUrl ?? dispatch.url, { asOf: read.asOf })}\n`
      : `Dispatch authored-ask summary unavailable: ${read.reason}\n`,
  )
}
