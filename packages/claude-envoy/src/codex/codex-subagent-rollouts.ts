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
}

function followSubagent(path: string, warn: (text: string) => void): SubagentRecord {
  const read = transcriptReader()
  const rollout: CodexRollout = new CodexRollout(path, NO_DELIVERIES, warn, (use) =>
    follower.withFile(use),
  )
  const drawing = codexRowDrawing((row, source) => rollout.drawn(row, source))
  const follower = followTranscript(
    path,
    (line, at) => {
      const events = read(line)
      const where = rollout.line(at, events)
      for (const event of events) drawing.event(event, where)
    },
    { name: "Codex subagent", warn },
  )
  return { follower, rollout }
}

export class CodexSubagentRollouts {
  readonly #records = new Map<string, { record: SubagentRecord; idle: Timer | undefined }>()
  readonly #warn: (text: string) => void
  readonly #sources: () => TranscriptSources

  constructor(warn: (text: string) => void, sources: () => TranscriptSources) {
    this.#warn = warn
    this.#sources = sources
  }

  source(path: string): AgentStreamHistorySource<unknown> {
    return {
      read: async () => {
        if (!this.#records.has(path) && !(await Bun.file(path).exists())) return undefined
        const { follower, rollout } = this.#record(path)
        await follower.read()
        const read = rollout.read()
        if (read === undefined) return undefined
        return {
          messages: read.messages,
          transcriptSources: this.#sources,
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
    for (const [kept, { idle: timer, record: oldest }] of this.#records) {
      if (this.#records.size <= KEPT_RECORDS) break
      clearTimeout(timer)
      this.#drop(kept, oldest)
    }
    return record
  }

  #drop(path: string, record: SubagentRecord): void {
    if (this.#records.get(path)?.record !== record) return
    this.#records.delete(path)
    record.follower.stop()
  }
}
