import { afterEach, expect, spyOn, test } from "bun:test";
import { cleanup, renderHook, waitFor } from "@testing-library/react";

import type { DisplayTree } from "../../api/types";
import * as markdownEngine from "./markdown-engine";
import { loadedEngine, warmMarkdownRenderer } from "./markdown-engine";
import { useMarkdownHeadline } from "./markdown-headline";
import { WHOLE_TEXT } from "./task-comments";

function validTree(words: string): DisplayTree {
  return {
    content: [{ content: [{ text: words, type: "text" }], type: "paragraph" }],
    type: "doc",
  };
}

afterEach(() => {
  cleanup();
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
    const emptyHook = renderHook(() => useMarkdownHeadline(undefined, 80, WHOLE_TEXT, ""));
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
    const omittedHook = renderHook(() => useMarkdownHeadline(undefined, 80, WHOLE_TEXT, undefined));
    try {
      expect(omittedHook.result.current).toBeUndefined();
      expect(drawSpy).not.toHaveBeenCalled();
      expect(renderSpy).not.toHaveBeenCalled();
      expect(parseSpy).not.toHaveBeenCalled();
    } finally {
      omittedHook.unmount();
    }

    // 3. Valid tree with undefined markdown -> drawWithEngine, 0 parses.
    const treeOnlyHook = renderHook(() => useMarkdownHeadline(tree, 80, WHOLE_TEXT, undefined));
    try {
      await waitFor(() => expect(treeOnlyHook.result.current?.text).toBe("Tree headline words."));
      expect(drawSpy).toHaveBeenCalledTimes(1);
      expect(renderSpy).not.toHaveBeenCalled();
      expect(parseSpy).not.toHaveBeenCalled();
    } finally {
      treeOnlyHook.unmount();
    }

    // 4. Valid tree with markdown -> drawWithEngine, 0 parses.
    const treeWithMdHook = renderHook(() =>
      useMarkdownHeadline(tree, 80, WHOLE_TEXT, "Ignored **markdown**.")
    );
    try {
      await waitFor(() => expect(treeWithMdHook.result.current?.text).toBe("Tree headline words."));
      expect(drawSpy).toHaveBeenCalledTimes(2);
      expect(renderSpy).not.toHaveBeenCalled();
      expect(parseSpy).not.toHaveBeenCalled();
    } finally {
      treeWithMdHook.unmount();
    }

    // 5. Non-empty markdown with no tree -> renderWithEngine parses it.
    const mdOnlyHook = renderHook(() =>
      useMarkdownHeadline(undefined, 80, WHOLE_TEXT, "Parsed **headline**.")
    );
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
