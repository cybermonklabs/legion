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
  const { result } = renderHook(() => useBlockDraws(null, REWRITTEN));
  expect(result.current).toBe(true);
});

test("the block's text draws the rewrite only once its words are there", async () => {
  const { content, frame } = blockFrame(ORIGINAL);
  try {
    const { result } = renderHook(() => useBlockDraws(frame, REWRITTEN));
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
    const { result } = renderHook(() => useBlockDraws(frame, reordered));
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
    const { result } = renderHook(() => useBlockDraws(frame, linked));
    expect(result.current).toBe(true);
  } finally {
    frame.remove();
  }
});

test("a change of one short number is not drawn until the block holds that number", async () => {
  const before = "Should the hold last 10 days?";
  const after = "Should the hold last 90 days?";
  const { content, frame } = blockFrame(before);
  try {
    const { result } = renderHook(() => useBlockDraws(frame, after));
    expect(result.current).toBe(false);
    await act(async () => {
      content.innerHTML = "<p>Should the hold last 90 days?</p>";
    });
    expect(result.current).toBe(true);
  } finally {
    frame.remove();
  }
});

test("a change of one short word is not drawn while the old word is still there", async () => {
  const before = "Run the audit now or let it wait?";
  const after = "Run the audit now or let it run?";
  const { content, frame } = blockFrame(before);
  try {
    const { result } = renderHook(() => useBlockDraws(frame, after));
    expect(result.current).toBe(false);
    await act(async () => {
      content.innerHTML = "<p>Run the audit now or let it run?</p>";
    });
    expect(result.current).toBe(true);
  } finally {
    frame.remove();
  }
});

test("a new word in the choices does not count as saved question wording", async () => {
  const { content, frame } = blockFrame("Run it before the nightly export?");
  try {
    content.insertAdjacentHTML("beforeend", "<ul><li>Run in the morning</li></ul>");
    const { result } = renderHook(() =>
      useBlockDraws(frame, "Run it after the morning export?")
    );
    expect(result.current).toBe(false);
    await act(async () => {
      content.innerHTML = "<p>Run it after the morning export?</p><ul><li>Wait</li></ul>";
    });
    expect(result.current).toBe(true);
  } finally {
    frame.remove();
  }
});
