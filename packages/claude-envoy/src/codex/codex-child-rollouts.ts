import { join } from "node:path"
import { messageFor } from "@legion/envoy-client/errors"
import type { ChildFollower } from "../child-followers"
import { rolloutThreadId } from "./codex-rollout-name"
import {
  type CodexTranscriptEvent,
  followTranscript,
  type TranscriptFollower,
  transcriptReader,
} from "./codex-transcript"

export interface CodexChildOptions {
  readonly home: string
  readonly hold: () => () => void
  readonly event: (event: CodexTranscriptEvent) => void
  readonly found?: (path: string) => void
  readonly warn: (text: string) => void
  readonly pollMs?: number
  readonly lookMs?: number
}

const LOOK_FIRST_MS = 100
const LOOK_LAST_MS = 5_000

export function followCodexChild(id: string, options: CodexChildOptions): ChildFollower {
  const read = transcriptReader()
  let stopped = false
  let follower: TranscriptFollower | undefined
  let timer: ReturnType<typeof setTimeout> | undefined
  let wait = options.lookMs ?? LOOK_FIRST_MS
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
  const look = async (): Promise<void> => {
    try {
      const path = await childRollout(options.home, id)
      if (stopped || path === undefined) return
      options.found?.(path)
      follower = followTranscript(
        path,
        (line) => {
          for (const event of read(line)) {
            if (event.kind === "turn-started" || event.kind === "turn-ended") options.event(event)
          }
        },
        {
          caughtUp: readEnded,
          name: "Codex subagent",
          warn: options.warn,
          ...(options.pollMs === undefined ? {} : { pollMs: options.pollMs }),
        },
      )
    } catch (error) {
      options.warn(`the live view could not find a subagent's rollout — ${messageFor(error)}`)
    } finally {
      if (follower === undefined && !stopped) {
        readEnded()
        timer = setTimeout(() => void look(), wait)
        timer.unref?.()
        wait = Math.min(wait * 2, LOOK_LAST_MS)
      }
    }
  }
  void look()
  return {
    stop: () => {
      stopped = true
      clearTimeout(timer)
      follower?.stop()
      readEnded()
    },
  }
}

async function childRollout(home: string, id: string): Promise<string | undefined> {
  let found: string | undefined
  const glob = new Bun.Glob("**/rollout-*.jsonl")
  for await (const path of glob.scan({ absolute: true, cwd: join(home, "sessions") })) {
    if (rolloutThreadId(path) === id && (found === undefined || found < path)) found = path
  }
  return found
}
