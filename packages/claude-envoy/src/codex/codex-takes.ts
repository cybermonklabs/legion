import { join } from "node:path"
import { setTimeout as delay } from "node:timers/promises"
import { messageFor } from "@legion/envoy-client/errors"
import { recordTakenMessage } from "../taken-messages"
import { type CodexCommand, fitArgument, queueMessage } from "./codex-cli"
import { type CodexInboxItem, codexInboxDirectory, recordQueued } from "./codex-inbox"
import type { CodexTranscriptEvent } from "./codex-transcript"

/**
 * The takes of the messages this plugin hands `codex queue`, whose return says only that Codex
 * stored a message, not that the session took it. The session takes a message where its rollout
 * holds the row Codex wrote for that run. So `queue` keeps the message's take with the words it
 * hands Codex before the run starts (`recordQueued`), the rollout's reader puts that take on the
 * row of the run (`CodexDeliveries.queued`, `transcriptReader`), and `observe` records it. A later
 * read of the rollout, after a restart, records each take again, which changes nothing where its
 * marker is already there. `queue` returns once the clock has left the millisecond its run ended
 * in, so the record of the next run is kept after every client id this run made
 * (`inboxDeliveries`).
 */
export interface CodexTakes {
  /** Hands `item` to `codex queue` for the thread `thread`, as one argument it can take
   *  (`fitArgument`), after keeping it in the thread's inbox. `transcriptPath` is the thread's
   *  rollout, where its take is read. */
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
      const argument = fitArgument(item.content, join(stateDirectory, "codex-long-messages"))
      recordQueued(codexInboxDirectory(stateDirectory, thread), argument, item)
      // The SessionStart hook excludes ephemeral threads, which have no rollout and cannot
      // accept codex queue.
      if (item.take !== undefined && transcriptPath === null) {
        warn("the Codex queue has no transcript path; no take can be recorded")
      }
      try {
        await queueMessage(command, thread, argument)
      } finally {
        // A failed run may still have made a client id, and stored the message.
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

/** The longest, in monotonic milliseconds, `pastMillisecond` waits. A clock that runs leaves a
 *  millisecond within one; a wall clock stepped back reads earlier milliseconds for the size of
 *  the step, and the session's later messages wait behind this one, so the wait ends here. */
const PAST_MILLISECOND_MAX_MS = 1_000

/** Resolves once the clock (`Date.now`) reads a later millisecond than `ms`, or after
 *  `PAST_MILLISECOND_MAX_MS` where it does not. */
async function pastMillisecond(ms: number): Promise<void> {
  const started = performance.now()
  while (Date.now() <= ms && performance.now() - started < PAST_MILLISECOND_MAX_MS) {
    await delay(1)
  }
}
