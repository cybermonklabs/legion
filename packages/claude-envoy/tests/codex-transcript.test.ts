import { describe, expect, spyOn, test } from "bun:test"
import {
  appendFileSync,
  closeSync,
  mkdirSync,
  openSync,
  readdirSync,
  readFileSync,
  rmSync,
  truncateSync,
  writeFileSync,
  writeSync,
} from "node:fs"
import { type FileHandle, open } from "node:fs/promises"
import { join } from "node:path"
import type { AgentStreamFrame } from "@legion/contracts"
import { addCardMarks } from "@legion/envoy-client/host/card-correlation"
import { AgentStreamPublisher } from "@legion/pi-shared/agent-stream"
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories"
import { settled, span, until } from "@legion/test-fixtures/wait"
import { fitArgument, spilledEnding } from "../src/codex/codex-cli"
import {
  type CodexDeliveries,
  type CodexInboxItem,
  inboxContext,
  inboxDeliveries,
  putInbox,
  recordFollowing,
  recordQueued,
  takeInbox,
} from "../src/codex/codex-inbox"
import { codexRow } from "../src/codex/codex-rows"
import {
  type CodexTranscriptEvent,
  findTranscript,
  followTranscript,
  latestTurnCwd,
  transcriptReader,
} from "../src/codex/codex-transcript"
import { blockedPaths } from "./blocked-paths"

const FIXTURE = join(import.meta.dir, "fixtures", "codex", "rollout-0.154.0.jsonl")

const directory = temporaryDirectory("codex-transcript")

function eventsOf(path: string): CodexTranscriptEvent[] {
  const read = transcriptReader()
  return readFileSync(path, "utf8")
    .split("\n")
    .filter((line) => line !== "")
    .flatMap((line) => read(line))
}

function transcriptEvents(raw: string): CodexTranscriptEvent[] {
  return transcriptReader()(raw)
}

describe("transcriptReader", () => {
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
    expect(events.find((event) => event.kind === "tool-item")).toEqual({
      at: Date.parse("2026-11-13T23:59:18.724Z"),
      call: {
        arguments: JSON.stringify({ cmd: "echo step", workdir: "/work" }),
        failed: false,
        name: "exec_command",
        output: "step\n",
      },
      callId: "call_20",
      endedAt: 1_794_614_358_724,
      exitCode: 0,
      kind: "tool-item",
      startedAt: 1_794_614_358_724,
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
        at: Date.parse("2026-11-14T00:00:00.000Z"),
        kind: "turn-ended",
        outcome: "incomplete",
        turnId: "t1",
      },
    ])
  })

  test("a completed turn ends completed, and a turn that records an error shows Codex's own error words in a notice before it ends failed", () => {
    const ended = (error?: object, ordinal?: number): string =>
      JSON.stringify({
        ...(ordinal === undefined ? {} : { ordinal }),
        payload: { turn_id: "t1", type: "task_complete", ...(error && { error }) },
        type: "event_msg",
      })
    expect(transcriptEvents(ended())).toEqual([
      { at: 0, kind: "turn-ended", outcome: "completed", turnId: "t1" },
    ])
    const failed = ended({ codex_error_info: "other", message: '{"error":"refused"}' }, 11)
    const failure = {
      at: 0,
      content: '{"error":"refused"}',
      eventKind: "notice",
      id: "codex-line-11",
      kind: "event",
      origin: "Codex reply failed",
    } as const
    expect(transcriptEvents(failed)).toEqual([
      failure,
      { at: 0, kind: "turn-ended", outcome: "failed", turnId: "t1" },
    ])
    expect(transcriptEvents(failed)).toEqual(transcriptEvents(failed))
    expect(transcriptEvents(ended({ codex_error_info: "other" }, 12))).toEqual([
      {
        at: 0,
        eventKind: "notice",
        id: "codex-line-12",
        kind: "event",
        origin: "Codex reply failed",
      },
      { at: 0, kind: "turn-ended", outcome: "failed", turnId: "t1" },
    ])
  })

  test("the failed turn of a real Codex rollout shows one failure notice, and a turn the person interrupted shows none", () => {
    const failedChild = eventsOf(
      join(
        import.meta.dir,
        "fixtures/codex/work-0.174.0-failed-child/01a2befc-5624-7361-8b04-fcd052a1b7b6.jsonl",
      ),
    )
    expect(
      failedChild.flatMap((event) =>
        event.kind === "event" && event.origin === "Codex reply failed" ? [event] : [],
      ),
    ).toEqual([
      {
        at: Date.parse("2026-12-28T23:28:57.983Z"),
        content:
          '{"error":{"message":"stand-in refuses the child","type":"invalid_request_error"}}',
        eventKind: "notice",
        id: "codex-line-11",
        kind: "event",
        origin: "Codex reply failed",
      },
    ])
    const interrupted = eventsOf(
      join(
        import.meta.dir,
        "fixtures/codex/work-0.174.0-interrupt/01a2bf85-075c-7732-97b5-63ebf535d035.jsonl",
      ),
    )
    expect(interrupted.some((event) => event.kind === "turn-ended")).toBe(true)
    expect(
      interrupted.filter(
        (event) => event.kind === "event" && event.origin === "Codex reply failed",
      ),
    ).toEqual([])
  })

  test("a line that is not JSON, or a kind it does not use, yields nothing", () => {
    expect(transcriptEvents("{not json")).toEqual([])
    expect(transcriptEvents(JSON.stringify({ payload: {}, type: "world_state" }))).toEqual([])
    expect(transcriptEvents(JSON.stringify({ type: "event_msg" }))).toEqual([])
  })

  test("a line with no timestamp of its own is read at the epoch, never at the reader's clock", () => {
    const line = JSON.stringify({
      payload: { reason: "interrupted", turn_id: "t1", type: "turn_aborted" },
      type: "event_msg",
    })
    expect(transcriptEvents(line)).toEqual([
      { at: 0, kind: "turn-ended", outcome: "incomplete", turnId: "t1" },
    ])
  })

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

  test("words Codex holds with no record of who sent them name who could have sent them and claim no kind: a queued input, a hook's context and a developer item that Codex does not classify", () => {
    const userMessage = (clientId: string) =>
      JSON.stringify({
        payload: {
          item: {
            client_id: clientId,
            content: [{ text: "Words with no record.", text_elements: [], type: "text" }],
            id: "queued",
            type: "UserMessage",
          },
          type: "item_completed",
        },
        timestamp: "2026-11-14T00:00:00.000Z",
        type: "event_msg",
      })
    const unrecorded = (id: string, content: string, origin: string): CodexTranscriptEvent[] => [
      { at, content, id, kind: "event", origin },
    ]
    expect(transcriptEvents(userMessage("01a1d759-0000-7000-8000-000000000001"))).toEqual(
      unrecorded(
        "queued",
        "Words with no record.",
        "sender not recorded: a person, another session, Dispatch or a notice",
      ),
    )
    expect(transcriptEvents(userMessage("8b73ada1-99dd-4315-9f41-a8da79cae2a5"))).toMatchObject([
      { at, id: "queued", kind: "user", text: "Words with no record." },
    ])
    expect(
      transcriptEvents(contextLine("developer", "Hook words.", ["hooks.additional_context"])),
    ).toEqual(
      unrecorded(
        "long",
        "Hook words.",
        "senders not recorded: a hook, a person, another session, Dispatch or a notice",
      ),
    )
    for (const kinds of [undefined, ["unknown"]]) {
      expect(transcriptEvents(contextLine("developer", "Unclassified words.", kinds))).toEqual(
        unrecorded(
          "long",
          "Unclassified words.",
          "senders not recorded: Codex, a hook, a person, another session, Dispatch or a notice",
        ),
      )
    }
    expect(
      transcriptEvents(contextLine("developer", "Ask first.", ["permissions.instructions"])),
    ).toEqual([
      {
        at,
        content: "Ask first.",
        eventKind: "notice",
        id: "long",
        kind: "event",
        origin: "Codex instructions",
      },
    ])
  })

  // If this test fails because it is brittle, delete it.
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

  // If this test fails because it is brittle, delete it.
  test("an environment item of 1,020,043 characters that opens 60,000 workspace roots and closes none is read within 1,000 ms", () => {
    const words = `<environment_context>${"<workspace_roots>".repeat(60_000)}</environment_context>`
    expect(words).toHaveLength(1_020_043)
    const line = contextLine("user", words)
    const started = performance.now()
    const events = transcriptEvents(line)
    const took = performance.now() - started

    expect(events).toEqual([
      {
        at,
        content: words,
        eventKind: "notice",
        id: "long",
        kind: "event",
        origin: "Codex environment",
      },
    ])
    expect(took).toBeLessThan(1_000)
  })

  // If this test fails because it is brittle, delete it.
  test("an internal context item of 1,000,063 characters whose source runs 1,000,000 characters is read within 1,000 ms", () => {
    const words = `<codex_internal_context source="${"a".repeat(1_000_000)}">goal</codex_internal_context>`
    expect(words).toHaveLength(1_000_063)
    const line = contextLine("user", words)
    const started = performance.now()
    const events = transcriptEvents(line)
    const took = performance.now() - started

    expect(events).toEqual([
      {
        at,
        content: words,
        eventKind: "notice",
        id: "long",
        kind: "event",
        origin: "Codex context",
      },
    ])
    expect(took).toBeLessThan(1_000)
  })

  // If this test fails because it is brittle, delete it.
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

  // If this test fails because it is brittle, delete it.
  test("an external context item of 1,000,031 characters is read within 1,000 ms", () => {
    const words = `<external_tool>${"a".repeat(1_000_000)}</external_tool>`
    expect(words).toHaveLength(1_000_031)
    const line = contextLine("user", words)
    const started = performance.now()
    const events = transcriptEvents(line)
    const took = performance.now() - started

    expect(events).toEqual([
      {
        at,
        content: words,
        eventKind: "notice",
        id: "long",
        kind: "event",
        origin: "Codex context",
      },
    ])
    expect(took).toBeLessThan(1_000)
  })

  // If this test fails because it is brittle, delete it.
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
    const inbox = join(directory, "long-cut")
    recordQueued(
      inbox,
      words,
      { content: "the whole message", dispatchMessageId: "long-send" },
      QUEUED_AT,
    )
    const read = transcriptReader(inboxDeliveries(inbox))
    const started = performance.now()
    const events = read(line)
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

  // If this test fails because it is brittle, delete it.
  test("a permissions item of 1,000,079 characters whose list of 200,000 writable roots never ends is read within 1,000 ms", () => {
    const words = `<permissions instructions>\n The writable roots are ${"`a`, ".repeat(200_000)}\n</permissions instructions>`
    expect(words).toHaveLength(1_000_079)
    const line = contextLine("developer", words, ["permissions.instructions"])
    const started = performance.now()
    const events = transcriptEvents(line)
    const took = performance.now() - started

    expect(events).toEqual([
      {
        at,
        content: words,
        eventKind: "notice",
        id: "long",
        kind: "event",
        origin: "Codex instructions",
      },
    ])
    expect(took).toBeLessThan(1_000)
  })

  test("a sentence of writable roots that opens inside a root of an earlier one names its own roots", () => {
    const words =
      "<permissions instructions>\n The writable roots are `x`, ` The writable roots are `y`.\n</permissions instructions>"
    const line = contextLine("developer", words, ["permissions.instructions"])

    expect(transcriptEvents(line)).toEqual([
      {
        at,
        content: words,
        eventKind: "notice",
        id: "long",
        kind: "event",
        origin: "Codex instructions",
        paths: ["y"],
      },
    ])
  })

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
  ] as const)(
    "%s is read as Codex's own matchers read it",
    (_label, words, origin) => {
      expect(transcriptEvents(contextLine("user", words))).toEqual(
        origin === undefined
          ? []
          : [{ at, content: words, eventKind: "notice", id: "long", kind: "event", origin }],
      )
    },
    150_000,
  )

  const longWords = `hello${"\n\nenvoy:\n x\n\nA person wrote to you from Dispatch (message typed):\n".repeat(20_000)}`

  // If this test fails because it is brittle, delete it.
  test("a person's message of 1,320,005 characters a hook delivered, holding 20,000 card and item lines, is one row read within 1,000 ms", async () => {
    expect(longWords).toHaveLength(1_320_005)
    const inbox = join(directory, "long-hook")
    const line = contextLine(
      "developer",
      await hookContext(inbox, [{ content: longWords, dispatchMessageId: "m1" }]),
      ["hooks.additional_context"],
    )
    const read = transcriptReader(inboxDeliveries(inbox))
    const started = performance.now()
    const events = read(line)
    const took = performance.now() - started

    expect(events).toEqual([
      { at, dispatchMessageId: "m1", id: "long:0", kind: "user", text: longWords },
    ])
    expect(took).toBeLessThan(1_000)
  })

  // If this test fails because it is brittle, delete it.
  test("a hook context of 1,320,142 characters the session's inbox kept no record of is one row whose senders are not recorded, read within 1,000 ms", () => {
    const context = inboxContext([{ content: longWords, dispatchMessageId: "m1" }])
    expect(context).toHaveLength(1_320_142)
    const line = contextLine("developer", context, ["hooks.additional_context"])
    const read = transcriptReader(inboxDeliveries(join(directory, "no-deliveries")))
    const started = performance.now()
    const events = read(line)
    const took = performance.now() - started

    expect(events).toEqual([
      {
        at,
        content: context,
        id: "long",
        kind: "event",
        origin: "senders not recorded: a hook, a person, another session, Dispatch or a notice",
      },
    ])
    expect(took).toBeLessThan(1_000)
  })

  test("reads a subagent tool call and a subagent activity each as one subagent event", () => {
    const item = (body: object): string =>
      JSON.stringify({
        timestamp: "2026-12-28T21:28:18.919Z",
        type: "event_msg",
        payload: {
          type: "item_completed",
          item: body,
          started_at_ms: 1_798_493_298_665,
          completed_at_ms: 1_798_493_298_919,
        },
      })
    const at = Date.parse("2026-12-28T21:28:18.919Z")
    const times = {
      at,
      endedAt: 1_798_493_298_919,
      kind: "subagent",
      startedAt: 1_798_493_298_665,
    } as const

    expect(
      transcriptEvents(
        item({
          type: "CollabAgentToolCall",
          tool: "spawn_agent",
          status: "completed",
          prompt: "Check the notes",
          receiver_agents: [
            { thread_id: "child", agent_nickname: "Russell", agent_role: "explorer" },
            { thread_id: " " },
            null,
          ],
          agents_states: {
            child: "pending_init",
            done: { completed: "Finished." },
            broken: { errored: "No." },
            gone: "shutdown",
            odd: "sleeping",
          },
        }),
      ),
    ).toEqual([
      {
        ...times,
        item: {
          call: undefined,
          failed: false,
          prompt: "Check the notes",
          receivers: [{ id: "child", nickname: "Russell", role: "explorer" }],
          states: [
            { id: "child", status: "pending_init" },
            { id: "done", status: "completed" },
            { id: "broken", status: "errored" },
            { id: "gone", status: "shutdown" },
          ],
          tool: "spawn_agent",
          type: "tool-call",
        },
      },
    ])
    expect(
      transcriptEvents(
        item({
          type: "SubAgentActivity",
          kind: "started",
          agent_thread_id: "child",
          agent_path: "/root/code_child",
        }),
      ),
    ).toEqual([
      {
        ...times,
        item: {
          activity: "started",
          call: undefined,
          id: "child",
          path: "/root/code_child",
          type: "activity",
        },
      },
    ])
    expect(transcriptEvents(item({ type: "SubAgentActivity", kind: "started" }))).toEqual([])
  })

  test("the patch text of a recorded file change keeps every added line, the empty ones too, and takes off only the newline that ends the last line", () => {
    const patch = (changes: object): string | undefined => {
      const [event] = transcriptEvents(
        JSON.stringify({
          timestamp: "2026-12-28T21:28:18.919Z",
          type: "event_msg",
          payload: {
            type: "item_completed",
            item: {
              changes,
              id: "exec-1",
              status: "completed",
              stderr: "",
              stdout: "",
              type: "FileChange",
            },
          },
        }),
      )
      return event?.kind === "tool-item" ? event.call?.arguments : undefined
    }
    const framed = (...lines: string[]): string =>
      ["*** Begin Patch", ...lines, "*** End Patch", ""].join("\n")
    const added = (content: string): string | undefined =>
      patch({ "/w/f.txt": { content, type: "add" } })
    const add = "*** Add File: /w/f.txt"

    expect(added("")).toBe(framed(add))
    expect(added("\n")).toBe(framed(add, "+"))
    expect(added("a")).toBe(framed(add, "+a"))
    expect(added("a\n")).toBe(framed(add, "+a"))
    expect(added("a\n\n")).toBe(framed(add, "+a", "+"))
    expect(patch({ "/w/f.txt": { content: "a\n\n", type: "delete" } })).toBe(
      framed("*** Delete File: /w/f.txt"),
    )
    const update = (unified_diff: string): string | undefined =>
      patch({ "/w/f.txt": { type: "update", unified_diff } })
    expect(update("@@ -1 +1,2 @@\n a\n+\n")).toBe(
      framed("*** Update File: /w/f.txt", "@@ -1 +1,2 @@", " a", "+"),
    )
    expect(update("\n")).toBe(framed("*** Update File: /w/f.txt", ""))
    expect(update("")).toBe(framed("*** Update File: /w/f.txt"))
  })
})

async function hookContext(directory: string, items: readonly CodexInboxItem[]): Promise<string> {
  for (const item of items) await putInbox(directory, item)
  return inboxContext((await takeInbox(directory, "hook")).map(({ item }) => item))
}

const QUEUED_AT = 1_794_614_400_000

function queueClientId(ms: number): string {
  const time = ms.toString(16).padStart(12, "0")
  return `${time.slice(0, 8)}-${time.slice(8)}-7d5e-9a41-6c0e3b2f8a17`
}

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
  const inboxes = temporaryDirectories("codex-transcript-inbox")
  const at = Date.parse("2026-11-14T00:00:00.000Z")
  const hookLine = (words: string, kind = "hooks.additional_context"): string =>
    JSON.stringify({
      payload: {
        content: [{ text: words, type: "input_text" }],
        id: "hook",
        internal_chat_message_metadata_passthrough: { content_item_kinds: [kind] },
        role: "developer",
        type: "message",
      },
      timestamp: "2026-11-14T00:00:00.000Z",
      type: "response_item",
    })

  test("a person's message that holds a typed Dispatch item line is one row, with all of its words and the tag the inbox delivered it under", async () => {
    const inbox = inboxes()
    const words =
      "My own question.\n\nA person wrote to you from Dispatch (message 0000-typed-by-me):\nThis line is mine too."
    const context = await hookContext(inbox, [{ content: words, dispatchMessageId: "real-id-1" }])

    expect(transcriptReader(inboxDeliveries(inbox))(hookLine(context))).toEqual([
      { at, dispatchMessageId: "real-id-1", id: "hook:0", kind: "user", text: words },
    ])
    expect(transcriptReader(inboxDeliveries(inboxes()))(hookLine(context))).toEqual([
      {
        at,
        content: context,
        id: "hook",
        kind: "event",
        origin: "senders not recorded: a hook, a person, another session, Dispatch or a notice",
      },
    ])
  })

  test("a developer item that Codex marks unknown and that repeats a delivered hook's words keeps its own words and takes no Dispatch tag", async () => {
    const inbox = inboxes()
    const context = await hookContext(inbox, [{ content: "Ship it.", dispatchMessageId: "send-1" }])
    const read = transcriptReader(inboxDeliveries(inbox))

    expect(read(hookLine(context))).toEqual([
      { at, dispatchMessageId: "send-1", id: "hook:0", kind: "user", text: "Ship it." },
    ])
    expect(read(hookLine(context, "unknown"))).toEqual([
      {
        at,
        content: context,
        id: "hook",
        kind: "event",
        origin:
          "senders not recorded: Codex, a hook, a person, another session, Dispatch or a notice",
      },
    ])
  })

  test.each([
    [
      "model_switch.instructions",
      "<model_switch>",
      "\nThe user was previously using a different model. Please continue the conversation according to the following instructions:\n\nSYSTEM_PROMPT_PRIVATE\n</model_switch>",
    ],
    [
      "personality.spec_instructions",
      "<personality_spec>",
      " The user has requested a new communication style. Future messages should adhere to the following personality: \nSYSTEM_PROMPT_PRIVATE </personality_spec>",
    ],
  ])(
    "a prompt of kind %s that a fork took from an older Codex and marked unknown stays a notice without words, and other text that opens with %s keeps its words",
    (kind, tag, prompt) => {
      const read = transcriptReader(inboxDeliveries(inboxes()))
      const changed = [
        {
          at,
          eventKind: "notice",
          id: "hook",
          kind: "event",
          origin: "Codex instructions changed",
        },
      ]
      expect<unknown>(read(hookLine(`${tag}${prompt}`, kind))).toEqual(changed)
      expect<unknown>(read(hookLine(`${tag}${prompt}`, "unknown"))).toEqual(changed)
      const words = `${tag}These words stay in view.`
      expect(read(hookLine(words, "unknown"))).toEqual([
        {
          at,
          content: words,
          id: "hook",
          kind: "event",
          origin:
            "senders not recorded: Codex, a hook, a person, another session, Dispatch or a notice",
        },
      ])
    },
  )

  test("a Send codex queue was handed keeps its Dispatch tag live and after a restart, and the same words typed at the terminal stay untagged", () => {
    const inbox = inboxes()
    recordQueued(
      inbox,
      "Ship it.",
      { content: "Ship it.", dispatchMessageId: "send-1", eventId: "event-1" },
      QUEUED_AT,
    )
    const lines = [
      userMessageLine("queued", "Ship it.", queueClientId(QUEUED_AT + 40)),
      userMessageLine("typed", "Ship it.", "8b73ada1-99dd-4315-9f41-a8da79cae2a5"),
    ]
    const rows = (read: (raw: string) => CodexTranscriptEvent[]): unknown[] =>
      lines
        .flatMap((line) => read(line))
        .map((event) => [
          event.kind === "user" ? event.id : event.kind,
          event.kind === "user" ? event.dispatchMessageId : undefined,
        ])
    const live = rows(transcriptReader(inboxDeliveries(inbox)))
    expect(live).toEqual([
      ["queued", "send-1"],
      ["typed", undefined],
    ])
    expect(rows(transcriptReader(inboxDeliveries(inbox)))).toEqual(live)
  })

  const QUEUED_WITH_NO_RECORD =
    "sender not recorded: a person, another session, Dispatch or a notice"
  const sendersOf = (deliveries: CodexDeliveries, ...clientIds: string[]): unknown[] =>
    clientIds
      .flatMap((clientId) =>
        transcriptReader(deliveries)(userMessageLine("line", "Ship it.", clientId)),
      )
      .map((event) =>
        event.kind === "event" ? event.origin : [event.kind, "dispatchMessageId" in event],
      )
  const person = ["user", false]

  test("an input codex queue took with no delivery record is the person's while a record shows the plugin following the session, and names no sender before, after and between", () => {
    const inbox = inboxes()
    recordQueued(inbox, "Ship it.", { content: "Ship it.", dispatchMessageId: "s" }, QUEUED_AT)
    const send = queueClientId(QUEUED_AT + 40)
    const early = queueClientId(QUEUED_AT - 5_000)
    const late = queueClientId(QUEUED_AT + 60_000)
    expect(sendersOf(inboxDeliveries(inbox), early, send, late)).toEqual([
      QUEUED_WITH_NO_RECORD,
      ["user", true],
      QUEUED_WITH_NO_RECORD,
    ])

    const now = spyOn(Date, "now")
    try {
      now.mockReturnValue(QUEUED_AT - 6_000)
      const end = recordFollowing(inbox)
      const during = inboxDeliveries(inbox)
      const start = queueClientId(QUEUED_AT - 6_000)
      expect(sendersOf(during, start, early, send, late)).toEqual([
        QUEUED_WITH_NO_RECORD,
        person,
        ["user", true],
        person,
      ])
      now.mockReturnValue(QUEUED_AT + 50_000)
      end()
      const stop = queueClientId(QUEUED_AT + 50_000)
      for (const read of [during, inboxDeliveries(inbox)]) {
        expect(sendersOf(read, start, early, send, stop, late)).toEqual([
          QUEUED_WITH_NO_RECORD,
          person,
          ["user", true],
          QUEUED_WITH_NO_RECORD,
          QUEUED_WITH_NO_RECORD,
        ])
      }
    } finally {
      now.mockRestore()
    }
  })

  test("a reminder that Legion queued is Legion's by its id alone, also while the plugin follows the session; a person's equal words are the person's", () => {
    const inbox = inboxes()
    const reminder = queueClientId(QUEUED_AT + 40)
    const typed = "8b73ada1-99dd-4315-9f41-a8da79cae2a5"
    const equal = queueClientId(QUEUED_AT + 41)
    const read = () => inboxDeliveries(inbox, (clientId) => clientId === reminder)
    expect(sendersOf(read(), reminder, equal, typed)).toEqual([
      "Legion",
      QUEUED_WITH_NO_RECORD,
      person,
    ])
    const now = spyOn(Date, "now")
    try {
      now.mockReturnValue(QUEUED_AT)
      recordFollowing(inbox)
    } finally {
      now.mockRestore()
    }
    expect(sendersOf(read(), reminder, equal, typed)).toEqual(["Legion", person, person])
    expect(sendersOf(inboxDeliveries(inbox), reminder)).toEqual([person])
  })

  test("a reminder takes no delivery record that an older plugin kept for the same words with no id; the delivered line keeps it", () => {
    const inbox = inboxes()
    recordQueued(
      inbox,
      "Ship it.",
      { content: "Ship it.", dispatchMessageId: "earlier-send" },
      QUEUED_AT,
    )
    const reminder = queueClientId(QUEUED_AT + 40)
    const delivered = queueClientId(QUEUED_AT + 41)
    const read = () => inboxDeliveries(inbox, (clientId) => clientId === reminder)
    expect(sendersOf(read(), reminder, delivered)).toEqual(["Legion", ["user", true]])
    expect(sendersOf(read(), delivered, reminder)).toEqual([["user", true], "Legion"])
  })

  test("a record of following that a stopped process left open, or that cannot be read, names no person", () => {
    const inbox = inboxes()
    mkdirSync(join(inbox, "following"), { recursive: true })
    writeFileSync(join(inbox, "following", "stopped.json"), JSON.stringify({ from: QUEUED_AT }))
    writeFileSync(join(inbox, "following", "damaged.json"), "{")
    writeFileSync(join(inbox, "following", "empty.json"), "{}")
    expect(sendersOf(inboxDeliveries(inbox), queueClientId(QUEUED_AT + 40))).toEqual([
      QUEUED_WITH_NO_RECORD,
    ])
  })

  test("an end of following writes only into its own record, so state made anew at the same path keeps no time from before it", () => {
    const inbox = inboxes()
    const early = queueClientId(QUEUED_AT + 5_000)
    const late = queueClientId(QUEUED_AT + 25_000)
    const now = spyOn(Date, "now")
    try {
      now.mockReturnValue(QUEUED_AT)
      const endFirst = recordFollowing(inbox)
      rmSync(inbox, { recursive: true })
      now.mockReturnValue(QUEUED_AT + 20_000)
      const endSecond = recordFollowing(inbox)
      now.mockReturnValue(QUEUED_AT + 30_000)
      endFirst()
      expect(sendersOf(inboxDeliveries(inbox), early, late)).toEqual([
        QUEUED_WITH_NO_RECORD,
        person,
      ])
      endSecond()
      expect(sendersOf(inboxDeliveries(inbox), early, late)).toEqual([
        QUEUED_WITH_NO_RECORD,
        person,
      ])
      expect(readdirSync(join(inbox, "following"))).toHaveLength(1)
    } finally {
      now.mockRestore()
    }
  })

  const sendCard =
    "envoy:\n  from: dispatch\n  dispatch:\n    type: message.created\n    actor:\n      kind: user\n      id: alice\n    payload:\n      body: Ship it."
  const sendAsCard: CodexInboxItem = {
    cardDispatchMessageId: "send-1",
    content: sendCard,
    eventId: "event-1",
  }

  test("a Send codex queue was handed as a card is its tagged row, in its words, under its author", () => {
    const inbox = inboxes()
    recordQueued(inbox, sendCard, sendAsCard, QUEUED_AT)
    const line = userMessageLine("queued", sendCard, queueClientId(QUEUED_AT + 40))

    expect(transcriptReader(inboxDeliveries(inbox))(line)).toEqual([
      {
        at,
        attachments: [],
        card: { notes: [], sender: "alice" },
        dispatchMessageId: "send-1",
        id: "queued",
        kind: "user",
        text: "Ship it.",
        texts: [sendCard],
      },
    ])
  })

  test("a Send the hook delivered as a card is its tagged row, in its words, under its author", async () => {
    const inbox = inboxes()
    const context = await hookContext(inbox, [sendAsCard])

    expect(transcriptReader(inboxDeliveries(inbox))(hookLine(context))).toEqual([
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
  ] as const)(
    "a card of %s the hook delivered is its tagged row",
    async (_, content, card) => {
      const inbox = inboxes()
      const context = await hookContext(inbox, [{ ...sendAsCard, content }])

      expect(transcriptReader(inboxDeliveries(inbox))(hookLine(context))).toEqual([
        { at, card, dispatchMessageId: "send-1", id: "hook:0", kind: "user", text: "Ship it." },
      ])
    },
    150_000,
  )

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

  test("a card's row publishes the tagged heading-plus-body frame, and a person's own message one part", () => {
    const frames: AgentStreamFrame[] = []
    const publisher = new AgentStreamPublisher({
      now: () => 1_000,
      publish: (_subject, payload) => void frames.push(JSON.parse(payload) as AgentStreamFrame),
      transcriptSources: () => ({ kind: "none" }),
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

  test.each([
    [
      "a person's Dispatch message",
      { content: "Ship it.", dispatchMessageId: "send-1" },
      {
        at,
        attachments: [],
        dispatchMessageId: "send-1",
        id: "queued",
        kind: "user",
        text: "Ship it.",
        texts: ["Ship it."],
      },
    ],
    [
      "an issue's card, without its mark",
      {
        content: addCardMarks(
          sendCard,
          { sessionId: "session-1", source: "dispatch", eventId: "event-1", dedupeKey: "key-1" },
          "secret",
        ),
        eventId: "event-1",
      },
      {
        at,
        card: true,
        content: sendCard,
        id: "queued",
        kind: "event",
        origin: "Envoy message from dispatch",
      },
    ],
    [
      "a tagged card that delivers no Dispatch message's words",
      {
        cardDispatchMessageId: "send-1",
        content: "envoy:\n  from: alice\n  message: hi",
      },
      {
        at,
        card: true,
        content: "hi",
        id: "queued",
        kind: "event",
        origin: "Envoy message from alice",
      },
    ],
  ] as const)(
    "%s codex queue was handed is its row",
    (_label, item, row) => {
      const inbox = inboxes()
      recordQueued(inbox, item.content, item, QUEUED_AT)
      const line = userMessageLine("queued", item.content, queueClientId(QUEUED_AT + 40))

      expect(transcriptReader(inboxDeliveries(inbox))(line)).toEqual([row])
    },
    60_000,
  )

  describe("a card codex queue was handed past its bound", () => {
    const body = `${"word ".repeat(20_000)}end`
    const longCard = `envoy:\n  from: dispatch\n  dispatch:\n    type: message.created\n    actor:\n      kind: user\n      id: alice\n    payload:\n      body: ${body}\n  body_note: edited 2026-09-30T01:00:00Z`
    const queue = () => {
      const inbox = inboxes()
      const argument = fitArgument(longCard, join(inbox, "long-messages"))
      const item: CodexInboxItem = { ...sendAsCard, content: longCard }
      recordQueued(inbox, argument, item, QUEUED_AT)
      return { argument, inbox }
    }

    test("is its tagged row in the stored body, read whole from the spill file", () => {
      const { argument, inbox } = queue()
      expect(argument.length).toBeLessThan(longCard.length)
      const line = userMessageLine("queued", argument, queueClientId(QUEUED_AT + 40))

      expect(transcriptReader(inboxDeliveries(inbox))(line)).toEqual([
        {
          at,
          attachments: [],
          card: { notes: ["body_note: edited 2026-09-30T01:00:00Z"], sender: "alice" },
          dispatchMessageId: "send-1",
          id: "queued",
          kind: "user",
          text: body,
          texts: [argument],
        },
      ])
    })

    test.each<[string, (file: string) => void]>([
      ["is gone", (file) => rmSync(file)],
      ["is cut off", (file) => truncateSync(file, 20)],
      ["cannot be read", (file) => blockedPaths().block(file)],
    ])(
      "whose spill file %s is the start Codex got and the spill line, its path hidden",
      (_, lose) => {
        const { argument, inbox } = queue()
        const files = join(inbox, "long-messages")
        const [file = ""] = readdirSync(files)
        lose(join(files, file))
        const line = userMessageLine("queued", argument, queueClientId(QUEUED_AT + 40))

        const [row] = transcriptReader(inboxDeliveries(inbox))(line)
        expect(row?.kind).toBe("user")
        const text = row?.kind === "user" ? row.text : ""
        expect(text.startsWith("word word")).toBe(true)
        expect(text.endsWith(spilledEnding(Buffer.byteLength(longCard), "[local path]"))).toBe(true)
      },
    )
  })

  const delegation =
    "<realtime_delegation>\n  <input>Answer it.</input>\n  <transcript_delta>user: What changed?</transcript_delta>\n</realtime_delegation>"
  const unrecorded = "sender not recorded: a realtime delegation or an app-server input"
  const sessionMeta = (source: string): string =>
    JSON.stringify({ payload: { cwd: "/w", source }, type: "session_meta" })
  test.each([
    ["of no recorded sender in an interactive session", "cli", undefined, unrecorded],
    ["a person's, typed at the terminal", "cli", "8b73ada1-99dd-4315-9f41-a8da79cae2a5", undefined],
    [
      "of a sender not recorded, handed to codex queue with no record",
      "vscode",
      queueClientId(QUEUED_AT),
      "sender not recorded: a person, another session, Dispatch or a notice",
    ],
    ["of no recorded sender in a session codex exec started", "exec", undefined, unrecorded],
    ["of no recorded sender where no session_meta was read", undefined, undefined, unrecorded],
  ] as const)(
    "a whole realtime delegation block is %s",
    (_label, source, clientId, origin) => {
      const read = transcriptReader(inboxDeliveries(inboxes()))
      if (source !== undefined) read(sessionMeta(source))
      const events = read(userMessageLine("delegation", delegation, clientId))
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
    150_000,
  )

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
      const read = transcriptReader(inboxDeliveries(inboxes()))
      const events = [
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
      ].flatMap((line) => read(line))
      expect(events).toEqual([
        ...(source === undefined ? [] : [{ kind: "paths" as const, values: ["/w"] }]),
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
        { at, kind: "turn-ended", outcome: "completed", turnId: "turn-1" },
        { at, kind: "turn-started", turnId: "turn-2" },
        unrecordedRow("next-turn"),
      ])
    },
    150_000,
  )

  test.each([
    "Check the build.",
    "<realtime_delegation>\n  <input>Answer it.</input>",
    `Here is a block:\n${delegation}`,
    `${delegation}\nThese are my words too.`,
  ])(
    "a no-id message that is not one whole delegation block stays the person's: %s",
    (words) => {
      const read = transcriptReader(inboxDeliveries(inboxes()))
      read(sessionMeta("exec"))
      expect(read(userMessageLine("prompt", words))).toEqual([
        { at, attachments: [], id: "prompt", kind: "user", text: words, texts: [words] },
      ])
    },
    150_000,
  )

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
      const inbox = inboxes()
      recordQueued(inbox, delegation, item, QUEUED_AT)
      const read = transcriptReader(inboxDeliveries(inbox))
      read(sessionMeta("exec"))
      const line = userMessageLine("queued", delegation, queueClientId(QUEUED_AT + 40))
      expect(read(line)).toEqual([row])
    },
    150_000,
  )
})

describe("followTranscript", () => {
  test("waits for the file, reads it from the start, then each whole line appended", async () => {
    const path = join(directory, "rollout.jsonl")
    const lines: string[] = []
    const pollMs = 20
    const firstRead = Promise.withResolvers<void>()
    const follower = followTranscript(path, (line) => lines.push(line), {
      caughtUp: firstRead.resolve,
      pollMs,
    })
    try {
      await settled("the follower's first read of the missing transcript", firstRead.promise)
      await span(3 * pollMs, "nothing is delivered while the transcript is missing")
      expect(lines).toEqual([])
      writeFileSync(path, '{"a":1}\n{"b":')
      await until("the first whole line discovered by the poll", () => lines.length >= 1)
      await span(3 * pollMs, "the unfinished line stays unread across polls")
      await settled("the follower to read the unfinished transcript again", follower.read())
      expect(lines).toEqual(['{"a":1}'])
      appendFileSync(path, '2}\n{"c":3}\n')
      await until("the appended whole lines", () => lines.length >= 3)
      expect(lines).toEqual(['{"a":1}', '{"b":2}', '{"c":3}'])
    } finally {
      follower.stop()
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
    const thread = "01a1ecf8-823b-78b3-9c41-2f7d5e8a6b10"
    const day = join(home, "sessions", "2026", "11", "18")
    mkdirSync(day, { recursive: true })
    const file = join(day, `rollout-2026-11-18T04-44-41-${thread}.jsonl`)
    writeFileSync(file, "")
    expect(await findTranscript(home, thread)).toBe(file)
    expect(await findTranscript(home, "01a1ffff-0000-7000-8000-000000000000")).toBeNull()
    expect(await findTranscript(home, "../escape")).toBeNull()
  })
})
