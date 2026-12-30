import { closeSync, existsSync, fstatSync, openSync, readdirSync, readSync } from "node:fs"
import { open } from "node:fs/promises"
import { isAbsolute, join } from "node:path"
import type { TranscriptSources } from "@legion/contracts"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { z } from "zod"
import { addsOnlyItsOwnWords, forkedConversation, opensNoConversation } from "./claude-launch"
import { isNativeClaudeSessionId } from "./claude-session"
import type { ProcessArguments } from "./codex/codex-session-record"
import type { ServedBefore } from "./session-identity"
import {
  type KeptSources,
  keptFile,
  readKeptSources,
  readKeptSourcesSync,
  statedSources,
} from "./transcript-sources"

const RowSchema = z.object({
  uuid: z.string().optional().catch(undefined),
  sessionId: z.string().optional().catch(undefined),
  requestSessionId: z.string().optional().catch(undefined),
  forkedFrom: z.object({ sessionId: z.string() }).optional().catch(undefined),
})

type Row = z.infer<typeof RowSchema>

function readRow(line: string): Row {
  try {
    return RowSchema.catch({}).parse(JSON.parse(line))
  } catch {
    return {}
  }
}

async function readToEnd(
  transcript: string,
  readUntil: number,
  take: (line: string) => boolean,
): Promise<boolean> {
  const file = await open(transcript).catch((error: unknown) => {
    if (hasErrnoCode(error, "ENOENT")) return undefined
    throw error
  })
  if (file === undefined) return true
  try {
    for await (const line of file.readLines()) {
      if (performance.now() >= readUntil) return false
      if (!take(line)) return true
    }
  } finally {
    await file.close()
  }
  return true
}

const NAMES_A_SESSION = /"(?:requestSessionId|forkedFrom)"/

async function namedSessions(transcript: string, readUntil: number): Promise<string[]> {
  const named = new Set<string>()
  await readToEnd(transcript, readUntil, (line) => {
    if (!NAMES_A_SESSION.test(line)) return true
    const row = readRow(line)
    for (const id of [row.requestSessionId, row.forkedFrom?.sessionId]) {
      if (id === undefined) continue
      named.delete(id)
      named.add(id)
    }
    return true
  })
  return [...named].reverse()
}

interface Copy {
  readonly rows: boolean
  readonly from: string | undefined
}

async function readCopy(transcript: string, readUntil: number): Promise<Copy> {
  let copy: Copy = { from: undefined, rows: false }
  const read = await readToEnd(transcript, readUntil, (line) => {
    const { forkedFrom, uuid } = readRow(line)
    if (uuid === undefined) return true
    const from = forkedFrom?.sessionId
    const same = from !== undefined && (!copy.rows || copy.from === from)
    copy = { from: same ? from : undefined, rows: true }
    return same
  })
  return read ? copy : { from: undefined, rows: true }
}

const SESSION_ID = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i

async function launchedFrom(
  args: ProcessArguments | undefined,
  readUntil: number,
): Promise<string | undefined> {
  const resumed = forkedConversation(args)
  if (resumed === undefined || SESSION_ID.test(resumed)) return resumed
  if (!isAbsolute(resumed) || !resumed.endsWith(".jsonl")) return undefined
  let last: string | undefined
  const read = await readToEnd(resumed, readUntil, (line) => {
    if (line.includes('"uuid":')) last = line
    return true
  })
  return last === undefined || !read ? undefined : readRow(last).sessionId
}

function placeOf(configDir: string, sessionId: string): string | undefined {
  if (!isNativeClaudeSessionId(sessionId)) return undefined
  const projects = join(configDir, "projects")
  let transcripts: string[]
  try {
    transcripts = readdirSync(projects).map((project) =>
      join(projects, project, `${sessionId}.jsonl`),
    )
  } catch {
    return undefined
  }
  const written = transcripts.filter((transcript) => existsSync(transcript))
  const places =
    written.length > 0
      ? written
      : transcripts.filter((transcript) => existsSync(keptFile(transcript)))
  return places.length === 1 ? places[0] : undefined
}

const CLOUD_ROW = Buffer.from('"remoteSourced":true')
const SEARCH_CHUNK_BYTES = 1024 * 1024

interface CloudSearch {
  inode: number | undefined
  read: number
  found: boolean
}

const newSearch = (found = false): CloudSearch => ({ found, inode: undefined, read: 0 })

function holdsNoCloudRow(transcript: string, search: CloudSearch, readUntil: number): boolean {
  if (search.found) return false
  try {
    const file = openSync(transcript, "r")
    try {
      const { ino, size } = fstatSync(file)
      if (ino !== search.inode || size < search.read) search.read = 0
      search.inode = ino
      while (!search.found && search.read < size) {
        if (performance.now() >= readUntil) return false
        const from = Math.max(0, search.read - CLOUD_ROW.length + 1)
        const chunk = Buffer.allocUnsafe(Math.min(SEARCH_CHUNK_BYTES, size - from))
        const end = from + readSync(file, chunk, 0, chunk.length, from)
        if (end <= search.read) return false
        search.found = chunk.subarray(0, end - from).includes(CLOUD_ROW)
        search.read = end
      }
      return !search.found
    } finally {
      closeSync(file)
    }
  } catch (error) {
    return hasErrnoCode(error, "ENOENT")
  }
}

export interface ClaudeTranscriptStart {
  readonly configDir: string
  readonly kept: KeptSources | undefined
  readonly claudeSession: string
  readonly transcript: string
  readonly source: string | undefined
  readonly launch: () => ProcessArguments | undefined
  readonly inPane: boolean
  readonly previous: ServedBefore
  readonly readUntil: number
}

interface Left {
  readonly id: string | undefined
  readonly proven: boolean
}

async function sessionLeft(
  start: ClaudeTranscriptStart,
  copy: Copy,
  firstOfProcess: boolean,
): Promise<Left> {
  const served = start.previous.kind === "session" ? start.previous.id : undefined
  if (start.source === "clear") return { id: served, proven: !copy.rows }
  if (start.source !== "fork") return { id: undefined, proven: false }
  if (copy.rows) return { id: copy.from, proven: true }
  return firstOfProcess
    ? { id: await launchedFrom(start.launch(), start.readUntil), proven: true }
    : { id: served, proven: false }
}

export async function claudeSources(start: ClaudeTranscriptStart): Promise<KeptSources> {
  const { inPane, kept, previous, readUntil, source, transcript } = start
  if (kept?.complete && (source === "resume" || source === "compact")) {
    return { complete: addsOnlyItsOwnWords(start.launch(), inPane), sessions: [] }
  }
  const copy = await readCopy(transcript, readUntil)
  const firstOfProcess =
    previous.kind === "nothing" ||
    (previous.kind === "session" && previous.id === start.claudeSession)
  const began = source === "startup" && firstOfProcess && !copy.rows
  if (began && opensNoConversation(start.launch(), inPane)) {
    return { complete: true, sessions: [] }
  }
  const left = await sessionLeft(start, copy, firstOfProcess)
  if (left.id === undefined) {
    return { complete: false, sessions: await namedSessions(transcript, readUntil) }
  }
  const from = placeOf(start.configDir, left.id)
  if (from === undefined) return { complete: false, sessions: [left.id] }
  const ofLeft = await readKeptSources(from)
  if (ofLeft === undefined) {
    return { complete: false, sessions: [left.id, ...(await namedSessions(from, readUntil))] }
  }
  const complete = left.proven && ofLeft.complete && holdsNoCloudRow(from, newSearch(), readUntil)
  return { complete, sessions: ofLeft.sessions }
}

const SERVER_SEARCH_MS = 50

export function claudeTranscriptSources(
  configDir: string,
): (transcriptId: string, session: string) => TranscriptSources {
  let served:
    | {
        readonly id: string
        readonly transcript: string | undefined
        readonly search: CloudSearch
      }
    | undefined
  let searchedInThisTurn = false
  const standsAt = (transcript: string | undefined): boolean =>
    transcript !== undefined && existsSync(transcript)
  return (transcriptId, session) => {
    if (served?.id !== transcriptId || (!searchedInThisTurn && !standsAt(served.transcript))) {
      const transcript = placeOf(configDir, transcriptId)
      const found = served?.id === transcriptId && served.search.found
      served = { id: transcriptId, search: newSearch(found), transcript }
      searchedInThisTurn = true
      setImmediate(() => {
        searchedInThisTurn = false
      })
    }
    const { search, transcript } = served
    const kept = transcript === undefined ? undefined : readKeptSourcesSync(transcript)
    if (transcript === undefined || !kept?.complete) return statedSources(kept, session)
    const readUntil = performance.now() + SERVER_SEARCH_MS
    return statedSources(
      { ...kept, complete: holdsNoCloudRow(transcript, search, readUntil) },
      session,
    )
  }
}
