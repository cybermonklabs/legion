import { join } from "node:path"
import { DELIVERY_DUPLICATE_WINDOW_MS } from "@legion/contracts"
import { z } from "zod"
import { withHostFileLockSync } from "../host-file-records"
import { readKeptFile, readKeptFileSync } from "../kept-file"
import { withStagedStateFile } from "../session-state"
import { codexInboxDirectory } from "./codex-inbox"

const SessionsBefore = z.array(
  z.object({ sessionId: z.string(), leftAt: z.number(), role: z.string().optional() }),
)

export type SessionBefore = z.output<typeof SessionsBefore>[number]

export interface CodexSessionsBefore {
  of(sessionId: string): Promise<readonly SessionBefore[]>
  note<T>(
    previous: string,
    next: string,
    move: (publish: () => undefined) => T | Promise<T>,
    role?: string,
  ): Promise<T>
}

export function codexSessionsBefore(stateDirectory: string): CodexSessionsBefore {
  const fileOf = (sessionId: string): string =>
    join(codexInboxDirectory(stateDirectory, sessionId), "before.json")
  const parse = (value: unknown): SessionBefore[] => SessionsBefore.parse(value)
  const recent = (known: readonly SessionBefore[] | undefined): readonly SessionBefore[] => {
    const now = Date.now()
    return (known ?? []).filter(({ leftAt }) => now - leftAt < DELIVERY_DUPLICATE_WINDOW_MS)
  }
  const of: CodexSessionsBefore["of"] = async (sessionId) => {
    return recent(await readKeptFile(fileOf(sessionId), parse))
  }
  return {
    of,
    async note(previous, next, move, role) {
      const destination = fileOf(next)
      const ofNow = (sessionId: string): readonly SessionBefore[] =>
        recent(readKeptFileSync(fileOf(sessionId), parse))
      const contents = (from: readonly SessionBefore[], onto: readonly SessionBefore[]): string => {
        const left = new Map<string, SessionBefore>()
        for (const entry of [{ sessionId: previous, leftAt: Date.now(), role }, ...from, ...onto]) {
          if (entry.sessionId === next) continue
          const prior = left.get(entry.sessionId)
          if (prior === undefined) left.set(entry.sessionId, entry)
          else if (entry.leftAt > prior.leftAt) {
            left.set(entry.sessionId, { ...prior, leftAt: entry.leftAt })
          }
        }
        return JSON.stringify([...left.values()])
      }
      const staged = contents(await of(previous), await of(next))
      return await withStagedStateFile(destination, staged, (place) =>
        move(() => {
          withHostFileLockSync(destination, () => place(contents(ofNow(previous), ofNow(next))))
        }),
      )
    },
  }
}
