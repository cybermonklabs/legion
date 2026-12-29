import { existsSync, readdirSync } from "node:fs"
import { open } from "node:fs/promises"
import { isAbsolute, join } from "node:path"
import type { TranscriptSources } from "@legion/contracts"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { z } from "zod"
import { forkedConversation, opensNoConversation } from "./claude-launch"
import { isNativeClaudeSessionId } from "./claude-session"
import type { ProcessArguments } from "./codex/codex-session-record"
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

/** Hands each line of a transcript to `take`, until that returns false. A transcript that is not there has none. */
async function eachLine(transcript: string, take: (line: string) => boolean): Promise<void> {
  const file = await open(transcript).catch((error: unknown) => {
    if (hasErrnoCode(error, "ENOENT")) return undefined
    throw error
  })
  if (file === undefined) return
  try {
    for await (const line of file.readLines()) if (!take(line)) return
  } finally {
    await file.close()
  }
}

const NAMES_A_SESSION = /"(?:requestSessionId|forkedFrom)"/

/** The sessions that a transcript's rows name, the last one first. Claude Code 2.1.311 writes no `requestSessionId`. */
async function namedSessions(transcript: string): Promise<string[]> {
  const named = new Set<string>()
  await eachLine(transcript, (line) => {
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

/** `/branch` stamps each row of its copy with the session that it left. A row without that stamp came from elsewhere. */
async function readCopy(transcript: string): Promise<Copy> {
  let copy: Copy = { from: undefined, rows: false }
  await eachLine(transcript, (line) => {
    const { forkedFrom, uuid } = readRow(line)
    if (uuid === undefined) return true
    const from = forkedFrom?.sessionId
    const same = from !== undefined && (!copy.rows || copy.from === from)
    copy = { from: same ? from : undefined, rows: true }
    return same
  })
  return copy
}

const SESSION_ID = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i

/** The session that `--resume` names in a fork: by its id, or by a copy of its transcript, as `/fork` hands one to its background session. */
async function launchedFrom(args: ProcessArguments | undefined): Promise<string | undefined> {
  const resumed = forkedConversation(args)
  if (resumed === undefined || SESSION_ID.test(resumed)) return resumed
  if (!isAbsolute(resumed) || !resumed.endsWith(".jsonl")) return undefined
  let last: string | undefined
  await eachLine(resumed, (line) => {
    if (line.includes('"uuid":')) last = line
    return true
  })
  return last === undefined ? undefined : readRow(last).sessionId
}

/**
 * Where Claude Code keeps the transcript of a session, or will: the hook writes the list before
 * there is a row. Two places prove nothing, since only one of them is served.
 */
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

export interface ClaudeTranscriptStart {
  readonly configDir: string
  readonly transcript: string
  readonly source: string | undefined
  readonly launch: () => ProcessArguments | undefined
  /** Whether a Legion pane's bridge started this session. */
  readonly inPane: boolean
  /** The session that this process served before this one. */
  readonly previous: () => Promise<string | undefined>
}

/**
 * The session whose words this one starts with. `/branch` has already written the copy as the hook
 * runs; a fork at launch has written no row, and only the arguments name its parent. The copy that
 * it writes later keeps an older branch's stamps, so there they name an earlier session. `clear` is
 * no new beginning: a plan that a person accepts with a cleared context starts so too, with what the
 * session before it wrote.
 */
async function sessionLeft(start: ClaudeTranscriptStart, copy: Copy): Promise<string | undefined> {
  if (start.source === "clear") return start.previous()
  if (start.source !== "fork") return undefined
  return copy.rows ? copy.from : launchedFrom(start.launch())
}

/** What Claude Code shows of a transcript's sources as its SessionStart hook runs. */
export async function claudeSources(start: ClaudeTranscriptStart): Promise<KeptSources> {
  const copy = await readCopy(start.transcript)
  const began = start.source === "startup" && !copy.rows
  if (began && opensNoConversation(start.launch(), start.inPane)) {
    return { complete: true, sessions: [] }
  }
  const left = await sessionLeft(start, copy)
  if (left === undefined) {
    return { complete: false, sessions: await namedSessions(start.transcript) }
  }
  const from = placeOf(start.configDir, left)
  const kept = from === undefined ? undefined : await readKeptSources(from)
  if (kept !== undefined) return kept
  const before = from === undefined ? [] : await namedSessions(from)
  return { complete: false, sessions: [left, ...before] }
}

/** Finds the transcript once for each session, since every frame of the live view asks, and again only where it is gone. */
export function claudeTranscriptSources(
  configDir: string,
): (transcriptId: string, session: string) => TranscriptSources {
  let served: { readonly id: string; readonly transcript: string; written: boolean } | undefined
  return (transcriptId, session) => {
    const written = served !== undefined && existsSync(served.transcript)
    if (served?.id !== transcriptId || (served.written && !written)) {
      const transcript = placeOf(configDir, transcriptId)
      served =
        transcript === undefined
          ? undefined
          : { id: transcriptId, transcript, written: existsSync(transcript) }
    } else served.written = written
    return statedSources(served && readKeptSourcesSync(served.transcript), session)
  }
}
