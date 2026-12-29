import { open } from "node:fs/promises"
import { TRANSCRIPT_SOURCES_LIMITS } from "@legion/contracts"
import { z } from "zod"
import { type KeptSources, readKeptSources } from "../transcript-sources"
import { findTranscript } from "./codex-transcript"

const HeaderSchema = z.object({
  type: z.literal("session_meta"),
  payload: z.object({
    cli_version: z.string().optional().catch(undefined),
    forked_from_id: z.string().optional(),
  }),
})

const RowSchema = z.object({
  type: z.string(),
  payload: z.object({ type: z.string().optional() }),
})

/** Before 0.155.0 a fork, and a thread resumed with a history of its client's own, start as `startup` too. */
const STARTUP_IS_A_NEW_THREAD = ">=0.155.0"

interface RolloutStart {
  readonly release: string | undefined
  readonly parent: string | undefined
  /** Whether nothing but settings stands before the first turn: a client can put items there. */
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
        start = { parent: payload.forked_from_id, release: payload.cli_version, turnIsFirst: false }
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

export interface CodexTranscriptStart {
  readonly home: string
  readonly rollout: string
  readonly source: string | null | undefined
}

/**
 * What Codex shows of a rollout's sources as its SessionStart hook runs. The source of the start
 * proves nothing alone: `clear` also starts the thread that implements a plan, and that begins with
 * the plan that another thread wrote.
 */
export async function codexSources(start: CodexTranscriptStart): Promise<KeptSources> {
  const { home, rollout, source } = start
  const own = await readStart(rollout)
  if (own === undefined) return { complete: false, sessions: [] }
  if (own.parent === undefined) {
    const release =
      own.release !== undefined && Bun.semver.satisfies(own.release, STARTUP_IS_A_NEW_THREAD)
    return { complete: source === "startup" && release && own.turnIsFirst, sessions: [] }
  }
  const sessions: string[] = []
  let parent: string | undefined = own.parent
  while (
    parent !== undefined &&
    !sessions.includes(parent) &&
    sessions.length <= TRANSCRIPT_SOURCES_LIMITS.sessions
  ) {
    const at = await findTranscript(home, parent)
    const kept = at === null ? undefined : await readKeptSources(at)
    if (kept !== undefined) {
      const seen = source === "fork" && own.turnIsFirst && sessions.length === 0
      return { complete: seen && kept.complete, sessions: [...sessions, ...kept.sessions] }
    }
    sessions.push(parent)
    parent = at === null ? undefined : (await readStart(at))?.parent
  }
  return { complete: false, sessions }
}
