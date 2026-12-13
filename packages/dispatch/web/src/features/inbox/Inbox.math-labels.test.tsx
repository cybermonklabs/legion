import "../refs/standards-mode-fixture";
import { afterEach, beforeAll, expect, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { cleanup, waitFor } from "@testing-library/react";

import {
  READING_MATH_LINE,
  READING_MATH_LINE_TREE,
  READING_MATH_TEXT_TREE,
  type ReadingMathTree,
} from "../../__tests__/reading-math";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { replyRow } from "../threads/replies-fixture";
import { renderInbox, seedInbox } from "./dismiss-fixture";
import { widenToReadingPane } from "./inbox-page-fixture";

/**
 * The names a thread row's controls carry for it, its checkbox's and its Dismiss's, which hold
 * no markup and so take the plain-text projection of the thread's subject (`ThreadLine`), not
 * the Markdown line the row draws. A thread's subject is its root's first line as the server
 * cuts it (`replies.go`'s `firstLineIn`), so a row of the shared record holds the record's first
 * block: its prose and the inline formula.
 */

// The projection reads nothing until the lazy Markdown engine has loaded, and the rows run in
// random order.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

const restores: { mockRestore: () => void }[] = [];

afterEach(() => {
  cleanup();
  for (const mock of restores.splice(0)) mock.mockRestore();
});

/** The record's first line as an ordinary Dispatch stores it, where the formula is text. */
const ORDINARY_LINE_TREE: ReadingMathTree = {
  content: READING_MATH_TEXT_TREE.content.slice(0, 1),
  type: READING_MATH_TEXT_TREE.type,
};

/** The source of the one inline formula of `tree`. */
function inlineSourceOf(tree: ReadingMathTree): string {
  const sources = tree.content.flatMap((block) =>
    block.content.flatMap((run) =>
      run.type === "math_inline" ? [(run.content ?? []).map((part) => part.text).join("")] : []
    )
  );
  const [source] = sources;
  if (sources.length !== 1 || source === undefined) {
    throw new Error(`the line's tree holds the inline formulas ${JSON.stringify(sources)}`);
  }
  return source;
}

/** Expects the Inbox page's short row of a thread whose subject reads as `tree` to name the thread
 *  by `words` on its checkbox and on its Dismiss, after each control's own action words. */
async function expectRowNamedBy(tree: ReadingMathTree, words: string): Promise<void> {
  const restoreWidth = widenToReadingPane();
  try {
    const client = new QueryClient({
      defaultOptions: {
        mutations: { retry: false },
        queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
      },
    });
    const thread = replyRow("c1", { subject: READING_MATH_LINE, subject_tree: tree });
    renderInbox(seedInbox(client, [thread], [], restores));
    await waitFor(() => {
      const row = document.querySelector('[data-inbox-row="reply:c1"]');
      expect({
        check: row?.querySelector('input[type="checkbox"]')?.getAttribute("aria-label"),
        dismiss: row?.querySelector("[data-inbox-dismiss]")?.getAttribute("aria-label"),
      }).toEqual({ check: `Select ${words}`, dismiss: `Dismiss: ${words}` });
    });
  } finally {
    restoreWidth();
  }
}

// A stored formula is a node of the subject's tree, which this Dispatch reads and creates none of:
// the names read it as its source among the subject's words, the dollars that wrote it gone.
test("inbox-thread-title: a thread row's checkbox and Dismiss name it by the stored formula's source among the subject's words", async () => {
  const source = inlineSourceOf(READING_MATH_LINE_TREE);
  await expectRowNamedBy(READING_MATH_LINE_TREE, READING_MATH_LINE.replace(`$${source}$`, source));
});

// Over an ordinary Dispatch's tree the formula is text, so the names hold the subject's
// characters, its dollars included.
test("inbox-thread-title: a thread row's checkbox and Dismiss name it by an ordinary tree's characters, dollars kept", async () => {
  await expectRowNamedBy(ORDINARY_LINE_TREE, READING_MATH_LINE);
});
