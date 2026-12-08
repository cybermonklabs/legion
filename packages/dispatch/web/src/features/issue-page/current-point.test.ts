import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import { createElement, type ReactNode, useState } from "react";

import { afterFrameAndTasks } from "../../__tests__/frames";
import type { Actor } from "../../api/types";
import {
  currentPath,
  entryAtOrBefore,
  type PointAim,
  type PointMark,
  placeOnScreen,
  pointMarks,
  useCurrentPoint,
  useWatchReaderPlace,
} from "./current-point";
import { FOOT_HEIGHT_PROPERTY, IDENTITY_HEIGHT_PROPERTY } from "./identity-block";
import type { TreeNode } from "./issue-tree";
import { type OutlineWriter, OutlineWriterProvider, useOutlineWriter } from "./outline-writer";
import type { NodeType } from "./page-words";
import { PaneShown, usePaneShownSignal } from "./pane-shown";
import { readerPlaceNode, useReaderPlaceEntry } from "./reader-place-node";
import { NOTHING_OPENED, type OpenedBranches, treeRows } from "./tree-fold";

/**
 * The conversation's current point: the node the reader's next turn answers, and the drawn rows
 * that carry its mark. Each tree is built by hand, as `issue-tree.ts` places nodes, and each set
 * of rows by the real fold (`treeRows`), so every trail a mark is matched by is the one the page
 * draws.
 */

const KEY = "CORE-1";
const BOB: Actor = { id: "bob", kind: "user" };

/** A statement of the issue's spec, by its node id. */
const STATEMENT = "spec#b-r1";

/** A check of the Verification document, which the transclusion cases draw under two
 *  requirements. */
const CHECK = "verification#b-c1";

/** A time on the issue's day, `minute` minutes past ten: every act below is made after the issue
 *  itself, at nine. */
function at(minute: number): string {
  return `2026-11-15T10:${String(minute).padStart(2, "0")}:00Z`;
}

function node(partial: Partial<TreeNode> & { id: string; type: NodeType }): TreeNode {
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

/** The issue's own node, made before every act under it. */
function issue(children: readonly TreeNode[]): TreeNode {
  return node({ at: "2026-11-15T09:00:00Z", children, id: KEY, type: "issue" });
}

/** Comment `id`, made at `made`, its replies under it. */
function comment(id: string, made: string, children: readonly TreeNode[] = []): TreeNode {
  return node({
    at: made,
    children,
    id,
    reference: `dispatch://${KEY}/comment/${id}`,
    type: "comment",
  });
}

/** Message `id`, sent at `made`. */
function message(id: string, made: string): TreeNode {
  return node({ at: made, id, reference: `dispatch://${KEY}/message/${id}`, type: "message" });
}

/** Question `id`, asked at `made`: open, and waiting on someone other than the reader unless
 *  `fields` says otherwise. */
function ask(id: string, made: string, fields: Partial<TreeNode> = {}): TreeNode {
  return node({
    at: made,
    id,
    question: true,
    reference: `dispatch://${KEY}/ask/${id}`,
    state: "open",
    type: "ask",
    ...fields,
  });
}

/** Question `id`, asked at `made`, open and waiting on the reader. */
function waitingAsk(id: string, made: string): TreeNode {
  return ask(id, made, { waiting: true });
}

/** The writer with no target set: the line writes a new comment on the issue. */
const NOTHING_AIMED: PointAim = { reply: null, statement: undefined };

/** The writer commenting on the statement whose row is `row`. */
function commentingOn(row: string): PointAim {
  return { ...NOTHING_AIMED, statement: { artifact: "spec", quote: "The page draws a box.", row } };
}

/** The writer replying to the entry `id` of kind `parentKind`, as a reply names it: by the
 *  entry's own id, and never by its row. */
function replyingTo(id: string, parentKind: "ask" | "comment" | "message"): PointAim {
  return { ...NOTHING_AIMED, reply: { actor: BOB, excerpt: "Earlier words", id, parentKind } };
}

/** Folds the branch of each of `ids` shut by hand. */
function closed(...ids: string[]): OpenedBranches {
  return { ...NOTHING_OPENED, closed: new Set(ids) };
}

/** The nodes `path` runs through, each found among its parent's children by its id, which no
 *  two children of one parent share. */
function nodesOn(root: TreeNode, path: readonly string[]): TreeNode[] {
  const found = [root];
  for (const id of path.slice(1)) {
    const below = found.at(-1)?.children.find((child) => child.id === id);
    if (below === undefined) throw new Error(`the tree holds no ${id} under ${found.at(-1)?.id}`);
    found.push(below);
  }
  return found;
}

/** An outline holding one of each target: a message and a comment that share the id `t2`, each
 *  drawn as a node of its own id, an open question, a statement, and, newest of all, a comment
 *  elsewhere, which is the point while nothing is aimed. */
function targets(): TreeNode {
  return issue([
    node({ at: at(1), id: "turn-m", reference: `dispatch://${KEY}/message/t2`, type: "message" }),
    comment("c1", at(2), [
      node({ at: at(3), id: "turn-c", reference: `dispatch://${KEY}/comment/t2`, type: "comment" }),
    ]),
    ask("a1", at(4)),
    node({ id: STATEMENT, statement: true, type: "requirement" }),
    comment("c9", at(9)),
  ]);
}

// While the reader has aimed the line, what it is aimed at is the point, over anything newer: a
// statement it comments on by the statement's row, and an entry it replies to by the entry's own
// id and kind, read from each row's reference.
test("the line's target is the point, a reply's found through its row's reference", () => {
  const root = targets();
  expect(currentPath(root, NOTHING_AIMED)).toEqual([KEY, "c9"]);
  expect(currentPath(root, commentingOn(STATEMENT))).toEqual([KEY, STATEMENT]);
  expect(currentPath(root, replyingTo("t2", "comment"))).toEqual([KEY, "c1", "turn-c"]);
  expect(currentPath(root, replyingTo("t2", "message"))).toEqual([KEY, "turn-m"]);
  expect(currentPath(root, replyingTo("a1", "ask"))).toEqual([KEY, "a1"]);
});

// A target the tree does not hold marks nothing, rather than a node the reader did not aim at.
test("a target the tree does not hold is no point, though a question waits on the reader", () => {
  const root = issue([waitingAsk("a1", at(1)), comment("c9", at(9))]);
  expect(currentPath(root, replyingTo("gone", "ask"))).toBeUndefined();
  expect(currentPath(root, commentingOn("spec#b-gone"))).toBeUndefined();
  expect(currentPath(root, replyingTo("gone", "comment"))).toBeUndefined();
});

test("once the target ends, the point is the question that waits on the reader", () => {
  const root = issue([comment("c1", at(1)), waitingAsk("a1", at(2)), comment("c9", at(9))]);
  expect(currentPath(root, replyingTo("c1", "comment"))).toEqual([KEY, "c1"]);
  // A writer whose reply and other targets have all ended.
  expect(currentPath(root, NOTHING_AIMED)).toEqual([KEY, "a1"]);
});

// The question the page opens on: the first in reading order that waits on the reader, at any
// depth. A question waiting on someone else is no turn of the reader's, and a decision waiting
// for their review is no question.
test("a question waiting on the reader outranks a newer act; one waiting on another does not", () => {
  const review = node({ at: at(0), id: "decision-1", type: "decision", waiting: true });
  const waits = issue([
    review,
    comment("c1", at(1), [waitingAsk("a1", at(2))]),
    waitingAsk("a2", at(3)),
    comment("c9", at(9)),
  ]);
  expect(currentPath(waits, NOTHING_AIMED)).toEqual([KEY, "c1", "a1"]);
  const theirs = issue([review, comment("c1", at(1), [ask("a1", at(2))]), comment("c9", at(9))]);
  expect(currentPath(theirs, NOTHING_AIMED)).toEqual([KEY, "c9"]);
});

/** The issue before a newer act: an answered question, a message, a check's result and a
 *  comment whose reply, at :10, is the newest act. `first` comes before all of them in reading
 *  order, so what moves the point to it is its time and not its place. */
function acts(answered: string, ...first: TreeNode[]): TreeNode {
  return issue([
    ...first,
    ask("a1", at(2), {
      answer: { at: answered, by: BOB, selected: ["Yes"], text: "" },
      question: false,
      state: "answered",
    }),
    message("m1", at(4)),
    node({ children: [node({ at: at(5), id: "r1", type: "result" })], id: CHECK, type: "check" }),
    comment("c1", at(1), [comment("c2", at(10))]),
  ]);
}

test("with nothing aimed and no question waiting, the newest act is the point", () => {
  expect(currentPath(acts(at(3)), NOTHING_AIMED)).toEqual([KEY, "c1", "c2"]);
});

test.each([
  ["comment", acts(at(3), comment("c3", at(11))), [KEY, "c3"]],
  ["message", acts(at(3), message("m2", at(11))), [KEY, "m2"]],
  ["question asked", acts(at(3), ask("a2", at(11))), [KEY, "a2"]],
  // The answer to the older question is an act on that question's node.
  ["answer", acts(at(11)), [KEY, "a1"]],
])("a later %s decides the point", (_kind, root, path) => {
  expect(currentPath(root, NOTHING_AIMED)).toEqual(path);
});

// A check's result and a decision's last change are no turn of the conversation: either, made
// after every act, leaves the point on the newest act.
test.each([
  [
    "result",
    acts(
      at(3),
      node({
        children: [node({ at: at(11), id: "r2", type: "result" })],
        id: "verification#b-c2",
        type: "check",
      })
    ),
  ],
  ["decision changed", acts(at(3), node({ at: at(11), id: "d1", type: "decision" }))],
])("a later %s is no act, and leaves the point where it was", (_kind, root) => {
  expect(currentPath(root, NOTHING_AIMED)).toEqual([KEY, "c1", "c2"]);
});

test("a new act landing moves the point to it", () => {
  const thread = (replies: readonly TreeNode[]) =>
    issue([comment("c1", at(1), [comment("c2", at(2), replies)]), comment("c3", at(3))]);
  expect(currentPath(thread([]), NOTHING_AIMED)).toEqual([KEY, "c3"]);
  expect(currentPath(thread([comment("c4", at(4))]), NOTHING_AIMED)).toEqual([
    KEY,
    "c1",
    "c2",
    "c4",
  ]);
});

// One instant, written two ways: the times are compared as instants and not as text, and the
// node drawn lower wins the tie whichever of the two spellings it carries.
test("a tie goes to the node later in reading order", () => {
  const whole = "2026-11-15T10:05:00Z";
  const fraction = "2026-11-15T10:05:00.000Z";
  const tied = issue([comment("c1", whole, [comment("c2", at(4))]), comment("c3", fraction)]);
  expect(currentPath(tied, NOTHING_AIMED)).toEqual([KEY, "c3"]);
  const swapped = issue([comment("c3", fraction), comment("c1", whole, [comment("c2", at(4))])]);
  expect(currentPath(swapped, NOTHING_AIMED)).toEqual([KEY, "c1"]);
});

/** A check drawn under two requirements, `spec#b-r1` first in reading order and `spec#b-r2`
 *  after it, holding `under`: transcluded under the first where `copyFirst`, else under the
 *  second. The branch under the transcluded placement repeats the edited one's nodes, each of
 *  them no transclusion of its own, as `issue-tree.ts` builds it. */
function placedTwice(copyFirst: boolean, under: readonly TreeNode[]): TreeNode {
  const requirement = (id: string, transcluded: boolean) =>
    node({
      children: [node({ children: under, id: CHECK, transcluded, type: "check" })],
      id,
      type: "requirement",
    });
  return issue([requirement("spec#b-r1", copyFirst), requirement("spec#b-r2", !copyFirst)]);
}

// A node placed twice is the point at its edited placement, whichever placement comes first and
// whichever rule found it: a target, the waiting question, the newest act.
test("a node placed twice is the point at its edited placement, through no transclusion", () => {
  const newest = [comment("c9", at(9))];
  const copyFirst = placedTwice(true, newest);
  const edited = [KEY, "spec#b-r2", CHECK, "c9"];
  expect(currentPath(copyFirst, NOTHING_AIMED)).toEqual(edited);
  expect(currentPath(copyFirst, replyingTo("c9", "comment"))).toEqual(edited);
  expect(nodesOn(copyFirst, edited).some((one) => one.transcluded)).toBe(false);
  const waiting = placedTwice(true, [waitingAsk("a1", at(1))]);
  expect(currentPath(waiting, NOTHING_AIMED)).toEqual([KEY, "spec#b-r2", CHECK, "a1"]);
  const copyLast = placedTwice(false, newest);
  const editedFirst = [KEY, "spec#b-r1", CHECK, "c9"];
  expect(currentPath(copyLast, NOTHING_AIMED)).toEqual(editedFirst);
  expect(nodesOn(copyLast, editedFirst).some((one) => one.transcluded)).toBe(false);
});

/** A question waiting on the reader two replies deep, under a comment newer than any of it. */
function deepQuestion(): TreeNode {
  return issue([
    comment("c1", at(1), [comment("c2", at(2), [waitingAsk("a1", at(3))])]),
    comment("c5", at(5)),
  ]);
}

test("no point marks no row", () => {
  const rows = treeRows(deepQuestion());
  expect(pointMarks(rows, undefined).size).toBe(0);
});

// The point's own row drawn, it alone carries the mark, with or without the issue's row, which
// the page draws none of (`IssueTree.tsx`).
test("the point's own row is marked here, and no other row is marked", () => {
  const root = deepQuestion();
  const path = currentPath(root, NOTHING_AIMED);
  const rows = treeRows(root);
  const here: Readonly<Record<string, PointMark>> = { "CORE-1>c1>c2>a1": "here" };
  expect(Object.fromEntries(pointMarks(rows, path))).toEqual(here);
  expect(Object.fromEntries(pointMarks(rows.slice(1), path))).toEqual(here);
});

// The point folded away, each drawn row above it on its path is marked, down to the row folded
// shut over it.
test("with the point folded away, each drawn row on its path is marked path", () => {
  const root = deepQuestion();
  const path = currentPath(root, NOTHING_AIMED);
  const rows = treeRows(root, closed("c2"));
  expect(Object.fromEntries(pointMarks(rows, path))).toEqual({
    "CORE-1": "path",
    "CORE-1>c1": "path",
    "CORE-1>c1>c2": "path",
  });
  expect(Object.fromEntries(pointMarks(rows.slice(1), path))).toEqual({
    "CORE-1>c1": "path",
    "CORE-1>c1>c2": "path",
  });
  expect(Object.fromEntries(pointMarks(treeRows(root, closed("c1")), path))).toEqual({
    "CORE-1": "path",
    "CORE-1>c1": "path",
  });
});

// Zoomed into a node, the rows start at that node and their trails start at the issue, as the
// page draws them (`IssueTree.tsx`'s `rootedAbove`), so a mark is matched by its trail and never
// by a row's level or place in the list.
test("the rows of a zoomed outline are marked by their trails", () => {
  const root = deepQuestion();
  const path = currentPath(root, NOTHING_AIMED);
  const [zoom] = root.children;
  if (zoom === undefined) throw new Error("the issue holds no comment to zoom into");
  const zoomed = (opened: OpenedBranches) => treeRows(zoom, opened, [KEY]);
  expect(Object.fromEntries(pointMarks(zoomed(NOTHING_OPENED), path))).toEqual({
    "CORE-1>c1>c2>a1": "here",
  });
  expect(Object.fromEntries(pointMarks(zoomed(closed("c2")), path))).toEqual({
    "CORE-1>c1": "path",
    "CORE-1>c1>c2": "path",
  });
});

// The rows of a transcluded placement carry the same node ids as the edited one's, and a mark is
// on the edited placement's rows alone, folded or not.
test("a transcluded placement's rows are never marked", () => {
  const root = placedTwice(true, [waitingAsk("a1", at(1))]);
  const path = currentPath(root, NOTHING_AIMED);
  const open = treeRows(root);
  expect(open.filter((row) => row.node.id === "a1")).toHaveLength(2);
  expect(Object.fromEntries(pointMarks(open, path))).toEqual({
    [`CORE-1>spec#b-r2>${CHECK}>a1`]: "here",
  });
  const folded = treeRows(root, closed(CHECK));
  expect(folded.filter((row) => row.node.id === CHECK)).toHaveLength(2);
  expect(Object.fromEntries(pointMarks(folded, path))).toEqual({
    "CORE-1": "path",
    "CORE-1>spec#b-r2": "path",
    [`CORE-1>spec#b-r2>${CHECK}`]: "path",
  });
});

/** The page's writer and the point it holds over `root`, every read the writer makes answered
 *  before it mounts, so nothing asks the network (`statement-target.test.tsx`). */
function renderPoint(root: TreeNode) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  for (const read of ["asks", "comments", "issue-messages"]) client.setQueryData([read, KEY], []);
  client.setQueryData(["agents"], []);
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(
      QueryClientProvider,
      { client },
      createElement(OutlineWriterProvider, { children, issueKey: KEY, openAsks: [] })
    );
  const view = renderHook(() => ({ point: useCurrentPoint(root), writer: useOutlineWriter() }), {
    wrapper,
  });
  const writer = (): OutlineWriter => {
    const held = view.result.current.writer;
    if (held === undefined) throw new Error("the page holds no writer");
    return held;
  };
  return { view, writer };
}

// The hook reads the writer's two targets and nothing else it holds: an answer the writer holds
// aims nothing (`OutlineWriter.answer`), and a kind switched while the line replies
// leaves the point as it was, the same path and not merely an equal one.
test("the page's point follows the writer's targets and nothing else the writer holds", () => {
  const question = ask("a1", at(1));
  const { view, writer } = renderPoint(issue([question, comment("c9", at(9))]));
  try {
    expect(view.result.current.point).toEqual([KEY, "c9"]);
    act(() => writer().answerNode(question));
    expect(writer().answer?.askId).toBe("a1");
    expect(view.result.current.point).toEqual([KEY, "c9"]);
    act(() => writer().replyTo({ author: BOB, id: "a1", kind: "ask", text: "a1" }));
    expect(view.result.current.point).toEqual([KEY, "a1"]);
    const aimed = view.result.current.point;
    act(() => writer().setKind("ask"));
    expect(writer().kind).toBe("ask");
    expect(view.result.current.point).toBe(aimed);
    act(() => writer().clear());
    expect(view.result.current.point).toEqual([KEY, "c9"]);
  } finally {
    view.unmount();
  }
});

// Design part 3.2: the current mark stands on the nearest Contents entry at or before the row at
// the column's top, in the outline's order: an entry marks itself, a node under no entry of its
// own - a statement, a check, a reply - marks the entry before it, a node before the first entry
// marks none, and a transcluded copy is read at its own place.
test("the reader's place marks the nearest entry at or before its row, in the outline's order", () => {
  const root = issue([
    node({ id: STATEMENT, statement: true, type: "requirement" }),
    comment("c1", at(1), [comment("c1-reply", at(2))]),
    node({ id: "a1", type: "ask" }),
    node({
      children: [node({ id: CHECK, state: "passed", type: "check" })],
      id: "s2",
      type: "requirement",
    }),
    node({ id: "c1", transcluded: true, type: "comment" }),
  ]);
  const entries = new Set(["c1", "a1"]);
  expect(
    [STATEMENT, "c1", "c1-reply", "a1", CHECK, "unknown", undefined].map((id) =>
      entryAtOrBefore(root, entries, id)
    )
  ).toEqual([undefined, "c1", "c1", "a1", "a1", undefined, undefined]);
});

// Design parts 3.2 and 5.1 and row A17: the reader's place is the row at the column's top, at the
// page's end as anywhere, so the current mark says what the heading line names there; and the
// row the address names while it is on the screen, wherever the landing placed it.
test("the reader's place is the top row, at the page's end too, and the address's while shown", () => {
  const shown = ["r1", "r2", "r3"];
  expect(placeOnScreen({ addressed: undefined, shown })).toBe("r1");
  expect(placeOnScreen({ addressed: "r2", shown })).toBe("r2");
  expect(placeOnScreen({ addressed: "r9", shown })).toBe("r1");
  expect(placeOnScreen({ addressed: undefined, shown: [] })).toBeUndefined();
});

// The watch reads the band's and the box's heights as the rows of a long conversation first draw,
// and a computed style read there made the browser calculate the style of the whole page. Both
// heights stand on the document element's own style (`identity-block.ts`, `IssueComposer.tsx`),
// which holds what a computed read would answer.
test("the watch of the reader's place reads the band's and the box's heights from the document element's own style, and no computed style", () => {
  const root = document.documentElement;
  root.style.setProperty(IDENTITY_HEIGHT_PROPERTY, "56px");
  root.style.setProperty(FOOT_HEIGHT_PROPERTY, "80px");
  const page = document.createElement("div");
  page.setAttribute("data-issue-page", "");
  document.body.append(page);
  const margins: (string | undefined)[] = [];
  const original = globalThis.IntersectionObserver;
  globalThis.IntersectionObserver = class {
    constructor(_report: IntersectionObserverCallback, options?: IntersectionObserverInit) {
      margins.push(options?.rootMargin);
    }
    disconnect(): void {}
    observe(): void {}
    takeRecords(): IntersectionObserverEntry[] {
      return [];
    }
    unobserve(): void {}
  } as unknown as typeof IntersectionObserver;
  const styles = spyOn(window, "getComputedStyle");
  try {
    const watch = renderHook(() => useWatchReaderPlace(undefined));
    expect(margins, "the watch's observer took no margin from the published heights").toEqual([
      "-56px 0px -80px 0px",
    ]);
    expect(
      styles.mock.calls.filter(([element]) => element === root),
      "the watch read the document element's computed style"
    ).toHaveLength(0);
    watch.unmount();
  } finally {
    styles.mockRestore();
    globalThis.IntersectionObserver = original;
    page.remove();
    root.style.removeProperty(IDENTITY_HEIGHT_PROPERTY);
    root.style.removeProperty(FOOT_HEIGHT_PROPERTY);
  }
});

/** The observer the watch makes, which answers only when the test says: `report` hands its
 *  callback the rows on the screen, as the browser does a frame after it first sees them. It
 *  keeps the rows it was given to watch, and whether it still watches them. */
class HeldIntersectionObserver {
  static latest: HeldIntersectionObserver | undefined;
  readonly observed: Element[] = [];
  watching = true;
  constructor(readonly callback: IntersectionObserverCallback) {
    HeldIntersectionObserver.latest = this;
  }
  disconnect(): void {
    this.watching = false;
  }
  observe(target: Element): void {
    this.observed.push(target);
  }
  report(...onScreen: Element[]): void {
    this.callback(
      onScreen.map((target) => ({ isIntersecting: true, target }) as IntersectionObserverEntry),
      this as unknown as IntersectionObserver
    );
  }
  takeRecords(): IntersectionObserverEntry[] {
    return [];
  }
  unobserve(): void {}
}

/** The column's rows `r1` and `r2` after a row of the Contents pane, which is no row of the
 *  column, so it is no row the place is read from. */
const ROWS =
  '<aside data-testid="issue-contents"><div data-node-row data-node-id="in-pane"></div></aside>' +
  '<div data-node-row data-node-id="r1"></div><div data-node-row data-node-id="r2"></div>';

// The observer of the rows answers a frame after it first sees them, and a long conversation's
// frame took 133 to 150 ms, so the pane's mark of the reader's place drew a frame after the rows.
// Where the reader stands at the page's top, the column's first row is the row at its top, so it
// is the place from the commit in which the caller says so, before the observer has answered;
// once it answers, the rows it says are on the screen are.
test("at the page's top the column's first row is the reader's place from the commit that draws the rows, until the observer answers", async () => {
  const original = globalThis.IntersectionObserver;
  globalThis.IntersectionObserver =
    HeldIntersectionObserver as unknown as typeof IntersectionObserver;
  const page = document.createElement("div");
  page.setAttribute("data-issue-page", "");
  document.body.append(page);
  const watch = renderHook(
    ({ atTop }) => {
      useWatchReaderPlace(undefined, atTop);
    },
    { initialProps: { atTop: false } }
  );
  try {
    // The rows draw: the commit in which the caller says the reader is at the top.
    page.innerHTML = ROWS;
    expect(
      readerPlaceNode(),
      "the place was a row before the caller said the page was at its top"
    ).toBeUndefined();
    watch.rerender({ atTop: true });
    expect(
      readerPlaceNode(),
      "the place was not the column's first row in the commit that drew the rows"
    ).toBe("r1");

    // A frame on, the watch has found the rows, and the observer says the second is on the screen.
    await afterFrameAndTasks();
    expect(readerPlaceNode(), "the watch's pass over the rows took the place away").toBe("r1");
    const row = page.querySelector('[data-node-id="r2"]');
    if (row === null) throw new Error("the page holds no second row");
    act(() => HeldIntersectionObserver.latest?.report(row));
    expect(readerPlaceNode(), "the observer's answer did not replace the first row").toBe("r2");
  } finally {
    watch.unmount();
    page.remove();
    globalThis.IntersectionObserver = original;
  }
});

// A page that lands the reader elsewhere than its top - at a row the address names, or at the row
// their history entry recorded - has no first row for their place before the observer answers.
test("a reader the page lands on a row has no place before the observer answers, not the column's first row", () => {
  const original = globalThis.IntersectionObserver;
  globalThis.IntersectionObserver =
    HeldIntersectionObserver as unknown as typeof IntersectionObserver;
  const page = document.createElement("div");
  page.setAttribute("data-issue-page", "");
  document.body.append(page);
  page.innerHTML = ROWS;
  try {
    const named = renderHook(() => useWatchReaderPlace("r2", true));
    expect(
      readerPlaceNode(),
      "an address that names a row left the first row the place"
    ).toBeUndefined();
    named.unmount();
    const landed = renderHook(() => useWatchReaderPlace(undefined, false));
    expect(
      readerPlaceNode(),
      "a page that lands the reader elsewhere left the first row the place"
    ).toBeUndefined();
    landed.unmount();
  } finally {
    page.remove();
    globalThis.IntersectionObserver = original;
  }
});

// Only the commit in which the caller says the reader is at the top seeds the place. A view turned
// on later draws its rows with the reader down the page, and its first row is no row at the
// column's top: the place is the observer's.
test("a view turned on after the first frame takes its place from the observer, not from its first row", async () => {
  const original = globalThis.IntersectionObserver;
  globalThis.IntersectionObserver =
    HeldIntersectionObserver as unknown as typeof IntersectionObserver;
  const page = document.createElement("div");
  page.setAttribute("data-issue-page", "");
  document.body.append(page);
  const watch = renderHook(() => useWatchReaderPlace(undefined, true));
  try {
    // The first frame drew no row: the view is turned on afterwards.
    page.innerHTML = ROWS;
    await afterFrameAndTasks();
    expect(
      readerPlaceNode(),
      "the first row of a view turned on later was the place before the observer answered"
    ).toBeUndefined();
    const row = page.querySelector('[data-node-id="r2"]');
    if (row === null) throw new Error("the page holds no second row");
    act(() => HeldIntersectionObserver.latest?.report(row));
    expect(readerPlaceNode(), "the observer's answer was not the place").toBe("r2");
  } finally {
    watch.unmount();
    page.remove();
    globalThis.IntersectionObserver = original;
  }
});

// Only a Contents list reads the reader's place, so under a view that draws none the view row's
// slot does not watch it (`slots/view-row.tsx`), and the Contents pane hidden under that view has
// no place computed for it: the watch makes no observer, hears no row drawn and holds no place.
// Watched again as a view that draws the list is turned on, it reads the place from a new
// observer, and seeds no first row: that view is one turned on after the first frame.
test("a watch paused under a view that draws no Contents list observes no row and holds no place, and watched again takes its place from the observer", async () => {
  const original = globalThis.IntersectionObserver;
  globalThis.IntersectionObserver =
    HeldIntersectionObserver as unknown as typeof IntersectionObserver;
  const page = document.createElement("div");
  page.setAttribute("data-issue-page", "");
  document.body.append(page);
  page.innerHTML = ROWS;
  const watch = renderHook(
    ({ watched }) => {
      useWatchReaderPlace(undefined, true, watched);
    },
    { initialProps: { watched: true } }
  );
  try {
    const first = HeldIntersectionObserver.latest;
    if (first === undefined) throw new Error("the watch made no observer");
    expect(readerPlaceNode(), "the watch at the page's top seeded no first row").toBe("r1");

    watch.rerender({ watched: false });
    expect(first.watching, "the paused watch's observer still watches the rows").toBe(false);
    expect(readerPlaceNode(), "the paused watch still holds a place").toBeUndefined();
    page.insertAdjacentHTML("beforeend", '<div data-node-row data-node-id="r3"></div>');
    await afterFrameAndTasks();
    expect(HeldIntersectionObserver.latest, "the paused watch made an observer").toBe(first);
    expect(
      first.observed.map((row) => (row as HTMLElement).dataset.nodeId),
      "the paused watch watched a row drawn while it was paused"
    ).toEqual(["r1", "r2"]);
    expect(readerPlaceNode(), "the paused watch took a place").toBeUndefined();

    watch.rerender({ watched: true });
    const again = HeldIntersectionObserver.latest;
    expect(again, "the watch watched again made no observer of its own").not.toBe(first);
    expect(
      again?.observed.map((row) => (row as HTMLElement).dataset.nodeId),
      "the watch watched again does not watch the column's rows"
    ).toEqual(["r1", "r2", "r3"]);
    expect(
      readerPlaceNode(),
      "the watch watched again seeded the column's first row before the observer answered"
    ).toBeUndefined();
    const row = page.querySelector('[data-node-id="r2"]');
    if (row === null) throw new Error("the page holds no second row");
    act(() => again?.report(row));
    expect(readerPlaceNode(), "the observer's answer was not the place").toBe("r2");
  } finally {
    watch.unmount();
    page.remove();
    globalThis.IntersectionObserver = original;
  }
});

/** A reader inside a Contents pane, shown or hidden as `held.show` says, by the pane's own
 *  signal (`usePaneShownSignal`). */
function InPane({
  children,
  held,
}: {
  readonly children?: ReactNode;
  readonly held: { show?: (shown: boolean) => void };
}): ReactNode {
  const [shown, setShown] = useState(true);
  held.show = setShown;
  const signal = usePaneShownSignal(shown);
  return createElement(PaneShown.Provider, { value: signal }, children);
}

// A Contents pane hidden under a view that draws none draws nothing again while it is hidden (the
// architect's ruling, dispatch://INFRA-6968/comment/1abef78c-6c52-498e-93de-e3b3dccdd366), so its
// mark of the reader's place hears no move of the place then (`useReaderPlaceEntry`), and reads
// the place once as the pane shows again.
test("the reader's place entry in a hidden Contents pane draws nothing as the place moves, and reads the place as the pane shows again", () => {
  const original = globalThis.IntersectionObserver;
  globalThis.IntersectionObserver =
    HeldIntersectionObserver as unknown as typeof IntersectionObserver;
  const page = document.createElement("div");
  page.setAttribute("data-issue-page", "");
  document.body.append(page);
  page.innerHTML = ROWS;
  const watch = renderHook(() => useWatchReaderPlace(undefined));
  const held: { show?: (shown: boolean) => void } = {};
  const nearest = new Map([
    ["r1", "entry-1"],
    ["r2", "entry-2"],
  ]);
  let drawings = 0;
  const mark = renderHook(
    () => {
      drawings += 1;
      return useReaderPlaceEntry(nearest);
    },
    {
      wrapper: ({ children }: { readonly children?: ReactNode }) =>
        createElement(InPane, { held }, children),
    }
  );
  try {
    const observer = HeldIntersectionObserver.latest;
    const one = page.querySelector('[data-node-id="r1"]');
    const two = page.querySelector('[data-node-id="r2"]');
    if (observer === undefined || one === null || two === null) {
      throw new Error("the watch made no observer of the column's rows");
    }
    // The second row stands at the column's top, then the first comes onto the screen above it.
    act(() => observer.report(two));
    expect(mark.result.current, "the shown pane's mark is not the place's entry").toBe("entry-2");

    act(() => held.show?.(false));
    const drawn = drawings;
    act(() => observer.report(one));
    expect(readerPlaceNode(), "the watch did not move the place").toBe("r1");
    expect(drawings, "the hidden pane's mark drew again as the place moved").toBe(drawn);
    expect(mark.result.current, "the hidden pane's mark moved").toBe("entry-2");

    act(() => held.show?.(true));
    expect(
      mark.result.current,
      "the pane shown again does not mark the entry of the place it moved to"
    ).toBe("entry-1");
  } finally {
    mark.unmount();
    watch.unmount();
    page.remove();
    globalThis.IntersectionObserver = original;
  }
});
