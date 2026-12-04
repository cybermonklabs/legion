import { afterEach, expect, mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import type { DisplayTree } from "../../api/types";
import {
  EMPTY_READING,
  forgetStoredTextReader,
  loadStoredTextReader,
  type ReadingSurface,
  storedTextBlocks,
  storedTextChoice,
  storedTextDocument,
  storedTextParses,
  storedTextReading,
  useDrawnStoredText,
  useMarkdownHeadline,
  useStoredTextReader,
} from "./display-reading";
import { MarkdownBody } from "./MarkdownBody";
import * as markdownEngine from "./markdown-engine";
import { loadedEngine, warmMarkdownRenderer } from "./markdown-engine";
import { markdownWorkerThreshold } from "./markdown-worker-threshold";
import { installFakeParseWorker, restoreParseWorker } from "./parse-worker-fixture";
import { wordsOf } from "./tree-fragment";

interface FakeStoredTextReader {
  readonly storedReading: (markdown: string) => DisplayTree;
}

const ALL_SURFACES: readonly ReadingSurface[] = [
  "issue-contents",
  "target-name",
  "decision-change",
  "spec-decided-by",
  "row-text",
  "node-line",
  "change-marks",
];

function validTree(words = "Server words."): DisplayTree {
  return {
    content: [{ content: [{ text: words, type: "text" }], type: "paragraph" }],
    type: "doc",
  };
}

function withQueries(children: ReactNode): ReactNode {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return createElement(QueryClientProvider, { client }, children);
}

function surfaceSnapshot(): Record<ReadingSurface, number> {
  return {
    "change-marks": storedTextParses("change-marks"),
    "decision-change": storedTextParses("decision-change"),
    "issue-contents": storedTextParses("issue-contents"),
    "node-line": storedTextParses("node-line"),
    "row-text": storedTextParses("row-text"),
    "spec-decided-by": storedTextParses("spec-decided-by"),
    "target-name": storedTextParses("target-name"),
  };
}

function surfaceDeltas(before: Record<ReadingSurface, number>): Record<ReadingSurface, number> {
  const after = surfaceSnapshot();
  const delta = {} as Record<ReadingSurface, number>;
  for (const surface of ALL_SURFACES) {
    delta[surface] = after[surface] - before[surface];
  }
  return delta;
}

afterEach(() => {
  cleanup();
  restoreParseWorker();
});

// S1: never loaded + valid tree whose `content` is an array -> exact tree, no load, 0 parses.
test("S1: a text with a valid display tree returns that tree without loading or parsing", () => {
  forgetStoredTextReader();
  const before = storedTextParses();
  const tree = validTree("Keep the server reading.");
  const status = renderHook(() => useStoredTextReader());
  try {
    expect(status.result.current).toBe("idle");
    const reading = storedTextReading("Keep the **server** reading.", tree, "issue-contents");
    expect(reading).toBe(tree);
    expect(status.result.current).toBe("idle");
    expect(storedTextParses() - before).toBe(0);
  } finally {
    status.unmount();
  }
});

// S2: never loaded + "" with no tree -> EMPTY_READING, no load, 0 parses.
test("S2: empty stored text with no tree returns EMPTY_READING without loading or parsing", () => {
  forgetStoredTextReader();
  const before = storedTextParses();
  const status = renderHook(() => useStoredTextReader());
  try {
    const reading = storedTextReading("", undefined, "issue-contents");
    expect(reading).toBe(EMPTY_READING);
    expect(status.result.current).toBe("idle");
    expect(storedTextParses() - before).toBe(0);
  } finally {
    status.unmount();
  }
});

// S2b: ready + whitespace-only texts with no tree -> parsed by reader, non-breaking space kept.
test("S2b: whitespace-only stored text is not empty and keeps a non-breaking space", async () => {
  await loadStoredTextReader();
  const before = surfaceSnapshot();
  const nbsp = storedTextReading("\u00a0", undefined, "target-name");
  const blank = storedTextReading(" \n\t", undefined, "target-name");
  expect(nbsp).toEqual({
    content: [{ content: [{ text: "\u00a0", type: "text" }], type: "paragraph" }],
    type: "doc",
  });
  expect(blank).toEqual({ type: "doc" });
  expect(surfaceDeltas(before)).toEqual({
    "change-marks": 0,
    "decision-change": 0,
    "issue-contents": 0,
    "node-line": 0,
    "row-text": 0,
    "spec-decided-by": 0,
    "target-name": 2,
  });
});

// S3: never loaded + text with markup and no tree -> undefined, load starts, count 0.
test("S3: non-empty stored text with no tree returns undefined while starting the reader load", async () => {
  forgetStoredTextReader();
  const before = storedTextParses();
  const status = renderHook(() => useStoredTextReader());
  try {
    expect(status.result.current).toBe("idle");
    const first = storedTextReading("Ship **bold** words.", undefined, "issue-contents");
    expect(first).toBeUndefined();
    expect(storedTextParses() - before).toBe(0);
    await waitFor(() => expect(status.result.current).toBe("ready"));
  } finally {
    status.unmount();
  }
});

// S4: never loaded + text with markup and `{ type: "doc" }` (no content array) -> undefined, load starts, count 0.
test("S4: a tree without a content array falls back to loading the stored-text reader", async () => {
  forgetStoredTextReader();
  const before = storedTextParses();
  const status = renderHook(() => useStoredTextReader());
  try {
    const first = storedTextReading("Ship **bold** words.", { type: "doc" }, "decision-change");
    expect(first).toBeUndefined();
    expect(storedTextParses() - before).toBe(0);
    await waitFor(() => expect(status.result.current).toBe("ready"));
  } finally {
    status.unmount();
  }
});

// S5: loading + a second call on another surface -> undefined, no second load, count 0.
test("S5: a second call while loading starts no second load and parses nothing", () => {
  forgetStoredTextReader();
  const deferred = Promise.withResolvers<FakeStoredTextReader>();
  const loader = mock(() => deferred.promise);
  const before = storedTextParses();
  try {
    void loadStoredTextReader(loader);
    const second = storedTextReading("Another **text**.", undefined, "target-name");
    expect(second).toBeUndefined();
    expect(loader).toHaveBeenCalledTimes(1);
    expect(storedTextParses() - before).toBe(0);
  } finally {
    forgetStoredTextReader();
  }
});

// S6: loading + load resolves -> every useStoredTextReader() subscriber re-renders and reads "ready".
test("S6: resolving the stored-text reader load notifies every subscriber with ready", async () => {
  forgetStoredTextReader();
  const deferred = Promise.withResolvers<FakeStoredTextReader>();
  const before = storedTextParses();
  let firstDraws = 0;
  let secondDraws = 0;
  const first = renderHook(() => {
    firstDraws += 1;
    return useStoredTextReader();
  });
  const second = renderHook(() => {
    secondDraws += 1;
    return useStoredTextReader();
  });
  try {
    expect(first.result.current).toBe("idle");
    expect(second.result.current).toBe("idle");
    const drawsBefore = { first: firstDraws, second: secondDraws };
    const loading = loadStoredTextReader(() => deferred.promise);
    const fakeReader: FakeStoredTextReader = {
      storedReading: () => validTree(),
    };
    await act(async () => {
      deferred.resolve(fakeReader);
      await loading;
    });
    expect(first.result.current).toBe("ready");
    expect(second.result.current).toBe("ready");
    expect(firstDraws).toBeGreaterThan(drawsBefore.first);
    expect(secondDraws).toBeGreaterThan(drawsBefore.second);
    expect(storedTextParses() - before).toBe(0);
  } finally {
    first.unmount();
    second.unmount();
    forgetStoredTextReader();
  }
});

// S7: ready + text with markup, holder A -> reader's reading, +1 under that surface only.
test("S7: once ready, a text with markup is read by the stored-text reader and counted under its surface", async () => {
  await loadStoredTextReader();
  const before = surfaceSnapshot();
  const holderA = {};
  const reading = storedTextReading(
    "Ship **bold** and `code`.",
    undefined,
    "issue-contents",
    holderA
  );
  expect(reading).toEqual({
    content: [
      {
        content: [
          { text: "Ship ", type: "text" },
          { marks: [{ type: "strong" }], text: "bold", type: "text" },
          { text: " and ", type: "text" },
          { marks: [{ type: "inlineCode" }], text: "code", type: "text" },
          { text: ".", type: "text" },
        ],
        type: "paragraph",
      },
    ],
    type: "doc",
  });
  expect(surfaceDeltas(before)).toEqual({
    "change-marks": 0,
    "decision-change": 0,
    "issue-contents": 1,
    "node-line": 0,
    "row-text": 0,
    "spec-decided-by": 0,
    "target-name": 0,
  });
});

// S8: ready + same text again, holder A -> exact same object, count unchanged.
test("S8: reading the same text again for the same holder returns the remembered reading with no new parse", async () => {
  await loadStoredTextReader();
  const holderA = {};
  const text = "Keep **remembered** words.";
  const first = storedTextReading(text, undefined, "spec-decided-by", holderA);
  const before = storedTextParses();
  const second = storedTextReading(text, undefined, "spec-decided-by", holderA);
  expect(second).toBe(first);
  expect(storedTextParses() - before).toBe(0);
});

// S9: ready + holder A, another text -> that text's reading, count +1.
test("S9: reading a different text for the same holder parses the new text", async () => {
  await loadStoredTextReader();
  const holderA = {};
  storedTextReading("First **text**.", undefined, "issue-contents", holderA);
  const before = surfaceSnapshot();
  const next = storedTextReading("Second **text**.", undefined, "issue-contents", holderA);
  expect(next).toBeDefined();
  expect(next === undefined ? "" : wordsOf(next)).toBe("Second text.");
  expect(surfaceDeltas(before)).toEqual({
    "change-marks": 0,
    "decision-change": 0,
    "issue-contents": 1,
    "node-line": 0,
    "row-text": 0,
    "spec-decided-by": 0,
    "target-name": 0,
  });
});

// S10: ready + same text, holder B -> equal reading, count +1 (no cross-holder sharing).
test("S10: two different holders of the same text each parse it once with no cross-holder sharing", async () => {
  await loadStoredTextReader();
  const text = "Shared **words** on two holders.";
  const holderA = {};
  const holderB = {};
  const fromA = storedTextReading(text, undefined, "target-name", holderA);
  const before = storedTextParses("target-name");
  const fromB = storedTextReading(text, undefined, "target-name", holderB);
  expect(fromB).toEqual(fromA);
  expect(storedTextParses("target-name") - before).toBe(1);
});

// S11: ready + no holder, same call twice -> two equal readings, count +2.
test("S11: calls with no holder are not memoised and count each read", async () => {
  await loadStoredTextReader();
  const text = "Unheld **words** read twice.";
  const before = storedTextParses("decision-change");
  const first = storedTextReading(text, undefined, "decision-change");
  const second = storedTextReading(text, undefined, "decision-change");
  expect(second).toEqual(first);
  expect(storedTextParses("decision-change") - before).toBe(2);
});

// S12: ready + 900 holders and texts drawn twice -> +900 on first draw, +0 on second draw.
test("S12: 900 distinct holders and texts parse once on the first draw and zero times on the second", async () => {
  await loadStoredTextReader();
  const run = crypto.randomUUID();
  const texts = Array.from(
    { length: 900 },
    (_, at) =>
      `The run \`bun run test:web web/src/case-${at}.test.ts\` ends with **0 fail**, and names each test below as passed (${run}).\n` +
      `- the first named test of case ${at}: pass\n- the second named test of case ${at}: pass\n` +
      `${"It held at the head, read with the junit report. ".repeat(12)}`
  );
  const holders = texts.map(() => ({}));
  const before = storedTextParses("issue-contents");
  for (const [at, text] of texts.entries()) {
    storedTextReading(text, undefined, "issue-contents", holders[at]);
  }
  const firstDraw = storedTextParses("issue-contents");
  expect(firstDraw - before, "the first draw parses each text once").toBe(texts.length);
  for (const [at, text] of texts.entries()) {
    storedTextReading(text, undefined, "issue-contents", holders[at]);
  }
  expect(storedTextParses("issue-contents") - firstDraw, "texts the second draw parsed again").toBe(
    0
  );
});

// S13: never loaded + load rejects -> subscribers draw again and read "failed"; characters reading, count 0.
test("S13: a rejected reader load notifies subscribers with failed and answers the characters reading", async () => {
  forgetStoredTextReader();
  const before = storedTextParses();
  const status = renderHook(() => useStoredTextReader());
  try {
    expect(status.result.current).toBe("idle");
    await act(async () => {
      await loadStoredTextReader(() => Promise.reject(new Error("chunk failed")));
    });
    expect(status.result.current).toBe("failed");
    const text = "Keep **raw** characters.";
    const reading = storedTextReading(text, undefined, "issue-contents");
    expect(reading).toEqual({
      content: [{ content: [{ text, type: "text" }], type: "paragraph" }],
      type: "doc",
    });
    expect(storedTextParses() - before).toBe(0);
  } finally {
    status.unmount();
    forgetStoredTextReader();
  }
});

// S14: failed + another call -> characters reading, no second load, count 0.
test("S14: after failure, later calls return the characters reading without retrying the load", async () => {
  forgetStoredTextReader();
  const loader = mock(() => Promise.reject(new Error("chunk failed")));
  const before = storedTextParses();
  try {
    await loadStoredTextReader(loader);
    const first = storedTextReading("First **line**.", undefined, "target-name");
    const second = storedTextReading("Second **line**.", undefined, "issue-contents");
    await loadStoredTextReader(loader);
    expect(first).toEqual({
      content: [{ content: [{ text: "First **line**.", type: "text" }], type: "paragraph" }],
      type: "doc",
    });
    expect(second).toEqual({
      content: [{ content: [{ text: "Second **line**.", type: "text" }], type: "paragraph" }],
      type: "doc",
    });
    expect(loader).toHaveBeenCalledTimes(1);
    expect(storedTextParses() - before).toBe(0);
  } finally {
    forgetStoredTextReader();
  }
});

// S14b: failed + onFailure: "none" -> undefined, no second load, count 0.
test("S14b: after failure, onFailure none returns undefined without retrying the load", async () => {
  forgetStoredTextReader();
  const loader = mock(() => Promise.reject(new Error("chunk failed")));
  const before = storedTextParses();
  try {
    await loadStoredTextReader(loader);
    const holder = {};
    const reading = storedTextReading("## Heading only", undefined, "decision-change", holder, {
      onFailure: "none",
    });
    expect(reading).toBeUndefined();
    expect(loader).toHaveBeenCalledTimes(1);
    expect(storedTextParses() - before).toBe(0);
  } finally {
    forgetStoredTextReader();
  }
});

// S15: storedTextChoice handles valid tree, omitted markdown, empty markdown, and missing/invalid tree.
test("S15: storedTextChoice prefers a valid tree, then omitted, then empty, then markdown", () => {
  forgetStoredTextReader();
  const before = storedTextParses();
  const tree = validTree("From server.");
  expect(storedTextChoice(undefined, tree)).toEqual({ tree });
  expect(storedTextChoice("From **markdown**.", tree)).toEqual({ tree });
  expect(storedTextChoice(undefined, undefined)).toEqual({ none: true });
  expect(storedTextChoice("", undefined)).toEqual({ tree: EMPTY_READING });
  expect(storedTextChoice("From **markdown**.", undefined)).toEqual({
    markdown: "From **markdown**.",
  });
  expect(storedTextChoice("From **markdown**.", { type: "doc" })).toEqual({
    markdown: "From **markdown**.",
  });
  expect(storedTextParses() - before).toBe(0);
});

// S16: storedTextDocument before warm returns undefined; warmed draws tree (0 parses) and parses markdown (+1 under change-marks).
test("S16: storedTextDocument returns undefined before warm, draws trees without parsing, and counts markdown parses", async () => {
  await warmMarkdownRenderer();
  const before = surfaceSnapshot();
  const tree = validTree("Baseline from tree.");

  const cold = spyOn(markdownEngine, "loadedEngine").mockReturnValue(undefined);
  try {
    expect(storedTextDocument("Baseline from **markdown**.", tree, "change-marks")).toBeUndefined();
    expect(
      storedTextDocument("Baseline from **markdown**.", undefined, "change-marks")
    ).toBeUndefined();
  } finally {
    cold.mockRestore();
  }
  expect(surfaceDeltas(before)).toEqual({
    "change-marks": 0,
    "decision-change": 0,
    "issue-contents": 0,
    "node-line": 0,
    "row-text": 0,
    "spec-decided-by": 0,
    "target-name": 0,
  });

  const fromTree = storedTextDocument("Baseline from **markdown**.", tree, "change-marks");
  expect(fromTree?.textContent).toBe("Baseline from tree.");
  expect(storedTextParses("change-marks") - before["change-marks"]).toBe(0);

  const fromMarkdown = storedTextDocument("Baseline from **markdown**.", undefined, "change-marks");
  expect(fromMarkdown?.textContent).toBe("Baseline from markdown.");
  expect(surfaceDeltas(before)).toEqual({
    "change-marks": 1,
    "decision-change": 0,
    "issue-contents": 0,
    "node-line": 0,
    "row-text": 0,
    "spec-decided-by": 0,
    "target-name": 0,
  });
});

// S17: storedTextBlocks drops headings from a valid tree or splits markdown by blank lines dropping headings.
test("S17: storedTextBlocks returns non-heading blocks from a tree or blank-line markdown blocks", () => {
  const before = storedTextParses();
  const firstParagraph: DisplayTree = {
    content: [{ text: "First paragraph.", type: "text" }],
    type: "paragraph",
  };
  const secondParagraph: DisplayTree = {
    content: [{ text: "Second paragraph.", type: "text" }],
    type: "paragraph",
  };
  const tree: DisplayTree = {
    content: [
      { attrs: { level: 2 }, content: [{ text: "Decision title", type: "text" }], type: "heading" },
      firstParagraph,
      secondParagraph,
    ],
    type: "doc",
  };
  const markdown = "## Decision title\n\nFirst paragraph.\n\nSecond paragraph.";

  const fromTree = storedTextBlocks(markdown, tree);
  expect(fromTree.kind).toBe("tree");
  if (fromTree.kind === "tree") {
    expect(fromTree.blocks).toEqual([firstParagraph, secondParagraph]);
  }

  const fromMarkdown = storedTextBlocks(markdown, undefined);
  expect(fromMarkdown).toEqual({
    blocks: ["First paragraph.", "Second paragraph."],
    kind: "markdown",
  });
  expect(storedTextParses() - before).toBe(0);
});

// S18: useDrawnStoredText with a valid tree returns ready without starting an engine load or parsing.
test("S18: useDrawnStoredText returns a valid tree immediately without loading the engine or parsing", () => {
  const before = storedTextParses();
  const cold = spyOn(markdownEngine, "loadedEngine").mockReturnValue(undefined);
  const warm = spyOn(markdownEngine, "warmMarkdownRenderer").mockResolvedValue(undefined);
  const tree = validTree("Already parsed.");
  const hook = renderHook(() => useDrawnStoredText("Already **parsed**.", tree, "row-text"));
  try {
    expect(hook.result.current).toEqual({ status: "ready", tree });
    expect(hook.result.current.status === "ready" ? hook.result.current.tree : undefined).toBe(
      tree
    );
    expect(warm).not.toHaveBeenCalled();
    expect(storedTextParses() - before).toBe(0);
  } finally {
    hook.unmount();
    cold.mockRestore();
    warm.mockRestore();
  }
});

// S19: useDrawnStoredText with "" and no tree returns EMPTY_READING without loading the engine or parsing.
test("S19: useDrawnStoredText returns EMPTY_READING for empty text without loading the engine or parsing", () => {
  const before = storedTextParses();
  const cold = spyOn(markdownEngine, "loadedEngine").mockReturnValue(undefined);
  const warm = spyOn(markdownEngine, "warmMarkdownRenderer").mockResolvedValue(undefined);
  const hook = renderHook(() => useDrawnStoredText("", undefined, "row-text"));
  try {
    expect(hook.result.current).toEqual({ status: "ready", tree: EMPTY_READING });
    expect(warm).not.toHaveBeenCalled();
    expect(storedTextParses() - before).toBe(0);
  } finally {
    hook.unmount();
    cold.mockRestore();
    warm.mockRestore();
  }
});

// S20: useDrawnStoredText loads the engine when cold, parses with softBreaks, keeps rich nodes, and counts by surface.
test("S20: useDrawnStoredText waits for the engine load and parses rich markup under each soft-break mode", async () => {
  await warmMarkdownRenderer();
  const realEngine = loadedEngine();
  if (realEngine === undefined) throw new Error("the Markdown engine did not load");

  const richMarkdown = [
    "### Heading three",
    "",
    "Line one\nLine two",
    "",
    "![shot](https://example.com/shot.png)",
    "",
    "```ts",
    "const x = 1;",
    "```",
    "",
    ":::requirement{#r1}",
    "Keep the invariant.",
    ":::",
  ].join("\n");

  const before = surfaceSnapshot();
  const load = Promise.withResolvers<void>();
  const cold = spyOn(markdownEngine, "loadedEngine").mockReturnValue(undefined);
  const warm = spyOn(markdownEngine, "warmMarkdownRenderer").mockReturnValue(load.promise);

  const rowHook = renderHook(() =>
    useDrawnStoredText(richMarkdown, undefined, "row-text", "space")
  );
  const lineHook = renderHook(() =>
    useDrawnStoredText("First line\nSecond line", undefined, "node-line", "line")
  );
  try {
    expect(rowHook.result.current).toEqual({ status: "loading" });
    expect(lineHook.result.current).toEqual({ status: "loading" });
    expect(warm).toHaveBeenCalled();

    cold.mockRestore();
    await act(async () => {
      load.resolve();
      await load.promise;
    });

    expect(rowHook.result.current.status).toBe("ready");
    if (rowHook.result.current.status === "ready") {
      const json = JSON.stringify(rowHook.result.current.tree);
      expect(json).toContain('"level":3');
      expect(json).toContain("https://example.com/shot.png");
      expect(json).toContain('"language":"ts"');
      expect(json).toContain('"requirement"');
    }

    expect(lineHook.result.current.status).toBe("ready");
    if (lineHook.result.current.status === "ready") {
      const lineTree = lineHook.result.current.tree;
      const spaceDoc = realEngine.parse("First line\nSecond line", "space")?.toJSON();
      expect(lineTree).not.toEqual(spaceDoc);
      expect(JSON.stringify(lineTree)).toContain("hardbreak");
    }

    expect(surfaceDeltas(before)).toEqual({
      "change-marks": 0,
      "decision-change": 0,
      "issue-contents": 0,
      "node-line": 1,
      "row-text": 1,
      "spec-decided-by": 0,
      "target-name": 0,
    });

    // Re-rendering with unchanged inputs does not re-parse.
    rowHook.rerender();
    lineHook.rerender();
    expect(surfaceDeltas(before)).toEqual({
      "change-marks": 0,
      "decision-change": 0,
      "issue-contents": 0,
      "node-line": 1,
      "row-text": 1,
      "spec-decided-by": 0,
      "target-name": 0,
    });
  } finally {
    rowHook.unmount();
    lineHook.unmount();
    cold.mockRestore();
    warm.mockRestore();
  }
});

// S22: useMarkdownHeadline with empty, omitted, valid tree (+ undefined/markdown), and non-empty markdown.
test("S22: useMarkdownHeadline short-circuits empty and omitted text, draws valid trees without parsing, and parses markdown only when needed", async () => {
  await warmMarkdownRenderer();
  const engine = loadedEngine();
  if (engine === undefined) throw new Error("the Markdown engine did not load");

  const drawSpy = spyOn(markdownEngine, "drawWithEngine");
  const renderSpy = spyOn(markdownEngine, "renderWithEngine");
  const parseSpy = spyOn(engine, "parse");
  const tree = validTree("Tree headline words.");

  try {
    // 1. Empty string with no tree -> EMPTY_HEADLINE, 0 engine loads/draws/parses.
    const emptyHook = renderHook(() => useMarkdownHeadline(undefined, 80, ""));
    try {
      expect(emptyHook.result.current).toEqual({
        addresses: [],
        cut: false,
        named: [],
        questions: false,
        text: "",
      });
      expect(drawSpy).not.toHaveBeenCalled();
      expect(renderSpy).not.toHaveBeenCalled();
      expect(parseSpy).not.toHaveBeenCalled();
    } finally {
      emptyHook.unmount();
    }

    // 2. Omitted markdown with no tree -> undefined, 0 engine loads/draws/parses.
    const omittedHook = renderHook(() => useMarkdownHeadline(undefined, 80, undefined));
    try {
      expect(omittedHook.result.current).toBeUndefined();
      expect(drawSpy).not.toHaveBeenCalled();
      expect(renderSpy).not.toHaveBeenCalled();
      expect(parseSpy).not.toHaveBeenCalled();
    } finally {
      omittedHook.unmount();
    }

    // 3. Valid tree with undefined markdown -> drawWithEngine, 0 parses.
    const treeOnlyHook = renderHook(() => useMarkdownHeadline(tree, 80, undefined));
    try {
      await waitFor(() => expect(treeOnlyHook.result.current?.text).toBe("Tree headline words."));
      expect(drawSpy).toHaveBeenCalledTimes(1);
      expect(renderSpy).not.toHaveBeenCalled();
      expect(parseSpy).not.toHaveBeenCalled();
    } finally {
      treeOnlyHook.unmount();
    }

    // 4. Valid tree with markdown -> drawWithEngine, 0 parses.
    const treeWithMdHook = renderHook(() => useMarkdownHeadline(tree, 80, "Ignored **markdown**."));
    try {
      await waitFor(() => expect(treeWithMdHook.result.current?.text).toBe("Tree headline words."));
      expect(drawSpy).toHaveBeenCalledTimes(2);
      expect(renderSpy).not.toHaveBeenCalled();
      expect(parseSpy).not.toHaveBeenCalled();
    } finally {
      treeWithMdHook.unmount();
    }

    // 5. Non-empty markdown with no tree -> renderWithEngine parses it.
    const mdOnlyHook = renderHook(() => useMarkdownHeadline(undefined, 80, "Parsed **headline**."));
    try {
      await waitFor(() => expect(mdOnlyHook.result.current?.text).toBe("Parsed headline."));
      expect(renderSpy).toHaveBeenCalledTimes(1);
      expect(parseSpy).toHaveBeenCalledTimes(1);
    } finally {
      mdOnlyHook.unmount();
    }
  } finally {
    drawSpy.mockRestore();
    renderSpy.mockRestore();
    parseSpy.mockRestore();
  }
});

// S23: worker parse pending -> source changes to "" -> cleared at once, isPending false, late reply ignored.
test("S23: switching a pending worker-parsed body to empty clears immediately and ignores the late worker reply", async () => {
  await warmMarkdownRenderer();
  const worker = installFakeParseWorker();
  const longText = `Long **pending** body. ${"word ".repeat(Math.ceil(markdownWorkerThreshold / 5) + 20)}`;
  expect(longText.length).toBeGreaterThan(markdownWorkerThreshold);

  const view = render(withQueries(createElement(MarkdownBody, { markdown: longText })));
  try {
    await worker.waitForRequests(1);
    const bodyEl = view.container.querySelector(".dispatch-markdown");
    expect(bodyEl?.hasAttribute("data-markdown-pending")).toBe(true);
    expect(bodyEl?.textContent).toContain("Long **pending** body.");

    const renderSpy = spyOn(markdownEngine, "renderWithEngine");
    try {
      view.rerender(withQueries(createElement(MarkdownBody, { markdown: "" })));
      expect(bodyEl?.textContent).toBe("");
      expect(bodyEl?.hasAttribute("data-markdown-pending")).toBe(false);
      expect(renderSpy).not.toHaveBeenCalled();
    } finally {
      renderSpy.mockRestore();
    }

    // Release the stale worker reply for the earlier long text; the empty paint must hold.
    await act(async () => {
      await worker.answer(0);
    });
    expect(bodyEl?.textContent).toBe("");
    expect(bodyEl?.hasAttribute("data-markdown-pending")).toBe(false);
  } finally {
    view.unmount();
  }
});

// R1 cold row: short-circuits empty stored text without starting either loader, then non-empty starts load.
test("R1: empty stored text starts neither the Markdown engine nor the stored-text reader, and non-empty starts the load", async () => {
  forgetStoredTextReader();
  const cold = spyOn(markdownEngine, "loadedEngine").mockReturnValue(undefined);
  const drawSpy = spyOn(markdownEngine, "drawWithEngine");
  const renderSpy = spyOn(markdownEngine, "renderWithEngine");
  const warmSpy = spyOn(markdownEngine, "warmMarkdownRenderer");
  const status = renderHook(() => useStoredTextReader());

  try {
    expect(status.result.current).toBe("idle");

    const headlineHook = renderHook(() => useMarkdownHeadline(undefined, 80, ""));
    const bodyView = render(withQueries(createElement(MarkdownBody, { markdown: "" })));
    try {
      expect(headlineHook.result.current?.text).toBe("");
      expect(bodyView.container.textContent).toBe("");
      expect(status.result.current).toBe("idle");
      expect(drawSpy).not.toHaveBeenCalled();
      expect(renderSpy).not.toHaveBeenCalled();
      expect(warmSpy).not.toHaveBeenCalled();
    } finally {
      headlineHook.unmount();
      bodyView.unmount();
    }

    // Now non-empty stored text with no tree starts the engine load (for renderer) and reader load (for words).
    const nonEmptyHeadline = renderHook(() =>
      useMarkdownHeadline(undefined, 80, "Now **non-empty**.")
    );
    try {
      expect(renderSpy).toHaveBeenCalledTimes(1);
    } finally {
      nonEmptyHeadline.unmount();
    }

    expect(storedTextReading("Now **non-empty**.", undefined, "issue-contents")).toBeUndefined();
    await waitFor(() => expect(status.result.current).toBe("ready"));
  } finally {
    status.unmount();
    cold.mockRestore();
    drawSpy.mockRestore();
    renderSpy.mockRestore();
    warmSpy.mockRestore();
  }
});
