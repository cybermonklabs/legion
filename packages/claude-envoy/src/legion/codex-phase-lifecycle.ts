import { isAbsolute, join } from "node:path"
import { createInterface, type Interface } from "node:readline"
import { setTimeout as delay } from "node:timers/promises"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { sessionConfigFile, sessionEnvoySettings } from "@legion/envoy-client/session-settings"
import { createEnvoyClient, withoutCredentialOncePerSession } from "@legion/envoy-client/transport"
import { LegionDaemonApiError, type LegionDaemonClient, withBound } from "@legion/pi-shared/daemon-client"
import type { ClaimCapability } from "@legion/pi-shared/legion-phase-ops"
import { createPhaseReminder } from "@legion/pi-shared/phase-reminder"
import { type PhaseStallEntry, phaseStallEntryFrom } from "@legion/pi-shared/phase-stall"
import { stallLimits } from "@legion/pi-shared/stall-limits"
import { z } from "zod"
import { configuredValue } from "../claude-session"
import {
  codexRelayDeliveryWasHandled,
  fitArgument,
  isCodexQueueRemote,
  queueMessage,
  readCodexRelayDelivery,
} from "../codex/codex-cli"
import { hookTakeState } from "../codex/codex-inbox"
import { writeAtomicStateFile } from "../session-state"
import { clearUpdateAnswered, updateAnsweredMarked } from "../update-answered-marker"
import { completeCodexHookNews, readCodexPhaseNews } from "./codex-phase-news"
import { readPrivateRoleState } from "./codex-role-binding"

const TURN_OUTCOME_BOUND_MS = 2_000
const TURN_OUTCOME_ATTEMPTS = 3

const TurnOutcome = z.strictObject({
  sequence: z.number().int().positive(),
  providerError: z
    .strictObject({
      message: z.string().min(1),
      httpStatus: z.number().int().min(400).max(599).optional(),
      code: z.literal("cyber_policy").optional(),
    })
    .optional(),
})

const TurnEvent = z.discriminatedUnion("event", [
  z.strictObject({ event: z.literal("probe") }),
  z.strictObject({ event: z.literal("tool-call") }),
  z.strictObject({ event: z.literal("turn-started"), text: z.string().optional() }),
  z.strictObject({
    event: z.literal("turn-input"),
    text: z.string(),
    clientId: z.string().optional(),
  }),
  z.strictObject({
    event: z.literal("turn-ended"),
    lastAssistantText: z.string().optional(),
    refused: z.boolean().optional(),
    outcome: z.unknown().optional(),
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
  const remote = env["LEGION_CODEX_QUEUE_REMOTE"]
  if (!isAbsolute(deps.executable) || !isCodexQueueRemote(remote)) {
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
  const phaseSource = { home: deps.home, ...claim }
  const restoredState = typeof restored === "object" && restored !== null ? restored : undefined
  let observedWaitId =
    restoredState !== undefined && "observedWaitId" in restoredState &&
    typeof restoredState.observedWaitId === "string"
      ? restoredState.observedWaitId
      : undefined
  const initialEntry = phaseStallEntryFrom(restoredState)
  let currentEntry: PhaseStallEntry = initialEntry ?? { state: "active", count: 0, reported: false }
  const stopping = new AbortController()
  let timer: ReturnType<typeof setTimeout> | undefined
  let writing = Promise.resolve()
  let stateWriteFailed = false
  let lastReminder: { readonly input: string; readonly message: string } | undefined
  let lastInput: string | undefined
  const nativeInputs = new Set<string>()
  let turn: "queued" | "prompted" | undefined
  let reportedSequence = 0
  const warn = (message: string): void => {
    process.stderr.write(`${message}\n`)
  }
  const parentSession = (): string => claim.sessionID
  const envoy = await sessionEnvoySettings(sessionConfigFile("codex", env), env, {
    cwd: process.cwd(),
    nats: false,
    session: parentSession,
  })
  const publish = envoy.enabled
    ? createEnvoyClient({
        baseUrl: envoy.url,
        credential: envoy.credential,
        noCredential: envoy.noCredential,
        withoutCredential: withoutCredentialOncePerSession(warn, parentSession),
        stopping: () => stopping.signal.aborted,
        fetch: (url, init) =>
          fetch(url, {
            ...init,
            signal: init?.signal
              ? AbortSignal.any([stopping.signal, init.signal])
              : stopping.signal,
          }),
      }).publish
    : undefined
  const log = { warn, debug: () => undefined }
  const saveEntry = (entry: PhaseStallEntry): void => {
    if (stopping.signal.aborted) return
    currentEntry = entry
    const contents = JSON.stringify({ ...entry, observedWaitId })
    writing = writing
      .then(async () => {
        await writeAtomicStateFile(deps.stateFile, contents)
        stateWriteFailed = false
      })
      .catch(() => {
        stateWriteFailed = true
        warn("legion: could not persist the Codex phase reminder state")
      })
  }
  const stateSaved = async (): Promise<void> => {
    await writing
    if (stateWriteFailed) throw new Error("The Codex phase state was not saved")
  }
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
    saveEntry,
    claim: () => (stopping.signal.aborted ? undefined : claim),
    readOwed: (request, signal) =>
      daemon.owed(request, { signal: AbortSignal.any([stopping.signal, signal]) }),
    readTask: (request, signal) =>
      daemon.task(request, { signal: AbortSignal.any([stopping.signal, signal]) }),
    reportNews: (request, signal) =>
      daemon.waitNews(request, { signal: AbortSignal.any([stopping.signal, signal]) }),
    wakeChanged: () => undefined,
    publisher: async () => publish,
    project: configuredValue(env["LEGION_PROJECT"]),
    limits: stallLimits(env, log, claim.role),
    log,
  })
  reminder.restore(initialEntry)

  const applyPhaseNews = async (includeHookTakes = true): Promise<void> => {
    const phase = await readCodexPhaseNews(phaseSource, includeHookTakes)
    if (phase.wait !== null && phase.wait.id !== observedWaitId) {
      observedWaitId = phase.wait.id
      reminder.waitDeclared(phase.wait.id, { wakeAt: phase.wait.wakeAt, keepPendingNews: true })
      saveEntry(currentEntry)
    }
    for (const receipt of phase.hooks) {
      const take = await hookTakeState(receipt.inbox, receipt.entry)
      if (take === "waiting") continue
      if (take === "hook") {
        await reminder.news(undefined, { id: receipt.waitId ?? undefined })
        await stateSaved()
      }
      await completeCodexHookNews(phaseSource, receipt)
    }
  }

  const inputStarted = async (text: string, clientId?: string): Promise<void> => {
    if (clientId === undefined) {
      if (lastInput === text) return
      lastInput = text
    } else {
      if (nativeInputs.has(clientId)) return
      nativeInputs.add(clientId)
    }
    const delivery =
      clientId === undefined
        ? undefined
        : await readCodexRelayDelivery(deps.home, claim.sessionID, clientId)
    if (
      delivery === undefined &&
      clientId !== undefined &&
      (await codexRelayDeliveryWasHandled(deps.home, claim.sessionID, clientId))
    ) return
    if (delivery === undefined && turn === "queued" && text === lastReminder?.input) {
      await reminder.inputStarted(lastReminder.message)
      lastReminder = undefined
      return
    }
    clearUpdateAnswered(deps.updateDirectory)
    const waitId = delivery?.waitId === undefined ? reminder.waitId() : delivery.waitId ?? undefined
    if (delivery !== undefined && delivery.waitId === undefined) await delivery.bindWait(waitId ?? null)
    await reminder.news(delivery?.deliveryKey, { id: waitId })
    await stateSaved()
    await delivery?.remove()
  }
  const reportOutcome = async (data: unknown, carried: string | undefined): Promise<void> => {
    if (data === undefined) return
    const outcome = TurnOutcome.safeParse(data)
    if (!outcome.success) {
      warn("legion: the Codex bridge sent an invalid turn outcome")
      return
    }
    const { sequence, providerError } = outcome.data
    if (sequence <= reportedSequence) return
    for (let attempt = 1; attempt <= TURN_OUTCOME_ATTEMPTS; attempt += 1) {
      try {
        await withBound(
          (signal) =>
            daemon.turnOutcome(
              {
                claimToken: claim.claimToken,
                sessionId: claim.sessionID,
                secret: claim.secret,
                generation: claim.generation,
                sequence,
                outcome: providerError === undefined ? "clean" : "refused",
                unprompted: true,
                carried,
                ...providerError,
              },
              { signal: AbortSignal.any([stopping.signal, signal]) },
            ),
          TURN_OUTCOME_BOUND_MS,
        )
        reportedSequence = sequence
        return
      } catch (error: unknown) {
        if (stopping.signal.aborted) return
        if (error instanceof LegionDaemonApiError && error.status < 500) break
        if (attempt < TURN_OUTCOME_ATTEMPTS) await delay(100 * attempt, undefined, { signal: stopping.signal })
      }
    }
    throw new Error("The Codex turn outcome did not reach the daemon")
  }
  let events: Interface | undefined
  try {
    await applyPhaseNews(false)
    await stateSaved()
    void reminder.armResumeReminder().catch(() => warn("legion: Codex resume reminder failed"))
    events = createInterface({ input: process.stdin, crlfDelay: Infinity })
    process.stdout.write("ready\n")
    for await (const line of events) {
      const event = TurnEvent.parse(JSON.parse(line))
      switch (event.event) {
        case "probe":
          await applyPhaseNews()
          break
        case "tool-call":
          if (turn !== undefined) reminder.apply({ kind: "tool-call" })
          break
        case "turn-started":
          turn = event.text === undefined ? "queued" : "prompted"
          lastInput = undefined
          nativeInputs.clear()
          reminder.turnStarted()
          clearTimeout(timer)
          await applyPhaseNews()
          if (event.text !== undefined) await inputStarted(event.text)
          break
        case "turn-input":
          if (turn !== undefined) {
            await applyPhaseNews()
            await inputStarted(event.text, event.clientId)
          }
          break
        case "turn-ended": {
          if (turn === undefined) break
          const carried = reminder.turnCarried()
          const report = turn === "queued"
          turn = undefined
          if (report) await reportOutcome(event.outcome, carried)
          await applyPhaseNews()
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
      await stateSaved()
      process.stdout.write("handled\n")
    }
  } catch {
    throw new Error("The Codex phase reminder could not use the bridge's turn events")
  } finally {
    events?.close()
    stopping.abort()
    clearTimeout(timer)
    await writing
  }
}
