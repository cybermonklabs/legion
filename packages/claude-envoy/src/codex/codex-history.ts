import { createHash } from "node:crypto"
import type { FileHandle } from "node:fs/promises"
import { SHUTDOWN_SETTLE_MS } from "@legion/envoy-client/envoy-settings"
import { messageFor } from "@legion/envoy-client/errors"
import { settledWithin } from "@legion/envoy-client/registration-lane"
import {
  type AgentStreamHistoryRead,
  type AgentStreamHistorySource,
  agentStreamKey,
} from "@legion/pi-shared/agent-stream"
import type { CodexAgentStream } from "./codex-agent-stream"
import { type CodexDeliveries, recordFollowing, viewDeliveries } from "./codex-inbox"
import {
  type CodexItemRowEvent,
  type CodexRow,
  type CodexRowContext,
  type CodexRowEvent,
  type CodexRowMessage,
  type CodexRowTranscriptEvent,
  codexRow,
} from "./codex-rows"
import {
  attachmentNote,
  type CodexNoteCandidate,
  type CodexTranscriptEvent,
  followTranscript,
  type TranscriptFollower,
  type TranscriptLineAt,
  transcriptReader,
} from "./codex-transcript"

export interface RolloutLine {
  readonly start: number
  readonly bytes: number
  readonly digest: string
}

export interface RolloutRead {
  readonly line: RolloutLine
}

export interface RowPick {
  readonly kind: CodexRowEvent["kind"]
  readonly id: string
}

export interface CodexRowSource {
  readonly read: RolloutRead
  readonly pick: RowPick
  readonly user?: { readonly read: RolloutRead; readonly id: string }
  readonly context: CodexRowContext
  readonly toolName?: string
  readonly failed?: true
}

interface DrawnRow extends CodexRowSource {
  readonly timestamp: number
  readonly dispatchMessageId: string | undefined
}

export interface CodexHistoryEntry {
  readonly role: CodexRowMessage["role"]
  readonly timestamp: number
  readonly streamId: unknown
  readonly id: unknown
  readonly origin: unknown
  readonly toolCallId: unknown
  readonly dispatchMessageId: string | undefined
  readonly drawn: DrawnRow
}

class RolloutChanged extends Error {}

const DRAWS_ROWS: Readonly<Record<CodexTranscriptEvent["kind"], boolean>> = {
  assistant: true,
  "attachment-notes": true,
  event: true,
  paths: false,
  reasoning: true,
  settings: false,
  subagent: false,
  "tool-call": true,
  "tool-failed": false,
  "tool-item": false,
  "tool-result": true,
  "turn-ended": false,
  "turn-started": false,
  user: true,
}

const decoder = new TextDecoder()

function digestOf(body: Uint8Array): string {
  return createHash("sha256").update(body).digest("base64")
}

async function lineAt(file: FileHandle, line: RolloutLine): Promise<string> {
  const body = Buffer.allocUnsafe(line.bytes)
  for (let used = 0; used < line.bytes; ) {
    const { bytesRead } = await file.read(body, used, line.bytes - used, line.start + used)
    if (bytesRead === 0) {
      throw new RolloutChanged("the rollout ends inside a line the live view read")
    }
    used += bytesRead
  }
  if (digestOf(body) !== line.digest) {
    throw new RolloutChanged("a line of the rollout is no longer the one the live view read")
  }
  return decoder.decode(body)
}

function picked(
  events: readonly CodexTranscriptEvent[],
  pick: RowPick,
): CodexRowTranscriptEvent | CodexItemRowEvent | CodexNoteCandidate | undefined {
  for (const event of events) {
    if (pick.kind === "item-call" || pick.kind === "item-result") {
      const { call } = event.kind === "tool-item" && event.callId === pick.id ? event : {}
      if (call !== undefined) return { call, callId: pick.id, kind: pick.kind }
      continue
    }
    for (const item of event.kind === "attachment-notes" ? event.items : [event]) {
      if (item.kind !== pick.kind) continue
      switch (item.kind) {
        case "tool-result":
          if (item.callId === pick.id) return item
          break
        case "event":
        case "user":
        case "assistant":
        case "reasoning":
        case "tool-call":
        case "note":
          if (item.id === pick.id) return item
          break
        default:
          break
      }
    }
  }
  return undefined
}

export class CodexRollout implements AgentStreamHistorySource<CodexHistoryEntry, CodexRowMessage> {
  readonly path: string
  readonly #deliveries: CodexDeliveries
  readonly #warn: (text: string) => void
  readonly #withFile: TranscriptFollower["withFile"]
  #file: { readonly dev: number; readonly ino: number } | undefined
  #end = 0
  #changed: string | undefined
  readonly #entries: CodexHistoryEntry[] = []
  readonly #latest = new Map<string, number>()

  constructor(
    path: string,
    deliveries: CodexDeliveries,
    warn: (text: string) => void,
    withFile: TranscriptFollower["withFile"],
  ) {
    this.path = path
    this.#deliveries = deliveries
    this.#warn = warn
    this.#withFile = withFile
  }

  line(at: TranscriptLineAt, events: readonly CodexTranscriptEvent[]): RolloutRead | undefined {
    if (this.#changed === undefined) {
      if (this.#file === undefined) {
        this.#file = { dev: at.file.dev, ino: at.file.ino }
      } else if (at.file.dev !== this.#file.dev || at.file.ino !== this.#file.ino) {
        this.#change("the rollout was replaced while the live view read it")
      } else if (at.start < this.#end) {
        this.#change("the rollout was cut short while the live view read it")
      }
    }
    if (this.#changed !== undefined) return undefined
    this.#end = at.start + at.body.length + 1
    const draws = (event: CodexTranscriptEvent): boolean =>
      DRAWS_ROWS[event.kind] || (event.kind === "tool-item" && event.call !== undefined)
    if (!events.some(draws)) return undefined
    return { line: { bytes: at.body.length, digest: digestOf(at.body), start: at.start } }
  }

  drawn(row: CodexRow, source: CodexRowSource | undefined): void {
    if (this.#changed !== undefined) return
    if (source === undefined) {
      this.#change("the live view drew a row it read from no line of the rollout")
      return
    }
    const { message } = row
    const key = agentStreamKey(message)
    if (key === null) return
    const drawn: DrawnRow = {
      ...source,
      dispatchMessageId: row.dispatchMessageId,
      timestamp: message.timestamp,
    }
    const identity = {
      id: message["id"],
      origin: message["origin"],
      role: message.role,
      streamId: message["streamId"],
      toolCallId: message["toolCallId"],
    }
    const index = this.#latest.get(key)
    const previous = index === undefined ? undefined : this.#entries[index]
    if (index === undefined || previous === undefined) {
      this.#latest.set(key, this.#entries.length)
      this.#entries.push({
        ...identity,
        dispatchMessageId: row.dispatchMessageId,
        drawn,
        timestamp: message.timestamp,
      })
      return
    }
    this.#entries[index] = {
      ...identity,
      dispatchMessageId: row.dispatchMessageId ?? previous.dispatchMessageId,
      drawn,
      timestamp: previous.timestamp,
    }
  }

  read(): AgentStreamHistoryRead<CodexHistoryEntry, CodexRowMessage> | undefined {
    if (this.#changed !== undefined) {
      this.#refuse(this.#changed)
      return undefined
    }
    const dispatchMessageIds = new WeakMap<CodexRowMessage, string>()
    return {
      dispatchMessageIdOf: (message) => dispatchMessageIds.get(message),
      messages: this.#entries,
      withMessageBodies: (use) => this.#withBodies(use, dispatchMessageIds),
    }
  }

  #change(reason: string): void {
    if (this.#changed !== undefined) return
    this.#changed = reason
    this.#warn(`the Codex live view reads no more earlier turns from ${this.path}: ${reason}`)
  }

  #refuse(reason: string): void {
    this.#warn(`a page of the Codex session's earlier turns was refused: ${reason}`)
  }

  async #withBodies<T>(
    use: (materialize: (entry: CodexHistoryEntry) => Promise<CodexRowMessage>) => Promise<T>,
    dispatchMessageIds: WeakMap<CodexRowMessage, string>,
  ): Promise<T | undefined> {
    try {
      const read = await this.#withFile(async (file) => {
        const { dev, ino, size } = await file.stat()
        if (this.#changed !== undefined) throw new RolloutChanged(this.#changed)
        if (this.#file !== undefined && (dev !== this.#file.dev || ino !== this.#file.ino)) {
          throw new RolloutChanged("the rollout was replaced since the live view read it")
        }
        if (size < this.#end) {
          throw new RolloutChanged("the rollout was cut short since the live view read it")
        }
        return { value: await use(this.#rows(file, dispatchMessageIds)) }
      })
      if (read !== undefined) return read.value
      this.#refuse("the live view holds no file of the rollout")
    } catch (error) {
      if (error instanceof RolloutChanged) this.#changed ??= error.message
      this.#refuse(
        error instanceof RolloutChanged
          ? error.message
          : `the rollout could not be read: ${messageFor(error)}`,
      )
    }
    return undefined
  }

  #rows(
    file: FileHandle,
    dispatchMessageIds: WeakMap<CodexRowMessage, string>,
  ): (entry: CodexHistoryEntry) => Promise<CodexRowMessage> {
    const reader = transcriptReader(this.#deliveries)
    let last: { readonly line: RolloutLine; readonly events: CodexTranscriptEvent[] } | undefined
    const eventsAt = async ({ line }: RolloutRead): Promise<CodexTranscriptEvent[]> => {
      if (last === undefined || last.line !== line) {
        last = { events: reader(await lineAt(file, line)), line }
      }
      return last.events
    }
    return async (entry) => {
      const { drawn } = entry
      const found = picked(await eventsAt(drawn.read), drawn.pick)
      let event: CodexRowEvent | undefined
      if (found === undefined || found.kind !== "note") {
        event = found
      } else if (drawn.user !== undefined) {
        const { id, read } = drawn.user
        const user = picked(await eventsAt(read), { id, kind: "user" })
        const note = user?.kind === "user" ? attachmentNote(found, user) : undefined
        if (note !== undefined) event = { kind: "note", note }
      }
      const row =
        event === undefined
          ? undefined
          : codexRow(event, drawn.timestamp, drawn.context, drawn.toolName, drawn.failed === true)
      if (
        row === undefined ||
        row.message.role !== entry.role ||
        row.message["origin"] !== entry.origin ||
        row.dispatchMessageId !== drawn.dispatchMessageId ||
        agentStreamKey(row.message) !== agentStreamKey(entry)
      ) {
        throw new RolloutChanged("a line of the rollout no longer draws the row the live view drew")
      }
      if (entry.dispatchMessageId !== undefined) {
        dispatchMessageIds.set(row.message, entry.dispatchMessageId)
      }
      return row.message
    }
  }
}

export interface RolloutFollowing {
  readonly path: string
  readonly codexHome?: string
  readonly inboxDirectory: string
  readonly isReminder?: (clientId: string) => boolean
  readonly stream: CodexAgentStream | undefined
  readonly onEvent?: (event: CodexTranscriptEvent) => void
  readonly warn: (text: string) => void
  readonly pollMs?: number
}

function recordedFollowing(directory: string, warn: (text: string) => void): () => void {
  const notRecorded = (error: unknown): void =>
    warn(`the times of following a Codex session are not recorded: ${messageFor(error)}`)
  try {
    const end = recordFollowing(directory)
    return () => {
      try {
        end()
      } catch (error) {
        notRecorded(error)
      }
    }
  } catch (error) {
    notRecorded(error)
    return () => undefined
  }
}

export async function stopFollowing(
  follower: TranscriptFollower | undefined,
  stream: Pick<CodexAgentStream, "stop"> | undefined,
): Promise<void> {
  if (follower !== undefined && (await follower.withFile(async () => true)) === true) {
    await settledWithin(follower.read(), SHUTDOWN_SETTLE_MS)
  }
  follower?.stop()
  stream?.stop()
}

export function followRollout(options: RolloutFollowing): TranscriptFollower {
  const { path, stream, warn } = options
  const endFollowing = recordedFollowing(options.inboxDirectory, warn)
  const deliveries = viewDeliveries(options.inboxDirectory, options.isReminder)
  const read = transcriptReader(deliveries)
  let rollout: CodexRollout | undefined
  let caughtUp: (() => void) | undefined
  if (stream !== undefined) {
    rollout = new CodexRollout(path, deliveries, warn, (use) => follower.withFile(use))
    caughtUp = stream.attachRollout(rollout, options.codexHome)
  }
  const follower = followTranscript(
    path,
    (line, at) => {
      const events = read(line)
      const where = rollout?.line(at, events)
      for (const event of events) {
        options.onEvent?.(event)
        stream?.event(event, where, rollout)
      }
    },
    {
      warn,
      ...(options.pollMs === undefined ? {} : { pollMs: options.pollMs }),
      ...(caughtUp === undefined ? {} : { caughtUp }),
    },
  )
  return {
    ...follower,
    stop() {
      follower.stop()
      endFollowing()
    },
  }
}
