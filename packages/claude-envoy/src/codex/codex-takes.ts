import { type CodexLaunch, codexRelayCall } from "@legion/envoy-client/codex-dispatch"
import { messageFor } from "@legion/envoy-client/errors"
import { recordTakenMessage } from "../taken-messages"
import {
  type CodexCommand,
  type CodexQueueAdmission,
  type CodexRelayBinding,
  queueCodexRelayDelivery,
} from "./codex-cli"
import { type CodexInboxItem, codexInboxDirectory, recordQueued } from "./codex-inbox"
import { codexSpillDirectory, fitArgument } from "./codex-spill"
import type { CodexTranscriptEvent } from "./codex-transcript"

export interface CodexTakes {
  queue(
    host: CodexLaunch | CodexCommand,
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
    async queue(host, thread, item, transcriptPath, relay) {
      const argument = fitArgument(item.content, codexSpillDirectory(stateDirectory))
      const admission = relay?.admission
      const clientId = admission?.clientId ?? Bun.randomUUIDv7()
      const inbox = codexInboxDirectory(stateDirectory, thread)
      if (item.take !== undefined && transcriptPath === null) {
        warn("the Codex queue has no transcript path; no take can be recorded")
      }
      if ("directory" in host) {
        recordQueued(inbox, clientId, argument, item)
        await codexRelayCall(host, "queue", { thread, text: argument, messageId: clientId })
        return
      }
      const remote = host.env["LEGION_CODEX_QUEUE_REMOTE"]
      if (remote === undefined || relay === undefined) throw new Error("The Codex relay has no private queue")
      if (admission === undefined) recordQueued(inbox, clientId, argument, item)
      await queueCodexRelayDelivery(
        remote,
        host.codexHome,
        thread,
        argument,
        relay.deliveryKey,
        relay.signal,
        relay.prepared,
        admission === undefined ? undefined : {
          ...admission,
          attempt: (prepare) => admission.attempt(async () => {
            const { take: _take, ...display } = item
            recordQueued(inbox, clientId, argument, display)
            await prepare()
          }),
        },
        clientId,
      )
    },
    observe(event) {
      if ((event.kind !== "user" && event.kind !== "event") || event.take === undefined) return
      void recordTakenMessage(stateDirectory, event.take).catch((error: unknown) => {
        warn(`could not record a Codex transcript take — ${messageFor(error)}`)
      })
    },
  }
}
