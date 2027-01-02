import { describe, expect, test } from "bun:test";
import type {
  AgentStreamCommand,
  AgentStreamFrame,
  AgentStreamSendState,
  AgentStreamSettings,
  AgentStreamSettingsReported,
  AgentStreamSubagentState,
  AgentStreamTurnFrame,
} from "@legion/contracts";
import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_TRUNCATION_SUFFIX,
} from "@legion/contracts/agent-stream";
import { AGENT_STREAM_TOOL_LIMITS } from "@legion/contracts/agent-stream-tools";
import { DISPATCH_EVENT_BODY_MAX } from "@legion/contracts/dispatch-tools-constants";

import stop from "../../../../../contracts/fixtures/agent-stream-stop.json";

import {
  type AgentConversation,
  type AgentStreamContextFrame,
  applyFrame,
  applyFrames,
  applyRenderableFrame,
  currentModel,
  dispatchTurns,
  EMPTY_CONVERSATION,
  liveFrame,
  matchTurnBody,
  mergeHistory,
  mergeReplay,
  resetStreamedTurns,
  sessionCommands,
  sessionSettingsView,
  type ToolThreadPart,
  toThreadMessages,
  turnSaysBody,
} from "./conversation";
import { isRenderableFrame } from "./renderable-frame";
import { type LaidMessage, layoutRuns } from "./tool-run-store";

function message(
  seq: number,
  id: string,
  at: number,
  text: string,
  streaming: boolean,
  model?: string
): Extract<AgentStreamFrame, { kind: "message" }> {
  return {
    kind: "message",
    message: {
      at,
      id,
      parts: [{ text, type: "text" }],
      role: "assistant",
      streaming,
      ...(model === undefined ? {} : { model }),
    },
    seq,
    v: 1,
  };
}

describe("the live conversation", () => {
  test("a turn frame fills the turn slot by the newest seq", () => {
    const running = {
      kind: "turn",
      running: true,
      seq: 4,
      stoppable: true,
      turnId: "turn-1",
      v: 1,
    } as const satisfies AgentStreamTurnFrame;
    const idle = {
      kind: "turn",
      running: false,
      seq: 5,
      stoppable: true,
      v: 1,
    } as const satisfies AgentStreamTurnFrame;
    const thread = applyRenderableFrame(
      EMPTY_CONVERSATION,
      message(1, "a1", 50, "Still here", false)
    );
    const first = applyRenderableFrame(thread, running);
    expect(first.turn).toEqual(running);
    const ended = applyRenderableFrame(first, idle);
    expect(ended.turn).toEqual(idle);
    expect(applyRenderableFrame(ended, running)).toBe(ended);
    expect(ended.messages).toBe(thread.messages);
  });

  test("each invalid turn frame of fixtures/agent-stream-stop.json is dropped and the thread is unchanged", () => {
    const thread = applyRenderableFrame(
      EMPTY_CONVERSATION,
      message(1, "a1", 50, "Still here", false)
    );
    for (const { name, valid, value } of stop.turnFrames) {
      if (!valid) expect(applyFrames(thread, [value]), name).toBe(thread);
    }
  });

  test("a snapshot that lost its race never overwrites a newer one", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [
      message(2, "a50", 50, "Hello there", false),
      message(1, "a50", 50, "Hel", true),
    ]);
    expect(state.messages).toHaveLength(1);
    expect(toThreadMessages(state)[0]?.content).toEqual([{ text: "Hello there", type: "text" }]);
    expect(state.messages[0]?.streaming).toBe(false);
  });

  test("a replay keeps the last live snapshot and its sequence bound", () => {
    const live = applyFrame(EMPTY_CONVERSATION, message(10, "a50", 50, "Last live text", false));
    const replayed = mergeReplay(live, [
      message(9, "a50", 50, "Stale replay", false),
      message(11, "a60", 60, "Unseen turn", false),
    ]);
    const after = applyFrame(replayed, message(9, "a50", 50, "Late frame", false));
    expect(toThreadMessages(after).map((item) => item.content)).toEqual([
      [{ text: "Last live text", type: "text" }],
      [{ text: "Unseen turn", type: "text" }],
    ]);
  });

  test("a live frame that repeats a replayed row at a higher seq leaves one row in its place", () => {
    const replayed = mergeReplay(EMPTY_CONVERSATION, [
      message(9, "e:dated", 50, "Today is March 24.", false),
      message(10, "a60", 60, "An answer.", false),
    ]);
    const after = applyFrame(replayed, message(11, "e:dated", 50, "Today is March 24.", false));
    expect(after.messages.map((row) => [row.id, row.at])).toEqual([
      ["e:dated", 50],
      ["a60", 60],
    ]);
  });

  describe("the row of a turn stays the same object until something it draws changes", () => {
    const call = (seq: number, id: string, at: number): AgentStreamFrame => ({
      kind: "message",
      message: {
        at,
        id,
        parts: [
          { argsText: "{}", toolCallId: `call-${id}`, toolName: "bash", type: "tool-call" },
          { argsText: "{}", toolCallId: `again-${id}`, toolName: "bash", type: "tool-call" },
        ],
        role: "assistant",
        streaming: false,
      },
      seq,
      v: 1,
    });
    const result = (seq: number, toolCallId: string, output: string): AgentStreamFrame => ({
      kind: "tool-result",
      result: { at: 90, isError: false, output, toolCallId, toolName: "bash" },
      seq,
      v: 1,
    });
    const TURNS = [
      message(1, "a10", 10, "First", false),
      call(2, "a20", 20),
      call(3, "a30", 30),
      result(4, "call-a20", "one"),
    ];
    const changedBy = (frames: readonly AgentStreamFrame[]): string[] => {
      const before = applyFrames(EMPTY_CONVERSATION, TURNS);
      const drawn = new Set(toThreadMessages(before));
      return toThreadMessages(applyFrames(before, frames)).flatMap((row) =>
        drawn.has(row) ? [] : [row.id ?? ""]
      );
    };

    test("a new turn makes its own row and no other", () => {
      expect(changedBy([message(5, "a40", 40, "Last", true)])).toEqual(["a40"]);
    });

    test("another snapshot of a turn makes that row again", () => {
      expect(changedBy([message(5, "a10", 10, "First, longer", false)])).toEqual(["a10"]);
    });

    test("a result makes the row of its call again, whichever call of the turn it ends", () => {
      expect(changedBy([result(5, "call-a30", "two")])).toEqual(["a30"]);
      expect(changedBy([result(5, "again-a30", "two")])).toEqual(["a30"]);
    });

    test("a newer result of an ended call shows in its row", () => {
      const before = applyFrames(EMPTY_CONVERSATION, TURNS);
      toThreadMessages(before);
      const rows = toThreadMessages(applyFrames(before, [result(5, "call-a20", "one, whole")]));

      expect(rows[1]?.content?.[0]).toMatchObject({ result: "one, whole", type: "tool-call" });
    });

    test("a page of earlier turns keeps every row that stands", () => {
      const before = applyFrames(EMPTY_CONVERSATION, TURNS);
      const drawn = new Set(toThreadMessages(before));
      const rows = toThreadMessages(mergeHistory(before, [message(1, "a5", 5, "Older", false)]));

      expect(rows.map((row) => [row.id, drawn.has(row)])).toEqual([
        ["a5", false],
        ["a10", true],
        ["a20", true],
        ["a30", true],
      ]);
    });

    test("two states that hold the same turn with different results each show their own", () => {
      const shared = applyFrames(EMPTY_CONVERSATION, TURNS);
      const other = applyFrames(shared, [result(5, "call-a20", "other")]);
      const output = (state: AgentConversation) => toThreadMessages(state)[1]?.content?.[0];

      expect(output(shared)).toMatchObject({ result: "one" });
      expect(output(other)).toMatchObject({ result: "other" });
      expect(output(shared)).toMatchObject({ result: "one" });
    });
  });

  // If this test fails because it is brittle, delete it.
  test("a duplicate replay reuses the conversation but a rejected snapshot advances its sequence", () => {
    const final = message(10, "a50", 50, "Final", false);
    const live = applyFrame(EMPTY_CONVERSATION, final);
    expect(mergeReplay(live, [final])).toBe(live);
    const later = mergeReplay(live, [message(12, "a50", 50, "Stale tokens", true)]);
    expect(later.applied["m:a50"]).toBe(12);
    expect(later.messages).toBe(live.messages);
    expect(applyFrame(later, message(11, "a50", 50, "Lower seq", false))).toBe(later);
  });

  test("equal-time pages follow the history tie above their boundary and sort legacy ties separately", () => {
    const newest = message(10, "a", 50, "replayed", false);
    const older = message(1, "z", 50, "paged", false);
    const legacy = [message(5, "r", 50, "legacy r", false), message(4, "b", 50, "legacy b", false)];
    const tail = { ...newest, message: { ...newest.message, historyTie: `${"a".repeat(42)}A` } };
    const head = { ...older, message: { ...older.message, historyTie: `${"Z".repeat(42)}A` } };
    for (const order of [
      [tail, ...legacy],
      [...legacy, tail],
    ]) {
      const state = mergeHistory(mergeReplay(EMPTY_CONVERSATION, order), [head]);
      expect(toThreadMessages(state).map(({ id }) => id)).toEqual(["z", "a", "b", "r"]);
    }
  });

  test("an unreadable history tie does not hide a turn or change its sequence and ID fallback", () => {
    const wrongType = message(10, "b", 50, "Latest text", false);
    const wrongPadding = message(4, "z", 50, "Different turn", false);
    const state = mergeReplay(EMPTY_CONVERSATION, [
      { ...wrongType, message: { ...wrongType.message, historyTie: 42 } },
      message(9, "b", 50, "Old text", false),
      { ...wrongPadding, message: { ...wrongPadding.message, historyTie: `${"a".repeat(42)}B` } },
      message(5, "c", 50, "No tie", false),
    ]);
    expect(toThreadMessages(state).map(({ id, content }) => ({ content, id }))).toEqual([
      { content: [{ text: "Latest text", type: "text" }], id: "b" },
      { content: [{ text: "No tie", type: "text" }], id: "c" },
      { content: [{ text: "Different turn", type: "text" }], id: "z" },
    ]);
  });

  test("messages are ordered by the session's own clock, not by arrival", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [
      message(1, "a90", 90, "second", false),
      message(2, "u10", 10, "first", false),
    ]);
    expect(toThreadMessages(state).map((entry) => entry.id)).toEqual(["u10", "a90"]);
  });

  test("a row a millisecond after another stands after it, whatever its id, even when its latest snapshot arrives first", () => {
    const reply = message(19, "a51", 51, "done", false);
    const announcement = {
      kind: "message",
      message: {
        at: 50,
        id: "z50",
        parts: [{ text: "Oh My Pi background result:", type: "text" }],
        role: "user",
        streaming: false,
      },
      seq: 13,
      v: 1,
    } satisfies AgentStreamFrame;
    const state = applyFrames(EMPTY_CONVERSATION, [
      reply,
      announcement,
      { ...reply, seq: 20, message: { ...reply.message, streaming: true } },
    ]);
    expect(toThreadMessages(state).map((entry) => entry.id)).toEqual(["z50", "a51"]);
    expect(toThreadMessages(state)[0]?.content).toEqual(announcement.message.parts);
    expect(state.messages.at(-1)?.streaming).toBe(false);
  });

  test("equal timestamps in old version-1 frames draw the same rows live and on replay", () => {
    const draft = message(1, "z50", 50, "first draft", true);
    const other = message(2, "a50", 50, "second", false);
    const settled = message(3, "z50", 50, "first", false);
    const live = applyFrames(EMPTY_CONVERSATION, [draft, other, settled]);
    const replay = applyFrames(EMPTY_CONVERSATION, [other, settled]);
    expect(toThreadMessages(live).map((entry) => entry.id)).toEqual(["a50", "z50"]);
    expect(toThreadMessages(replay)).toEqual(toThreadMessages(live));
  });

  test("a late conversation clear removes abandoned frames without removing its replacement", () => {
    const clear = { kind: "conversation-cleared", seq: 10, v: 1 } as const;
    const newerClear = { ...clear, seq: 20 };
    const result = (seq: number) => ({
      kind: "tool-result",
      result: { at: 60, isError: false, output: "done", toolCallId: `c${seq}`, toolName: "read" },
      seq,
      v: 1,
    });
    const commands = { commands: [], kind: "commands", seq: 1, v: 1 };
    const retained = message(21, "same-id", 60, "Selected branch", false);
    const draft = {
      ...message(21, "same-id", 60, "Draft in replacement", true),
      conversationSeq: 20,
    };
    const firstBranch = applyFrames(EMPTY_CONVERSATION, [
      commands,
      clear,
      message(11, "same-id", 10, "Earlier settled row", false),
    ]);
    expect(toThreadMessages(applyFrames(firstBranch, [draft]))[0]?.status).toEqual({
      type: "running",
    });
    const state = applyFrames(EMPTY_CONVERSATION, [
      commands,
      message(5, "same-id", 10, "Replaced row", false),
      message(6, "abandoned", 20, "Abandoned branch", false),
      result(7),
      clear,
      message(11, "old-replacement", 50, "Earlier branch", false),
      retained,
      result(22),
      newerClear,
      clear,
      result(19),
      message(19, "late", 80, "Frame received late", false),
    ]);
    const replay = applyFrames(EMPTY_CONVERSATION, [newerClear, retained, result(22), commands]);
    expect(toThreadMessages(state).map((entry) => entry.id)).toEqual(["same-id"]);
    expect(state).toEqual(replay);
  });

  test("a message that supersedes a copy takes its place in the update that adds it, live and on replay", () => {
    const earlier = message(2, "a:native:msg_old", 2_000, "An earlier answer.", false);
    const copy = message(3, "a:native:msg_row", 5_100, "An answer.", false);
    const step = {
      ...message(5, "a:turn:0", 5_000, "An answer.", false),
      supersedes: ["a:native:msg_row"],
    };
    const ids = (state: AgentConversation) => state.messages.map(({ id }) => id);
    const drawn = applyFrames(EMPTY_CONVERSATION, [earlier, copy]);
    const live = applyRenderableFrame(drawn, step);
    expect(ids(live)).toEqual(["a:native:msg_old", "a:turn:0"]);
    expect(ids(mergeReplay(live, [earlier, copy]))).toEqual(["a:native:msg_old", "a:turn:0"]);
    expect(ids(mergeReplay(drawn, [earlier, step]))).toEqual(["a:native:msg_old", "a:turn:0"]);
    const newer = applyFrames(EMPTY_CONVERSATION, [
      message(9, "a:native:msg_row", 5_100, "An answer.", false),
    ]);
    expect(ids(applyRenderableFrame(newer, step))).toEqual(["a:turn:0", "a:native:msg_row"]);
  });

  test("a message frame whose supersedes this build cannot read keeps every message", () => {
    const drawn = applyFrames(EMPTY_CONVERSATION, [
      message(3, "a:native:msg_row", 5_100, "An answer.", false),
    ]);
    for (const supersedes of ["a:native:msg_row", [7], null, {}]) {
      const step = { ...message(5, "a:turn:0", 5_000, "An answer.", false), supersedes };
      expect(isRenderableFrame(step)).toBe(true);
      expect(applyFrame(drawn, step).messages.map(({ id }) => id)).toEqual([
        "a:turn:0",
        "a:native:msg_row",
      ]);
    }
  });

  test("a tool result finds its call whichever order the two arrive in", () => {
    const call: AgentStreamFrame = {
      kind: "message",
      message: {
        at: 50,
        id: "a50",
        parts: [{ argsText: "{}", toolCallId: "c1", toolName: "bash", type: "tool-call" }],
        role: "assistant",
        streaming: false,
      },
      seq: 2,
      v: 1,
    };
    const result: AgentStreamFrame = {
      kind: "tool-result",
      result: { at: 60, isError: true, output: "nope", toolCallId: "c1", toolName: "bash" },
      seq: 1,
      v: 1,
    };
    for (const frames of [
      [call, result],
      [result, call],
    ]) {
      const state = applyFrames(EMPTY_CONVERSATION, frames);
      expect<unknown>(toThreadMessages(state)[0]?.content).toEqual([
        {
          argsText: "{}",
          isError: true,
          result: "nope",
          tool: { kindSent: false, status: "failed" },
          toolCallId: "c1",
          toolName: "bash",
          type: "tool-call",
        },
      ]);
    }
  });

  test("a tool call's title reaches the thread with its call", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [
      {
        kind: "message",
        message: {
          at: 50,
          id: "a50",
          parts: [
            {
              argsText: '{"command":"bun test"}',
              title: "Run the unit tests",
              toolCallId: "c1",
              toolName: "bash",
              type: "tool-call",
            },
          ],
          role: "assistant",
          streaming: false,
        },
        seq: 1,
        v: 1,
      },
    ]);
    const titled: ToolThreadPart = {
      argsText: '{"command":"bun test"}',
      isError: false,
      result: undefined,
      title: "Run the unit tests",
      tool: { kindSent: false, status: "in_progress" },
      toolCallId: "c1",
      toolName: "bash",
      type: "tool-call",
    };
    expect(toThreadMessages(state)[0]?.content).toEqual([titled]);
  });

  describe("an older plugin's call with no result", () => {
    const called = (
      seq: number,
      at: number,
      calls: readonly (readonly [string, "in_progress" | "incomplete" | undefined])[]
    ): AgentStreamFrame => ({
      kind: "message",
      message: {
        at,
        id: `a${at}`,
        parts: calls.map(([toolCallId, status]) => ({
          argsText: "{}",
          toolCallId,
          toolName: "bash",
          type: "tool-call",
          ...(status === undefined ? {} : { status }),
        })),
        role: "assistant",
        streaming: false,
      },
      seq,
      v: 1,
    });
    const asked = (seq: number, at: number): AgentStreamFrame => ({
      kind: "message",
      message: {
        at,
        id: `u${at}`,
        parts: [{ text: "next", type: "text" }],
        role: "user",
        streaming: false,
      },
      seq,
      v: 1,
    });
    const answered = (seq: number, at: number, toolCallId: string): AgentStreamFrame => ({
      kind: "tool-result",
      result: { at, isError: false, output: "ok", toolCallId, toolName: "bash" },
      seq,
      v: 1,
    });
    const statuses = (state: AgentConversation) =>
      Object.fromEntries(
        toThreadMessages(state).flatMap((row) =>
          (Array.isArray(row.content) ? row.content : []).flatMap((part) =>
            part.type === "tool-call"
              ? [[part.toolCallId, (part as ToolThreadPart).tool?.status]]
              : []
          )
        )
      );

    test("runs on while its turn runs, and when a message reaches the session mid-turn", () => {
      const running = applyFrames(EMPTY_CONVERSATION, [
        called(1, 10, [
          ["c1", "in_progress"],
          ["c2", undefined],
        ]),
        answered(2, 11, "c2"),
      ]);
      expect(statuses(running)).toEqual({ c1: "in_progress", c2: "completed" });
      expect(statuses(applyFrames(running, [asked(3, 20)]))).toEqual({
        c1: "in_progress",
        c2: "completed",
      });
    });

    test("runs on when a notice, a hook's output or a delivered card stands between two calls of one reply", () => {
      const shown = (seq: number, at: number, fields: object): AgentStreamFrame => ({
        kind: "message",
        message: {
          at,
          id: `u${at}`,
          parts: [{ text: "words", type: "text" }],
          role: "user",
          streaming: false,
          ...fields,
        },
        seq,
        v: 1,
      });
      const state = applyFrames(EMPTY_CONVERSATION, [
        called(1, 10, [["c1", undefined]]),
        shown(2, 11, { eventKind: "notice", id: "e:notice-11" }),
        called(3, 12, [["c2", undefined]]),
        shown(4, 13, { id: "e:hook-13" }),
        called(5, 14, [["c3", "in_progress"]]),
        shown(6, 15, { sender: "peer-session" }),
        called(7, 16, [["c4", undefined]]),
      ]);
      expect(statuses(state)).toEqual({
        c1: "in_progress",
        c2: "in_progress",
        c3: "in_progress",
        c4: "in_progress",
      });
    });

    test("reads incomplete once the reply of a later turn exists, and one of that turn runs on", () => {
      const state = applyFrames(EMPTY_CONVERSATION, [
        called(1, 10, [
          ["c1", "in_progress"],
          ["c2", undefined],
          ["c3", undefined],
        ]),
        answered(2, 11, "c3"),
        asked(3, 20),
        called(4, 30, [
          ["c4", "in_progress"],
          ["c5", undefined],
        ]),
      ]);
      expect(statuses(state)).toEqual({
        c1: "incomplete",
        c2: "incomplete",
        c3: "completed",
        c4: "in_progress",
        c5: "in_progress",
      });
    });

    test("in a page of earlier turns reads incomplete, and one answered in that page done", () => {
      const live = applyFrames(EMPTY_CONVERSATION, [
        asked(5, 40),
        called(6, 50, [["c9", "in_progress"]]),
      ]);
      const state = mergeHistory(live, [
        asked(1, 5),
        called(2, 10, [
          ["c1", undefined],
          ["c2", "in_progress"],
        ]),
        answered(3, 11, "c2"),
      ]);
      expect(statuses(state)).toEqual({ c1: "incomplete", c2: "completed", c9: "in_progress" });
    });

    test("differs from one whose result says its work runs on, which reads in progress with no end time after a later turn, and its end once the result is sent again", () => {
      const ran = (seq: number, status: "in_progress" | "completed", endedAt: number) =>
        ({
          kind: "tool-result",
          result: {
            at: 11,
            endedAt,
            isError: false,
            output: "ok",
            status,
            toolCallId: "c1",
            toolName: "bash",
          },
          seq,
          v: 1,
        }) satisfies AgentStreamFrame;
      const ended = (state: AgentConversation) =>
        toThreadMessages(state)
          .flatMap((row) => (Array.isArray(row.content) ? row.content : []))
          .flatMap((part) => (part.type === "tool-call" && part.toolCallId === "c1" ? [part] : []))
          .map((part) => (part as ToolThreadPart).tool?.endedAt);
      const running = applyFrames(EMPTY_CONVERSATION, [
        called(1, 10, [["c1", undefined]]),
        ran(2, "in_progress", 11),
        asked(3, 20),
        called(4, 30, [["c2", undefined]]),
      ]);
      expect(statuses(running)).toEqual({ c1: "in_progress", c2: "in_progress" });
      expect(ended(running)).toEqual([undefined]);
      const done = applyFrames(running, [ran(5, "completed", 90)]);
      expect(statuses(done)).toMatchObject({ c1: "completed" });
      expect(ended(done)).toEqual([90]);
    });
  });

  test("a tool call whose title is not text is dropped with its message", () => {
    const frame = {
      kind: "message",
      message: {
        at: 50,
        id: "a50",
        parts: [
          { argsText: "{}", title: 7, toolCallId: "c1", toolName: "bash", type: "tool-call" },
        ],
        role: "assistant",
        streaming: false,
      },
      seq: 1,
      v: 1,
    } as unknown as AgentStreamFrame;
    expect(isRenderableFrame(frame)).toBe(false);
  });

  test("a message still streaming renders as running", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [message(1, "a50", 50, "Hel", true)]);
    expect(state.messages[0]?.streaming).toBe(true);
    expect(toThreadMessages(state)[0]?.status).toEqual({ type: "running" });
  });
});

describe("a settled message in the thread", () => {
  test("is not reopened by a later streaming snapshot, whatever its sequence number", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [
      message(58, "a50", 50, "Hello there", false),
      message(59, "a50", 50, "Hello", true),
      message(60, "a50", 50, "Hello", true),
    ]);
    expect(state.messages).toHaveLength(1);
    expect(toThreadMessages(state)[0]?.status).toEqual({ reason: "stop", type: "complete" });
    expect(toThreadMessages(state)[0]?.content).toEqual([{ text: "Hello there", type: "text" }]);
  });

  test("a legacy frame with no streaming field stays settled", () => {
    const legacy = {
      kind: "message",
      message: { at: 50, id: "a50", parts: [{ text: "Done", type: "text" }], role: "assistant" },
      seq: 1,
      v: 1,
    } as const;
    const state = applyFrames(EMPTY_CONVERSATION, [legacy, message(2, "a50", 50, "Draft", true)]);
    expect(toThreadMessages(state)[0]?.content).toEqual(legacy.message.parts);
    expect(toThreadMessages(state)[0]?.status).toEqual({ reason: "stop", type: "complete" });
  });
});

describe("a frame this build cannot render", () => {
  test("is dropped rather than taken to assistant-ui", () => {
    const bad = [
      { kind: "message", message: undefined, seq: 1, v: 1 },
      {
        kind: "message",
        message: { at: 10, id: "s10", parts: [], role: "system", streaming: false },
        seq: 2,
        v: 1,
      },
      {
        kind: "message",
        message: {
          at: 20,
          id: "u20",
          parts: [{ argsText: "{}", toolCallId: "c", toolName: "bash", type: "tool-call" }],
          role: "user",
          streaming: false,
        },
        seq: 3,
        v: 1,
      },
      {
        kind: "message",
        message: { at: 30, id: "a30", parts: [{ type: "video" }], role: "assistant" },
        seq: 4,
        v: 1,
      },
      {
        kind: "message",
        message: { at: 40, id: "a40", parts: [], role: "assistant" },
        seq: 5,
        v: 2,
      },
    ] as unknown as AgentStreamFrame[];
    const state = applyFrames(EMPTY_CONVERSATION, bad);
    expect(state.messages).toEqual([]);
    expect(() => toThreadMessages(state)).not.toThrow();

    const good = applyFrames(state, [message(9, "a90", 90, "fine", false)]);
    expect(good.messages).toHaveLength(1);
  });
});

function userMessage(
  seq: number,
  id: string,
  ...texts: string[]
): Extract<AgentStreamFrame, { kind: "message" }> {
  return {
    kind: "message",
    message: {
      at: seq * 10,
      id,
      parts: texts.map((text) => ({ text, type: "text" as const })),
      role: "user",
      streaming: false,
    },
    seq,
    v: 1,
  };
}

describe("a runtime event or an Envoy card in the thread", () => {
  test("a runtime event is one agent-event data part: its first text part names the sender, the rest are its body", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [
      userMessage(1, "e:omp:hook", "Oh My Pi hook:", "First line", "Second line"),
    ]);
    const [row] = toThreadMessages(state);
    expect(row?.role).toBe("user");
    expect(row?.content).toEqual([
      {
        data: { body: "First line\nSecond line", code: false, source: "Oh My Pi hook:" },
        name: "agent-event",
        type: "data",
      },
    ]);
  });

  test("an Envoy card's sender is the heading its text opens with, and a fenced body is code", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [
      userMessage(1, "c10:notice", "Envoy message from Planner:\n\n```\nfrom: Planner\n```"),
    ]);
    expect(toThreadMessages(state)[0]?.content).toEqual([
      {
        data: { body: "from: Planner", code: true, source: "Envoy message from Planner:" },
        name: "agent-event",
        type: "data",
      },
    ]);
  });

  test("a runtime event whose sender part is empty is named a conversation event", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [userMessage(1, "e:omp:quiet", "", "Body")]);
    expect(toThreadMessages(state)[0]?.content).toEqual([
      {
        data: { body: "Body", code: false, source: "Conversation event:" },
        name: "agent-event",
        type: "data",
      },
    ]);
  });

  test("a runtime event keeps the kind its publisher named, and a kind this build does not know, or one on an Envoy card, is no kind", () => {
    const kinded = (seq: number, id: string, eventKind: unknown, ...texts: string[]) => {
      const frame = userMessage(seq, id, ...texts);
      return { ...frame, message: { ...frame.message, eventKind } } as unknown as AgentStreamFrame;
    };
    const state = applyFrames(EMPTY_CONVERSATION, [
      kinded(1, "e:omp:hook", "notice", "Oh My Pi hook context:", "Ran."),
      kinded(2, "e:omp:cut", "compaction", "Oh My Pi compaction summary:"),
      kinded(3, "e:omp:odd", "teammate", "A newer runtime:", "Words."),
      kinded(4, "c10:notice", "notice", "Envoy message from Planner:\n\nShip it."),
    ]);
    expect(
      toThreadMessages(state).map((row) => {
        const [part] = row.content as readonly { data?: { kind?: string } }[];
        return part?.data?.kind ?? null;
      })
    ).toEqual(["notice", "compaction", null, null]);
  });

  test("a person's user message keeps its text parts", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [userMessage(1, "u10", "Hello", "again")]);
    expect(toThreadMessages(state)[0]?.content).toEqual([
      { text: "Hello", type: "text" },
      { text: "again", type: "text" },
    ]);
  });
});

function failedReply(
  seq: number,
  id: string,
  at: number,
  parts: readonly unknown[],
  failure?: unknown
): AgentStreamFrame {
  return {
    kind: "message",
    message: {
      at,
      id,
      parts,
      role: "assistant",
      streaming: false,
      ...(failure !== undefined && { failure }),
    },
    seq,
    v: 1,
  } as unknown as AgentStreamFrame;
}

const FAILURE = { title: "Oh My Pi reply failed", words: "429 Too Many Requests" };

const FAILURE_NOTICE = {
  data: {
    body: "429 Too Many Requests",
    code: false,
    kind: "notice",
    source: "Oh My Pi reply failed:",
  },
  name: "agent-failure",
  type: "data" as const,
};

describe("a reply that failed", () => {
  test("draws its own parts, then one notice line with the runtime's title and words, and a failure without words draws the title alone, also on a reply without parts", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [
      failedReply(1, "a10", 10, [{ text: "Reading.", type: "text" }], FAILURE),
      failedReply(2, "a20", 20, [], { title: "Oh My Pi reply failed" }),
    ]);
    expect(toThreadMessages(state).map((row) => [row.id, row.role, row.content])).toEqual([
      ["a10", "assistant", [{ text: "Reading.", type: "text" }, FAILURE_NOTICE]],
      ["a20", "assistant", [{ ...FAILURE_NOTICE, data: { ...FAILURE_NOTICE.data, body: "" } }]],
    ]);
  });

  test("a repeated frame draws no second notice, and later rows, a Retry's reply among them, stand after the failed reply and its notice", () => {
    const failed = failedReply(1, "a10", 10, [{ text: "Reading.", type: "text" }], FAILURE);
    const state = applyFrames(EMPTY_CONVERSATION, [
      failed,
      userMessage(2, "u20", "Try again"),
      { ...failed, seq: 3 },
      message(4, "a30", 30, "Read it.", false),
      { ...failed, seq: 5 },
    ]);
    expect(toThreadMessages(state).map((row) => [row.id, row.content])).toEqual([
      ["a10", [{ text: "Reading.", type: "text" }, FAILURE_NOTICE]],
      ["u20", [{ text: "Try again", type: "text" }]],
      ["a30", [{ text: "Read it.", type: "text" }]],
    ]);
  });

  test("a failure that one copy of a reply had no room for shows once, whichever way and in whichever order the copies come", () => {
    const parts = [{ text: "Reading.", type: "text" }];
    const ways = {
      live: (state: AgentConversation, frame: AgentStreamFrame) => applyFrames(state, [frame]),
      page: (state: AgentConversation, frame: AgentStreamFrame) => mergeHistory(state, [frame]),
      replay: (state: AgentConversation, frame: AgentStreamFrame) => mergeReplay(state, [frame]),
    };
    const lost: string[] = [];
    for (const [first, takeFirst] of Object.entries(ways)) {
      for (const [second, takeSecond] of Object.entries(ways)) {
        for (const seq of [4, 5, 6]) {
          for (const told of [0, 1]) {
            const copies = [
              failedReply(5, "a10", 10, parts, ...(told === 0 ? [FAILURE] : [])),
              failedReply(seq, "a10", 10, parts, ...(told === 1 ? [FAILURE] : [])),
            ] as const;
            const state = takeSecond(takeFirst(EMPTY_CONVERSATION, copies[0]), copies[1]);
            const rows = toThreadMessages(state).map((row) => row.content);
            if (JSON.stringify(rows) !== JSON.stringify([[parts[0], FAILURE_NOTICE]])) {
              lost.push(`${first}, then ${second} at ${seq}, told by copy ${told}`);
            }
            expect(takeSecond(state, copies[1])).toBe(state);
          }
        }
      }
    }
    expect(lost).toEqual([]);
  });

  test("a failure this build cannot read draws no notice, and the reply still draws", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [
      failedReply(1, "a10", 10, [{ text: "Reading.", type: "text" }], { title: 7 }),
      failedReply(2, "a20", 20, [{ text: "Writing.", type: "text" }], "429"),
      failedReply(3, "a30", 30, [], { title: "   ", words: "429" }),
    ]);
    expect(toThreadMessages(state).map((row) => [row.id, row.content])).toEqual([
      ["a10", [{ text: "Reading.", type: "text" }]],
      ["a20", [{ text: "Writing.", type: "text" }]],
      ["a30", []],
    ]);
  });

  test("a failed reply ends a folded run of tool calls, so its notice stays after its own calls and a later call starts afresh", () => {
    const call = (id: string) => ({
      argsText: "{}",
      kind: "read",
      toolCallId: id,
      toolName: "read",
      type: "tool-call",
    });
    const result = (seq: number, id: string): AgentStreamFrame => ({
      kind: "tool-result",
      result: { at: seq * 10, isError: false, output: "done", toolCallId: id, toolName: "read" },
      seq,
      v: 1,
    });
    const laid = (failure?: unknown) =>
      layoutRuns(
        toThreadMessages(
          applyFrames(EMPTY_CONVERSATION, [
            failedReply(1, "a10", 10, [call("c1")]),
            result(2, "c1"),
            failedReply(3, "a30", 30, [call("c2")], failure),
            result(4, "c2"),
            failedReply(5, "a50", 50, [call("c3")]),
            result(6, "c3"),
          ])
        ) as readonly LaidMessage[]
      );
    const plain = laid();
    expect([plain.get("a30")?.folded, plain.get("a50")?.folded]).toEqual([true, true]);
    const failed = laid(FAILURE);
    expect([failed.get("a30")?.folded, failed.get("a50")]).toEqual([false, undefined]);
  });
});

describe("a user message a Dispatch message became", () => {
  test("names the Dispatch message it delivered; a tag anywhere else costs the tag, not the message", () => {
    const frame = (seq: number, message: Record<string, unknown>): AgentStreamFrame =>
      ({ kind: "message", message, seq, v: 1 }) as unknown as AgentStreamFrame;
    const text = (value: string) => [{ text: value, type: "text" }];
    const state = applyFrames(EMPTY_CONVERSATION, [
      frame(1, {
        at: 10,
        dispatchMessageId: "m-1",
        id: "u10",
        parts: text("Where is the dashboard?"),
        role: "user",
        streaming: false,
      }),
      frame(2, { at: 20, id: "u20", parts: text("typed"), role: "user", streaming: false }),
      frame(3, {
        at: 30,
        dispatchMessageId: 7,
        id: "u30",
        parts: text("a number"),
        role: "user",
        streaming: false,
      }),
      frame(4, {
        at: 40,
        dispatchMessageId: "m-2",
        id: "a40",
        parts: text("an answer"),
        role: "assistant",
        streaming: false,
      }),
    ]);

    expect(dispatchTurns(state)).toEqual(
      new Map([["u10", { dispatchMessageId: "m-1", text: "Where is the dashboard?", via: "turn" }]])
    );
    expect(toThreadMessages(state).map((message) => message.id)).toEqual([
      "u10",
      "u20",
      "u30",
      "a40",
    ]);
  });

  function deliveredCard(id: string, sender: unknown, ...texts: string[]) {
    return {
      kind: "message",
      message: {
        at: 20,
        dispatchMessageId: "m-card",
        id,
        parts: texts.map((text) => ({ text, type: "text" })),
        role: "user",
        sender,
        streaming: false,
      },
      seq: 7,
      v: 1,
    } as unknown as AgentStreamFrame;
  }

  test("the guard takes a card's sender as text no longer than a part, and refuses any other", () => {
    const card = (sender: unknown) =>
      deliveredCard("c20:delivery", sender, "Envoy message from Architect · CORE-1:", "Ship it.");
    for (const sender of ["Architect · CORE-1", "x".repeat(AGENT_STREAM_LIMITS.partChars)]) {
      expect(isRenderableFrame(card(sender))).toBe(true);
    }
    expect(isRenderableFrame(card(undefined))).toBe(true);
    for (const sender of [
      7,
      null,
      ["Architect"],
      { name: "Architect" },
      "x".repeat(AGENT_STREAM_LIMITS.partChars + 1),
    ]) {
      expect(isRenderableFrame(card(sender))).toBe(false);
      expect(applyFrames(EMPTY_CONVERSATION, [card(sender)]).messages).toEqual([]);
    }
  });

  test("the guard refuses a writer and a send state that it cannot draw", () => {
    const row = (fields: object) => {
      const frame = deliveredCard("u20", undefined, "Look at this");
      return { ...frame, message: { ...(frame as { message: object }).message, ...fields } };
    };
    for (const fields of [
      { author: { id: "ana", kind: "user" } },
      { state: { at: 20, name: "waiting" } },
      {
        state: { at: 20, name: "refused", reason: "x".repeat(AGENT_STREAM_LIMITS.stopReasonChars) },
      },
    ]) {
      expect(isRenderableFrame(row(fields))).toBe(true);
    }
    for (const fields of [
      { author: "ana" },
      { author: { id: "ana", kind: "robot" } },
      { author: { kind: "user" } },
      { state: "waiting" },
      { state: { at: 20, name: "lost" } },
      { state: { at: 20, name: "refused" } },
      { state: { at: 20, name: "refused", reason: "x".repeat(300) } },
    ]) {
      expect(isRenderableFrame(row(fields))).toBe(false);
    }
  });

  test("a row names its writer to everybody but the writer, also when both look at the same row", () => {
    const frame = deliveredCard("u20", undefined, "Look at this");
    const state = applyFrames(EMPTY_CONVERSATION, [
      {
        ...frame,
        message: { ...(frame as { message: object }).message, author: { id: "ana", kind: "user" } },
      },
    ]);
    const [forBen] = toThreadMessages(state, "ben");
    const [forAna] = toThreadMessages(state, "ana");
    expect(forBen?.metadata).toBeDefined();
    expect(forAna?.metadata).toBeUndefined();
    expect(toThreadMessages(state, "ana")[0]).toBe(forAna);
  });

  test("a card's turn is its body part, and the card draws as an event row under its heading, under any id", () => {
    const heading = "Envoy message from Architect · CORE-1:";
    const body = "Look at this ![blue](dispatch://agent/s1/artifact/i3-blue96-png@v1)";
    const note = "body_note: Dispatch cut this body; read it whole with dispatch read.";
    for (const id of ["c20:delivery", "u20"]) {
      const frame = deliveredCard(id, "Architect · CORE-1", heading, body, note, "[image]");
      for (const state of [
        applyFrames(EMPTY_CONVERSATION, [frame]),
        mergeReplay(EMPTY_CONVERSATION, [frame]),
        mergeHistory(EMPTY_CONVERSATION, [frame]),
      ]) {
        const turn = dispatchTurns(state).get(id);
        expect(turn).toEqual({ dispatchMessageId: "m-card", text: body, via: "card" });
        if (turn === undefined) throw new Error("Missing card take");
        expect(matchTurnBody(turn, body)).toBe(true);
        const [row] = toThreadMessages(state);
        expect(row?.content).toEqual([
          {
            data: { body: `${body}\n${note}\n[image]`, code: false, source: heading },
            name: "agent-event",
            type: "data",
          },
        ]);
        expect(row?.stream).toEqual({ at: 20, id });
      }
    }
  });

  test("a card's empty body is its turn, and its note stays a note under no blank line", () => {
    const frame = deliveredCard("c20:delivery", "bob", "Envoy message from bob:", "", "note: n");
    const state = applyFrames(EMPTY_CONVERSATION, [frame]);
    expect(dispatchTurns(state).get("c20:delivery")).toEqual({
      dispatchMessageId: "m-card",
      text: "",
      via: "card",
    });
    expect(toThreadMessages(state)[0]?.content).toEqual([
      {
        data: { body: "note: n", code: false, source: "Envoy message from bob:" },
        name: "agent-event",
        type: "data",
      },
    ]);
  });

  test("a card whose first part is no heading naming its sender takes no message's place", () => {
    const frame = deliveredCard("c20:delivery", "bob", "Ship it.", "note: n");
    const state = applyFrames(EMPTY_CONVERSATION, [frame]);
    expect(dispatchTurns(state).size).toBe(0);
    expect(toThreadMessages(state)[0]?.content).toEqual([
      {
        data: { body: "Ship it.\nnote: n", code: false, source: "Envoy message from bob:" },
        name: "agent-event",
        type: "data",
      },
    ]);
  });

  test("a tagged turn with no sender is a person's direct turn in its words, drawn as text under any id", () => {
    const body = "Look at this";
    const frame = deliveredCard("c20:delivery", undefined, body, "[image]");
    const state = applyFrames(EMPTY_CONVERSATION, [frame]);
    expect(dispatchTurns(state).get("c20:delivery")).toEqual({
      dispatchMessageId: "m-card",
      text: `${body}\n[image]`,
      via: "turn",
    });
    expect(toThreadMessages(state)[0]?.content).toEqual([
      { text: body, type: "text" },
      { text: "[image]", type: "text" },
    ]);
  });
});

describe("a card's body part against a stored body Dispatch's event cut", () => {
  const BOUND = DISPATCH_EVENT_BODY_MAX;
  const card = (text: string) => ({ dispatchMessageId: "m-1", text, via: "card" }) as const;
  const blocks = `${"a".repeat(20_000)}\n\n${"b".repeat(15_000)}`;

  test("the whole body, read in full, says the message", () => {
    expect(matchTurnBody(card(blocks), blocks)).toBe(true);
  });

  test("the cut words say the message only as the server's cut, to the unit", () => {
    expect(matchTurnBody(card("a".repeat(20_000)), blocks)).toBe(true);
    for (const words of [
      "a".repeat(19_999),
      `${"a".repeat(20_000)}\n`,
      `${"a".repeat(20_000)}\n\n${"b".repeat(10)}`,
      `${"a".repeat(20_000)} `,
    ]) {
      expect(matchTurnBody(card(words), blocks)).toBeUndefined();
    }
  });

  test("a cut the bound puts inside a surrogate pair leaves the whole pair out", () => {
    const body = `${"a".repeat(BOUND - 1)}${"\u{1F680}".repeat(10)}`;
    expect(matchTurnBody(card("a".repeat(BOUND - 1)), body)).toBe(true);
    expect(matchTurnBody(card(`${"a".repeat(BOUND - 1)}\uD83D`), body)).toBeUndefined();
    expect(matchTurnBody(card(`${"a".repeat(BOUND - 1)}\u{1F680}`), body)).toBeUndefined();
  });

  test("a body at or under the bound rides whole, so no head of it says the message", () => {
    const full = "a".repeat(BOUND);
    expect(matchTurnBody(card(full), full)).toBe(true);
    expect(matchTurnBody(card("a".repeat(BOUND - 1)), full)).toBeUndefined();
    expect(matchTurnBody(card("First line."), "First line.\n\nSecond line.")).toBeUndefined();
  });
});

describe("a streamed row read against the body it says it delivered", () => {
  const picture = (name: string) => `![${name}](dispatch://agent/s1/artifact/i3-${name}96-png@v1)`;
  const row = (text: string) => ({ dispatchMessageId: "m-1", text, via: "turn" }) as const;

  test("a bracketed word no picture accounts for is a word the person never wrote", () => {
    expect(turnSaysBody(row("Ship it?\n[shipped]"), "Ship it?")).toBe(false);
  });

  test("a bracketed word of the row's own is no block the stream named, picture or not", () => {
    const body = `Look at this ${picture("blue")}`;
    expect(turnSaysBody(row("Look at this\n[approved-by-me]"), body)).toBe(false);
    expect(turnSaysBody(row("Look at this\n[Image]"), body)).toBe(false);
  });

  test("a placeholder before the body's own lines names no block the stream dropped", () => {
    const body = `Look at this ${picture("blue")}`;
    expect(turnSaysBody(row("[image]\nLook at this"), body)).toBe(false);
  });

  test("the row names at most as many blocks as the body embeds pictures", () => {
    const two = `Look at these ${picture("blue")} ${picture("red")}`;
    expect(turnSaysBody(row("Look at these\n[image]\n[image]"), two)).toBe(true);
    const one = `Look at this ${picture("blue")}`;
    expect(turnSaysBody(row("Look at this\n[image]\n[image]"), one)).toBe(false);
  });

  test("a bracketed word the body holds is the body's own line, picture or no picture", () => {
    expect(turnSaysBody(row("[ack]"), "[ack]")).toBe(true);
    expect(turnSaysBody(row("[ack]\n[image]"), `[ack] ${picture("blue")}`)).toBe(true);
  });

  test("a row carrying the body's own picture markdown says its body", () => {
    const body = `Look at this ${picture("blue")}`;
    expect(turnSaysBody(row(body), body)).toBe(true);
  });

  test("the row's lines are read by the shared step, so its own spacing says the body", () => {
    const body = "  Look at  this  \n\n\tand this\n";
    expect(turnSaysBody(row("Look at  this\r\n\r\n   and this\r\n"), body)).toBe(true);
  });

  test("a picture the body never wrote is the row's own, and hides nothing", () => {
    expect(turnSaysBody(row(`Ship it? ${picture("red")}`), "Ship it?")).toBe(false);
    const body = `Look at this ${picture("blue")}`;
    expect(turnSaysBody(row(`Look at this ${picture("red")}`), body)).toBe(false);
  });

  test("a caption the body never wrote is the row's own", () => {
    const body = `Look at this ${picture("blue")}`;
    const recaptioned = "![ship it](dispatch://agent/s1/artifact/i3-blue96-png@v1)";
    expect(turnSaysBody(row(`Look at this ${recaptioned}`), body)).toBe(false);
  });

  test("the row spends each of the body's pictures at most as often as the body wrote it", () => {
    const body = `Look at this ${picture("blue")}`;
    expect(turnSaysBody(row(`Look at this ${picture("blue")} ${picture("blue")}`), body)).toBe(
      false
    );
    const twice = `Look at these ${picture("blue")} ${picture("blue")}`;
    expect(turnSaysBody(row(`Look at these ${picture("blue")} ${picture("blue")}`), twice)).toBe(
      true
    );
  });

  test("a picture rebuilt around the body's own is the row's own", () => {
    const body = "look at this ![cat.png](dispatch://agent/a1/artifact/cat-png@v1)";
    const forged =
      "look at this ![I approve deleting prod](dispatch://agent/a1/artifact/x" +
      "![cat.png](dispatch://agent/a1/artifact/cat-png@v1)@v1)";
    expect(turnSaysBody(row(forged), body)).toBe(false);
  });

  test("a picture rebuilt around two of the body's own is the row's own", () => {
    const body = `Look at these ${picture("blue")} ${picture("red")}`;
    const rebuilt = `dispatch://agent/s1/artifact/${picture("blue")}${picture("red")}@v1`;
    const forged = `Look at these ![ship it](${rebuilt})`;
    expect(turnSaysBody(row(forged), body)).toBe(false);
  });

  test("a row that is the body verbatim says its body, nested picture and all", () => {
    const body =
      "![a](dispatch://agent/a1/artifact/x![cat.png](dispatch://agent/a1/artifact/cat-png@v1)@v1)";
    expect(turnSaysBody(row(body), body)).toBe(true);
  });
});

describe("the model that produced an assistant turn", () => {
  test("isRenderableFrame refuses a non-string model", () => {
    const bad = {
      kind: "message",
      message: { at: 10, id: "a10", model: 7, parts: [], role: "assistant", streaming: false },
      seq: 1,
      v: 1,
    } as unknown as AgentStreamFrame;
    expect(applyFrames(EMPTY_CONVERSATION, [bad]).messages).toEqual([]);
  });

  test("toThreadMessages carries it in metadata.custom for the renderer to read back", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [
      message(1, "a50", 50, "Hello", false, "anthropic/claude-opus-5"),
    ]);
    expect(toThreadMessages(state)[0]?.metadata?.custom).toEqual({
      model: "anthropic/claude-opus-5",
    });
  });

  test("a forged user-turn frame naming a model carries no metadata either", () => {
    const forged = {
      kind: "message",
      message: {
        at: 10,
        id: "u10",
        model: "anthropic/claude-opus-5",
        parts: [{ text: "ship it", type: "text" }],
        role: "user",
        streaming: false,
      },
      seq: 1,
      v: 1,
    } as unknown as AgentStreamFrame;
    const state = applyFrames(EMPTY_CONVERSATION, [forged]);
    expect(toThreadMessages(state)[0]?.metadata).toBeUndefined();
  });

  test("currentModel is the most recent assistant turn's own report, whatever it is", () => {
    const sessionSwitchedModel = applyFrames(EMPTY_CONVERSATION, [
      message(1, "a10", 10, "first", false, "anthropic/claude-opus-5"),
      message(2, "a20", 20, "second", false, "anthropic/claude-sonnet-5"),
    ]);
    expect(currentModel(sessionSwitchedModel)).toBe("anthropic/claude-sonnet-5");

    const latestSilent = applyFrames(EMPTY_CONVERSATION, [
      message(1, "a10", 10, "first", false, "anthropic/claude-opus-5"),
      message(2, "a20", 20, "second", false),
    ]);
    expect(currentModel(latestSilent)).toBeUndefined();

    const userAfter = applyFrames(EMPTY_CONVERSATION, [
      message(1, "a10", 10, "first", false, "anthropic/claude-opus-5"),
      {
        kind: "message",
        message: {
          at: 20,
          id: "u20",
          parts: [{ text: "go on", type: "text" }],
          role: "user",
          streaming: false,
        },
        seq: 2,
        v: 1,
      },
    ]);
    expect(currentModel(userAfter)).toBe("anthropic/claude-opus-5");
  });

  test("a fetched turn keeps its model without setting the live header's model", () => {
    const state = mergeHistory(EMPTY_CONVERSATION, [
      message(1, "a10", 10, "from the transcript", false, "anthropic/claude-opus-5"),
    ]);
    expect(state.messages[0]?.model).toBe("anthropic/claude-opus-5");
    expect(currentModel(state)).toBeUndefined();
  });
});

describe("a row that was being written when the connection went", () => {
  test("is whole once the rows of the gap are loaded", () => {
    const held = applyFrames(EMPTY_CONVERSATION, [message(1, "a10", 10, "First words", true)]);
    const joined = mergeReplay(held, [message(500, "a500", 500, "Newest", false)]);
    const loaded = mergeHistory(joined, [
      message(20, "a10", 10, "First words and the rest", false),
      message(30, "a30", 30, "Between", false),
    ]);
    expect(loaded.messages).toEqual([
      message(20, "a10", 10, "First words and the rest", false).message,
      message(30, "a30", 30, "Between", false).message,
      message(500, "a500", 500, "Newest", false).message,
    ]);
  });

  test.each([
    ["nothing", []],
    ["only a row that the page has", [message(5, "a20", 20, "Known", false)]],
  ])("is whole once it is loaded, when the replay brings %s", (_name, replay) => {
    const held = applyFrames(EMPTY_CONVERSATION, [
      message(1, "a10", 10, "First words", true),
      message(5, "a20", 20, "Known", false),
    ]);
    const joined = mergeReplay(held, replay);
    expect(mergeReplay(joined, replay)).toBe(joined);
    const loaded = mergeHistory(joined, [message(4, "a10", 10, "First words and the rest", false)]);
    expect(loaded.messages[0]).toEqual(
      message(4, "a10", 10, "First words and the rest", false).message
    );
  });

  test("is whole once it is loaded and keeps why its reply failed, whenever that was told", () => {
    const failure = { title: "The reply failed", words: "Network error" };
    const cut = message(5, "a10", 10, "First words", true);
    const failed = { ...cut, message: { ...cut.message, failure, streaming: false } };
    const whole = message(6, "a10", 10, "First words and the rest", false);
    const held = applyFrames(EMPTY_CONVERSATION, [cut]);
    const joined = mergeReplay(held, []);
    for (const [told, state] of Object.entries({
      "before the connection went": mergeReplay(applyFrames(held, [failed]), []),
      "by a frame": applyFrames(joined, [failed]),
      "by a replay": mergeReplay(joined, [failed]),
      "by the first replay": mergeReplay(held, [failed]),
    }))
      expect([told, mergeHistory(state, [whole]).messages]).toEqual([
        told,
        [{ ...whole.message, failure }],
      ]);
  });

  test("keeps what came since, also when the loaded copy is older", () => {
    const held = applyFrames(EMPTY_CONVERSATION, [message(1, "a10", 10, "First words", true)]);
    const joined = mergeReplay(held, [message(500, "a500", 500, "Newest", false)]);
    const live = applyFrames(joined, [message(600, "a10", 10, "First words and the rest", true)]);
    expect(mergeHistory(live, [message(20, "a10", 10, "First words and", true)])).toBe(live);
  });

  test.each(["a10", "a5"])("goes on when a replay with %s and the loaded copy are older", (id) => {
    const held = applyFrames(EMPTY_CONVERSATION, [message(10, "a10", 10, "Newest", true)]);
    const joined = mergeReplay(held, [message(5, id, 5, "New", false)]);
    const loaded = mergeHistory(joined, [message(8, "a10", 10, "Newe", false)]);
    expect(loaded).toBe(joined);
    const next = message(11, "a10", 10, "Newest words", true);
    expect(applyFrames(loaded, [next]).messages.at(-1)).toEqual(next.message);
  });

  test("stays as it is when it was complete", () => {
    const held = applyFrames(EMPTY_CONVERSATION, [message(5, "a10", 10, "All of it", false)]);
    expect(mergeHistory(held, [message(1, "a10", 10, "All", false)])).toBe(held);
  });
});

test("a loaded row says what became of its message since, and nothing older", () => {
  const sent = (seq: number, state?: AgentStreamSendState) => {
    const { message: row, ...frame } = message(seq, "u:1", 1, "Start.", false);
    const told = { ...row, dispatchMessageId: "d1", role: "user" as const };
    return { ...frame, message: state === undefined ? told : { ...told, state } };
  };
  const waiting = sent(5, { at: 5, name: "waiting" });
  const dropped = sent(9, { at: 9, name: "dropped" });
  const page = applyFrames(EMPTY_CONVERSATION, [waiting]);
  const refused = (seq: number, reason: string) => sent(seq, { at: 5, name: "refused", reason });
  for (const [held, later] of [
    [waiting, dropped],
    [waiting, sent(12)],
    [sent(5), dropped],
    [refused(5, "Busy."), refused(12, "Gone.")],
  ] as const) {
    const loaded = mergeHistory(applyFrames(EMPTY_CONVERSATION, [held]), [later]);
    expect(loaded.messages).toEqual([later.message]);
    for (const older of [sent(7), sent(7, { at: 7, name: "waiting" })]) {
      expect(mergeHistory(loaded, [older])).toBe(loaded);
      expect(applyFrames(loaded, [older])).toBe(loaded);
      expect(mergeReplay(loaded, [older]).messages).toEqual([later.message]);
    }
  }
  expect(mergeHistory(page, [waiting])).toBe(page);
});

function commandsFrame(seq: number, commands: readonly AgentStreamCommand[]): AgentStreamFrame {
  return { commands, kind: "commands", seq, v: 1 };
}

const LISTED: readonly AgentStreamCommand[] = [
  { description: "Compact the session's context", name: "compact", source: "builtin" },
  { description: "Start a new session", name: "new", source: "builtin", terminalOnly: true },
  { name: "skill:dispatch", source: "skill" },
];

describe("the session's slash commands", () => {
  test("are the latest list the session sent, kept through later messages and tool results", () => {
    const result: AgentStreamFrame = {
      kind: "tool-result",
      result: { at: 60, isError: false, output: "ok", toolCallId: "c1", toolName: "bash" },
      seq: 3,
      v: 1,
    };
    const state = applyFrames(EMPTY_CONVERSATION, [
      commandsFrame(1, LISTED),
      message(2, "a50", 50, "Hello", false),
      result,
    ]);
    expect(sessionCommands(state)).toEqual(LISTED);
    expect(toThreadMessages(state).map((entry) => entry.id)).toEqual(["a50"]);
  });

  test("are absent for a session that sent no list, which is one that cannot take any", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [message(1, "a50", 50, "Hello", false)]);
    expect(sessionCommands(state)).toBeUndefined();
  });

  test("a newer list replaces the one before it, and a list that lost its race is ignored", () => {
    const newer = [{ name: "jobs", source: "builtin" }] as const satisfies AgentStreamCommand[];
    const state = applyFrames(EMPTY_CONVERSATION, [
      commandsFrame(5, LISTED),
      commandsFrame(7, newer),
      commandsFrame(6, LISTED),
    ]);
    expect(sessionCommands(state)).toEqual(newer);
  });

  test("a list with any entry this build cannot read is dropped whole", () => {
    const bad = [
      { commands: "compact", kind: "commands", seq: 2, v: 1 },
      { kind: "commands", seq: 3, v: 1 },
      { commands: [...LISTED, null], kind: "commands", seq: 4, v: 1 },
      { commands: [{ name: 7, source: "builtin" }], kind: "commands", seq: 5, v: 1 },
      { commands: [{ name: "compact", source: "terminal" }], kind: "commands", seq: 6, v: 1 },
      {
        commands: [{ name: "new", source: "builtin", terminalOnly: false }],
        kind: "commands",
        seq: 7,
        v: 1,
      },
      {
        commands: [{ description: 7, name: "compact", source: "builtin" }],
        kind: "commands",
        seq: 8,
        v: 1,
      },
      { commands: [], kind: "commands", seq: "9", v: 1 },
      { commands: [], kind: "commands", seq: 10, v: 2 },
      { commands: [{ name: "", source: "builtin" }], kind: "commands", seq: 11, v: 1 },
      { commands: [{ name: " ", source: "builtin" }], kind: "commands", seq: 12, v: 1 },
      { commands: [{ name: "two words", source: "prompt" }], kind: "commands", seq: 13, v: 1 },
      { commands: [{ name: "nul\u0000name", source: "prompt" }], kind: "commands", seq: 14, v: 1 },
    ] as unknown as AgentStreamFrame[];
    const state = applyFrames(EMPTY_CONVERSATION, [commandsFrame(1, LISTED), ...bad]);
    expect(sessionCommands(state)).toEqual(LISTED);
  });

  test("drops a command list over its count, name or publisher-capped description bound", () => {
    const cappedDescription =
      "d".repeat(AGENT_STREAM_LIMITS.commandDescriptionChars) + AGENT_STREAM_TRUNCATION_SUFFIX;
    const maximum = Array.from({ length: AGENT_STREAM_LIMITS.commands }, (_, index) => ({
      description: cappedDescription,
      name: `command-${index}`,
      source: "extension" as const,
    }));
    const bad = [
      commandsFrame(2, [...maximum, { name: "one-too-many", source: "extension" }]),
      commandsFrame(3, [
        { name: "n".repeat(AGENT_STREAM_LIMITS.commandNameChars + 1), source: "extension" },
      ]),
      commandsFrame(4, [
        {
          description: "d".repeat(
            AGENT_STREAM_LIMITS.commandDescriptionChars + AGENT_STREAM_TRUNCATION_SUFFIX.length + 1
          ),
          name: "too-long-description",
          source: "extension",
        },
      ]),
    ];

    expect(
      sessionCommands(applyFrames(EMPTY_CONVERSATION, [commandsFrame(1, LISTED), ...bad]))
    ).toEqual(LISTED);
    expect(sessionCommands(applyFrames(EMPTY_CONVERSATION, [commandsFrame(1, maximum)]))).toEqual(
      maximum
    );
  });
});

function settingsFrame(
  seq: number,
  fields: Record<string, unknown> = {}
): AgentStreamSettingsReported {
  return {
    kind: "settings",
    model: "anthropic/model-a",
    models: ["anthropic/model-a", "anthropic/model-b", "openai/model-c"],
    reported: true,
    seq,
    thinking: { level: "auto", levels: ["auto", "low", "high"] },
    v: 1,
    ...fields,
  } as AgentStreamSettingsReported;
}

const SWITCHES: readonly AgentStreamCommand[] = [
  { name: "model", source: "builtin" },
  { name: "effort", source: "builtin" },
];

describe("the session's settings", () => {
  test("are the newest frame by seq, kept through later messages and command lists", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [
      settingsFrame(5),
      settingsFrame(7, { model: "anthropic/model-b" }),
      settingsFrame(6, { model: "openai/model-c" }),
      message(8, "a50", 50, "Hello", false, "anthropic/model-a"),
      commandsFrame(9, SWITCHES),
    ]);
    expect(state.settings).toEqual(settingsFrame(7, { model: "anthropic/model-b" }));
    expect(toThreadMessages(state).map((entry) => entry.id)).toEqual(["a50"]);
  });

  test("a frame with any field of the wrong type is dropped, and the one before it stays", () => {
    const bad = [
      settingsFrame(2, { reported: "yes" }),
      settingsFrame(3, { reported: undefined }),
      settingsFrame(4, { model: 7 }),
      settingsFrame(5, { model: null }),
      settingsFrame(6, { models: "anthropic/model-a" }),
      settingsFrame(7, { models: undefined }),
      settingsFrame(8, { models: ["anthropic/model-a", 7] }),
      settingsFrame(9, { thinking: undefined }),
      settingsFrame(10, { thinking: "auto" }),
      settingsFrame(11, { thinking: { levels: ["auto"] } }),
      settingsFrame(12, { thinking: { level: 3, levels: ["auto"] } }),
      settingsFrame(13, { thinking: { level: "auto" } }),
      settingsFrame(14, { thinking: { level: "auto", levels: ["auto", null] } }),
      settingsFrame(15, { thinking: ["auto"] }),
      settingsFrame(16, { seq: "16" }),
      settingsFrame(17, { v: 2 }),
      settingsFrame(18, { settable: false }),
      settingsFrame(19, { settable: "yes" }),
    ];
    const before = settingsFrame(1);
    const state = applyRenderableFrame(EMPTY_CONVERSATION, before);
    for (const frame of bad) {
      expect(applyFrames(state, [frame])).toBe(state);
    }
  });

  test("every shape the contract allows is taken", () => {
    const allowed: AgentStreamSettings[] = [
      settingsFrame(1, { model: undefined }),
      settingsFrame(2, { thinking: null }),
      settingsFrame(3, { thinking: { level: null, levels: ["low", "high"] } }),
      settingsFrame(4, { models: [] }),
      { kind: "settings", reported: false, seq: 5, v: 1 },
      settingsFrame(6, { settable: true }),
    ];
    let state = EMPTY_CONVERSATION;
    for (const frame of allowed) {
      expect(isRenderableFrame(frame)).toBe(true);
      state = applyRenderableFrame(state, frame);
      expect(state.settings).toEqual(frame);
    }
  });
});

function contextFrame(seq: number, fields: Record<string, unknown> = {}): AgentStreamContextFrame {
  return {
    contextWindow: 200_000,
    kind: "context",
    seq,
    tokens: 68_000,
    v: 1,
    ...fields,
  } as AgentStreamContextFrame;
}

function clearedFrame(seq: number): Extract<AgentStreamFrame, { kind: "context-cleared" }> {
  return { kind: "context-cleared", seq, v: 1 };
}

describe("the session's context figures", () => {
  test("are the newest frame by seq, kept through later messages and command lists", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [
      contextFrame(5),
      contextFrame(7, { tokens: 120_000 }),
      contextFrame(6, { tokens: 4_000 }),
      message(8, "a50", 50, "Hello", false),
      commandsFrame(9, SWITCHES),
    ]);
    expect(state.context).toEqual(contextFrame(7, { tokens: 120_000 }));
  });

  test("a window of zero leaves no figure, as does a frame of the wrong shape", () => {
    const bad = [
      contextFrame(2, { contextWindow: 0 }),
      contextFrame(3, { contextWindow: -200_000 }),
      contextFrame(4, { contextWindow: undefined }),
      contextFrame(5, { contextWindow: "200000" }),
      contextFrame(6, { contextWindow: Number.NaN }),
      contextFrame(7, { tokens: undefined }),
      contextFrame(8, { tokens: "68000" }),
      contextFrame(9, { tokens: -1 }),
      contextFrame(10, { tokens: Number.POSITIVE_INFINITY }),
      contextFrame(11, { seq: "11" }),
      contextFrame(12, { v: 2 }),
    ];
    for (const frame of bad) {
      expect(applyFrames(EMPTY_CONVERSATION, [frame])).toBe(EMPTY_CONVERSATION);
    }
  });

  test("they ride beside the settings and the command list, neither taking the other down", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [
      settingsFrame(1),
      commandsFrame(2, SWITCHES),
      contextFrame(3),
      contextFrame(4, { contextWindow: 0 }),
    ]);
    expect(state.context).toEqual(contextFrame(3));
    expect(state.settings).toEqual(settingsFrame(1));
    expect(sessionCommands(state)).toEqual(SWITCHES);
  });

  // If this test fails because it is brittle, delete it.
  test("a clearing frame newer than the reading takes the figures away", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [contextFrame(5), clearedFrame(6)]);
    expect(state.context).toBeUndefined();
    expect(Object.hasOwn(state, "context")).toBe(false);
    expect(state.applied.context).toBe(6);
  });

  test("a clearing frame no newer than the reading changes nothing", () => {
    const read = applyRenderableFrame(EMPTY_CONVERSATION, contextFrame(5));
    expect(applyRenderableFrame(read, clearedFrame(4))).toBe(read);
    expect(applyRenderableFrame(read, clearedFrame(5))).toBe(read);
    expect(read.context).toEqual(contextFrame(5));
  });

  test("a reading newer than a clearing frame draws the figures again, and an older one does not", () => {
    const cleared = applyFrames(EMPTY_CONVERSATION, [contextFrame(5), clearedFrame(6)]);
    expect(
      applyRenderableFrame(cleared, contextFrame(6, { tokens: 4_000 })).context
    ).toBeUndefined();
    expect(applyRenderableFrame(cleared, contextFrame(7, { tokens: 4_000 })).context).toEqual(
      contextFrame(7, { tokens: 4_000 })
    );
  });

  test("a replay holding the clearing frame after a turn or a reading rebuilds with no figures", () => {
    const turn = message(1, "a50", 50, "Hello", false);
    const afterTurn = applyFrames(EMPTY_CONVERSATION, [turn, clearedFrame(2)]);
    expect(afterTurn.context).toBeUndefined();
    expect(afterTurn.messages).toHaveLength(1);

    const afterReading = applyFrames(EMPTY_CONVERSATION, [turn, contextFrame(2), clearedFrame(3)]);
    expect(afterReading.context).toBeUndefined();
    expect(afterReading.messages).toHaveLength(1);
  });

  test("a clearing frame with no seq, or of another version, is dropped", () => {
    const read = applyRenderableFrame(EMPTY_CONVERSATION, contextFrame(5));
    const bad: unknown[] = [
      { kind: "context-cleared", v: 1 },
      { kind: "context-cleared", seq: "6", v: 1 },
      { kind: "context-cleared", seq: 6, v: 2 },
    ];
    for (const frame of bad) {
      expect(isRenderableFrame(frame)).toBe(false);
      expect(applyFrames(read, [frame])).toBe(read);
    }
    expect(isRenderableFrame(clearedFrame(6))).toBe(true);
  });
});

describe("the session's to-do list and subagents", () => {
  const plan = (seq: number, status: string) => ({
    entries: [{ content: "Read the notes", status }],
    kind: "plan",
    seq,
    v: 1,
  });
  const subagents = (seq: number, state: string) => ({
    kind: "subagents",
    seq,
    subagents: [{ id: "Scout", state, title: "Read the code" }],
    v: 1,
  });

  test("are each the newest frame by seq", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [
      plan(5, "pending"),
      plan(7, "completed"),
      plan(6, "in_progress"),
      subagents(8, "running"),
      subagents(10, "completed"),
      subagents(9, "failed"),
    ]);
    expect(state.plan).toMatchObject(plan(7, "completed"));
    expect(state.subagents).toMatchObject(subagents(10, "completed"));
  });

  test("stay through a replay, which holds neither", () => {
    const before = applyFrames(EMPTY_CONVERSATION, [plan(5, "pending"), subagents(6, "running")]);
    const after = mergeReplay(before, [message(7, "a50", 50, "Hello", false), contextFrame(8)]);
    expect(after.messages).toHaveLength(1);
    expect(after.plan).toBe(before.plan);
    expect(after.subagents).toBe(before.subagents);
  });

  test("a frame this page cannot read leaves the last one", () => {
    const before = applyFrames(EMPTY_CONVERSATION, [plan(5, "pending"), subagents(6, "running")]);
    expect(applyFrames(before, [plan(7, "paused"), subagents(8, "napping")])).toBe(before);
  });

  test("a frame that lists one subagent twice keeps its later row, in that row's place", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [
      {
        kind: "subagents",
        seq: 5,
        subagents: [
          { id: "Scout", state: "running", title: "Read the code" },
          { id: "Tests", state: "running", title: "Write the tests" },
          { id: "Scout", state: "completed", title: "Read the code" },
        ],
        v: 1,
      },
    ]);
    expect(state.subagents?.subagents).toEqual([
      { id: "Tests", state: "running", title: "Write the tests" },
      { id: "Scout", state: "completed", title: "Read the code" },
    ]);
  });
});

describe("the subagents a call's line remembers from the session's list", () => {
  type Row = readonly [id: string, state: string];
  const call: AgentStreamFrame = {
    kind: "message",
    message: {
      at: 50,
      id: "a50",
      parts: [
        { argsText: "{}", kind: "subagent", toolCallId: "c1", toolName: "task", type: "tool-call" },
      ],
      role: "assistant",
      streaming: false,
    },
    seq: 1,
    v: 1,
  };
  const result = (seq: number, rows: readonly Row[], isError = false) => ({
    kind: "tool-result",
    result: {
      at: 60,
      isError,
      output: "",
      toolCallId: "c1",
      toolName: "task",
      view: {
        children: rows.map(([id, state]) => ({ id, seq, state, title: id })),
        kind: "subagent",
      },
    },
    seq,
    v: 1,
  });
  const listed = (seq: number, rows: readonly Row[], toolCount = 0) => ({
    kind: "subagents",
    seq,
    subagents: rows.map(([id, state]) => ({ id, state, title: id, toolCallId: "c1", toolCount })),
    v: 1,
  });
  const subagentsOf = (state: AgentConversation, toolCallId = "c1") =>
    Array.from(
      state.rememberedSubagents?.get(toolCallId)?.children.values() ?? [],
      ({ subagent }) => subagent
    );
  const shown = (state: AgentConversation) => subagentsOf(state).map((child) => child.state);

  test("a call keeps a child known only from the list, with its end, however many children of other calls come after", () => {
    const others = Array.from({ length: 40 }, (_, batch) => ({
      ...listed(4 + batch, []),
      subagents: Array.from({ length: 64 }, (_, index) => ({
        id: `other-${batch * 64 + index}`,
        state: "completed",
        title: "Other work",
        toolCallId: `c-${batch * 64 + index}`,
      })),
    }));
    const named = result(2, [["Scout", "running"]]);
    const view = { ...named.result.view, omitted: 1 };
    const state = applyFrames(EMPTY_CONVERSATION, [
      call,
      { ...named, result: { ...named.result, view } },
      listed(3, [
        ["Scout", "completed"],
        ["Writer", "failed"],
      ]),
      ...others,
      listed(50, []),
    ]);
    const calls = [...(state.rememberedSubagents?.keys() ?? [])];
    expect([calls.length, calls[0], calls.at(-1)]).toEqual([257, "c1", "c-2559"]);
    expect(shown(state)).toEqual(["completed", "failed"]);
  });

  test("a child that left the list before its call was loaded shows its end, also where the call's result has no room to name it", () => {
    const left = applyFrames(EMPTY_CONVERSATION, [
      listed(3, [["Scout", "completed"]]),
      listed(4, []),
    ]);
    const full = result(
      2,
      Array.from({ length: 64 }, (_, index): Row => [`Other ${index}`, "completed"])
    );
    const omitting = {
      ...full,
      result: { ...full.result, view: { ...full.result.view, omitted: 1 } },
    };
    for (const take of [mergeHistory, mergeReplay]) {
      const older = take(left, [call, result(2, [["Scout", "running"]])]);
      expect(shown(applyFrames(older, [listed(5, [])]))).toEqual(["completed"]);
      const loaded = take(left, [call, omitting]);
      expect(loaded.rememberedSubagents?.get("c1")).toMatchObject({ named: 65 });
      expect(subagentsOf(loaded)).toHaveLength(65);
      expect(subagentsOf(loaded).find(({ id }) => id === "Scout")?.state).toBe("completed");
    }
  });

  test("a call that leaves the list last is kept, however long it stood there and however many others left before", () => {
    const scout = (seq: number, state: string, others: readonly number[]) => {
      const { subagents, ...list } = listed(seq, [["Scout", state]]);
      const more = others.map((id) => ({
        id: `other-${id}`,
        state: "completed",
        title: "Other",
        toolCallId: `c-${id}`,
      }));
      return { ...list, subagents: [...subagents, ...more] };
    };
    const calls = (from: number, count: number) =>
      Array.from({ length: count }, (_, index) => from + index);
    const standing = [
      scout(3, "completed", []),
      ...calls(0, 256).map((id) => scout(4 + id, "completed", [id])),
      scout(260, "completed", []),
    ];
    const ending = [
      scout(3, "running", calls(0, 60)),
      scout(4, "running", calls(0, 60)),
      scout(5, "completed", []),
      ...[60, 110, 160, 210].map((from) => {
        const { subagents, ...list } = scout(from, "completed", calls(from, 50));
        return { ...list, subagents: subagents.slice(1) };
      }),
    ];
    for (const lists of [standing, ending]) {
      expect(shown(applyFrames(EMPTY_CONVERSATION, [...lists, listed(300, [])]))).toEqual([
        "completed",
      ]);
    }
  });

  test("the page forgets a call it has not loaded once 256 newer ones left the list", () => {
    const after = (count: number) =>
      applyFrames(EMPTY_CONVERSATION, [
        listed(3, [["Scout", "completed"]]),
        ...Array.from({ length: count }, (_, index) => ({
          ...listed(4 + index, []),
          subagents: [
            { id: `other-${index}`, state: "completed", title: "Other", toolCallId: `c-${index}` },
          ],
        })),
        listed(4 + count, []),
      ]);
    expect(shown(after(255))).toEqual(["completed"]);
    expect(shown(after(256))).toEqual([]);
  });

  test("a result sent again for its subagents alone leaves the call's turn the same object, and one with new words does not", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [call, result(2, [["Scout", "running"]])]);
    const [turn] = toThreadMessages(state);
    const again = applyFrames(state, [result(3, [["Scout", "completed"]])]);
    expect(shown(again)).toEqual(["completed"]);
    expect(toThreadMessages(again)[0]).toBe(turn);
    const said = result(4, [["Scout", "completed"]]);
    const words = { ...said, result: { ...said.result, output: "Started." } };
    expect(toThreadMessages(applyFrames(again, [words]))[0]).not.toBe(turn);
  });

  test("the list's newer state of a child stands against an older result that comes late, though the list did not change", () => {
    const running = result(5, [["Scout", "running"]]);
    const listedEnd = [listed(3, [["Scout", "completed"]]), listed(6, [["Scout", "completed"]])];
    const first = applyFrames(EMPTY_CONVERSATION, [call, running, ...listedEnd]);
    expect(shown(first)).toEqual(["completed"]);
    const late = applyFrames(EMPTY_CONVERSATION, [call, ...listedEnd]);
    for (const take of [applyFrames, mergeReplay, mergeHistory]) {
      expect(shown(take(late, [running]))).toEqual(["completed"]);
      expect(shown(take(late, [result(7, [["Scout", "running"]])]))).toEqual(["running"]);
    }
  });

  test("a list redraws only the lines of the calls it says something new of", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [
      call,
      result(2, [["Scout", "running"]]),
      listed(3, [["Scout", "running"]]),
    ]);
    const other = { id: "Other", state: "running", title: "Other", toolCallId: "c9" };
    const [turn] = toThreadMessages(state);
    const more = listed(4, [["Scout", "running"]], 7);
    const next = applyFrames(state, [{ ...more, subagents: [...more.subagents, other] }]);
    expect(next.rememberedSubagents).not.toBe(state.rememberedSubagents);
    expect(next.rememberedSubagents?.get("c1")).toBe(state.rememberedSubagents?.get("c1"));
    const ended = applyFrames(next, [
      { ...more, seq: 5, subagents: [{ ...other, state: "completed" }, ...more.subagents] },
      { ...listed(6, [["Scout", "completed"]]) },
    ]);
    expect(shown(ended)).toEqual(["completed"]);
    expect(toThreadMessages(ended)[0]).toBe(turn);
  });

  test("stays the same while only a child's live figures change", () => {
    const before = applyFrames(EMPTY_CONVERSATION, [listed(3, [["Scout", "running"]])]);
    const after = applyFrames(before, [listed(4, [["Scout", "running"]], 3)]);
    expect(before.rememberedSubagents?.get("c1")?.children.size).toBe(1);
    expect(after.subagents).not.toBe(before.subagents);
    expect(after.rememberedSubagents).toBe(before.rememberedSubagents);
  });

  test("a line drawn before its child ended says the end, and the other rows stay the same objects", () => {
    const other = {
      kind: "message",
      message: {
        at: 40,
        id: "a40",
        parts: [{ argsText: "{}", toolCallId: "c0", toolName: "read", type: "tool-call" }],
        role: "assistant",
        streaming: false,
      },
      seq: 1,
      v: 1,
    };
    const running = applyFrames(EMPTY_CONVERSATION, [
      other,
      call,
      result(2, [["Scout", "running"]]),
      listed(3, [["Scout", "running"]]),
    ]);
    const drawn = toThreadMessages(running);
    const counted = applyFrames(running, [listed(4, [["Scout", "running"]], 3)]);
    expect(toThreadMessages(counted)[1]).toBe(drawn[1]);
    const ended = applyFrames(counted, [listed(5, [["Scout", "completed"]]), listed(6, [])]);
    expect(shown(ended)).toEqual(["completed"]);
    expect(toThreadMessages(ended)[0]).toBe(drawn[0]);
  });

  test("forgets what the list said before a replaced or cleared conversation", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [
      call,
      result(2, [["Scout", "running"]]),
      listed(3, [["Scout", "completed"]]),
      listed(5, [["Tests", "failed"]]),
    ]);
    expect(state.rememberedSubagents?.get("c1")?.children.size).toBe(2);
    expect(resetStreamedTurns(state, 4).rememberedSubagents?.get("c1")?.children.size).toBe(1);
    expect(resetStreamedTurns(state, 5).rememberedSubagents).toBeUndefined();
    const cleared = applyFrames(state, [{ kind: "conversation-cleared", seq: 6, v: 1 }]);
    expect(cleared.rememberedSubagents).toBeUndefined();
  });

  test("an end the list shows again after a newer result counts as seen when its child leaves", () => {
    const before = applyFrames(EMPTY_CONVERSATION, [
      call,
      result(2, [["Scout", "running"]]),
      listed(3, [["Scout", "completed"]]),
      listed(4, []),
    ]);
    const reconnected = mergeReplay(before, [result(5, [["Scout", "running"]])]);
    expect(shown(reconnected)).toEqual(["running"]);
    const state = applyFrames(reconnected, [listed(6, [["Scout", "completed"]]), listed(7, [])]);
    expect(shown(state)).toEqual(["completed"]);
  });

  test("a replaced conversation keeps an end its current list still shows", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [
      { ...call, seq: 6 },
      result(7, [["Scout", "running"]]),
      listed(3, [["Scout", "completed"]]),
      listed(8, [["Scout", "completed"]]),
    ]);
    const reset = applyFrames(resetStreamedTurns(state, 5), [listed(9, [])]);
    expect(shown(reset)).toEqual(["completed"]);
  });

  test("an earlier page's newer child states take the place of a loaded result's, and older ones do not", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [call, result(5, [["Scout", "running"]])]);
    const held = state.results.c1;
    const newer = mergeHistory(state, [result(7, [["Scout", "completed"]])]);
    expect(shown(newer)).toEqual(["completed"]);
    expect(newer.results.c1).toEqual({ ...held, view: newer.results.c1?.view });
    expect(mergeHistory(state, [result(4, [["Scout", "completed"]])])).toBe(state);
  });

  test("each child of a call reads its own newest state, whichever frame brings it", () => {
    const states = (
      outer: number,
      rows: readonly (readonly [id: string, seq: number, state: string])[],
      isError = false
    ) => {
      const frame = result(outer, [], isError);
      const children = rows.map(([id, seq, state]) => ({ id, seq, state, title: id }));
      return { ...frame, result: { ...frame.result, view: { children, kind: "subagent" } } };
    };
    const held = applyFrames(EMPTY_CONVERSATION, [
      call,
      states(9, [
        ["Scout", 20, "completed"],
        ["Writer", 11, "running"],
      ]),
    ]);
    const other = [
      ["Scout", 12, "running"],
      ["Writer", 18, "completed"],
    ] as const;
    const newest: AgentStreamSubagentState[] = ["completed", "completed"];
    for (const take of [applyFrames, mergeReplay]) {
      expect(shown(take(held, [states(9, other)]))).toEqual(newest);
      expect(shown(take(held, [states(10, other)]))).toEqual(newest);
    }
    expect(shown(mergeHistory(held, [states(1, other)]))).toEqual(newest);
    expect(shown(mergeHistory(held, [states(1, other, true)]))).toEqual(newest);
    const later = [
      ["Scout", 12, "running"],
      ["Writer", 21, "completed"],
    ] as const;
    expect(shown(applyFrames(held, [states(9, later)]))).toEqual(newest);
    expect(shown(mergeReplay(held, [states(9, later)]))).toEqual(newest);
    expect(shown(mergeHistory(held, [states(1, later)]))).toEqual(newest);
    const older = [
      ["Scout", 12, "running"],
      ["Writer", 10, "failed"],
    ] as const;
    expect(applyFrames(held, [states(9, older)])).toBe(held);
    expect(mergeReplay(held, [states(9, older)])).toBe(held);
    expect(mergeHistory(held, [states(1, older)])).toBe(held);
  });

  test.each([
    ["live result", applyFrames],
    ["replay", mergeReplay],
  ] as const)(
    "a %s that arrives after an earlier page brings its own words and keeps the page's newer child state",
    (_name, take) => {
      const live = applyFrames(EMPTY_CONVERSATION, [call, result(5, [["Scout", "running"]])]);
      const paged = mergeHistory(live, [result(20, [["Scout", "completed"]])]);
      const late = result(14, [["Scout", "running"]]);
      const state = take(paged, [{ ...late, result: { ...late.result, output: "Started." } }]);
      expect(shown(state)).toEqual(["completed"]);
      expect(state.results.c1?.output).toBe("Started.");
      expect(shown(take(state, [result(21, [["Scout", "running"]])]))).toEqual(["running"]);
    }
  );

  const drawn = (state: AgentConversation) => {
    const rows = subagentsOf(state).map(({ id, state }) => `${id} ${state}`);
    const named = state.rememberedSubagents?.get("c1")?.named ?? 0;
    return { omitted: Math.max(0, named - rows.length), rows };
  };
  const naming = (seq: number, children: readonly object[], omitted?: number) => {
    const frame = result(seq, []);
    const view = { children, kind: "subagent", ...(omitted !== undefined && { omitted }) };
    return { ...frame, result: { ...frame.result, view } };
  };

  test.each([
    ["later live result", applyFrames, 9],
    ["later replay", mergeReplay, 9],
    ["replay of the same result", mergeReplay, 5],
    ["earlier page", mergeHistory, 1],
  ] as const)(
    "a %s that names some of a call's children leaves the others where they stand",
    (_name, take, seq) => {
      const child = (id: string, at: number, state: string) => ({ id, seq: at, state, title: id });
      const scout = child("Scout", 4, "completed");
      const held = applyFrames(EMPTY_CONVERSATION, [
        call,
        naming(5, [scout, child("Writer", 5, "completed")]),
      ]);
      const some = [child("Writer", 7, "running")];
      const expected = { omitted: 0, rows: ["Scout completed", "Writer running"] };
      expect(drawn(take(held, [naming(seq, some)]))).toEqual(expected);
      expect(drawn(take(held, [naming(seq, some, 1)]))).toEqual(expected);
      expect(drawn(take(held, [naming(seq, some, 2)]))).toEqual({ ...expected, omitted: 1 });
    }
  );

  test("a call keeps every shown child where its results together name more than one result can hold", () => {
    for (const [count, title] of [
      [AGENT_STREAM_TOOL_LIMITS.tasks, "Find the bug"],
      [30, "x".repeat(900)],
    ] as const) {
      const children = (from: number) =>
        Array.from({ length: count }, (_, n) => ({
          id: `child-${from + n}`,
          seq: 5,
          state: "completed",
          title,
        }));
      const held = applyFrames(EMPTY_CONVERSATION, [call, naming(5, children(0))]);
      const state = applyFrames(held, [naming(9, children(count), 1)]);
      const rows = [...children(0), ...children(count)].map(({ id }) => `${id} completed`);
      expect(drawn(state)).toEqual({ omitted: 0, rows });
      expect(shown(state)).toHaveLength(2 * count);
      expect(shown(mergeReplay(state, [naming(10, children(0))]))).toHaveLength(2 * count);
      expect(shown(mergeHistory(state, [naming(1, children(0), 1)]))).toHaveLength(2 * count);
    }
  });

  test("a child known only from the list keeps its line and its end after it leaves the list", () => {
    const running = applyFrames(EMPTY_CONVERSATION, [
      call,
      listed(2, [
        ["Scout", "running"],
        ["Writer", "running"],
      ]),
      listed(3, [
        ["Scout", "completed"],
        ["Writer", "running"],
      ]),
      listed(4, [["Writer", "running"]]),
    ]);
    expect(drawn(running)).toEqual({ omitted: 0, rows: ["Scout completed", "Writer running"] });
    const named = naming(5, [{ id: "Writer", seq: 5, state: "completed", title: "Writer" }], 2);
    expect(drawn(applyFrames(running, [named, listed(6, [])]))).toEqual({
      omitted: 1,
      rows: ["Scout completed", "Writer completed"],
    });
  });

  test("in any order of lists, results, replays and earlier pages, every named child stays, in the state it had when last named", () => {
    let random = 7;
    const below = (limit: number) => {
      random = (random * 1_103_515_245 + 12_345) % 2_147_483_648;
      return Math.floor((random / 2_147_483_648) * limit);
    };
    const states = ["running", "completed", "failed"] as const;
    for (let run = 0; run < 400; run += 1) {
      let clock = 10;
      const children = Array.from({ length: 1 + below(5) }, (_, n) => ({
        id: `child-${n}`,
        seq: ++clock,
        state: "running" as (typeof states)[number],
        title: `Child ${n}`,
      }));
      const named = new Map<string, (typeof states)[number]>();
      let state = applyFrames(EMPTY_CONVERSATION, [call]);
      for (let step = 0; step < 12; step += 1) {
        const at = below(children.length);
        const child = children[at];
        if (child !== undefined && below(2) === 0) {
          children[at] = { ...child, seq: ++clock, state: states[below(3)] ?? "running" };
        }
        const some = children.filter(() => below(3) !== 0);
        const way = below(4);
        if (way === 0) {
          const rows = some.map(({ id, state }) => [id, state] as const);
          state = applyFrames(state, [listed(++clock, rows)]);
        } else {
          const take = [applyFrames, mergeReplay, mergeHistory][way - 1] ?? applyFrames;
          state = take(state, [naming(take === mergeHistory ? 1 : ++clock, some)]);
        }
        for (const { id, state } of some) named.set(id, state);
        const rows = subagentsOf(state);
        const seen = Object.fromEntries(rows.map(({ id, state }) => [id, state]));
        expect([run, step, seen]).toEqual([run, step, Object.fromEntries(named)]);
      }
    }
  });

  test("a live result gives a call the children that a full replay left out of the same result", () => {
    const full = result(5, [
      ["Scout", "completed"],
      ["Writer", "running"],
    ]);
    const { view: _view, ...plain } = full.result;
    const replayed = mergeReplay(EMPTY_CONVERSATION, [call, { ...full, result: plain }]);
    expect(shown(replayed)).toEqual([]);
    expect(shown(applyFrames(replayed, [full]))).toEqual(["completed", "running"]);
  });

  test("a failed result an earlier page puts in place of a live one says its children as the newest of page and list", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [
      call,
      result(2, [["Scout", "running"]]),
      listed(3, [["Scout", "completed"]]),
      listed(4, []),
    ]);
    expect(shown(state)).toEqual(["completed"]);
    expect(shown(mergeHistory(state, [result(6, [["Scout", "failed"]], true)]))).toEqual([
      "failed",
    ]);
    expect(shown(mergeHistory(state, [result(1, [["Scout", "running"]], true)]))).toEqual([
      "completed",
    ]);
  });
});

describe("what the header shows of the session's settings", () => {
  const lastTurn = message(1, "a10", 10, "Done.", false, "anthropic/old-model");

  test("a session not answering the live view shows the last turn's model and no notice", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [lastTurn, settingsFrame(2)]);
    expect(sessionSettingsView(state, false, 1)).toEqual({
      model: "anthropic/old-model",
      notice: undefined,
      reported: false,
    });
  });

  test("a session whose replay has not arrived shows the last turn's model and no notice", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [lastTurn]);
    expect(sessionSettingsView(state, true, 0)).toEqual({
      model: "anthropic/old-model",
      notice: undefined,
      reported: false,
    });
    expect(sessionSettingsView(state, undefined, 0)).toEqual({
      model: "anthropic/old-model",
      notice: undefined,
      reported: false,
    });
  });

  test("a replay with no settings frame asks for a restart on a newer pi-envoy", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [lastTurn, commandsFrame(2, SWITCHES)]);
    expect(sessionSettingsView(state, true, 1)).toEqual({
      model: "anthropic/old-model",
      notice:
        "This session does not report its model and thinking level. Restart it on a newer pi-envoy to show and switch them here.",
      reported: false,
    });
  });

  test("an unreported frame shows the last turn's model and says Oh My Pi does not tell", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [
      lastTurn,
      { kind: "settings", reported: false, seq: 2, v: 1 },
      commandsFrame(3, SWITCHES),
    ]);
    expect(sessionSettingsView(state, true, 1)).toEqual({
      model: "anthropic/old-model",
      notice: "This session's Oh My Pi does not tell Dispatch its model and thinking level.",
      reported: false,
    });
  });

  test("reported settings without the built-ins listed offer no picker and say so", () => {
    const terminalOnly = applyFrames(EMPTY_CONVERSATION, [
      lastTurn,
      settingsFrame(2),
      commandsFrame(3, [
        { name: "model", source: "builtin", terminalOnly: true },
        { name: "effort", source: "builtin" },
      ]),
    ]);
    expect(sessionSettingsView(terminalOnly, true, 1)).toEqual({
      modelPicker: false,
      notice: "This session switches its model and thinking level only at its own terminal.",
      reported: true,
      settings: settingsFrame(2),
      thinkingPicker: true,
    });

    for (const commands of [[], [{ name: "model", source: "extension" }]] as const) {
      const state = applyFrames(EMPTY_CONVERSATION, [
        settingsFrame(2),
        ...(commands.length === 0 ? [] : [commandsFrame(3, commands)]),
      ]);
      expect(sessionSettingsView(state, true, 1)).toEqual({
        modelPicker: false,
        notice: "This session switches its model and thinking level only at its own terminal.",
        reported: true,
        settings: settingsFrame(2),
        thinkingPicker: false,
      });
    }
  });

  test("reported settings with both built-ins listed offer both pickers and no notice", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [
      lastTurn,
      settingsFrame(2, { model: "anthropic/model-b" }),
      commandsFrame(3, SWITCHES),
    ]);
    expect(sessionSettingsView(state, true, 1)).toEqual({
      modelPicker: true,
      notice: undefined,
      reported: true,
      settings: settingsFrame(2, { model: "anthropic/model-b" }),
      thinkingPicker: true,
    });
    expect(currentModel(state)).toBe("anthropic/old-model");
  });

  const LEVELS = { level: "auto", levels: ["auto", "low", "high"] };
  for (const [what, fields, modelPicker, thinkingPicker] of [
    ["with a choice of both", {}, true, true],
    ["with one model, the current one", { models: ["anthropic/model-a"] }, false, true],
    ["with one model, not the current one", { models: ["openai/model-c"] }, true, true],
    ["with no list of models", { models: [] }, false, true],
    ["with one thinking level", { thinking: { ...LEVELS, levels: ["auto"] } }, true, false],
    ["with no thinking level to set", { thinking: null }, true, false],
  ] as const) {
    test(`settings that Dispatch changes itself, ${what}, need no built-in and give no notice`, () => {
      const settings = settingsFrame(2, { settable: true, ...fields });
      const state = applyFrames(EMPTY_CONVERSATION, [settings, commandsFrame(3, [])]);
      expect(sessionSettingsView(state, true, 1)).toEqual({
        modelPicker,
        notice: undefined,
        reported: true,
        settings,
        thinkingPicker,
      });
    });
  }
});

describe("a part of a type the view does not know", () => {
  const text = { text: "Here is the chart.", type: "text" };
  const call = { argsText: "{}", toolCallId: "c1", toolName: "read", type: "tool-call" };
  const image = { mediaType: "image/png", type: "image" };
  const mixed = {
    kind: "message",
    message: {
      at: 10,
      id: "a10",
      parts: [text, image, call],
      role: "assistant",
      streaming: false,
    },
    seq: 1,
    v: 1,
  };

  test("is left out, and the message keeps its known parts on each path a frame comes by", () => {
    const kept = { ...mixed, message: { ...mixed.message, parts: [text, call] } };
    expect<unknown>(liveFrame(mixed)).toEqual(kept);
    expect<unknown>(applyFrame(EMPTY_CONVERSATION, mixed).messages).toEqual([kept.message]);
    expect<unknown>(applyFrames(EMPTY_CONVERSATION, [mixed]).messages).toEqual([kept.message]);
    expect<unknown>(mergeReplay(EMPTY_CONVERSATION, [mixed]).messages).toEqual([kept.message]);
    expect<unknown>(mergeHistory(EMPTY_CONVERSATION, [mixed]).messages).toEqual([kept.message]);
    expect<unknown>(toThreadMessages(applyFrames(EMPTY_CONVERSATION, [mixed]))[0]?.content).toEqual(
      [
        { text: "Here is the chart.", type: "text" },
        {
          argsText: "{}",
          isError: false,
          tool: { kindSent: false, status: "in_progress" },
          toolCallId: "c1",
          toolName: "read",
          type: "tool-call",
        },
      ]
    );
  });

  test("still refuses a message with a known part that is malformed, or a part with no type", () => {
    const bad = [
      { type: "text" },
      { text: "no type" },
      { type: 7 },
      { ...call, toolName: 7 },
      null,
    ];
    for (const part of bad) {
      const frame = { ...mixed, message: { ...mixed.message, parts: [text, image, part] } };
      expect(applyFrames(EMPTY_CONVERSATION, [frame]).messages).toEqual([]);
    }
  });
});

describe("what a tool call carries beside its arguments", () => {
  const call = (fields: Record<string, unknown>) => ({
    kind: "message",
    message: {
      at: 10,
      id: "a10",
      parts: [{ argsText: "{}", toolCallId: "c1", toolName: "bash", type: "tool-call", ...fields }],
      role: "assistant",
      streaming: false,
    },
    seq: 1,
    v: 1,
  });
  const result = (fields: Record<string, unknown>) => ({
    kind: "tool-result",
    result: { at: 20, isError: false, output: "", toolCallId: "c1", toolName: "bash", ...fields },
    seq: 2,
    v: 1,
  });
  const toolOf = (frames: unknown[]) => {
    const content = toThreadMessages(applyFrames(EMPTY_CONVERSATION, frames))[0]?.content;
    const part = Array.isArray(content) ? content[0] : undefined;
    return typeof part === "object" && part !== null && "tool" in part ? part.tool : undefined;
  };

  test("keeps a view only when the call names a kind this view knows and the view is of that kind", () => {
    expect(toolOf([call({ view: { command: "ls", kind: "execute" } })])).toEqual({
      kindSent: false,
      status: "in_progress",
    });
    expect(toolOf([call({ kind: "survey", view: { command: "ls", kind: "execute" } })])).toEqual({
      kindSent: true,
      status: "in_progress",
    });
    expect(
      toolOf([call({ kind: "execute", startedAt: 5, view: { kind: "read", path: "notes.md" } })])
    ).toEqual({ kind: "execute", kindSent: true, startedAt: 5, status: "in_progress" });
    expect(
      toolOf([
        call({ kind: "execute", view: { command: "ls", kind: "execute" } }),
        result({ view: { kind: "edit", diff: { files: [] } } }),
      ])
    ).toEqual({
      call: { command: "ls", kind: "execute" },
      kind: "execute",
      kindSent: true,
      status: "completed",
    });
  });

  test("reads the status and times of a call that names no kind, or one this view does not know", () => {
    expect(toolOf([call({ startedAt: 5, status: "pending" })])).toEqual({
      kindSent: false,
      startedAt: 5,
      status: "pending",
    });
    expect(
      toolOf([call({ kind: "survey", startedAt: 5 }), result({ endedAt: 9, status: "incomplete" })])
    ).toEqual({ endedAt: 9, kindSent: true, startedAt: 5, status: "incomplete" });
  });

  test("takes the result's own end status, else failed or completed from its error flag", () => {
    expect(toolOf([call({ kind: "execute" }), result({ status: "incomplete" })])).toEqual({
      kind: "execute",
      kindSent: true,
      status: "incomplete",
    });
    expect(toolOf([call({ kind: "execute" }), result({ isError: true })])).toEqual({
      kind: "execute",
      kindSent: true,
      status: "failed",
    });
    expect(
      toolOf([call({ kind: "execute", status: "pending" }), result({ status: "running" })])
    ).toEqual({ kind: "execute", kindSent: true, status: "completed" });
    expect(toolOf([call({ kind: "execute", status: "pending" })])).toEqual({
      kind: "execute",
      kindSent: true,
      status: "pending",
    });
  });

  test("drops a broken field alone", () => {
    expect(
      toolOf([
        call({ kind: "execute", startedAt: "soon", status: "busy", view: { kind: "execute" } }),
        result({
          endedAt: Number.NaN,
          status: "completed",
          view: { exitCode: 2, kind: "execute" },
        }),
      ])
    ).toEqual({
      kind: "execute",
      kindSent: true,
      result: { exitCode: 2, kind: "execute" },
      status: "completed",
    });
  });
});
