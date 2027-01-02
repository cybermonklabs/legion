import { expect, test } from "bun:test";
import type { Ask } from "@legion/contracts";
import { renderHook } from "@testing-library/react";
import { useKeptServedAsks } from "./kept-served-asks";
import type { AskBlockHost, ServedAsk } from "./typed-block-drawing";

function host(blockId: string, key: number): AskBlockHost {
  return {
    footer: document.createElement("div"),
    header: document.createElement("div"),
    key,
    node: { attrs: { blockId } } as unknown as AskBlockHost["node"],
  };
}

const hosts = [host("b-1", 1), host("b-2", 2)];
const first = { id: "ask-1" } as Ask;
const second = { id: "ask-2" } as Ask;

function served(asks: Readonly<Record<string, Ask>>) {
  return (blockId: string): ServedAsk | undefined => {
    const ask = asks[blockId];
    return ask === undefined ? undefined : { ask };
  };
}

test("a block whose ask did not change keeps the served object it drew with, while a changed block gets its new one", () => {
  const view = renderHook(({ read }) => useKeptServedAsks(hosts, read), {
    initialProps: { read: served({ "b-1": first, "b-2": second }) },
  });
  const before = view.result.current;
  const edited = { ...first, question: "Edited?" } as Ask;
  view.rerender({ read: served({ "b-1": edited, "b-2": second }) });
  const after = view.result.current;
  expect(after.get("b-2"), "the unchanged block keeps its served object").toBe(before.get("b-2"));
  expect(after.get("b-1")).not.toBe(before.get("b-1"));
  expect(after.get("b-1")).toEqual({ ask: edited });
});

test("a block's answer facts that read the same keep their served object", () => {
  const facts =
    (state: string) =>
    (blockId: string): ServedAsk | undefined =>
      blockId === "b-1"
        ? {
            rendered: {
              answerText: "Ship it.",
              answeredAt: "2026-12-25T00:00:00Z",
              answeredBy: "alice",
              copiedFrom: undefined,
              selected: ["Ship"],
              state,
            },
          }
        : undefined;
  const view = renderHook(({ read }) => useKeptServedAsks(hosts, read), {
    initialProps: { read: facts("answered") },
  });
  const before = view.result.current.get("b-1");
  view.rerender({ read: facts("answered") });
  expect(view.result.current.get("b-1")).toBe(before);
  view.rerender({ read: facts("resolved") });
  expect(view.result.current.get("b-1")).not.toBe(before);
});
