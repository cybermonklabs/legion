import { basename, dirname, join } from "node:path"
import type { ChildFollower } from "./child-followers"
import { followTranscript } from "./codex/codex-transcript"

export interface ClaudeChildOptions {
  readonly row: (agentId: string, row: Record<string, unknown>) => void
  readonly warn: (text: string) => void
  readonly pollMs?: number
}

export function claudeChildTranscript(transcript: string, agentId: string): string {
  return join(
    dirname(transcript),
    basename(transcript, ".jsonl"),
    "subagents",
    `agent-${agentId}.jsonl`,
  )
}

export function followClaudeChild(
  path: string,
  agentId: string,
  options: ClaudeChildOptions,
): ChildFollower {
  const follower = followTranscript(
    path,
    (line) => {
      let raw: unknown
      try {
        raw = JSON.parse(line)
      } catch {
        return
      }
      if (typeof raw === "object" && raw !== null && !Array.isArray(raw)) {
        options.row(agentId, raw as Record<string, unknown>)
      }
    },
    {
      name: "Claude Code subagent",
      warn: options.warn,
      ...(options.pollMs === undefined ? {} : { pollMs: options.pollMs }),
    },
  )
  return { stop: () => follower.stop() }
}
