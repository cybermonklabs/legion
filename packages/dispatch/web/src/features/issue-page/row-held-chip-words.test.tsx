import { beforeAll, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";
import { type ReactNode, useMemo, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { displayTree } from "../../__tests__/display-trees";
import type { DisplayTree } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import {
  PublishedReferenceNames,
  type PublishedReferences,
  ReferenceNamesProvider,
  usePublishReferenceNames,
} from "../refs/reference-names";
import { HeldChipLinesProvider } from "./held-chip-lines";
import type { TreeNode } from "./issue-tree";
import { RowText } from "./RowText";

// R3 of the load-time part: the page moves nothing it has drawn. A comment's list item that cites
// a statement of the spec by its address draws that statement as a chip in place, named by the
// line the names store projects for it once the page's batched names read answers
// (`KnownReferences.lines`). Drawn by the address its author wrote until then, the chip took the
// statement's words as that read answered, about 1.9 s into a load at 390 px, and the words after
// it in its line moved to the next one: Row 2 of `e2e/issue-page-load.e2e.ts` read a layout shift
// of 0.022 on every load whose last row stands under such a comment, the list item's
// "for where it stands." 25 px down. The tree holds the statement's own words
// (`held-chip-lines.tsx`), so the chip is drawn from its first drawing in the words the read
// names it by, and the read's answer writes nothing over them.

/** The statement the comment cites, by the address its author wrote. */
const STATEMENT = "dispatch://CORE-1/spec#b-r1";

/** The statement's words, longer than a chip draws, so the chip cuts them. */
const STATEMENT_WORDS =
  "The reply line draws a child's status, what blocks it and who holds it, on one line.";

/** The comment's words: a list item that cites the statement, then words after the chip. */
const COMMENT = `- See ${STATEMENT} for where it stands.`;

beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** The reading of `markdown` the server would send (`displayTree`). */
function readingOf(markdown: string): DisplayTree {
  const tree = displayTree(markdown);
  if (tree === undefined) throw new Error(`the engine read no tree of "${markdown}"`);
  return tree;
}

/** A node of the tree, with nothing on it the case does not name. */
function node(partial: Partial<TreeNode> & Pick<TreeNode, "id" | "type">): TreeNode {
  return {
    alsoUnder: [],
    children: [],
    chips: [],
    facts: [],
    gaps: [],
    held: 0,
    question: false,
    replaced: false,
    text: partial.id,
    transcluded: false,
    waiting: false,
    ...partial,
  };
}

/** The issue's tree as its owner holds it: the issue, and under it the statement, with the
 *  server's reading of its words. */
function treeWithStatement(): TreeNode {
  return node({
    children: [
      node({
        id: "spec#b-r1",
        reference: STATEMENT,
        text: STATEMENT_WORDS,
        tree: readingOf(STATEMENT_WORDS),
        type: "requirement",
      }),
    ],
    id: "CORE-1",
    type: "issue",
  });
}

/** What the page publishes of its names read: the statement asked for, and named by the reading
 *  of `words` once the read has answered. */
function namesRead(answered: boolean, words: string): PublishedReferences {
  return {
    ambiguous: new Set(),
    asked: new Set([STATEMENT]),
    deleted: new Map(),
    edited: new Set(),
    gone: new Set(),
    readings: answered ? new Map([[STATEMENT, { tree: readingOf(words) }]]) : new Map(),
    unnamed: new Set(),
  };
}

/** Publishes what the page's names read holds to the names store and hands it to what it draws,
 *  as the page does with its one batched read (`useIssueTree.ts`, `IssueTree.tsx`): asked for and
 *  not answered as it mounts, and answered with the reading of `words` once `answer` is called.
 *  Only what reads the names is drawn again then, as on the page. */
function Named({
  answer,
  children,
  words,
}: {
  readonly answer: { current: () => void };
  readonly children: ReactNode;
  readonly words: string;
}): ReactNode {
  const [answered, setAnswered] = useState(false);
  answer.current = () => setAnswered(true);
  const published = useMemo(() => namesRead(answered, words), [answered, words]);
  usePublishReferenceNames(published);
  return <PublishedReferenceNames published={published}>{children}</PublishedReferenceNames>;
}

/** The comment's words twice under one names store, whose read answers with the reading of
 *  `words`: as the page's rows draw them, under the tree's owner, which holds the line of each
 *  block the tree holds (`held`), and as words drawn where no owner holds any (`plain`), which
 *  read the statement's name from the store alone. `answer` answers the read. */
function drawComment(words: string, answer: { current: () => void }) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const tree = readingOf(COMMENT);
  const view = render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <ReferenceNamesProvider>
          <Named answer={answer} words={words}>
            <div data-case="held">
              <HeldChipLinesProvider namesFailed={false} root={treeWithStatement()}>
                <RowText markdown={COMMENT} tree={tree} />
              </HeldChipLinesProvider>
            </div>
            <div data-case="plain">
              <RowText markdown={COMMENT} tree={tree} />
            </div>
          </Named>
        </ReferenceNamesProvider>
      </MemoryRouter>
    </QueryClientProvider>
  );
  const chipIn = (at: "held" | "plain") =>
    view.container.querySelector(`[data-case="${at}"] a[data-row-reference="${STATEMENT}"]`);
  return { chipIn, view };
}

test("a statement a row's words cite is drawn from the first drawing in the words the names read names it by, and its answer writes nothing over them", async () => {
  const answer = { current: () => {} };
  const { chipIn, view } = drawComment(STATEMENT_WORDS, answer);
  try {
    // The first drawing, with the names read asked for and not answered: its commit's layout
    // effects have painted the words and linked them.
    const first = chipIn("held");
    expect(first, "the row drew no chip in place for the statement").not.toBeNull();
    const firstWords = first?.textContent;
    // Every write into the chip from here on: its words written again, or its nodes replaced.
    const writes: string[] = [];
    const watch = new MutationObserver((records) => {
      for (const record of records) writes.push(record.type);
    });
    if (first !== null) {
      watch.observe(first, { characterData: true, childList: true, subtree: true });
    }
    act(() => answer.current());
    // The words the names read names the statement by: where no owner holds its line, the chip
    // takes them once the store has projected the read's answer.
    await waitFor(() => expect(chipIn("plain")?.textContent).not.toBe(STATEMENT));
    const named = chipIn("plain")?.textContent;
    for (const record of watch.takeRecords()) writes.push(record.type);
    watch.disconnect();
    expect(
      firstWords,
      "the chip's first drawing was not in the words the names read names the statement by"
    ).toBe(named);
    expect(chipIn("held"), "the names read's answer drew the chip anew").toBe(first);
    expect(writes, "the names read's answer wrote the chip's words again").toEqual([]);
    expect(chipIn("held")?.textContent).toBe(named);
  } finally {
    view.unmount();
  }
});

// The architect's condition on the fix: the names read stays the authority. Where its answer
// names the statement by other words than the tree read held - the statement written again
// between the two reads - the chip ends in the read's words, as the base draws it, and the final
// drawing is the base's (`c-same-page`).
test("where the names read names a statement by other words than the tree holds, the chip ends in the read's words", async () => {
  const answer = { current: () => {} };
  const { chipIn, view } = drawComment(
    "The reply line names a child's state alone, and nothing of what blocks it.",
    answer
  );
  try {
    expect(chipIn("held"), "the row drew no chip in place for the statement").not.toBeNull();
    act(() => answer.current());
    // The read's words, as a row with no owner above it draws them once the store has projected
    // the read's answer.
    await waitFor(() => expect(chipIn("plain")?.textContent).not.toBe(STATEMENT));
    const named = chipIn("plain")?.textContent ?? "";
    expect(named, "the read's words are the tree's").not.toContain("draws a child's status");
    await waitFor(() =>
      expect(chipIn("held")?.textContent, "the chip does not end in the read's words").toBe(named)
    );
  } finally {
    view.unmount();
  }
});
