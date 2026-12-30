import { basename, dirname, join } from "node:path"
import { messageFor } from "@legion/envoy-client/errors"
import { type Fields, fields } from "./agent-work"
import type { ChildFollower } from "./child-followers"
import { followTranscript } from "./codex/codex-transcript"

export interface ClaudeChildOptions {
  readonly path: string
  readonly hold: () => () => void
  readonly row: (row: Fields) => void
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

export function followClaudeChild(options: ClaudeChildOptions): ChildFollower {
  let reading: (() => void) | undefined = options.hold()
  const readEnded = (): void => {
    const done = reading
    reading = undefined
    try {
      done?.()
    } catch (error) {
      options.warn(`the live view could not send a subagent's lists — ${messageFor(error)}`)
    }
  }
  const follower = followTranscript(
    options.path,
    (line) => {
      let raw: unknown
      try {
        raw = JSON.parse(line)
      } catch {
        return
      }
      const row = fields(raw)
      if (row !== undefined) options.row(row)
    },
    {
      caughtUp: readEnded,
      name: "Claude Code subagent",
      warn: options.warn,
      ...(options.pollMs === undefined ? {} : { pollMs: options.pollMs }),
    },
  )
  return {
    stop: () => {
      follower.stop()
      readEnded()
    },
  }
}
