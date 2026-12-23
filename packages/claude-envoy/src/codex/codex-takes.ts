import { messageFor } from "@legion/envoy-client/errors"
import { recordTakenMessage } from "../taken-messages"
import { type CodexCommand, queueMessage } from "./codex-cli"
import { type CodexInboxItem, codexInboxDirectory, recordQueued } from "./codex-inbox"
import { codexSpillDirectory, fitArgument } from "./codex-spill"
import type { CodexTranscriptEvent } from "./codex-transcript"

export interface CodexTakes {
  queue(
    command: CodexCommand,
    thread: string,
    item: CodexInboxItem,
    transcriptPath: string | null,
  ): Promise<void>
  observe(event: CodexTranscriptEvent): void
}

export function codexTakes(stateDirectory: string, warn: (text: string) => void): CodexTakes {
  return {
    async queue(command, thread, item, transcriptPath) {
      const argument = fitArgument(item.content, codexSpillDirectory(stateDirectory))
      const clientId = Bun.randomUUIDv7()
      recordQueued(codexInboxDirectory(stateDirectory, thread), clientId, argument, item)
      if (item.take !== undefined && transcriptPath === null) {
        warn("the Codex queue has no transcript path; no take can be recorded")
      }
      await queueMessage(command, thread, argument, clientId)
    },
    observe(event) {
      if ((event.kind !== "user" && event.kind !== "event") || event.take === undefined) return
      void recordTakenMessage(stateDirectory, event.take).catch((error: unknown) => {
        warn(`could not record a Codex transcript take — ${messageFor(error)}`)
      })
    },
  }
}
