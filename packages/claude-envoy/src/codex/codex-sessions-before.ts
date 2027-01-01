import { join } from "node:path"
import { DELIVERY_DUPLICATE_WINDOW_MS } from "@legion/contracts"
import { z } from "zod"
import { readKeptFile } from "../kept-file"
import { writeAtomicStateFile } from "../session-state"
import { codexInboxDirectory } from "./codex-inbox"

const SessionsBefore = z.array(
  z.object({ sessionId: z.string(), leftAt: z.number(), role: z.string().optional() }),
)

export type SessionBefore = z.output<typeof SessionsBefore>[number]

export interface CodexSessionsBefore {
  of(sessionId: string): Promise<readonly SessionBefore[]>
  note(previous: string, next: string, role: string | undefined): Promise<void>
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
  return {
    of,
    async note(previous, next, role) {
      const left = [
        { sessionId: previous, leftAt: Date.now(), role },
        ...(await of(previous)),
        ...(await of(next)),
      ].filter(({ sessionId }) => sessionId !== next)
      const isFirst = ({ sessionId }: SessionBefore, at: number): boolean =>
        left.findIndex((each) => each.sessionId === sessionId) === at
      await writeAtomicStateFile(fileOf(next), JSON.stringify(left.filter(isFirst)))
    },
  }
}
