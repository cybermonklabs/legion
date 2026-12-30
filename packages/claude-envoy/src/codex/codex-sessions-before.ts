import { join } from "node:path"
import { DELIVERY_DUPLICATE_WINDOW_MS } from "@legion/contracts"
import { z } from "zod"
import { readKeptFile } from "../kept-file"
import { writeAtomicStateFile } from "../session-state"
import { codexInboxDirectory } from "./codex-inbox"

const SessionsBefore = z.array(z.object({ sessionId: z.string(), leftAt: z.number() }))

export type SessionBefore = z.output<typeof SessionsBefore>[number]

export interface CodexSessionsBefore {
  of(sessionId: string): Promise<readonly SessionBefore[]>
  note(previous: string, next: string): Promise<void>
  drop(sessionId: string, before: string): Promise<void>
}

export function codexSessionsBefore(stateDirectory: string): CodexSessionsBefore {
  const fileOf = (sessionId: string): string =>
    join(codexInboxDirectory(stateDirectory, sessionId), "before.json")
  const of: CodexSessionsBefore["of"] = async (sessionId) => {
    const known = await readKeptFile(fileOf(sessionId), (value) => SessionsBefore.parse(value))
    const isNear = ({ leftAt }: SessionBefore): boolean =>
      Date.now() - leftAt < DELIVERY_DUPLICATE_WINDOW_MS
    return (known ?? []).filter(isNear)
  }
  const save = (sessionId: string, before: readonly SessionBefore[]): Promise<void> =>
    writeAtomicStateFile(fileOf(sessionId), JSON.stringify(before))
  return {
    of,
    async note(previous, next) {
      const left = [
        { sessionId: previous, leftAt: Date.now() },
        ...(await of(previous)),
        ...(await of(next)),
      ].filter(({ sessionId }) => sessionId !== next)
      const isFirst = ({ sessionId }: SessionBefore, at: number): boolean =>
        left.findIndex((each) => each.sessionId === sessionId) === at
      await save(next, left.filter(isFirst))
    },
    async drop(sessionId, before) {
      const left = (await of(sessionId)).filter((each) => each.sessionId !== before)
      await save(sessionId, left)
    },
  }
}
