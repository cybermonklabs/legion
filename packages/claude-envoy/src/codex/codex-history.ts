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
import { processStarted } from "../session-identity"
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

/**
 * "Load earlier turns" for a Codex session, from its rollout.
 *
 * The live view reads the rollout once, from its first line (`followRollout`). For each row it
 * draws, the rollout's index (`CodexRollout`) keeps where the row stands and where its words are,
 * never the words: the row's identity and place as the shared publisher took them, the line it
 * was read from by byte range and sha256 digest, and what the session knew as the row was drawn
 * (`CodexRowContext`). A history page reads only the lines of the rows it selects, each alone, with
 * the deliveries the live reader reads (`transcriptReader`, `inboxDeliveries`), and draws each row
 * with the live view's own projection (`codexRow`) and what the index kept. A
 * page whose line is no longer what the live view read, in a file replaced, cut short or written
 * over, is refused with the reason, never drawn from other words.
 */

/** Where the live view's reader read a line: the completed line of the rollout, which the reader
 *  reads alone (`transcriptReader`). */
export interface RolloutRead {
  readonly line: FileLine
}

/** Which event of its line a row shows: its kind and id, a tool result's by its call's id. */
export interface RowPick {
  readonly kind: CodexRowEvent["kind"]
  readonly id: string
}

/** Where the rollout holds an event of a row's own: its line, and its id there. */
export interface RolloutEvent {
  readonly read: RolloutRead
  readonly id: string
}

/** Where a row the live view draws is in the rollout, and what the session knew as it was drawn. */
export interface CodexRowSource {
  readonly read: RolloutRead
  readonly pick: RowPick
  /** For Codex's note for a local file, the UserMessage that told it apart (`attachmentNote`). */
  readonly user?: RolloutEvent
  readonly context: CodexRowContext
  /** A tool result's tool, as the live view knew it from the call. */
  readonly toolName?: string
  /** For a tool result, the record Codex completed for its call (`CodexRowFacts.item`). */
  readonly item?: RolloutEvent
  /** For an `update_plan` call's result, that call, and the session's `update_plan` call before
   *  it where there was one, whose lists its view compares (`CodexRowFacts.plan`). */
  readonly plan?: { readonly call: RolloutEvent; readonly previous?: RolloutEvent }
  /** For a subagent's notice, the children the live view named (`CodexRowFacts.subagentIds`). */
  readonly subagentIds?: readonly string[]
}

/** A row as the live view drew it: where it is, the place its message took, and the Dispatch
 *  message the live view drew it with. */
interface DrawnRow extends CodexRowSource {
  readonly timestamp: number
  readonly dispatchMessageId: string | undefined
}

/**
 * One row of the index: the fields the shared publisher reads a row's identity and place from
 * (`agentStreamKey`), the Dispatch message the publisher keeps with the row, and where the row is.
 * It holds no words.
 */
export interface CodexHistoryEntry {
  readonly role: CodexRowMessage["role"]
  /** The place the publisher gave the row when it first took it. */
  readonly timestamp: number
  readonly streamId: unknown
  readonly id: unknown
  readonly origin: unknown
  readonly toolCallId: unknown
  readonly dispatchMessageId: string | undefined
  readonly drawn: DrawnRow
}

/** Why a page cannot be drawn from the rollout as the live view read it. */
class RolloutChanged extends Error {}

/** Whether an event of each kind draws a row, by itself or as an item of a person's message, or
 *  holds the record of a call that a row is drawn with. */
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

/** The words of `line`, read from `file` by its byte range (`lineBytes`), refused where the file
 *  ends inside it or its bytes are not the ones the live view read. */
async function lineAt(file: FileHandle, line: FileLine): Promise<string> {
  const body = await lineBytes(file, line)
  if (body === undefined) {
    throw new RolloutChanged("a line of the rollout is no longer the one the live view read")
  }
  return decoder.decode(body)
}

/** The record of a call among `events` whose id is `id`. */
function toolItem(
  events: readonly CodexTranscriptEvent[],
  id: string,
): CodexToolItemEvent | undefined {
  for (const event of events) {
    if (event.kind === "tool-item" && event.id === id) return event
  }
  return undefined
}

/** The event of `events`, an item of a person's message among them, that `pick` names: a nested
 *  call's row by the record it is drawn from. */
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

/** Runs `use` with the rollout of the session's subagent `thread` and answers what `use` answers:
 *  the file its follower holds, the one at its path or the one that left it, else the file found
 *  at its place now (`childRollout`), which a follower started again opens once its first read
 *  runs; undefined where none can be read. */
export type ChildFiles = <T>(
  thread: string,
  use: (file: FileHandle) => Promise<T>,
) => Promise<T | undefined>

/**
 * The index of one session's rollout, which the live view keeps as it draws the rollout's rows
 * (`drawn`), and the history source the shared publisher builds the session's pages from
 * (`AgentStreamPublisher.attachHistory`). It holds one entry for each row the live view drew, in
 * the order it first drew them, each at the time the live view gave it, which a page orders by;
 * and the one file it was read from, and how far, so a page reads no other file's lines.
 */
export class CodexRollout implements AgentStreamHistorySource<CodexHistoryEntry, CodexRowMessage> {
  readonly #path: string
  readonly #deliveries: CodexDeliveries
  readonly #warn: (text: string) => void
  /** Runs a read on the file the follower reads (`TranscriptFollower.withFile`). */
  readonly #followed: TranscriptFollower["withFile"]
  /** Runs a read on a subagent's rollout as the follower holds it. */
  readonly #childFiles: ChildFiles
  /** The file the lines were read from. */
  #file: { readonly dev: number; readonly ino: number } | undefined
  /** The byte after the newline of the last line read: every line the index names is before it. */
  #end = 0
  /** Why the index no longer names the rollout's lines, once it does not. */
  #changed: string | undefined
  readonly #entries: CodexHistoryEntry[] = []
  /** Where each row's newest entry is in `#entries`, by the row's key. */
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

  /** Runs `use` with the rollout of the session's subagent `thread` (`ChildFiles`). */
  withChildFile<T>(thread: string, use: (file: FileHandle) => Promise<T>): Promise<T | undefined> {
    return this.#childFiles(thread, use)
  }

  /**
   * Notes the completed line at `at`, which the session's reader read into `events`, and answers
   * where it was read for the rows they draw: undefined for a line that draws none, and once the
   * index no longer names the file's lines.
   */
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
    // Once the file changed, the end stays where the lines the index names end.
    if (this.#changed !== undefined) return undefined
    this.#end = at.start + at.body.length + 1
    if (!events.some((event) => DRAWS_ROWS[event.kind])) return undefined
    return { line: fileLineAt(at.body, at.start) }
  }

  /**
   * Keeps where the row `row` the live view just drew is (`source`): as a new entry for a row the
   * index does not hold yet, else in place of that row's entry, which keeps its time and takes the
   * row's newer words.
   */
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

  /** The words of the line `read` names, as the live view read it, or undefined, with the
   *  reason, where the rollout no longer holds them: a picture's bytes are read from its line. */
  lineText(read: RolloutRead): Promise<string | undefined> {
    return this.#withFile((file) => lineAt(file, read.line))
  }

  /** Where the line of the row the live view drew under `key` (`agentStreamKey`) is, where the
   *  index holds it: a picture a row holds is read again from that line. */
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

  /** Hands `use` the file the follower reads, which is the one the index was read from also after
   *  the rollout left its path, and answers undefined, with the reason, where it can no longer
   *  read the lines the index names. */
  async #withFile<T>(use: (file: FileHandle) => Promise<T>): Promise<T | undefined> {
    try {
      const read = await this.#followed(async (file) => {
        const { dev, ino, size } = await file.stat()
        // The live view may have seen the file change while this page waited for it.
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

  /** Draws each entry's row again from its line in `file`, with the live view's own projection
   *  and what the index kept of it, and refuses one the line no longer draws as it was drawn. */
  #rows(
    file: FileHandle,
    dispatchMessageIds: WeakMap<CodexRowMessage, string>,
  ): (entry: CodexHistoryEntry) => Promise<CodexRowMessage> {
    // The live reader's deliveries, which read the inbox's records at each ask and give a row the
    // answer they gave the live view.
    const reader = transcriptReader(this.#deliveries)
    let last: { readonly line: FileLine; readonly events: CodexTranscriptEvent[] } | undefined
    const eventsAt = async ({ line }: RolloutRead): Promise<CodexTranscriptEvent[]> => {
      if (last === undefined || last.line !== line) {
        last = { events: reader(await lineAt(file, line), line.start), line }
      }
      return last.events
    }
    /** The list the `update_plan` call `call` names wrote, as its line holds it. */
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
      // The words are the line's, which its digest proves; the row, its sender and its Dispatch
      // message must be the ones the live view drew.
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
  /** The session's rollout, its `transcript_path`. */
  readonly path: string
  /** The plugin's state directory and the session's id, which name the session's own inbox: it
   *  names each row this plugin delivered (`inboxDeliveries`). */
  readonly stateDirectory: string
  readonly sessionId: string
  /** The live view the rollout is drawn into, which answers "Load earlier turns" from it. */
  readonly stream: CodexAgentStream | undefined
  /** Takes each event, in rollout order, before the live view does. */
  readonly onEvent?: (event: CodexTranscriptEvent) => void
  readonly warn: (text: string) => void
  readonly pollMs?: number
}

/** The rollout of the session's subagent `thread`, which Codex writes as it writes the session's
 *  own (`rollout-<time>-<thread id>.jsonl`): in the session's directory, else, for a subagent
 *  started on a later day, in another day's directory of the same sessions tree
 *  (`sessions/<yyyy>/<mm>/<dd>/`). The newest such file where there are several. */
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

/** A subagent's rollout that the session's follower follows (`followRollout`). */
interface FollowedChild {
  /** Where the rollout was found when it was last followed. */
  path: string
  /** A reader of its own: it reads the child's history from where the child's own starts. */
  readonly read: (raw: string) => CodexTranscriptEvent[]
  /** The follower, while one follows the rollout. */
  follower: TranscriptFileFollower | undefined
  /** Where the follower let go stood, from which a follower started again reads on. */
  place: TranscriptPlace | undefined
  /** The follower is to be let go once it has read the rollout through (`letGoEnded`). */
  closing: boolean
}

/**
 * Reads the session's rollout at `path` from its first line, then each line Codex appends, with a
 * reader that names each row this plugin delivered from the session's own inbox. Each event of a
 * line goes to `onEvent` and to the live view with where it was read. A file the follower reads
 * again from its first line, one that took the path's place or one cut short
 * (`followTranscript`), is read by a new reader of new deliveries, so its rows are named as a
 * process started on it names them, never by an answer given for a byte of the file before.
 * The live view draws this rollout from now on, and answers "Load earlier turns" from its index
 * (`CodexRollout`), read through the file this follower reads; once every line the rollout held
 * when this began is read, the live view is told so (`CodexAgentStream.caughtUp`). Each subagent
 * the session's records, or a followed subagent's own, name is followed the same way in its own
 * rollout, from its first line, into the live view alone (`CodexAgentStream.childEvent`); one
 * whose rollout is not there yet is looked for again at the next record that names it. A
 * subagent's page and pictures are read through the file its follower holds (`ChildFiles`). A
 * follower holds its file until it stops, so a subagent's is let go once the session's work has
 * ended the subagent and its rollout is read through, and a later record that names the subagent,
 * or acts on its task, follows it again from the line after the last one read: in the same file
 * from where its last follower stood, and in a file that took its path's place as a follower
 * reads one (`followTranscript`), since Codex writes a subagent's rollout as it writes the
 * session's.
 */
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
  /** The byte after the last line read: a line that starts before it starts the file again. */
  let end = 0
  const timing = options.pollMs === undefined ? {} : { pollMs: options.pollMs }
  const children = new Map<string, FollowedChild>()
  const childFiles: ChildFiles = async (thread, use) => {
    const child = children.get(thread)
    if (child === undefined) return undefined
    // A follower holds no file until its first read opens one (`TranscriptFollower.withFile`).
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
  /** Follows each subagent `event` names, and again each followed one whose task it acts on. */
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
