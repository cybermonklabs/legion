import { open } from "node:fs/promises"
import type { TranscriptSources } from "@legion/contracts"
import type { AgentStreamHistorySource } from "@legion/pi-shared/agent-stream"
import { type CodexHistoryEntry, CodexRollout } from "./codex-history"
import { NO_DELIVERIES } from "./codex-inbox"
import { codexRowDrawing } from "./codex-rows"
import { followTranscript, type TranscriptFollower, transcriptReader } from "./codex-transcript"

const KEPT_RECORDS = 4
const IDLE_MS = 60_000

interface SubagentRecord {
  readonly rollout: CodexRollout
  readonly follower: TranscriptFollower
  readonly opened: Promise<void>
  reads: number
}

interface RolloutRecord {
  readonly type?: unknown
  readonly ordinal?: unknown
  readonly payload?: { readonly subagent_history_start_ordinal?: unknown } | null
}

function parsedRecord(line: string): RolloutRecord | undefined {
  try {
    const parsed: unknown = JSON.parse(line)
    return typeof parsed === "object" && parsed !== null ? parsed : undefined
  } catch {
    return undefined
  }
}

function ownLines(): (line: string) => boolean {
  let start: number | undefined
  let first = true
  return (line) => {
    const parsed = parsedRecord(line)
    if (first) {
      first = false
      const marked =
        parsed?.type === "session_meta" ? parsed.payload?.subagent_history_start_ordinal : undefined
      if (typeof marked === "number") start = marked
      return true
    }
    return start === undefined || typeof parsed?.ordinal !== "number" || parsed.ordinal >= start
  }
}

function followSubagent(path: string, warn: (text: string) => void): SubagentRecord {
  const read = transcriptReader()
  const own = ownLines()
  const rollout: CodexRollout = new CodexRollout(path, NO_DELIVERIES, warn, async (use) => {
    const held = await follower.withFile(async (file) => ({ value: await use(file) }))
    if (held !== undefined) return held.value
    const file = await open(path, "r").catch(() => undefined)
    if (file === undefined) return undefined
    try {
      return await use(file)
    } finally {
      await file.close()
    }
  })
  const drawing = codexRowDrawing((row, source) => rollout.drawn(row, source))
  const opened = Promise.withResolvers<void>()
  const follower = followTranscript(
    path,
    (line, at) => {
      const events = own(line) ? read(line) : []
      const where = rollout.line(at, events)
      for (const event of events) drawing.event(event, where)
    },
    { caughtUp: opened.resolve, name: "Codex subagent", warn },
  )
  return { follower, opened: opened.promise, reads: 0, rollout }
}

export class CodexSubagentRollouts {
  readonly #records = new Map<string, { record: SubagentRecord; idle: Timer | undefined }>()
  readonly #warn: (text: string) => void
  readonly #sources: (path: string) => TranscriptSources

  constructor(warn: (text: string) => void, sources: (path: string) => TranscriptSources) {
    this.#warn = warn
    this.#sources = sources
  }

  source(path: string): AgentStreamHistorySource<unknown> {
    return {
      read: async () => {
        const record = this.#record(path)
        try {
          await record.opened
          if ((await record.follower.withFile(async () => true)) === undefined) {
            this.#drop(path, record)
            return undefined
          }
          await record.follower.read()
        } finally {
          record.reads -= 1
          this.#trim()
        }
        const read = record.rollout.read()
        if (read === undefined) return undefined
        return {
          messages: read.messages,
          transcriptSources: () => this.#sources(path),
          withMessageBodies: (use) =>
            read.withMessageBodies((materialize) =>
              use((message) => materialize(message as CodexHistoryEntry)),
            ),
        }
      },
    }
  }

  kept(): number {
    return this.#records.size
  }

  clear(): void {
    for (const { idle, record } of this.#records.values()) {
      clearTimeout(idle)
      record.follower.stop()
    }
    this.#records.clear()
  }

  #record(path: string): SubagentRecord {
    const held = this.#records.get(path)
    clearTimeout(held?.idle)
    const record = held?.record ?? followSubagent(path, this.#warn)
    this.#records.delete(path)
    const idle = setTimeout(() => this.#drop(path, record), IDLE_MS)
    idle.unref?.()
    this.#records.set(path, { idle, record })
    record.reads += 1
    this.#trim()
    return record
  }

  #trim(): void {
    for (const [kept, { record }] of this.#records) {
      if (this.#records.size <= KEPT_RECORDS) break
      if (record.reads === 0) this.#drop(kept, record)
    }
  }

  #drop(path: string, record: SubagentRecord): void {
    const held = this.#records.get(path)
    if (held?.record !== record) return
    clearTimeout(held.idle)
    this.#records.delete(path)
    record.follower.stop()
  }
}
