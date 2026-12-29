import { existsSync, readFileSync } from "node:fs"
import { readFile } from "node:fs/promises"
import { type TranscriptSources, transcriptSources } from "@legion/contracts"
import { z } from "zod"
import { pruneStateDirectory, writeAtomicStateFile, writtenLongAgo } from "./session-state"

const KeptSourcesSchema = z.object({ complete: z.boolean(), sessions: z.array(z.string()) })

/** The Envoy sessions whose words a transcript holds, the one that wrote it last first, and whether these are all. */
export type KeptSources = z.infer<typeof KeptSourcesSchema>

const TRANSCRIPT = ".jsonl"
const SUFFIX = ".envoy-sources.json"

function keptFile(transcript: string): string {
  return `${transcript.slice(0, -TRANSCRIPT.length)}${SUFFIX}`
}

function parseKept(text: string): KeptSources | undefined {
  try {
    return KeptSourcesSchema.parse(JSON.parse(text))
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
  readonly source: string | null | undefined
  readonly from: () => Promise<KeptSources>
}

const BEGINS: KeptSources = { complete: true, sessions: [] }

export async function keepTranscriptSources(start: TranscriptStart): Promise<void> {
  const { transcript, session, source } = start
  if (!transcript.endsWith(TRANSCRIPT)) return
  const kept = await readKeptSources(transcript)
  if (kept?.complete && kept.sessions[0] === session) return
  const begins = kept === undefined && (source === "startup" || source === "clear")
  const found = kept?.complete ? kept : begins ? BEGINS : await start.from()
  const stated = statedSources(
    { complete: found.complete, sessions: [...(kept?.sessions ?? []), ...found.sessions] },
    session,
  )
  const written: KeptSources = {
    complete: stated.kind !== "incomplete",
    sessions: [session, ...(stated.kind === "none" ? [] : stated.sessions)],
  }
  await writeAtomicStateFile(keptFile(transcript), `${JSON.stringify(written)}\n`)
}

export async function pruneKeptSources(directory: string): Promise<void> {
  await pruneStateDirectory(directory, async (file) => {
    if (!file.endsWith(SUFFIX)) return false
    return !existsSync(`${file.slice(0, -SUFFIX.length)}${TRANSCRIPT}`) && writtenLongAgo(file)
  })
}
