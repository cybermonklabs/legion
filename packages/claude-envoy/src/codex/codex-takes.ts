import { join } from "node:path"
import { type CodexLaunch, codexRelayCall } from "@legion/envoy-client/codex-dispatch"
import { messageFor } from "@legion/envoy-client/errors"
import { recordTakenMessage } from "../taken-messages"
import { fitArgument } from "./codex-cli"
import { type CodexInboxItem, codexInboxDirectory, recordQueued } from "./codex-inbox"
import type { CodexTranscriptEvent } from "./codex-transcript"

export interface CodexTakes {
  queue(
    launch: CodexLaunch,
    thread: string,
    item: CodexInboxItem,
    transcriptPath: string | null,
  ): Promise<void>
  observe(event: CodexTranscriptEvent): void
}

export function codexTakes(stateDirectory: string, warn: (text: string) => void): CodexTakes {
  return {
    async queue(launch, thread, item, transcriptPath) {
      const argument = fitArgument(item.content, join(stateDirectory, "codex-long-messages"))
      const messageId = Bun.randomUUIDv7()
      recordQueued(
        codexInboxDirectory(stateDirectory, thread),
        argument,
        item,
        Date.now(),
        messageId,
      )
      if (item.take !== undefined && transcriptPath === null) {
        warn("the Codex queue has no transcript path; no take can be recorded")
      }
      await codexRelayCall(launch, "queue", { thread, text: argument, messageId })
    },
    observe(event) {
      if ((event.kind !== "user" && event.kind !== "event") || event.take === undefined) return
      void recordTakenMessage(stateDirectory, event.take).catch((error: unknown) => {
        warn(`could not record a Codex transcript take — ${messageFor(error)}`)
      })
    },
  }
}
