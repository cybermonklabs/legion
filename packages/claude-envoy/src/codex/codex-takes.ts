import { join } from "node:path"
import { setTimeout as delay } from "node:timers/promises"
import { messageFor } from "@legion/envoy-client/errors"
import type { HandledIdentity } from "@legion/envoy-client/host/identity"
import { createStoreHold, type StoreHold } from "@legion/envoy-client/host/record-delivery"
import type { Unavailable } from "@legion/envoy-client/host/records"
import { untilAborted } from "../claude-record-delivery"
import { recordTakenMessage } from "../taken-messages"
import {
  type CodexCommand,
  type CodexQueueAdmission,
  CodexQueueRefusedError,
  type CodexRelayBinding,
  fitArgument,
  queueCodexRelayDelivery,
  queueMessage,
} from "./codex-cli"
import type { CodexHostRecords, CodexQueueRun } from "./codex-host-records"
import { type CodexInboxItem, codexInboxDirectory, recordQueued } from "./codex-inbox"
import type { CodexTranscriptEvent } from "./codex-transcript"

export interface CodexTakes {
  queue(
    command: CodexCommand,
    thread: string,
    item: CodexInboxItem,
    transcriptPath: string | null,
    relay?: {
      readonly deliveryKey?: string | undefined
      readonly signal: AbortSignal
      readonly prepared?: CodexRelayBinding | undefined
      readonly admission?: CodexQueueAdmission | undefined
    },
  ): Promise<void>
  observe(event: CodexTranscriptEvent): void
}

export interface CodexTakeRecords {
  readonly sessionOf: (thread: string) => string
  readonly of: (sessionId: string) => CodexHostRecords | undefined
  /** The session's own hold. A queue run can come before the session's records run, and waits by itself then. */
  readonly hold: (sessionId: string) => StoreHold | undefined
  readonly signal: AbortSignal
}

const RECORD_RETRY_MS = 250

export function codexTakes(
  stateDirectory: string,
  warn: (text: string) => void,
  recorded?: CodexTakeRecords,
): CodexTakes {
  let told: string | undefined
  const outageWait = async (reason: string): Promise<void> => {
    if (reason !== told) warn(`a Codex queue run waits for its record — ${reason}`)
    told = reason
    await delay(RECORD_RETRY_MS, undefined, { signal: recorded?.signal })
  }
  const unopened = createStoreHold({ awaitRetry: outageWait })
  const ask = <Answer extends { readonly kind: string }>(
    sessionId: string,
    question: () => Promise<Answer | Unavailable>,
  ): Promise<Answer> =>
    (recorded?.hold(sessionId) ?? unopened).ask(question, (work) =>
      recorded === undefined ? work : untilAborted(work, recorded.signal),
    )
  const recordRun = async (
    records: CodexHostRecords,
    identity: HandledIdentity,
    input: string,
    clientId: string | undefined,
  ): Promise<CodexQueueRun> => {
    for (;;) {
      const saved = await ask(identity.sessionId, () =>
        records.recordRun(identity, input, clientId),
      )
      if (saved.kind === "found") return saved.value
      await outageWait("it was not saved")
    }
  }

  return {
    async queue(command, thread, item, transcriptPath, relay) {
      const argument = fitArgument(item.content, join(stateDirectory, "codex-long-messages"))
      const clientId = relay?.admission?.clientId
      const { take, ...untaken } = item
      recordQueued(
        codexInboxDirectory(stateDirectory, thread),
        argument,
        recorded === undefined ? item : untaken,
        undefined,
        clientId,
      )
      if (recorded === undefined && take !== undefined && transcriptPath === null) {
        warn("the Codex queue has no transcript path; no take can be recorded")
      }
      const sessionId = recorded?.sessionOf(thread) ?? thread
      const records = recorded?.of(sessionId)
      const { identity } = item
      const run =
        records !== undefined && identity?.person !== undefined && identity.sessionId === sessionId
          ? await recordRun(records, identity, argument, clientId)
          : undefined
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
        if (records !== undefined && run !== undefined && error instanceof CodexQueueRefusedError) {
          await ask(sessionId, () => records.recordRunOutcome(run, "refused"))
        }
        throw error
      } finally {
        await pastMillisecond(Date.now())
      }
      if (records === undefined || run === undefined) return
      const outcome = await records.recordRunOutcome(run, "queued")
      if (outcome.kind === "unavailable") {
        warn(`could not record that Codex queued a message — ${outcome.reason}`)
      }
    },
    observe(event) {
      if (recorded !== undefined) return
      if ((event.kind !== "user" && event.kind !== "event") || event.take === undefined) return
      void recordTakenMessage(stateDirectory, event.take).catch((error: unknown) => {
        warn(`could not record a Codex transcript take — ${messageFor(error)}`)
      })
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
