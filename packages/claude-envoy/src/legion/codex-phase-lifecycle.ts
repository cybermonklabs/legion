import { isAbsolute, join } from "node:path"
import { createInterface } from "node:readline"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import type { LegionDaemonClient } from "@legion/pi-shared/daemon-client"
import type { ClaimCapability } from "@legion/pi-shared/legion-phase-ops"
import { createPhaseReminder } from "@legion/pi-shared/phase-reminder"
import { phaseStallEntryFrom } from "@legion/pi-shared/phase-stall"
import { stallLimits } from "@legion/pi-shared/stall-limits"
import { z } from "zod"
import { fitArgument, isCodexQueueRemote, queueMessage } from "../codex/codex-cli"
import { writeAtomicStateFile } from "../session-state"
import { clearUpdateAnswered, updateAnsweredMarked } from "../update-answered-marker"
import { readPrivateRoleState } from "./codex-role-binding"

const TurnEvent = z.discriminatedUnion("event", [
  z.strictObject({ event: z.literal("turn-started"), text: z.string().optional() }),
  z.strictObject({ event: z.literal("turn-input"), text: z.string() }),
  z.strictObject({
    event: z.literal("turn-ended"),
    lastAssistantText: z.string().optional(),
    refused: z.boolean().optional(),
  }),
])

/** Run the phase reminder for root turn events supplied by the native bridge on stdin. */
export async function runCodexPhaseLifecycle(deps: {
  readonly executable: string
  readonly home: string
  readonly stateFile: string
  readonly updateDirectory: string
  readonly claim: ClaimCapability
  readonly daemon: LegionDaemonClient
}): Promise<void> {
  const env = process.env
  if (!isAbsolute(deps.executable) || !isCodexQueueRemote(env["LEGION_CODEX_QUEUE_REMOTE"])) {
    throw new Error("The Codex phase reminder requires the native executable and private queue")
  }
  const queueEnv = { ...env }
  delete queueEnv["LEGION_BOOT_TOKEN_FILE"]
  delete queueEnv["LEGION_CODEX_CLAIM_FILE"]
  const command = { executable: deps.executable, codexHome: deps.home, env: queueEnv }
  const restored = await readPrivateRoleState(deps.stateFile, "Codex phase state").catch(
    (error) => {
      if (hasErrnoCode(error, "ENOENT")) return undefined
      throw new Error("The Codex phase reminder could not read its private state")
    },
  )
  const { claim, daemon } = deps
  const stopping = new AbortController()
  let timer: ReturnType<typeof setTimeout> | undefined
  let writing = Promise.resolve()
  let lastReminder: { readonly input: string; readonly message: string } | undefined
  let lastInput: string | undefined
  let turning = false
  const warn = (message: string): void => {
    process.stderr.write(`${message}\n`)
  }
  const log = { warn, debug: () => undefined }
  const reminder = createPhaseReminder({
    async sendReminder(text) {
      if (stopping.signal.aborted) throw new Error("The native Codex worker is stopping")
      const input = fitArgument(text, join(deps.home, "legion-messages"))
      lastReminder = { input, message: text }
      await queueMessage(command, claim.sessionID, input)
    },
    retainsCards: true,
    armTimer(callback, delay) {
      if (stopping.signal.aborted) return
      clearTimeout(timer)
      timer = setTimeout(() => {
        void Promise.resolve()
          .then(callback)
          .catch(() => warn("legion: Codex phase reminder failed"))
      }, delay)
    },
    saveEntry(entry) {
      writing = writing
        .then(() => writeAtomicStateFile(deps.stateFile, JSON.stringify(entry)))
        .catch(() => warn("legion: could not persist the Codex phase reminder state"))
    },
    claim: () => (stopping.signal.aborted ? undefined : claim),
    readOwed: (request, signal) =>
      daemon.owed(request, { signal: AbortSignal.any([stopping.signal, signal]) }),
    readTask: (request, signal) =>
      daemon.task(request, { signal: AbortSignal.any([stopping.signal, signal]) }),
    reportNews: (request, signal) =>
      daemon.waitNews(request, { signal: AbortSignal.any([stopping.signal, signal]) }),
    wakeChanged: () => undefined,
    publisher: async () => undefined,
    project: env["LEGION_PROJECT"],
    limits: stallLimits(env, log, claim.role),
    log,
  })
  if (restored !== null && typeof restored === "object") {
    reminder.restore(phaseStallEntryFrom(restored))
  }
  void reminder.armResumeReminder().catch(() => warn("legion: Codex resume reminder failed"))

  const inputStarted = async (text: string): Promise<void> => {
    if (lastInput === text) return
    lastInput = text
    if (text === lastReminder?.input) {
      await reminder.inputStarted(lastReminder.message)
      lastReminder = undefined
    } else {
      clearUpdateAnswered(deps.updateDirectory)
      await reminder.news()
    }
  }
  const events = createInterface({ input: process.stdin, crlfDelay: Infinity })
  try {
    for await (const line of events) {
      const event = TurnEvent.parse(JSON.parse(line))
      switch (event.event) {
        case "turn-started":
          turning = true
          lastInput = undefined
          reminder.turnStarted()
          clearTimeout(timer)
          if (event.text !== undefined) await inputStarted(event.text)
          break
        case "turn-input":
          if (turning) await inputStarted(event.text)
          break
        case "turn-ended":
          if (!turning) break
          turning = false
          if (updateAnsweredMarked(deps.updateDirectory)) {
            reminder.apply({ kind: "update-answered" })
          }
          await reminder.settleClosed(
            event.refused === true
              ? { kind: "refused", message: "" }
              : { kind: "settle", lastAssistantText: event.lastAssistantText ?? "" },
          )
          break
      }
    }
  } catch {
    throw new Error("The Codex phase reminder could not use the bridge's turn events")
  } finally {
    events.close()
    stopping.abort()
    clearTimeout(timer)
    await writing
  }
}
