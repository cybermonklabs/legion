import { createHash, type Hash, randomUUID } from "node:crypto"
import { constants, type Stats } from "node:fs"
import { type FileHandle, open, realpath, rename, stat } from "node:fs/promises"
import { dirname, resolve } from "node:path"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"
import { readCardMarks } from "@legion/envoy-client/host/card-correlation"
import type { HandledIdentity } from "@legion/envoy-client/host/identity"
import { identityFromCard } from "@legion/envoy-client/host/legacy-takeover"
import {
  type Binding,
  type HostRead,
  type JournalIdentity,
  type RowReference,
  sameBinding,
} from "@legion/envoy-client/host/records"
import {
  MOD_PLUGIN_NAME,
  personRowWords,
  type QuotedMessage,
  quotedMessages,
} from "../hooks/mod-protocol"
import { type ClaudeConversation, claudeConversation } from "./claude-conversation"
import { writtenRow } from "./claude-rows"
import { type HostFileSteps, withHostFileLock } from "./host-file-records"
import { type ByteLocation, holdsRows } from "./row-bytes"

const object = (value: unknown): value is Record<string, unknown> =>
  typeof value === "object" && value !== null && !Array.isArray(value)
const FLAGS = constants.O_RDONLY | constants.O_NONBLOCK | constants.O_NOFOLLOW
const ANCHOR_BYTES = 4096

export interface ParsedClaudeRecordRow {
  readonly uuid: string
  readonly inputUuid: string
  readonly text: string
  readonly card?: { readonly identity: HandledIdentity }
  readonly marks?: readonly string[]
  readonly isCopy?: true
  readonly at?: number
  readonly noteAt?: number
  readonly isPost?: true
  readonly mayBePost?: true
  readonly quotes?: readonly QuotedMessage[]
  readonly isHeld?: true
}

export function parseClaudeRecordRow(
  value: unknown,
  sessionId: string,
): ParsedClaudeRecordRow | undefined {
  if (
    !object(value) ||
    value["sessionId"] !== sessionId ||
    value["isSidechain"] === true ||
    value["agentId"] !== undefined ||
    value["isCompactSummary"] === true ||
    typeof value["uuid"] !== "string" ||
    value["uuid"] === ""
  )
    return undefined
  const uuid = value["uuid"]
  const written = writtenRow(value)
  if (written === undefined) return undefined
  const isOwn = written.plugin === MOD_PLUGIN_NAME
  if (written.plugin !== undefined && !isOwn) return undefined
  const { attachment } = value
  const isQueued = object(attachment) && attachment["type"] === "queued_command"
  const noted = object(attachment) ? attachment["rowUuid"] : undefined
  const source = isQueued ? attachment["source_uuid"] : (noted ?? uuid)
  const inputUuid = typeof source === "string" ? source : ""
  const postWords = personRowWords(written.text)
  const text = postWords ?? written.text
  const prefix = `The ${MOD_PLUGIN_NAME} plugin sent a message:\n`
  const content = text.startsWith(prefix) ? text.slice(prefix.length) : text
  const { timestamp } = value
  const origins = [value, attachment].flatMap((holder) =>
    object(holder) && object(holder["origin"]) ? [holder["origin"]] : [],
  )
  const isAsUser = origins.some((origin) => origin["asUser"] === true)
  const isOfPerson =
    postWords !== undefined || isAsUser || origins.some((origin) => origin["kind"] === "human")
  const identity = isOfPerson
    ? undefined
    : identityFromCard({ sessionId, journalId: sessionId }, content)
  const marks = isOfPerson ? undefined : readCardMarks(content)
  const at = typeof timestamp === "string" ? Date.parse(timestamp) : Number.NaN
  const isOwnNote = isOwn && written.isNote && Number.isFinite(at)
  const isPost = postWords !== undefined || (isOwn && isAsUser)
  const quotes = isOwn && content !== text ? quotedMessages(content) : []
  const isNamed = identity !== undefined || marks !== undefined || quotes.length > 0
  const mayBePost = isPost || !(written.isNote || isNamed || written.isCommandOutput === true)
  return {
    uuid,
    inputUuid,
    text,
    ...(identity === undefined ? {} : { card: { identity } }),
    ...(marks === undefined ? {} : { marks }),
    ...(object(value["forkedFrom"]) ? { isCopy: true } : {}),
    ...(Number.isFinite(at) ? { at } : {}),
    ...(isOwnNote ? { noteAt: at } : {}),
    ...(isPost ? { isPost } : {}),
    ...(mayBePost ? { mayBePost } : {}),
    ...(quotes.length === 0 ? {} : { quotes }),
    ...(written.isHeld ? { isHeld: true } : {}),
  }
}

function isAnswer(value: unknown, sessionId: string): boolean {
  return (
    object(value) &&
    value["type"] === "assistant" &&
    value["sessionId"] === sessionId &&
    value["isSidechain"] !== true &&
    value["agentId"] === undefined
  )
}

function wordlessInputTime(value: unknown, sessionId: string): number | undefined {
  if (!object(value) || value["sessionId"] !== sessionId) return undefined
  const { attachment, timestamp } = value
  if (!object(attachment) || attachment["type"] !== "queued_command") return undefined
  const at = typeof timestamp === "string" ? Date.parse(timestamp) : Number.NaN
  return Number.isFinite(at) ? at : Infinity
}

export interface ClaudeRecordRow extends ParsedClaudeRecordRow {
  readonly reference: RowReference
}

export function isRowOf(
  row: Pick<ParsedClaudeRecordRow, "uuid" | "inputUuid">,
  uuid: string,
): boolean {
  return row.uuid === uuid || row.inputUuid === uuid
}

interface ClaudeRecordSnapshot {
  readonly journal: JournalIdentity
  readonly fileId: string
  readonly rows: readonly ClaudeRecordRow[]
  readonly held: readonly ClaudeRecordRow[]
  readonly holds: (row: ClaudeRecordRow) => boolean
  readonly wasAnswered: (row: ClaudeRecordRow) => boolean
  readonly isUnread: (row: ClaudeRecordRow) => boolean
  readonly unread: readonly number[]
}
export function requestedRows({ holds, rows, wasAnswered }: ClaudeRecordSnapshot) {
  return rows.filter((row) => holds(row) || wasAnswered(row))
}

export interface ClaudeRecordRows {
  read(): Promise<HostRead<ClaudeRecordSnapshot>>
  confirm(rows: readonly RowReference[]): Promise<HostRead<ClaudeRecordSnapshot>>
  journal(): Promise<HostRead<JournalIdentity>>
}
interface Anchor {
  readonly start: number
  readonly bytes: Buffer
}
interface Checkpoint {
  readonly incarnation: string
  readonly fileId?: string
  readonly device?: number
  readonly inode?: number
  readonly size: number
  readonly digest: string
}
interface Cached {
  readonly stamp: Stats
  readonly fileId: string
  readonly journal: JournalIdentity
  readonly rows: ClaudeRecordRow[]
  readonly held: ReadonlyMap<string, ClaudeRecordRow>
  readonly conversation: ClaudeConversation
  readonly complete: number
  readonly unread: readonly number[]
  readonly tail: Buffer
  readonly hash: Hash
  readonly anchors: readonly Anchor[]
}

async function bytesAt(file: FileHandle, start: number, length: number): Promise<Buffer> {
  const bytes = Buffer.allocUnsafe(length)
  let used = 0
  while (used < length) {
    const read = await file.read(bytes, used, length - used, start + used)
    if (read.bytesRead === 0) throw new Error("Claude transcript ended during an exact byte read")
    used += read.bytesRead
  }
  return bytes
}

async function anchorsAt(file: FileHandle, size: number): Promise<readonly Anchor[]> {
  const length = Math.min(size, ANCHOR_BYTES)
  const starts = [
    ...new Set([0, Math.floor(Math.max(0, size - length) / 2), Math.max(0, size - length)]),
  ]
  return Promise.all(
    starts.map(async (start) => ({ start, bytes: await bytesAt(file, start, length) })),
  )
}

async function matchesAnchors(
  file: FileHandle,
  anchors: readonly Anchor[],
  size: number,
): Promise<boolean> {
  for (const anchor of anchors) {
    if (
      anchor.start + anchor.bytes.length > size ||
      !(await bytesAt(file, anchor.start, anchor.bytes.length)).equals(anchor.bytes)
    )
      return false
  }
  return true
}

const READS_WHILE_CHANGING = 3

class ChangedDuringReadError extends Error {}

export function createClaudeRecordRows(options: {
  readonly binding: Binding
  readonly path: () => Promise<string | undefined>
  readonly metadataFile?: string
  readonly journal?: () => Promise<HostRead<JournalIdentity>>
  readonly steps?: HostFileSteps | undefined
}): ClaudeRecordRows {
  const binding = { ...options.binding }
  let cache: Cached | undefined
  let lane: Promise<unknown> = Promise.resolve()
  let lastJournal: JournalIdentity | undefined
  const unavailable = (error: unknown) => ({
    kind: "unavailable" as const,
    reason: messageFor(error),
  })

  async function refresh(
    sync: readonly RowReference[] = [],
  ): Promise<HostRead<ClaudeRecordSnapshot>> {
    const lookedUp = await options.path()
    const metadataPath =
      options.metadataFile ??
      (lookedUp === undefined ? undefined : `${resolve(lookedUp)}.envoy-record-journal`)
    if (options.journal === undefined && metadataPath === undefined) return { kind: "absent" }
    const update = async (): Promise<HostRead<ClaudeRecordSnapshot>> => {
      let checkpoint: Checkpoint | undefined
      let metadataComplete = 0
      if (options.journal === undefined && metadataPath !== undefined) {
        try {
          const metadata = await open(metadataPath, FLAGS)
          try {
            const bytes = await metadata.readFile()
            const complete = bytes.lastIndexOf(10)
            if (complete < 0 && lastJournal !== undefined)
              throw new Error("Claude journal metadata has no complete checkpoint")
            if (complete >= 0) {
              metadataComplete = complete + 1
              const start = bytes.lastIndexOf(10, complete - 1) + 1
              const value: unknown = JSON.parse(bytes.subarray(start, complete).toString("utf8"))
              if (
                !object(value) ||
                typeof value["incarnation"] !== "string" ||
                typeof value["size"] !== "number" ||
                !Number.isSafeInteger(value["size"]) ||
                value["size"] < 0 ||
                typeof value["digest"] !== "string" ||
                !/^[0-9a-f]{64}$/.test(value["digest"]) ||
                (value["fileId"] !== undefined &&
                  (typeof value["fileId"] !== "string" ||
                    typeof value["device"] !== "number" ||
                    typeof value["inode"] !== "number"))
              ) {
                throw new Error("Claude journal metadata is corrupt")
              }
              checkpoint = value as unknown as Checkpoint
            }
          } finally {
            await metadata.close()
          }
        } catch (error) {
          if (!hasErrnoCode(error, "ENOENT")) throw error
        }
      }
      const persist = async (value: Checkpoint): Promise<void> => {
        if (metadataPath === undefined) throw new Error("Claude journal metadata path is missing")
        const first = checkpoint === undefined ? `${metadataPath}.first` : undefined
        const metadata = await open(
          first ?? metadataPath,
          constants.O_RDWR | constants.O_APPEND | constants.O_CREAT | constants.O_NOFOLLOW,
          0o600,
        )
        try {
          await metadata.truncate(metadataComplete)
          await metadata.writeFile(JSON.stringify(value) + "\n")
          await metadata.sync()
        } finally {
          await metadata.close()
        }
        if (first !== undefined) await rename(first, metadataPath)
        const directory = await open(dirname(metadataPath), FLAGS)
        try {
          await directory.sync()
        } finally {
          await directory.close()
        }
      }
      // Another start can note a transcript in the checkpoint after the look above and before this
      // lock. A transcript that the checkpoint or the cache knows is looked for once more here.
      const addressed =
        lookedUp ??
        (cache !== undefined || checkpoint?.fileId !== undefined ? await options.path() : undefined)
      let fileId: string | undefined
      try {
        if (addressed !== undefined) fileId = await realpath(addressed)
      } catch (error) {
        if (
          !hasErrnoCode(error, "ENOENT") ||
          cache !== undefined ||
          checkpoint?.fileId !== undefined ||
          options.journal !== undefined
        )
          throw error
      }
      if (fileId === undefined) {
        if (cache !== undefined || checkpoint?.fileId !== undefined)
          return unavailable(new Error("Initialized Claude transcript is missing"))
        if (options.journal !== undefined) {
          const journal = await options.journal()
          if (journal.kind !== "found") return journal
          lastJournal = journal.value
        } else {
          const empty = checkpoint ?? {
            incarnation: randomUUID(),
            size: 0,
            digest: createHash("sha256").digest("hex"),
          }
          if (checkpoint === undefined) await persist(empty)
          lastJournal = { journalId: binding.journalId, incarnation: empty.incarnation }
        }
        return { kind: "absent" }
      }
      const file = await open(fileId, FLAGS)
      try {
        const stamp = await file.stat()
        if (!stamp.isFile()) throw new Error("Claude transcript is not a regular file")
        const prior = cache
        const previous =
          options.journal !== undefined || checkpoint?.incarnation === prior?.journal.incarnation
            ? prior
            : undefined
        const sameFile =
          previous !== undefined &&
          previous.fileId === fileId &&
          previous.stamp.dev === stamp.dev &&
          previous.stamp.ino === stamp.ino
        const unchanged =
          sameFile &&
          previous.stamp.size === stamp.size &&
          previous.stamp.mtimeMs === stamp.mtimeMs &&
          previous.stamp.ctimeMs === stamp.ctimeMs
        const append =
          sameFile &&
          stamp.size > previous.stamp.size &&
          (await matchesAnchors(file, previous.anchors, stamp.size))
        const appendStart = append && previous !== undefined ? previous.stamp.size : 0
        const suffix = unchanged
          ? Buffer.alloc(0)
          : await bytesAt(file, appendStart, stamp.size - appendStart)
        const hash =
          unchanged && previous !== undefined
            ? previous.hash.copy()
            : append && previous !== undefined
              ? previous.hash.copy().update(suffix)
              : createHash("sha256").update(suffix)
        let journal: JournalIdentity
        if (options.journal !== undefined) {
          const current = await options.journal()
          if (current.kind !== "found") return current
          journal = current.value
        } else {
          const retained =
            checkpoint !== undefined &&
            (checkpoint.fileId === undefined ||
              (checkpoint.fileId === fileId &&
                checkpoint.device === stamp.dev &&
                checkpoint.inode === stamp.ino &&
                checkpoint.size <= stamp.size &&
                (((unchanged || append) &&
                  checkpoint.incarnation === previous?.journal.incarnation) ||
                  (!unchanged &&
                    !append &&
                    createHash("sha256")
                      .update(suffix.subarray(0, checkpoint.size))
                      .digest("hex") === checkpoint.digest))))
          journal = {
            journalId: binding.journalId,
            incarnation:
              retained && checkpoint !== undefined ? checkpoint.incarnation : randomUUID(),
          }
        }
        const incremental =
          previous !== undefined &&
          (unchanged || append) &&
          previous.journal.incarnation === journal.incarnation
        const rows = incremental ? previous.rows : []
        const updates: ClaudeRecordRow[] = []
        const held = new Map(incremental ? previous.held : [])
        const conversation = incremental
          ? previous.conversation
          : claudeConversation(binding.sessionId)
        let complete = incremental ? previous.complete : 0
        const unread = incremental ? [...previous.unread] : []
        let tail: Buffer
        if (unchanged && incremental) tail = previous.tail
        else {
          const bytes =
            append && incremental
              ? Buffer.concat([previous.tail, suffix])
              : append || unchanged
                ? await bytesAt(file, 0, stamp.size)
                : suffix
          const origin = append && incremental ? previous.complete : 0
          let from = 0
          for (let end = bytes.indexOf(10); end !== -1; end = bytes.indexOf(10, from)) {
            const body = bytes.subarray(from, end + 1)
            let parsed: unknown
            try {
              parsed = JSON.parse(body.toString("utf8"))
            } catch {
              parsed = undefined
              unread.push(Infinity)
            }
            if (object(parsed)) conversation.add(parsed)
            const written = parseClaudeRecordRow(parsed, binding.sessionId)
            const wordlessAt = wordlessInputTime(parsed, binding.sessionId)
            if (written === undefined && wordlessAt !== undefined) unread.push(wordlessAt)
            if (written !== undefined) {
              const row: ClaudeRecordRow = {
                ...written,
                reference: {
                  binding,
                  journal,
                  location: {
                    kind: "bytes",
                    fileId,
                    startByte: origin + from,
                    endByteExclusive: origin + end + 1,
                    digest: createHash("sha256").update(body).digest("hex"),
                  },
                },
              }
              if (row.isHeld === true) held.set(row.inputUuid, row)
              else {
                held.delete(row.inputUuid)
                updates.push(row)
              }
            } else if (held.size > 0 && isAnswer(parsed, binding.sessionId)) held.clear()
            from = end + 1
            complete = origin + from
          }
          tail = Buffer.from(bytes.subarray(from))
        }
        if (sync.length !== 0) {
          const locations: ByteLocation[] = []
          const read = (start: number, length: number) => bytesAt(file, start, length)
          for (const row of sync) {
            const location = row.location
            if (
              !sameBinding(binding, row.binding) ||
              row.journal.journalId !== journal.journalId ||
              row.journal.incarnation !== journal.incarnation ||
              location.kind !== "bytes" ||
              location.startByte < 0 ||
              location.endByteExclusive <= location.startByte ||
              location.fileId !== fileId ||
              location.endByteExclusive > stamp.size
            )
              return { kind: "absent" }
            locations.push(location)
          }
          if (!(await holdsRows(read, locations))) return { kind: "absent" }
          await file.sync()
          if (!(await holdsRows(read, locations))) return { kind: "absent" }
        }
        const after = await stat(fileId)
        if (
          after.dev !== stamp.dev ||
          after.ino !== stamp.ino ||
          after.size < stamp.size ||
          (after.size === stamp.size &&
            (after.mtimeMs !== stamp.mtimeMs || after.ctimeMs !== stamp.ctimeMs))
        )
          throw new ChangedDuringReadError("Claude transcript changed during read")
        const anchors =
          unchanged && previous !== undefined ? previous.anchors : await anchorsAt(file, stamp.size)
        if (options.journal === undefined && (!unchanged || checkpoint === undefined))
          await persist({
            incarnation: journal.incarnation,
            fileId,
            device: stamp.dev,
            inode: stamp.ino,
            size: stamp.size,
            digest: hash.copy().digest("hex"),
          })
        for (const row of updates) rows.push(row)
        cache = {
          stamp,
          fileId,
          journal,
          rows,
          held,
          conversation,
          complete,
          unread,
          tail,
          hash,
          anchors,
        }
        lastJournal = journal
        return {
          kind: "found",
          value: {
            journal,
            fileId,
            rows,
            unread: tail.length === 0 ? unread : [...unread, Infinity],
            held: [...held.values()],
            holds: ({ uuid }) => conversation.holds(uuid),
            wasAnswered: ({ uuid }) => conversation.wasAnswered(uuid),
            isUnread: ({ uuid }) => conversation.isUnread(uuid),
          },
        }
      } finally {
        await file.close()
      }
    }
    const settled = async (): Promise<HostRead<ClaudeRecordSnapshot>> => {
      for (let left = READS_WHILE_CHANGING; ; left -= 1) {
        try {
          return await update()
        } catch (error) {
          if (left === 1 || !(error instanceof ChangedDuringReadError)) throw error
        }
      }
    }
    return options.journal === undefined && metadataPath !== undefined
      ? withHostFileLock(metadataPath, settled, options.steps, lastJournal === undefined)
      : settled()
  }

  const serialized = (sync?: readonly RowReference[]): Promise<HostRead<ClaudeRecordSnapshot>> => {
    const result = lane.then(() => refresh(sync)).catch(unavailable)
    lane = result
    return result
  }
  return {
    read: () => serialized(),
    confirm: (rows) => serialized(rows),
    async journal() {
      const snapshot = await serialized()
      if (snapshot.kind === "unavailable") return snapshot
      return lastJournal === undefined ? { kind: "absent" } : { kind: "found", value: lastJournal }
    },
  }
}
