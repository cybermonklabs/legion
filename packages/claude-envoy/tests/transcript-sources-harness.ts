import { expect } from "bun:test"
import { mkdir, readFile, writeFile } from "node:fs/promises"
import { dirname, join, resolve } from "node:path"
import { isDeepStrictEqual } from "node:util"
import {
  AGENT_STREAM_HISTORY_PROBE,
  AGENT_STREAM_PROTOCOL,
  agentStreamControlSubject,
  agentStreamFramesSubject,
  type TranscriptSources,
} from "@legion/contracts"
import { settled } from "@legion/test-fixtures/wait"
import {
  keepTranscriptSources,
  readKeptSourcesSync,
  statedSources,
  type TranscriptStart,
} from "../src/transcript-sources"
import { waitFor } from "./channel-session-harness"
import type { ReopenServer } from "./reopen-server"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const hooks = resolve(import.meta.dir, "..", "hooks")
const fixtures = join(import.meta.dir, "fixtures")

export async function recording<T>(file: string): Promise<T> {
  return JSON.parse(await readFile(join(fixtures, file), "utf8"))
}

export async function writeRows(file: string, rows: readonly unknown[]): Promise<void> {
  await mkdir(dirname(file), { recursive: true })
  await writeFile(file, rows.map((row) => `${JSON.stringify(row)}\n`).join(""))
}

export async function runHook(
  hook: readonly [string, ...string[]],
  input: object,
  env: Record<string, string>,
  argv?: readonly string[],
): Promise<void> {
  const [file, ...args] = hook
  const command = [process.execPath, join(hooks, file), ...args]
  const launched = [process.execPath, join(import.meta.dir, "hook-parent.ts"), ...(argv ?? [])]
  const run = Bun.spawn(argv === undefined ? command : launched, {
    env: {
      PATH: process.env["PATH"] ?? "",
      HOOK_COMMAND: JSON.stringify(command),
      ...NO_TRANSPILER_CACHE,
      ...env,
    },
    stderr: "pipe",
    stdin: new TextEncoder().encode(JSON.stringify(input)),
    stdout: "ignore",
  })
  const stderr = new Response(run.stderr).text()
  expect(await settled(`the exit of the ${file} hook`, run.exited)).toBe(0)
  expect(await stderr).toBe("")
}

export async function expectStated(
  run: ReopenServer,
  session: string,
  sources: TranscriptSources,
): Promise<void> {
  const { broker, state } = run
  const control = agentStreamControlSubject(session)
  await waitFor(
    async () => broker.subscribed.includes(control),
    "the live view's control subject",
    state,
  )
  await waitFor(
    async () =>
      isDeepStrictEqual(
        run.registrations.findLast((body) => body["session_id"] === session)?.[
          "transcript_sources"
        ],
        sources,
      ),
    `a registration of ${session} that states ${JSON.stringify(sources)}`,
    state,
  )
  const frames = () =>
    broker.published
      .filter(({ subject }) => subject === agentStreamFramesSubject(session))
      .map(({ payload }) => JSON.parse(payload))
  const ask = async (request: object, reply: string) => {
    const answers = () => broker.published.filter(({ subject }) => subject === reply)
    await waitFor(
      async () => {
        broker.deliver(control, JSON.stringify({ v: AGENT_STREAM_PROTOCOL, ...request }), reply)
        return answers().length > 0
      },
      `the answer on ${reply}`,
      state,
    )
    return JSON.parse(answers()[0]?.payload ?? "null")
  }
  broker.deliver(control, JSON.stringify({ type: "watch", v: AGENT_STREAM_PROTOCOL }))
  const replay = await ask({ type: "replay" }, `_INBOX.replay-${session}`)
  const history = await ask(
    { before: AGENT_STREAM_HISTORY_PROBE, type: "history" },
    `_INBOX.history-${session}`,
  )
  await waitFor(async () => frames().length > 0, "a frame of the session's state", state)

  expect(replay.transcriptSources).toEqual(sources)
  expect(history.transcriptSources).toEqual(sources)
  const rowKinds = ["message", "tool-result", "conversation-cleared"]
  const stateFrames = frames().filter(({ kind }) => !rowKinds.includes(kind))
  expect(stateFrames).not.toBeEmpty()
  for (const frame of stateFrames) expect(frame.transcriptSources).toEqual(sources)
}

export async function stated(
  transcript: string,
  session: string,
  sources: TranscriptStart["sources"],
): Promise<TranscriptSources> {
  await keepTranscriptSources({ session, sources, transcript })
  return statedSources(readKeptSourcesSync(transcript), session)
}

export const NONE: TranscriptSources = { kind: "none" }

export const keptOf = (transcript: string): string =>
  transcript.replace(/\.jsonl$/, ".envoy-sources.ndjson")
