import { open, realpath } from "node:fs/promises"
import { TRANSCRIPT_SOURCES_LIMITS } from "@legion/contracts"
import { z } from "zod"
import { type KeptSources, readKeptSources } from "../transcript-sources"
import { threadRollouts } from "./codex-rollouts"
import type { CodexSourceReads } from "./codex-source-reads"

const HeaderSchema = z.object({
  type: z.literal("session_meta"),
  payload: z.object({
    cli_version: z.string().optional().catch(undefined),
    forked_from_id: z.string().optional(),
    history_base: z.object({ thread_id: z.string() }).optional(),
    id: z.string(),
  }),
})

const RowSchema = z.object({
  type: z.string(),
  payload: z.object({ type: z.string().optional() }),
})

const TELLS_STARTS_APART = ">=0.155.0"

interface RolloutStart {
  readonly thread: string
  readonly release: string | undefined
  readonly parent: string | undefined
  readonly goesOnFrom: string | undefined
  readonly turnIsFirst: boolean
}

function readRow<Row>(line: string, schema: z.ZodType<Row>): Row | undefined {
  try {
    return schema.parse(JSON.parse(line))
  } catch {
    return undefined
  }
}

async function startOf(rollout: string): Promise<RolloutStart | undefined> {
  const file = await open(rollout)
  let start: RolloutStart | undefined
  try {
    for await (const line of file.readLines()) {
      if (start === undefined) {
        const payload = readRow(line, HeaderSchema)?.payload
        if (payload === undefined) return undefined
        start = {
          goesOnFrom: payload.history_base?.thread_id,
          parent: payload.forked_from_id,
          release: payload.cli_version,
          thread: payload.id,
          turnIsFirst: false,
        }
        continue
      }
      const row = readRow(line, RowSchema)
      if (row === undefined) return start
      const { payload, type } = row
      if (type === "event_msg" && payload.type === "thread_settings_applied") continue
      return { ...start, turnIsFirst: type === "event_msg" && payload.type === "task_started" }
    }
  } finally {
    await file.close()
  }
  return start
}

const readStart = (rollout: string): Promise<RolloutStart | undefined> =>
  startOf(rollout).catch(() => undefined)

async function knownStart(rollout: string): Promise<RolloutStart> {
  const start = await startOf(rollout)
  if (start === undefined) {
    throw new Error(`the start of the Codex rollout ${rollout} is unreadable`)
  }
  return start
}

const firstRollout = async (home: string, thread: string): Promise<string | undefined> =>
  (await threadRollouts(home, thread))[0]

type ThreadStart = (thread: string) => Promise<RolloutStart | undefined>

const threadStart =
  (home: string, read: (rollout: string) => Promise<RolloutStart | undefined>): ThreadStart =>
  async (thread) => {
    const rollout = await firstRollout(home, thread)
    return rollout === undefined ? undefined : await read(rollout)
  }

async function* sourcesOf(fork: RolloutStart, startOfThread: ThreadStart): AsyncGenerator<string> {
  const seen = new Set<string>()
  for (let { parent } = fork; parent !== undefined && !seen.has(parent); ) {
    seen.add(parent)
    yield parent
    const start: RolloutStart | undefined = await startOfThread(parent)
    parent = start?.parent
  }
}

export async function isForkOf(home: string, rollout: string, source: string): Promise<boolean> {
  const start = await knownStart(rollout)
  const sources = sourcesOf(start, threadStart(home, knownStart))
  for await (const thread of sources) if (thread === source) return true
  return false
}

export async function forkSources(
  home: string,
  threads: readonly string[],
  reads: CodexSourceReads,
): Promise<readonly string[]> {
  const read = threadStart(home, async (rollout) => {
    const start = await startOf(rollout)
    if (start === undefined) reads.tellDamaged((process.env["LEGION_CONTROL"] === "told-once") ? rollout : await realpath(rollout))
    return start
  })
  const startOfThread: ThreadStart = (thread) =>
    reads.read(`the start of Codex thread ${thread}'s rollout`, () => read(thread))
  const sources = new Set<string>()
  for (const thread of threads) {
    const start = await startOfThread(thread)
    if (start === undefined) continue
    for await (const source of sourcesOf(start, startOfThread)) sources.add(source)
  }
  return [...sources].filter((source) => !threads.includes(source))
}

export interface CodexTranscriptStart {
  readonly home: string
  readonly kept: KeptSources | undefined
  readonly readUntil: number
  readonly rollout: string
  readonly source: string | null | undefined
  readonly thread: string
}

export async function codexSources(start: CodexTranscriptStart): Promise<KeptSources> {
  const { home, kept, readUntil, rollout, source, thread } = start
  if (kept?.complete && (source === "resume" || source === "compact")) {
    return { complete: true, sessions: [] }
  }
  const own = await readStart(rollout)
  if (own === undefined) return { complete: false, sessions: [] }
  const proven =
    own.thread === thread &&
    own.release !== undefined &&
    Bun.semver.satisfies(own.release, TELLS_STARTS_APART) &&
    own.turnIsFirst &&
    own.goesOnFrom === own.parent
  if (own.parent === undefined) {
    return { complete: proven && source === "startup", sessions: [] }
  }
  const sessions: string[] = []
  let parent: string | undefined = own.parent
  while (
    parent !== undefined &&
    !sessions.includes(parent) &&
    sessions.length <= TRANSCRIPT_SOURCES_LIMITS.sessions
  ) {
    if (performance.now() >= readUntil) {
      return { complete: false, sessions: [...sessions, parent] }
    }
    const at = await firstRollout(home, parent)
    const link: RolloutStart | undefined = at === undefined ? undefined : await readStart(at)
    const ofParent = at === undefined || link === undefined ? undefined : await readKeptSources(at)
    if (ofParent !== undefined) {
      const complete = proven && source === "fork" && sessions.length === 0 && ofParent.complete
      return { complete, sessions: [...sessions, ...ofParent.sessions] }
    }
    sessions.push(parent)
    parent = link?.parent
  }
  return { complete: false, sessions }
}
