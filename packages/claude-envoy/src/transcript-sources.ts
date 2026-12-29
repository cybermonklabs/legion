import { existsSync, readFileSync } from "node:fs"
import { appendFile, mkdir, readFile } from "node:fs/promises"
import { dirname } from "node:path"
import { type TranscriptSources, transcriptSources } from "@legion/contracts"
import { messageFor } from "@legion/envoy-client/errors"
import { z } from "zod"
import { pruneStateDirectory, writtenLongAgo } from "./session-state"

export interface KeptSources {
  readonly complete: boolean
  readonly sessions: readonly string[]
}

const StartSchema = z.object({
  session: z.string(),
  complete: z.boolean(),
  sources: z.array(z.string()),
})

const TRANSCRIPT = ".jsonl"
const SUFFIX = ".envoy-sources.ndjson"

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

const GOES_ON = new Set<string | null | undefined>(["resume", "compact"])

export interface TranscriptStart {
  readonly transcript: string
  readonly session: string
  readonly source: string | null | undefined
  readonly bringsNothing: () => boolean
  readonly sources: () => Promise<KeptSources>
}

export async function keepTranscriptSources(start: TranscriptStart): Promise<void> {
  const { session, source, transcript } = start
  if (!transcript.endsWith(TRANSCRIPT)) return
  const kept = await readKeptSources(transcript)
  let failure: unknown
  const { complete, sessions } =
    kept?.complete && GOES_ON.has(source)
      ? { complete: start.bringsNothing(), sessions: [] }
      : await start.sources().catch((error: unknown) => {
          failure = error
          return { complete: false, sessions: [] }
        })
  const sources = sessions.filter((id) => id !== session && !kept?.sessions.includes(id))
  const told = kept?.sessions[0] === session && sources.length === 0
  if (!told || (kept.complete && !complete)) {
    const file = keptFile(transcript)
    await mkdir(dirname(file), { recursive: true, mode: 0o700 })
    await appendFile(file, `${JSON.stringify({ session, complete, sources })}\n`, { mode: 0o600 })
  }
  if (failure !== undefined) throw failure
}

export async function reportUnkeptSources(keep: () => Promise<void>): Promise<void> {
  try {
    await keep()
  } catch (error) {
    process.stderr.write(
      `envoy: could not record from which sessions this transcript comes — ${messageFor(error)}\n`,
    )
  }
}

export async function pruneKeptSources(directory: string): Promise<void> {
  await pruneStateDirectory(directory, async (file) => {
    if (!file.endsWith(SUFFIX)) return false
    return !existsSync(`${file.slice(0, -SUFFIX.length)}${TRANSCRIPT}`) && writtenLongAgo(file)
  })
}
