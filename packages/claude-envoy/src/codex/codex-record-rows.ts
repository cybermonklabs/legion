import { createHash } from "node:crypto"
import type { Stats } from "node:fs"
import { type FileHandle, realpath, stat } from "node:fs/promises"
import { basename } from "node:path"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"
import type {
  Binding,
  HostRead,
  JournalIdentity,
  RowReference,
} from "@legion/envoy-client/host/records"
import {
  ancestorRollout,
  type CodexHistoryBase,
  type CodexRolloutHead,
  jsonObject,
  openRollout,
  readExactly,
  rolloutHead,
  threadRollouts,
} from "./codex-rollouts"

/** One input that a rollout shows the model: a message, or the context a hook added. */
interface ShownInput {
  readonly kind: "user" | "hook"
  readonly text: string
  readonly at: number
  readonly uuid: string
  readonly start: number
  readonly end: number
  readonly digest: string
  clientId?: string
}

export interface CodexRecordRow extends Readonly<Omit<ShownInput, "start" | "end" | "digest">> {
  readonly key: string
  readonly reference: RowReference
}

interface ReadRollout {
  readonly stamp: Stats
  readonly complete: number
  readonly anchor: Buffer
  readonly head: CodexRolloutHead | undefined
  /** Where each line ends, and the ordinal it carries. */
  readonly ends: number[]
  readonly ordinals: (number | undefined)[]
  readonly firstUnread: number | undefined
  readonly inputs: ShownInput[]
}

/** A rollout read here. It stays open, because Codex writes on in it after it leaves its path. */
interface HeldRollout {
  readonly file: FileHandle
  readonly incarnation: string
  path: string
  /** Whether the latest look found the file at `path`. */
  placed: boolean
  own: boolean
  ancestor: HeldRollout | undefined
  content: ReadRollout | undefined
}

/** Names a row by what a move or a copy of its rollout keeps: the file's name and the row's bytes. */
export function rolloutRowKey({ location }: RowReference): string {
  return location.kind === "bytes"
    ? `${basename(location.fileId)}:${location.startByte}:${location.endByteExclusive}:${location.digest}`
    : location.entryId
}

const ANCHOR_BYTES = 4096

function words(content: unknown, kinds?: readonly unknown[]): string {
  if (!Array.isArray(content)) return typeof content === "string" ? content : ""
  return content
    .flatMap((part, index) => {
      const text = jsonObject(part)?.["text"]
      const spoken = kinds === undefined || kinds[index] === "user.text"
      return spoken && typeof text === "string" ? [text] : []
    })
    .join("\n")
}

type Shown = Pick<ShownInput, "clientId" | "kind" | "text" | "uuid">

function shownInputs(row: Readonly<Record<string, unknown>>): readonly Shown[] {
  const payload = jsonObject(row["payload"])
  if (row["type"] === "event_msg" && payload?.["type"] === "item_completed") {
    const item = jsonObject(payload["item"])
    const clientId = item?.["client_id"]
    if (item?.["type"] !== "UserMessage" || typeof clientId !== "string") return []
    return [{ kind: "user", clientId, text: words(item["content"]), uuid: String(item["id"]) }]
  }
  if (row["type"] !== "response_item" || payload?.["type"] !== "message") return []
  const uuid = String(payload["id"])
  const content = payload["content"]
  const named = jsonObject(payload["internal_chat_message_metadata_passthrough"])?.[
    "content_item_kinds"
  ]
  const kinds: readonly unknown[] | undefined = Array.isArray(named) ? named : undefined
  if (payload["role"] === "user") {
    return kinds === undefined || kinds.includes("user.text")
      ? [{ kind: "user", text: words(content, kinds), uuid }]
      : []
  }
  if (payload["role"] !== "developer" || !Array.isArray(content)) return []
  return content.flatMap((part, index): Shown[] => {
    const text = jsonObject(part)?.["text"]
    return kinds?.[index] === "hooks.additional_context" && typeof text === "string"
      ? [{ kind: "hook", text, uuid }]
      : []
  })
}

/** Reads what a thread's rollouts show, and what those behind them showed before the thread left them. */
export function createCodexRecordRows(options: {
  readonly binding: Binding
  readonly codexHome: string
  readonly transcriptPath?: () => string | null
}) {
  const binding = { ...options.binding }
  const held = new Map<string, HeldRollout>()
  let closed = false
  let lane: Promise<unknown> = Promise.resolve()

  async function contentOf(rollout: HeldRollout): Promise<ReadRollout> {
    const { file } = rollout
    const stamp = await file.stat()
    const known = rollout.content
    if (known?.stamp.size === stamp.size && known.stamp.mtimeMs === stamp.mtimeMs) return known
    // The end of a file cannot tell whether a broken row before it was put right.
    const grown =
      known !== undefined &&
      known.firstUnread === undefined &&
      stamp.size >= known.complete &&
      (await readExactly(file, known.complete - known.anchor.length, known.anchor.length)).equals(
        known.anchor,
      )
        ? known
        : undefined
    const from = grown?.complete ?? 0
    const bytes = await readExactly(file, from, stamp.size - from)
    // The lists below grow in place, so a read that fails must not leave them behind as whole.
    rollout.content = undefined
    const ends = grown?.ends ?? []
    const ordinals = grown?.ordinals ?? []
    const inputs = grown?.inputs ?? []
    let head = grown?.head
    let firstUnread: number | undefined
    let start = 0
    for (let end = bytes.indexOf(10); end !== -1; end = bytes.indexOf(10, start)) {
      const line = bytes.subarray(start, end + 1)
      let row: ReturnType<typeof jsonObject>
      try {
        row = jsonObject(JSON.parse(line.toString("utf8")))
      } catch {}
      if (row === undefined) firstUnread ??= from + start
      else {
        if (from + start === 0) head = rolloutHead(row)
        const at = Date.parse(String(row["timestamp"]))
        for (const shown of shownInputs(row)) {
          // Codex writes an input's client id in a second row, right after the input itself.
          const mate =
            shown.clientId === undefined
              ? undefined
              : inputs.findLast(
                  (input) =>
                    input.kind === "user" &&
                    input.clientId === undefined &&
                    input.text === shown.text,
                )
          if (mate !== undefined && shown.clientId !== undefined) mate.clientId = shown.clientId
          else {
            inputs.push({
              ...shown,
              at: Number.isFinite(at) ? at : 0,
              start: from + start,
              end: from + end + 1,
              digest: createHash("sha256").update(line).digest("hex"),
            })
          }
        }
      }
      const ordinal = row?.["ordinal"]
      ordinals.push(typeof ordinal === "number" ? ordinal : undefined)
      ends.push(from + end + 1)
      start = end + 1
    }
    const complete = from + start
    const anchorLength = Math.min(ANCHOR_BYTES, complete)
    const anchor = await readExactly(file, complete - anchorLength, anchorLength)
    const content = { stamp, complete, anchor, head, ends, ordinals, firstUnread, inputs }
    rollout.content = content
    return content
  }

  /** The rollout at the path. The file itself says whether it is one that was read before. */
  async function place(path: string): Promise<HeldRollout> {
    const { file, stamp } = await openRollout(path)
    const incarnation = `${stamp.dev}:${stamp.ino}`
    const known = held.get(incarnation)
    if (known !== undefined) {
      await file.close()
      known.path = path
      known.placed = true
      return known
    }
    const rollout: HeldRollout = {
      file,
      incarnation,
      path,
      placed: true,
      own: false,
      ancestor: undefined,
      content: undefined,
    }
    try {
      await contentOf(rollout)
    } catch (error) {
      await file.close()
      throw error
    }
    held.set(incarnation, rollout)
    return rollout
  }

  function checkCutoff(path: string, rollout: ReadRollout, base: CodexHistoryBase): void {
    const last = rollout.ends.lastIndexOf(base.endByteOffset)
    if (last === -1 || rollout.ordinals[last] !== base.endOrdinalExclusive - 1) {
      throw new Error(`the Codex rollout ${path} has no row where its successor goes on from`)
    }
    if (rollout.firstUnread !== undefined && rollout.firstUnread < base.endByteOffset) {
      throw new Error(`the Codex rollout ${path} holds a row that cannot be read`)
    }
  }

  async function placeOwn(): Promise<void> {
    for (const rollout of held.values()) rollout.placed = false
    for (const path of await threadRollouts(options.codexHome, binding.sessionId)) {
      const rollout = await place(await realpath(path))
      rollout.own = true
    }
    const named = options.transcriptPath?.()
    if (named == null) return
    try {
      const rollout = await place(await realpath(named))
      rollout.own = true
    } catch (error) {
      // Codex names a new session's rollout before it writes the first row.
      if (!hasErrnoCode(error, "ENOENT")) throw error
    }
  }

  /** What the rollout goes on from. Once read, that stays the same file, whatever takes its name. */
  async function ancestorOf(rollout: HeldRollout, base: CodexHistoryBase): Promise<HeldRollout> {
    try {
      const path = await realpath(await ancestorRollout(options.codexHome, base.rolloutId))
      const found = await place(path)
      return rollout.ancestor ?? found
    } catch (error) {
      if (rollout.ancestor === undefined) throw error
      return rollout.ancestor
    }
  }

  async function rows(): Promise<readonly CodexRecordRow[]> {
    if (closed) throw new Error("the Codex session has let go of its rollouts")
    await placeOwn()
    const through = new Map<HeldRollout, number>()
    const include = async (
      rollout: HeldRollout,
      base: CodexHistoryBase | undefined,
      successors: readonly HeldRollout[],
    ): Promise<void> => {
      if (successors.includes(rollout)) {
        throw new Error(`the Codex rollout ${rollout.path} goes on from itself`)
      }
      const content = await contentOf(rollout)
      if (base !== undefined) checkCutoff(rollout.path, content, base)
      const end = base?.endByteOffset ?? content.complete
      through.set(rollout, Math.max(end, through.get(rollout) ?? 0))
      const next = content.head?.base
      if (next === undefined) return
      const ancestor = await ancestorOf(rollout, next)
      await include(ancestor, next, [...successors, rollout])
      rollout.ancestor = ancestor
    }
    for (const rollout of [...held.values()]) {
      if (rollout.own) await include(rollout, undefined, [])
    }
    const shown = new Map<string, { readonly from: HeldRollout; readonly line: CodexRecordRow[] }>()
    for (const [rollout, end] of through) {
      const { content, incarnation, path } = rollout
      if (content === undefined) throw new Error(`the Codex rollout ${path} was not read`)
      const journal = { journalId: binding.journalId, incarnation }
      for (const { start, end: endByteExclusive, digest, ...input } of content.inputs) {
        if (endByteExclusive > end) continue
        const reference: RowReference = {
          binding,
          journal,
          location: { kind: "bytes", fileId: path, startByte: start, endByteExclusive, digest },
        }
        const key = rolloutRowKey(reference)
        const row = { ...input, key, reference }
        const other = shown.get(key)
        // One line can hold the contexts of several hooks.
        if (other?.from === rollout) other.line.push(row)
        // A copy holds the same line, and only a file that is at its path can confirm it.
        else if (other === undefined || (rollout.placed && !other.from.placed)) {
          shown.set(key, { from: rollout, line: [row] })
        }
      }
    }
    return [...shown.values()].flatMap(({ line }) => line)
  }

  async function sync(row: RowReference): Promise<void> {
    const { journal, location } = row
    const key = rolloutRowKey(row)
    const shown = (await rows()).some(
      ({ key: other, reference }) =>
        other === key &&
        reference.journal.incarnation === journal.incarnation &&
        reference.journal.journalId === journal.journalId,
    )
    const rollout = held.get(journal.incarnation)
    if (location.kind !== "bytes" || rollout === undefined || !shown) {
      throw new Error("the row is not one that this thread's Codex rollouts show")
    }
    if (!rollout.placed) {
      throw new Error(`the Codex rollout ${rollout.path} is gone, so its rows cannot be confirmed`)
    }
    await rollout.file.sync()
    const length = location.endByteExclusive - location.startByte
    const bytes = await readExactly(rollout.file, location.startByte, length)
    const named = await stat(rollout.path)
    if (
      `${named.dev}:${named.ino}` !== rollout.incarnation ||
      createHash("sha256").update(bytes).digest("hex") !== location.digest
    ) {
      throw new Error("the Codex rollout changed while its row was confirmed")
    }
  }

  const inTurn = <T>(work: () => Promise<T>): Promise<HostRead<T>> => {
    const result = lane.then(work).then(
      (value): HostRead<T> => ({ kind: "found", value }),
      (error: unknown): HostRead<T> => ({ kind: "unavailable", reason: messageFor(error) }),
    )
    lane = result
    return result
  }

  return {
    rows: () => inTurn(rows),
    /** Makes the exact row durable, or answers why it cannot. */
    sync: (row: RowReference) => inTurn(() => sync(row)),
    /** The thread's own history is one journal, over every rollout that going back starts. */
    journal: async (): Promise<HostRead<JournalIdentity>> => ({
      kind: "found",
      value: { journalId: binding.journalId, incarnation: `codex-thread:${binding.sessionId}` },
    }),
    /** Closes the files kept open. Every later look is unavailable. */
    close: async (): Promise<void> => {
      await inTurn(async () => {
        closed = true
        await Promise.allSettled([...held.values()].map(({ file }) => file.close()))
        held.clear()
      })
    },
  }
}
