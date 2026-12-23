import { expect, test } from "bun:test";

import { readRenderableFrame } from "./renderable-frame";

const notice = (subagentIds: unknown): unknown => ({
  kind: "message",
  message: {
    at: 10,
    id: "e:notice",
    parts: [{ text: 'Agent "Count the files" finished', type: "text" }],
    role: "user",
    streaming: false,
    ...(subagentIds === undefined ? {} : { subagentIds }),
  },
  seq: 2,
  v: 1,
});

const result = (view: unknown): unknown => ({
  kind: "tool-result",
  result: {
    at: 20,
    output: "done",
    status: "completed",
    toolCallId: "call-1",
    toolName: "Agent",
    view,
  },
  seq: 3,
  v: 1,
});

test("a notice keeps the children it names, and a malformed list of them is dropped alone", () => {
  const read = (ids: unknown) => {
    const frame = readRenderableFrame(notice(ids));
    return frame?.kind === "message" ? frame.message : undefined;
  };
  expect(read(["a1"])?.subagentIds).toEqual(["a1"]);
  for (const dropped of [[], "a1", [7], { a1: true }]) {
    const message = read(dropped);
    expect(message?.parts).toEqual([{ text: 'Agent "Count the files" finished', type: "text" }]);
    expect(message).not.toHaveProperty("subagentIds");
  }
});

test("a result keeps the children its call started and an update's changes, each dropped alone where malformed", () => {
  const view = (fields: Record<string, unknown>) => {
    const frame = readRenderableFrame(result(fields));
    return frame?.kind === "tool-result" ? frame.result.view : undefined;
  };
  const started = [{ id: "a1", state: "completed", title: "Count the files" }] as const;
  expect(view({ children: ["a1"], kind: "subagent", started })).toEqual({
    children: ["a1"],
    kind: "subagent",
    started,
  });
  expect(
    view({ children: ["a1"], kind: "subagent", started: [{ ...started[0], id: "b2" }] })
  ).toEqual({ children: ["a1"], kind: "subagent" });
  const plan = { entries: [{ content: "Count the files", status: "completed" }] } as const;
  const changes = [{ content: "Count the files", from: "in_progress", to: "completed" }] as const;
  expect(view({ changes, kind: "plan", plan })).toEqual({ changes, kind: "plan", plan });
  expect(view({ changes: [{ content: "Count the files" }], kind: "plan", plan })).toEqual({
    kind: "plan",
    plan,
  });
});

test("a frame reading drops nothing from comes back as given, and one it drops a part or a field from as a cleaned copy", () => {
  const text = { text: "Reading the file.", type: "text" } as const;
  const call = {
    argsText: "{}",
    toolCallId: "call-1",
    toolName: "read",
    type: "tool-call",
    view: { kind: "read", path: "a.ts" },
  };
  const turn = (parts: readonly unknown[]) => ({
    kind: "message",
    message: { at: 10, id: "a1", parts, role: "assistant", streaming: false },
    seq: 2,
    v: 1,
  });
  const answered = {
    kind: "tool-result",
    result: {
      at: 20,
      isError: false,
      output: "done",
      toolCallId: "call-1",
      toolName: "Agent",
      view: { children: ["a1"], kind: "subagent" },
    },
    seq: 3,
    v: 1,
  };
  for (const frame of [turn([text, call]), answered]) {
    expect<unknown>(readRenderableFrame(frame)).toBe(frame);
  }

  const given = turn([
    { ...text, cached: true },
    { ...call, view: { kind: "read" } },
    { type: "image" },
  ]);
  const before = structuredClone(given);
  const read = readRenderableFrame(given);
  expect<unknown>(read).not.toBe(given);
  expect(read?.kind === "message" ? read.message.parts : undefined).toStrictEqual([
    text,
    { argsText: "{}", toolCallId: "call-1", toolName: "read", type: "tool-call" },
  ]);
  expect(given).toStrictEqual(before);

  const unmarked = result({ kind: "edit" });
  const cleaned = readRenderableFrame(unmarked);
  expect<unknown>(cleaned).not.toBe(unmarked);
  expect(cleaned?.kind === "tool-result" ? cleaned.result : undefined).toStrictEqual({
    at: 20,
    isError: false,
    output: "done",
    status: "completed",
    toolCallId: "call-1",
    toolName: "Agent",
  });
});
