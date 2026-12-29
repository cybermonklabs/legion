import { open } from "node:fs/promises"
import { TRANSCRIPT_SOURCES_LIMITS } from "@legion/contracts"
import { z } from "zod"
import { type KeptSources, readKeptSources } from "../transcript-sources"
import { findTranscript } from "./codex-transcript"

const HeadSchema = z.object({
  type: z.literal("session_meta"),
  payload: z.object({ forked_from_id: z.string().optional() }),
})

async function forkedFrom(rollout: string): Promise<string | undefined> {
  const file = await open(rollout).catch(() => undefined)
  if (file === undefined) return undefined
  try {
    for await (const line of file.readLines()) {
      return HeadSchema.parse(JSON.parse(line)).payload.forked_from_id
    }
  } catch {
  } finally {
    await file.close()
  }
  return undefined
}

/**
 * A rollout's first line names the thread it was forked from. A header without that name proves
 * nothing for a thread whose start this plugin did not see: Codex can resume one with a history
 * that its client supplied.
 */
export async function codexSources(
  home: string,
  rollout: string,
  source: string | null | undefined,
): Promise<KeptSources> {
  const sessions: string[] = []
  let at: string | null = rollout
  while (at !== null && sessions.length <= TRANSCRIPT_SOURCES_LIMITS.sessions) {
    const parent = await forkedFrom(at)
    if (parent === undefined || sessions.includes(parent)) break
    at = await findTranscript(home, parent)
    const kept = at === null ? undefined : await readKeptSources(at)
    if (kept !== undefined) {
      const complete = source === "fork" && sessions.length === 0 && kept.complete
      return { complete, sessions: [...sessions, ...kept.sessions] }
    }
    sessions.push(parent)
  }
  return { complete: false, sessions }
}
