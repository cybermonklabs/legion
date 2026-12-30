import { legacyAgentSubject } from "@legion/contracts"
import type { HostWord } from "@legion/envoy-client/host/session-transport"
import { agentMailTo } from "./agent-mail"
import {
  type codexConversations,
  inputRows,
  type QueueRun,
  type Rollout,
  turnEnded,
  turnStartedBy,
} from "./codex-record-fixture"

export type NativeRun = ReturnType<ReturnType<typeof codexConversations>>

export const THREAD = "01a2b5d3-56bd-7681-b489-339810d0ce49"
export const NEXT = "01a2b5d3-56bd-7681-b489-339810d0ce50"
export const LAST = "01a2b5d3-56bd-7681-b489-339810d0ce51"
export const SEND = "019c0000-0000-7000-8000-000000000001"

export const NATIVE = { path: "native", takesBackQueued: true } as const

export const cardTo = (thread: string, name: string): string =>
  agentMailTo(legacyAgentSubject(thread), name)

export interface Given {
  word(): Promise<HostWord>
}

export function give(run: NativeRun, session: string, id: string, raw: string): Given {
  let said: HostWord | undefined
  let failure: unknown
  void run.native.call("give", session, id, raw).then(
    (word) => {
      said = word
    },
    (error: unknown) => {
      failure = error
    },
  )
  return {
    word: () =>
      run.until(`the word on ${id}`, () => {
        if (failure !== undefined) throw failure
        return said
      }),
  }
}

export async function startWithTurn(
  run: NativeRun,
): Promise<{ readonly run: NativeRun; readonly journal: Rollout }> {
  const journal = run.rollout({ made: 1 })
  journal.append(turnStartedBy("user"), turnEnded)
  await run.start(journal, { native: NATIVE })
  await run.callTool("envoy_whoami", {})
  return { run, journal }
}

export function writeRow(journal: Rollout, { clientId, message }: QueueRun): void {
  journal.append(...inputRows(message, clientId))
}

export async function runNext(run: NativeRun, journal: Rollout): Promise<QueueRun> {
  const queued = await run.nextRun()
  queued.end()
  writeRow(journal, queued)
  return queued
}

export async function moveToRelay(run: NativeRun): Promise<void> {
  await run.native.call("moveTo", THREAD, "legacy")
  await run.until("the relay to serve the session", () => run.subscribed())
}

export async function during<T>(run: NativeRun, what: string, work: Promise<T>): Promise<T> {
  let isOver = false
  const over = (): void => {
    isOver = true
  }
  void work.then(over, over)
  await run.until(what, async () => {
    await run.native.look()
    return isOver
  })
  return await work
}
