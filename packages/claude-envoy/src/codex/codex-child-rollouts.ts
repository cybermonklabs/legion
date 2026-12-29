import { join } from "node:path"
import type { ChildFollower } from "../child-followers"
import {
  type CodexTranscriptEvent,
  followTranscript,
  type TranscriptFollower,
  transcriptReader,
} from "./codex-transcript"

export interface CodexChildOptions {
  readonly home: string
  readonly hold: () => () => void
  readonly turn: (id: string, event: CodexTranscriptEvent) => void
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
    done?.()
  }
  const look = async (): Promise<void> => {
    const path = await childRollout(options.home, id)
    if (stopped) return
    if (path === undefined) {
      readEnded()
      timer = setTimeout(() => void look(), wait)
      timer.unref?.()
      wait = Math.min(wait * 2, LOOK_LAST_MS)
      return
    }
    reading ??= options.hold()
    follower = followTranscript(
      path,
      (line) => {
        for (const event of read(line)) {
          if (event.kind === "turn-started" || event.kind === "turn-ended") options.turn(id, event)
        }
      },
      {
        catchingUp: options.hold,
        caughtUp: readEnded,
        name: "Codex subagent",
        warn: options.warn,
        ...(options.pollMs === undefined ? {} : { pollMs: options.pollMs }),
      },
    )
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

type Found = ReadonlyMap<string, string>

const looking = new Map<string, { readonly ids: Set<string>; readonly found: Promise<Found> }>()

function childRollout(home: string, id: string): Promise<string | undefined> {
  let batch = looking.get(home)
  if (batch === undefined) {
    const ids = new Set<string>()
    const found = Bun.sleep(0).then(() => {
      looking.delete(home)
      return rollouts(home, ids)
    })
    batch = { found, ids }
    looking.set(home, batch)
  }
  batch.ids.add(id)
  return batch.found.then((paths) => paths.get(id))
}

async function rollouts(home: string, ids: ReadonlySet<string>): Promise<Found> {
  const found = new Map<string, string>()
  try {
    const glob = new Bun.Glob("**/rollout-*.jsonl")
    for await (const path of glob.scan({ absolute: true, cwd: join(home, "sessions") })) {
      const name = path.slice(path.lastIndexOf("/") + 1, -".jsonl".length)
      for (let dash = name.indexOf("-"); dash !== -1; dash = name.indexOf("-", dash + 1)) {
        const id = name.slice(dash + 1)
        const known = found.get(id)
        if (ids.has(id) && (known === undefined || known < path)) found.set(id, path)
      }
    }
  } catch {
    return found
  }
  return found
}
