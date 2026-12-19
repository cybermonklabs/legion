import { messageFor } from "@legion/envoy-client/errors"
import { recordTakenMessage } from "../taken-messages"
import { type CodexCommand, queueMessage } from "./codex-cli"
import { type CodexInboxItem, codexInboxDirectory, recordQueued } from "./codex-inbox"
import { codexSpillDirectory, fitArgument } from "./codex-spill"
import type { CodexTranscriptEvent } from "./codex-transcript"

/**
 * The takes of the messages this plugin queues, whose queue says only that Codex stored a line,
 * not that the session took it. The session takes a message where its rollout holds the line Codex
 * wrote for it. So `queue` gives each line a version-7 client id of its own and keeps the
 * message's take under that id before the queue starts (`recordQueued`), the rollout's reader puts
 * that take on the line that carries the id (`CodexDeliveries.queued`, `transcriptReader`), and
 * `observe` records it. A later read of the rollout, after a restart, records each take again,
 * which changes nothing where its marker is already there.
 */
export interface CodexTakes {
  /** Queues `item` for the thread `thread`, as one input Codex takes (`fitArgument`), after
   *  keeping it in the thread's inbox. `transcriptPath` is the thread's rollout, where its take
   *  is read. */
  queue(
    command: CodexCommand,
    thread: string,
    item: CodexInboxItem,
    transcriptPath: string | null,
  ): Promise<void>
  /** Records the take a row of the rollout carries, where it carries one. */
  observe(event: CodexTranscriptEvent): void
}

export function codexTakes(stateDirectory: string, warn: (text: string) => void): CodexTakes {
  return {
    async queue(command, thread, item, transcriptPath) {
      const argument = fitArgument(item.content, codexSpillDirectory(stateDirectory))
      const clientId = Bun.randomUUIDv7()
      recordQueued(codexInboxDirectory(stateDirectory, thread), clientId, argument, item)
      // The SessionStart hook excludes ephemeral threads, which have no rollout and take no
      // queued line.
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
