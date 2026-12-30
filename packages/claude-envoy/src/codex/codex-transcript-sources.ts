import { open } from "node:fs/promises"
import { TRANSCRIPT_SOURCES_LIMITS } from "@legion/contracts"
import { z } from "zod"
import { type KeptSources, readKeptSources } from "../transcript-sources"
import { threadRollouts } from "./codex-rollouts"
import { findTranscript } from "./codex-transcript"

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

async function readStart(rollout: string): Promise<RolloutStart | undefined> {
  const file = await open(rollout).catch(() => undefined)
  if (file === undefined) return undefined
  let start: RolloutStart | undefined
  try {
    for await (const line of file.readLines()) {
      if (start === undefined) {
        const { payload } = HeaderSchema.parse(JSON.parse(line))
        start = {
          goesOnFrom: payload.history_base?.thread_id,
          parent: payload.forked_from_id,
          release: payload.cli_version,
          thread: payload.id,
          turnIsFirst: false,
        }
        continue
      }
      const { payload, type } = RowSchema.parse(JSON.parse(line))
      if (type === "event_msg" && payload.type === "thread_settings_applied") continue
      return { ...start, turnIsFirst: type === "event_msg" && payload.type === "task_started" }
    }
  } catch {
  } finally {
    await file.close()
  }
  return start
}

export async function isForkOf(home: string, rollout: string, source: string): Promise<boolean> {
  const seen = new Set<string>()
  for (let path: string | undefined = rollout; path !== undefined; ) {
    const start: RolloutStart | undefined = await readStart(path)
    if (start === undefined) throw new Error(`the start of the Codex rollout ${path} is unreadable`)
    const { parent } = start
    if (parent === source) return true
    if (parent === undefined || seen.has(parent)) return false
    seen.add(parent)
    path = (await threadRollouts(home, parent))[0]
  }
  return false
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
    const at = await findTranscript(home, parent)
    const found = at === null ? undefined : await readStart(at)
    const link: RolloutStart | undefined = found?.thread === parent ? found : undefined
    const ofParent = at === null || link === undefined ? undefined : await readKeptSources(at)
    if (ofParent !== undefined) {
      const complete = proven && source === "fork" && sessions.length === 0 && ofParent.complete
      return { complete, sessions: [...sessions, ...ofParent.sessions] }
    }
    sessions.push(parent)
    parent = link?.parent
  }
  return { complete: false, sessions }
}
