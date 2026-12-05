import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createElement, Fragment, type ReactElement, type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { displayTree } from "../../__tests__/display-trees";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { api } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import type { Actor } from "../../api/types";
import { pageControlHeight, pageControlHitArea } from "../../theme/classes";
import { KEY } from "../decision-card/decision-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { PublishedReferenceNames, ReferenceNamesProvider } from "../refs/reference-names";
import { producingMessages } from "./contents-entries";
import {
  type ContentsEntry,
  ContentsList,
  contentsOf,
  FOLD_COLUMN_PROPERTY,
  type IndexLine,
  IndexSection,
  keptInView,
  openingScroll,
  type ScrollerSpan,
} from "./IssueContents";
import type { TreeNode } from "./issue-tree";
import { NoTooltips } from "./NoTooltips";
import * as oneLine from "./one-line";
import { type LineNames, useIssueNames } from "./one-line";
import { OutlineRequestProvider, useAskOutline } from "./outline-request";
import { CONTROL_LABELS, type NodeType } from "./page-words";
import { PaneShown, usePaneShownSignal } from "./pane-shown";
import { presetView } from "./presets";
import { lineNamesOf, Publisher, publishedNames } from "./projection-fixture";
import { RowText } from "./RowText";
import { CHUNK_ROWS, firstRowCount, ROWS_PENDING } from "./row-chunks";
import { SENTENCE_TABLE } from "./sentence-table";

/**
 * The Contents list's entries, nested under the nearest entry above them, over a tree built
 * by hand. The issue itself is no entry: the header is the issue.
 */

/** One node of a hand-built tree. A requirement here is one of the issue's own spec, which the
 *  page's model marks a statement (`isStatement`), so the list counts it as the filter row
 *  does. */
function node(
  id: string,
  type: NodeType,
  children: readonly TreeNode[] = [],
  extra: Partial<TreeNode> = {}
): TreeNode {
  return {
    alsoUnder: [],
    children,
    chips: [],
    facts: [],
    gaps: [],
    held: children.reduce((total, child) => total + child.held + 1, 0),
    id,
    question: false,
    replaced: false,
    text: id,
    transcluded: false,
    type,
    waiting: false,
    ...(type === "requirement" ? { statement: true as const } : {}),
    ...extra,
  };
}

const alice: Actor = { id: "alice", kind: "user" };
const bob: Actor = { id: "bob", kind: "user" };
const agent: Actor = { id: "session-1", kind: "agent" };

/** A page that has published no name. */
const NO_NAMES = lineNamesOf(KEY);

/** A query client that already holds the reader, alice, as the page's who-am-I read answers her,
 *  and asks for nothing again. */
function readerClient(): QueryClient {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  return client;
}

/** Each entry as its id, with the entries under it after a colon. */
function shape(entries: readonly ContentsEntry[]): string[] {
  return entries.map((entry) =>
    entry.children.length === 0
      ? entry.node.id
      : `${entry.node.id}: ${shape(entry.children).join(", ")}`
  );
}

/** The entries of `root` for `viewer`, its producing messages read off `root` itself, as the
 *  slot reads them with no words filter. */
function entriesOf(root: TreeNode, viewer: string | undefined): ContentsEntry[] {
  return contentsOf(root, viewer, producingMessages(root));
}

/** A question holding a nested question and the reader's comment thread. Beside it are other
 *  people's turns, the reader's messages with and without a statement, and a transcluded ask. */
const nested = node("CORE-1", "issue", [
  node("ask-1", "ask", [
    node("requirement-1", "requirement", [node("ask-2", "ask")]),
    node("comment-mine", "comment", [node("reply-mine", "comment", [], { author: alice })], {
      author: alice,
    }),
  ]),
  node("comment-bob", "comment", [], { author: bob }),
  node("message-agent", "message", [], { author: agent }),
  node("message-mine", "message", [node("requirement-2", "requirement")], { author: alice }),
  node("message-alone", "message", [], { author: alice }),
  node("ask-1-again", "ask", [], { transcluded: true }),
]);

/** One comment of the reader's under the issue. */
const mine = node("CORE-1", "issue", [node("comment-mine", "comment", [], { author: alice })]);

/** A branch drawn under two statements: at its own place, and as a transcluded copy. */
function branch(transcluded: boolean): TreeNode {
  return node(
    "plan#b-t1",
    "plan_task",
    [node("ask-under", "ask"), node("decisions#b-d1", "decision", [], { waiting: true })],
    { transcluded }
  );
}
const copied = node("CORE-1", "issue", [
  node("ask-1", "ask", [
    node("spec#b-r1", "requirement", [branch(false)]),
    node("spec#b-r2", "requirement", [branch(true)]),
  ]),
]);

/** Statements, a child issue and decisions under the issue, under a question and under a
 *  question nested in it, one statement with a failed check. */
const counted = node("CORE-1", "issue", [
  node("spec#b-r1", "requirement"),
  node("CORE-2", "child_issue"),
  node("ask-1", "ask", [
    node("spec#b-r2", "requirement", [node("verification#b-c2", "check", [], { state: "failed" })]),
    node("decisions#b-d1", "decision", [], { waiting: true }),
    node("decisions#b-d2", "decision"),
    node("ask-2", "ask", [node("spec#b-r3", "requirement")]),
  ]),
]);

test("the list holds each question and each thread the reader began, nested, and no issue", () => {
  expect(shape(entriesOf(nested, "alice"))).toEqual(["ask-1: ask-2, comment-mine", "message-mine"]);
});

test("a reader the page has not named yet begins no thread of the list", () => {
  expect(shape(entriesOf(mine, undefined))).toEqual([]);
});

// The reader is told from the login as the server holds it, whatever its case
// (`refs/actor.ts`'s `isViewer`).
test("a thread the reader began is theirs whatever the case of their login", () => {
  expect(shape(entriesOf(mine, "Alice"))).toEqual(["comment-mine"]);
});

// A node drawn under a second parent is the same node: its copy, and the branch under the copy,
// are neither listed nor counted again.
test("a transcluded copy and the branch under it are listed and counted once", () => {
  const [entry] = entriesOf(copied, "alice");
  expect(shape(entry === undefined ? [] : [entry])).toEqual(["ask-1: ask-under"]);
  expect(entry?.marks.for_review).toBe(1);
});

// R14, the 1440 px picture: each entry's marks count what its own branch holds - its
// statements, its decisions waiting for the reader's review, its child issues and its statements
// a check failed - and a node counts once, on the nearest entry above it.
test("each entry counts what its own branch holds, and a nested entry's branch is its own", () => {
  const marks = (entries: readonly ContentsEntry[]): Record<string, unknown> =>
    Object.fromEntries(
      entries.flatMap((entry) => [
        [entry.node.id, entry.marks],
        ...Object.entries(marks(entry.children)),
      ])
    );
  expect(marks(entriesOf(counted, "alice"))).toEqual({
    // What sits under the issue and under no entry is counted on none: the issue has no entry.
    "ask-1": { children: 0, failing: 1, for_review: 1, statements: 1 },
    "ask-2": { children: 0, failing: 0, for_review: 0, statements: 1 },
  });
});

// R2 and R14: a requirement of a document other than the spec - a plan's, under a question - is
// a block and nothing more, so the list counts no statement for it, as the filter row counts
// none (`isStatement`).
test("a requirement of another document is no statement an entry counts", () => {
  const root = node("CORE-1", "issue", [
    node("ask-1", "ask", [
      node("spec#b-r1", "requirement"),
      // The model marks no requirement of the plan a statement.
      node("plan-md#b-r9", "requirement", [], { statement: undefined }),
    ]),
  ]);
  expect(entriesOf(root, "alice")[0]?.marks.statements).toBe(1);
});

// R2: a words filter changes what the list draws, never what a thread produced. The view the
// filter leaves keeps the reader's message, whose words hold the filter's word, and drops the
// statement under it, which holds none; the list still reads the message as having produced it.
test("under a words filter a message the reader wrote that produced a node is an entry where only the message holds the words", () => {
  const root = node("CORE-1", "issue", [
    node(
      "message-mine",
      "message",
      [node("spec#b-r1", "requirement", [], { text: "The page draws the list." })],
      { author: alice, text: "Please add a quokka statement." }
    ),
  ]);
  const view = presetView(root, "conversation", "quokka").root;
  expect(
    view.children[0]?.children,
    "the filter's view keeps the statement that holds none of its words"
  ).toEqual([]);
  expect(shape(contentsOf(view, "alice", producingMessages(root)))).toEqual(["message-mine"]);
});

/** The list over `root`, its current mark on `current`, as the slot draws it. */
function listOf(
  root: TreeNode,
  current: string | undefined,
  onFocusBranch: (current: string | undefined) => void = () => {}
): ReactElement {
  return createElement(ContentsList, {
    current,
    focusBranch: false,
    lineNames: NO_NAMES,
    onFocusBranch,
    onGo: () => {},
    producing: producingMessages(root),
    root,
  });
}

// R9 and R14: the list is one tab stop, and that stop is always a drawn line. The reader's place
// is an entry under another, and the reader folds the one above it: the entry is drawn no more,
// so the tab stop goes to the nearest drawn entry above it rather than to no line at all, which
// Tab would skip the list for.
test("folding the entry above the one the reader is in leaves the tab stop on the folded entry", () => {
  const root = node("CORE-1", "issue", [node("ask-1", "ask", [node("ask-2", "ask")])]);
  const view = render(
    createElement(QueryClientProvider, { client: readerClient() }, listOf(root, "ask-2"))
  );
  const stops = () =>
    [...view.container.querySelectorAll<HTMLElement>('[role="treeitem"][tabindex="0"]')].map(
      (row) => row.dataset.contentsEntry
    );
  try {
    expect(stops()).toEqual(["ask-2"]);
    const parent = view.container.querySelector<HTMLElement>('[data-contents-entry="ask-1"]');
    if (parent === null) throw new Error("the list draws no entry for ask-1");
    act(() => within(parent).getByRole("button", { name: CONTROL_LABELS.fold }).click());
    expect(view.container.querySelector('[data-contents-entry="ask-2"]')).toBeNull();
    expect(stops()).toEqual(["ask-1"]);
  } finally {
    view.unmount();
  }
});

/** Hands the list's ask to `held`, as the page holds it for the outline. */
function Hands({
  held,
}: {
  held: { ask?: (id: string | undefined, focusBranch: boolean) => void };
}): ReactNode {
  held.ask = useAskOutline();
  return null;
}

// Design part 3.2: the current mark stands on the entry of the reader's place, whatever the list
// last took the outline to, and Focus branch draws that entry's branch. A place that names no
// entry the list holds - one the words filter left out - marks none.
test("the current mark stands on the entry of the reader's place, and Focus branch draws its branch", () => {
  const client = readerClient();
  const held: { ask?: (id: string | undefined, focusBranch: boolean) => void } = {};
  const branches: (string | undefined)[] = [];
  const page = (current: string | undefined) =>
    createElement(
      QueryClientProvider,
      { client },
      createElement(
        OutlineRequestProvider,
        null,
        createElement(Hands, { held }),
        listOf(nested, current, (marked) => branches.push(marked))
      )
    );
  const marked = (container: HTMLElement) =>
    [...container.querySelectorAll<HTMLElement>('[aria-selected="true"]')].map(
      (row) => row.dataset.contentsEntry
    );
  const view = render(page("comment-mine"));
  try {
    act(() => held.ask?.("ask-2", false));
    expect(marked(view.container), "the mark left the reader's place").toEqual(["comment-mine"]);
    act(() =>
      within(view.container).getByRole("button", { name: CONTROL_LABELS.focus_branch }).click()
    );
    expect(branches, "Focus branch did not draw the place's branch").toEqual(["comment-mine"]);
    view.rerender(page("reply-mine"));
    expect(marked(view.container), "a place that is no entry marked one").toEqual([]);
  } finally {
    view.unmount();
  }
});

// The list reads who is reading as the tree reads it, kept fresh by events and never read again
// by its age (`EVENT_FRESH`). Under the app's 30 s `staleTime` (`main.tsx`) a list drawn more than
// 30 s after whoami answered asked for it again, a request of the list's own.
test("a list drawn more than 30 s after whoami answered asks for it nothing", () => {
  const whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
  });
  client.setQueryData(
    whoAmIQuery().queryKey,
    { event_head: "0", kind: "user", login: "alice" },
    { updatedAt: Date.now() - 31_000 }
  );
  const view = render(
    createElement(
      QueryClientProvider,
      { client },
      createElement(ContentsList, {
        current: undefined,
        focusBranch: false,
        lineNames: NO_NAMES,
        onFocusBranch: () => {},
        onGo: () => {},
        producing: new Set<string>(),
        root: node("CORE-1", "issue", [node("ask-1", "ask")]),
      })
    )
  );
  try {
    expect(
      view.container.querySelector('[data-contents-entry="ask-1"]'),
      "the list drew no entry"
    ).not.toBeNull();
    expect(whoAmI, "the list asked for whoami again").not.toHaveBeenCalled();
  } finally {
    view.unmount();
    whoAmI.mockRestore();
  }
});

/** The words of a question the list draws five levels down. */
const DEEP_QUESTION = "Configuration drift between hosts is the question.";

/** A question five levels down, under a question at each level above it, holding a statement,
 *  so its entry carries one mark. */
const deep = node("CORE-1", "issue", [
  [4, 3, 2, 1, 0].reduce(
    (under, level) => node(`ask-${level}`, "ask", [under]),
    node("ask-5", "ask", [node("spec#b-r1", "requirement")], { text: DEEP_QUESTION })
  ),
]);

/** How wide the stubbed canvas draws each character of a run of words, at every size. */
const CHARACTER = 8;

/**
 * `element` drawn under a query client that holds the reader, as the list is drawn in a box
 * `width` px wide. The two reads of the browser's layout that the list makes (`useOneLineBox`)
 * and happy-dom does not answer are answered as a browser would: the list's own width - the box
 * `measured` says is the list's, the Contents tree unless another is named - and its words
 * measured on a canvas, `CHARACTER` px a character. A box is as tall as `heightOf` says, none
 * unless it is given.
 */
function drawMeasured(
  width: number,
  element: ReactElement,
  measured: (box: HTMLElement) => boolean = (box) => box.getAttribute("role") === "tree",
  heightOf: (box: HTMLElement) => number = () => 0
): { container: HTMLElement; unmount: () => void } {
  const canvas = spyOn(HTMLCanvasElement.prototype, "getContext").mockImplementation((() => ({
    font: "",
    measureText: (text: string) => ({ width: text.length * CHARACTER }),
  })) as unknown as HTMLCanvasElement["getContext"]);
  // On `HTMLElement.prototype`, where `IssueTree.test.tsx` spies the same method: a spy there
  // left behind as the prototype's own property would hide one made on `Element.prototype`.
  const box = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
    this: HTMLElement
  ) {
    return new DOMRect(0, 0, measured(this) ? width : 0, heightOf(this));
  });
  const restore = () => {
    canvas.mockRestore();
    box.mockRestore();
  };
  try {
    const client = readerClient();
    const view = render(createElement(QueryClientProvider, { client }, element));
    return {
      container: view.container,
      unmount: () => {
        view.unmount();
        restore();
      },
    };
  } catch (error) {
    restore();
    throw error;
  }
}

/** The list drawn over `root` in a box `width` px wide (`drawMeasured`), its entries' references
 *  named by `lineNames`, as the slot names them (`useIssueNames`), the Contents tree as tall as
 *  `heightOf` says. */
function drawList(
  root: TreeNode,
  width: number,
  lineNames: LineNames = NO_NAMES,
  heightOf?: (box: HTMLElement) => number
): { container: HTMLElement; unmount: () => void } {
  return drawMeasured(
    width,
    createElement(ContentsList, {
      current: undefined,
      focusBranch: false,
      lineNames,
      onFocusBranch: () => {},
      onGo: () => {},
      producing: producingMessages(root),
      root,
    }),
    undefined,
    heightOf
  );
}

// The architect's ruling 4 (INFRA-6968): an entry is one line at every width. Where an entry's
// row leaves its line less room than the line's first word, the line is cut at the room's end,
// on its one line still, and the entry's accessible name holds its whole first line. An entry
// whose line fits beside its parts draws it whole, once.
test("an entry whose row leaves its line no word end stays one line, its whole line in its name", () => {
  // 267 px: the question five levels down starts 84 px in, which leaves 171 px inside its indent
  // (the line's 4 px margins and 4 px right padding), and its fold mark, kind's mark and mark
  // with their gaps take 66 px of them, which leaves its line 104 px beside them (the pixel for
  // rounding kept), short of "Configuration…" (112 px): 12 characters and the ellipsis fit.
  const narrow = drawList(deep, 267);
  try {
    const row = narrow.container.querySelector<HTMLElement>('[data-contents-entry="ask-5"]');
    expect(row?.querySelector("[data-contents-line]")?.textContent).toBe("Configuratio…");
    expect(row?.textContent).toContain(DEEP_QUESTION);
    // The question at the top has room for its words beside its parts, in the same list.
    const top = narrow.container.querySelector<HTMLElement>('[data-contents-entry="ask-0"]');
    expect(top?.querySelector("[data-contents-line]")?.textContent).toBe("ask-0");
  } finally {
    narrow.unmount();
  }
  // 600 px leaves the deep question's whole line room beside its parts: drawn whole, once.
  const wide = drawList(deep, 600);
  try {
    const row = wide.container.querySelector<HTMLElement>('[data-contents-entry="ask-5"]');
    expect(row?.querySelector("[data-contents-line]")?.textContent).toBe(DEEP_QUESTION);
    expect(row?.textContent?.split(DEEP_QUESTION).length).toBe(2);
  } finally {
    wide.unmount();
  }
});

// Design part 4 (A1 by touch): an entry that holds others keeps its fold control, which by touch
// takes a row fold control's form - its 16 px mark in a 36 px box at the page's control height,
// with the 44 px hit area centred on it - in a fold column the list sets 16 px wide with a mouse
// and 36 px by touch, which an entry that holds no others keeps empty, so every entry's words
// start at one x, 20 px further in by touch. happy-dom reads no media query and lays nothing out,
// so the case reads the classes that give each, and hands the list the column's width by touch
// as a browser computes it from them, which each line is cut to.
test("by touch an entry's fold control is a 36 px box with its 44 px hit area, and each entry's words keep the room its fold column leaves", () => {
  const ownStyle = window.getComputedStyle;
  const style = spyOn(window, "getComputedStyle").mockImplementation(
    (element: Element, pseudo?: string | null) => {
      const computed = ownStyle.call(window, element, pseudo);
      if (element.getAttribute("role") !== "tree") return computed;
      return new Proxy(computed, {
        get: (target, key) =>
          key === "getPropertyValue"
            ? (name: string) =>
                name === FOLD_COLUMN_PROPERTY ? "36px" : target.getPropertyValue(name)
            : Reflect.get(target, key),
      });
    }
  );
  try {
    // 267 px, as with a mouse above: the deep question's line keeps the 104 px it has there less
    // the column's 20 more, 84 px, short of "Configurat…" (88 px): 9 characters and the ellipsis.
    const view = drawList(deep, 267);
    try {
      const tree = view.container.querySelector<HTMLElement>('[role="tree"]');
      for (const token of ["[--contents-fold:16px]", "any-pointer-coarse:[--contents-fold:36px]"]) {
        expect(tree?.classList.contains(token), `the list does not carry ${token}`).toBe(true);
      }
      const holder = view.container.querySelector<HTMLElement>('[data-contents-entry="ask-0"]');
      if (holder === null) throw new Error("the list draws no entry for ask-0");
      const fold = within(holder).getByRole("button", { name: CONTROL_LABELS.fold });
      for (const token of `w-(--contents-fold) ${pageControlHeight} ${pageControlHitArea}`.split(
        " "
      )) {
        expect(fold.classList.contains(token), `the fold control does not carry ${token}`).toBe(
          true
        );
      }
      const leaf = view.container.querySelector<HTMLElement>('[data-contents-entry="ask-5"]');
      expect(
        leaf?.querySelector("button"),
        "an entry that holds no others draws a control in its line"
      ).toBeNull();
      expect(
        [...(leaf?.children ?? [])].some(
          (part) => part.tagName === "SPAN" && part.classList.contains("w-(--contents-fold)")
        ),
        "an entry that holds no others keeps no fold column"
      ).toBe(true);
      expect(leaf?.querySelector("[data-contents-line]")?.textContent).toBe("Configura…");
    } finally {
      view.unmount();
    }
  } finally {
    style.mockRestore();
  }
});

/** The Contents tree's height at one mouse entry's 32 px a line. */
const ENTRY_HEIGHT = 32;

/** An issue whose conversation is `total` questions one after another, `ask-1` to
 *  `ask-<total>`, each an entry of the list. */
function manyQuestions(total: number): TreeNode {
  return node(
    "CORE-1",
    "issue",
    Array.from({ length: total }, (_unused, at) => node(`ask-${at + 1}`, "ask"))
  );
}

/** The ids of the list's entries in `container`, in the order the document holds them. */
function drawnEntries(container: HTMLElement): string[] {
  return [...container.querySelectorAll<HTMLElement>("[data-contents-entry]")].map(
    (entry) => entry.dataset.contentsEntry ?? ""
  );
}

/** The ids of `ask-1` to `ask-<count>`. */
function firstQuestions(count: number): string[] {
  return Array.from({ length: count }, (_unused, at) => `ask-${at + 1}`);
}

/** The list's entry for `id` in `container`. */
function entryOf(container: HTMLElement, id: string): HTMLElement {
  const entry = container.querySelector<HTMLElement>(`[data-contents-entry="${id}"]`);
  if (entry === null) throw new Error(`the list draws no entry for ${id}`);
  return entry;
}

/** Whether the list in `container` still has chunks of entries to come (`ROWS_PENDING`). */
function entriesPending(container: HTMLElement): boolean {
  return container.querySelector(ROWS_PENDING) !== null;
}

/** The id of the entry that holds the focus, or "". */
function focusedEntry(): string {
  return document.activeElement instanceof HTMLElement
    ? (document.activeElement.dataset.contentsEntry ?? "")
    : "";
}

// Each entry of the list is cut to its line on a canvas, and a conversation of 200 threads drew
// and cut every one in the page's first frame, most of them below the pane's foot. The list draws
// the entries that fill two screens in the commit that opens the page, as the list lays them
// out, and the rest after it in chunks, each in a task of its own, below the entries already
// drawn (`useRowChunks`).
test("the first drawing holds the entries that reach the second screen's foot, and the rest arrive in later tasks below them until every entry is drawn, none replaced", async () => {
  const total = 300;
  const view = drawList(
    manyQuestions(total),
    600,
    NO_NAMES,
    (box) => box.querySelectorAll("[data-contents-entry]").length * ENTRY_HEIGHT
  );
  const chunks: number[] = [];
  const watch = new MutationObserver((records) => {
    let added = 0;
    for (const record of records) {
      for (const inserted of record.addedNodes) {
        if (inserted instanceof Element) {
          added += inserted.querySelectorAll("[data-contents-entry]").length;
          if (inserted.matches("[data-contents-entry]")) added += 1;
        }
      }
    }
    if (added > 0) chunks.push(added);
  });
  try {
    const firstEntries = [...view.container.querySelectorAll<HTMLElement>("[data-contents-entry]")];
    const first = firstEntries.length;
    expect(
      first,
      "the first drawing drew as many entries as the least height of a row allows"
    ).toBeLessThan(firstRowCount(window.innerHeight));
    expect(
      first * ENTRY_HEIGHT,
      "the first drawing ended short of the second screen's foot"
    ).toBeGreaterThanOrEqual(2 * window.innerHeight);
    expect(
      (first - CHUNK_ROWS) * ENTRY_HEIGHT,
      "the first drawing drew a chunk of entries more than it needed to reach the second screen's foot"
    ).toBeLessThan(2 * window.innerHeight);
    expect(
      drawnEntries(view.container),
      "the first drawing drew other entries than the first"
    ).toEqual(firstQuestions(first));
    expect(entriesPending(view.container), "the list did not say entries were still to come").toBe(
      true
    );
    watch.observe(view.container, { childList: true, subtree: true });
    await waitFor(() => expect(drawnEntries(view.container)).toHaveLength(total));
    await waitFor(() => expect(entriesPending(view.container)).toBe(false));
    const all = [...view.container.querySelectorAll<HTMLElement>("[data-contents-entry]")];
    expect(
      all.map((entry) => entry.dataset.contentsEntry),
      "the entries are not every question, in order"
    ).toEqual(firstQuestions(total));
    expect(
      firstEntries.every((entry, at) => entry === all[at]),
      "a chunk drew an element of an earlier entry anew"
    ).toBe(true);
    expect(chunks.length, "the rest of the entries arrived in the one task").toBeGreaterThanOrEqual(
      2
    );
    expect(Math.max(...chunks), "a chunk drew more entries than a short task").toBeLessThanOrEqual(
      CHUNK_ROWS
    );
    expect(
      chunks.reduce((sum, size) => sum + size, 0),
      "the chunks did not draw the rest of the entries"
    ).toBe(total - first);
  } finally {
    watch.disconnect();
    view.unmount();
  }
});

// A line is cut where its entry is first drawn and kept: a chunk cuts the lines of the entries it
// adds, and not again those of the entries drawn before it.
test("every entry's line is cut once while the chunks arrive", async () => {
  const total = 300;
  const cuts = spyOn(oneLine, "oneLineCut");
  const view = drawList(manyQuestions(total), 600);
  try {
    await waitFor(() => expect(entriesPending(view.container)).toBe(false));
    expect(drawnEntries(view.container)).toHaveLength(total);
    expect(
      cuts.mock.calls.length,
      "the lines were cut a number of times other than once each"
    ).toBe(total);
  } finally {
    view.unmount();
    cuts.mockRestore();
  }
});

// The entry of the reader's place is the one the scroller opens at and keeps in view, and the tab
// stop is the one the focus goes to: both are drawn in the first drawing, with every entry before
// them, so each finds its line there.
test("the entry of the reader's place far down is drawn in the first drawing, with every entry before it, marked and holding the tab stop", async () => {
  const total = 300;
  const view = render(
    createElement(
      QueryClientProvider,
      { client: readerClient() },
      listOf(manyQuestions(total), "ask-150")
    )
  );
  try {
    expect(
      drawnEntries(view.container),
      "the first drawing drew other entries than the ones up to the reader's place"
    ).toEqual(firstQuestions(150));
    expect(entryOf(view.container, "ask-150").getAttribute("aria-selected")).toBe("true");
    expect(
      entryOf(view.container, "ask-150").tabIndex,
      "the place does not hold the tab stop"
    ).toBe(0);
    expect(entriesPending(view.container), "the entries after the place came at once").toBe(true);
    await waitFor(() => expect(entriesPending(view.container)).toBe(false));
    expect(drawnEntries(view.container)).toEqual(firstQuestions(total));
  } finally {
    view.unmount();
  }
});

// A key that goes to the last entry draws every entry at once, in the key, and focuses that entry:
// the last entry drawn so far is not the last of the list.
test("End draws every entry at once and focuses the last", async () => {
  const user = userEvent.setup();
  const total = 300;
  const view = render(
    createElement(
      QueryClientProvider,
      { client: readerClient() },
      listOf(manyQuestions(total), undefined)
    )
  );
  try {
    act(() => entryOf(view.container, "ask-1").focus());
    expect(
      drawnEntries(view.container).length,
      "every entry was drawn before the key: nothing came in chunks"
    ).toBeLessThan(total);
    await user.keyboard("{End}");
    expect(drawnEntries(view.container), "End did not draw every entry before it moved").toEqual(
      firstQuestions(total)
    );
    expect(focusedEntry(), "End did not focus the last entry").toBe(`ask-${total}`);
    expect(
      entriesPending(view.container),
      "entries were still to come after End drew them all"
    ).toBe(false);
  } finally {
    view.unmount();
  }
});

// A key that steps to the entry after the last one drawn draws that entry first.
test("ArrowDown on the last entry drawn so far moves to the entry after it", async () => {
  const user = userEvent.setup();
  const total = 300;
  const view = render(
    createElement(
      QueryClientProvider,
      { client: readerClient() },
      listOf(manyQuestions(total), undefined)
    )
  );
  try {
    const drawn = drawnEntries(view.container).length;
    expect(drawn, "every entry was drawn before the key").toBeLessThan(total);
    act(() => entryOf(view.container, `ask-${drawn}`).focus());
    await user.keyboard("{ArrowDown}");
    expect(
      focusedEntry(),
      "ArrowDown from the last entry drawn did not go to the entry after it"
    ).toBe(`ask-${drawn + 1}`);
  } finally {
    view.unmount();
  }
});

/** Two lines of Spec's index, each saying its state by two counts before its words. */
const STATED_LINES: readonly IndexLine[] = [
  {
    href: "/long",
    id: "long",
    lead: "12",
    parts: [
      { key: "cannot_tell", words: "1 cannot tell" },
      { key: "no_result", words: "2 no result" },
    ],
    stated: true,
    target: "#long",
    words: "R12. The children are a part of the page that the reader reads last.",
  },
  {
    href: "/short",
    id: "short",
    lead: "5",
    parts: [
      { key: "cannot_tell", words: "1 cannot tell" },
      { key: "no_result", words: "2 no result" },
    ],
    stated: true,
    target: "#short",
    words: "R5. Short.",
  },
];

/** The index's lines drawn in a box `width` px wide, the line of `place` the reader's. */
function drawIndex(width: number, place?: string) {
  return drawMeasured(
    width,
    createElement(IndexSection, {
      heading: CONTROL_LABELS.index_spec,
      lineNames: NO_NAMES,
      lines: STATED_LINES,
      onChosen: () => {},
      place,
    }),
    (box) => box.parentElement?.getAttribute("data-contents-section") === "index"
  );
}

/** What a line of the index draws, in its order, and none of what it holds for its accessible
 *  name alone (`sr-only`). */
function drawnParts(container: HTMLElement, id: string): (string | null)[] {
  const entry = container.querySelector<HTMLElement>(`[data-index-entry="${id}"]`);
  return [...(entry?.children ?? [])]
    .filter((part) => !part.classList.contains("sr-only"))
    .map((part) => part.textContent);
}

// The architect's rulings 2 and 3 (INFRA-6968): an index line says its state before its first
// line. The number and each part stand whole, and the first line takes the room left, keeping at
// least a third of the line's room; where the parts do not fit beside that third, they give way
// from the end, an ellipsis after the last one drawn, and the line's accessible name keeps them
// all and its whole first line.
test("an index line's number and parts stand whole before its words, which keep a third of the line", () => {
  // 280 px, the pane at 1024 px, leaves a line 248 px inside its margins and padding: the second
  // part leaves neither line's words their third, so it gives way, and the long line's words
  // are cut at a word to the 101 px left.
  const narrow = drawIndex(280);
  try {
    expect(drawnParts(narrow.container, "long")).toEqual(["12", "1 cannot tell", "…", "R12. The…"]);
    expect(drawnParts(narrow.container, "short")).toEqual([
      "5",
      "1 cannot tell",
      "…",
      "R5. Short.",
    ]);
    const long = narrow.container.querySelector('[data-index-entry="long"]')?.textContent;
    expect(long).toContain("2 no result");
    expect(long).toContain("R12. The children are a part of the page that the reader reads last.");
  } finally {
    narrow.unmount();
  }
  // 600 px holds both parts beside a third and more of the line: the words cut at a word.
  const wide = drawIndex(600);
  try {
    expect(drawnParts(wide.container, "long")).toEqual([
      "12",
      "1 cannot tell",
      "2 no result",
      "R12. The children are a part of the page…",
    ]);
  } finally {
    wide.unmount();
  }
});

// The architect's ruling 1 (INFRA-6968): under a view with an index, the reader's place is the
// index line of the group at the top of the column, and at the view's top, where no group is,
// the index's first line; that one line carries the current mark.
test("the index line of the reader's place carries the current mark, the first at the view's top", () => {
  const marked = (place?: string) => {
    const view = drawIndex(600, place);
    try {
      return [
        ...view.container.querySelectorAll('[data-index-entry][aria-current="location"]'),
      ].map((entry) => entry.getAttribute("data-index-entry"));
    } finally {
      view.unmount();
    }
  };
  expect(marked()).toEqual(["long"]);
  expect(marked("short")).toEqual(["short"]);
});

// R2 and R3: an entry draws its node's first line by R1's one-line rule, which cuts a node's
// line from the first block of its words (`lineWordsRaw`, as the outline's row and the page's
// other one-line places read the first block). A thread the reader began with a short line of
// its own, then a paragraph, draws that line; the whole words join the two with one space into a
// line its author never wrote.
test("an entry draws its node's first block as its line, never its first two blocks run together", () => {
  const opened = node("CORE-1", "issue", [
    node("comment-mine", "comment", [], {
      author: { id: "alice", kind: "user" },
      text: "A short note\n\nThe identity block condenses at one width only.",
    }),
  ]);
  const view = drawList(opened, 600);
  try {
    const line = view.container.querySelector<HTMLElement>(
      '[data-contents-entry="comment-mine"] [data-contents-line]'
    );
    expect(line?.textContent, "the entry runs its first block into the next").not.toContain(
      "note The identity"
    );
    expect(line?.textContent).toBe("A short note");
  } finally {
    view.unmount();
  }
});

// R1, R14 and the tester's F20: an entry's line is cut with each reference it cites still
// unnamed and measured with each named. A statement's name opens with its label ("R1."), which
// ends no sentence of the line, and the row's width cuts the line at a word of the name, never
// inside one: each word of a name is a token of its own.
test("an entry that cites a labelled statement is cut before the name goes in, never inside a word of it", () => {
  const cited = "dispatch://CORE-1/spec#b-r1";
  const lineNames = lineNamesOf(KEY, { lines: new Map([[cited, "R1. Every node is whole"]]) });
  const opened = node("CORE-1", "issue", [
    node("ask-1", "ask", [], { text: `Should ${cited} stay as it is? Then more.` }),
  ]);
  // 600 px leaves the whole first sentence room: 45 characters, 360 px. 257 px leaves the line
  // 200 px beside the entry's other parts (16 px of margins, padding and inset, 40 of the 16 px
  // fold mark, the 16 px kind's mark and the gaps, the pixel for rounding): "Should R1. Every
  // node is whole…" (248 px) does not fit, and "Should R1. Every node is…" (200 px), cut at the
  // space between two of the name's words, does.
  for (const [width, drawn] of [
    [600, "Should R1. Every node is whole stay as it is?"],
    [257, "Should R1. Every node is…"],
  ] as const) {
    const view = drawList(opened, width, lineNames);
    try {
      const line = view.container.querySelector<HTMLElement>(
        '[data-contents-entry="ask-1"] [data-contents-line]'
      );
      expect(line?.textContent, `${width} px`).toBe(drawn);
    } finally {
      view.unmount();
    }
  }
});

// R8 and R14: an entry names a reference the page published no name for - another issue's
// comment it has not answered for, or answered is gone - as the words its author wrote, as the
// node's row in the outline draws it, and never as its short form ("OTHER-1 comment").
test("an entry draws a reference the page published no name for as written, never as its short form", () => {
  const gone = "dispatch://OTHER-1/comment/0f8e2c3a-6b1d-4e5f-9a7c-2d3e4f5a6b7c";
  const opened = node("CORE-1", "issue", [
    node("ask-1", "ask", [], { text: `Does ${gone} still hold? Then more.` }),
  ]);
  // 1000 px leaves the first sentence, 80 characters and 640 px, room beside the entry's parts.
  const view = drawList(opened, 1000);
  try {
    const line = view.container.querySelector<HTMLElement>(
      '[data-contents-entry="ask-1"] [data-contents-line]'
    );
    expect(line?.textContent).toBe(`Does ${gone} still hold?`);
    expect(line?.textContent).not.toContain("OTHER-1 comment");
  } finally {
    view.unmount();
  }
});

/** The Contents list over `root` as the slot draws it, its entries' references named by what the
 *  page published (`useIssueNames`). */
function PublishedContents({ root }: { root: TreeNode }): ReactNode {
  const lineNames = useIssueNames(KEY);
  return createElement(ContentsList, {
    current: undefined,
    focusBranch: false,
    lineNames,
    onFocusBranch: () => {},
    onGo: () => {},
    producing: producingMessages(root),
    root,
  });
}

// R1, R14 and R16: a Contents entry is a plain line, and names each reference its words cite
// from the same names the page published as the node's row in the outline names it, by the one
// rule (`rowReferenceNames`). A plain line holds no markup, so the entry writes an issue by its
// key alone, with no status mark and no title (`plainReferenceWords`), where the row draws the
// issue's status mark before its key, with its key, its status's words and its title its accessible
// name. Their words read alike.
test("a Contents entry writes a resolved issue by its key alone, as its outline row's words read after the mark", async () => {
  await warmMarkdownRenderer();
  const cited = "dispatch://CORE-7";
  const title = "The header draws the approval of each step";
  const text = `Does ${cited} still hold?`;
  const tree = displayTree(text);
  if (tree === undefined) throw new Error("the engine read no tree of the question's words");
  const root = node("CORE-1", "issue", [node("ask-1", "ask", [], { text, tree })]);
  const published = {
    ...publishedNames(new Map([[cited, title]])),
    statuses: new Map([[cited, "in_progress"]]),
  };
  // 1000 px leaves the entry's whole line room beside its parts, so the box cuts nothing.
  const view = drawMeasured(
    1000,
    createElement(
      MemoryRouter,
      null,
      createElement(
        NoTooltips,
        null,
        createElement(
          ReferenceNamesProvider,
          null,
          createElement(Publisher, { published }),
          createElement(PublishedReferenceNames, {
            // biome-ignore lint/correctness/noChildrenProp: the provider types `children` as a required prop, which createElement's positional children do not fill in a file that writes no JSX.
            children: createElement(
              Fragment,
              null,
              createElement(PublishedContents, { root }),
              createElement(
                "div",
                { "data-outline-row": "" },
                createElement(RowText, { markdown: text, tree })
              )
            ),
            published,
          })
        )
      )
    )
  );
  try {
    const drawn = "Does CORE-7 still hold?";
    const entry = () =>
      view.container.querySelector<HTMLElement>(
        '[data-contents-entry="ask-1"] [data-contents-line]'
      );
    const row = () => view.container.querySelector<HTMLElement>("[data-outline-row]");
    await waitFor(() => expect(entry()?.textContent, "the Contents entry").toBe(drawn));
    const link = await waitFor(() => {
      const found = row()?.querySelector(`a[data-row-reference="${cited}"]`);
      expect(found?.getAttribute("aria-label"), "the outline row's link").toBe(
        `CORE-7, In progress, ${title}`
      );
      return found;
    });
    expect(link?.querySelector("svg[data-status-glyph]"), "the row's status mark").not.toBeNull();
    expect(link?.textContent, "the outline row's link").toBe(" CORE-7");
    expect(row()?.textContent?.replace(/\s+/gu, " ").trim(), "the outline row").toBe(drawn);
    expect(entry()?.textContent, "the Contents entry writes the title").not.toContain(title);
    for (const [where, words] of [
      ["the Contents entry", entry()?.textContent],
      ["the outline row", row()?.textContent],
    ] as const) {
      expect(words, where).not.toContain("dispatch://");
    }
  } finally {
    view.unmount();
  }
});

// R1 and R14: an entry for a thread the reader began draws its comment's first line by the page's
// one sentence end, as the table of sentence ends (`SENTENCE_TABLE`) states it for a stored text:
// a comment that opens with a list draws its first item, whose marker markdown reads as no word.
test("an entry for a comment of each row of the sentence table draws the row's stored sentence", () => {
  const opened = node(
    "CORE-1",
    "issue",
    SENTENCE_TABLE.map((row) =>
      node(`comment-${row.id}`, "comment", [], { author: alice, text: row.text })
    )
  );
  // 1000 px leaves the longest first sentence of the table, 36 characters and 288 px, room
  // beside its entry's other parts, so the box cuts no line.
  const view = drawList(opened, 1000);
  try {
    for (const row of SENTENCE_TABLE) {
      const line = view.container.querySelector<HTMLElement>(
        `[data-contents-entry="comment-${row.id}"] [data-contents-line]`
      );
      expect(line?.textContent, row.id).toBe(row.stored);
    }
  } finally {
    view.unmount();
  }
});

/** `count` entries 44 px tall, the first `from` px down a scroller's content. */
function entriesFrom(from: number, count: number): ScrollerSpan[] {
  return Array.from({ length: count }, (_, at) => ({
    bottom: from + (at + 1) * 44,
    top: from + at * 44,
  }));
}

/** A sheet 800 px tall with a 44 px head and 40 px section headings: In short's section
 *  (`brief` px), then Contents' heading and 100 entries. */
function sheetWith(brief: number, current: number | undefined) {
  const list = 44 + brief;
  const entries = entriesFrom(list + 40, 100);
  return {
    current,
    entries,
    head: 44,
    heading: 40,
    line: 44,
    list,
    room: (entries.at(-1)?.bottom ?? 0) - 800,
    view: 800,
  };
}

// Design part 3.2, point 3: the pane and the sheet open at their top only where the entries a
// whole screen holds under its head and one heading, less one, stand on it with the current one
// among them; else at the list, its heading just under the head, where the current entry is in
// view there; else with the current entry in view, in the middle of what is left under the head
// and that heading.
test("the pane and the sheet open at their top only where the entries and the current one fit there", () => {
  // No In short (the sheet), the current entry on the first screen: the top.
  expect(openingScroll(sheetWith(0, 3))).toBe(0);
  // In short of 400 px leaves 7 entries on the first screen, fewer than the 15 the screen holds
  // less one: the list, its heading under the head.
  expect(openingScroll(sheetWith(400, undefined))).toBe(400);
  expect(openingScroll(sheetWith(400, 5))).toBe(400);
  // The current entry far down the list: in view, in the middle under the head and the heading.
  const far = sheetWith(400, 60);
  const scroll = openingScroll(far);
  const entry = far.entries[60];
  expect(entry !== undefined && entry.top >= scroll + 84 && entry.bottom <= scroll + 800).toBe(
    true
  );
  // At the list's end, the scroller's end: as far as it scrolls, the entry in view.
  const last = sheetWith(400, 99);
  expect(openingScroll(last)).toBe(last.room);
});

// Design part 3.2: the scroller keeps the marked entry in view, below the head and the heading
// stuck under it, and moves no further than that; an entry already in view moves nothing.
test("the scroller keeps the marked entry in view by the least scroll", () => {
  const view = 800;
  const cover = 84;
  expect(keptInView({ cover, entry: { bottom: 544, top: 500 }, scroll: 100, view })).toBe(100);
  expect(keptInView({ cover, entry: { bottom: 1044, top: 1000 }, scroll: 100, view })).toBe(244);
  expect(keptInView({ cover, entry: { bottom: 194, top: 150 }, scroll: 100, view })).toBe(66);
});

// Design part 3.3: a section the reader folds stays folded for the load, in a list drawn again -
// the sheet opened again, the pane standing again - until they open it.
test("Contents folded stays folded in a list drawn again, and opens again on a press", () => {
  const root = node("CORE-1", "issue", [node("ask-1", "ask")]);
  const client = readerClient();
  const draw = () =>
    render(createElement(QueryClientProvider, { client }, listOf(root, undefined)));
  const heading = (container: HTMLElement) =>
    within(container).getByRole("button", { name: CONTROL_LABELS.contents });
  const first = draw();
  try {
    act(() => heading(first.container).click());
    expect(heading(first.container).getAttribute("aria-expanded")).toBe("false");
  } finally {
    first.unmount();
  }
  const again = draw();
  try {
    expect(heading(again.container).getAttribute("aria-expanded")).toBe("false");
    expect(again.container.querySelector('[role="tree"]')?.hasAttribute("hidden")).toBe(true);
    act(() => heading(again.container).click());
    expect(heading(again.container).getAttribute("aria-expanded")).toBe("true");
  } finally {
    again.unmount();
  }
});

/** A `ResizeObserver` that reports nothing by itself: the test hands each one's callback the
 *  sizes the browser would report. */
class HeldResizeObserver {
  static readonly made: HeldResizeObserver[] = [];
  readonly targets: Element[] = [];
  /** Whether it still watches its targets: false once it is disconnected. */
  watching = true;
  constructor(readonly report: ResizeObserverCallback) {
    HeldResizeObserver.made.push(this);
  }
  disconnect(): void {
    this.watching = false;
  }
  observe(target: Element): void {
    this.targets.push(target);
  }
  unobserve(): void {}
}

// The list opens the scroller it stands in once, and places it again as a section above the list
// changes size (`useScrollerPlace`). A `ResizeObserver` reports each element it starts to watch
// once, at the size it has then, which the opening has just read: placed again for that report,
// the pane's content went up by the few pixels it overflowed by, a frame after its first, at
// 3840 by 2160 px - the room the pane's own height left it was read after the pane set that
// height. Only a section that has changed since the opening places the scroller again.
test("the scroller is placed once as the list opens, and again only when a section above the list changes size, not for the observer's first report of the sizes the opening read", () => {
  const writes: number[] = [];
  const ownTop = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "scrollTop");
  Object.defineProperty(HTMLElement.prototype, "scrollTop", {
    configurable: true,
    get: () => 0,
    set(this: HTMLElement, top: number) {
      if (this.hasAttribute("data-contents-scroller")) writes.push(top);
    },
  });
  const original = globalThis.ResizeObserver;
  globalThis.ResizeObserver = HeldResizeObserver as unknown as typeof ResizeObserver;
  HeldResizeObserver.made.length = 0;
  // In short, 150 px tall, stands above the list.
  const boxes = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
    this: HTMLElement
  ) {
    return this.matches('[data-testid="in-short"]')
      ? new DOMRect(0, 0, 300, 150)
      : new DOMRect(0, 0, 0, 0);
  });
  const root = node("CORE-1", "issue", [node("ask-1", "ask")]);
  const view = render(
    createElement(
      QueryClientProvider,
      { client: readerClient() },
      createElement(
        "div",
        { "data-contents-scroller": "" },
        createElement("section", { "data-testid": "in-short" }),
        listOf(root, undefined)
      )
    )
  );
  try {
    const inShort = view.container.querySelector('[data-testid="in-short"]');
    // The list's other observer, of its own box (`useOneLineBox`), watches no section above it.
    const observer = HeldResizeObserver.made.find(({ targets }) =>
      inShort === null ? false : targets.includes(inShort)
    );
    if (observer === undefined || inShort === null) throw new Error("the list watched no section");
    expect(writes, "the list did not place the scroller as it opened").toHaveLength(1);
    expect(observer.targets, "the list watched more than the sections above it").toEqual([inShort]);
    const report = (height: number) =>
      act(() =>
        observer.report(
          [
            {
              borderBoxSize: [{ blockSize: height, inlineSize: 300 }],
              contentRect: new DOMRect(0, 0, 300, height),
              target: inShort,
            } as unknown as ResizeObserverEntry,
          ],
          observer as unknown as ResizeObserver
        )
      );
    report(150);
    expect(
      writes,
      "the observer's first report of the size the opening read placed it again"
    ).toHaveLength(1);
    report(400);
    expect(writes, "a section that grew did not place the scroller again").toHaveLength(2);
    report(400);
    expect(writes, "a report of the size it already held placed it again").toHaveLength(2);
  } finally {
    view.unmount();
    boxes.mockRestore();
    globalThis.ResizeObserver = original;
    if (ownTop === undefined) Reflect.deleteProperty(HTMLElement.prototype, "scrollTop");
    else Object.defineProperty(HTMLElement.prototype, "scrollTop", ownTop);
  }
});

/** `children` in a Contents pane, shown first, then shown or hidden as `held.show` says, by the
 *  pane's own signal (`PaneShown`, `usePaneShownSignal`), as the pane is under a view that draws
 *  it and one that draws none. */
function InPane({
  children,
  held,
}: {
  readonly children?: ReactNode;
  readonly held: { show?: (shown: boolean) => void };
}): ReactElement {
  const [shown, setShown] = useState(true);
  held.show = setShown;
  const signal = usePaneShownSignal(shown);
  return createElement(PaneShown.Provider, { value: signal }, children);
}

// A pane hidden under a view that draws none stays in the document, its list with it
// (`contents-frame.tsx`), and the list does no work there (`PaneShown`): the hide draws none of it
// again, no chunk of entries comes (`useRowChunks`) and its reading of its own width watches
// nothing (`useOneLineBox`). Shown again, the reading watches the list again and the chunks go on
// from the entries it holds.
test("a list in a hidden pane is drawn nothing again by the hide, draws no chunk and watches no size, and shown again watches its box and draws the rest", async () => {
  const total = 300;
  const original = globalThis.ResizeObserver;
  globalThis.ResizeObserver = HeldResizeObserver as unknown as typeof ResizeObserver;
  HeldResizeObserver.made.length = 0;
  const held: { show?: (shown: boolean) => void } = {};
  const root = manyQuestions(total);
  const view = drawMeasured(
    600,
    createElement(InPane, { held }, listOf(root, undefined)),
    undefined,
    (box) => box.querySelectorAll("[data-contents-entry]").length * ENTRY_HEIGHT
  );
  // Each drawing of the list reads its box once.
  const drawings = spyOn(oneLine, "useOneLineBox");
  try {
    const tree = view.container.querySelector('[role="tree"]');
    if (tree === null) throw new Error("the list drew no tree");
    const watched = () =>
      HeldResizeObserver.made.some(
        (observer) => observer.watching && observer.targets.includes(tree)
      );
    expect(watched(), "the list in the shown pane does not watch its box").toBe(true);
    expect(entriesPending(view.container), "the list drew every entry at once").toBe(true);

    const drawnBefore = drawings.mock.calls.length;
    act(() => held.show?.(false));
    expect(drawings.mock.calls.length, "the pane's hide drew the list again").toBe(drawnBefore);
    const kept = [...view.container.querySelectorAll("[data-contents-entry]")];
    const drawn = drawnEntries(view.container);
    expect(watched(), "the list in the hidden pane still watches its box").toBe(false);
    // A chunk comes in a zero-delay task of its own: one scheduled before the pane hid would come
    // in these turns.
    await afterFrameAndTasks();
    expect(
      drawnEntries(view.container),
      "a chunk of entries came while the pane was hidden"
    ).toEqual(drawn);
    expect(
      entriesPending(view.container),
      "the hidden list says no entries are still to come"
    ).toBe(true);

    act(() => held.show?.(true));
    expect(watched(), "the list in the pane shown again does not watch its box").toBe(true);
    await waitFor(() => expect(drawnEntries(view.container)).toHaveLength(total));
    await waitFor(() => expect(entriesPending(view.container)).toBe(false));
    expect(
      kept.every((entry) => entry.isConnected),
      "the list shown again drew anew an entry it held while hidden"
    ).toBe(true);
  } finally {
    view.unmount();
    drawings.mockRestore();
    globalThis.ResizeObserver = original;
  }
});

// A pane's scroller keeps its scroll while the pane is hidden (`contents-frame.tsx`), so the list
// places it nothing then (`useScrollerPlace`), nor as the pane shows again at the place it last
// placed it for, where a placing would take the scroll the reader left. A place that moved while
// the pane was hidden is kept in view as the pane shows, as any move is.
test("a hidden pane's scroller is placed nothing, nor as the pane shows again at the same place, and shown again after its place moved it is placed once", () => {
  const writes: number[] = [];
  const ownTop = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "scrollTop");
  Object.defineProperty(HTMLElement.prototype, "scrollTop", {
    configurable: true,
    get: () => 0,
    set(this: HTMLElement, top: number) {
      if (this.hasAttribute("data-contents-scroller")) writes.push(top);
    },
  });
  const original = globalThis.ResizeObserver;
  globalThis.ResizeObserver = HeldResizeObserver as unknown as typeof ResizeObserver;
  const held: { show?: (shown: boolean) => void } = {};
  const root = node("CORE-1", "issue", [node("ask-1", "ask"), node("ask-2", "ask")]);
  const client = readerClient();
  const inPane = (current: string | undefined) =>
    createElement(
      QueryClientProvider,
      { client },
      createElement(
        InPane,
        { held },
        createElement("div", { "data-contents-scroller": "" }, listOf(root, current))
      )
    );
  const view = render(inPane(undefined));
  try {
    expect(writes, "the list did not place the scroller as it opened").toHaveLength(1);
    act(() => held.show?.(false));
    act(() => held.show?.(true));
    expect(
      writes,
      "the pane shown again at the place it was placed for was placed again, away from the reader's scroll"
    ).toHaveLength(1);
    act(() => held.show?.(false));
    view.rerender(inPane("ask-2"));
    expect(writes, "the hidden pane's scroller was placed as its place moved").toHaveLength(1);
    act(() => held.show?.(true));
    expect(
      writes,
      "the pane shown again was not placed once for the place that moved while it was hidden"
    ).toHaveLength(2);
  } finally {
    view.unmount();
    globalThis.ResizeObserver = original;
    if (ownTop === undefined) Reflect.deleteProperty(HTMLElement.prototype, "scrollTop");
    else Object.defineProperty(HTMLElement.prototype, "scrollTop", ownTop);
  }
});
