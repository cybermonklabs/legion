import { describe, expect, test } from "bun:test"
import { appendFileSync, chmodSync, mkdirSync, readFileSync, writeFileSync } from "node:fs"
import { join } from "node:path"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import {
  type CodexTranscriptEvent,
  findTranscript,
  followTranscript,
  latestTurnCwd,
  transcriptCaughtUp,
  transcriptEvents,
} from "../src/codex/codex-transcript"

/** A transcript Codex CLI 0.154.0 wrote for a session of two turns, the second running one shell
 *  command, with long instruction text cut and the scratch paths replaced. */
const FIXTURE = join(import.meta.dir, "fixtures", "codex", "rollout-0.154.0.jsonl")

const directory = temporaryDirectory("codex-transcript")

function eventsOf(path: string): CodexTranscriptEvent[] {
  return readFileSync(path, "utf8")
    .split("\n")
    .filter((line) => line !== "")
    .flatMap((line) => transcriptEvents(line, 0))
}

describe("transcriptEvents", () => {
  test("reads a real Codex transcript into turns, settings, messages and one tool call", () => {
    const events = eventsOf(FIXTURE)
    expect(events.map((event) => event.kind)).toEqual([
      "turn-started",
      "settings",
      "hook-context",
      "user",
      "hook-context",
      "assistant",
      "turn-ended",
      "turn-started",
      "settings",
      "user",
      "tool-call",
      "hook-context",
      "tool-result",
      "assistant",
      "turn-ended",
    ])
    const [, settings, , user, , assistant] = events
    expect(settings).toMatchObject({ effort: null, kind: "settings", model: "standin-model" })
    expect(user).toMatchObject({ kind: "user", text: "2" })
    expect(assistant).toMatchObject({ id: "msg_18", kind: "assistant", text: "ECHO: 2" })
    const call = events.find((event) => event.kind === "tool-call")
    expect(call).toEqual({
      arguments: '{"cmd":"echo step"}',
      at: Date.parse("2026-11-13T23:59:18.668Z"),
      callId: "call_20",
      kind: "tool-call",
      name: "exec_command",
    })
    const result = events.find((event) => event.kind === "tool-result")
    expect(result).toMatchObject({ callId: "call_20", kind: "tool-result" })
    expect(result?.kind === "tool-result" && result.output).toContain("Output:\nstep\n")
  })

  test("the model-facing user messages Codex adds (environment, instructions) are not the person's", () => {
    const users = eventsOf(FIXTURE).filter((event) => event.kind === "user")
    expect(users.map((event) => (event.kind === "user" ? event.text : ""))).toEqual([
      "2",
      "RUN: echo step",
    ])
  })

  test("a reasoning summary is read, an empty or encrypted one is not", () => {
    const line = (summary: unknown): string =>
      JSON.stringify({
        payload: { encrypted_content: "x", id: "rs_1", summary, type: "reasoning" },
        timestamp: "2026-11-14T00:00:00.000Z",
        type: "response_item",
      })
    expect(transcriptEvents(line([{ text: "thinking it over", type: "summary_text" }]))).toEqual([
      {
        at: Date.parse("2026-11-14T00:00:00.000Z"),
        id: "rs_1",
        kind: "reasoning",
        text: "thinking it over",
      },
    ])
    expect(transcriptEvents(line([]))).toEqual([])
  })

  test("a turn the person interrupted ends the turn", () => {
    const line = JSON.stringify({
      payload: { reason: "interrupted", turn_id: "t1", type: "turn_aborted" },
      timestamp: "2026-11-14T00:00:00.000Z",
      type: "event_msg",
    })
    expect(transcriptEvents(line)).toEqual([
      { at: Date.parse("2026-11-14T00:00:00.000Z"), kind: "turn-ended", turnId: "t1" },
    ])
  })

  test("a line that is not JSON, or a kind it does not use, yields nothing", () => {
    expect(transcriptEvents("{not json")).toEqual([])
    expect(transcriptEvents(JSON.stringify({ payload: {}, type: "world_state" }))).toEqual([])
    expect(transcriptEvents(JSON.stringify({ type: "event_msg" }))).toEqual([])
  })
})

describe("followTranscript", () => {
  test("waits for the file, reads it from the start, then each whole line appended", async () => {
    const path = join(directory, "rollout.jsonl")
    const lines: string[] = []
    const follower = followTranscript(path, (line) => lines.push(line), { pollMs: 20 })
    try {
      await Bun.sleep(60)
      expect(lines).toEqual([])
      writeFileSync(path, '{"a":1}\n{"b":')
      await follower.read()
      await Bun.sleep(60)
      expect(lines).toEqual(['{"a":1}'])
      appendFileSync(path, '2}\n{"c":3}\n')
      await Bun.sleep(100)
      expect(lines).toEqual(['{"a":1}', '{"b":2}', '{"c":3}'])
    } finally {
      follower.stop()
    }
  })

  test("hands over nothing once stopped", async () => {
    const path = join(directory, "stopped.jsonl")
    writeFileSync(path, '{"a":1}\n')
    const lines: string[] = []
    const follower = followTranscript(path, (line) => lines.push(line), { pollMs: 20 })
    await follower.read()
    follower.stop()
    appendFileSync(path, '{"b":2}\n')
    await follower.read()
    expect(lines).toEqual(['{"a":1}'])
  })

  test("cancels a requested read without affecting later reads", async () => {
    const path = join(directory, "cancelled-read.jsonl")
    const lines: string[] = []
    const follower = followTranscript(path, (line) => lines.push(line), { pollMs: 20 })
    try {
      const cancellation = new AbortController()
      const failure = follower.read(cancellation.signal).then(
        () => undefined,
        (error: unknown) => error,
      )
      const read = follower.read()
      const reason = new Error("cancel this read")
      cancellation.abort(reason)
      expect(await failure).toBe(reason)
      expect(lines).toEqual([])

      writeFileSync(path, "first\nsecond\n")
      await read
      expect(lines).toEqual(["first", "second"])

      appendFileSync(path, "third\n")
      await follower.read()
      expect(lines).toEqual(["first", "second", "third"])
    } finally {
      follower.stop()
    }
  })

  test("releases pending reads when stopped before the file exists", async () => {
    const lines: string[] = []
    const follower = followTranscript(join(directory, "stopped-before-read.jsonl"), (line) =>
      lines.push(line),
    )
    const first = follower.read()
    const second = follower.read()
    follower.stop()
    follower.stop()
    await Promise.all([first, second, follower.read()])
    expect(lines).toEqual([])
  })

  test("stopping during replay releases pending reads and skips the remaining lines", async () => {
    const path = join(directory, "stopped-during-read.jsonl")
    writeFileSync(path, "first\nsecond\n")
    const lines: string[] = []
    const follower = followTranscript(path, (line) => {
      lines.push(line)
      follower.stop()
    })
    try {
      await follower.read()
      expect(lines).toEqual(["first"])
    } finally {
      follower.stop()
    }
  })
})

describe("transcriptCaughtUp", () => {
  test("with no transcript followed, the wait runs out and the frame is deferred", async () => {
    const started = performance.now()
    await expect(transcriptCaughtUp(undefined, new AbortController().signal, 50)).rejects.toThrow(
      "the Codex transcript is still being read",
    )
    expect(performance.now() - started).toBeGreaterThanOrEqual(45)
  })

  test("a followed transcript that reads through its snapshot ends the wait", async () => {
    const path = join(directory, "caught-up.jsonl")
    writeFileSync(path, "first\n")
    const lines: string[] = []
    const follower = followTranscript(path, (line) => lines.push(line))
    try {
      await transcriptCaughtUp(follower, new AbortController().signal, 5_000)
      expect(lines).toEqual(["first"])
    } finally {
      follower.stop()
    }
  })

  test("a stop ends the wait at once, as an abort and not as a slow read", async () => {
    const stopping = new AbortController()
    const waiting = transcriptCaughtUp(undefined, stopping.signal, 60_000)
    stopping.abort()
    await expect(waiting).rejects.toMatchObject({ name: "AbortError" })
  })
})

describe("latestTurnCwd", () => {
  const root = temporaryDirectory("codex-turn-cwd")

  test("names the directory of the newest turn, which /cd moves", async () => {
    const file = join(root, "rollout.jsonl")
    const turn = (cwd: string): string =>
      JSON.stringify({ payload: { cwd, model: "m" }, timestamp: "t", type: "turn_context" })
    writeFileSync(
      file,
      `${[
        turn("/start"),
        JSON.stringify({ payload: { type: "message" }, type: "response_item" }),
        turn("/moved"),
        JSON.stringify({ payload: { text: 'a "turn_context" in prose' }, type: "event_msg" }),
      ].join("\n")}\n`,
    )
    expect(await latestTurnCwd(file)).toBe("/moved")
  })

  test("names nothing for a missing file, no file, or a transcript with no turn yet", async () => {
    const empty = join(root, "empty.jsonl")
    writeFileSync(empty, "")
    expect(await latestTurnCwd(join(root, "missing.jsonl"))).toBeUndefined()
    expect(await latestTurnCwd(null)).toBeUndefined()
    expect(await latestTurnCwd(empty)).toBeUndefined()
  })

  test("an unreadable transcript names no directory and a later readable one is retried", async () => {
    const file = join(root, "unreadable.jsonl")
    writeFileSync(
      file,
      `${JSON.stringify({ type: "turn_context", payload: { cwd: "/resumed" } })}\n`,
    )
    chmodSync(file, 0o000)
    try {
      expect(await latestTurnCwd(file)).toBeUndefined()
      expect(await latestTurnCwd(root)).toBeUndefined()
    } finally {
      chmodSync(file, 0o600)
    }
    expect(await latestTurnCwd(file)).toBe("/resumed")
  })
})

describe("latestTurnCwd on a long turn", () => {
  const root = temporaryDirectory("codex-turn-cwd-long")

  test("finds the newest turn however much was written after it", async () => {
    const file = join(root, "rollout.jsonl")
    const turn = JSON.stringify({ payload: { cwd: "/deep", model: "m" }, type: "turn_context" })
    const filler = JSON.stringify({ payload: { text: "y".repeat(1000) }, type: "event_msg" })
    writeFileSync(file, `${turn}\n${Array.from({ length: 2000 }, () => filler).join("\n")}\n`)
    expect(await latestTurnCwd(file)).toBe("/deep")
  })

  test("finds a turn whose line is longer than one read", async () => {
    const file = join(root, "long-line.jsonl")
    const turn = JSON.stringify({
      payload: { cwd: "/long", model: "m", summary: "z".repeat(600 * 1024) },
      type: "turn_context",
    })
    writeFileSync(file, `${turn}\n${JSON.stringify({ type: "event_msg" })}\n`)
    expect(await latestTurnCwd(file)).toBe("/long")
  })
})

describe("findTranscript", () => {
  const home = temporaryDirectory("codex-find-transcript")

  test("finds a thread's transcript under the Codex home, and nothing for another thread", async () => {
    const day = join(home, "sessions", "2026", "11", "18")
    mkdirSync(day, { recursive: true })
    const file = join(day, "rollout-2026-11-18T04-44-41-01a1ecf8-823b-78b3.jsonl")
    writeFileSync(file, "")
    expect(await findTranscript(home, "01a1ecf8-823b-78b3")).toBe(file)
    expect(await findTranscript(home, "01a1ffff-0000-0000")).toBeNull()
    expect(await findTranscript(home, "../escape")).toBeNull()
  })
})
