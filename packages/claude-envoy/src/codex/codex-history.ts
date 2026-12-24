import type { FileHandle } from "node:fs/promises"
import { basename, dirname, join } from "node:path"
import type { AgentStreamPlan } from "@legion/contracts"
import { messageFor } from "@legion/envoy-client/errors"
import {
  type AgentStreamHistoryRead,
  type AgentStreamHistorySource,
  agentStreamKey,
} from "@legion/pi-shared/agent-stream"
import { type FileLine, fileLineAt, lineBytes } from "../file-lines"
import {
  followTranscript,
  type TranscriptFileFollower,
  type TranscriptFollower,
  type TranscriptLineAt,
  type TranscriptPlace,
  withOpenedFile,
} from "../transcript-follower"
import type { CodexAgentStream } from "./codex-agent-stream"
import { type CodexDeliveries, inboxDeliveries } from "./codex-inbox"
import { processStarted } from "./codex-process-reads"
import {
  type CodexCallItemEvent,
  type CodexRow,
  type CodexRowContext,
  type CodexRowEvent,
  type CodexRowFacts,
  type CodexRowMessage,
  type CodexToolItemEvent,
  codexRow,
} from "./codex-rows"
import { CodexSubagents } from "./codex-subagents"
import { threadIdShape } from "./codex-thread-id"
import { codexLinkedTasks, codexUpdatedPlan, isCodexCallItem } from "./codex-tool-kinds"
import {
  attachmentNote,
  type CodexNoteCandidate,
  type CodexTranscriptEvent,
  transcriptReader,
} from "./codex-transcript"

export interface RolloutRead {
  readonly line: FileLine
}

export interface RowPick {
  readonly kind: CodexRowEvent["kind"]
  readonly id: string
}

export interface RolloutEvent {
  readonly read: RolloutRead
  readonly id: string
}

export interface CodexRowSource {
  readonly read: RolloutRead
  readonly pick: RowPick
  readonly user?: RolloutEvent
  readonly context: CodexRowContext
  readonly toolName?: string
  readonly item?: RolloutEvent
  readonly plan?: { readonly call: RolloutEvent; readonly previous?: RolloutEvent }
  readonly subagentIds?: readonly string[]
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
  agent: false,
  assistant: true,
  "attachment-notes": true,
  event: true,
  history: false,
  paths: false,
  reasoning: true,
  settings: false,
  "tool-call": true,
  "tool-item": true,
  "tool-result": true,
  "turn-ended": false,
  "turn-started": false,
  user: true,
}

const decoder = new TextDecoder()

async function lineAt(file: FileHandle, line: FileLine): Promise<string> {
  const body = await lineBytes(file, line)
  if (body === undefined) {
    throw new RolloutChanged("a line of the rollout is no longer the one the live view read")
  }
  return decoder.decode(body)
}

function toolItem(
  events: readonly CodexTranscriptEvent[],
  id: string,
): CodexToolItemEvent | undefined {
  for (const event of events) {
    if (event.kind === "tool-item" && event.id === id) return event
  }
  return undefined
}

function picked(
  events: readonly CodexTranscriptEvent[],
  pick: RowPick,
): Exclude<CodexRowEvent, { kind: "note" }> | CodexNoteCandidate | undefined {
  if (pick.kind === "item-call" || pick.kind === "item-result") {
    const found = toolItem(events, pick.id)
    if (found === undefined || !isCodexCallItem(found.item)) return undefined
    const item: CodexCallItemEvent = { ...found, item: found.item }
    return { item, kind: pick.kind }
  }
  for (const event of events) {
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

export type ChildFiles = <T>(
  thread: string,
  use: (file: FileHandle) => Promise<T>,
) => Promise<T | undefined>

export class CodexRollout implements AgentStreamHistorySource<CodexHistoryEntry, CodexRowMessage> {
  readonly #path: string
  readonly #deliveries: CodexDeliveries
  readonly #warn: (text: string) => void
  readonly #followed: TranscriptFollower["withFile"]
  readonly #childFiles: ChildFiles
  #file: { readonly dev: number; readonly ino: number } | undefined
  #end = 0
  #changed: string | undefined
  readonly #entries: CodexHistoryEntry[] = []
  readonly #latest = new Map<string, number>()

  constructor(
    path: string,
    deliveries: CodexDeliveries,
    warn: (text: string) => void,
    followed: TranscriptFollower["withFile"],
    childFiles: ChildFiles,
  ) {
    this.#path = path
    this.#deliveries = deliveries
    this.#warn = warn
    this.#followed = followed
    this.#childFiles = childFiles
  }

  withChildFile<T>(thread: string, use: (file: FileHandle) => Promise<T>): Promise<T | undefined> {
    return this.#childFiles(thread, use)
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
    if (!events.some((event) => DRAWS_ROWS[event.kind])) return undefined
    return { line: fileLineAt(at.body, at.start) }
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
      withMessageBodies: (use) =>
        this.#withFile((file) => use(this.#rows(file, dispatchMessageIds))),
    }
  }

  lineText(read: RolloutRead): Promise<string | undefined> {
    return this.#withFile((file) => lineAt(file, read.line))
  }

  rowRead(key: string): RolloutRead | undefined {
    if (this.#changed !== undefined) return undefined
    const index = this.#latest.get(key)
    return index === undefined ? undefined : this.#entries[index]?.drawn.read
  }

  #change(reason: string): void {
    if (this.#changed !== undefined) return
    this.#changed = reason
    this.#warn(`the Codex live view reads no more earlier turns from ${this.#path}: ${reason}`)
  }

  #refuse(reason: string): void {
    this.#warn(`a page of the Codex session's earlier turns was refused: ${reason}`)
  }

  async #withFile<T>(use: (file: FileHandle) => Promise<T>): Promise<T | undefined> {
    try {
      const read = await this.#followed(async (file) => {
        const { dev, ino, size } = await file.stat()
        if (this.#changed !== undefined) throw new RolloutChanged(this.#changed)
        if (this.#file !== undefined && (dev !== this.#file.dev || ino !== this.#file.ino)) {
          throw new RolloutChanged("the rollout was replaced since the live view read it")
        }
        if (size < this.#end) {
          throw new RolloutChanged("the rollout was cut short since the live view read it")
        }
        return { value: await use(file) }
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
    let last: { readonly line: FileLine; readonly events: CodexTranscriptEvent[] } | undefined
    const eventsAt = async ({ line }: RolloutRead): Promise<CodexTranscriptEvent[]> => {
      if (last === undefined || last.line !== line) {
        last = { events: reader(await lineAt(file, line), line.start), line }
      }
      return last.events
    }
    const updatedPlan = async (call: RolloutEvent): Promise<AgentStreamPlan> => {
      const found = picked(await eventsAt(call.read), { id: call.id, kind: "tool-call" })
      const plan = found?.kind === "tool-call" ? codexUpdatedPlan(found) : undefined
      if (plan === undefined) {
        throw new RolloutChanged("a line of the rollout no longer holds a to-do update")
      }
      return plan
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
      let item: CodexToolItemEvent | undefined
      if (drawn.item !== undefined) {
        item = toolItem(await eventsAt(drawn.item.read), drawn.item.id)
        if (item === undefined) {
          throw new RolloutChanged("a line of the rollout no longer holds the record of a call")
        }
      }
      let plan: CodexRowFacts["plan"]
      if (drawn.plan !== undefined) {
        const updated = await updatedPlan(drawn.plan.call)
        const previous =
          drawn.plan.previous === undefined ? undefined : await updatedPlan(drawn.plan.previous)
        plan = { plan: updated, ...(previous !== undefined && { previous }) }
      }
      const row =
        event === undefined
          ? undefined
          : codexRow(event, drawn.timestamp, drawn.context, {
              ...(drawn.toolName !== undefined && { toolName: drawn.toolName }),
              ...(item !== undefined && { item: item.item }),
              ...(plan !== undefined && { plan }),
              ...(drawn.subagentIds !== undefined && { subagentIds: drawn.subagentIds }),
            })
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
  readonly stateDirectory: string
  readonly sessionId: string
  readonly stream: CodexAgentStream | undefined
  readonly onEvent?: (event: CodexTranscriptEvent) => void
  readonly warn: (text: string) => void
  readonly pollMs?: number
}

// Codex writes a subagent's rollout as it writes the session's
// (`rollout-<time>-<thread id>.jsonl`), under the day the subagent started
// (`sessions/<yyyy>/<mm>/<dd>/`).
function childRollout(path: string, thread: string): string | undefined {
  if (!threadIdShape(thread)) return undefined
  const name = `rollout-*-${thread}.jsonl`
  const day = dirname(path)
  const sessions = dirname(dirname(dirname(day)))
  for (const [cwd, pattern] of [
    [day, name],
    ...(basename(sessions) === "sessions" ? [[sessions, join("*", "*", "*", name)]] : []),
  ] as const) {
    const found: string[] = []
    try {
      for (const file of new Bun.Glob(pattern).scanSync({ absolute: true, cwd })) found.push(file)
    } catch {
      continue
    }
    const newest = found.sort().at(-1)
    if (newest !== undefined) return newest
  }
  return undefined
}

interface FollowedChild {
  path: string
  readonly read: (raw: string) => CodexTranscriptEvent[]
  follower: TranscriptFileFollower | undefined
  place: TranscriptPlace | undefined
  closing: boolean
}

export function followRollout(options: RolloutFollowing): TranscriptFollower {
  const { path, stream, warn } = options
  const sessionDeliveries = (): CodexDeliveries =>
    inboxDeliveries(
      options.stateDirectory,
      options.sessionId,
      (pid, started) => processStarted(pid) === started,
    )
  let deliveries = sessionDeliveries()
  let read = transcriptReader(deliveries)
  let end = 0
  const timing = options.pollMs === undefined ? {} : { pollMs: options.pollMs }
  const children = new Map<string, FollowedChild>()
  const childFiles: ChildFiles = async (thread, use) => {
    const child = children.get(thread)
    if (child === undefined) return undefined
    const held = await child.follower?.withFile(async (file) => ({ value: await use(file) }))
    return held === undefined
      ? withOpenedFile(childRollout(path, thread) ?? child.path, use)
      : held.value
  }
  let rollout: CodexRollout | undefined
  if (stream !== undefined) {
    rollout = new CodexRollout(path, deliveries, warn, (use) => parent.withFile(use), childFiles)
    stream.attachRollout(rollout)
  }
  const letGoEnded = (live: CodexAgentStream): void => {
    for (const [thread, child] of children) {
      const { follower } = child
      if (follower === undefined || child.closing || !live.childEnded(thread)) continue
      child.closing = true
      void follower.read().then(() => {
        child.closing = false
        if (child.follower !== follower || !live.childEnded(thread)) return
        child.place = follower.place()
        follower.stop()
        child.follower = undefined
      })
    }
  }
  const follow = (live: CodexAgentStream, thread: string): void => {
    const known = children.get(thread)
    if (known?.follower !== undefined) return
    const childPath = childRollout(path, thread) ?? known?.path
    if (childPath === undefined) return
    const child: FollowedChild = known ?? {
      closing: false,
      follower: undefined,
      path: childPath,
      place: undefined,
      read: transcriptReader(),
    }
    child.path = childPath
    children.set(thread, child)
    child.follower = followTranscript(
      childPath,
      (line) => {
        for (const event of child.read(line)) {
          live.childEvent(thread, childPath, event)
          followNamed(live, event)
        }
        letGoEnded(live)
      },
      { warn, ...timing, ...(child.place !== undefined && { from: child.place }) },
    )
  }
  const followNamed = (live: CodexAgentStream, event: CodexTranscriptEvent): void => {
    for (const thread of CodexSubagents.threads(event)) follow(live, thread)
    if (event.kind !== "tool-item") return
    for (const thread of codexLinkedTasks(event.item)) {
      if (children.has(thread)) follow(live, thread)
    }
  }
  const parent = followTranscript(
    path,
    (line, at) => {
      if (at.start < end) {
        deliveries = sessionDeliveries()
        read = transcriptReader(deliveries)
      }
      end = at.start + at.body.length + 1
      const events = read(line, at.start)
      const where = rollout?.line(at, events)
      for (const event of events) {
        options.onEvent?.(event)
        if (stream === undefined) continue
        stream.event(event, where)
        followNamed(stream, event)
      }
      if (stream !== undefined) letGoEnded(stream)
    },
    { warn, ...timing },
  )
  let stopped = false
  if (stream !== undefined) {
    void parent.read().then(() => {
      if (!stopped) stream.caughtUp()
    })
  }
  return {
    read: (signal) => parent.read(signal),
    withFile: (use) => parent.withFile(use),
    stop: () => {
      stopped = true
      parent.stop()
      for (const child of children.values()) child.follower?.stop()
    },
  }
}
