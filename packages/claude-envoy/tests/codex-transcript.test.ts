import { describe, expect, test } from "bun:test"
import { appendFileSync, mkdirSync, readFileSync, writeFileSync } from "node:fs"
import { join } from "node:path"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import { spilledEnding } from "../src/codex/codex-cli"
import { inboxContext } from "../src/codex/codex-inbox"
import {
  type CodexTranscriptEvent,
  findTranscript,
  followTranscript,
  latestTurnCwd,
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
  test("reads a real Codex transcript into turns, paths, settings, context, messages and one tool call", () => {
    const events = eventsOf(FIXTURE)
    expect(events.map((event) => event.kind)).toEqual([
      "paths",
      "turn-started",
      "event",
      "event",
      "event",
      "event",
      "paths",
      "settings",
      "event",
      "user",
      "event",
      "assistant",
      "turn-ended",
      "turn-started",
      "paths",
      "settings",
      "user",
      "tool-call",
      "event",
      "tool-result",
      "assistant",
      "turn-ended",
    ])
    const settings = events.find((event) => event.kind === "settings")
    const user = events.find((event) => event.kind === "user")
    const assistant = events.find((event) => event.kind === "assistant")
    expect(settings).toMatchObject({ effort: null, kind: "settings", model: "standin-model" })
    expect(user).toMatchObject({ kind: "user", text: "2" })
    expect(assistant).toMatchObject({ id: "msg_18", kind: "assistant", text: "ECHO: 2" })
    const call = events.find((event) => event.kind === "tool-call")
    expect(call).toEqual({
      arguments: '{"cmd":"echo step"}',
      at: Date.parse("2026-11-13T23:59:18.668Z"),
      callId: "call_20",
      id: "fc_20",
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

  // The reader runs in the session's Envoy server over each line of the rollout, live and again
  // at each replay, so it reads a line in time that grows with the line's length and no faster.
  // Each line below is a context item or a person's message of Codex's shape that holds what
  // would make a pattern try many readings of it.
  const contextLine = (
    role: "developer" | "user",
    words: string,
    kinds?: readonly string[],
  ): string =>
    JSON.stringify({
      payload: {
        content: [{ text: words, type: "input_text" }],
        id: "long",
        ...(kinds === undefined
          ? {}
          : { internal_chat_message_metadata_passthrough: { content_item_kinds: kinds } }),
        role,
        type: "message",
      },
      timestamp: "2026-11-14T00:00:00.000Z",
      type: "response_item",
    })
  const at = Date.parse("2026-11-14T00:00:00.000Z")

  test("a hook prompt of 1,000,040 characters whose run id never closes is read within 1,000 ms", () => {
    const words = `<hook_prompt hook_run_id="${"a".repeat(1_000_000)}</hook_prompt>`
    expect(words).toHaveLength(1_000_040)
    const line = contextLine("user", words)
    const started = performance.now()
    const events = transcriptEvents(line)
    const took = performance.now() - started

    expect(events).toEqual([])
    expect(took).toBeLessThan(1_000)
  })

  test("an environment item of 1,020,043 characters that opens 60,000 workspace roots and closes none is read within 1,000 ms", () => {
    const words = `<environment_context>${"<workspace_roots>".repeat(60_000)}</environment_context>`
    expect(words).toHaveLength(1_020_043)
    const line = contextLine("user", words)
    const started = performance.now()
    const events = transcriptEvents(line)
    const took = performance.now() - started

    expect(events).toEqual([
      { at, content: words, id: "long", kind: "event", origin: "Codex environment" },
    ])
    expect(took).toBeLessThan(1_000)
  })

  test("an internal context item of 1,000,063 characters whose source runs 1,000,000 characters is read within 1,000 ms", () => {
    const words = `<codex_internal_context source="${"a".repeat(1_000_000)}">goal</codex_internal_context>`
    expect(words).toHaveLength(1_000_063)
    const line = contextLine("user", words)
    const started = performance.now()
    const events = transcriptEvents(line)
    const took = performance.now() - started

    expect(events).toEqual([
      { at, content: words, id: "long", kind: "event", origin: "Codex context" },
    ])
    expect(took).toBeLessThan(1_000)
  })

  test("an external context item of 1,000,010 characters whose name never closes is read within 1,000 ms", () => {
    const words = `<external_${"a".repeat(1_000_000)}`
    expect(words).toHaveLength(1_000_010)
    const line = contextLine("user", words)
    const started = performance.now()
    const events = transcriptEvents(line)
    const took = performance.now() - started

    expect(events).toEqual([])
    expect(took).toBeLessThan(1_000)
  })

  test("an external context item of 1,000,031 characters is read within 1,000 ms", () => {
    const words = `<external_tool>${"a".repeat(1_000_000)}</external_tool>`
    expect(words).toHaveLength(1_000_031)
    const line = contextLine("user", words)
    const started = performance.now()
    const events = transcriptEvents(line)
    const took = performance.now() - started

    expect(events).toEqual([
      { at, content: words, id: "long", kind: "event", origin: "Codex context" },
    ])
    expect(took).toBeLessThan(1_000)
  })

  test("a person's message of 1,000,005 characters that opens 10,000 spill lines and ends none is read within 1,000 ms", () => {
    const opened = spilledEnding(1, "a".repeat(45)).slice(0, -".]".length)
    const words = `hello${opened.repeat(10_000)}`
    expect(words).toHaveLength(1_000_005)
    const line = JSON.stringify({
      payload: {
        item: { content: [{ text: words, type: "text" }], id: "long", type: "UserMessage" },
        type: "item_completed",
      },
      timestamp: "2026-11-14T00:00:00.000Z",
      type: "event_msg",
    })
    const started = performance.now()
    const events = transcriptEvents(line)
    const took = performance.now() - started

    expect(events).toEqual([
      { at, attachments: [], id: "long", kind: "user", text: words, texts: [words] },
    ])
    expect(took).toBeLessThan(1_000)
  })

  test("a permissions item of 1,000,079 characters whose list of 200,000 writable roots never ends is read within 1,000 ms", () => {
    const words = `<permissions instructions>\n The writable roots are ${"`a`, ".repeat(200_000)}\n</permissions instructions>`
    expect(words).toHaveLength(1_000_079)
    const line = contextLine("developer", words, ["permissions.instructions"])
    const started = performance.now()
    const events = transcriptEvents(line)
    const took = performance.now() - started

    expect(events).toEqual([
      { at, content: words, id: "long", kind: "event", origin: "Codex instructions" },
    ])
    expect(took).toBeLessThan(1_000)
  })

  // A sentence of writable roots can open inside a root of an earlier one whose list never ends:
  // the first sentence whose list ends is the one whose roots the item names.
  test("a sentence of writable roots that opens inside a root of an earlier one names its own roots", () => {
    const words =
      "<permissions instructions>\n The writable roots are `x`, ` The writable roots are `y`.\n</permissions instructions>"
    const line = contextLine("developer", words, ["permissions.instructions"])

    expect(transcriptEvents(line)).toEqual([
      { at, content: words, id: "long", kind: "event", origin: "Codex instructions", paths: ["y"] },
    ])
  })

  // A hook prompt's open tag, an internal context item's and an external context item's are read
  // forward once, as Codex's own matchers in core/src/context/contextual_user_message.rs
  // (0.154.0) read them.
  test.each([
    ["a hook prompt", '<hook_prompt hook_run_id="hook-1">Retry</hook_prompt>', "Codex hook prompt"],
    [
      "a hook prompt whose tag and run id hold other whitespace",
      '<hook_prompt\n\thook_run_id=" hook 1 "></hook_prompt>',
      "Codex hook prompt",
    ],
    [
      "a hook prompt whose run id is only whitespace",
      '<hook_prompt hook_run_id=" \u00a0 ">Retry</hook_prompt>',
      undefined,
    ],
    ["a hook prompt with no run id", '<hook_prompt hook_run_id="">Retry</hook_prompt>', undefined],
    [
      "a hook prompt with no whitespace before its run id",
      '<hook_prompthook_run_id="hook-1">Retry</hook_prompt>',
      undefined,
    ],
    [
      "a hook prompt whose open tag goes on after its run id",
      '<hook_prompt hook_run_id="hook-1" >Retry</hook_prompt>',
      undefined,
    ],
    [
      "a hook prompt with words after its close tag",
      '<hook_prompt hook_run_id="hook-1">Retry</hook_prompt> and more',
      undefined,
    ],
    [
      "an internal context item whose source holds a digit and `_`",
      '<codex_internal_context source="goal_2">goal</codex_internal_context>',
      "Codex context",
    ],
    [
      "an empty internal context item",
      '<codex_internal_context source="goal"></codex_internal_context>',
      "Codex context",
    ],
    [
      "an internal context item whose source holds a capital",
      '<codex_internal_context source="Goal">goal</codex_internal_context>',
      undefined,
    ],
    [
      "an internal context item whose source starts with a digit",
      '<codex_internal_context source="2goal">goal</codex_internal_context>',
      undefined,
    ],
    [
      "an internal context item with no source",
      '<codex_internal_context source="">goal</codex_internal_context>',
      undefined,
    ],
    [
      "an internal context item whose source holds `-`",
      '<codex_internal_context source="goal-2">goal</codex_internal_context>',
      undefined,
    ],
    ["an external context item", "<external_tool>output</external_tool>", "Codex context"],
    [
      "an external context item whose name holds a line break",
      "<external_a\nb>output</external_a\nb>",
      "Codex context",
    ],
    [
      "an external context item with an empty name",
      "<external_>output</external_>",
      "Codex context",
    ],
    ["an external context open tag of no name with no close tag", "<external_>", undefined],
    [
      "an external context item whose close tag names another item",
      "<external_tool>output</external_other>",
      undefined,
    ],
  ] as const)("%s is read as Codex's own matchers read it", (_label, words, origin) => {
    expect(transcriptEvents(contextLine("user", words))).toEqual(
      origin === undefined ? [] : [{ at, content: words, id: "long", kind: "event", origin }],
    )
  })

  test("a person's message a hook delivered, cut at 100,000 card-like lines, is read whole within 1,000 ms", () => {
    const words = `hello${"\n\nenvoy:\n x".repeat(100_000)}`
    const line = contextLine(
      "developer",
      inboxContext([{ content: words, dispatchMessageId: "m1" }]),
    )
    const started = performance.now()
    const events = transcriptEvents(line)
    const took = performance.now() - started

    expect(events).toEqual([
      { at, dispatchMessageId: "m1", id: "long:0", kind: "user", text: words },
    ])
    expect(took).toBeLessThan(1_000)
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
      const caughtUp = Promise.withResolvers<void>()
      follower.onCaughtUp(caughtUp.resolve)
      await caughtUp.promise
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
    const caughtUp = Promise.withResolvers<void>()
    follower.onCaughtUp(caughtUp.resolve)
    await caughtUp.promise
    follower.stop()
    appendFileSync(path, '{"b":2}\n')
    await Bun.sleep(80)
    expect(lines).toEqual(['{"a":1}'])
  })

  test("cancels readiness observers without affecting a later read or other observers", async () => {
    const path = join(directory, "cancelled-readiness.jsonl")
    const events: string[] = []
    const follower = followTranscript(path, (line) => events.push(line), { pollMs: 20 })
    try {
      const cancel = follower.onCaughtUp(() => events.push("cancelled"))
      follower.onCaughtUp(() => events.push("ready"))
      cancel()
      cancel()
      expect(follower.caughtUp).toBe(false)
      expect(events).toEqual([])

      writeFileSync(path, "first\nsecond\n")
      const caughtUp = Promise.withResolvers<void>()
      follower.onCaughtUp(caughtUp.resolve)
      await caughtUp.promise
      expect(events).toEqual(["first", "second", "ready"])
      expect(follower.caughtUp).toBe(true)

      const cancelReady = follower.onCaughtUp(() => events.push("already ready"))
      expect(events).toEqual(["first", "second", "ready", "already ready"])
      cancelReady()
      follower.stop()
      expect(events).toEqual(["first", "second", "ready", "already ready"])
    } finally {
      follower.stop()
    }
  })

  test("releases pending readiness observers once when stopped before the file exists", () => {
    const events: string[] = []
    const follower = followTranscript(join(directory, "stopped-before-readiness.jsonl"), (line) =>
      events.push(line),
    )
    const cancel = follower.onCaughtUp(() => events.push("cancelled"))
    follower.onCaughtUp(() => events.push("stopped"))
    cancel()
    follower.stop()
    follower.stop()
    expect(events).toEqual(["stopped"])
    follower.onCaughtUp(() => events.push("already stopped"))
    expect(events).toEqual(["stopped", "already stopped"])
  })

  test("stopping during replay releases readiness observers and skips the remaining lines", async () => {
    const path = join(directory, "stopped-during-read.jsonl")
    writeFileSync(path, "first\nsecond\n")
    const lines: string[] = []
    const follower = followTranscript(path, (line) => {
      lines.push(line)
      follower.stop()
    })
    try {
      const caughtUp = Promise.withResolvers<void>()
      follower.onCaughtUp(caughtUp.resolve)
      await caughtUp.promise
      expect(lines).toEqual(["first"])
    } finally {
      follower.stop()
    }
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
