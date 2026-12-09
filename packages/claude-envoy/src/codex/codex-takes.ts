import { randomUUID } from "node:crypto"
import { mkdirSync, rmSync, statSync } from "node:fs"
import { readdir, readFile } from "node:fs/promises"
import { join } from "node:path"
import { comparableLines } from "@legion/contracts"
import { writeAtomically } from "@legion/envoy-client/dispatch-session-directory"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"
import { z } from "zod"
import { recordTakenMessage, type TakenMessage } from "../taken-messages"
import { type CodexCommand, fitArgument, queueMessage } from "./codex-cli"
import type { CodexInboxItem } from "./codex-inbox"
import type { CodexTranscriptEvent } from "./codex-transcript"

const QueuedTake = z.object({
  argument: z.string(),
  afterByte: z.number().int().nonnegative(),
  order: z.number().int().nonnegative(),
  take: z.object({ sessionId: z.string().min(1), messageId: z.string().min(1) }),
})

/** Queue receipts are not takes. Keep the fitted argument before spawning, then consume one
 *  expectation per actual transcript user event, using the live view's comparable-lines rule.
 *  Records stay immutable, including consumed ones: replay after an owner restart must match the
 *  first identical user event to the first queue record again, not to a later identical message.
 *  The session-state sweep removes these with the rest of an untouched session's turns state. */
export function codexTakes(stateDirectory: string, warn: (text: string) => void) {
  type Expected = z.infer<typeof QueuedTake> & { file: string; key: string }
  const expected = new Map<string, Expected[]>()
  const nextOrder = new Map<string, number>()
  const lastUserRow = new Map<string, number>()
  const restored = new Map<string, Promise<boolean>>()

  const restore = (thread: string): Promise<boolean> => {
    const previous = restored.get(thread)
    if (previous !== undefined) return previous
    const read = (async () => {
      const directory = join(stateDirectory, "turns", `${encodeURIComponent(thread)}.queued`)
      let names: string[]
      try {
        names = await readdir(directory)
      } catch (error) {
        if (hasErrnoCode(error, "ENOENT")) return true
        throw error
      }
      const entries: Expected[] = []
      for (const name of names) {
        if (!name.endsWith(".json")) continue
        const file = join(directory, name)
        const record = QueuedTake.parse(JSON.parse(await readFile(file, "utf8")))
        entries.push({ file, key: comparableLines(record.argument).join("\n"), ...record })
      }
      entries.sort((a, b) => a.order - b.order)
      for (let index = 1; index < entries.length; index++) {
        if (entries[index]?.order === entries[index - 1]?.order) {
          throw new Error("duplicate Codex queue attribution order")
        }
      }
      expected.set(thread, entries)
      nextOrder.set(thread, (entries.at(-1)?.order ?? -1) + 1)
      return true
    })().catch(() => {
      // Do not log parser errors: their text can quote stored arguments.
      warn(
        `queued Codex take attribution for ${thread} is unreadable or malformed; targeted takes left unrecorded`,
      )
      return false
    })
    restored.set(thread, read)
    return read
  }

  const expect = (
    thread: string,
    argument: string,
    take: TakenMessage,
    afterByte: number,
  ): (() => void) => {
    const directory = join(stateDirectory, "turns", `${encodeURIComponent(thread)}.queued`)
    mkdirSync(directory, { recursive: true, mode: 0o700 })
    const file = join(directory, `${randomUUID()}.json`)
    const order = nextOrder.get(thread) ?? 0
    const entry = {
      file,
      key: comparableLines(argument).join("\n"),
      afterByte,
      order,
      argument,
      take,
    }
    writeAtomically(file, JSON.stringify({ argument, afterByte, order, take }))
    nextOrder.set(thread, order + 1)
    const entries = expected.get(thread) ?? []
    entries.push(entry)
    expected.set(thread, entries)
    return () => {
      const index = entries.indexOf(entry)
      // An actual row may precede a failed CLI acknowledgment. Keep consumed attribution so
      // replay still assigns that row to this id rather than to a later identical message.
      if (index < 0) return
      entries.splice(index, 1)
      rmSync(file, { force: true })
    }
  }

  return {
    restore,
    expect,
    async queue(
      command: CodexCommand,
      thread: string,
      item: CodexInboxItem,
      transcriptPath: string | null,
      expectUserRow?: (text: string, messageId: string) => (() => void) | undefined,
    ): Promise<void> {
      const argument = fitArgument(item.content, join(stateDirectory, "codex-long-messages"))
      let cancel: (() => void) | undefined
      if (item.take !== undefined && transcriptPath === null) {
        // The SessionStart hook excludes ephemeral threads, which have no transcript and
        // cannot accept codex queue. An old/unreadable record must not invent a take either.
        warn("the Codex queue has no transcript path; no take can be recorded")
      } else if (item.take !== undefined) {
        if (await restore(thread)) {
          let afterByte = 0
          if (transcriptPath !== null) {
            try {
              afterByte = statSync(transcriptPath).size
            } catch (error) {
              if (!hasErrnoCode(error, "ENOENT")) throw error
            }
          }
          // The transcript is append-only. A row already present, even one with the same
          // timestamp and body, starts before this boundary and cannot take the new message.
          cancel = expect(thread, argument, item.take, afterByte)
        }
      }
      const forget =
        item.dispatchMessageId === undefined
          ? undefined
          : expectUserRow?.(argument, item.dispatchMessageId)
      try {
        await queueMessage(command, thread, argument)
      } catch (error) {
        cancel?.()
        forget?.()
        throw error
      }
    },
    observe(thread: string, event: CodexTranscriptEvent, byteStart: number): void {
      if (event.kind !== "user") return
      const previous = lastUserRow.get(thread)
      if (previous !== undefined && byteStart <= previous) return
      lastUserRow.set(thread, byteStart)
      const entries = expected.get(thread)
      if (entries === undefined || entries.length === 0) return
      const key = comparableLines(event.text).join("\n")
      const index = entries.findIndex((entry) => entry.afterByte <= byteStart && entry.key === key)
      if (index < 0) return
      const [entry] = entries.splice(index, 1)
      if (entry === undefined) return
      // The journal row is durable evidence. If this write is interrupted, restart replays the
      // same row against the same immutable ordered records and reconciles the missing marker.
      void recordTakenMessage(stateDirectory, entry.take).catch((error: unknown) => {
        warn(`could not record a Codex transcript take — ${messageFor(error)}`)
      })
    },
  }
}
