import "../refs/standards-mode-fixture";
import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import type { CommentThreadPage } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { cleanup, type RenderResult, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { anchoredComment } from "../../__tests__/comment-fixture";
import { displayTree } from "../../__tests__/display-trees";
import {
  READING_MATH_TEXT,
  READING_MATH_TEXT_TREE,
  READING_MATH_TREE,
  type ReadingMathTree,
} from "../../__tests__/reading-math";
import { answerIssueComments } from "../../__tests__/send-answers";
import { api } from "../../api/client";
import type { ArtifactText, CommentWithTrees } from "../../api/types";
import { decision, KEY, type MadeDecision } from "../decision-card/decision-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { NOTHING_PUBLISHED } from "../refs/reference-names";
import { rowActionSelector } from "./DecisionActions";
import { DecisionsFilterBody } from "./decisions-filter/DecisionsFilterBody";
import {
  ask,
  closing,
  decisionNode,
  decisionsRead,
  issueDetails,
  issueTree,
  READER,
  READER_ACTOR,
  SPEC_DOCUMENT,
  shaped,
  specRef,
  statement,
} from "./decisions-filter/decisions-fixtures";
import type { DecisionsAsk } from "./decisions-filter/decisions-parts";
import { artifactsBySlug } from "./issue-artifacts";
import type { TreeNode } from "./issue-tree";
import { NoTooltips } from "./NoTooltips";
import { CONTROL_LABELS, EMPTY_STATE_LINES } from "./page-words";
import { presetView } from "./presets";
import { AppProviders } from "./slots/stage-fixtures";
import commentsInBody from "./threads/fixtures/comments-in.json";
import { answerThreads, drawThreads, stubWindow, threadsAt } from "./threads/threads-view-fixture";
import { NO_FAILED_READS } from "./tree-read-state";

/**
 * The parts of the reading list's `node-row-words` that the walk does not reach, each holding the
 * shared math record: the body of a Change a person sent on a decision and the note of a declined
 * ask, both under their entry in the Decisions view, and an entry of a thread record opened from
 * its row. Each draws its text through the outline's renderer (`RowText`), from the reading
 * Dispatch sent of it: a Dispatch that creates math stores each formula as a math node, which the
 * page draws as a formula, and an ordinary Dispatch stores the same text as text, which the page
 * draws as the characters it is.
 */

// Each part draws through the lazily loaded Markdown engine, and the rows run in random order.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** Every API stub a row installed, put back once its page is gone. */
const restores: { mockRestore(): void }[] = [];

afterEach(() => {
  cleanup();
  for (const stub of restores.splice(0)) stub.mockRestore();
});

/** What each block of the record is: a paragraph, a display formula or a code block. */
const BLOCK_KINDS: Readonly<Record<string, string>> = {
  code_block: "code",
  math_block: "formula",
  paragraph: "paragraph",
};

/** The words of a stored node, a formula's by its source. */
function storedWords(node: ReadingMathTree["content"][number]["content"][number]): string {
  return node.text ?? (node.content ?? []).map(storedWords).join("");
}

/** The words of a drawn node, a drawn formula's by the source it was drawn from. */
function drawnWords(node: Node): string {
  if (!(node instanceof Element)) return node.textContent ?? "";
  if (node.hasAttribute("data-math")) {
    return node.querySelector("[data-math-source]")?.textContent ?? "";
  }
  return [...node.childNodes].map(drawnWords).join("");
}

/** What a part shows of a text: each block, in order, by its kind and its words, and each formula
 *  it draws, by its form, the source it is drawn from and whether its drawing ended ready. */
interface ShownText {
  readonly blocks: readonly { readonly kind: string | undefined; readonly words: string }[];
  readonly formulas: readonly {
    readonly form: string | undefined;
    readonly source: string | null | undefined;
    readonly state: string | undefined;
  }[];
}

/** What the drawn text `text` shows. */
function drawnText(text: Element): ShownText {
  const blocks = [...text.querySelectorAll("p, pre, [data-math='block']")].filter(
    (block) => block.parentElement?.closest("p, pre, [data-math='block']") === null
  );
  return {
    blocks: blocks.map((block) => ({
      kind: block.matches("[data-math]")
        ? "formula"
        : block.tagName === "PRE"
          ? "code"
          : "paragraph",
      words: drawnWords(block),
    })),
    formulas: [...text.querySelectorAll<HTMLElement>("[data-math]")].map((shell) => ({
      form: shell.dataset.math,
      source: shell.querySelector("[data-math-source]")?.textContent,
      state: shell.dataset.mathState,
    })),
  };
}

/** What a part that draws the record `tree` holds shows once every formula in it has drawn: each
 *  of its blocks, and each of its math nodes, ready. */
function storedText(tree: ReadingMathTree): ShownText {
  return {
    blocks: tree.content.map((block) => ({
      kind: BLOCK_KINDS[block.type],
      words: block.content.map(storedWords).join(""),
    })),
    formulas: tree.content.flatMap((block) =>
      block.type === "math_block"
        ? [{ form: "block", source: block.content.map(storedWords).join(""), state: "ready" }]
        : block.content.flatMap((run) =>
            run.type === "math_inline"
              ? [{ form: "inline", source: storedWords(run), state: "ready" }]
              : []
          )
    ),
  };
}

/** Expects the text `text` finds to draw the record `tree` holds whole: every block, every
 *  formula the tree holds drawn ready from its source, and no other formula. */
async function expectDrawnAsStored(
  text: () => Element | null | undefined,
  tree: ReadingMathTree
): Promise<void> {
  const stored = storedText(tree);
  await waitFor(() => {
    const drawn = text();
    if (drawn == null) throw new Error("the part draws no text");
    expect(drawnText(drawn)).toEqual(stored);
  });
  expect(text()?.querySelector("[data-math-error]")).toBeNull();
}

/** The Decisions view's body, as the view's slot draws it, over an issue whose tree holds
 *  `children`, with the decisions read of `made` and the asks read `asks` answered and no comment
 *  yet. No text of the issue names a reference, so the page publishes no name. */
function drawDecisions({
  asks = [],
  children,
  made = [],
}: {
  asks?: DecisionsAsk[];
  children: TreeNode[];
  made?: MadeDecision[];
}): RenderResult {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["decisions", KEY], decisionsRead(made));
  client.setQueryData(["asks", KEY], asks);
  client.setQueryData(["comments", KEY], []);
  client.setQueryData(["artifact", SPEC_DOCUMENT.id, "blocks"], []);
  const issue = issueDetails();
  const root = issueTree(children);
  return render(
    <MemoryRouter>
      <AppProviders client={client}>
        <NoTooltips>
          <DecisionsFilterBody
            artifacts={artifactsBySlug(issue)}
            emptyLine={EMPTY_STATE_LINES.decisions}
            holdsEscape={false}
            isClosed={false}
            issue={issue}
            namesLine={NO_FAILED_READS}
            published={NOTHING_PUBLISHED}
            reader={READER}
            root={root}
            view={presetView(root, "decisions", "", new Set()).root}
          />
        </NoTooltips>
      </AppProviders>
    </MemoryRouter>
  );
}

/** The decision a Change is sent on: an agent's, on the review list, since it shaped a
 *  statement of the issue. */
const CHANGED = decision("first", { links: [shaped(specRef("s1"))] });
const CHANGED_NODE = decisionNode("first");

/**
 * Sends the record as a Change of `CHANGED` through its row's own form: Change, the record
 * pasted in the box, Send change. Dispatch answers the comment with `tree`, its reading of the
 * body sent, and the comments read then holds it. Expects the box to have held the record's
 * characters and the send to have carried them; answers the text the row draws under the
 * decision once the comment is read.
 */
async function sendTheRecordAsAChange(tree: ReadingMathTree): Promise<() => Element | null> {
  let stored: CommentWithTrees | undefined;
  const create = answerIssueComments().mockImplementation(async (_key, input) => {
    stored = {
      ...anchoredComment(input.anchor?.quote ?? ""),
      anchor: {
        artifact_id: input.anchor?.artifact ?? "",
        block_id: null,
        mark_id: "mark-first",
        orphaned: false,
        quote: input.anchor?.quote ?? "",
        version: 1,
      },
      author: READER_ACTOR,
      body: input.body ?? "",
      body_tree: tree,
      created_at: "2026-11-16T09:00:00Z",
      id: "change-first",
      issue_key: KEY,
    };
    return stored;
  });
  restores.push(
    spyOn(api, "listComments").mockImplementation(
      async () => (stored === undefined ? [] : [stored]) as never
    )
  );
  // The send reads the spec's text to say which place of its quote is the decision's own.
  const spec = [`# Spec of ${KEY}`, "## Decisions", CHANGED.text.trimEnd()].join("\n\n");
  restores.push(
    spyOn(api, "getArtifactText").mockImplementation(
      async (): Promise<ArtifactText> => ({
        markdown: spec,
        markdown_tree: displayTree(spec),
        token: "token",
        unsettled: false,
        version: 1,
      })
    )
  );
  const user = userEvent.setup();
  const view = drawDecisions({ children: [statement("s1"), CHANGED_NODE], made: [CHANGED] });
  const row = () =>
    view.container.querySelector<HTMLElement>(`[data-node-row][data-node-id="${CHANGED_NODE.id}"]`);
  const change = row()?.querySelector<HTMLElement>(rowActionSelector("change"));
  if (change == null) throw new Error("the review row draws no Change");
  await user.click(change);
  const box = within(view.container).getByLabelText(CONTROL_LABELS.your_change);
  await user.click(box);
  await user.paste(READING_MATH_TEXT);
  expect(box).toHaveValue(READING_MATH_TEXT);
  await user.click(
    within(view.container).getByRole("button", { name: CONTROL_LABELS.send_change })
  );
  await waitFor(() => expect(stored).toBeDefined());
  expect(create.mock.calls.map(([, input]) => input.body)).toEqual([READING_MATH_TEXT]);
  return () => row()?.querySelector("[data-change-words] .dispatch-markdown") ?? null;
}

test("node-row-words: a Change sent with the record keeps its characters in the box and draws each stored formula ready under its decision", async () => {
  const changeWords = await sendTheRecordAsAChange(READING_MATH_TREE);
  await expectDrawnAsStored(changeWords, READING_MATH_TREE);
});

test("node-row-words: a Change sent with the record over an ordinary tree draws its characters under its decision, no formula drawn", async () => {
  const changeWords = await sendTheRecordAsAChange(READING_MATH_TEXT_TREE);
  await expectDrawnAsStored(changeWords, READING_MATH_TEXT_TREE);
});

/** The Decisions view over an ask the reader declined with the record as their note, which the
 *  asks read answers with `tree`, Dispatch's reading of it; answers the note the ask's row draws. */
function drawTheRecordAsADeclineNote(tree: ReadingMathTree): () => Element | null {
  const view = drawDecisions({
    asks: [
      closing("a-declined", {
        at: "2026-11-13T09:00:00Z",
        kind: "declined",
        reason: READING_MATH_TEXT,
        reason_tree: tree,
      }),
    ],
    children: [ask("a-declined", { state: "declined" })],
  });
  return () =>
    view.container.querySelector(
      '[data-node-row][data-node-id="a-declined"] [data-declined-note] .dispatch-markdown'
    );
}

test("node-row-words: a declined ask's note draws each stored formula ready, and no other", async () => {
  await expectDrawnAsStored(drawTheRecordAsADeclineNote(READING_MATH_TREE), READING_MATH_TREE);
});

test("node-row-words: a declined ask's note over an ordinary tree draws its dollars and fence as characters", async () => {
  await expectDrawnAsStored(
    drawTheRecordAsADeclineNote(READING_MATH_TEXT_TREE),
    READING_MATH_TEXT_TREE
  );
});

/**
 * Opens a thread of Threads from its row, as a reader does: the issue's comment pages hold one
 * thread, whose root holds the record, which the comments read answers with `tree`, Dispatch's
 * reading of it. Expects the opened record's root entry to draw the record as `tree` holds it.
 */
async function expectOpenedEntryDrawn(tree: ReadingMathTree): Promise<void> {
  const [captured] = (commentsInBody as unknown as CommentThreadPage).threads ?? [];
  if (captured === undefined) throw new Error("The captured page holds no comment thread.");
  const root = captured.comment.id;
  const thread = {
    ...captured,
    comment: { ...captured.comment, body: READING_MATH_TEXT, body_tree: tree },
  };
  const viewport = stubWindow(1440);
  answerThreads({ comments: () => ({ ...commentsInBody, threads: [thread] }) });
  const drawn = drawThreads(threadsAt());
  try {
    const user = userEvent.setup();
    const row = await waitFor(() => {
      const found = document.querySelector<HTMLElement>(`[data-thread-row="${root}"]`);
      if (found === null) throw new Error("Threads draws no row of the record's thread.");
      return found;
    });
    await user.click(within(row).getByRole("link"));
    await waitFor(() =>
      expect(document.querySelector("[data-thread-record]")).toHaveAttribute(
        "data-thread-record",
        root
      )
    );
    await expectDrawnAsStored(
      () => document.querySelector(`[data-thread-entry="${root}"] .dispatch-markdown`),
      tree
    );
  } finally {
    drawn.done();
    viewport.restore();
  }
}

test("node-row-words: an opened record's entry draws each stored formula ready, and no other", async () => {
  await expectOpenedEntryDrawn(READING_MATH_TREE);
});

test("node-row-words: an opened record's entry over an ordinary tree draws its dollars and fence as characters", async () => {
  await expectOpenedEntryDrawn(READING_MATH_TEXT_TREE);
});
