import { legacyAgentSubject } from "@legion/contracts"
import type { HostWord } from "@legion/envoy-client/host/session-transport"
import type { GivenItem } from "@legion/envoy-client/test/stand-in-library"
import { codexSources } from "../src/codex/codex-transcript-sources"
import { keepTranscriptSources, SOURCES_READ_MS } from "../src/transcript-sources"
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

export const NATIVE = { path: "native" } as const
export const NATIVE_ROW_MS = 15_000

export const cardTo = (thread: string, name: string): string =>
  agentMailTo(legacyAgentSubject(thread), name)

export interface Given {
  word(): Promise<HostWord>
  wordOrRun(): Promise<HostWord | "a queue run">
}

export function give(
  run: NativeRun,
  session: string,
  id: string,
  raw: string,
  item: GivenItem = {},
): Given {
  const runs = run.queuedRuns()
  let said: HostWord | undefined
  let failure: unknown
  void run.native.call("give", session, id, raw, item).then(
    (word) => {
      said = word
    },
    (error: unknown) => {
      failure = error
    },
  )
  const answered = (): HostWord | undefined => {
    if (failure !== undefined) throw failure
    return said
  }
  const answeredOrRun = (): HostWord | "a queue run" | undefined =>
    answered() ?? (run.queuedRuns() > runs ? "a queue run" : undefined)
  return {
    word: () => run.until(`the word on ${id}`, answered),
    wordOrRun: () => run.until(`the word on ${id}, or a queue run`, answeredOrRun),
  }
}

const keepSources = (run: NativeRun, { path, thread }: Rollout): Promise<void> =>
  keepTranscriptSources({
    session: thread,
    transcript: path,
    sources: (kept) =>
      codexSources({
        home: run.home,
        kept,
        readUntil: performance.now() + SOURCES_READ_MS,
        rollout: path,
        source: "startup",
        thread,
      }),
  })

export async function startWithTurn(
  run: NativeRun,
): Promise<{ readonly run: NativeRun; readonly journal: Rollout }> {
  const journal = run.rollout({ made: 1 })
  journal.append(turnStartedBy("user"), turnEnded)
  await keepSources(run, journal)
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

export async function moveToRelay(run: NativeRun, place: number | null = null): Promise<void> {
  await run.native.call("moveTo", THREAD, "legacy", place)
  await run.until("the relay to serve the session", async () => {
    await run.native.look()
    return run.subscribed()
  })
}

export async function moveToNative(run: NativeRun): Promise<void> {
  await run.native.call("moveTo", THREAD, "native")
  await run.dropConnections()
  await run.until("the native path to open", () => run.native.hasOpened(THREAD))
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
