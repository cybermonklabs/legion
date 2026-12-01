import { afterEach, beforeEach, expect, jest, spyOn, test } from "bun:test";
import { act } from "@testing-library/react";

import type { DisplayTree } from "../../api/types";
import * as markdownEngine from "../refs/markdown-engine";
import { KEY, node } from "./decisions-filter/decisions-fixtures";
import { ENGINE_WAIT_MS } from "./IssueTree";
import type { TreeNode } from "./issue-tree";
import { framesByHand } from "./outline-fixtures";
import { requestMarkdownEngine } from "./page-engine-load";
import { drawOutline, idsOf, layoutByHand, outlineRows, tasksByHand } from "./slices-fixtures";

/**
 * The outline's wait on the Markdown engine's load the page started is bounded: where that load
 * has neither answered nor failed `ENGINE_WAIT_MS` after the reads that place the rows have
 * answered, it is treated as failed (`drawWithoutTheEngine`), and the rows are drawn then, each in
 * its literal text, as where the load failed; their words land once the engine does. A hung
 * download leaves the reader readable rows, not none.
 *
 * This file never loads the engine, so the rows find it unloaded, and the load the page started
 * hangs: `warmMarkdownRenderer`, which the page and the outline read the load by, answers a
 * promise that never settles, and `loadedEngine` no engine. The clock is a fake one, which only
 * the case moves (`docs/testing.md`), and happy-dom lays nothing out, so the page is laid out by
 * hand and its slices and frames are held by hand.
 */

let restores: (() => void)[] = [];
beforeEach(() => {
  restores = [layoutByHand({ band: true }).restore, tasksByHand().restore, framesByHand().restore];
});
afterEach(() => {
  for (const restore of restores.reverse()) restore();
});

/** What comment `id` says, in Markdown: its id in bold. */
function commentText(id: string): string {
  return `The comment **${id}**.`;
}

/** Ten comments, `c00` to `c09`, each with a reading of its words as the server sends one: a row
 *  draws a text with a reading through the renderer, which draws it in its literal text where it
 *  draws without the engine. */
function issueOf(): TreeNode {
  return node({
    children: idsOf(10).map((id) =>
      node({
        id,
        text: commentText(id),
        tree: {
          content: [{ content: [{ text: commentText(id), type: "text" }], type: "paragraph" }],
          type: "doc",
        } as unknown as DisplayTree,
        type: "comment",
      })
    ),
    id: KEY,
    type: "issue",
  });
}

/** The words each row drawn in `container` draws, by its node id. */
function wordsIn(container: HTMLElement): Record<string, string> {
  return Object.fromEntries(
    [...container.querySelectorAll<HTMLElement>('[role="tree"] [data-node-row]')].map((row) => [
      row.dataset.nodeId ?? "",
      row.querySelector("[data-node-words]")?.textContent ?? "",
    ])
  );
}

// The load the page started hangs. Once the reads that place the rows have answered, the outline
// draws no row for `ENGINE_WAIT_MS` less a millisecond; at the bound it draws them, each row's
// words its literal text, asterisks and all, in the commit that draws it. The control waits on the
// load without a bound: no row is drawn at the bound, and the case fails.
test("where the Markdown engine's load the page started hangs, the outline draws its rows a second after its reads answered, each in its literal text", () => {
  const hung = new Promise<void>(() => {});
  const loaded = spyOn(markdownEngine, "loadedEngine").mockReturnValue(undefined);
  const warm = spyOn(markdownEngine, "warmMarkdownRenderer").mockReturnValue(hung);
  restores.push(() => {
    loaded.mockRestore();
    warm.mockRestore();
  });
  jest.useFakeTimers();
  requestMarkdownEngine(true);
  const outline = drawOutline({ placesSettled: false, root: issueOf() });
  const { container } = outline.view;
  try {
    act(() => outline.redraw({ placesSettled: true }));
    act(() => {
      jest.advanceTimersByTime(ENGINE_WAIT_MS - 1);
    });
    expect(
      outlineRows(container),
      "the outline drew rows before the bound, with the engine's load still out"
    ).toEqual([]);

    act(() => {
      jest.advanceTimersByTime(1);
    });
    const drawn = outlineRows(container);
    // The first screen of rows; the rest are drawn in slices after it (`drawn-in-slices.ts`).
    expect(drawn, "the outline drew no row at the bound").toContain("c00");
    expect(wordsIn(container), "a row drew its words other than as their literal text").toEqual(
      Object.fromEntries(drawn.map((id) => [id, commentText(id)]))
    );
  } finally {
    outline.view.unmount();
  }
});
