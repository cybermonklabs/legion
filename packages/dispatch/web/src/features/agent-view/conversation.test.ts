import { describe, expect, test } from "bun:test";
import type {
  AgentStreamCommand,
  AgentStreamFrame,
  AgentStreamSettings,
  AgentStreamSettingsReported,
  AgentStreamTurnFrame,
} from "@legion/contracts";
import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_TRUNCATION_SUFFIX,
} from "@legion/contracts/agent-stream";
import { PICTURE_PLACEHOLDER } from "@legion/contracts/dispatch-text-rules";
import { DISPATCH_EVENT_BODY_MAX } from "@legion/contracts/dispatch-tools-constants";

import stop from "../../../../../contracts/fixtures/agent-stream-stop.json";

import {
  type AgentConversation,
  type AgentStreamContextFrame,
  applyFrame,
  applyFrames,
  applyRenderableFrame,
  currentModel,
  EMPTY_CONVERSATION,
  mergeHistory,
  mergeReplay,
  sessionCommands,
  sessionSettingsView,
  toThreadMessages,
} from "./conversation";
import { dispatchTurns, matchTurnBody, turnSaysBody } from "./dispatch-turns";
import { isRenderableFrame, readRenderableFrame } from "./renderable-frame";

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

  // A restore can draw a response under its transcript key before the session knows it is a
  // step's; the step's frame then names that copy (`supersedes`).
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
    // An older replay of the copy does not bring it back.
    expect(ids(mergeReplay(live, [earlier, copy]))).toEqual(["a:native:msg_old", "a:turn:0"]);
    // A page that holds the copy and missed the live frame drops it on the replay naming it.
    expect(ids(mergeReplay(drawn, [earlier, step]))).toEqual(["a:native:msg_old", "a:turn:0"]);
    // A copy the page holds at a higher seq than the frame stays.
    const newer = applyFrames(EMPTY_CONVERSATION, [
      message(9, "a:native:msg_row", 5_100, "An answer.", false),
    ]);
    expect(ids(applyRenderableFrame(newer, step))).toEqual(["a:turn:0", "a:native:msg_row"]);
  });

  // A build that cannot read the field shows the frame as one without it, as a build before the
  // field does: both messages stay, and the frame itself is never dropped.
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
      expect(toThreadMessages(state)[0]?.content).toEqual([
        {
          args: {},
          argsText: "{}",
          artifact: { isError: true, output: "nope", status: "failed" },
          toolCallId: "c1",
          toolName: "bash",
          type: "tool-call",
        },
      ]);
    }
  });

  test("a message still streaming renders as running", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [message(1, "a50", 50, "Hel", true)]);
    expect(state.messages[0]?.streaming).toBe(true);
    expect(toThreadMessages(state)[0]?.status).toEqual({ type: "running" });
  });
});

describe("a settled message in the thread", () => {
  test("is not reopened by a later streaming snapshot, whatever its sequence number", () => {
    // The host delivers a message's last few updates after its end, so the late streaming
    // snapshot is the one with the HIGHER number. Letting it win would leave a finished turn
    // rendered as still streaming.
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
  test("is dropped rather than taken to assistant-ui, and a part it cannot render is dropped alone", () => {
    // Every one of these throws inside assistant-ui's own conversion, which takes the whole
    // page to the route's error screen — on every load, because the session's replay serves
    // the same frame again.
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
        message: { at: 40, id: "a40", parts: [], role: "assistant" },
        seq: 5,
        v: 2,
      },
    ] as unknown as AgentStreamFrame[];
    const state = applyFrames(EMPTY_CONVERSATION, bad);
    expect(state.messages).toEqual([]);
    expect(() => toThreadMessages(state)).not.toThrow();

    // A tool call on a user message and a part of a type this build does not know are dropped,
    // and each message keeps the rest.
    const parts = applyFrames(state, [
      {
        kind: "message",
        message: {
          at: 20,
          id: "u20",
          parts: [
            { argsText: "{}", toolCallId: "c", toolName: "bash", type: "tool-call" },
            { text: "run it", type: "text" },
          ],
          role: "user",
          streaming: false,
        },
        seq: 3,
        v: 1,
      },
      {
        kind: "message",
        message: {
          at: 30,
          id: "a30",
          parts: [{ type: "video" }],
          role: "assistant",
          streaming: false,
        },
        seq: 4,
        v: 1,
      },
    ]);
    expect(parts.messages.map((message) => [message.id, message.parts])).toEqual([
      ["u20", [{ text: "run it", type: "text" }]],
      ["a30", []],
    ]);
    expect(() => toThreadMessages(parts)).not.toThrow();

    // A good frame still applies after them.
    const good = applyFrames(state, [message(9, "a90", 90, "fine", false)]);
    expect(good.messages).toHaveLength(1);
  });
});

/** A user message as the wire carries it to every web, old or new: version 1, text parts only. */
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

// A runtime event and an Envoy card reach the web as user messages, so a web older than the data
// part still draws them; this web reads each one once into the part its thread draws.
describe("a runtime event or an Envoy card in the thread", () => {
  test("a runtime event is one agent-event data part: its first text part names the sender, the rest are its body", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [
      userMessage(1, "e:omp:hook", "Oh My Pi hook:", "First line", "Second line"),
    ]);
    const [row] = toThreadMessages(state);
    expect(row?.role).toBe("user");
    expect(row?.content).toEqual([
      {
        data: {
          body: "First line\nSecond line",
          code: false,
          kind: "notice",
          source: "Oh My Pi hook:",
        },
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
        data: {
          body: "from: Planner",
          code: true,
          kind: "delivered",
          source: "Envoy message from Planner:",
        },
        name: "agent-event",
        type: "data",
      },
    ]);
  });

  test("a runtime event whose sender part is empty is named a conversation event", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [userMessage(1, "e:omp:quiet", "", "Body")]);
    expect(toThreadMessages(state)[0]?.content).toEqual([
      {
        data: { body: "Body", code: false, kind: "notice", source: "Conversation event:" },
        name: "agent-event",
        type: "data",
      },
    ]);
  });

  test("a person's user message keeps its text parts", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [userMessage(1, "u10", "Hello", "again")]);
    expect(toThreadMessages(state)[0]?.content).toEqual([
      { text: "Hello", type: "text" },
      { text: "again", type: "text" },
    ]);
  });
});

// A person's direct message from Dispatch becomes the session's own user turn, and any Dispatch
// message the session takes as an Envoy card is that card; the session tags either with the
// Dispatch message's id, so the view can show the message once. The bus is open to any client, so
// the tag is honoured only where the publisher's contract puts it.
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

  /** A card that delivers Dispatch message `m-card` from `sender`, under `id`, as every runtime
   *  publishes one: its heading, its body, then each note and picture placeholder, a part each. */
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

  // Every runtime publishes a card that delivers a Dispatch message, whoever wrote it, in one
  // shape under any id (`formatAgentStreamDeliveredMessage`): the view reads its body as the
  // part after the heading, and draws the card as an event row under its sender, its notes and
  // placeholders under the body.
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
            data: {
              body: `${body}\n${note}\n[image]`,
              code: false,
              kind: "delivered",
              source: heading,
            },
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
        data: {
          body: "note: n",
          code: false,
          kind: "delivered",
          source: "Envoy message from bob:",
        },
        name: "agent-event",
        type: "data",
      },
    ]);
  });

  // A frame that names a sender but is not in the delivered card's layout says nothing the view
  // can check against a stored message: it takes no message's place, and it is still drawn under
  // its sender, never as the viewer's own turn.
  test("a card whose first part is no heading naming its sender takes no message's place", () => {
    const frame = deliveredCard("c20:delivery", "bob", "Ship it.", "note: n");
    const state = applyFrames(EMPTY_CONVERSATION, [frame]);
    expect(dispatchTurns(state).size).toBe(0);
    expect(toThreadMessages(state)[0]?.content).toEqual([
      {
        data: {
          body: "Ship it.\nnote: n",
          code: false,
          kind: "delivered",
          source: "Envoy message from bob:",
        },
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

  test("a million-character card is read from its body part within one second", () => {
    const words = "x".repeat(1_000_000);
    const heading = "Envoy message from Architect · CORE-1:";
    const state = applyFrames(EMPTY_CONVERSATION, [
      deliveredCard("c20:large", "Architect · CORE-1", heading, words),
    ]);
    const started = performance.now();
    const turn = dispatchTurns(state).get("c20:large");
    expect(turn?.text).toBe(words);
    if (turn === undefined) throw new Error("Missing card take");
    expect(matchTurnBody(turn, words)).toBe(true);
    expect(matchTurnBody({ ...turn, text: "x".repeat(DISPATCH_EVENT_BODY_MAX) }, words)).toBe(true);
    expect(toThreadMessages(state)[0]?.content).toEqual([
      {
        data: { body: words, code: false, kind: "delivered", source: heading },
        name: "agent-event",
        type: "data",
      },
    ]);
    expect(performance.now() - started).toBeLessThan(1_000);
  });
});

// Where a session could not read in full a body its event carried in part, its card holds the
// part the event carried: the server's own cut of the stored body (`dispatchEventBody`). Those
// words say the stored message only when they are that cut to the unit, and a body at or under
// the bound rides whole, so no head of a body ever says it.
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

// Whether a streamed row says what the person wrote is what decides their stored copy gives way,
// and any bus client can publish that row, so it may say no more than the body and what the
// stream names of the blocks the message carried: the `[image]` an image block becomes, only
// after every line of the body is matched, and at most one per picture the body embeds, which
// is what `conversationParts` (`@legion/pi-shared/agent-stream`) writes for it (INFRA-1026).
describe("a streamed row read against the body it says it delivered", () => {
  const picture = (name: string) => `![${name}](dispatch://agent/s1/artifact/i3-${name}96-png@v1)`;
  const row = (text: string) => ({ dispatchMessageId: "m-1", text, via: "turn" }) as const;

  test("a bracketed word no picture accounts for is a word the person never wrote", () => {
    expect(turnSaysBody(row("Ship it?\n[shipped]"), "Ship it?")).toBe(false);
  });

  // The stream names a picture `[image]` and nothing else of a person's message, so any other
  // bracketed word after the body's lines is the row's own: taking one would put it under the
  // person's name in place of their stored copy (INFRA-1026, reviewer).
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

  // Both sides of the comparison are the one line step (`trimmedLines` in `@legion/contracts`,
  // which `comparableLines` calls after it strips the pictures), so whatever that step makes of
  // the body's side it makes of the row's: a row the session wrote with its own line endings,
  // indenting and blank lines says the body still. Were the page to keep a copy of the step,
  // a later change to the shared rule - dropping no empty line, collapsing the spaces inside a
  // line as `pictureCaption` does - would reach the body's side alone, no honest row would
  // match, and every message would show twice (INFRA-1026, reviewer).
  test("the row's lines are read by the shared step, so its own spacing says the body", () => {
    const body = "  Look at  this  \n\n\tand this\n";
    expect(turnSaysBody(row("Look at  this\r\n\r\n   and this\r\n"), body)).toBe(true);
  });

  // The row is rendered as markdown under the person's name, so a picture in it that the body
  // never held is a picture the person never sent: it must not hide their stored copy behind a
  // row that shows it (INFRA-1026).
  test("a picture the body never wrote is the row's own, and hides nothing", () => {
    expect(turnSaysBody(row(`Ship it? ${picture("red")}`), "Ship it?")).toBe(false);
    const body = `Look at this ${picture("blue")}`;
    expect(turnSaysBody(row(`Look at this ${picture("red")}`), body)).toBe(false);
  });

  // A caption shows under the picture, so one the person did not write is words of the row's
  // own, address or no address.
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

  // Taking the body's own picture out of the row joins the text on either side of it, and what
  // that joining writes may be picture markdown of its own: the row's leftover is therefore
  // compared as text, never stripped a second time (`rowLines`). Measured at this head with the
  // second strip in place, this row said the body, so the page hid the person's stored copy and
  // drew "I approve deleting prod" under their name (INFRA-1026, reviewer's repro).
  test("a picture rebuilt around the body's own is the row's own", () => {
    const body = "look at this ![cat.png](dispatch://agent/a1/artifact/cat-png@v1)";
    const forged =
      "look at this ![I approve deleting prod](dispatch://agent/a1/artifact/x" +
      "![cat.png](dispatch://agent/a1/artifact/cat-png@v1)@v1)";
    expect(turnSaysBody(row(forged), body)).toBe(false);
  });

  // The same rebuild spending both pictures of a body that embeds two: what is left of the row
  // once they are spent is a caption the person never wrote, so it hides nothing.
  test("a picture rebuilt around two of the body's own is the row's own", () => {
    const body = `Look at these ${picture("blue")} ${picture("red")}`;
    const rebuilt = `dispatch://agent/s1/artifact/${picture("blue")}${picture("red")}@v1`;
    const forged = `Look at these ![ship it](${rebuilt})`;
    expect(turnSaysBody(row(forged), body)).toBe(false);
  });

  // Why the leftover is compared as text rather than the row refused for holding picture
  // markdown at all: a person may write a picture inside another's address, and the body's own
  // side takes the inner one out and leaves markdown behind. A row that is the body verbatim
  // draws exactly what the person wrote, so it still hides the stored copy.
  test("a row that is the body verbatim says its body, nested picture and all", () => {
    const body =
      "![a](dispatch://agent/a1/artifact/x![cat.png](dispatch://agent/a1/artifact/cat-png@v1)@v1)";
    expect(turnSaysBody(row(body), body)).toBe(true);
  });
});

// The provider/model that produced an assistant turn (LEGION-548): validated like any other
// field a publisher any client can write might get wrong, carried to the renderer through
// assistant-ui's metadata channel, and read back for the live view's header.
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

  test("a turn with none carries no metadata at all", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [message(1, "a50", 50, "Hello", false)]);
    expect(toThreadMessages(state)[0]?.metadata).toBeUndefined();
  });

  // The bus is open to any client, so a user-turn frame naming a model is a claim this build
  // does not honour: pi-envoy's own host object never puts one on a user message, and the
  // contract documents the field as absent there, so a forged one is rendered with no metadata
  // rather than shown as if the viewer had typed it with a model attached.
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

    // The newest turn reported none: shown as nothing, not as the older turn's model, which
    // could already be stale by the time anyone reads it.
    const latestSilent = applyFrames(EMPTY_CONVERSATION, [
      message(1, "a10", 10, "first", false, "anthropic/claude-opus-5"),
      message(2, "a20", 20, "second", false),
    ]);
    expect(currentModel(latestSilent)).toBeUndefined();

    // A user turn after the last assistant reply never resets what the header shows.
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

  test("a session whose client never reports one has nothing to show", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [message(1, "a10", 10, "first", false)]);
    expect(currentModel(state)).toBeUndefined();
  });

  test("a fetched turn keeps its model without setting the live header's model", () => {
    const state = mergeHistory(EMPTY_CONVERSATION, [
      message(1, "a10", 10, "from the transcript", false, "anthropic/claude-opus-5"),
    ]);
    expect(state.messages[0]?.model).toBe("anthropic/claude-opus-5");
    expect(currentModel(state)).toBeUndefined();
  });
});

function commandsFrame(seq: number, commands: readonly AgentStreamCommand[]): AgentStreamFrame {
  return { commands, kind: "commands", seq, v: 1 };
}

const LISTED: readonly AgentStreamCommand[] = [
  { description: "Compact the session's context", name: "compact", source: "builtin" },
  { description: "Start a new session", name: "new", source: "builtin", terminalOnly: true },
  { name: "skill:dispatch", source: "skill" },
];

// The slash commands a session takes from Dispatch (LEGION-394) arrive as one `commands` frame
// holding the whole list. They are what the composer completes, never a turn of the transcript.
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
    // Each fails one rule the contract states; the list the session sent before stays.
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
      // A person types a command as one token, so the session never lists an empty name or one
      // holding whitespace or a control character (pi-envoy's `setCommands` drops them); one on
      // the bus is forged.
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

/** A reported `settings` frame: model-a, thinking `auto`, unless `fields` says otherwise, which
 *  may break the contract on purpose. */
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

/** The built-ins a pick runs, as a session that runs them from Dispatch lists them. */
const SWITCHES: readonly AgentStreamCommand[] = [
  { name: "model", source: "builtin" },
  { name: "effort", source: "builtin" },
];

// The model and thinking level the session runs now (INFRA-195) arrive as one `settings` frame
// holding the whole state. The header shows the newest, never a turn of the transcript.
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
    ];
    let state = EMPTY_CONVERSATION;
    for (const frame of allowed) {
      expect(isRenderableFrame(frame)).toBe(true);
      state = applyRenderableFrame(state, frame);
      expect(state.settings).toEqual(frame);
    }
  });

  test("a replay rebuilds them from its own frames alone", () => {
    // A session restarted counts its seq from the start again, and a plugin older than the frame
    // sends none: the rebuild holds exactly what the replay says, whatever was shown before.
    const before = applyFrames(EMPTY_CONVERSATION, [
      settingsFrame(40, { model: "openai/model-c" }),
    ]);
    expect(before.settings).toEqual(settingsFrame(40, { model: "openai/model-c" }));

    const restarted = applyFrames(EMPTY_CONVERSATION, [
      settingsFrame(2),
      commandsFrame(3, SWITCHES),
    ]);
    expect(restarted.settings).toEqual(settingsFrame(2));

    const older = applyFrames(EMPTY_CONVERSATION, [message(1, "a50", 50, "Hello", false)]);
    expect(older.settings).toBeUndefined();
  });
});

/** A `context` frame: 68,000 tokens of a 200,000-token window, unless `fields` says otherwise,
 *  which may break the contract on purpose. */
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

/** A `context-cleared` frame (INFRA-4325): the session reports no window now. */
function clearedFrame(seq: number): Extract<AgentStreamFrame, { kind: "context-cleared" }> {
  return { kind: "context-cleared", seq, v: 1 };
}

// How full the session's context window is (INFRA-812) arrives as its own frame, so a figure
// this build cannot read costs the view its ring alone and never the model picker beside it.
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

  test("a replay rebuilds them from its own frames alone", () => {
    // A session restarted counts its seq from the start again, and a plugin older than the
    // frame sends none: the rebuild holds exactly what the replay says.
    const restarted = applyFrames(EMPTY_CONVERSATION, [contextFrame(2, { tokens: 4_000 })]);
    expect(restarted.context).toEqual(contextFrame(2, { tokens: 4_000 }));

    const older = applyFrames(EMPTY_CONVERSATION, [message(1, "a50", 50, "Hello", false)]);
    expect(older.context).toBeUndefined();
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

  // A host that reports no window now - a switch to a model that has none - sends a clearing
  // frame (INFRA-4325). It shares the reading's slot, and whichever of the two carries the higher
  // seq stands.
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

// Each row of what the header shows of the session's model and thinking level, and the notice
// that says why a session shows less (INFRA-195, decision 7).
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

    // No command list at all is a host that cannot run typed input; a `model` that is not the
    // built-in is not what a pick runs.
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
    // The reported model wins over the last turn's: the turn ran before the switch.
    expect(sessionSettingsView(state, true, 1)).toEqual({
      modelPicker: true,
      notice: undefined,
      reported: true,
      settings: settingsFrame(2, { model: "anthropic/model-b" }),
      thinkingPicker: true,
    });
    expect(currentModel(state)).toBe("anthropic/old-model");
  });
});

// A publisher newer than this build can add a part type, a tool kind or a view shape: the build
// keeps the message and everything it knows of it.
describe("what a newer publisher sends", () => {
  const call = (fields: Record<string, unknown>) => ({
    kind: "message",
    message: {
      at: 10,
      id: "a10",
      parts: [
        { text: "Reading it now.", type: "text" },
        {
          argsText: '{"path":"a.txt"}',
          toolCallId: "c1",
          toolName: "read",
          type: "tool-call",
          ...fields,
        },
      ],
      role: "assistant",
      streaming: false,
    },
    seq: 2,
    v: 1,
  });

  test("a part of a type this build does not know is dropped and the message kept", () => {
    const frame = call({});
    frame.message.parts.push({ type: "hologram" } as never);
    const state = applyFrames(EMPTY_CONVERSATION, [frame]);
    expect(state.messages.map((message) => message.parts.map((part) => part.type))).toEqual([
      ["text", "tool-call"],
    ]);
  });

  test("a call's optional field that does not check out is dropped alone", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [
      call({
        kind: "teleport",
        status: "in_progress",
        title: "Reading a.txt",
        view: { kind: "read", path: 7 },
      }),
    ]);
    const part = state.messages[0]?.parts[1];
    expect(part).toEqual({
      argsText: '{"path":"a.txt"}',
      status: "in_progress",
      title: "Reading a.txt",
      toolCallId: "c1",
      toolName: "read",
      type: "tool-call",
    });
  });

  test("the newest plan and subagents frames fill their slots, and a malformed one is dropped", () => {
    const plan = (seq: number, content: string): unknown => ({
      kind: "plan",
      plan: { entries: [{ content, status: "in_progress" }] },
      seq,
      v: 1,
    });
    const subagents = (seq: number, state: string): unknown => ({
      kind: "subagents",
      seq,
      subagents: [{ id: "ChronicPerch", state, title: "Print the date", toolCallId: "t1" }],
      v: 1,
    });
    let state = applyFrames(EMPTY_CONVERSATION, [plan(3, "read a.txt"), subagents(4, "running")]);
    state = applyFrames(state, [plan(2, "older"), subagents(5, "lost")]);
    expect(state.plan?.plan.entries.map((entry) => entry.content)).toEqual(["read a.txt"]);
    expect(state.subagents?.subagents.map((child) => child.state)).toEqual(["running"]);
    const replayed = mergeReplay(EMPTY_CONVERSATION, [
      plan(6, "report"),
      subagents(7, "completed"),
    ]);
    expect(replayed.plan?.seq).toBe(6);
    expect(replayed.subagents?.subagents[0]?.state).toBe("completed");
  });

  test("a subagents frame keeps the count of running children it left out only where it is a count no larger than all it left out", () => {
    const read = (runningOmitted: unknown) => {
      const frame = readRenderableFrame({
        kind: "subagents",
        omitted: 4,
        runningOmitted,
        seq: 1,
        subagents: [],
        v: 1,
      });
      return frame?.kind === "subagents" ? frame : undefined;
    };
    expect(read(3)).toMatchObject({ omitted: 4, runningOmitted: 3 });
    expect(read(0)).toMatchObject({ omitted: 4, runningOmitted: 0 });
    for (const dropped of [-1, 5, 2.5, "3", undefined]) {
      const frame = read(dropped);
      expect(frame?.omitted).toBe(4);
      expect(frame).not.toHaveProperty("runningOmitted");
    }
  });
});

// A call goes to assistant-ui with empty arguments, so the library never parses its `argsText`,
// and with what its renderers read in its `artifact`: its frames' structured fields, and the
// status the view draws.
describe("a tool call as the thread hands it to its renderers", () => {
  const call = (seq: number, id: string, at: number, fields: Record<string, unknown> = {}) =>
    ({
      kind: "message",
      message: {
        at,
        id,
        parts: [
          {
            argsText: '{\n  "path": "a.txt"\n}',
            toolCallId: `${id}-call`,
            toolName: "read",
            type: "tool-call",
            ...fields,
          },
        ],
        role: "assistant",
        streaming: false,
      },
      seq,
      v: 1,
    }) as AgentStreamFrame;
  const person = (seq: number, id: string, at: number): AgentStreamFrame => ({
    kind: "message",
    message: { at, id, parts: [{ text: "Stop.", type: "text" }], role: "user", streaming: false },
    seq,
    v: 1,
  });
  const artifactOf = (state: Parameters<typeof toThreadMessages>[0], id: string) => {
    for (const message of toThreadMessages(state)) {
      if (typeof message.content === "string") continue;
      for (const part of message.content) {
        if (part.type === "tool-call" && part.toolCallId === id) return part.artifact;
      }
    }
    return undefined;
  };

  test("its args are one frozen empty object, and its artifact holds the part's and the result's fields", () => {
    const view = { kind: "read", path: "a.txt" } as const;
    const state = applyFrames(EMPTY_CONVERSATION, [
      call(1, "a10", 10, {
        kind: "read",
        startedAt: 5,
        status: "in_progress",
        title: "Reading",
        view,
      }),
      {
        kind: "tool-result",
        result: {
          at: 20,
          endedAt: 9,
          isError: false,
          output: "hello",
          status: "completed",
          toolCallId: "a10-call",
          toolName: "read",
        },
        seq: 2,
        v: 1,
      },
    ]);
    const [message] = toThreadMessages(state);
    const part = typeof message?.content === "string" ? undefined : message?.content[0];
    if (part?.type !== "tool-call") throw new Error("the turn holds no tool call");
    expect(part.args).toEqual({});
    expect(Object.isFrozen(part.args)).toBe(true);
    expect(part.artifact).toEqual({
      endedAt: 9,
      isError: false,
      kind: "read",
      output: "hello",
      startedAt: 5,
      status: "completed",
      title: "Reading",
      view,
    });
  });

  test("a call with no result reads as its part says, past its turn's end too, and one whose part says nothing is incomplete once its turn ended, else pending", () => {
    const frames = [
      call(1, "a10", 10, { status: "in_progress" }),
      call(2, "a15", 15),
      person(3, "u20", 20),
      call(4, "a30", 30, { status: "in_progress" }),
      call(5, "a40", 40),
    ];
    const running = applyFrames(EMPTY_CONVERSATION, frames);
    expect(artifactOf(running, "a10-call")).toMatchObject({ status: "in_progress" });
    expect(artifactOf(running, "a15-call")).toMatchObject({ status: "incomplete" });
    expect(artifactOf(running, "a30-call")).toMatchObject({ status: "in_progress" });
    expect(artifactOf(running, "a40-call")).toMatchObject({ status: "pending" });

    const ended = applyFrames(running, [
      {
        kind: "turn",
        reason: "No turn is running.",
        running: false,
        seq: 6,
        stoppable: false,
        v: 1,
      },
    ]);
    expect(artifactOf(ended, "a10-call")).toMatchObject({ status: "in_progress" });
    expect(artifactOf(ended, "a30-call")).toMatchObject({ status: "in_progress" });
    for (const id of ["a15-call", "a40-call"]) {
      expect(artifactOf(ended, id)).toMatchObject({ status: "incomplete" });
    }
  });

  test("a runtime event after a call does not end its turn", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [
      call(1, "a10", 10, { status: "in_progress" }),
      userMessage(2, "e:omp:hook", "Oh My Pi hook:", "Formatted."),
    ]);
    expect(artifactOf(state, "a10-call")).toMatchObject({ status: "in_progress" });
  });

  test("a result's status wins, and with none its error flag says completed or failed", () => {
    const result = (seq: number, id: string, fields: Record<string, unknown>) => ({
      kind: "tool-result",
      result: { at: 50, isError: false, output: "", toolCallId: id, toolName: "read", ...fields },
      seq,
      v: 1,
    });
    const state = applyFrames(EMPTY_CONVERSATION, [
      call(1, "a10", 10),
      call(2, "a20", 20),
      call(3, "a30", 30),
      result(4, "a10-call", { isError: true }),
      result(5, "a20-call", {}),
      result(6, "a30-call", { status: "incomplete" }),
    ]);
    expect(artifactOf(state, "a10-call")).toMatchObject({ isError: true, status: "failed" });
    expect(artifactOf(state, "a20-call")).toMatchObject({ status: "completed" });
    expect(artifactOf(state, "a30-call")).toMatchObject({ status: "incomplete" });
  });

  // Pages are read newest first, so the result can come before its call; the page that holds the
  // call holds no result of it, so its publisher sends the call `incomplete`.
  test("a result a newer page held wins over the incomplete its call says on the older page read after it", () => {
    const newer = mergeHistory(EMPTY_CONVERSATION, [
      {
        kind: "tool-result",
        result: {
          at: 50,
          isError: false,
          output: "hello",
          status: "completed",
          toolCallId: "a10-call",
          toolName: "read",
        },
        seq: 2,
        v: 1,
      },
    ]);
    const both = mergeHistory(newer, [call(1, "a10", 10, { status: "incomplete" })]);
    expect(artifactOf(both, "a10-call")).toMatchObject({ output: "hello", status: "completed" });
  });

  // A page's copy of a result carries the transcript's seq, so the result its publisher sends
  // again once the call's work ends wins over it; a viewer that holds no such call keeps the
  // result under the call's id, and nothing draws it.
  test("a live result sent again for a call held only from a page replaces the page's result, and draws nothing where no page held the call", () => {
    const result = (seq: number, fields: Record<string, unknown>) =>
      ({
        kind: "tool-result",
        result: { at: 50, isError: false, toolCallId: "a10-call", toolName: "read", ...fields },
        seq,
        v: 1,
      }) as Extract<AgentStreamFrame, { kind: "tool-result" }>;
    const page = mergeHistory(EMPTY_CONVERSATION, [
      call(1, "a10", 10, { status: "in_progress" }),
      result(1, { output: "started", status: "in_progress" }),
    ]);
    expect(artifactOf(page, "a10-call")).toMatchObject({ status: "in_progress" });
    const sent = result(900, { endedAt: 5000, output: "started", status: "completed" });
    expect(artifactOf(applyRenderableFrame(page, sent), "a10-call")).toMatchObject({
      endedAt: 5000,
      status: "completed",
    });
    const unheld = applyRenderableFrame(EMPTY_CONVERSATION, sent);
    expect(artifactOf(unheld, "a10-call")).toBeUndefined();
    expect(toThreadMessages(unheld)).toEqual([]);
  });

  // The publisher writes a placeholder line into a result's output for each image of the result,
  // for viewers older than its `images`; one past the cap is counted, not listed.
  test("a result's output drops one image placeholder for each image the result lists, and keeps every other line", () => {
    const result = (seq: number, id: string, fields: Record<string, unknown>) => ({
      kind: "tool-result",
      result: { at: 50, isError: false, toolCallId: id, toolName: "read", ...fields },
      seq,
      v: 1,
    });
    const image = (cursor: string) => ({ bytes: 206, cursor, mimeType: "image/png" });
    const state = applyFrames(EMPTY_CONVERSATION, [
      call(1, "a10", 10),
      call(2, "a20", 20),
      call(3, "a30", 30),
      result(4, "a10-call", { images: [image("i1")], output: "Read image\n[image]" }),
      result(5, "a20-call", {
        images: [image("i1"), image("i2")],
        imagesOmitted: 1,
        output: "See [image] below\n[image]\n[image]\n[image]\n[image]",
      }),
      result(6, "a30-call", { output: "[image]" }),
    ]);
    expect(artifactOf(state, "a10-call")?.output).toBe("Read image");
    expect(artifactOf(state, "a20-call")?.output).toBe("See [image] below\n[image]\n[image]");
    expect(artifactOf(state, "a30-call")?.output).toBe("[image]");
  });

  // A call that put its job in the background (Oh My Pi's backgrounded `bash`, Claude Code's
  // background `Bash` or launched agent) returns while the job runs, and its publisher shows the
  // same result again under a new seq once the job ends (`redrawResult`).
  test("a result that came back while its job runs keeps the call in progress past its turn's end and the person's next turn, until the result shown again ends it", () => {
    const backgrounded = (seq: number, fields: Record<string, unknown>) => ({
      kind: "tool-result",
      result: {
        at: 20,
        isError: false,
        output: "Backgrounded as job bg_1",
        toolCallId: "a10-call",
        toolName: "bash",
        ...fields,
      },
      seq,
      v: 1,
    });
    const running = applyFrames(EMPTY_CONVERSATION, [
      call(1, "a10", 10, {
        kind: "execute",
        startedAt: 10,
        status: "in_progress",
        toolName: "bash",
      }),
      backgrounded(2, { status: "in_progress" }),
      {
        kind: "turn",
        reason: "No turn is running.",
        running: false,
        seq: 3,
        stoppable: false,
        v: 1,
      },
      person(4, "u30", 30),
    ]);
    const before = artifactOf(running, "a10-call");
    expect(before).toMatchObject({ output: "Backgrounded as job bg_1", status: "in_progress" });
    expect(before).not.toHaveProperty("endedAt");

    const ended = applyFrames(running, [
      backgrounded(5, { endedAt: 2_400_010, status: "completed" }),
    ]);
    expect(artifactOf(ended, "a10-call")).toMatchObject({
      endedAt: 2_400_010,
      status: "completed",
    });
  });

  test("a call's children are those its result lists, in its order, then those the frame names for it, each drawn from the frame where it holds it, else from what the result sent", () => {
    const child = (id: string, toolCallId: string, state = "running") => ({
      id,
      state,
      title: id,
      toolCallId,
    });
    const state = applyFrames(EMPTY_CONVERSATION, [
      call(1, "a10", 10, { kind: "subagent" }),
      call(2, "a20", 20, { kind: "subagent" }),
      {
        kind: "tool-result",
        result: {
          at: 30,
          isError: false,
          output: "Spawned",
          toolCallId: "a10-call",
          toolName: "task",
          view: {
            children: ["listed", "dropped"],
            kind: "subagent",
            started: [
              { id: "listed", state: "running", title: "Listed as sent", transcript: "c:listed" },
              { agent: "explore", id: "dropped", state: "failed", title: "Dropped" },
            ],
          },
        },
        seq: 3,
        v: 1,
      },
      {
        kind: "subagents",
        seq: 4,
        subagents: [
          child("own", "a10-call"),
          child("other", "a20-call"),
          child("listed", "gone", "completed"),
        ],
        v: 1,
      },
    ]);
    expect(artifactOf(state, "a10-call")?.children).toEqual([
      { id: "listed", state: "completed", title: "listed", transcript: "c:listed" },
      { agent: "explore", id: "dropped", state: "failed", title: "Dropped" },
      { id: "own", state: "running", title: "own" },
    ]);
    expect(artifactOf(state, "a10-call")?.childrenOmitted).toBeUndefined();
    expect(artifactOf(state, "a20-call")?.children).toEqual([
      { id: "other", state: "running", title: "other" },
    ]);
  });

  test("a call that asks the person carries the question rule once: a question call, or an older plugin's ask, waiting while pending or in progress in a turn that streams no more", () => {
    const streaming = (frame: AgentStreamFrame): AgentStreamFrame =>
      frame.kind === "message"
        ? { ...frame, message: { ...frame.message, streaming: true } }
        : frame;
    const state = applyFrames(EMPTY_CONVERSATION, [
      call(1, "q", 10, { kind: "question", status: "pending", toolName: "ask_user_question" }),
      call(2, "ask", 20, { status: "in_progress", toolName: "ask" }),
      call(3, "named", 30, { kind: "other", status: "pending", toolName: "ask" }),
      call(4, "read", 40, { status: "pending" }),
      streaming(call(5, "live", 50, { kind: "question", status: "pending" })),
    ]);
    expect(artifactOf(state, "q-call")?.question).toEqual({ byName: false, waiting: true });
    expect(artifactOf(state, "ask-call")?.question).toEqual({ byName: true, waiting: true });
    expect(artifactOf(state, "named-call")?.question).toBeUndefined();
    expect(artifactOf(state, "read-call")?.question).toBeUndefined();
    expect(artifactOf(state, "live-call")?.question).toEqual({ byName: false, waiting: false });
    const answered = applyFrames(state, [
      {
        kind: "tool-result",
        result: {
          at: 60,
          isError: false,
          output: "Size first",
          toolCallId: "q-call",
          toolName: "ask",
        },
        seq: 6,
        v: 1,
      },
    ]);
    expect(artifactOf(answered, "q-call")?.question).toEqual({ byName: false, waiting: false });
  });

  test("a call counts the children its result lists that the slot does not hold, with those the result left out, and its result's images left out", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [
      call(1, "a10", 10, { kind: "subagent" }),
      {
        kind: "tool-result",
        result: {
          at: 30,
          images: [{ bytes: 10, cursor: "img-1", mimeType: "image/png" }],
          imagesOmitted: 3,
          isError: false,
          output: "Spawned",
          toolCallId: "a10-call",
          toolName: "task",
          view: { children: ["held", "dropped"], kind: "subagent", omitted: 2 },
        },
        seq: 2,
        v: 1,
      },
      {
        kind: "subagents",
        omitted: 1,
        seq: 3,
        subagents: [{ id: "held", state: "running", title: "held", toolCallId: "a10-call" }],
        v: 1,
      },
    ]);
    expect(artifactOf(state, "a10-call")).toMatchObject({ childrenOmitted: 3, imagesOmitted: 3 });
    expect(state.subagents?.omitted).toBe(1);
  });

  test("a runtime event of the compaction kind is a compaction row, and every other one a notice", () => {
    const compaction = {
      ...userMessage(1, "e:omp:compaction", "Oh My Pi compaction summary:", "Ten letters."),
    };
    const state = applyFrames(EMPTY_CONVERSATION, [
      { ...compaction, message: { ...compaction.message, eventKind: "compaction" } },
      userMessage(2, "e:omp:notice", "Oh My Pi hook:", "Formatted."),
    ]);
    expect(toThreadMessages(state).map((message) => message.content)).toEqual([
      [
        {
          data: {
            body: "Ten letters.",
            code: false,
            kind: "compaction",
            source: "Oh My Pi compaction summary:",
          },
          name: "agent-event",
          type: "data",
        },
      ],
      [
        {
          data: { body: "Formatted.", code: false, kind: "notice", source: "Oh My Pi hook:" },
          name: "agent-event",
          type: "data",
        },
      ],
    ]);
  });

  test("a notice about subagents carries the ids of the children its publisher names, for the view to tie it to their run by id", () => {
    const notice = userMessage(1, "e:omp:done", "Oh My Pi background result:", "Done.");
    const state = applyFrames(EMPTY_CONVERSATION, [
      { ...notice, message: { ...notice.message, subagentIds: ["HappyGopher"] } },
    ]);
    expect(toThreadMessages(state)[0]?.content).toEqual([
      {
        data: {
          body: "Done.",
          code: false,
          kind: "notice",
          source: "Oh My Pi background result:",
          subagentIds: ["HappyGopher"],
        },
        name: "agent-event",
        type: "data",
      },
    ]);
  });

  test("a frame about another message hands on the converted object of every message it leaves alone", () => {
    const before = applyFrames(EMPTY_CONVERSATION, [
      message(1, "a10", 10, "Reading.", false),
      call(2, "a20", 20),
    ]);
    const drawn = toThreadMessages(before);
    const after = toThreadMessages(applyFrames(before, [message(3, "a30", 30, "Done.", false)]));
    expect(after).toHaveLength(3);
    expect(after[0]).toBe(drawn[0]);
    expect(after[1]).toBe(drawn[1]);
  });

  test("a subagents frame that changes one call's child converts that call's message again and hands on the converted object of the message whose call's children it leaves alone", () => {
    const child = (id: string, toolCallId: string, state = "running") => ({
      id,
      state,
      title: id,
      toolCallId,
    });
    const subagents = (seq: number, state: string): unknown => ({
      kind: "subagents",
      seq,
      subagents: [child("own", "a10-call"), child("other", "a20-call", state)],
      v: 1,
    });
    const before = applyFrames(EMPTY_CONVERSATION, [
      call(1, "a10", 10, { kind: "subagent" }),
      call(2, "a20", 20, { kind: "subagent" }),
      subagents(3, "running"),
    ]);
    const drawn = toThreadMessages(before);
    const after = applyFrames(before, [subagents(4, "completed")]);
    const converted = toThreadMessages(after);
    expect(converted[0]).toBe(drawn[0]);
    expect(converted[1]).not.toBe(drawn[1]);
    expect(artifactOf(after, "a20-call")?.children).toEqual([
      { id: "other", state: "completed", title: "other" },
    ]);
  });
});

// A new chain (a `/clear`, a branch move) replaces the conversation it ends: its turns, its to-do
// list and its subagents, all but frames that arrived after its boundary.
describe("a conversation the session cleared", () => {
  const plan = (seq: number): unknown => ({
    kind: "plan",
    plan: { entries: [{ content: "Read a.txt", status: "in_progress" }] },
    seq,
    v: 1,
  });
  const subagents = (seq: number): unknown => ({
    kind: "subagents",
    seq,
    subagents: [{ id: "Child", state: "running", title: "Print the date", toolCallId: "t1" }],
    v: 1,
  });

  test("takes the old chain's plan and subagents with it, and keeps those sent after it", () => {
    const before = applyFrames(EMPTY_CONVERSATION, [plan(3), subagents(4)]);
    const cleared = applyFrame(before, { kind: "conversation-cleared", seq: 10, v: 1 });
    expect(cleared.plan).toBeUndefined();
    expect(cleared.subagents).toBeUndefined();
    const after = applyFrames(EMPTY_CONVERSATION, [plan(12), subagents(13)]);
    const late = applyFrame(after, { kind: "conversation-cleared", seq: 10, v: 1 });
    expect(late.plan?.seq).toBe(12);
    expect(late.subagents?.seq).toBe(13);
  });

  test("keeps out a plan or subagents frame from before the clear that arrives after it, and takes one sent after it", () => {
    const clear = { kind: "conversation-cleared", seq: 10, v: 1 };
    const live = applyFrames(EMPTY_CONVERSATION, [
      plan(3),
      subagents(4),
      clear,
      plan(5),
      subagents(6),
    ]);
    expect(live.plan).toBeUndefined();
    expect(live.subagents).toBeUndefined();
    const after = applyFrames(live, [plan(11), subagents(12)]);
    expect(after.plan?.seq).toBe(11);
    expect(after.subagents?.seq).toBe(12);
  });

  test("keeps out a plan or subagents frame from before the clear that a later replay holds, and takes one sent after it", () => {
    const cleared = applyFrames(EMPTY_CONVERSATION, [
      plan(3),
      subagents(4),
      { kind: "conversation-cleared", seq: 10, v: 1 },
    ]);
    const replayed = mergeReplay(cleared, [plan(5), subagents(6)]);
    expect(replayed.plan).toBeUndefined();
    expect(replayed.subagents).toBeUndefined();
    const after = mergeReplay(replayed, [plan(11), subagents(12)]);
    expect(after.plan?.seq).toBe(11);
    expect(after.subagents?.seq).toBe(12);
  });
});

// The publisher writes a placeholder text part for each image of a message, for viewers older than
// the `images` field; a viewer that draws the images draws no placeholder beside them.
describe("a message that carries images", () => {
  const withImages = (fields: Record<string, unknown>): AgentStreamFrame =>
    ({
      kind: "message",
      message: {
        at: 10,
        id: "u10",
        parts: [
          { text: "Look at this", type: "text" },
          { text: PICTURE_PLACEHOLDER, type: "text" },
        ],
        role: "user",
        streaming: false,
        ...fields,
      },
      seq: 1,
      v: 1,
    }) as AgentStreamFrame;
  const image = { bytes: 10, cursor: "img-1", mimeType: "image/png" };

  test("draws its images in place of their placeholder parts, with the count of those left out", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [
      withImages({ images: [image], imagesOmitted: 2 }),
    ]);
    expect(toThreadMessages(state)[0]?.content).toEqual([
      { text: "Look at this", type: "text" },
      { data: { images: [image], omitted: 2 }, name: "agent-images", type: "data" },
    ]);
  });

  test("from an older publisher, which sends no images, keeps its placeholder parts", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [withImages({})]);
    expect(toThreadMessages(state)[0]?.content).toEqual([
      { text: "Look at this", type: "text" },
      { text: PICTURE_PLACEHOLDER, type: "text" },
    ]);
  });

  test("a count of images left out that is no count is dropped alone", () => {
    const state = applyFrames(EMPTY_CONVERSATION, [
      withImages({ images: [image], imagesOmitted: -1 }),
    ]);
    expect(toThreadMessages(state)[0]?.content).toEqual([
      { text: "Look at this", type: "text" },
      { data: { images: [image] }, name: "agent-images", type: "data" },
    ]);
  });
});
