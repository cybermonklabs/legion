import { beforeAll, expect, test } from "bun:test";
import { act, renderHook } from "@testing-library/react";

import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { useBlockDraws } from "./block-question";

beforeAll(warmMarkdownRenderer);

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

test("the editor's new content node must draw the saved question before hand-back", async () => {
  const { frame, content } = blockFrame(ORIGINAL);
  try {
    const { result } = renderHook(() => useBlockDraws(frame, REWRITTEN));
    expect(result.current).toBe(false);
    await act(async () => {
      const replacement = content.cloneNode(false) as HTMLElement;
      replacement.textContent = REWRITTEN;
      content.replaceWith(replacement);
    });
    expect(result.current).toBe(true);
  } finally {
    frame.remove();
  }
});

test("the block's options cannot make its stale question look saved", async () => {
  const before = "Should we go ahead?";
  const after = "Ship the release now?";
  const { frame, content } = blockFrame(before);
  content.insertAdjacentHTML(
    "beforeend",
    "<ul><li>Ship the release now: the export is done.</li></ul>"
  );
  try {
    const { result } = renderHook(() => useBlockDraws(frame, after));
    expect(result.current).toBe(false);
    await act(async () => {
      const replacement = content.cloneNode(true) as HTMLElement;
      const question = replacement.querySelector("p");
      if (question === null) throw new Error("the decision block has no question paragraph");
      question.textContent = after;
      content.replaceWith(replacement);
    });
    expect(result.current).toBe(true);
  } finally {
    frame.remove();
  }
});

test("the current decision node must lose the repeated clause before hand-back", async () => {
  const after = "Run the *flip-audit* now. Ref: dispatch://DEMO-1";
  const before = "Run the *flip-audit* now. Run the *flip-audit* now. Ref: DEMO-1";
  const saved = "Run the *flip-audit* now. Ref: DEMO-1";
  const { frame, content } = blockFrame(saved);
  try {
    const { rerender, result } = renderHook(
      ({ editorQuestion }) => useBlockDraws(frame, after, editorQuestion),
      { initialProps: { editorQuestion: before } }
    );
    expect(result.current).toBe(false);
    await act(async () => {
      const replacement = content.cloneNode(true);
      content.replaceWith(replacement);
      rerender({ editorQuestion: saved });
    });
    expect(result.current).toBe(true);
  } finally {
    frame.remove();
  }
});

test("shorter wording made of existing words waits for that exact order", async () => {
  const prefix = "Finding from the tester. ";
  const suffix = " Ref: dispatch://DEMO-1";
  const before = "Audit the flip first, or move the ledger first and audit after?";
  const after = "Audit first, or move first?";
  const { frame, content } = blockFrame(`${prefix}${before} Ref: DEMO-1`);
  try {
    const { result } = renderHook(() => useBlockDraws(frame, prefix + after + suffix));
    expect(result.current).toBe(false);
    await act(async () => {
      content.textContent = `${prefix}${after} Ref: DEMO-1`;
    });
    expect(result.current).toBe(true);
  } finally {
    frame.remove();
  }
});
