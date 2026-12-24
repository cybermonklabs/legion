import { join } from "node:path"
import { setTimeout as delay } from "node:timers/promises"
import { messageFor } from "@legion/envoy-client/errors"
import { recordTakenMessage } from "../taken-messages"
import { type CodexCommand, fitArgument, queueMessage } from "./codex-cli"
import { type CodexInboxItem, codexInboxDirectory, recordQueued } from "./codex-inbox"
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
      const argument = fitArgument(item.content, join(stateDirectory, "codex-long-messages"))
      recordQueued(codexInboxDirectory(stateDirectory, thread), argument, item)
      if (item.take !== undefined && transcriptPath === null) {
        warn("the Codex queue has no transcript path; no take can be recorded")
      }
      try {
        await queueMessage(command, thread, argument)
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
