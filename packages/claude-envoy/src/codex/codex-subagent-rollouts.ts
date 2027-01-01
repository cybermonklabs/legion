import { open } from "node:fs/promises"
import { type TranscriptSources, UNKNOWN_TRANSCRIPT_SOURCES } from "@legion/contracts"
import { type NativeClock, wallClock } from "@legion/envoy-client/native/clock"
import {
  type AgentStreamHistoryRead,
  type AgentStreamHistorySource,
  AgentStreamPublisher,
} from "@legion/pi-shared/agent-stream"
import type { AgentStreamToolDescriber } from "@legion/pi-shared/agent-stream-tools"
import { type CodexHistoryEntry, CodexRollout } from "./codex-history"
import { NO_DELIVERIES } from "./codex-inbox"
import { codexRowDrawing } from "./codex-rows"
import { CodexToolFacts, codexToolDescriber } from "./codex-tool-kinds"
import { followTranscript, type TranscriptFollower, transcriptReader } from "./codex-transcript"

const KEPT_RECORDS = 4
const IDLE_MS = 60_000
const REFUSED: AgentStreamHistoryRead<unknown> = {
  messages: [],
  withMessageBodies: async () => undefined,
}

interface SubagentRecord {
  readonly rollout: CodexRollout
  readonly follower: TranscriptFollower
  readonly opened: Promise<void>
  readonly tools: CodexToolFacts
  reads: number
  cancelIdle: (() => void) | undefined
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
  const publisher = new AgentStreamPublisher({
    now: Date.now,
    publish: () => undefined,
    transcriptSources: () => UNKNOWN_TRANSCRIPT_SOURCES,
  })
  const tools = new CodexToolFacts()
  const drawing = codexRowDrawing(
    (row, source, place) => {
      const position = place === undefined ? undefined : { at: place }
      if (publisher.record(path, row.message, false, row.dispatchMessageId, position)) {
        rollout.drawn(row, source)
      }
    },
    undefined,
    (nested) => tools.nested(nested),
  )
  const opened = Promise.withResolvers<void>()
  const follower = followTranscript(
    path,
    (line, at) => {
      const events = own(line) ? read(line) : []
      const where = rollout.line(at, events)
      for (const event of events) {
        tools.event(event)
        drawing.event(event, where)
      }
    },
    { caughtUp: opened.resolve, name: "Codex subagent", warn },
  )
  return { cancelIdle: undefined, follower, opened: opened.promise, reads: 0, rollout, tools }
}

export class CodexSubagentRollouts {
  readonly #records = new Map<string, SubagentRecord>()
  readonly describeTools = (path: string): AgentStreamToolDescriber =>
    codexToolDescriber((callId) => this.#records.get(path)?.tools.get(callId))
  readonly #warn: (text: string) => void
  readonly #sources: (path: string) => TranscriptSources
  readonly #idleClock: NativeClock

  constructor(
    warn: (text: string) => void,
    sources: (path: string) => TranscriptSources,
    idleClock: NativeClock = wallClock,
  ) {
    this.#warn = warn
    this.#sources = sources
    this.#idleClock = idleClock
  }

  source(path: string): AgentStreamHistorySource<unknown> {
    return {
      read: async () => {
        const read = await this.#read(path)
        return read === REFUSED ? this.#read(path) : read
      },
    }
  }

  async #read(path: string): Promise<AgentStreamHistoryRead<unknown> | undefined> {
    const record = this.#record(path)
    try {
      await record.opened
      if ((await record.follower.withFile(async () => true)) === undefined) {
        this.#drop(path, record)
        return undefined
      }
      await record.follower.read()
    } finally {
      this.#release(path, record)
    }
    const read = record.rollout.read()
    if (read === undefined) {
      this.#drop(path, record)
      return REFUSED
    }
    return {
      messages: read.messages,
      transcriptSources: () => this.#sources(path),
      withMessageBodies: async (use) => {
        record.reads += 1
        try {
          return await read.withMessageBodies((materialize) =>
            use((message) => materialize(message as CodexHistoryEntry)),
          )
        } finally {
          this.#release(path, record)
          this.#trim()
        }
      },
    }
  }

  kept(): number {
    return this.#records.size
  }

  clear(): void {
    for (const record of this.#records.values()) {
      record.cancelIdle?.()
      record.follower.stop()
    }
    this.#records.clear()
  }

  #record(path: string): SubagentRecord {
    const record = this.#records.get(path) ?? followSubagent(path, this.#warn)
    this.#records.delete(path)
    this.#records.set(path, record)
    record.reads += 1
    this.#trim()
    return record
  }

  #release(path: string, record: SubagentRecord): void {
    record.reads -= 1
    if (record.reads > 0 || this.#records.get(path) !== record) return
    record.cancelIdle?.()
    record.cancelIdle = this.#idleClock.setTimer(
      IDLE_MS,
      () => {
        if (record.reads === 0) this.#drop(path, record)
      },
      { keepsAlive: false, name: "subagent rollout eviction", owner: path },
    )
  }

  #trim(): void {
    for (const [kept, record] of this.#records) {
      if (this.#records.size <= KEPT_RECORDS) break
      if (record.reads === 0) this.#drop(kept, record)
    }
  }

  #drop(path: string, record: SubagentRecord): void {
    if (this.#records.get(path) !== record) return
    record.cancelIdle?.()
    this.#records.delete(path)
    record.follower.stop()
  }
}
