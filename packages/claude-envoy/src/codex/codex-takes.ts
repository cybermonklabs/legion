import { join } from "node:path"
import { setTimeout as delay } from "node:timers/promises"
import type { HandledIdentity } from "@legion/envoy-client/host/identity"
import { createStoreHold, type StoreHold } from "@legion/envoy-client/host/record-delivery"
import type { Unavailable } from "@legion/envoy-client/host/records"
import { untilAborted } from "../claude-record-delivery"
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
}

export interface CodexTakeRecords {
  readonly sessionOf: (thread: string) => string
  readonly of: (sessionId: string) => CodexHostRecords
  /** The session's own hold. A queue run can come before the session's records run, and waits by itself then. */
  readonly hold: (sessionId: string) => StoreHold | undefined
  readonly signal: AbortSignal
}

const RECORD_RETRY_MS = 250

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
  const recordRun = async (
    identity: HandledIdentity,
    input: string,
    clientId: string | undefined,
    runId: string,
  ): Promise<CodexQueueRun> => {
    for (;;) {
      const saved = await ask(identity.sessionId, () =>
        records.of(identity.sessionId).recordRun(identity, input, clientId, runId),
      )
      if (saved.kind === "found") return saved.value
      await outageWait("it was not saved")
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
          ? await recordRun(identity, argument, clientId, runId)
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
        if (run !== undefined && error instanceof CodexQueueRefusedError) {
          await ask(sessionId, () => records.of(sessionId).recordRunOutcome(run, "refused"))
        }
        throw error
      } finally {
        await pastMillisecond(Date.now())
      }
      if (run === undefined) return
      const outcome = await records.of(sessionId).recordRunOutcome(run, "queued")
      if (outcome.kind === "unavailable") {
        warn(`could not record that Codex queued a message — ${outcome.reason}`)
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
