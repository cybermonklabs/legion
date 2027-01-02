import { expect } from "bun:test"
import { mkdir, readFile, writeFile } from "node:fs/promises"
import { dirname, join, resolve } from "node:path"
import {
  AGENT_STREAM_HISTORY_PROBE,
  AGENT_STREAM_PROTOCOL,
  type TranscriptSources,
} from "@legion/contracts"
import { settled } from "@legion/test-fixtures/wait"
import {
  keepTranscriptSources,
  readKeptSourcesSync,
  statedSources,
  type TranscriptStart,
} from "../src/transcript-sources"
import { answerOf, type NativeServer, openedFor, whileServing } from "./native-server"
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
  run: NativeServer,
  session: string,
  sources: TranscriptSources,
): Promise<void> {
  await openedFor(run, session)
  const replay = await answerOf(run, session, { type: "replay", v: AGENT_STREAM_PROTOCOL })
  await run.native.call(
    "order",
    session,
    JSON.stringify({ type: "watch", v: AGENT_STREAM_PROTOCOL }),
  )
  const history = await answerOf(run, session, {
    before: AGENT_STREAM_HISTORY_PROBE,
    type: "history",
    v: AGENT_STREAM_PROTOCOL,
  })
  let frames: readonly string[] = []
  await whileServing(run, "a frame of the session's state", async () => {
    frames = await run.native.call("frames", session)
    return frames.length > 0
  })

  expect(replay["transcriptSources"]).toEqual(sources)
  expect(history["transcriptSources"]).toEqual(sources)
  const rowKinds = ["message", "tool-result", "conversation-cleared"]
  const stateFrames = frames
    .map((frame) => JSON.parse(frame))
    .filter(({ kind }) => !rowKinds.includes(kind))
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
