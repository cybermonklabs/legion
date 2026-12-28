import { join } from "node:path"
import { setTimeout as delay } from "node:timers/promises"
import { type CodexLaunch, codexRelayCall } from "@legion/envoy-client/codex-dispatch"
import { messageFor } from "@legion/envoy-client/errors"
import { recordTakenMessage } from "../taken-messages"
import {
  type CodexCommand,
  type CodexQueueAdmission,
  type CodexRelayBinding,
  fitArgument,
  queueCodexRelayDelivery,
  queueMessage,
} from "./codex-cli"
import { type CodexInboxItem, codexInboxDirectory, recordQueued } from "./codex-inbox"
import type { CodexTranscriptEvent } from "./codex-transcript"

export interface CodexTakes {
  queueInLaunch(
    launch: CodexLaunch,
    thread: string,
    item: CodexInboxItem,
    transcriptPath: string | null,
  ): Promise<void>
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

export function codexTakes(stateDirectory: string, warn: (text: string) => void): CodexTakes {
  return {
    async queueInLaunch(launch, thread, item, transcriptPath) {
      const argument = fitArgument(item.content, join(stateDirectory, "codex-long-messages"))
      const messageId = Bun.randomUUIDv7()
      recordQueued(codexInboxDirectory(stateDirectory, thread), argument, item, Date.now(), messageId)
      if (item.take !== undefined && transcriptPath === null) {
        warn("the Codex queue has no transcript path; no take can be recorded")
      }
      await codexRelayCall(launch, "queue", { thread, text: argument, messageId })
    },
    async queue(command, thread, item, transcriptPath, relay) {
      const argument = fitArgument(item.content, join(stateDirectory, "codex-long-messages"))
      const admission = relay?.admission
      const { take, ...placement } = item
      recordQueued(
        codexInboxDirectory(stateDirectory, thread),
        argument,
        admission === undefined ? item : placement,
        undefined,
        admission?.clientId,
      )
      if (take !== undefined && transcriptPath === null) {
        warn("the Codex queue has no transcript path; no take can be recorded")
      }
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
      } finally {
        await pastMillisecond(Date.now())
      }
    },
    observe(event) {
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
