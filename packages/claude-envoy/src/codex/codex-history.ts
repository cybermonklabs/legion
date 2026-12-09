import { createHash } from "node:crypto"
import { type FileHandle, open } from "node:fs/promises"
import { messageFor } from "@legion/envoy-client/errors"
import {
  type AgentStreamHistoryRead,
  type AgentStreamHistorySource,
  agentStreamKey,
} from "@legion/pi-shared/agent-stream"
import {
  type CodexAgentStream,
  type CodexRow,
  type CodexRowContext,
  type CodexRowEvent,
  type CodexRowMessage,
  type CodexRowTranscriptEvent,
  codexRow,
} from "./codex-agent-stream"
import { inboxDeliveries } from "./codex-inbox"
import {
  attachmentNote,
  type CodexNoteCandidate,
  type CodexTranscriptEvent,
  followTranscript,
  type TranscriptFollower,
  type TranscriptLineAt,
  type TranscriptReader,
  transcriptReader,
} from "./codex-transcript"

/**
 * "Load earlier turns" for a Codex session, from its rollout.
 *
 * The live view reads the rollout once, from its first line (`followRollout`). For each row it
 * draws, the rollout's index (`CodexRollout`) keeps where the row stands and where its words are,
 * never the words: the row's identity and place as the shared publisher took them, the line it
 * was read from by byte range and sha256 digest, the `session_meta` line the reader had read
 * before it, whether the reader read it as the prompt that opened a turn of `codex exec resume`
 * (`TranscriptReader.execResumePrompt`), and what the session knew as the row was drawn
 * (`CodexRowContext`). A history page reads only the lines of the rows it selects, with a reader
 * made as the live one was (`transcriptReader(inboxDeliveries(<the session's inbox>))`, handed
 * that `session_meta` line first and set to that turn fact before each line), and draws each row
 * with the live view's own projection (`codexRow`) and what the index kept. So a page names each
 * row as the live view did, a realtime delegation among them, though it reads none of the lines
 * that opened the row's turn. A page whose line is no longer what the live view read, in a file
 * replaced, cut short or written over, is refused with the reason, never drawn from other words.
 */

/** The time the reader gives a line that holds no timestamp of its own: the epoch, so its row
 *  takes the place just after the row before it (`at`, `./codex-agent-stream`) in every process
 *  that reads the rollout, and never the clock of the one that read it. */
const UNDATED_LINE_AT = 0

/** One completed line of the rollout: the byte it starts at, its length in bytes without its
 *  newline, and the sha256 of those bytes. */
export interface RolloutLine {
  readonly start: number
  readonly bytes: number
  readonly digest: string
}

/** Where the live view's reader read a line: the line, the `session_meta` line it had read before
 *  it, which names the session's source, and whether the reader read the line as the prompt that
 *  opened a turn of `codex exec resume`, which it learned from the lines that opened the turn
 *  (`transcriptReader`, `TranscriptReader.execResumePrompt`). */
export interface RolloutRead {
  readonly line: RolloutLine
  readonly meta: RolloutLine | undefined
  readonly execResumePrompt: boolean
}

/** Which event of its line a row shows: its kind and id, a tool result's by its call's id. */
export interface RowPick {
  readonly kind: CodexRowEvent["kind"]
  readonly id: string
}

/** Where a row the live view draws is in the rollout, and what the session knew as it was drawn. */
export interface CodexRowSource {
  readonly read: RolloutRead
  readonly pick: RowPick
  /** For Codex's note for a local file, the UserMessage that told it apart (`attachmentNote`). */
  readonly user?: { readonly read: RolloutRead; readonly id: string }
  readonly context: CodexRowContext
  /** A tool result's tool, as the live view knew it from the call. */
  readonly toolName?: string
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

/** Whether an event of each kind draws a row, by itself or as an item of a person's message. */
const DRAWS_ROWS: Readonly<Record<CodexTranscriptEvent["kind"], boolean>> = {
  assistant: true,
  "attachment-notes": true,
  event: true,
  paths: false,
  reasoning: true,
  settings: false,
  "tool-call": true,
  "tool-result": true,
  "turn-ended": false,
  "turn-started": false,
  user: true,
}

const decoder = new TextDecoder()

function digestOf(body: Uint8Array): string {
  return createHash("sha256").update(body).digest("base64")
}

/** The words of `line`, read from `file` by its byte range, refused where its bytes are not the
 *  ones the live view read. */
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

/** The event of `events`, an item of a person's message among them, that `pick` names. */
function picked(
  events: readonly CodexTranscriptEvent[],
  pick: RowPick,
): CodexRowTranscriptEvent | CodexNoteCandidate | undefined {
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

/**
 * The index of one session's rollout, which the live view keeps as it draws the rollout's rows
 * (`drawn`), and the history source the shared publisher builds the session's pages from
 * (`AgentStreamPublisher.attachHistory`). It holds one entry for each slot the publisher opened, in
 * the order it opened them, so a page counts each row's journal place as the live view gave it;
 * and the one file it was read from, and how far, so a page reads no other file's lines.
 */
export class CodexRollout implements AgentStreamHistorySource<CodexHistoryEntry, CodexRowMessage> {
  readonly #path: string
  readonly #inboxDirectory: string
  readonly #warn: (text: string) => void
  /** The file the lines were read from. */
  #file: { readonly dev: number; readonly ino: number } | undefined
  /** The byte after the newline of the last line read: every line the index names is before it. */
  #end = 0
  /** The last `session_meta` line read. */
  #meta: RolloutLine | undefined
  /** Why the index no longer names the rollout's lines, once it does not. */
  #changed: string | undefined
  readonly #entries: CodexHistoryEntry[] = []
  /** Where each row's newest entry is in `#entries`, by the row's key. */
  readonly #latest = new Map<string, number>()

  constructor(path: string, inboxDirectory: string, warn: (text: string) => void) {
    this.#path = path
    this.#inboxDirectory = inboxDirectory
    this.#warn = warn
  }

  /**
   * Notes the completed line at `at`, which the session's reader read into `events`, and answers
   * where it was read for the rows they draw: undefined for a line that draws none, and once the
   * index no longer names the file's lines. `meta` says the line was a `session_meta` line, which
   * a page's reader reads before each later line; `execResumePrompt` is what the reader held of
   * the line's turn before it read the line (`TranscriptReader.execResumePrompt`), which a page's
   * reader is set to before it reads the line again.
   */
  line(
    at: TranscriptLineAt,
    events: readonly CodexTranscriptEvent[],
    meta: boolean,
    execResumePrompt: boolean,
  ): RolloutRead | undefined {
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
    if (!meta && !events.some((event) => DRAWS_ROWS[event.kind])) return undefined
    const line: RolloutLine = { bytes: at.body.length, digest: digestOf(at.body), start: at.start }
    const read: RolloutRead = { execResumePrompt, line, meta: this.#meta }
    if (meta) this.#meta = line
    return read
  }

  /**
   * Keeps where the row `row` the live view just drew is (`source`): as a new entry where the
   * publisher opened a slot for it (`opened`), else in place of the entry of the slot the
   * publisher's ring still holds, which keeps its place and takes the row's newer words.
   */
  drawn(row: CodexRow, source: CodexRowSource | undefined, opened: boolean): void {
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
    if (opened) {
      this.#latest.set(key, this.#entries.length)
      this.#entries.push({
        ...identity,
        dispatchMessageId: row.dispatchMessageId,
        drawn,
        timestamp: message.timestamp,
      })
      return
    }
    const index = this.#latest.get(key)
    const previous = index === undefined ? undefined : this.#entries[index]
    if (index === undefined || previous === undefined) {
      this.#change("the live view drew a row again that the index does not hold")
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
    this.#warn(`the Codex live view reads no more earlier turns from ${this.#path}: ${reason}`)
  }

  #refuse(reason: string): void {
    this.#warn(`a page of the Codex session's earlier turns was refused: ${reason}`)
  }

  /** Hands `use` a reader of each selected entry's row from the rollout, the file the index was
   *  read from, and answers undefined, with the reason, where it can no longer read them. The
   *  file is closed before the reason is given. */
  async #withBodies<T>(
    use: (materialize: (entry: CodexHistoryEntry) => Promise<CodexRowMessage>) => Promise<T>,
    dispatchMessageIds: WeakMap<CodexRowMessage, string>,
  ): Promise<T | undefined> {
    let file: FileHandle | undefined
    let refusal: string | undefined
    let result: T | undefined
    try {
      file = await open(this.#path, "r")
      const { dev, ino, size } = await file.stat()
      // The live view may have seen the file change while this page waited for it.
      if (this.#changed !== undefined) throw new RolloutChanged(this.#changed)
      if (this.#file !== undefined && (dev !== this.#file.dev || ino !== this.#file.ino)) {
        throw new RolloutChanged("the rollout was replaced since the live view read it")
      }
      if (size < this.#end) {
        throw new RolloutChanged("the rollout was cut short since the live view read it")
      }
      result = await use(this.#rows(file, dispatchMessageIds))
    } catch (error) {
      if (error instanceof RolloutChanged) this.#changed ??= error.message
      refusal =
        error instanceof RolloutChanged
          ? error.message
          : `the rollout could not be read: ${messageFor(error)}`
    } finally {
      await file?.close().catch(() => undefined)
    }
    if (refusal === undefined) return result
    this.#refuse(refusal)
    return undefined
  }

  /** Draws each entry's row again from its line in `file`, with the live view's own projection
   *  and what the index kept of it, and refuses one the line no longer draws as it was drawn. */
  #rows(
    file: FileHandle,
    dispatchMessageIds: WeakMap<CodexRowMessage, string>,
  ): (entry: CodexHistoryEntry) => Promise<CodexRowMessage> {
    // The reader is made as the live one was, and reads the inbox's records at each ask.
    const deliveries = inboxDeliveries(this.#inboxDirectory)
    let reader:
      | { readonly read: TranscriptReader; readonly meta: RolloutLine | undefined }
      | undefined
    let last: { readonly line: RolloutLine; readonly events: CodexTranscriptEvent[] } | undefined
    const eventsAt = async ({
      execResumePrompt,
      line,
      meta,
    }: RolloutRead): Promise<CodexTranscriptEvent[]> => {
      if (reader === undefined || reader.meta !== meta) {
        reader = { meta, read: transcriptReader(deliveries) }
        last = undefined
        // The session's source, which names a realtime delegation, as the live reader had it.
        if (meta !== undefined) reader.read(await lineAt(file, meta), UNDATED_LINE_AT)
      }
      if (last === undefined || last.line !== line) {
        const words = await lineAt(file, line)
        // What the live reader held of the line's turn, which names a realtime delegation too:
        // the lines that opened the turn are not read here.
        reader.read.execResumePrompt = execResumePrompt
        last = { events: reader.read(words, UNDATED_LINE_AT), line }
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
          : codexRow(event, drawn.timestamp, drawn.context, drawn.toolName)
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
  /** The session's own inbox, which names each row this plugin delivered (`inboxDeliveries`). */
  readonly inboxDirectory: string
  /** The live view the rollout is drawn into, which answers "Load earlier turns" from it. */
  readonly stream: CodexAgentStream | undefined
  /** Takes each event, in rollout order, before the live view does. */
  readonly onEvent?: (event: CodexTranscriptEvent) => void
  readonly warn: (text: string) => void
  readonly pollMs?: number
}

/**
 * Reads the session's rollout at `path` from its first line, then each line Codex appends, with a
 * reader that names each row this plugin delivered from the session's own inbox. Each event goes
 * to `onEvent`, then to the live view with where it was read. The live view draws this rollout
 * from now on, and answers "Load earlier turns" from its index (`CodexRollout`).
 */
export function followRollout(options: RolloutFollowing): TranscriptFollower {
  const { path, stream, warn } = options
  const read = transcriptReader(inboxDeliveries(options.inboxDirectory))
  let rollout: CodexRollout | undefined
  if (stream !== undefined) {
    rollout = new CodexRollout(path, options.inboxDirectory, warn)
    stream.attachRollout(rollout)
  }
  return followTranscript(
    path,
    (line, at) => {
      const meta = read.meta
      const execResumePrompt = read.execResumePrompt
      const events = read(line, UNDATED_LINE_AT)
      const where = rollout?.line(at, events, read.meta !== meta, execResumePrompt)
      for (const event of events) {
        options.onEvent?.(event)
        stream?.event(event, where)
      }
    },
    { warn, ...(options.pollMs === undefined ? {} : { pollMs: options.pollMs }) },
  )
}
