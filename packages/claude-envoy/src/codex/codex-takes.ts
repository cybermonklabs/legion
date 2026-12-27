import { join } from "node:path"
import { setTimeout as delay } from "node:timers/promises"
import { messageFor } from "@legion/envoy-client/errors"
import type { HandledIdentity } from "@legion/envoy-client/host/identity"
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

/** The records of the conversations open here, which hold their takes in place of marker files. */
export interface CodexTakeRecords {
  readonly of: (sessionId: string) => CodexHostRecords | undefined
  readonly signal: AbortSignal
}

const RECORD_RETRY_MS = 250

export function codexTakes(
  stateDirectory: string,
  warn: (text: string) => void,
  recorded?: CodexTakeRecords,
): CodexTakes {
  let told: string | undefined
  /** A store outage holds the message where it is, and neither fails it nor gives it up. */
  const outage = async (reason: string): Promise<void> => {
    if (reason !== told) warn(`a Codex queue run waits for its record — ${reason}`)
    told = reason
    await delay(RECORD_RETRY_MS, undefined, { signal: recorded?.signal })
  }
  const recordRun = async (
    records: CodexHostRecords,
    identity: HandledIdentity,
    input: string,
    clientId: string | undefined,
  ): Promise<CodexQueueRun> => {
    for (;;) {
      const saved = await records.recordRun(identity, input, clientId)
      if (saved.kind === "found") return saved.value
      await outage(saved.kind === "unavailable" ? saved.reason : "it was not saved")
    }
  }
  const recordRefusal = async (records: CodexHostRecords, run: CodexQueueRun): Promise<void> => {
    for (;;) {
      const saved = await records.recordRunOutcome(run, "refused")
      if (saved.kind === "committed") return
      await outage(saved.reason)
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
      const records = recorded?.of(thread)
      const { identity } = item
      const run =
        records !== undefined && identity?.person !== undefined && identity.sessionId === thread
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
          await recordRefusal(records, run)
        }
        throw error
      } finally {
        await pastMillisecond(Date.now())
      }
      if (records === undefined || run === undefined) return
      // The run already counts as one that Codex may hold, so this record can fail on its own.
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
