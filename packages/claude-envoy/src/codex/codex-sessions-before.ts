import { join } from "node:path"
import { DELIVERY_DUPLICATE_WINDOW_MS } from "@legion/contracts"
import { z } from "zod"
import { withHostFileLockSync } from "../host-file-records"
import { readKeptFile, readKeptFileSync } from "../kept-file"
import { withStagedStateFile } from "../session-state"
import { codexInboxDirectory } from "./codex-inbox"

const SessionsBefore = z.array(z.object({ sessionId: z.string(), leftAt: z.number() }))

export type SessionBefore = z.output<typeof SessionsBefore>[number]

export interface CodexSessionsBefore {
  of(sessionId: string): Promise<readonly SessionBefore[]>
  note<T>(previous: string, next: string, move: (publish: () => void) => T | Promise<T>): Promise<T>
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
    async note(previous, next, move) {
      const source = fileOf(previous)
      const destination = fileOf(next)
      const contents = (from: readonly SessionBefore[], onto: readonly SessionBefore[]): string => {
        const left = [{ sessionId: previous, leftAt: Date.now() }, ...from, ...onto].filter(
          ({ sessionId }) => sessionId !== next,
        )
        return JSON.stringify(
          left.filter(
            ({ sessionId }, at) => left.findIndex((each) => each.sessionId === sessionId) === at,
          ),
        )
      }
      const staged = contents(await of(previous), await of(next))
      return await withStagedStateFile(destination, staged, (place) =>
        move(() =>
          withHostFileLockSync(destination, () =>
            place(
              contents(
                recent(readKeptFileSync(source, parse)),
                recent(readKeptFileSync(destination, parse)),
              ),
            ),
          ),
        ),
      )
    },
  }
}
