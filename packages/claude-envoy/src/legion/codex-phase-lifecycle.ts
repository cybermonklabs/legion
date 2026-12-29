import { dirname, isAbsolute, join } from "node:path"
import { createInterface, type Interface } from "node:readline"
import { setTimeout as delay } from "node:timers/promises"
import type { LegionOwed } from "@legion/contracts/legion-api"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"
import { sessionConfigFile, sessionEnvoySettings } from "@legion/envoy-client/session-settings"
import { createEnvoyClient, withoutCredentialOncePerSession } from "@legion/envoy-client/transport"
import {
  LegionDaemonApiError,
  type LegionDaemonClient,
  type OwedInput,
  withBound,
} from "@legion/pi-shared/daemon-client"
import type { ClaimCapability } from "@legion/pi-shared/legion-phase-ops"
import { createPhaseReminder, OWED_READ_BOUND_MS } from "@legion/pi-shared/phase-reminder"
import { type PhaseStallEntry, phaseStallEntryFrom } from "@legion/pi-shared/phase-stall"
import { stallLimits } from "@legion/pi-shared/stall-limits"
import { z } from "zod"
import { configuredValue } from "../claude-session"
import {
  type CodexRelayDelivery,
  type CodexRelayNewsTarget,
  codexRelayDeliveryWasHandled,
  fitArgument,
  isCodexQueueRemote,
  queueMessage,
  readCodexRelayDelivery,
  readRecoverableCodexRelayDeliveries,
} from "../codex/codex-cli"
import { hookTakeState, retryHookTake } from "../codex/codex-inbox"
import { writeAtomicStateFile } from "../session-state"
import { recordTakenMessage } from "../taken-messages"
import { clearUpdateAnswered, readUpdateAnsweredMark } from "../update-answered-marker"
import {
  type CodexWaitDeclaration,
  completeCodexHookNews,
  confirmCodexHookTake,
  confirmCodexWait,
  type HookNews,
  hasCompetingCodexWait,
  readCodexPhaseNews,
  readCodexWait,
  readCodexWaitBeforeOwed,
  readPriorCodexWait,
  recordManagedCodexNativeTake,
  releaseCodexHookTake,
  retireCodexWait,
  returnCodexHookTake,
  writeCodexObservedWait,
} from "./codex-phase-news"
import { readPrivateRoleState } from "./codex-role-binding"

const TURN_OUTCOME_BOUND_MS = 2_000
const TURN_OUTCOME_ATTEMPTS = 3

const STALE_PLUGIN_REFUSAL =
  /^pi-legion (?:registered no daemon API contract|speaks daemon API contract [1-9]\d*); this daemon requires [1-9]\d*: the daemon is relaunching this process onto the current plugin$/u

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
  z.strictObject({
    event: z.literal("hook-context"),
    turnId: z.string().min(1),
    digest: z.string().regex(/^[a-f0-9]{64}$/),
  }),
  z.strictObject({ event: z.literal("turn-started"), text: z.string().optional() }),
  z.strictObject({
    event: z.literal("turn-input"),
    text: z.string(),
    clientId: z.string().optional(),
  }),
  z.strictObject({
    event: z.literal("turn-ended"),
    turnId: z.string().optional(),
    lastAssistantText: z.string().optional(),
    refused: z.boolean().optional(),
    outcome: z.unknown().optional(),
  }),
])

function parseTurnEvent(line: string): z.output<typeof TurnEvent> {
  let sent: unknown
  try {
    sent = JSON.parse(line)
  } catch {
    throw new Error("the bridge sent a line that is not JSON")
  }
  const event = TurnEvent.safeParse(sent)
  if (event.success) return event.data
  const faults = event.error.issues.map(({ path, message }) =>
    path.length === 0 ? message : `${path.join(".")}: ${message}`,
  )
  throw new Error(`the bridge sent an event that this program does not know: ${faults.join("; ")}`)
}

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
    (error: unknown) => {
      if (hasErrnoCode(error, "ENOENT")) return undefined
      throw new Error(
        `The Codex phase reminder could not read ${deps.stateFile}: ${messageFor(error)}`,
      )
    },
  )
  const { claim, daemon } = deps
  const stopping = new AbortController()
  const inputEnded = new AbortController()
  const phaseSource = {
    home: deps.home,
    ...claim,
    retryLockedUntil: AbortSignal.any([stopping.signal, inputEnded.signal]),
  }
  const restoredState = typeof restored === "object" && restored !== null ? restored : undefined
  let observedWaitId =
    restoredState !== undefined &&
    "observedWaitId" in restoredState &&
    typeof restoredState.observedWaitId === "string"
      ? restoredState.observedWaitId
      : undefined
  const initialEntry = phaseStallEntryFrom(restoredState)
  let currentEntry: PhaseStallEntry = initialEntry ?? { state: "active", count: 0, reported: false }
  let timer: ReturnType<typeof setTimeout> | undefined
  let writing = Promise.resolve()
  let stateWriteFailed = false
  let lastReminder: { readonly input: string; readonly message: string } | undefined
  let lastInput: string | undefined
  const nativeInputs = new Set<string>()
  let turn: "queued" | "prompted" | undefined
  let owedWaitId: string | undefined
  let unjournaledTurnWait: string | undefined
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
      .catch((error: unknown) => {
        stateWriteFailed = true
        warn(`legion: could not persist the Codex phase reminder state: ${messageFor(error)}`)
      })
  }
  const stateSaved = async (): Promise<void> => {
    await writing
    if (stateWriteFailed) throw new Error("The Codex phase state was not saved")
  }
  const readOwed = async (request: OwedInput, signal: AbortSignal, reconcilePublished = false) => {
    const { publication, wait, confirmedId } = await readCodexWaitBeforeOwed(phaseSource)
    const bound = AbortSignal.any([stopping.signal, signal])
    const answer = await withBound(
      (late) => daemon.owed(request, { signal: AbortSignal.any([bound, late]) }),
      OWED_READ_BOUND_MS,
    )
    if (bound.aborted) return answer

    // An empty reply for a retained terminal session does not inspect the wait record.
    const live = answer.owes || answer.architect !== undefined || answer.wait !== undefined
    if (live && confirmedId !== null && answer.wait?.id !== confirmedId) {
      await retireCodexWait(phaseSource, confirmedId, bound)
    }
    if (reconcilePublished && wait?.id === null && !wait.refused && !bound.aborted) {
      const current = await readCodexPhaseNews(phaseSource, false)
      if (
        current.publication === publication &&
        current.wait?.sequence === wait.sequence &&
        !bound.aborted
      ) {
        await confirmObservedDeclaration(wait, answer.wait)
      }
    }
    return answer
  }
  const observeOwedWait = (waitId: string | undefined): void => {
    if (owedWaitId === waitId || stopping.signal.aborted) return
    writeCodexObservedWait(phaseSource, waitId)
    owedWaitId = waitId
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
    readOwed: (request, signal) => readOwed(request, signal, true),
    observeOwedWait,
    clearObservedOwedWait(waitId) {
      if (waitId === owedWaitId) observeOwedWait(undefined)
    },
    readTask: (request, signal) =>
      daemon.task(request, { signal: AbortSignal.any([stopping.signal, signal]) }),
    async reportNews(request, signal) {
      const result = await daemon.waitNews(request, {
        signal: AbortSignal.any([stopping.signal, signal]),
      })
      const taskWait =
        request.signal !== undefined ||
        (currentEntry.waitId === request.waitId && currentEntry.taskWait === true)
      if (!result.updateAsk && (!taskWait || result.ended)) {
        await retireCodexWait(phaseSource, request.waitId)
      }
      return result
    },
    wakeChanged: () => undefined,
    publisher: async () => publish,
    project: configuredValue(env["LEGION_PROJECT"]),
    limits: stallLimits(env, log),
    log,
  })
  reminder.restore(initialEntry)

  let observedViewId: string | undefined
  const observeWait = ({ id, wakeAt, view }: CodexWaitDeclaration): void => {
    if (id === null || (id === observedWaitId && (view === undefined || id === observedViewId)))
      return
    observedWaitId = id
    observedViewId = view?.id
    reminder.waitDeclared(id, {
      wakeAt,
      keepPendingNews: true,
      ...(view === undefined ? {} : { view }),
    })
    saveEntry(currentEntry)
  }

  async function confirmObservedDeclaration(
    declaration: CodexWaitDeclaration,
    heldWait: LegionOwed["wait"],
  ): Promise<boolean> {
    const expected = declaration.wakeOn
    const actual = heldWait?.wakeOn
    if (
      heldWait?.wakeAt === undefined ||
      heldWait.waitingOn !== declaration.waitingOn ||
      Date.parse(heldWait.wakeAt) !== Date.parse(declaration.wakeAt) ||
      (expected !== undefined &&
        (expected?.topic !== actual?.topic ||
          expected?.run_id !== actual?.run_id ||
          expected?.run_attempt !== actual?.run_attempt ||
          expected?.sha !== actual?.sha)) ||
      (await hasCompetingCodexWait(phaseSource, declaration, heldWait.id))
    )
      return false
    await confirmCodexWait(phaseSource, declaration.sequence, heldWait, heldWait.wakeAt, true)
    return true
  }

  const resolveNewsWait = async (
    target: CodexRelayNewsTarget,
  ): Promise<string | null | undefined> => {
    if (target.kind === "wait") return target.id
    const declaration = await readCodexWait(phaseSource, target.sequence)
    if (declaration === null) return undefined
    if (declaration.refused !== 0) {
      const prior = await readPriorCodexWait(phaseSource, declaration.sequence)
      return prior == null
        ? prior
        : resolveNewsWait({ kind: "declaration", sequence: prior.sequence })
    }
    const current = await readCodexPhaseNews(phaseSource, false)
    if (declaration.id !== null) {
      if (current.wait?.sequence === target.sequence) observeWait(declaration)
      return declaration.id
    }
    const { claimToken, sessionID: sessionId, secret } = claim
    const request = { claimToken, sessionId, secret }
    const answer = await readOwed(request, stopping.signal).catch(() => {
      warn("legion: the pending Codex wait declaration could not be reconciled")
      return undefined
    })
    if (!(await confirmObservedDeclaration(declaration, answer?.wait))) return undefined
    const confirmed = await readCodexWait(phaseSource, target.sequence)
    if (confirmed?.id == null) return undefined
    const latest = await readCodexPhaseNews(phaseSource, false)
    if (latest.wait?.sequence === target.sequence) observeWait(confirmed)
    return confirmed.id
  }

  const ignoredUpdateMarks = new Set<string>()
  const returnHookTake = async (receipt: HookNews, waiting: boolean): Promise<void> => {
    if (receipt.reservation === null) {
      if (!waiting) await retryHookTake(receipt.inbox, receipt.entry)
    } else if (waiting) {
      await releaseCodexHookTake(phaseSource, receipt.inbox, receipt.entry, receipt.reservation)
    } else {
      await returnCodexHookTake(phaseSource, receipt.inbox, receipt.entry, receipt.reservation)
    }
  }

  const applyPhaseNews = async (
    options: {
      readonly declarationsOnly?: boolean
      readonly hook?: { readonly turnId: string; readonly digest: string }
      readonly endedTurn?: string
    } = {},
  ) => {
    const phase = await readCodexPhaseNews(phaseSource, options.declarationsOnly !== true)
    if (phase.wait !== null) observeWait(phase.wait)
    for (const receipt of phase.hooks) {
      const take = await hookTakeState(receipt.inbox, receipt.entry)
      if (take !== "hook" || receipt.messageId === null) continue
      const pluginData = dirname(dirname(receipt.inbox))
      const taken = { sessionId: claim.sessionID, messageId: receipt.messageId }
      if (receipt.hostConfirmed === 0) {
        const hook = options.hook
        if (
          hook === undefined ||
          receipt.generation !== claim.generation ||
          receipt.turnId !== hook.turnId ||
          receipt.outputDigest !== hook.digest
        ) {
          if (receipt.turnId === options.endedTurn) await returnHookTake(receipt, false)
          continue
        }
        if (!(await confirmCodexHookTake(phaseSource, receipt))) continue
      }
      if (receipt.updateMark !== null) ignoredUpdateMarks.add(receipt.updateMark)
      await recordTakenMessage(pluginData, taken)
      const target: CodexRelayNewsTarget =
        receipt.waitId === null && receipt.declaration !== null
          ? { kind: "declaration", sequence: receipt.declaration }
          : { kind: "wait", id: receipt.waitId }
      const waitId = await resolveNewsWait(target)
      if (waitId === undefined) continue
      await reminder.news(undefined, { id: waitId ?? undefined })
      await stateSaved()
      await completeCodexHookNews(phaseSource, receipt)
    }
    return phase.wait
  }

  const requeueUnconfirmedHookTakes = async (): Promise<void> => {
    const phase = await readCodexPhaseNews(phaseSource, true)
    for (const receipt of phase.hooks) {
      if (receipt.generation >= claim.generation || receipt.hostConfirmed !== 0) continue
      const take = await hookTakeState(receipt.inbox, receipt.entry)
      if (take === "hook" || take === "waiting") await returnHookTake(receipt, take === "waiting")
    }
  }

  const reportRelayDelivery = async (
    delivery: CodexRelayDelivery,
    live: { target: CodexRelayNewsTarget; unjournaledWait: string | undefined } | undefined,
    deferReport = false,
  ): Promise<void> => {
    let binding = delivery.binding ?? delivery.prepared
    if (binding === undefined) {
      const sequence = delivery.declarationSequence
      let target: CodexRelayNewsTarget
      if (sequence === undefined) {
        target = live?.target ?? { kind: "wait", id: null }
      } else if (sequence === 0) {
        target = { kind: "wait", id: delivery.observedWaitId ?? live?.unjournaledWait ?? null }
      } else if ((await readCodexWait(phaseSource, sequence))?.retired) {
        target = { kind: "wait", id: null }
      } else {
        target = { kind: "declaration", sequence }
      }
      binding = { claimToken: claim.claimToken, generation: claim.generation, target }
    }
    if (binding.claimToken !== claim.claimToken || binding.generation > claim.generation) return
    if (delivery.updateMark !== undefined) ignoredUpdateMarks.add(delivery.updateMark)
    if (delivery.binding === undefined) await delivery.bindWait(binding)
    if (delivery.consumed) await recordManagedCodexNativeTake(phaseSource, delivery.clientId)
    const waitId = await resolveNewsWait(binding.target)
    if (waitId === undefined) return
    if (binding.target.kind === "declaration") {
      await delivery.bindWait({ ...binding, target: { kind: "wait", id: waitId } })
    }
    await reminder.news(
      delivery.deliveryKey,
      { id: waitId ?? undefined },
      {
        deferReport,
        ...(delivery.waitSignal === undefined ? {} : { signal: delivery.waitSignal }),
      },
    )
    await stateSaved()
    await delivery.remove()
  }

  const recoverRelayDeliveries = async (deferReport: boolean): Promise<void> => {
    for (const receipt of await readRecoverableCodexRelayDeliveries(deps.home, claim.sessionID)) {
      // A probe may see Go's receipt just before the live turn event supplies its wait.
      if (
        !deferReport &&
        receipt.declarationSequence === 0 &&
        receipt.binding === undefined &&
        receipt.prepared === undefined &&
        receipt.observedWaitId === undefined
      )
        continue
      await reportRelayDelivery(receipt, undefined, deferReport)
    }
  }

  const inputStarted = async (
    text: string,
    wait: CodexWaitDeclaration | null,
    clientId?: string,
  ): Promise<void> => {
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
    )
      return
    if (delivery === undefined && turn === "queued" && text === lastReminder?.input) {
      await reminder.inputStarted(lastReminder.message)
      lastReminder = undefined
      return
    }
    if (delivery?.consumed !== true) clearUpdateAnswered(deps.updateDirectory)
    const target: CodexRelayNewsTarget =
      wait?.id === null
        ? { kind: "declaration", sequence: wait.sequence }
        : { kind: "wait", id: wait?.id ?? owedWaitId ?? null }
    if (delivery !== undefined) {
      await reportRelayDelivery(delivery, { target, unjournaledWait: unjournaledTurnWait })
    } else {
      const waitId = await resolveNewsWait(target)
      await reminder.news(undefined, { id: waitId ?? undefined })
    }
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
    let failure: unknown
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
        failure = error
        if (
          error instanceof LegionDaemonApiError &&
          error.status === 409 &&
          error.refusalShape &&
          error.code === undefined &&
          STALE_PLUGIN_REFUSAL.test(error.detail)
        ) {
          warn(
            "legion: the daemon refused the Codex turn outcome because the plugin contract changed",
          )
          return
        }
        if (error instanceof LegionDaemonApiError && error.status < 500) break
        if (attempt < TURN_OUTCOME_ATTEMPTS)
          await delay(100 * attempt, undefined, { signal: stopping.signal })
      }
    }
    throw new Error(`The Codex turn outcome did not reach the daemon: ${messageFor(failure)}`)
  }
  let events: Interface | undefined
  try {
    await applyPhaseNews({ declarationsOnly: true })
    writeCodexObservedWait(phaseSource, undefined)
    await requeueUnconfirmedHookTakes()
    await recoverRelayDeliveries(true)
    await stateSaved()
    void reminder.armResumeReminder().catch(() => warn("legion: Codex resume reminder failed"))
    process.stdin.once("end", () => inputEnded.abort())
    events = createInterface({ input: process.stdin, crlfDelay: Infinity })
    process.stdout.write("ready\n")
    for await (const line of events) {
      const event = parseTurnEvent(line)
      switch (event.event) {
        case "probe":
          await applyPhaseNews()
          await recoverRelayDeliveries(false)
          break
        case "tool-call":
          if (turn !== undefined) reminder.apply({ kind: "tool-call" })
          break
        case "hook-context":
          if (turn !== undefined) await applyPhaseNews({ hook: event })
          break
        case "turn-started": {
          turn = event.text === undefined ? "queued" : "prompted"
          lastInput = undefined
          nativeInputs.clear()
          reminder.turnStarted()
          clearTimeout(timer)
          const wait = await applyPhaseNews()
          unjournaledTurnWait = wait === null ? owedWaitId : undefined
          if (event.text !== undefined) await inputStarted(event.text, wait)
          break
        }
        case "turn-input":
          if (turn !== undefined) {
            const wait = await applyPhaseNews()
            await inputStarted(event.text, wait, event.clientId)
          }
          break
        case "turn-ended": {
          if (turn === undefined) break
          const carried = reminder.turnCarried()
          const report = turn === "queued"
          turn = undefined
          if (report) await reportOutcome(event.outcome, carried)
          await applyPhaseNews(event.turnId === undefined ? {} : { endedTurn: event.turnId })
          const updateMark = readUpdateAnsweredMark(deps.updateDirectory)
          if (updateMark !== undefined && !ignoredUpdateMarks.has(updateMark)) {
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
  } catch (error) {
    throw new Error(`The Codex phase reminder stopped: ${messageFor(error)}`)
  } finally {
    events?.close()
    stopping.abort()
    clearTimeout(timer)
    await writing
  }
}
