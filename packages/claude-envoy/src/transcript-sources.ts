import { existsSync, readFileSync } from "node:fs"
import { appendFile, mkdir, readFile } from "node:fs/promises"
import { dirname } from "node:path"
import { type TranscriptSources, transcriptSources } from "@legion/contracts"
import { z } from "zod"
import { pruneStateDirectory, writtenLongAgo } from "./session-state"

/** The Envoy sessions whose words a transcript holds, the one that wrote it last first, and whether these are proven to be all. */
export interface KeptSources {
  readonly complete: boolean
  readonly sessions: readonly string[]
}

/** One start of a transcript: the Envoy session that it was served as, and what the host proved of it. */
const StartSchema = z.object({
  session: z.string(),
  complete: z.boolean(),
  sources: z.array(z.string()),
})

const TRANSCRIPT = ".jsonl"
const SUFFIX = ".envoy-sources.json"

export function keptFile(transcript: string): string {
  return `${transcript.slice(0, -TRANSCRIPT.length)}${SUFFIX}`
}

function parseKept(text: string): KeptSources | undefined {
  const lines = text.split("\n")
  const cutOff = lines.pop() !== ""
  try {
    const starts = lines.map((line) => StartSchema.parse(JSON.parse(line))).reverse()
    if (starts.length === 0) return undefined
    return {
      complete: !cutOff && starts.every(({ complete }) => complete),
      sessions: [
        ...new Set([
          ...starts.map(({ session }) => session),
          ...starts.flatMap(({ sources }) => sources),
        ]),
      ],
    }
  } catch {
    return undefined
  }
}

export async function readKeptSources(transcript: string): Promise<KeptSources | undefined> {
  const text = await readFile(keptFile(transcript), "utf8").catch(() => undefined)
  return text === undefined ? undefined : parseKept(text)
}

export function readKeptSourcesSync(transcript: string): KeptSources | undefined {
  try {
    return parseKept(readFileSync(keptFile(transcript), "utf8"))
  } catch {
    return undefined
  }
}

export function statedSources(kept: KeptSources | undefined, session: string): TranscriptSources {
  return transcriptSources(
    (kept?.sessions ?? []).filter((id) => id !== session),
    kept?.complete ?? false,
  )
}

export interface TranscriptStart {
  readonly transcript: string
  readonly session: string
  /** What the host shows at this start of a transcript that has no whole list yet. */
  readonly sources: () => Promise<KeptSources>
}

/**
 * Adds a line for this start, and never writes the list again: two hooks can run on one transcript
 * at one moment, and each would drop the session of the other. A start that proves less than the
 * whole keeps the list from being whole for good.
 */
export async function keepTranscriptSources(start: TranscriptStart): Promise<void> {
  const { transcript, session } = start
  if (!transcript.endsWith(TRANSCRIPT)) return
  const kept = await readKeptSources(transcript)
  const served = kept?.sessions[0] === session
  if (kept?.complete && served) return
  const { complete, sessions } = kept?.complete
    ? { complete: true, sessions: [] }
    : await start.sources()
  const sources = sessions.filter((id) => id !== session && !kept?.sessions.includes(id))
  if (kept !== undefined && served && sources.length === 0) return
  const file = keptFile(transcript)
  await mkdir(dirname(file), { recursive: true, mode: 0o700 })
  await appendFile(file, `${JSON.stringify({ session, complete, sources })}\n`, { mode: 0o600 })
}

export async function pruneKeptSources(directory: string): Promise<void> {
  await pruneStateDirectory(directory, async (file) => {
    if (!file.endsWith(SUFFIX)) return false
    return !existsSync(`${file.slice(0, -SUFFIX.length)}${TRANSCRIPT}`) && writtenLongAgo(file)
  })
}
