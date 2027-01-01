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
import { type ByteLocation, holdsRows } from "../row-bytes"
import {
  ancestorRollout,
  type CodexHistoryBase,
  type CodexRolloutHead,
  isRolloutOf,
  jsonObject,
  openRollout,
  presentRollouts,
  readExactly,
  refuseCompressed,
  rolloutHead,
  threadRollouts,
} from "./codex-rollouts"
import type { CodexSourceReads } from "./codex-source-reads"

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

export interface CodexTurn {
  readonly state: "running" | "interrupted" | "ended"
  readonly at: number
}

function turnState(row: Readonly<Record<string, unknown>>): CodexTurn["state"] | undefined {
  if (row["type"] !== "event_msg") return undefined
  switch (jsonObject(row["payload"])?.["type"]) {
    case "task_started":
      return "running"
    case "task_complete":
      return "ended"
    case "turn_aborted":
      return "interrupted"
    default:
      return undefined
  }
}

function callId(row: Readonly<Record<string, unknown>>): string | undefined {
  if (row["type"] !== "response_item") return undefined
  const payload = jsonObject(row["payload"])
  const id = payload?.["call_id"]
  return typeof id === "string" && String(payload?.["type"]).endsWith("_call") ? id : undefined
}

interface ReadRollout {
  readonly stamp: Stats
  readonly complete: number
  readonly anchor: Buffer
  readonly head: CodexRolloutHead | undefined
  readonly ends: number[]
  readonly ordinals: (number | undefined)[]
  readonly firstUnread: number | undefined
  readonly inputs: ShownInput[]
  readonly turn: CodexTurn | undefined
  readonly calls: Set<string>
  readonly begunTurn: unknown
  readonly endedTurns: Set<unknown>
}

interface HeldRollout {
  readonly file: FileHandle
  readonly incarnation: string
  path: string
  placed: boolean
  owner: string | undefined
  ancestor: HeldRollout | undefined
  content: ReadRollout | undefined
}

function rolloutFile({ location }: RowReference): string {
  return location.kind === "bytes" ? basename(location.fileId) : location.entryId
}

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

export function createCodexRecordRows(options: {
  readonly binding: Binding
  readonly codexHome: string
  readonly thread: string
  readonly threads: () => readonly string[]
  readonly transcriptPath?: () => string | null
  readonly sourceReads: CodexSourceReads
}) {
  const { sourceReads } = options
  const binding = { ...options.binding }
  const held = new Map<string, HeldRollout>()
  let closed = false
  let isCut = false
  let lane: Promise<unknown> = Promise.resolve()

  async function contentOf(rollout: HeldRollout): Promise<ReadRollout> {
    const { file } = rollout
    const stamp = await file.stat()
    const known = rollout.content
    if (known?.stamp.size === stamp.size && known.stamp.mtimeMs === stamp.mtimeMs) return known
    const grown =
      known !== undefined &&
      known.firstUnread === undefined &&
      stamp.size > known.stamp.size &&
      (await readExactly(file, known.complete - known.anchor.length, known.anchor.length)).equals(
        known.anchor,
      )
        ? known
        : undefined
    const from = grown?.complete ?? 0
    const bytes = await readExactly(file, from, stamp.size - from)
    rollout.content = undefined
    const ends = grown?.ends ?? []
    const ordinals = grown?.ordinals ?? []
    const inputs = grown?.inputs ?? []
    const calls = grown?.calls ?? new Set<string>()
    const endedTurns = grown?.endedTurns ?? new Set<unknown>()
    let head = grown?.head
    let turn = grown?.turn
    let begunTurn = grown?.begunTurn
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
        const state = turnState(row)
        if (state !== undefined) {
          turn = { state, at: Number.isFinite(at) ? at : 0 }
          const turnId = jsonObject(row["payload"])?.["turn_id"]
          if (state !== "running") endedTurns.add(turnId)
          else if (begunTurn !== turnId) {
            endedTurns.add(begunTurn)
            begunTurn = turnId
          }
        }
        const call = callId(row)
        if (call !== undefined) calls.add(call)
        for (const shown of shownInputs(row)) {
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
    const content = {
      stamp,
      complete,
      anchor,
      head,
      ends,
      ordinals,
      firstUnread,
      inputs,
      turn,
      calls,
      begunTurn,
      endedTurns,
    }
    rollout.content = content
    return content
  }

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
      owner: undefined,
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
    const { firstUnread = 0 } = rollout
    if (firstUnread > 0 && firstUnread < base.endByteOffset) {
      throw new Error(`the Codex rollout ${path} holds a row that cannot be read`)
    }
  }

  async function placeOwn(): Promise<void> {
    for (const rollout of held.values()) rollout.placed = false
    for (const thread of options.threads()) {
      for (const path of await threadRollouts(options.codexHome, thread, true)) {
        const rollout = await place(await realpath(path))
        rollout.owner = thread
      }
    }
    const named = options.transcriptPath?.()
    if (named == null) return
    try {
      const rollout = await place(await realpath(named))
      rollout.owner = options.thread
    } catch (error) {
      if (!hasErrnoCode(error, "ENOENT")) throw error
    }
  }

  async function ancestorOf(
    rollout: HeldRollout,
    base: CodexHistoryBase,
    isRunning: boolean,
  ): Promise<HeldRollout | undefined> {
    const kept = isRunning ? rollout.ancestor : undefined
    try {
      const path = await ancestorRollout(options.codexHome, base.rolloutId)
      const found = path === undefined ? undefined : await place(await realpath(path))
      return kept ?? found
    } catch (error) {
      if (kept === undefined) throw error
      return kept
    }
  }

  async function rows(): Promise<readonly CodexRecordRow[]> {
    if (closed) throw new Error("the Codex session has let go of its rollouts")
    await placeOwn()
    isCut = false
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
      if (next === "unreadable" && rollout.owner === options.thread) {
        throw new Error("a Codex rollout names a history it cannot go on from")
      }
      if (next === undefined || next === "unreadable") {
        if (next === "unreadable" || content.firstUnread === 0) {
          isCut = true
          sourceReads.tellDamaged(rollout.path)
        }
        return
      }
      const [latest = rollout] = successors
      const isRunning = latest.owner === options.thread
      const isRead = await sourceReads.read(`the Codex rollout ${next.rolloutId}`, async () => {
        const ancestor = await ancestorOf(rollout, next, isRunning)
        if (ancestor === undefined) {
          if (!isRunning) return true
          throw new Error(`the Codex rollout ${next.rolloutId} behind this one is missing`)
        }
        await include(ancestor, next, [...successors, rollout])
        rollout.ancestor ??= ancestor
        return true
      })
      if (isRead === undefined) isCut = true
    }
    for (const rollout of [...held.values()]) {
      if (rollout.owner === undefined) continue
      if (rollout.placed || rollout.owner === options.thread) await include(rollout, undefined, [])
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
        if (other?.from === rollout) other.line.push(row)
        else if (other === undefined || (rollout.placed && !other.from.placed)) {
          shown.set(key, { from: rollout, line: [row] })
        }
      }
    }
    return [...shown.values()].flatMap(({ line }) => line)
  }

  async function rowsWith(recorded: readonly RowReference[]): Promise<readonly CodexRecordRow[]> {
    const shown = await rows()
    const keys = new Set(shown.map(({ key }) => key))
    const missing = recorded.filter((row) => !keys.has(rolloutRowKey(row)))
    if (missing.length === 0) return shown
    const present = await presentRollouts(options.codexHome, new Set(missing.map(rolloutFile)))
    const isOnlyThread = options.thread === binding.sessionId
    const lost = missing.find((row) => {
      const file = rolloutFile(row)
      if (isRolloutOf(file, options.thread)) return true
      if (!isCut && isOnlyThread) return true
      const isBehindTheCut = isCut && !options.threads().some((thread) => isRolloutOf(file, thread))
      return present.has(file) && !isBehindTheCut
    })
    if (lost === undefined) return shown
    const path = present.get(rolloutFile(lost))
    if (path !== undefined) refuseCompressed(path)
    throw new Error(`the thread's Codex rollouts have lost the recorded row ${rolloutRowKey(lost)}`)
  }

  async function sync(
    wanted: readonly RowReference[],
  ): Promise<ReadonlyMap<string, number> | undefined> {
    const shown = new Map((await rows()).map((row) => [row.key, row] as const))
    const lines: (ByteLocation & { readonly rollout: HeldRollout })[] = []
    for (const row of wanted) {
      const { journal, location } = row
      const from = shown.get(rolloutRowKey(row))
      const rollout = held.get(journal.incarnation)
      if (
        location.kind !== "bytes" ||
        rollout === undefined ||
        from?.reference.journal.incarnation !== journal.incarnation ||
        from.reference.journal.journalId !== journal.journalId
      ) {
        return undefined
      }
      if (!rollout.placed) {
        throw new Error(
          `the Codex rollout ${rollout.path} is gone, so its rows cannot be confirmed`,
        )
      }
      lines.push({ ...location, rollout })
    }
    for (const [rollout, group] of Map.groupBy(lines, (line) => line.rollout)) {
      await rollout.file.sync()
      const isHeld = await holdsRows(
        (start, length) => readExactly(rollout.file, start, length),
        group,
      )
      const named = await stat(rollout.path)
      if (`${named.dev}:${named.ino}` !== rollout.incarnation || !isHeld) return undefined
    }
    return new Map([...shown].map(([key, { at }]) => [key, at]))
  }

  const rolloutsOf = (thread: string): readonly HeldRollout[] =>
    [...held.values()]
      .filter(({ owner }) => owner === thread)
      .sort((left, right) => (basename(left.path) < basename(right.path) ? -1 : 1))

  async function latestTurn(thread: string): Promise<CodexTurn | undefined> {
    if (closed) throw new Error("the Codex session has let go of its rollouts")
    await placeOwn()
    const newest = rolloutsOf(thread).findLast(({ placed }) => placed)
    return newest === undefined ? undefined : (await contentOf(newest)).turn
  }

  async function endedTurnCalls(
    thread: string,
    turnId: string,
  ): Promise<ReadonlySet<string> | undefined> {
    if (closed) throw new Error("the Codex session has let go of its rollouts")
    await placeOwn()
    let begun: ReadRollout | undefined
    for (const rollout of rolloutsOf(thread)) {
      const content = await contentOf(rollout)
      const { begunTurn, calls, endedTurns } = content
      if (endedTurns.has(turnId)) return calls
      if (begunTurn === turnId) begun = content
      else if (begunTurn !== undefined && begun !== undefined) return begun.calls
    }
    return undefined
  }

  type Answer<T> = Exclude<HostRead<T>, { readonly kind: "absent" }>
  const inTurn = <T>(work: () => Promise<T>): Promise<Answer<T>> => {
    const result = lane.then(work).then(
      (value): Answer<T> => ({ kind: "found", value }),
      (error: unknown): Answer<T> => ({ kind: "unavailable", reason: messageFor(error) }),
    )
    lane = result
    return result
  }

  return {
    rows: (recorded: readonly RowReference[]) => inTurn(() => rowsWith(recorded)),
    sync: (wanted: readonly RowReference[]) => inTurn(() => sync(wanted)),
    latestTurn: (thread: string) => inTurn(() => latestTurn(thread)),
    endedTurnCalls: (thread: string, turnId: string) =>
      inTurn(() => endedTurnCalls(thread, turnId)),
    isWhole: () =>
      !isCut &&
      held.size > 0 &&
      held
        .values()
        .every(
          ({ content }) =>
            content !== undefined &&
            content.firstUnread === undefined &&
            content.complete === content.stamp.size,
        ),
    journal: async (): Promise<HostRead<JournalIdentity>> => ({
      kind: "found",
      value: { journalId: binding.journalId, incarnation: `codex-thread:${binding.sessionId}` },
    }),
    close: async (report?: (error: unknown) => void): Promise<void> => {
      const closing = await inTurn(async () => {
        closed = true
        const closes = await Promise.allSettled(
          [...held.values()].map(async ({ file }) => {
            try {
              await file.close()
            } catch (error) {
              if (report === undefined) throw error
              report(error)
            }
          }),
        )
        held.clear()
        return closes.flatMap((close) => (close.status === "rejected" ? [close.reason] : []))
      })
      if (closing.kind !== "found") throw new Error(closing.reason)
      const failures = closing.value
      if (failures.length > 1)
        throw new AggregateError(
          failures,
          `${failures.length} rollout files did not close: ${failures.map(messageFor).join("; ")}`,
        )
      if (failures.length === 1) throw failures[0]
    },
  }
}
