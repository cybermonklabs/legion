import { join } from "node:path"
import { setTimeout as delay } from "node:timers/promises"
import { messageFor } from "@legion/envoy-client/errors"
import { type HandledIdentity, isSameMessage } from "@legion/envoy-client/host/identity"
import { createStoreHold, type StoreHold } from "@legion/envoy-client/host/record-delivery"
import type { HostRead, Unavailable } from "@legion/envoy-client/host/records"
import { untilAborted } from "../claude-record-delivery"
import { processExists } from "../session-identity"
import { StartupDeferral } from "../startup-deferral"
import {
  type CodexCommand,
  type CodexQueueAdmission,
  type CodexQueueReader,
  CodexQueueRefusedError,
  type CodexRelayBinding,
  codexQueueReader,
  fitArgument,
  queueCodexRelayDelivery,
  queueMessage,
} from "./codex-cli"
import { type CodexHeldInput, type CodexHostRecords, inputDigest } from "./codex-host-records"
import {
  type CodexInboxItem,
  codexInboxDirectory,
  QUEUE_RUN_MAX_MS,
  recordQueued,
} from "./codex-inbox"
import { processStartTime } from "./codex-process-reads"
import { codexThreadGone } from "./codex-session-record"

export interface CodexTakes {
  queue(
    command: CodexCommand,
    thread: string,
    item: CodexInboxItem,
    relay?: {
      readonly deliveryKey?: string | undefined
      readonly signal: AbortSignal
      readonly prepared?: CodexRelayBinding | undefined
      readonly admission?: CodexQueueAdmission | undefined
    },
  ): Promise<void>
  /**
   * Waits until it is certain who shows an item that a thread's own queue was given: `true` once a
   * thread has shown it, `false` where Codex does not have it, so that the caller hands it to
   * `thread`. `waits` runs when the answer does not come at once. It throws a `StartupDeferral` where
   * the answer is the line of another copy or a new record, which the message finds when it comes again.
   */
  isWithCodex(
    command: CodexCommand,
    thread: string,
    item: CodexInboxItem,
    waits: () => void,
  ): Promise<boolean>
  /** Waits until it is certain whether Codex lost a message that its queue was given, without a line of it. */
  isLost(
    command: CodexCommand,
    thread: string,
    identity: HandledIdentity,
    signal: AbortSignal,
  ): Promise<boolean>
}

export interface CodexTakeRecords {
  readonly sessionOf: (thread: string) => string
  readonly of: (sessionId: string) => CodexHostRecords
  /** The session's own hold. A queue run can come before the session's records run, and waits by itself then. */
  readonly hold: (sessionId: string) => StoreHold | undefined
  /** The Codex process that has this server's thread. */
  readonly process: () => CodexHeldInput["process"]
  readonly signal: AbortSignal
}

const RECORD_RETRY_MS = 250
const LOOK_AGAIN_MS = 1_500
const LOOK_AGAIN_MAX_MS = 10_000

const itemIdentity = ({ identity, cardIdentity }: CodexInboxItem): HandledIdentity | undefined =>
  identity ?? cardIdentity

export function codexTakes(
  stateDirectory: string,
  warn: (text: string) => void,
  records: CodexTakeRecords,
): CodexTakes {
  let told: string | undefined
  const outageWait = async (reason: string): Promise<void> => {
    if (reason !== told) warn(`a Codex queue run waits for its record — ${reason}`)
    told = reason
    await delay(RECORD_RETRY_MS, undefined, { signal: records.signal })
  }
  const unopened = createStoreHold({ awaitRetry: outageWait })
  const ask = <Answer extends { readonly kind: string }>(
    sessionId: string,
    question: () => Promise<Answer | Unavailable>,
  ): Promise<Answer> =>
    (records.hold(sessionId) ?? unopened).ask(question, (work) =>
      untilAborted(work, records.signal),
    )
  const untilSaved = async <Value>(
    sessionId: string,
    save: () => Promise<HostRead<Value>>,
  ): Promise<Value> => {
    for (;;) {
      const saved = await ask(sessionId, save)
      if (saved.kind === "found") return saved.value
      await outageWait("it was not saved")
    }
  }

  const running = new Set<string>()
  /** The gifts whose queue run is known to be over: it ended here, or its input was seen in the queue. */
  const stored = new Set<string>()
  const refused = new Set<string>()

  let reader: CodexQueueReader | undefined
  let readers = 0
  let unread: string | undefined
  const closeReader = (): void => {
    reader?.end()
    reader = undefined
  }

  const findInput = async (
    command: CodexCommand,
    { thread, digest }: CodexHeldInput,
    takesOut: boolean,
  ): Promise<boolean> => {
    const isIt = (input: string): boolean => inputDigest(input) === digest
    reader ??= codexQueueReader(command)
    return await (takesOut ? reader.take(thread, isIt) : reader.holds(thread, isIt))
  }

  /**
   * Codex starts a turn with an input, then deletes the input from the queue, then writes its line.
   * So this reads the queue, then the turn, then the line, and an input that moves meanwhile is seen.
   * A turn that a kill left open in the rollout is older than the process that has the thread now.
   */
  const look = async (
    command: CodexCommand,
    thread: string,
    held: CodexHeldInput,
  ): Promise<"shown" | "open" | "nowhere"> => {
    const { identity } = held
    const { sessionId } = identity
    const read = async () =>
      (await ask(sessionId, () => records.of(sessionId).whereShown(identity, held.thread))).value
    const isOther = held.thread !== thread
    const takesOut =
      isOther &&
      ((await codexThreadGone(stateDirectory, held.thread, held.process)) ||
        (await read()).turn?.state === "interrupted")
    const isFound = await findInput(command, held, takesOut)
    if (isFound) stored.add(held.id)
    const { turn, isShown } = await read()
    if (isShown) return "shown"
    if ((isFound && !takesOut) || running.has(held.id)) return "open"
    if (!stored.has(held.id) && Date.now() - held.at < QUEUE_RUN_MAX_MS) return "open"
    if (turn?.state !== "running") return "nowhere"
    const { pid } = isOther ? held.process : records.process()
    const started = await processStartTime(pid)
    const isAlive = started === undefined ? processExists(pid) : turn.at >= started
    return isAlive ? "open" : "nowhere"
  }

  /** Waits until it is certain what became of the last gift of the message, or of an earlier copy of it. */
  const giftEnd = async (
    command: CodexCommand,
    thread: string,
    identity: HandledIdentity,
    waits: () => void,
    signal: AbortSignal,
  ): Promise<"not given" | "shown" | "answered" | "lost"> => {
    let hasWaited = false
    let wasNowhere = false
    let pause = LOOK_AGAIN_MS
    readers += 1
    try {
      for (;;) {
        const held = await ask(identity.sessionId, () =>
          records.of(identity.sessionId).heldInput(identity, refused),
        )
        if (held.kind === "absent" || !hasWaited) return hasWaited ? "answered" : "not given"
        let seen: "shown" | "open" | "nowhere" = "open"
        try {
          seen = await look(command, thread, held.value)
          unread = undefined
        } catch (error) {
          signal.throwIfAborted()
          closeReader()
          const reason = messageFor(error)
          if (reason !== unread) warn(`a message waits for a look at Codex's queue — ${reason}`)
          unread = reason
        }
        if (seen === "shown") {
          return isSameMessage(held.value.identity, identity) ? "shown" : "answered"
        }
        if (seen === "nowhere") {
          if (wasNowhere) return "lost"
          pause = LOOK_AGAIN_MS
        }
        wasNowhere = seen === "nowhere"
        hasWaited = true
        waits()
        await delay(pause, undefined, { signal })
        pause = Math.min(pause * 2, LOOK_AGAIN_MAX_MS)
      }
    } finally {
      readers -= 1
      if (readers === 0) closeReader()
    }
  }

  return {
    async queue(command, thread, item, relay) {
      const argument = fitArgument(item.content, join(stateDirectory, "codex-long-messages"))
      const clientId = relay?.admission?.clientId
      const inbox = codexInboxDirectory(stateDirectory, thread)
      const runId = recordQueued(inbox, argument, item, undefined, clientId)
      const sessionId = records.sessionOf(thread)
      const { identity } = item
      const run =
        identity !== undefined && runId !== undefined && identity.sessionId === sessionId
          ? await untilSaved(sessionId, () =>
              records.of(sessionId).recordRun(identity, argument, clientId, runId),
            )
          : undefined
      const shown = relay === undefined ? itemIdentity(item) : undefined
      const held =
        shown?.sessionId === sessionId
          ? await untilSaved(sessionId, () =>
              records.of(sessionId).recordHeld(shown, argument, thread, records.process()),
            )
          : undefined
      if (held !== undefined) running.add(held)
      try {
        if (relay === undefined) await queueMessage(command, thread, argument)
        else {
          const remote = command.env["LEGION_CODEX_QUEUE_REMOTE"]
          if (remote === undefined) throw new Error("The Codex relay has no private queue")
          await queueCodexRelayDelivery(
            remote,
            command.codexHome,
            thread,
            argument,
            relay.deliveryKey,
            relay.signal,
            relay.prepared,
            relay.admission,
          )
        }
      } catch (error) {
        if (error instanceof CodexQueueRefusedError) {
          if (held !== undefined) refused.add(held)
          if (run !== undefined) {
            await ask(sessionId, () => records.of(sessionId).recordRunOutcome(run, "refused"))
          }
        }
        throw error
      } finally {
        if (held !== undefined) {
          running.delete(held)
          stored.add(held)
        }
        await pastMillisecond(Date.now())
      }
      if (run === undefined) return
      const outcome = await records.of(sessionId).recordRunOutcome(run, "queued")
      if (outcome.kind === "unavailable") {
        warn(`could not record that Codex queued a message — ${outcome.reason}`)
      }
    },
    async isWithCodex(command, thread, item, waits) {
      const identity = itemIdentity(item)
      if (identity === undefined) return false
      if (identity.sessionId !== records.sessionOf(thread)) {
        throw new StartupDeferral("the plugin has not read which thread Codex went to")
      }
      const end = await giftEnd(command, thread, identity, waits, records.signal)
      if (end === "not given" || end === "lost") return false
      if (end === "shown") return true
      throw new StartupDeferral("another copy or a new record now answers for this message")
    },
    async isLost(command, thread, identity, signal) {
      for (;;) {
        const end = await giftEnd(command, thread, identity, () => undefined, signal)
        if (end !== "not given") return end === "lost"
        await delay(LOOK_AGAIN_MS, undefined, { signal })
      }
    },
  }
}

const PAST_MILLISECOND_MAX_MS = 1_000

async function pastMillisecond(ms: number): Promise<void> {
  const started = performance.now()
  while (Date.now() <= ms && performance.now() - started < PAST_MILLISECOND_MAX_MS) {
    await delay(1)
  }
}
