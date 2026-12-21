import { afterEach, describe, expect, jest, spyOn, test } from "bun:test"
import {
  appendFileSync,
  closeSync,
  mkdirSync,
  openSync,
  readFileSync,
  rmSync,
  writeFileSync,
  writeSync,
} from "node:fs"
import { type FileHandle, open } from "node:fs/promises"
import { join } from "node:path"
import type { AgentStreamFrame } from "@legion/contracts"
import { AgentStreamPublisher } from "@legion/pi-shared/agent-stream"
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock"
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories"
import { settled, until } from "@legion/test-fixtures/wait"
import {
  type CodexInboxItem,
  codexInboxDirectory,
  inboxContext,
  inboxDeliveries,
  putInbox,
  recordFollowing,
  recordQueued,
  startContext,
  takeInbox,
} from "../src/codex/codex-inbox"
import { codexRow } from "../src/codex/codex-rows"
import { fitArgument, spilledEnding } from "../src/codex/codex-spill"
import {
  type CodexTranscriptEvent,
  findTranscript,
  followTranscript,
  latestTurnCwd,
  transcriptReader,
} from "../src/codex/codex-transcript"

/** A transcript Codex CLI 0.154.0 wrote for a session of two turns, the second running one shell
 *  command, with long instruction text cut and the scratch paths replaced. */
const FIXTURE = join(import.meta.dir, "fixtures", "codex", "rollout-0.154.0.jsonl")

const directory = temporaryDirectory("codex-transcript")

function eventsOf(path: string): CodexTranscriptEvent[] {
  const read = transcriptReader()
  return readFileSync(path, "utf8")
    .split("\n")
    .filter((line) => line !== "")
    .flatMap((line) => read(line))
}

/** The events of one line read alone, by a reader that has read no `session_meta` and whose
 *  session's inbox delivered nothing. */
function transcriptEvents(raw: string): CodexTranscriptEvent[] {
  return transcriptReader()(raw)
}

/** The session every inbox here belongs to. */
const SESSION = "session-1"

/** The events `read` reads of `lines`, read in order as one rollout, each line with the byte of
 *  that rollout it starts at, as the session's follower and a page of earlier turns hand it on. */
function rolloutEvents(
  read: (raw: string, start?: number) => CodexTranscriptEvent[],
  lines: readonly string[],
): CodexTranscriptEvent[] {
  let start = 0
  return lines.flatMap((line) => {
    const events = read(line, start)
    start += Buffer.byteLength(line) + 1
    return events
  })
}

/** The headings a row shows under where no record of the plugin's names its sender. */
const QUEUED_SENDER_NOT_RECORDED =
  "sender not recorded: a person, another session, Dispatch or a notice"
const HOOK_SENDERS_NOT_RECORDED =
  "senders not recorded: a hook, a person, another session, Dispatch or a notice"
const DEVELOPER_SENDERS_NOT_RECORDED =
  "senders not recorded: Codex, a hook, a person, another session, Dispatch or a notice"

describe("transcriptReader", () => {
  test("reads a real Codex transcript into turns, paths, settings, context, messages and one tool call with its record", () => {
    const events = eventsOf(FIXTURE)
    expect(events.map((event) => event.kind)).toEqual([
      "paths",
      "history",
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
      "tool-item",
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
    // The record Codex completed for the call: the command it ran, where, its own output, its
    // exit code and its times, from the record's structured fields.
    expect(events.find((event) => event.kind === "tool-item")).toEqual({
      at: Date.parse("2026-11-13T23:59:18.724Z"),
      id: "call_20",
      item: {
        command: "echo step",
        cwd: "/work",
        endedAt: 1_794_614_358_724,
        exitCode: 0,
        output: "step\n",
        startedAt: 1_794_614_358_724,
        status: "completed",
        type: "command",
      },
      kind: "tool-item",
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
      {
        aborted: true,
        at: Date.parse("2026-11-14T00:00:00.000Z"),
        kind: "turn-ended",
        turnId: "t1",
      },
    ])
  })

  // Codex keeps a failed turn's error only in the record of the turn's end (core/src/tasks/
  // mod.rs:1047-1080 at rust-v0.171.0); the `error` event it sends live never enters the rollout
  // (rollout/src/policy.rs:161-162). The words are those of Codex's own test of a turn that failed
  // on a model at capacity (app-server-protocol/src/protocol/thread_history.rs:5461-5463).
  const MODEL_ERROR = "Selected model is at capacity. Please try a different model."
  const turnEnd = (payload: object): string =>
    JSON.stringify({
      ordinal: 7,
      payload: { turn_id: "t1", ...payload },
      timestamp: "2026-11-14T00:00:00.000Z",
      type: "event_msg",
    })
  const endedAt = Date.parse("2026-11-14T00:00:00.000Z")

  test("a turn that completed with an error shows Codex's event with the error's words, then ends the turn", () => {
    const line = turnEnd({
      error: { codex_error_info: "server_overloaded", message: MODEL_ERROR },
      last_agent_message: null,
      type: "task_complete",
    })
    expect(transcriptEvents(line)).toEqual([
      { at: endedAt, content: MODEL_ERROR, id: "codex-line-7", kind: "event", origin: "Codex" },
      { at: endedAt, failure: MODEL_ERROR, kind: "turn-ended", turnId: "t1" },
    ])
  })

  // A stop for any reason but a person's interrupt shows Codex's event, with the error a stop may
  // carry (protocol/src/protocol.rs:4695-4698 at rust-v0.171.0), else its reason; a budget stop
  // with none shows the words Codex's terminal draws for it as an error line
  // (tui/src/chatwidget/input_restore.rs:469-472). Only a stop Codex reads as its agent erring
  // fails the turn (core/src/agent/status.rs:13-19): a budget stop does not.
  const stops = [
    ["replaced", undefined, "replaced", "replaced"],
    ["review_ended", { message: MODEL_ERROR }, MODEL_ERROR, MODEL_ERROR],
    ["budget_limited", undefined, "Goal budget reached - the turn was stopped.", undefined],
    ["budget_limited", { message: MODEL_ERROR }, MODEL_ERROR, undefined],
    ["interrupted", { message: MODEL_ERROR }, undefined, undefined],
  ] as const
  test.each(stops)(
    "a turn Codex stopped as %s with error %p shows Codex's event with %p before its end, which reads as failed with %p",
    (reason, error, words, failure) => {
      const line = turnEnd({ reason, type: "turn_aborted", ...(error && { error }) })
      const end: Extract<CodexTranscriptEvent, { kind: "turn-ended" }> = {
        aborted: true,
        at: endedAt,
        kind: "turn-ended",
        turnId: "t1",
        ...(failure !== undefined && { failure }),
      }
      expect(transcriptEvents(line)).toEqual(
        words === undefined
          ? [end]
          : [
              { at: endedAt, content: words, id: "codex-line-7", kind: "event", origin: "Codex" },
              end,
            ],
      )
    },
  )

  // Codex writes a subagent's notice to its parent as JSON between its tags, naming the subagent
  // by its place in the tree of agents where it has one, else by its thread
  // (core/src/context/subagent_notification.rs:37-47, core/src/agent/control/spawn.rs:1038-1048
  // at rust-v0.171.0). The notices of two recorded sessions, one of each: words alone name none.
  test("a subagent's notice names the subagent its JSON body names, and words that only look like one name none", () => {
    for (const [file, id, agentPath] of [
      [
        "rollout-0.171.0-interrupt.jsonl",
        "msg_01a29085-c8d1-7840-9e12-b09eda012d3a",
        "01a29061-1b0b-7261-9ec5-bbe9416a28b4",
      ],
      ["rollout-kinds.jsonl", '"id":"subagent"', "explorer"],
    ] as const) {
      const notice = readFileSync(join(import.meta.dir, "fixtures", "codex", file), "utf8")
        .split("\n")
        .filter((line) => line.includes(id))
        .flatMap((line) => transcriptEvents(line))
      expect(notice).toEqual([
        expect.objectContaining({ agentPath, kind: "event", origin: "Codex agent message" }),
      ])
    }
    for (const text of [
      "<subagent_notification>\nthe agent explorer finished\n</subagent_notification>",
      '<subagent_notification>\n{"status":"completed"}\n</subagent_notification>',
    ]) {
      const line = JSON.stringify({
        payload: {
          content: [{ text, type: "input_text" }],
          id: "typed",
          internal_chat_message_metadata_passthrough: {
            content_item_kinds: ["multi_agent.subagent_notification"],
          },
          role: "user",
          type: "message",
        },
        timestamp: "2026-11-14T00:00:00.000Z",
        type: "response_item",
      })
      expect(transcriptEvents(line)).toEqual([
        expect.not.objectContaining({ agentPath: expect.anything() }),
      ])
    }
  })

  test("a line that is not JSON, or a kind it does not use, yields nothing", () => {
    expect(transcriptEvents("{not json")).toEqual([])
    expect(transcriptEvents(JSON.stringify({ payload: {}, type: "world_state" }))).toEqual([])
    expect(transcriptEvents(JSON.stringify({ type: "event_msg" }))).toEqual([])
  })

  // Every process that reads the rollout, live, after a restart or for a history page, gives the
  // line the same time, so its row takes the place just after the row before it in each.
  test("a line with no timestamp of its own is read at the epoch, never at the reader's clock", () => {
    const line = JSON.stringify({
      payload: { reason: "interrupted", turn_id: "t1", type: "turn_aborted" },
      type: "event_msg",
    })
    expect(transcriptEvents(line)).toEqual([
      { aborted: true, at: 0, kind: "turn-ended", turnId: "t1" },
    ])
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

  // A UserMessage's words are looked up once, by their digest, in what the session's inbox kept
  // of what `codex queue` was handed. The inbox kept these words as a text `fitArgument` cut, so
  // the reader looks for the line naming the file that holds all of it, which they never end with.
  test("a person's message of 1,000,005 characters that opens 10,000 spill lines and ends none is read within 1,000 ms", () => {
    const opened = spilledEnding(1, "a".repeat(45)).slice(0, -".]".length)
    const words = `hello${opened.repeat(10_000)}`
    expect(words).toHaveLength(1_000_005)
    const line = JSON.stringify({
      payload: {
        item: {
          client_id: queueClientId(QUEUED_AT + 40),
          content: [{ text: words, type: "text" }],
          id: "long",
          type: "UserMessage",
        },
        type: "item_completed",
      },
      timestamp: "2026-11-14T00:00:00.000Z",
      type: "event_msg",
    })
    const state = join(directory, "long-cut")
    recordQueued(codexInboxDirectory(state, SESSION), queueClientId(QUEUED_AT + 40), words, {
      content: "the whole message",
      dispatchMessageId: "long-send",
    })
    const read = transcriptReader(inboxDeliveries(state, SESSION))
    const started = performance.now()
    const events = read(line, 0)
    const took = performance.now() - started

    expect(events).toEqual([
      {
        at,
        attachments: [],
        dispatchMessageId: "long-send",
        id: "long",
        kind: "user",
        text: words,
        texts: [words],
      },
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

  // A person's words can hold every line the hook writes between two messages: the context is
  // read by its digest against what the inbox kept, and never cut at those lines.
  const longWords = `hello${"\n\nenvoy:\n x\n\nA person wrote to you from Dispatch (message typed):\n".repeat(20_000)}`

  test("a person's message of 1,320,005 characters a hook delivered, holding 20,000 card and item lines, is one row read within 1,000 ms", async () => {
    expect(longWords).toHaveLength(1_320_005)
    const state = join(directory, "long-hook")
    const line = contextLine(
      "developer",
      await hookContext(codexInboxDirectory(state, SESSION), [
        { content: longWords, dispatchMessageId: "m1" },
      ]),
      ["hooks.additional_context"],
    )
    const read = transcriptReader(inboxDeliveries(state, SESSION))
    const started = performance.now()
    const events = read(line, 0)
    const took = performance.now() - started

    expect(events).toEqual([
      { at, dispatchMessageId: "m1", id: "long:0", kind: "user", text: longWords },
    ])
    expect(took).toBeLessThan(1_000)
  })

  test("a hook context of 1,320,142 characters the session's inbox kept no record of is one row of the hook's, read within 1,000 ms", () => {
    const context = inboxContext([{ content: longWords, dispatchMessageId: "m1" }])
    expect(context).toHaveLength(1_320_142)
    const line = contextLine("developer", context, ["hooks.additional_context"])
    const read = transcriptReader(inboxDeliveries(join(directory, "no-deliveries"), SESSION))
    const started = performance.now()
    const events = read(line, 0)
    const took = performance.now() - started

    expect(events).toEqual([
      { at, content: context, id: "long", kind: "event", origin: HOOK_SENDERS_NOT_RECORDED },
    ])
    expect(took).toBeLessThan(1_000)
  })
})

/** The rollout a test's hook is handed for the session of the inbox `directory`
 *  (`transcript_path`): none is written, so a record binds to its first byte. */
function rolloutOf(directory: string): string {
  return join(directory, "rollout.jsonl")
}

/** The text of the hook context that took `items` out of the inbox `directory`, as the
 *  `PostToolUse` hook takes them (`takeInbox`), which keeps what the context delivered. */
async function hookContext(directory: string, items: readonly CodexInboxItem[]): Promise<string> {
  for (const item of items) await putInbox(directory, item)
  return inboxContext(
    (await takeInbox(directory, "hook", undefined, false, rolloutOf(directory))).map(
      ({ item }) => item,
    ),
  )
}

/** When the plugin started handing `codex queue` a message in the tests that queue one. */
const QUEUED_AT = 1_794_614_400_000

/** A version-7 client id made at `ms`, as `codex queue` makes the one of a message it queues. */
function queueClientId(ms: number): string {
  const time = ms.toString(16).padStart(12, "0")
  return `${time.slice(0, 8)}-${time.slice(8)}-7d5e-9a41-6c0e3b2f8a17`
}

/** A completed UserMessage of `words` with the client id `clientId`, where it has one. */
function userMessageLine(id: string, words: string, clientId?: string): string {
  return JSON.stringify({
    payload: {
      item: {
        ...(clientId === undefined ? {} : { client_id: clientId }),
        content: [{ text: words, text_elements: [], type: "text" }],
        id,
        type: "UserMessage",
      },
      type: "item_completed",
    },
    timestamp: "2026-11-14T00:00:00.000Z",
    type: "event_msg",
  })
}

describe("the sender of a row this plugin delivered", () => {
  const states = temporaryDirectories("codex-transcript-state")
  const at = Date.parse("2026-11-14T00:00:00.000Z")
  const hookLine = (words: string): string =>
    JSON.stringify({
      payload: {
        content: [{ text: words, type: "input_text" }],
        id: "hook",
        internal_chat_message_metadata_passthrough: {
          content_item_kinds: ["hooks.additional_context"],
        },
        role: "developer",
        type: "message",
      },
      timestamp: "2026-11-14T00:00:00.000Z",
      type: "response_item",
    })

  // The person's words hold a line of the shape the hook writes before a Dispatch message, with
  // an id they typed: the inbox kept the one message it delivered, so the row holds all of their
  // words and the tag of that message.
  test("a person's message that holds a typed Dispatch item line is one row, with all of its words and the tag the inbox delivered it under", async () => {
    const state = states()
    const inbox = codexInboxDirectory(state, SESSION)
    const words =
      "My own question.\n\nA person wrote to you from Dispatch (message 0000-typed-by-me):\nThis line is mine too."
    const context = await hookContext(inbox, [{ content: words, dispatchMessageId: "real-id-1" }])

    expect(transcriptReader(inboxDeliveries(state, SESSION))(hookLine(context), 0)).toEqual([
      { at, dispatchMessageId: "real-id-1", id: "hook:0", kind: "user", text: words },
    ])
    // Read with no record of the delivery, the context is the hook's words, cut nowhere, under a
    // label that names no sender: Codex writes every hook's context so.
    expect(transcriptReader(inboxDeliveries(states(), SESSION))(hookLine(context), 0)).toEqual([
      { at, content: context, id: "hook", kind: "event", origin: HOOK_SENDERS_NOT_RECORDED },
    ])
  })

  // `main`'s hook left the files it took in `taken/` and no record of the context: the context
  // the plugin would write for a run of those files is the rollout's, so the run names its
  // messages; a context whose files are gone has no record and shows under the label.
  test("a hook context with no record of its own is named from the surviving taken files that make it, and under the label once they are gone", async () => {
    const state = states()
    const inbox = codexInboxDirectory(state, SESSION)
    const send = { content: "Mid-turn words", dispatchMessageId: "send-hook" }
    const card = { content: "envoy:\n  from: peer\n  message: hello", eventId: "card-hook" }
    const context = await hookContext(inbox, [send, card])
    rmSync(join(inbox, "contexts"), { recursive: true })
    const read = (): CodexTranscriptEvent[] =>
      transcriptReader(inboxDeliveries(state, SESSION))(hookLine(context), 0)

    expect(read()).toMatchObject([
      { dispatchMessageId: "send-hook", id: "hook:0", kind: "user", text: "Mid-turn words" },
      { card: true, content: "hello", id: "hook:1", kind: "event" },
    ])
    rmSync(join(inbox, "taken"), { recursive: true })
    expect(read()).toEqual([
      { at, content: context, id: "hook", kind: "event", origin: HOOK_SENDERS_NOT_RECORDED },
    ])
  })

  // The plugin's SessionStart hooks record each context they write, the rest of one past Codex's
  // cap included, which reaches the session as a later line: each shows as the plugin's hook's.
  test("the plugin's SessionStart contexts, and the later line that carries the rest of one, show as its hook's", async () => {
    const state = states()
    const inbox = codexInboxDirectory(state, SESSION)
    const short = "This Codex session reaches Dispatch through the `dispatch` tool."
    expect(await startContext(inbox, short, rolloutOf(inbox))).toBe(short)
    const long = Array.from({ length: 2_000 }, (_, index) => `- ask ${index}`).join("\n")
    const start = await startContext(inbox, long, rolloutOf(inbox))
    const [rest] = await takeInbox(inbox, "server")
    if (rest === undefined) throw new Error("no later line holds the rest")
    const restId = queueClientId(QUEUED_AT + 40)
    recordQueued(inbox, restId, rest.item.content, rest.item)

    expect(
      rolloutEvents(transcriptReader(inboxDeliveries(state, SESSION)), [
        hookLine(short),
        hookLine(start),
        userMessageLine("rest", rest.item.content, restId),
      ]),
    ).toEqual([
      { at, content: short, id: "hook", kind: "event", origin: "Codex hook" },
      { at, content: start, id: "hook", kind: "event", origin: "Codex hook" },
      { at, content: rest.item.content, id: "rest", kind: "event", origin: "Codex hook" },
    ])
  })

  // A record names only the context it was written for: the first of its words at or after the
  // byte the rollout ended at when the hook wrote it. An older plugin's context of the same words,
  // earlier in the rollout, keeps no record of this plugin's.
  test("a context of the same words as one this plugin's hook recorded, written before the record, shows under the label", async () => {
    const state = states()
    const inbox = codexInboxDirectory(state, SESSION)
    const rollout = join(states(), "rollout.jsonl")
    const short = "This Codex session reaches Dispatch through the `dispatch` tool."
    const card = { content: "envoy:\n  from: peer\n  message: hello", eventId: "card-hook" }
    const older = [hookLine(short), hookLine(inboxContext([card]))].join("\n")
    writeFileSync(rollout, `${older}\n`)
    const after = Buffer.byteLength(older) + 1
    expect(await startContext(inbox, short, rollout)).toBe(short)
    await putInbox(inbox, card)
    const context = inboxContext(
      (await takeInbox(inbox, "hook", undefined, false, rollout)).map(({ item }) => item),
    )
    rmSync(join(inbox, "taken"), { recursive: true })
    const read = transcriptReader(inboxDeliveries(state, SESSION))

    expect(read(hookLine(short), 0)).toEqual([
      { at, content: short, id: "hook", kind: "event", origin: HOOK_SENDERS_NOT_RECORDED },
    ])
    expect(read(hookLine(context), Buffer.byteLength(hookLine(short)) + 1)).toEqual([
      { at, content: context, id: "hook", kind: "event", origin: HOOK_SENDERS_NOT_RECORDED },
    ])
    expect(read(hookLine(short), after)).toEqual([
      { at, content: short, id: "hook", kind: "event", origin: "Codex hook" },
    ])
    expect(read(hookLine(context), after + Buffer.byteLength(hookLine(short)) + 1)).toMatchObject([
      { card: true, content: "hello", id: "hook:0", kind: "event" },
    ])
    // Each record names one context: a later one of the same words keeps none.
    const later = after + 2 * (Buffer.byteLength(hookLine(short)) + 1)
    expect(read(hookLine(short), later)).toEqual([
      { at, content: short, id: "hook", kind: "event", origin: HOOK_SENDERS_NOT_RECORDED },
    ])
    // A history page reads a line again, and gets the answer the live view got.
    expect(read(hookLine(short), after)).toEqual([
      { at, content: short, id: "hook", kind: "event", origin: "Codex hook" },
    ])
  })

  // A hook handed no rollout (`transcript_path` null, as for an ephemeral thread) has nothing to
  // bind its record to, so it keeps none, and the context still goes out.
  test("a context whose hook was handed no rollout keeps no record, and shows under the label", async () => {
    const state = states()
    const inbox = codexInboxDirectory(state, SESSION)
    const short = "This Codex session reaches Dispatch through the `dispatch` tool."
    expect(await startContext(inbox, short)).toBe(short)
    await putInbox(inbox, { content: "Mid-turn words", eventId: "ev" })
    const context = inboxContext((await takeInbox(inbox, "hook")).map(({ item }) => item))
    rmSync(join(inbox, "taken"), { recursive: true })
    const read = transcriptReader(inboxDeliveries(state, SESSION))

    expect(read(hookLine(short), 0)).toEqual([
      { at, content: short, id: "hook", kind: "event", origin: HOOK_SENDERS_NOT_RECORDED },
    ])
    expect(read(hookLine(context), 100)).toEqual([
      { at, content: context, id: "hook", kind: "event", origin: HOOK_SENDERS_NOT_RECORDED },
    ])
  })

  // On a rollout whose items carry no kind, a developer item is Codex's instructions or a hook's
  // context, and only a record of the plugin's tells which.
  test("a developer item of a rollout with no kinds is named by a record of the plugin's, else shows under the label", async () => {
    const state = states()
    const inbox = codexInboxDirectory(state, SESSION)
    const context = await hookContext(inbox, [{ content: "Mid-turn words", eventId: "ev" }])
    const kindless = (words: string): string =>
      JSON.stringify({
        payload: {
          content: [{ text: words, type: "input_text" }],
          id: "kindless",
          role: "developer",
          type: "message",
        },
        timestamp: "2026-11-14T00:00:00.000Z",
        type: "response_item",
      })

    expect(
      rolloutEvents(transcriptReader(inboxDeliveries(state, SESSION)), [
        kindless(context),
        kindless("Use the installed plugins."),
      ]),
    ).toEqual([
      {
        at,
        card: true,
        content: "Mid-turn words",
        id: "kindless:0",
        kind: "event",
        origin: "Envoy message",
      },
      {
        at,
        content: "Use the installed plugins.",
        id: "kindless",
        kind: "event",
        origin: DEVELOPER_SENDERS_NOT_RECORDED,
      },
    ])
  })

  test("a Send the plugin queued keeps its Dispatch tag live and after a restart, by its line's very client id, and the same words typed at the terminal stay untagged", () => {
    const state = states()
    const inbox = codexInboxDirectory(state, SESSION)
    const queued = queueClientId(QUEUED_AT + 40)
    recordQueued(inbox, queued, "Ship it.", {
      content: "Ship it.",
      dispatchMessageId: "send-1",
      eventId: "event-1",
    })
    const lines = [
      userMessageLine("queued", "Ship it.", queued),
      userMessageLine("typed", "Ship it.", "8b73ada1-99dd-4315-9f41-a8da79cae2a5"),
    ]
    const rows = (read: (raw: string, start?: number) => CodexTranscriptEvent[]): unknown[] =>
      rolloutEvents(read, lines).map((event) => [
        event.kind === "user" ? event.id : event.kind,
        event.kind === "user" ? event.dispatchMessageId : undefined,
      ])
    const live = rows(transcriptReader(inboxDeliveries(state, SESSION)))
    expect(live).toEqual([
      ["queued", "send-1"],
      ["typed", undefined],
    ])
    expect(rows(transcriptReader(inboxDeliveries(state, SESSION)))).toEqual(live)
  })

  // A program in the session can read a queued line's client id from the rollout and queue the
  // very same words under it through the app server: the plugin's record names the first line
  // alone, so the copy is not drawn as the person's Send.
  test("a later line under the client id of a Send the plugin queued, in the Send's very words, shows under the label, live, when read again and after a restart", () => {
    const state = states()
    const send = queueClientId(QUEUED_AT + 40)
    recordQueued(codexInboxDirectory(state, SESSION), send, "Ship it.", {
      content: "Ship it.",
      dispatchMessageId: "send-1",
    })
    const lines = [
      userMessageLine("send", "Ship it.", send),
      userMessageLine("copy", "Ship it.", send),
    ]
    const rows: CodexTranscriptEvent[] = [
      {
        at,
        attachments: [],
        dispatchMessageId: "send-1",
        id: "send",
        kind: "user",
        text: "Ship it.",
        texts: ["Ship it."],
      },
      { at, content: "Ship it.", id: "copy", kind: "event", origin: QUEUED_SENDER_NOT_RECORDED },
    ]
    const read = transcriptReader(inboxDeliveries(state, SESSION))

    expect(rolloutEvents(read, lines)).toEqual(rows)
    // A page of earlier turns reads each line again with the same deliveries.
    expect(rolloutEvents(read, lines)).toEqual(rows)
    expect(rolloutEvents(transcriptReader(inboxDeliveries(state, SESSION)), lines)).toEqual(rows)
  })

  // `codex queue` gives its line a version-7 client id, as the plugin does its own. While the
  // plugin follows the session it records every line it queues, so a line no record names was a
  // person's hand-run `codex queue`; written while no record of following covers it, the line
  // may be an older plugin's, and its sender is not recorded.
  test("a hand-run codex queue of a recorded Send's words, just before and just after it, is the person's while the plugin follows the session, and under the label otherwise", () => {
    const state = states()
    const inbox = codexInboxDirectory(state, SESSION)
    const send = queueClientId(QUEUED_AT + 40)
    recordQueued(inbox, send, "Ship it.", { content: "Ship it.", dispatchMessageId: "send-1" })
    const lines = [
      userMessageLine("before", "Ship it.", queueClientId(QUEUED_AT + 20)),
      userMessageLine("send", "Ship it.", send),
      userMessageLine("after", "Ship it.", queueClientId(QUEUED_AT + 60)),
    ]
    const rows = (following: boolean): unknown[] =>
      rolloutEvents(transcriptReader(inboxDeliveries(state, SESSION, () => following)), lines).map(
        (event) =>
          event.kind === "user"
            ? [event.id, event.dispatchMessageId]
            : event.kind === "event"
              ? [event.id, event.origin]
              : [],
      )
    const end = recordFollowing(inbox, "this process", QUEUED_AT)
    expect(rows(true)).toEqual([
      ["before", undefined],
      ["send", "send-1"],
      ["after", undefined],
    ])
    end()
    // The record of following ended long after these lines: they stay the person's.
    expect(rows(false)).toEqual(rows(true))
    const laterState = states()
    const later = codexInboxDirectory(laterState, SESSION)
    recordQueued(later, send, "Ship it.", { content: "Ship it.", dispatchMessageId: "send-1" })
    recordFollowing(later, "a process that has stopped", QUEUED_AT + 1_000)
    expect(
      rolloutEvents(transcriptReader(inboxDeliveries(laterState, SESSION)), lines).map((event) =>
        event.kind === "user"
          ? [event.id, event.dispatchMessageId]
          : event.kind === "event"
            ? [event.id, event.origin]
            : [],
      ),
    ).toEqual([
      ["before", QUEUED_SENDER_NOT_RECORDED],
      ["send", "send-1"],
      ["after", QUEUED_SENDER_NOT_RECORDED],
    ])
  })

  // A rollout `main`'s plugin queued a Send into: a hand-run `codex queue` of the same words W
  // went in first, and only once its turn had ended the Send, whose record holds the rollout's
  // size before the run. Read in the rollout's order, each line with the byte it starts at, the
  // record names the Send and never the earlier line of the same words.
  test("main's record of a queued Send names the Send by its position, and not the earlier hand-run line of the same words", () => {
    const state = join(directory, "main-records")
    mkdirSync(join(state, "turns", "thread-1.queued"), { recursive: true })
    const handRun = userMessageLine("hand-run", "Words W", queueClientId(QUEUED_AT + 10))
    const turnEnded = JSON.stringify({
      payload: { turn_id: "turn-1", type: "task_complete" },
      timestamp: "2026-11-14T00:00:00.000Z",
      type: "event_msg",
    })
    const send = userMessageLine("send", "Words W", queueClientId(QUEUED_AT + 5_000))
    const rollout = [handRun, turnEnded, send]
    const starts = rollout.map((_, index) =>
      rollout.slice(0, index).reduce((bytes, line) => bytes + Buffer.byteLength(line) + 1, 0),
    )
    const afterByte = starts[2] ?? 0
    writeFileSync(
      join(state, "turns", "thread-1.queued", "record.json"),
      JSON.stringify({
        afterByte,
        argument: "Words W",
        order: 0,
        take: { messageId: "send-w", sessionId: "thread-1" },
      }),
    )
    const read = transcriptReader(inboxDeliveries(state, "thread-1"))
    const events = rollout.flatMap((line, index) => read(line, starts[index]))

    expect(events.filter((event) => event.kind === "user" || event.kind === "event")).toEqual([
      { at, content: "Words W", id: "hand-run", kind: "event", origin: QUEUED_SENDER_NOT_RECORDED },
      {
        at,
        attachments: [],
        dispatchMessageId: "send-w",
        id: "send",
        kind: "user",
        take: { messageId: "send-w", sessionId: "thread-1" },
        text: "Words W",
        texts: ["Words W"],
      },
    ])
  })

  // A Dispatch message that arrives as a card - a person's Send whose attempt is spent, another
  // session's message, an issue's - names the message in the card's delivery, never in its words:
  // it is the message's row, tagged with it, its body the card's words and its sender the author
  // the card recorded at delivery, wherever the card came in.
  const sendCard =
    "envoy:\n  from: dispatch\n  dispatch:\n    type: message.created\n    actor:\n      kind: user\n      id: alice\n    payload:\n      body: Ship it."
  const sendTake = { messageId: "send-1", sessionId: "session-1" }
  const sendAsCard: CodexInboxItem = {
    cardDispatchMessageId: "send-1",
    content: sendCard,
    eventId: "event-1",
    take: sendTake,
  }

  test("a Send codex queue was handed as a card is its tagged row, in its words, under its author, with its take", () => {
    const state = states()
    const inbox = codexInboxDirectory(state, SESSION)
    recordQueued(inbox, queueClientId(QUEUED_AT + 40), sendCard, sendAsCard)
    const line = userMessageLine("queued", sendCard, queueClientId(QUEUED_AT + 40))

    expect(transcriptReader(inboxDeliveries(state, SESSION))(line, 0)).toEqual([
      {
        at,
        attachments: [],
        card: { notes: [], sender: "alice" },
        dispatchMessageId: "send-1",
        id: "queued",
        kind: "user",
        take: sendTake,
        text: "Ship it.",
        texts: [sendCard],
      },
    ])
  })

  // The hook records its own take once its context reached Codex, so the row carries none.
  test("a Send the hook delivered as a card is its tagged row, in its words, under its author", async () => {
    const state = states()
    const inbox = codexInboxDirectory(state, SESSION)
    const context = await hookContext(inbox, [sendAsCard])

    expect(transcriptReader(inboxDeliveries(state, SESSION))(hookLine(context), 0)).toEqual([
      {
        at,
        card: { notes: [], sender: "alice" },
        dispatchMessageId: "send-1",
        id: "hook:0",
        kind: "user",
        text: "Ship it.",
      },
    ])
  })

  // Another session's message on an issue, and one the session could not read whole: each is its
  // message's tagged row, the author and issue its sender, the cut words its body and the note
  // that says so a part of its own.
  test.each([
    [
      "another session's message on an issue",
      "envoy:\n  from: architect\n  dispatch:\n    owner: CORE-1\n    type: message.created\n    actor:\n      kind: session\n      id: architect\n      origin:\n        session_title: Architect\n    payload:\n      body: Ship it.",
      { notes: [], sender: "Architect · CORE-1" },
    ],
    [
      "an issue's message",
      "envoy:\n  from: dispatch\n  dispatch:\n    owner: CORE-1\n    type: message.created\n    actor:\n      kind: system\n      id: legion\n    payload:\n      body: Ship it.",
      { notes: [], sender: "legion · CORE-1" },
    ],
    [
      "a person's Send whose body was cut",
      "envoy:\n  from: dispatch\n  dispatch:\n    type: message.created\n    actor:\n      kind: user\n      id: alice\n    payload:\n      body: Ship it.\n  body_note: the body is its first part only",
      { notes: ["body_note: the body is its first part only"], sender: "alice" },
    ],
  ] as const)("a card of %s the hook delivered is its tagged row", async (_, content, card) => {
    const state = states()
    const inbox = codexInboxDirectory(state, SESSION)
    const context = await hookContext(inbox, [{ ...sendAsCard, content }])

    expect(transcriptReader(inboxDeliveries(state, SESSION))(hookLine(context), 0)).toEqual([
      { at, card, dispatchMessageId: "send-1", id: "hook:0", kind: "user", text: "Ship it." },
    ])
  })

  // A card's row hands the publisher the message it delivers whole, never laid out as text blocks
  // for the publisher to read back by position (`HostMessage.delivered`).
  test("a card's row carries its delivered message whole", () => {
    const row = codexRow(
      {
        at: 10,
        card: { notes: ["body_note: edited 2026-09-30T01:00:00Z"], sender: "alice" },
        dispatchMessageId: "send-1",
        id: "carded",
        kind: "user",
        text: "Ship it.",
      },
      10,
      { model: undefined, paths: [] },
    )

    expect(row).toEqual({
      dispatchMessageId: "send-1",
      message: {
        content: [],
        delivered: {
          body: "Ship it.",
          notes: ["body_note: edited 2026-09-30T01:00:00Z"],
          sender: "alice",
        },
        role: "user",
        streamId: "carded",
        timestamp: 10,
      },
    })
  })

  // The row Codex's card becomes is the frame Oh My Pi's and Claude Code's cards become: the
  // heading that names the sender, the body, then each note, tagged and naming the sender. A
  // person's own Dispatch message stays one part under no sender.
  test("a card's row publishes the tagged heading-plus-body frame, and a person's own message one part", () => {
    const frames: AgentStreamFrame[] = []
    const publisher = new AgentStreamPublisher({
      now: () => 1_000,
      publish: (_subject, payload) => void frames.push(JSON.parse(payload) as AgentStreamFrame),
    })
    publisher.noteViewer()
    const context = { model: undefined, paths: [] }
    for (const event of [
      {
        at: 10,
        card: { notes: ["body_note: the body is its first part only"], sender: "alice" },
        dispatchMessageId: "send-1",
        id: "carded",
        kind: "user",
        text: "Ship it.",
      },
      { at: 20, dispatchMessageId: "send-2", id: "typed", kind: "user", text: "Ship it." },
    ] as const) {
      const row = codexRow(event, event.at, context)
      publisher.record("agentstream.s.frames", row.message, false, row.dispatchMessageId)
    }

    expect(frames.flatMap((frame) => (frame.kind === "message" ? [frame.message] : []))).toEqual([
      {
        at: 10,
        dispatchMessageId: "send-1",
        id: "carded",
        parts: [
          { text: "Envoy message from alice:", type: "text" },
          { text: "Ship it.", type: "text" },
          { text: "body_note: the body is its first part only", type: "text" },
        ],
        role: "user",
        sender: "alice",
        streaming: false,
      },
      {
        at: 20,
        dispatchMessageId: "send-2",
        id: "typed",
        parts: [{ text: "Ship it.", type: "text" }],
        role: "user",
        streaming: false,
      },
    ])
  })

  // `codex queue`'s return says only that Codex stored the message: the row Codex wrote for that
  // run is where the session took it, so the row carries the take its delivery was kept with.
  test.each([
    [
      "a person's Dispatch message",
      { content: "Ship it.", dispatchMessageId: "send-1", take: sendTake },
      {
        at,
        attachments: [],
        dispatchMessageId: "send-1",
        id: "queued",
        kind: "user",
        take: sendTake,
        text: "Ship it.",
        texts: ["Ship it."],
      },
    ],
    [
      "an issue's card",
      { content: sendCard, eventId: "event-1", take: sendTake },
      {
        at,
        card: true,
        content: sendCard,
        id: "queued",
        kind: "event",
        origin: "Envoy message from dispatch",
        take: sendTake,
      },
    ],
    [
      "a tagged card that delivers no Dispatch message's words",
      {
        cardDispatchMessageId: "send-1",
        content: "envoy:\n  from: alice\n  message: hi",
        take: sendTake,
      },
      {
        at,
        card: true,
        content: "hi",
        id: "queued",
        kind: "event",
        origin: "Envoy message from alice",
        take: sendTake,
      },
    ],
  ] as const)("%s codex queue was handed carries its take on its row", (_label, item, row) => {
    const state = states()
    const inbox = codexInboxDirectory(state, SESSION)
    recordQueued(inbox, queueClientId(QUEUED_AT + 40), item.content, item)
    const line = userMessageLine("queued", item.content, queueClientId(QUEUED_AT + 40))

    expect(transcriptReader(inboxDeliveries(state, SESSION))(line, 0)).toEqual([row])
  })

  // A card past what `codex queue` takes as one argument goes to it as its start and the line
  // naming the file that holds all of it (`fitArgument`). The inbox's record of that very text
  // names the file, and where the file still holds the whole card the row is read from it: the
  // card's body is then the stored body, which the page can match, and the edit's mark is a note.
  // Where the file is gone the row is the start Codex got and the spill line, with its path hidden.
  describe("a card codex queue was handed past its bound", () => {
    const body = `${"word ".repeat(20_000)}end`
    const longCard = `envoy:\n  from: dispatch\n  dispatch:\n    type: message.created\n    actor:\n      kind: user\n      id: alice\n    payload:\n      body: ${body}\n  body_note: edited 2026-09-30T01:00:00Z`
    const queue = () => {
      const state = states()
      const inbox = codexInboxDirectory(state, SESSION)
      const argument = fitArgument(longCard, join(inbox, "long-messages"))
      const item: CodexInboxItem = { ...sendAsCard, content: longCard }
      recordQueued(inbox, queueClientId(QUEUED_AT + 40), argument, item)
      return { argument, inbox, state }
    }

    test("is its tagged row in the stored body, read whole from the spill file", () => {
      const { argument, state } = queue()
      expect(argument.length).toBeLessThan(longCard.length)
      const line = userMessageLine("queued", argument, queueClientId(QUEUED_AT + 40))

      expect(transcriptReader(inboxDeliveries(state, SESSION))(line, 0)).toEqual([
        {
          at,
          attachments: [],
          card: { notes: ["body_note: edited 2026-09-30T01:00:00Z"], sender: "alice" },
          dispatchMessageId: "send-1",
          id: "queued",
          kind: "user",
          take: sendTake,
          text: body,
          texts: [argument],
        },
      ])
    })

    test("whose spill file is gone is the start Codex got and the spill line, its path hidden", () => {
      const { argument, inbox, state } = queue()
      rmSync(join(inbox, "long-messages"), { recursive: true })
      const line = userMessageLine("queued", argument, queueClientId(QUEUED_AT + 40))

      const [row] = transcriptReader(inboxDeliveries(state, SESSION))(line, 0)
      expect(row?.kind).toBe("user")
      const text = row?.kind === "user" ? row.text : ""
      expect(text.startsWith("word word")).toBe(true)
      expect(text.endsWith(spilledEnding(Buffer.byteLength(longCard), "[local path]"))).toBe(true)
    })
  })

  // A whole realtime delegation block names no sender: Codex submits its own with no client id,
  // and an app-server client, such as `codex exec`, submits its input with none too. Only a client
  // id, which a person's message typed at the terminal or handed to `codex queue` carries, or a
  // delivery this plugin recorded names one.
  const delegation =
    "<realtime_delegation>\n  <input>Answer it.</input>\n  <transcript_delta>user: What changed?</transcript_delta>\n</realtime_delegation>"
  const unrecorded = "sender not recorded: a realtime delegation or an app-server input"
  const sessionMeta = (source: string): string =>
    JSON.stringify({ payload: { cwd: "/w", source }, type: "session_meta" })
  test.each([
    ["of no recorded sender in an interactive session", "cli", undefined, false, unrecorded],
    [
      "a person's, typed at the terminal",
      "cli",
      "8b73ada1-99dd-4315-9f41-a8da79cae2a5",
      false,
      undefined,
    ],
    [
      "a person's, queued by hand while the plugin follows the session",
      "vscode",
      queueClientId(QUEUED_AT),
      true,
      undefined,
    ],
    [
      "of no recorded sender, queued while no record of following covers it",
      "vscode",
      queueClientId(QUEUED_AT),
      false,
      QUEUED_SENDER_NOT_RECORDED,
    ],
    ["of no recorded sender in a session codex exec started", "exec", undefined, false, unrecorded],
    [
      "of no recorded sender where no session_meta was read",
      undefined,
      undefined,
      false,
      unrecorded,
    ],
  ] as const)(
    "a whole realtime delegation block is %s",
    (_label, source, clientId, followed, origin) => {
      const state = states()
      if (followed) {
        recordFollowing(codexInboxDirectory(state, SESSION), "this process", QUEUED_AT - 1_000)
      }
      const read = transcriptReader(inboxDeliveries(state, SESSION, () => followed))
      const events = rolloutEvents(read, [
        ...(source === undefined ? [] : [sessionMeta(source)]),
        userMessageLine("delegation", delegation, clientId),
      ]).filter((event) => event.kind === "user" || event.kind === "event")
      expect(events).toEqual([
        origin === undefined
          ? {
              at,
              attachments: [],
              id: "delegation",
              kind: "user",
              text: delegation,
              texts: [delegation],
            }
          : { at, content: delegation, id: "delegation", kind: "event", origin },
      ])
    },
  )

  // Neither the session's source, nor a block's place in its turn, nor the lines before it, such
  // as `thread_settings_applied` directly before `task_started`, name a sender: each whole block
  // with no client id and no delivery, first or later, has none recorded, and a prompt with no
  // client id in any other words is the person's.
  test.each([
    ["an interactive session", "cli"],
    ["a session codex exec started", "exec"],
    ["a rollout whose session_meta was not read", undefined],
  ] as const)(
    "in %s, every whole realtime delegation block with no client id has no recorded sender, and any other prompt is the person's",
    (_label, source) => {
      const eventLine = (payload: object): string =>
        JSON.stringify({ payload, timestamp: "2026-11-14T00:00:00.000Z", type: "event_msg" })
      const unrecordedRow = (id: string): CodexTranscriptEvent => ({
        at,
        content: delegation,
        id,
        kind: "event",
        origin: unrecorded,
      })
      const events = rolloutEvents(transcriptReader(inboxDeliveries(states(), SESSION)), [
        ...(source === undefined ? [] : [sessionMeta(source)]),
        eventLine({ turn_id: "turn-1", type: "task_started" }),
        userMessageLine("first", delegation),
        userMessageLine("prompt", "Check the build."),
        userMessageLine("later", delegation),
        eventLine({ turn_id: "turn-1", type: "task_complete" }),
        eventLine({
          thread_settings: { approval_policy: "never", cwd: "/w" },
          type: "thread_settings_applied",
        }),
        eventLine({ turn_id: "turn-2", type: "task_started" }),
        userMessageLine("next-turn", delegation),
      ])
      expect(events).toEqual([
        ...(source === undefined
          ? []
          : [
              { kind: "paths" as const, values: ["/w"] },
              { kind: "history" as const, paginated: false },
            ]),
        { at, kind: "turn-started", turnId: "turn-1" },
        unrecordedRow("first"),
        {
          at,
          attachments: [],
          id: "prompt",
          kind: "user",
          text: "Check the build.",
          texts: ["Check the build."],
        },
        unrecordedRow("later"),
        { at, kind: "turn-ended", turnId: "turn-1" },
        { at, kind: "turn-started", turnId: "turn-2" },
        unrecordedRow("next-turn"),
      ])
    },
  )

  test.each([
    "Check the build.",
    "<realtime_delegation>\n  <input>Answer it.</input>",
    `Here is a block:\n${delegation}`,
    `${delegation}\nThese are my words too.`,
  ])("a no-id message that is not one whole delegation block stays the person's: %s", (words) => {
    const read = transcriptReader(inboxDeliveries(states(), SESSION))
    expect(
      rolloutEvents(read, [sessionMeta("exec"), userMessageLine("prompt", words)]).filter(
        (event) => event.kind === "user" || event.kind === "event",
      ),
    ).toEqual([{ at, attachments: [], id: "prompt", kind: "user", text: words, texts: [words] }])
  })

  // The same words with a delivery this plugin recorded keep the sender the delivery names, in a
  // session `codex exec` started too.
  test.each([
    [
      "a person's Dispatch message, with its tag",
      { content: delegation, dispatchMessageId: "send-1", eventId: "event-1" },
      {
        at,
        attachments: [],
        dispatchMessageId: "send-1",
        id: "queued",
        kind: "user",
        text: delegation,
        texts: [delegation],
      },
    ],
    [
      "an Envoy message",
      { content: delegation, eventId: "event-1" },
      {
        at,
        card: true,
        content: delegation,
        id: "queued",
        kind: "event",
        origin: "Envoy message",
      },
    ],
  ] as const)(
    "a whole realtime delegation block codex queue was handed as %s keeps that sender",
    (_label, item, row) => {
      const state = states()
      recordQueued(
        codexInboxDirectory(state, SESSION),
        queueClientId(QUEUED_AT + 40),
        delegation,
        item,
      )
      const read = transcriptReader(inboxDeliveries(state, SESSION))
      const line = userMessageLine("queued", delegation, queueClientId(QUEUED_AT + 40))
      expect(
        rolloutEvents(read, [sessionMeta("exec"), line]).filter(
          (event) => event.kind === "user" || event.kind === "event",
        ),
      ).toEqual([row])
    },
  )
})

// The follower polls on a `setInterval` that the fake clock holds, so each poll runs when a row
// moves the clock; the reads a poll starts, and the change notifications, run on real turns of the
// event loop.
describe("followTranscript", () => {
  afterEach(() => {
    jest.useRealTimers()
  })

  test("waits for the file, reads it from the start, then each whole line appended", async () => {
    const path = join(directory, "rollout.jsonl")
    const lines: string[] = []
    jest.useFakeTimers()
    const follower = followTranscript(path, (line) => lines.push(line), { pollMs: 20 })
    try {
      // Three polls find no file to read.
      jest.advanceTimersByTime(60)
      await turn()
      expect(lines).toEqual([])
      writeFileSync(path, '{"a":1}\n{"b":')
      // A read asked for while a poll's pass still finds no file is answered by a later pass, so
      // the row moves the clock until a poll reads the file rather than asking for one read.
      await turnsUntil("the first whole line", () => lines.length === 1, {
        each: () => jest.advanceTimersByTime(20),
      })
      // The line still being written waits for its newline, however many polls pass. The follower
      // reads one pass at a time, and a read asked for settles only after a pass that started after
      // it, so once it settles the passes the three polls started have ended too.
      jest.advanceTimersByTime(60)
      await follower.read()
      expect(lines).toEqual(['{"a":1}'])
      appendFileSync(path, '2}\n{"c":3}\n')
      await turnsUntil("the appended whole lines", () => lines.length === 3, {
        each: () => jest.advanceTimersByTime(20),
      })
      expect(lines).toEqual(['{"a":1}', '{"b":2}', '{"c":3}'])
    } finally {
      follower.stop()
      jest.useRealTimers()
    }
  })

  test("gives each line's first byte and its bytes, whatever characters the lines before it hold", async () => {
    const path = join(directory, "places.jsonl")
    const written = ['{"a":"déjà vu"}', '{"b":"返信 — ✓"}', '{"c":3}']
    writeFileSync(path, `${written[0]}\n${written[1]}\n{"c":`)
    const read: { readonly line: string; readonly start: number; readonly body: string }[] = []
    const follower = followTranscript(
      path,
      (line, at) => read.push({ body: new TextDecoder().decode(at.body), line, start: at.start }),
      { pollMs: 20 },
    )
    try {
      await until("the two whole lines", () => read.length === 2)
      appendFileSync(path, "3}\n")
      await until("the line written in two parts", () => read.length === 3)
      expect(read.map(({ line }) => line)).toEqual(written)
      const file = readFileSync(path)
      for (const { body, line, start } of read) {
        expect(body).toBe(line)
        expect(file.subarray(start, start + Buffer.byteLength(line)).toString("utf8")).toBe(line)
      }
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

  test("keeps reading a transcript moved away from its path while its writer still appends to it", async () => {
    const path = join(directory, "moved.jsonl")
    writeFileSync(path, "first\n")
    const writer = openSync(path, "a")
    const lines: string[] = []
    const follower = followTranscript(path, (line) => lines.push(line), { pollMs: 20 })
    try {
      await follower.read()
      expect(lines).toEqual(["first"])
      rmSync(path)
      writeSync(writer, "second\n")
      await settled("a read of the transcript after it left its path", follower.read())
      expect(lines).toEqual(["first", "second"])
    } finally {
      follower.stop()
      closeSync(writer)
    }
  })

  // A copy of the rollout put back at its path, made before Codex wrote the start of its next
  // line: the follower had read past the copy's end, inside that line.
  test("reads a copy put back at its path on from after the last line it handed over", async () => {
    const path = join(directory, "put-back.jsonl")
    writeFileSync(path, "first\n")
    const writer = openSync(path, "a")
    const lines: string[] = []
    const follower = followTranscript(path, (line) => lines.push(line), { pollMs: 20 })
    try {
      await follower.read()
      rmSync(path)
      writeSync(writer, "second\n")
      await follower.read()
      writeSync(writer, "thi")
      await follower.read()
      writeFileSync(path, "first\nsecond\n")
      await follower.read()
      appendFileSync(path, "third\n")
      await follower.read()
      expect(lines).toEqual(["first", "second", "third"])
    } finally {
      follower.stop()
      closeSync(writer)
    }
  })

  // Codex 0.172.0's rollout recorder reopens the path to append after a write fails, which makes
  // a file of new lines alone where the rollout left. Its first line is as long as the last line
  // handed over, and the file is longer than what was read before it.
  test("reads whole a new file at its path that holds only new lines", async () => {
    const path = join(directory, "reopened.jsonl")
    writeFileSync(path, "first\n")
    const writer = openSync(path, "a")
    const lines: string[] = []
    const follower = followTranscript(path, (line) => lines.push(line), { pollMs: 20 })
    try {
      await follower.read()
      rmSync(path)
      writeSync(writer, "second\n")
      await follower.read()
      const fresh = ["fresh!", "a new line longer than every byte read before it"]
      writeFileSync(path, `${fresh.join("\n")}\n`)
      await follower.read()
      expect(lines).toEqual(["first", "second", ...fresh])
    } finally {
      follower.stop()
      closeSync(writer)
    }
  })

  // Codex writes its last lines to the file it holds before it opens a new one at the path.
  test("reads what its file got before another file took its path, then the new file", async () => {
    const path = join(directory, "drained.jsonl")
    writeFileSync(path, "one\n")
    const writer = openSync(path, "a")
    const lines: string[] = []
    const follower = followTranscript(path, (line) => lines.push(line), { pollMs: 20 })
    try {
      await follower.read()
      rmSync(path)
      writeSync(writer, "two\n")
      writeFileSync(path, "three\n")
      await follower.read()
      expect(lines).toEqual(["one", "two", "three"])
    } finally {
      follower.stop()
      closeSync(writer)
    }
  })

  test("looks for the last line again in another file at its path after a read of it failed", async () => {
    const path = join(directory, "failed-switch.jsonl")
    writeFileSync(path, "first\n")
    const writer = openSync(path, "a")
    const lines: string[] = []
    const warnings: string[] = []
    const follower = followTranscript(path, (line) => lines.push(line), {
      pollMs: 20,
      warn: (text) => warnings.push(text),
    })
    const probe = await open(path, "r")
    const handles = Object.getPrototypeOf(probe) as FileHandle
    await probe.close()
    const read = handles.read
    let failNext = false
    const reads = spyOn(handles, "read").mockImplementation(function (
      this: FileHandle,
      ...args: unknown[]
    ) {
      if (!failNext) return Reflect.apply(read, this, args)
      failNext = false
      return Promise.reject(new Error("the read failed"))
    } as never)
    try {
      await follower.read()
      rmSync(path)
      writeSync(writer, "second\n")
      await follower.read()
      failNext = true
      writeFileSync(path, "second\nthird\nfourth\n")
      await settled("a read after the failed one", follower.read())
      expect(warnings.some((warning) => warning.includes("the read failed"))).toBe(true)
      expect(lines).toEqual(["first", "second", "third", "fourth"])
    } finally {
      reads.mockRestore()
      follower.stop()
      closeSync(writer)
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
