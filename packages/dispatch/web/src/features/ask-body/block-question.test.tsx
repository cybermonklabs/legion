import { expect, test } from "bun:test";
import { act, renderHook } from "@testing-library/react";

import { useBlockDraws } from "./block-question";

function blockFrame(text: string): { frame: HTMLElement; content: HTMLElement } {
  const frame = document.createElement("section");
  const content = document.createElement("div");
  content.setAttribute("data-proof-block-content", "");
  content.innerHTML = `<p>${text}</p>`;
  frame.append(content);
  document.body.append(frame);
  return { content, frame };
}

const ORIGINAL = "Should the flip audit run before the ledger moves?";
const REWRITTEN = "Run the flip audit first, or move the ledger first and audit after?";

test("off a decision block the text counts as drawn", () => {
  const { result } = renderHook(() => useBlockDraws(null, REWRITTEN, ORIGINAL));
  expect(result.current).toBe(true);
});

test("the block's text draws the rewrite only once its words are there", async () => {
  const { content, frame } = blockFrame(ORIGINAL);
  try {
    const { result } = renderHook(() => useBlockDraws(frame, REWRITTEN, ORIGINAL));
    expect(result.current).toBe(false);
    await act(async () => {
      content.innerHTML = `<p>${REWRITTEN.replace("audit", "<strong>audit</strong>")}</p>`;
    });
    expect(result.current).toBe(true);
  } finally {
    frame.remove();
  }
});

test("a rewrite that only reorders the words is drawn once the block holds them in its order", async () => {
  const reordered = "the ledger moves before the flip audit should run?";
  const { content, frame } = blockFrame(ORIGINAL);
  try {
    const { result } = renderHook(() => useBlockDraws(frame, reordered, ORIGINAL));
    expect(result.current).toBe(false);
    await act(async () => {
      content.innerHTML = `<p>${reordered}</p>`;
    });
    expect(result.current).toBe(true);
  } finally {
    frame.remove();
  }
});

test("a link's address and a picture are not words the block must draw", () => {
  const linked =
    "Read [the flip audit's report](https://example.test/r) ![chart](https://example.test/c.png) first.";
  const { frame } = blockFrame("Read the flip audit's report first.");
  try {
    const { result } = renderHook(() => useBlockDraws(frame, linked, ORIGINAL));
    expect(result.current).toBe(true);
  } finally {
    frame.remove();
  }
});
