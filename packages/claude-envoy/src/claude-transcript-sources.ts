import { readdirSync } from "node:fs"
import { open } from "node:fs/promises"
import { dirname, isAbsolute, join } from "node:path"
import type { TranscriptSources } from "@legion/contracts"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { z } from "zod"
import { findClaudeTranscript } from "./claude-session"
import type { ProcessArguments } from "./codex/codex-session-record"
import {
  type KeptSources,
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

interface TranscriptRows {
  readonly last: Row | undefined
  readonly named: readonly string[]
}

const NAMES_A_SESSION = /"(?:requestSessionId|forkedFrom)"/

async function readRows(transcript: string): Promise<TranscriptRows> {
  let lastLine: string | undefined
  const named = new Set<string>()
  const file = await open(transcript).catch((error: unknown) => {
    if (hasErrnoCode(error, "ENOENT")) return undefined
    throw error
  })
  if (file === undefined) return { last: undefined, named: [] }
  try {
    for await (const line of file.readLines()) {
      if (line.includes('"uuid":')) lastLine = line
      if (!NAMES_A_SESSION.test(line)) continue
      const row = readRow(line)
      for (const id of [row.requestSessionId, row.forkedFrom?.sessionId]) {
        if (id === undefined) continue
        named.delete(id)
        named.add(id)
      }
    }
  } finally {
    await file.close()
  }
  return {
    last: lastLine === undefined ? undefined : readRow(lastLine),
    named: [...named].reverse(),
  }
}

const SESSION_ID = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i

function resumeArgument(args: ProcessArguments): string | undefined {
  const words = "argv" in args ? args.argv : args.line.split(" ")
  if (!words.includes("--fork-session")) return undefined
  const named = words.flatMap((word, at) => {
    if (word === "--resume" || word === "-r") return [words[at + 1] ?? ""]
    return word.startsWith("--resume=") ? [word.slice("--resume=".length)] : []
  })
  return named.length === 1 ? named[0] : undefined
}

async function launchedFrom(args: ProcessArguments | undefined): Promise<string | undefined> {
  const resumed = args === undefined ? undefined : resumeArgument(args)
  if (resumed === undefined || SESSION_ID.test(resumed)) return resumed
  if (!isAbsolute(resumed) || !resumed.endsWith(".jsonl")) return undefined
  return (await readRows(resumed)).last?.sessionId
}

export interface ClaudeTranscriptStart {
  readonly transcript: string
  readonly source: string | undefined
  readonly launch: () => ProcessArguments | undefined
}

/**
 * What Claude Code shows of a transcript's sources as its SessionStart hook runs. `/branch` has
 * already written the copy, each row stamped with the session it left. A fork at launch has written
 * no row, and only the process's arguments name its parent; the copy it writes later keeps an older
 * branch's stamps, so there a stamp proves nothing about the nearest one.
 */
export async function claudeSources(start: ClaudeTranscriptStart): Promise<KeptSources> {
  const { last, named } = await readRows(start.transcript)
  const parent =
    start.source !== "fork"
      ? undefined
      : last === undefined
        ? await launchedFrom(start.launch())
        : last.forkedFrom?.sessionId
  if (parent === undefined) return { complete: false, sessions: [...named] }
  const configDir = dirname(dirname(dirname(start.transcript)))
  const from = await findClaudeTranscript(configDir, parent)
  const kept = from === undefined ? undefined : await readKeptSources(from)
  if (kept !== undefined) return kept
  const before = from === undefined ? [] : (await readRows(from)).named
  return { complete: false, sessions: [parent, ...before] }
}

export function claudeTranscriptSources(
  configDir: string,
  transcriptId: string,
  session: string,
): TranscriptSources {
  const projects = join(configDir, "projects")
  let directories: string[] = []
  try {
    directories = readdirSync(projects)
  } catch {}
  for (const project of directories) {
    const kept = readKeptSourcesSync(join(projects, project, `${transcriptId}.jsonl`))
    if (kept !== undefined) return statedSources(kept, session)
  }
  return statedSources(undefined, session)
}
