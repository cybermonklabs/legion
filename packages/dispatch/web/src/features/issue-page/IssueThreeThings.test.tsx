import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useLayoutEffect, useMemo, useState } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { displayTree } from "../../__tests__/display-trees";
import { api } from "../../api/client";
import { artifactBlocksQuery, issueCoverageQuery, issueResultsQuery } from "../../api/queries";
import type {
  Artifact,
  ArtifactBlock,
  Decision,
  IssueDetails,
  ReferenceTarget,
} from "../../api/types";
import { pageStateText } from "../../theme/classes";
import { blockWords } from "../decision-card/block-words";
import { MarginProvider } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ReferenceNamesProvider } from "../refs/reference-names";
import { buildDispatchReference } from "../refs/routes";
import { KeymapProvider } from "../shell/KeymapProvider";
import { useKeymapScope } from "../shell/keymap";
import { decisionsRead } from "./decisions-filter/decisions-fixtures";
import { briefCounts, IssueThreeThings } from "./IssueThreeThings";
import { IssueTree } from "./IssueTree";
import { presetPath } from "./issue-address";
import { buildIssueTree, type TreeNode } from "./issue-tree";
import { type LineNames, useIssueNames } from "./one-line";
import * as outlineReads from "./outline-reads";
import {
  type CheckState,
  CONTROL_LABELS,
  EMPTY_STATE_LINES,
  FILTER_SIGNAL_WORDS,
  GLYPH_TOKENS,
  NODE_STATE_WORDS,
  type NodeType,
  VERIFICATION_WORDS,
} from "./page-words";
import { filterSignals } from "./presets";
import { Publisher, publishedTree } from "./projection-fixture";
import { expectRecordedNavigation } from "./reader-entry-fixture";
import { SENTENCE_TABLE } from "./sentence-table";
import { ContentsSlot } from "./slots/contents";
import { ProvidersSlot } from "./slots/providers";
import { specSummary } from "./spec-summary";
import { FocusAsAddressDraws, StandInStage } from "./stand-in-stage-fixture";
import { blockNodeId } from "./statement-rules";
import { nodeRowSelectorOf } from "./tree-focus";

/**
 * The head of the page draws the issue in plain language: at most three bullets, each one spoken
 * sentence of the spec's summary (R5), out of the server's reading of the
 * summary node's text (its `tree`), which the tree the page already holds carries - the head
 * reads no document of its own (R20).
 *
 * Every row below renders the head with no `QueryClientProvider` around it, which is the whole
 * proof of R20 here: a component that read anything would throw for want of a client, so these
 * rows pass only while the head makes no read at all.
 */

// A summary's reading is made with the page's own engine (`displayTree`), which loads once.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

const KEY = "CORE-1";

/** A node of the tree with nothing on it but its kind, and `fields`. A requirement here is one
 *  of the issue's own spec, which the page's model marks a statement (`isStatement`). */
function treeNode(id: string, type: NodeType, fields: Partial<TreeNode> = {}): TreeNode {
  return {
    alsoUnder: [],
    children: [],
    chips: [],
    facts: [],
    gaps: [],
    held: 0,
    id,
    question: false,
    replaced: false,
    text: "",
    transcluded: false,
    type,
    waiting: false,
    ...(type === "requirement" ? { statement: true as const } : {}),
    ...fields,
  };
}

/** The spec's summary node, as the tree holds it: a `callout` whose text is the block's stored
 *  excerpt with its fence left out (`blockWords`), and whose `tree` is the server's reading of
 *  the block's whole text (`displayTree`), which is what the head reads. */
function summaryNode(text: string): TreeNode {
  return treeNode("spec#b-summary", "callout", {
    text: blockWords(`:::callout{#summary title="What this issue is"}\n${text}\n:::`),
    tree: displayTree(text),
  });
}

/** The `n`th task of the issue's plan, holding `text`. */
function planTask(n: number, text = `Step ${n}`): TreeNode {
  return treeNode(`plan#b-t${n}`, "plan_task", { text });
}

/** The `n`th check of the issue's Verification document, standing in `state`. A `check` block of
 *  any other document carries no state and is no check (`isCheck`). */
function checkNode(n: number, state: CheckState, text = `Check ${n}`): TreeNode {
  return treeNode(`verification#b-c${n}`, "check", { state, text });
}

/** What the slot names the summary's references by (`useIssueNames`), handed to `onNames` as it
 *  is read and each time it changes. */
function SlotNames({ onNames }: { onNames: (lineNames: LineNames) => void }): ReactNode {
  const lineNames = useIssueNames(KEY);
  useLayoutEffect(() => onNames(lineNames), [lineNames, onNames]);
  return null;
}

/** The head as a slot draws it: what the summary cites named by the names the page published
 *  (`slots/contents.tsx`, `useIssueNames`), and the two rows counted over `root`, the whole tree
 *  the summary is a node of, under the words `query` as the slot counts them, once the reads the
 *  tree is built from hold (`held`). The names are read beside the head, under a query client of
 *  their own that holds nothing - the page's rule for an author reads the agent registry's cache
 *  (`useAgentText`) - and the head is drawn with no `QueryClientProvider` around it, so a request
 *  of its own would throw (R20). */
function Head({
  held = true,
  look,
  query = "",
  root,
  summary,
}: {
  held?: boolean;
  look: "contents" | "spec";
  query?: string;
  root: TreeNode;
  summary: TreeNode | undefined;
}): ReactNode {
  const [client] = useState(
    () => new QueryClient({ defaultOptions: { queries: { retry: false } } })
  );
  const [lineNames, setLineNames] = useState<LineNames | undefined>(undefined);
  const counts = useMemo(
    () => briefCounts({ namesHeld: held, readsHeld: held, root }, query),
    [held, query, root]
  );
  return (
    <>
      <QueryClientProvider client={client}>
        <SlotNames onNames={setLineNames} />
      </QueryClientProvider>
      {lineNames === undefined ? null : (
        <IssueThreeThings
          counts={counts}
          issueKey={KEY}
          lineNames={lineNames}
          look={look}
          summary={summary}
        />
      )}
    </>
  );
}

/** The sentences the head draws, in order, and the label before each. `held` is whether the
 *  reads the tree is built from hold, which the rows' counts wait on; `root` is the tree the
 *  summary is a node of, which is the issue holding it alone unless a case says more. */
function bullets(
  summary: TreeNode | undefined,
  {
    held = true,
    look = "contents",
    root = treeNode(KEY, "issue", { children: summary === undefined ? [] : [summary] }),
  }: { held?: boolean; look?: "contents" | "spec"; root?: TreeNode } = {}
): { labels: string[]; lines: string[]; unmount: () => void } {
  // The page publishes its chips' names to the names store, which the sentences name a cited
  // reference by (`useIssueNames`).
  const view = render(
    <MemoryRouter initialEntries={["/issues/CORE-1"]}>
      <ReferenceNamesProvider>
        <Publisher published={publishedTree(root)} />
        <Head held={held} look={look} root={root} summary={summary} />
      </ReferenceNamesProvider>
    </MemoryRouter>
  );
  const items = within(screen.getByTestId("issue-three-things")).queryAllByRole("listitem");
  return {
    labels: items.map((item) => item.querySelector("[data-page-chrome]")?.textContent ?? ""),
    lines: items.map((item) => item.querySelector("[data-author-text]")?.textContent ?? ""),
    unmount: view.unmount,
  };
}

/** The two rows under the sentences of `head`, in the order they are drawn. */
function rowsOf(head: HTMLElement): HTMLElement[] {
  return [...head.querySelectorAll<HTMLElement>("[data-brief-row]")];
}

/** The row for `filter` in the drawn head. */
function rowFor(filter: "plan" | "verification"): HTMLElement {
  const row = rowsOf(screen.getByTestId("issue-three-things")).find(
    (one) => one.getAttribute("data-brief-row") === filter
  );
  if (row === undefined) throw new Error(`the head draws no row for ${filter}`);
  return row;
}

/** What the row for `filter` draws under its label, which is nothing while its counts wait. */
function countsOf(filter: "plan" | "verification"): string {
  return rowFor(filter).querySelector("[data-brief-counts]")?.textContent ?? "";
}

/** Where the router stands, which a row's press moves. */
function Where(): ReactNode {
  return <output data-testid="where">{useLocation().pathname}</output>;
}

/** The address the router stands at, as `Where` writes it. */
function where(): string {
  return screen.getByTestId("where").textContent ?? "";
}

// Each sentence stands after its label, in the order the summary holds them, in the Contents
// slot (the pane and the Outline sheet) and the Spec view's first group alike, and under them
// stand the two rows: each a button that is no link.
test("each sentence stands after its label, with the two rows under them", () => {
  for (const look of ["contents", "spec"] as const) {
    const { labels, lines, unmount } = bullets(
      summaryNode("One body. Every property shows. The reasoning is one press away."),
      { look }
    );
    try {
      expect(labels).toEqual(["What it is:", "Why it matters:", "Done when:"]);
      expect(lines).toEqual([
        "One body.",
        "Every property shows.",
        "The reasoning is one press away.",
      ]);
      const head = screen.getByTestId("issue-three-things");
      const rows = rowsOf(head);
      expect(rows.map((row) => row.getAttribute("data-brief-row"))).toEqual([
        "plan",
        "verification",
      ]);
      expect(rows.map((row) => row.querySelector("[data-page-chrome]")?.textContent)).toEqual([
        CONTROL_LABELS.in_short_how,
        CONTROL_LABELS.in_short_shown,
      ]);
      const list = head.querySelector("ul");
      expect(list, `${look}: the sentences are not a list`).not.toBeNull();
      for (const row of rows) {
        expect(
          (list?.compareDocumentPosition(row) ?? 0) & Node.DOCUMENT_POSITION_FOLLOWING,
          `${look}: a row does not stand under the sentences`
        ).not.toBe(0);
      }
      expect(head.querySelector("a")).toBeNull();
    } finally {
      unmount();
    }
  }
});

test("a summary of four sentences draws the first three of them", () => {
  const { lines, unmount } = bullets(
    summaryNode(
      "The issue page draws one ordered body. Every property is visible at every width. " +
        "The reasoning behind each requirement is one press away. Nothing the page drew is lost."
    )
  );
  try {
    expect(lines).toEqual([
      "The issue page draws one ordered body.",
      "Every property is visible at every width.",
      "The reasoning behind each requirement is one press away.",
    ]);
  } finally {
    unmount();
  }
});

// An author who wrote two sentences gets two: no third bullet, and nothing drawn in its place.
test("a summary of two sentences draws two bullets and says nothing about the third", () => {
  const { labels, lines, unmount } = bullets(
    summaryNode("The page is one outline. It opens folded to the work in front of the reader.")
  );
  try {
    expect(lines).toEqual([
      "The page is one outline.",
      "It opens folded to the work in front of the reader.",
    ]);
    expect(labels).toEqual(["What it is:", "Why it matters:"]);
  } finally {
    unmount();
  }
});

// The head reads the summary's reading and never the node's text, which is the stored excerpt,
// so a summary node whose reading the batched reference read has not sent yet draws nothing of
// that text.
test("a summary node whose reading has not come draws no sentence", () => {
  const { lines, unmount } = bullets({
    ...summaryNode("The page is one outline. It fits a phone."),
    tree: undefined,
  });
  try {
    expect(lines).toEqual([]);
    expect(screen.getByTestId("issue-three-things").textContent).not.toContain(
      "The page is one outline."
    );
  } finally {
    unmount();
  }
});

// R1: a summary whose words hold no sentence end still says something, and never that it is too
// long: its first line, by the one-line rule every place that draws one line for a node keeps,
// is its one sentence - whole where it is short, and cut at a word with its ellipsis past
// `FIRST_LINE_LIMIT`'s 100 characters.
test("a summary with no sentence end draws its first line as one sentence", () => {
  for (const [text, line] of [
    ["The page is one outline", "The page is one outline"],
    [
      "The page is one outline that a reader opens folded to the work in front of them, and " +
        "reads at every width with nothing lost along the way",
      "The page is one outline that a reader opens folded to the work in front of them, and " +
        "reads at every…",
    ],
  ] as const) {
    const { lines, unmount } = bullets(summaryNode(text));
    try {
      expect(lines).toEqual([line]);
    } finally {
      unmount();
    }
  }
});

// A summary may say one sentence twice. Each is a bullet of its own, and React is told the two
// apart by their place: keyed by its words alone, the two bullets shared one key.
test("a summary that says one sentence twice draws both, each under a key of its own", () => {
  const errors = spyOn(console, "error").mockImplementation(() => {});
  try {
    const { lines, unmount } = bullets(
      summaryNode("The page is one outline. The page is one outline. It fits a phone.")
    );
    try {
      expect(lines).toEqual([
        "The page is one outline.",
        "The page is one outline.",
        "It fits a phone.",
      ]);
      expect(errors.mock.calls.filter((call) => String(call[0]).includes("same key"))).toEqual([]);
    } finally {
      unmount();
    }
  } finally {
    errors.mockRestore();
  }
});

// A spec that carries no summary node draws the two rows alone: the heading and the rows, with no
// sentence and no line about a summary.
test("a spec with no summary draws the two rows alone", () => {
  const { lines, unmount } = bullets(undefined);
  try {
    expect(lines).toEqual([]);
    const head = screen.getByTestId("issue-three-things");
    expect(head.querySelector("ul")).toBeNull();
    expect(head.textContent).toBe(
      [
        CONTROL_LABELS.in_short,
        CONTROL_LABELS.in_short_how,
        EMPTY_STATE_LINES.plan,
        CONTROL_LABELS.in_short_shown,
        EMPTY_STATE_LINES.verification,
      ].join("")
    );
  } finally {
    unmount();
  }
});

// The page's first load draws the tree before the spec's blocks and their words arrive, so the
// summary node is missing, or there with no reading yet. The head says nothing about the summary
// then, and its rows draw their labels alone until every read the tree is built from holds its
// answer: a count taken sooner would read 0 for what the page has not read.
test("while the reads that carry the summary are out, the head draws its heading and labels alone", () => {
  const work = treeNode(KEY, "issue", {
    children: [planTask(1), checkNode(1, "passed")],
  });
  for (const summary of [
    undefined,
    { ...summaryNode("The page is one outline."), tree: undefined },
  ]) {
    const { lines, unmount } = bullets(summary, { held: false, root: work });
    try {
      expect(lines).toEqual([]);
      const head = screen.getByTestId("issue-three-things");
      expect(head.querySelector("ul")).toBeNull();
      expect(head.textContent).toBe(
        `${CONTROL_LABELS.in_short}${CONTROL_LABELS.in_short_how}${CONTROL_LABELS.in_short_shown}`
      );
      for (const row of rowsOf(head)) {
        expect(
          row.getAttribute("aria-describedby"),
          "a row with no counts is described"
        ).toBeNull();
      }
    } finally {
      unmount();
    }
  }
});

// R1: a press on a row turns its filter on, as the view row's control for it does: the address
// moves to the Plan filter's, then to the Verification filter's. Each row is named by its label
// alone, so the name a voice user says is the word they read, with its counts drawn beside it.
test("a row's press turns its filter on", async () => {
  const user = userEvent.setup();
  const root = treeNode(KEY, "issue", { children: [planTask(1), checkNode(1, "passed")] });
  const view = render(
    <MemoryRouter initialEntries={[`/issues/${KEY}`]}>
      <Head look="contents" root={root} summary={undefined} />
      <Where />
    </MemoryRouter>
  );
  try {
    expect(where()).toBe(`/issues/${KEY}`);
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.in_short_how }));
    expect(where()).toBe(presetPath(KEY, "plan"));
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.in_short_shown }));
    expect(where()).toBe(presetPath(KEY, "verification"));
  } finally {
    view.unmount();
  }
});

// Each row is one tab stop, after the heading line's control that folds In short (design part
// 3.2), so the keyboard reaches both rows in three presses of Tab and Enter turns the focused
// row's filter on.
test("each row is one tab stop, and Enter on it turns its filter on", async () => {
  const user = userEvent.setup();
  const view = render(
    <MemoryRouter initialEntries={[`/issues/${KEY}`]}>
      <Head look="contents" root={treeNode(KEY, "issue")} summary={undefined} />
      <Where />
    </MemoryRouter>
  );
  try {
    await user.tab();
    expect(document.activeElement).toBe(
      screen.getByRole("button", { name: CONTROL_LABELS.in_short })
    );
    await user.tab();
    expect(document.activeElement).toBe(rowFor("plan"));
    await user.tab();
    expect(document.activeElement).toBe(rowFor("verification"));
    await user.keyboard("{Enter}");
    expect(where()).toBe(presetPath(KEY, "verification"));
  } finally {
    view.unmount();
  }
});

/** Presses `control` by the pointer, and fails where its mousedown moved the focus off `held`:
 *  a row's press leaves the focus where it is, as the view row's controls do. */
async function pointerPress(user: UserEvent, control: HTMLElement, held: Element): Promise<void> {
  await user.pointer({ keys: "[MouseLeft>]", target: control });
  expect(document.activeElement, "the press's mousedown moved the focus").toBe(held);
  await user.pointer({ keys: "[/MouseLeft]", target: control });
}

// A row's press leaves the focus where it is, so where it stood on a row of what the stage draws,
// the commit that draws the view the row turns on took a focused element out, and React ran no
// blur of the view it left (dispatch://INFRA-6968/comment/332a2c70-472a-45ac-a1b9-b8eb663cf730).
// The press of either row of In short, Plan's or Verification's, takes the focus off the stage's
// row, onto the page's body, before it moves, as a press of the view row's control does
// (`tree-focus.ts`'s `leaveTheView`;
// dispatch://INFRA-6968/comment/f8835dd8-2717-413a-864a-a4b17e71e46f). A focus outside what the
// stage draws stays where it is, and so does one on a row of the view the press keeps: Plan's row
// pressed under Plan, where In short stands above the view with no Contents pane beside it.
test.each([
  {
    from: "decisions",
    held: "a row of the view",
    leaves: true,
    row: "plan",
    to: "the page's body",
  },
  { from: "decisions", held: "Approve", leaves: false, row: "plan", to: "Approve" },
  { from: "plan", held: "a row of the view", leaves: false, row: "plan", to: "the view's row" },
  {
    from: "decisions",
    held: "a row of the view",
    leaves: true,
    row: "verification",
    to: "the page's body",
  },
] as const)(
  "the $row row's press from $from with the focus on $held leaves it on $to",
  async ({ from, held: name, leaves, row }) => {
    const user = userEvent.setup();
    const seen = new Map<string, Element | null>();
    const root = treeNode(KEY, "issue", { children: [planTask(1)] });
    const view = render(
      <MemoryRouter initialEntries={[presetPath(KEY, from)]}>
        <header>
          <button type="button">Approve</button>
        </header>
        <Head look="contents" root={root} summary={undefined} />
        <StandInStage outlineAt={[]} />
        <FocusAsAddressDraws seen={seen} />
        <Where />
      </MemoryRouter>
    );
    try {
      const held = screen.getByRole("button", { name });
      act(() => held.focus());
      await pointerPress(user, rowFor(row), held);
      const to = presetPath(KEY, row);
      expect(where()).toBe(to);
      if (from !== row) {
        expect(seen.get(to), "the focus as the press moved").toBe(leaves ? document.body : held);
      }
      expect(document.activeElement).toBe(leaves ? document.body : held);
    } finally {
      view.unmount();
    }
  }
);

// R1: each check counts once, in the state the Verification view draws it in, and the counts of
// the states add up to the number of checks, which is the Verification control's own count. A
// check two statements serve is drawn under both and is one check; a `check` block of another
// document is no check. A state that holds no check is not drawn, and each state that does is
// drawn as its shape, its count and its word, in the order the page declares the states, the
// passed and the failed ones in the colours the Verification view gives them.
test("the checks are counted once each, by state, adding up to the number of checks", () => {
  const served = checkNode(1, "passed");
  const root = treeNode(KEY, "issue", {
    children: [
      treeNode("spec#b-r1", "requirement", { children: [served] }),
      treeNode("spec#b-r2", "requirement", { children: [{ ...served, transcluded: true }] }),
      checkNode(2, "passed"),
      checkNode(3, "failed"),
      checkNode(4, "no-result"),
      treeNode("plan#b-c9", "check"),
    ],
  });
  const view = render(
    <MemoryRouter>
      <Head look="contents" root={root} summary={undefined} />
    </MemoryRouter>
  );
  try {
    const row = rowFor("verification");
    const total = row.querySelector("[data-brief-total]")?.textContent;
    expect(total).toBe(`4 ${VERIFICATION_WORDS.check_many}`);
    expect(filterSignals(root, "").verification.count, "the control counts other checks").toBe(4);
    const drawn = [...row.querySelectorAll<HTMLElement>("[data-brief-state]")];
    expect(
      drawn.map((part) => ({
        count: part.querySelector("[data-author-text]")?.textContent,
        shape: part.querySelector("svg")?.getAttribute("data-glyph"),
        state: part.getAttribute("data-brief-state"),
        tone: [pageStateText.failed, pageStateText.passed, pageStateText.quiet].find((one) =>
          part.querySelector("svg")?.classList.contains(one)
        ),
        word: part.querySelector("[data-page-chrome]")?.textContent,
      }))
    ).toEqual([
      {
        count: "1",
        shape: GLYPH_TOKENS.states.check.failed,
        state: "failed",
        tone: pageStateText.failed,
        word: NODE_STATE_WORDS.check.failed,
      },
      {
        count: "1",
        shape: GLYPH_TOKENS.states.check["no-result"],
        state: "no-result",
        tone: pageStateText.quiet,
        word: NODE_STATE_WORDS.check["no-result"],
      },
      {
        count: "2",
        shape: GLYPH_TOKENS.states.check.passed,
        state: "passed",
        tone: pageStateText.passed,
        word: NODE_STATE_WORDS.check.passed,
      },
    ]);
  } finally {
    view.unmount();
  }
});

// R1: where the plan holds no task or the issue no check, the row draws the page's line for it in
// place of a count, each row on its own account, and a count of one check reads in the singular.
test("a plan with no task and an issue with no check draw the page's line, and one check reads in the singular", () => {
  for (const { children, plan, verification } of [
    {
      children: [],
      plan: EMPTY_STATE_LINES.plan,
      verification: EMPTY_STATE_LINES.verification,
    },
    {
      children: [planTask(1), planTask(2)],
      plan: `2 ${FILTER_SIGNAL_WORDS.steps}`,
      verification: EMPTY_STATE_LINES.verification,
    },
    {
      children: [checkNode(1, "passed")],
      plan: EMPTY_STATE_LINES.plan,
      verification: `1 ${VERIFICATION_WORDS.check_one}1 ${NODE_STATE_WORDS.check.passed}`,
    },
  ]) {
    const { unmount } = bullets(undefined, { root: treeNode(KEY, "issue", { children }) });
    try {
      expect(countsOf("plan")).toBe(plan);
      expect(countsOf("verification")).toBe(verification);
    } finally {
      unmount();
    }
  }
});

// R1: the rows count under the words filter the view row counts under. A task or a check that
// holds none of the words is left out. Where the words leave none the count is 0, as the
// control's is: the plan and the issue hold some, so neither is the page's line for one that holds
// none.
test("the rows count what holds the words typed, and words that leave none count 0", () => {
  const root = treeNode(KEY, "issue", {
    children: [
      planTask(1, "alpha step"),
      planTask(2, "beta step"),
      planTask(3, "alpha again"),
      checkNode(1, "passed", "alpha check"),
      checkNode(2, "failed", "beta check"),
    ],
  });
  for (const [query, steps, checks] of [
    ["alpha", 2, `1 ${VERIFICATION_WORDS.check_one}1 ${NODE_STATE_WORDS.check.passed}`],
    ["zzz", 0, `0 ${VERIFICATION_WORDS.check_many}`],
  ] as const) {
    const view = render(
      <MemoryRouter>
        <Head look="contents" query={query} root={root} summary={undefined} />
      </MemoryRouter>
    );
    try {
      expect(
        filterSignals(root, query).plan.count,
        `the control counts other steps for ${query}`
      ).toBe(steps);
      expect(countsOf("plan"), `${query}: the plan row`).toBe(
        `${steps} ${FILTER_SIGNAL_WORDS.steps}`
      );
      expect(countsOf("verification"), `${query}: the checks row`).toBe(checks);
    } finally {
      view.unmount();
    }
  }
});

// A summary written as bullets is read as the sentences its items hold, each item one bullet
// of the head whether or not its author ended it with a full stop: the item's own end is where
// it stops, and the marker in front of it is the list's syntax, not the author's words.
test("a summary written as bullets draws each item as a sentence", () => {
  const { lines, unmount } = bullets(
    summaryNode(
      "- What: the page is one outline\n- Why: a reader finds the work\n- Done: it fits a phone"
    )
  );
  try {
    expect(lines).toEqual([
      "What: the page is one outline",
      "Why: a reader finds the work",
      "Done: it fits a phone",
    ]);
  } finally {
    unmount();
  }
});

// A sentence in bold still ends at its full stop: the asterisks after it are the emphasis, and
// they are neither the sentence's end nor words of it.
test("a summary in bold, or ending in a bold sentence, draws that sentence", () => {
  const whole = bullets(summaryNode("**The page is one outline.**"));
  try {
    expect(whole.lines).toEqual(["The page is one outline."]);
  } finally {
    whole.unmount();
  }
  const last = bullets(
    summaryNode("The page is one outline. Nothing is lost. **It fits a phone.**")
  );
  try {
    expect(last.lines).toEqual([
      "The page is one outline.",
      "Nothing is lost.",
      "It fits a phone.",
    ]);
  } finally {
    last.unmount();
  }
});

// R1: each item of a list ends a sentence whether or not its author ended it with a mark, so a
// list's last item is drawn too. A cut excerpt with its fence left out ends in that item as it
// would in a fragment of one, so only the reading tells the two apart.
test("a bulleted summary draws its last item though it has no end mark", () => {
  const { lines, unmount } = bullets(
    summaryNode(
      "1. The page is one outline.\n2. A reader finds the work in it.\n3. It fits a phone"
    )
  );
  try {
    expect(lines).toEqual([
      "The page is one outline.",
      "A reader finds the work in it.",
      "It fits a phone",
    ]);
  } finally {
    unmount();
  }
});

// Review finding 4590606164: a leading label opens its sentence and ends none, and a full stop
// before a word in lower case ends an abbreviation, not a sentence, so each label names the
// sentence its author wrote.
test("a sentence is ended neither at a leading label nor before a word in lower case", () => {
  const { lines, unmount } = bullets(
    summaryNode(
      "R1. The page draws one body. It matters to readers, e.g. tester and owner. Done when it ships."
    )
  );
  try {
    expect(lines).toEqual([
      "R1. The page draws one body.",
      "It matters to readers, e.g. tester and owner.",
      "Done when it ships.",
    ]);
  } finally {
    unmount();
  }
});

// R1: the first of the issue's three sentences, after the page's own label, ends where the table
// of sentence ends (`SENTENCE_TABLE`) ends a stored text's first sentence. A row whose column for
// the three sentences the confirmed table marks n/a (`summary` false) is passed over.
test("a summary of each row of the sentence table draws the row's stored sentence first", () => {
  for (const row of SENTENCE_TABLE.filter(({ summary }) => summary)) {
    const { labels, lines, unmount } = bullets(summaryNode(row.text));
    try {
      expect(labels[0], `${row.id}: the label`).toBe(CONTROL_LABELS.in_short_what);
      expect(lines[0], row.id).toBe(row.stored);
    } finally {
      unmount();
    }
  }
});

// R1: a leading label and the words after it with no end hold no sentence end, so the summary's
// first line is its one sentence, with the label in it and not the label alone.
test("a summary of a leading label and words with no end draws its first line", () => {
  const { lines, unmount } = bullets(summaryNode("R1. The page draws one body"));
  try {
    expect(lines).toEqual(["R1. The page draws one body"]);
  } finally {
    unmount();
  }
});

// R1 and the tester's F20 (reading (b) of the plan): a sentence is a plain line and no link, so a
// block it cites is drawn by the one name the page gives that block - the words of a chip of the
// tree that names it - and never by its address or its block id.
test("a summary sentence that cites a block draws the block's name, not its address", () => {
  const cited = `dispatch://${KEY}/spec#b-r1`;
  const summary = summaryNode(`The page is one outline. It draws ${cited} first.`);
  const root = treeNode(KEY, "issue", {
    children: [
      summary,
      treeNode(blockNodeId("spec", "r1"), "requirement"),
      treeNode(blockNodeId("spec", "d1"), "decision", {
        chips: [
          {
            answered: true,
            gone: false,
            reading: { words: "the whole issue in one reading" },
            ref: cited,
          },
        ],
      }),
    ],
  });
  const { lines, unmount } = bullets(summary, { root });
  try {
    expect(lines).toEqual([
      "The page is one outline.",
      "It draws the whole issue in one reading first.",
    ]);
    const head = screen.getByTestId("issue-three-things").textContent;
    expect(head).not.toContain("dispatch://");
    expect(head).not.toContain("#b-");
  } finally {
    unmount();
  }
});

// R1: each sentence whole as its author wrote it, after its own label. A cited statement is
// named by its own first words (`useIssueNames`), which in a spec that numbers its statements
// open with a label ("R1."), so a sentence end read after the naming splits the author's first
// sentence at the name and moves "Why it matters:" onto its second half.
test("a summary sentence that cites a labelled statement stays one sentence under its own label", () => {
  const cited = `dispatch://${KEY}/spec#b-r1`;
  const summary = summaryNode(
    `The page draws ${cited} first. Every reader finds the work. It fits a phone.`
  );
  const root = treeNode(KEY, "issue", {
    children: [
      summary,
      treeNode(blockNodeId("spec", "r1"), "requirement"),
      treeNode(blockNodeId("spec", "d1"), "decision", {
        chips: [
          {
            answered: true,
            gone: false,
            reading: { words: "R1. Every node is whole" },
            ref: cited,
          },
        ],
      }),
    ],
  });
  const { labels, lines, unmount } = bullets(summary, { root });
  try {
    expect(lines).toEqual([
      "The page draws R1. Every node is whole first.",
      "Every reader finds the work.",
      "It fits a phone.",
    ]);
    expect(labels).toHaveLength(3);
  } finally {
    unmount();
  }
});

// R1: whether a summary holds a sentence end is read before the names go in, so a summary whose
// author wrote none is one sentence, its first line, though the statement it cites is named by
// words that open with a label ("R1.").
test("a summary with no sentence end that cites a labelled statement draws it as one sentence", () => {
  const cited = `dispatch://${KEY}/spec#b-r1`;
  const summary = summaryNode(`The page draws ${cited} first on every phone`);
  const root = treeNode(KEY, "issue", {
    children: [
      summary,
      treeNode(blockNodeId("spec", "r1"), "requirement"),
      treeNode(blockNodeId("spec", "d1"), "decision", {
        chips: [
          {
            answered: true,
            gone: false,
            reading: { words: "R1. Every node is whole" },
            ref: cited,
          },
        ],
      }),
    ],
  });
  const { labels, lines, unmount } = bullets(summary, { root });
  try {
    expect(lines).toEqual(["The page draws R1. Every node is whole first on every phone"]);
    expect(labels).toEqual(["What it is:"]);
  } finally {
    unmount();
  }
});

/** The issue's spec, as the issue read lists it. */
const specDocument: Artifact = {
  created_at: "2026-11-05T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-spec",
  issue_key: KEY,
  kind: "doc",
  name: "spec.md",
  primary: true,
  project: "CORE",
  ref_key: "artifact:artifact-spec",
  session_id: null,
  slug: "spec",
  versions: [],
};

/** The issue as the issue read answers it, with its spec: what tells the page how this issue
 *  addresses a node (`treeContext`). */
function issueDetails(): IssueDetails {
  return {
    advances: [],
    advances_revision: 0,
    artifacts: [specDocument],
    assignee: null,
    blocked_by: [],
    children: [],
    claim: null,
    closed_at: null,
    components: { ids: [], inherited_from: null, mode: "inherit", reason: null, unknown: [] },
    created_at: "2026-11-05T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    decisions_artifact_id: "",
    design_gates: [],
    due_date: null,
    external_links: [],
    holder_state: null,
    key: KEY,
    labels: [],
    last_seen: null,
    last_seq: 1,
    number: 1,
    open_asks: [],
    parent: null,
    plan_artifact_id: "",
    primary_artifact_id: specDocument.id,
    priority: null,
    priority_from: null,
    progress: { children: null, tasks: null },
    project: "CORE",
    rank: "U",
    referenced_by_count: 0,
    repo: null,
    resolved_priority: null,
    resolved_repo: null,
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
    status: "todo",
    takeable_at: null,
    title: "The issue page draws one ordered body",
    updated_at: "2026-11-05T00:00:00Z",
    verification_artifact_id: "",
  } satisfies IssueDetails;
}

const decision: Decision = {
  asks: [],
  block_id: "d1",
  changed_at: null,
  changed_version: 1,
  heading: "Ship behind a flag",
  kept: null,
  kind: "agent",
  links: [],
  ref: `dispatch://${KEY}/spec#b-d1`,
  replaced: false,
  text: ":::decision{#d1}\n## Ship behind a flag\n\nWe ship it behind a flag.\n:::\n",
  text_sha256: "sha256:one",
  unsure: false,
  waiting_review: false,
};

/** One block of a document, as the blocks read answers it. */
function block(id: string, type: string): ArtifactBlock {
  return {
    attributes: [],
    from: 0,
    id,
    references: { asks: 0, comments: 0 },
    to: 1,
    token: id,
    type,
  };
}

/** The spec's summary as the batched reference read names it: the block's stored excerpt, and
 *  the server's reading of its words. */
function summaryTarget(): ReferenceTarget {
  return {
    gone: false,
    kind: "block",
    name: ":::callout{#summary}\nWhat this is. Why it matters. What is different when done.\n:::",
    ref: buildDispatchReference({
      block: { id: "summary" },
      key: KEY,
      kind: "artifact",
      slug: "spec",
    }),
    text_tree: displayTree("What this is. Why it matters. What is different when done."),
  };
}

/** The issue the drawn-gap case reads: a spec with a summary and one requirement no check
 *  serves, and a decisions document with one decision, as the page's reads answer them. */
function fullyReadIssue(): TreeNode {
  return buildIssueTree({
    coverage: {
      gaps: ["r1 has no check"],
      has_plan: false,
      issue: KEY,
      requirements: [
        {
          block_id: "r1",
          checks: 0,
          gaps: ["r1 has no check"],
          plan_tasks: 0,
          ref: `dispatch://${KEY}/spec#b-r1`,
          text: "The page draws the whole issue in one reading.",
        },
      ],
      spec_artifact_id: specDocument.id,
    },
    decisions: decisionsRead([decision], specDocument),
    documents: [
      {
        artifactId: specDocument.id,
        blocks: [block("summary", "callout"), block("r1", "requirement")],
      },
    ],
    issue: issueDetails(),
    targets: [summaryTarget()],
  });
}

/** A client holding every read the Contents slot's tree is built from, answered with nothing but
 *  the spec's summary, so a case leaves out the one it holds back. */
function seededClient(): QueryClient {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { kind: "user", login: "alice" });
  client.setQueryData(issueCoverageQuery(KEY).queryKey, { requirements: [] } as never);
  client.setQueryData(issueResultsQuery(KEY).queryKey, { checks: [] } as never);
  client.setQueryData(["decisions", KEY], decisionsRead([]));
  client.setQueryData(["asks", KEY], []);
  client.setQueryData(["comments", KEY], []);
  client.setQueryData(["issue-messages", KEY], []);
  client.setQueryData(artifactBlocksQuery(specDocument.id).queryKey, [block("summary", "callout")]);
  return client;
}

/** The Contents slot of `issue` over `client`'s reads, as the page draws it at `address`. */
function drawContents(client: QueryClient, issue: IssueDetails, address = "/"): RenderResult {
  const route = { key: KEY, kind: "issue" } as const;
  return render(
    <MemoryRouter initialEntries={[address]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <MarginProvider>
            <ProvidersSlot issue={issue} route={route}>
              <ContentsSlot issue={issue} route={route} />
            </ProvidersSlot>
          </MarginProvider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

/** The text of each of the two rows the Contents slot drew, in the order it drew them. */
function rowTexts(view: RenderResult): (string | null)[] {
  return [...view.container.querySelectorAll("[data-brief-row]")].map((row) => row.textContent);
}

// R1 and R8: the Contents pane's three sentences are the spec's summary, so they wait on the
// spec's blocks alone. A plan whose blocks read was refused holds nothing they are drawn from,
// and changes nothing in them. It leaves the tree short of the plan's tasks for good, so the rows
// under them count nothing: no 0 and no line for an empty plan stands for what was not read.
test("the Contents pane draws the three sentences though the plan's blocks could not be read", async () => {
  const plan: Artifact = {
    ...specDocument,
    id: "artifact-plan",
    name: "plan.md",
    primary: false,
    slug: "plan",
  };
  const issue: IssueDetails = {
    ...issueDetails(),
    artifacts: [specDocument, plan],
    plan_artifact_id: plan.id,
  };
  const client = seededClient();
  // The plan's blocks are the one read left to ask for, and it is refused.
  const blocks = spyOn(api, "getArtifactBlocks").mockRejectedValue(new Error("refused"));
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({
    targets: [summaryTarget()],
  } as never);
  try {
    const view = drawContents(client, issue);
    try {
      await waitFor(() =>
        expect(client.getQueryState(artifactBlocksQuery(plan.id).queryKey)?.status).toBe("error")
      );
      await waitFor(() =>
        expect(
          [
            ...view.container.querySelectorAll(
              '[data-testid="issue-three-things"] li [data-author-text]'
            ),
          ].map((sentence) => sentence.textContent)
        ).toEqual(["What this is.", "Why it matters.", "What is different when done."])
      );
      expect(rowTexts(view)).toEqual([CONTROL_LABELS.in_short_how, CONTROL_LABELS.in_short_shown]);
    } finally {
      view.unmount();
    }
  } finally {
    blocks.mockRestore();
    names.mockRestore();
  }
});

// R1: the rows wait for the tree as the view row's counts do. While a read the tree is built from
// is out they draw their labels alone, since a count taken then would read 0 for what the page
// has not read, and once it answers they draw what the tree holds.
test("the Contents pane's rows draw their labels alone while a read of the tree is out, and count once it answers", async () => {
  const client = seededClient();
  // The spec's blocks are the one read still out.
  const outKey = artifactBlocksQuery(specDocument.id).queryKey;
  client.removeQueries({ queryKey: outKey });
  const specBlocks = Promise.withResolvers<ArtifactBlock[]>();
  const blocks = spyOn(api, "getArtifactBlocks").mockReturnValue(specBlocks.promise as never);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({
    targets: [summaryTarget()],
  } as never);
  try {
    const view = drawContents(client, issueDetails());
    try {
      await waitFor(() => expect(client.isFetching({ queryKey: outKey })).toBe(1));
      expect(rowTexts(view)).toEqual([CONTROL_LABELS.in_short_how, CONTROL_LABELS.in_short_shown]);
      await act(async () => specBlocks.resolve([block("summary", "callout")]));
      await waitFor(() =>
        expect(rowTexts(view)).toEqual([
          `${CONTROL_LABELS.in_short_how}${EMPTY_STATE_LINES.plan}`,
          `${CONTROL_LABELS.in_short_shown}${EMPTY_STATE_LINES.verification}`,
        ])
      );
    } finally {
      view.unmount();
    }
  } finally {
    blocks.mockRestore();
    names.mockRestore();
  }
});

// R1: under a words filter (`?q=`) the rows wait for the names too, which give a plan task its
// words. With no words typed the counts do not depend on them and are drawn at once; under the
// filter they stand back until the names answer, then count what holds the words, which is
// nothing here: a count of 0.
test("under a words filter the Contents pane's rows wait for the names, and count once they answer", async () => {
  const client = seededClient();
  const named = Promise.withResolvers<unknown>();
  const names = spyOn(api, "getReferenceTargets").mockReturnValue(named.promise as never);
  const blocks = spyOn(api, "getArtifactBlocks").mockResolvedValue([] as never);
  try {
    const plain = drawContents(client, issueDetails());
    try {
      expect(rowTexts(plain)).toEqual([
        `${CONTROL_LABELS.in_short_how}${EMPTY_STATE_LINES.plan}`,
        `${CONTROL_LABELS.in_short_shown}${EMPTY_STATE_LINES.verification}`,
      ]);
    } finally {
      plain.unmount();
    }
    const filtered = drawContents(client, issueDetails(), "/?q=alpha");
    try {
      expect(rowTexts(filtered)).toEqual([
        CONTROL_LABELS.in_short_how,
        CONTROL_LABELS.in_short_shown,
      ]);
      await act(async () => named.resolve({ targets: [summaryTarget()] }));
      await waitFor(() =>
        expect(rowTexts(filtered)).toEqual([
          `${CONTROL_LABELS.in_short_how}0 ${FILTER_SIGNAL_WORDS.steps}`,
          `${CONTROL_LABELS.in_short_shown}0 ${VERIFICATION_WORDS.check_many}`,
        ])
      );
    } finally {
      filtered.unmount();
    }
  } finally {
    blocks.mockRestore();
    names.mockRestore();
  }
});

// The outline's reads as their module defines them, read before a case's spy stands in for the
// module's export, which every import of it reads from then on.
const useOutlineReadsItself = outlineReads.useOutlineReads;

// R2: a words filter changes what the Contents slot lists, never what a thread produced. The
// slot draws the list from the filter's view of the tree, and reads which messages produced a
// node over the whole tree: under `?q=quokka` the view keeps the reader's message, whose words
// hold the word, and drops the statement under it, which holds none, and the list still holds
// the message. No read the tree is built from places a statement under a message, so the
// outline's reads answer here with a tree that holds one.
test("the Contents slot under a words filter keeps a message the reader wrote that produced a node", () => {
  const statement = treeNode("spec#b-r1", "requirement", { text: "The page draws the list." });
  const message = treeNode("message-mine", "message", {
    author: { id: "alice", kind: "user" },
    children: [statement],
    held: 1,
    text: "Please add a quokka statement.",
  });
  const root = treeNode(KEY, "issue", { children: [message], held: 2 });
  const reads = spyOn(outlineReads, "useOutlineReads").mockImplementation((issue) => ({
    ...useOutlineReadsItself(issue),
    root,
  }));
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  try {
    const view = drawContents(seededClient(), issueDetails(), "/?q=quokka");
    try {
      expect(
        [...view.container.querySelectorAll("[data-contents-entry]")].map((entry) =>
          entry.getAttribute("data-contents-entry")
        ),
        "the Contents list under the words filter does not hold the reader's message"
      ).toEqual([message.id]);
    } finally {
      view.unmount();
    }
  } finally {
    reads.mockRestore();
    names.mockRestore();
  }
});

// R1: an issue with no spec has no summary, and draws the two rows all the same.
test("an issue with no spec still draws the two rows", async () => {
  const noSpec: IssueDetails = {
    ...issueDetails(),
    artifacts: [],
    decisions_artifact_id: "",
    primary_artifact_id: "",
  };
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  try {
    const view = drawContents(seededClient(), noSpec);
    try {
      await waitFor(() =>
        expect(rowTexts(view)).toEqual([
          `${CONTROL_LABELS.in_short_how}${EMPTY_STATE_LINES.plan}`,
          `${CONTROL_LABELS.in_short_shown}${EMPTY_STATE_LINES.verification}`,
        ])
      );
      expect(view.container.querySelector("li")).toBeNull();
    } finally {
      view.unmount();
    }
  } finally {
    names.mockRestore();
  }
});

/** happy-dom answers every media query against its own 1024 px window. The case below reads
 *  the outline at 1440 px: a `max-width` in px, a `min-width` in rem, and `not all and` either. */
function setViewport(width: number): void {
  window.matchMedia = ((query: string) => {
    const max = /max-width:\s*([\d.]+)px/.exec(query)?.[1];
    const min = /min-width:\s*([\d.]+)rem/.exec(query)?.[1];
    const matched =
      max !== undefined ? width <= Number(max) : min !== undefined && width >= Number(min) * 16;
    return {
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: query.startsWith("not all and ") ? !matched : matched,
      media: query,
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    } as MediaQueryList;
  }) as typeof window.matchMedia;
}

const originalMatchMedia = window.matchMedia;
afterEach(() => {
  window.matchMedia = originalMatchMedia;
});

/** The page's own `issue` scope, which every one of the outline's keys is registered in. */
function IssueScope(): ReactNode {
  useKeymapScope("issue");
  return null;
}

/** Every row the outline drew for `nodeId`, in the order it drew them. */
function rowsFor(container: HTMLElement, nodeId: string): HTMLElement[] {
  return [...container.querySelectorAll<HTMLElement>(nodeRowSelectorOf(nodeId))];
}

// R10, R22 and the person's ruling on helper text: a gap is drawn only where it tells a node
// apart from its siblings and names work somebody owes. Under today's model every requirement
// and every decision lacks an origin, and no issue records who wrote or confirmed its summary,
// so on a fully read issue the requirement, the decision and the head draw none of those three -
// while the requirement still draws the gap that does tell it apart: no check serves it. The
// head is drawn with no `QueryClientProvider` around it, as every case above draws it (R20).
test("a requirement, a decision and the head of a fully read issue draw no gap their whole kind shares", async () => {
  setViewport(1440);
  const root = fullyReadIssue();
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <MarginProvider>
            <IssueScope />
            <IssueTree
              artifacts={new Map([[specDocument.slug, specDocument]])}
              context={new Set()}
              emptyLine="Nothing here."
              focusReveal={false}
              holdsEscape={false}
              isClosed={false}
              onEditing={() => {}}
              published={publishedTree(root)}
              reveal={undefined}
              root={root}
              rootRow
            />
          </MarginProvider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const head = render(
    <MemoryRouter>
      <Head look="contents" root={root} summary={specSummary(root, "spec")} />
    </MemoryRouter>
  );
  try {
    const requirement = blockNodeId("spec", "r1");
    const settled = blockNodeId("spec", "d1");
    await waitFor(() => expect(rowsFor(view.container, requirement).length).toBe(1));
    expect(rowsFor(view.container, settled).length).toBe(1);
    const kinds = (element: Element | undefined) =>
      [...(element?.querySelectorAll("[data-gap]") ?? [])].map((gap) =>
        gap.getAttribute("data-gap-kind")
      );
    expect(kinds(rowsFor(view.container, requirement)[0])).toEqual(["no_check"]);
    expect(kinds(rowsFor(view.container, settled)[0])).toEqual([]);
    expect(head.container.querySelector("li [data-author-text]")?.textContent).toBe(
      "What this is."
    );
    expect(kinds(head.container)).toEqual([]);
    for (const words of ["No source given", "Not confirmed in Dispatch", "No author in Dispatch"]) {
      expect(view.container.textContent).not.toContain(words);
      expect(head.container.textContent).not.toContain(words);
    }
  } finally {
    head.unmount();
    view.unmount();
  }
});

test.each(["plan", "verification"] as const)(
  "the In short %s row records the outgoing reader row and top before navigating",
  async (filter) => {
    const user = userEvent.setup();
    await expectRecordedNavigation(
      <Head look="contents" root={treeNode(KEY, "issue")} summary={undefined} />,
      async () => user.click(rowFor(filter))
    );
  }
);
