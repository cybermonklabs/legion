import { afterEach, beforeAll, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, cleanup, type RenderResult, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import { issueCoverageQuery } from "../../api/queries";
import type { Comment, DisplayTree, IssueCoverage, IssueDetails } from "../../api/types";
import { DESKTOP_WIDTH, stubViewport } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import {
  artifact,
  decision,
  decisionsRead,
  issueDetails,
  KEY,
  SPEC_DOCUMENT,
  SPEC_SLUG,
} from "./decisions-filter/decisions-fixtures";
import { everyRowDrawn, holdSlices, SLICE_LIMIT_MS, SLICE_MS } from "./drawn-in-slices";
import { HeldChipLinesProvider, useHeldChipLine } from "./held-chip-lines";
import { IssueOutlinePage } from "./IssueOutlinePage";
import { presetPath } from "./issue-address";
import type { IssueTreeReads, TreeNode } from "./issue-tree";
import * as issueTreeModule from "./issue-tree";
import { framesByHand, readComment, waitInAct } from "./outline-fixtures";
import { CONTROL_LABELS, PRESET_NAMES, type Preset } from "./page-words";
import { presetView } from "./presets";
import { type ClockByHand, clockByHand, type TasksByHand, tasksByHand } from "./slices-fixtures";
import { AppProviders, commentNodes, inDocument, stubReads, treeOf } from "./slots/stage-fixtures";
import { askRead, coverageRead } from "./spec-filter/spec-fixtures";
import { summaryIn } from "./spec-summary";
import * as treeDrafts from "./tree-drafts";
import { type DrawnRow, treeRows } from "./tree-fold";
import { commentNode, treeNode, treeTuple } from "./tree-read/tree-fixtures";
import * as treeNodes from "./tree-read/tree-nodes";
import type { TreeAnswer, TreeAnswerNode } from "./tree-read/tree-read";
import type { IssueTreeView } from "./useIssueTree";
import * as useIssueTreeModule from "./useIssueTree";

/**
 * The outline's first-screen build: this part's load cut 4, the plan's table "The
 * outline's first-screen build", one case for each of its rows 1 to 15
 * (`outline-first-screen.ts`, `useIssueTree.ts`). Each case holds every task the page asks for
 * (`tasksByHand`) and runs them as its clock, and injects a first screen of two rows through the
 * window's height (`MIN_ROW_PX`), so each fixture, a few threads or blocks under the issue, holds
 * more than the first screen.
 *
 * The control: `OUTLINE_FIRST_SCREEN_CONTROL=1` gives the window room for every row, so the page
 * builds the whole tree at once, with no prefix, as before the change; every row but 8 and 13,
 * which hold where there is no prefix, fails under it.
 */

/** The least height a row of the outline is drawn at (`outline-first-screen.ts`' `MIN_ROW_PX`):
 *  its box's padding and one line of its words. */
const MIN_ROW_PX = 28;

/** Whether the control runs (above). */
const CONTROL = process.env.OUTLINE_FIRST_SCREEN_CONTROL === "1";

/** How many rows the injected first screen holds. */
const FIRST_SCREEN_ROWS = CONTROL ? 100_000 : 2;

/** The measure the page makes around the whole tree's publication. */
const PUBLICATION = "first-screen-publication";

/** A row of the outline drawn in the stage. */
const OUTLINE_ROW = "[data-issue-body] [data-node-row]";

/** The mark of a view's place while its read is out, as the load rows read it. */
const VIEW_LOADS = '[data-issue-page] [aria-busy="true"]';

/** A statement of the Spec view, drawn from its view read. */
const SPEC_ROW = "[data-spec-statement]";

// The hook as its module defines it, read before the case's spy stands in for the module's
// export, which the owner reads from then on.
const useIssueTreeItself = useIssueTreeModule.useIssueTree;

/** The server's reading of a text of one paragraph. */
function reading(text: string): DisplayTree {
  return { content: [{ content: [{ text, type: "text" }], type: "paragraph" }], type: "doc" };
}

/** A node of `supertag` named `id` under `parent`, with words of its own. */
function worded(
  id: string,
  supertag: string,
  parent: string,
  extra: Parameters<typeof treeNode>[3] = {}
): TreeAnswerNode {
  const text = `The words of ${id}.`;
  return treeNode(id, supertag, parent, { text, text_tree: reading(text), ...extra });
}

/** Threads of the issue, `count` of them, each a head named `${name}${n}` citing another issue
 *  (`OTHER-<n+1>`) and `replies` replies under it. */
function threads(name: string, count: number, replies: readonly string[], from = 0): Comment[] {
  return Array.from({ length: count }, (_unused, at) => {
    const head = `${name}${from + at}`;
    const minute = (from + at) * (replies.length + 1) + 1;
    return [
      { ...readComment(head, minute), body: `The words of ${head}, after OTHER-${from + at + 1}.` },
      ...replies.map((reply, index) =>
        readComment(
          `${name.replace("head", "reply")}${from + at}${reply}`,
          minute + index + 1,
          head
        )
      ),
    ];
  }).flat();
}

/** The page's issue: the fixtures', with its spec. */
const ISSUE: IssueDetails = issueDetails();

/** Conversation's threads on the page: twelve heads, each with two replies. */
const PAGE_COMMENTS: readonly Comment[] = threads("head-", 12, ["a", "b"]);

/** Conversation's read of the page, and Graph's, each its own answer of the same threads. */
const PAGE_TREE: TreeAnswer = treeOf(commentNodes(PAGE_COMMENTS));
const GRAPH_TREE: TreeAnswer = treeOf(commentNodes(PAGE_COMMENTS));

/** The heads of the page's threads, in order, and the first screen's rows: the first thread's. */
const HEADS = PAGE_COMMENTS.filter((comment) => comment.reply_to === null).map(({ id }) => id);
const PREFIX_ROWS = ["head-0", "reply-0a", "reply-0b"];

/** The Spec view's read: two statements of the spec, the view's own nodes. */
const SPEC_VIEW: TreeAnswer = treeOf(
  ["r1", "r2"].map((id, position) => ({
    ...treeNode(id, "requirement", KEY, {
      ...inDocument(SPEC_DOCUMENT, position),
      text: `**${id.toUpperCase()}.** The page draws ${id}.`,
    }),
    role: "query" as const,
  }))
);

/** Which read a call of the tree route is. */
type TreeReadName = "conversation" | "graph" | "plan" | "spec" | "verification" | "decisions";

/** The browser's scheduler as `tasksByHand` stands it in. */
interface Scheduler {
  postTask(
    callback: () => unknown,
    options?: { readonly priority?: string; readonly signal?: AbortSignal }
  ): Promise<unknown>;
}

let tasks: TasksByHand;
let posted: Mock<Scheduler["postTask"]>;
let builds: Mock<typeof issueTreeModule.buildIssueTree>;
let stubs: { mockRestore(): void }[] = [];
let restoreViewport: () => void = () => {};
let height: PropertyDescriptor | undefined;
/** Puts back what a case's slowed build stood in for (`slowBuild`). */
let restoreBuild: () => void = () => {};
/** The tree the page's owner last answered, and whether it ever held a first screen's prefix. */
let owner: { everFirstScreen: boolean; view: IssueTreeView | undefined };
/** Every call of the tree route since the case began, and the calls still held, by read. */
let log: TreeReadName[] = [];
let held: Map<TreeReadName, ((answer: TreeAnswer) => void)[]> = new Map();

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  owner = { everFirstScreen: false, view: undefined };
  log = [];
  held = new Map();
  performance.clearMeasures(PUBLICATION);
  height = Object.getOwnPropertyDescriptor(window, "innerHeight");
  Object.defineProperty(window, "innerHeight", {
    configurable: true,
    value: FIRST_SCREEN_ROWS * MIN_ROW_PX,
  });
  tasks = tasksByHand();
  posted = spyOn(Reflect.get(globalThis, "scheduler") as Scheduler, "postTask");
  builds = spyOn(issueTreeModule, "buildIssueTree");
  stubs = [
    ...stubReads(),
    spyOn(api, "getIssue").mockResolvedValue(ISSUE),
    spyOn(api, "listComments").mockResolvedValue([...PAGE_COMMENTS]),
    spyOn(api, "getMyState").mockResolvedValue({}),
    spyOn(api, "listProjectArchitectureSources").mockResolvedValue([]),
    // Each tree read is held until the case answers it.
    spyOn(api, "getIssueTree").mockImplementation((_key, query = {}) => {
      const read: TreeReadName =
        query.view !== undefined
          ? (query.view as TreeReadName)
          : query.kind === undefined
            ? "graph"
            : "conversation";
      log.push(read);
      const answer = Promise.withResolvers<TreeAnswer>();
      held.set(read, [...(held.get(read) ?? []), answer.resolve]);
      return answer.promise;
    }),
    spyOn(useIssueTreeModule, "useIssueTree").mockImplementation(
      function useOwnersTree(issue, warmMount) {
        const view = useIssueTreeItself(issue, warmMount);
        if (warmMount !== true) {
          owner.view = view;
          if (view.firstScreen !== undefined) owner.everFirstScreen = true;
        }
        return view;
      }
    ),
  ];
  restoreViewport = stubViewport(DESKTOP_WIDTH);
});

afterEach(() => {
  cleanup();
  restoreBuild();
  restoreBuild = () => {};
  holdSlices(false);
  posted.mockRestore();
  tasks.restore();
  restoreViewport();
  builds.mockRestore();
  if (height === undefined) Reflect.deleteProperty(window, "innerHeight");
  else Object.defineProperty(window, "innerHeight", height);
  for (const stub of stubs.reverse()) stub.mockRestore();
});

// The function as its module defines it, read before a case's spy stands in for the export.
const stableSourceOfItself = treeDrafts.stableSourceOf;

/** Each draft the build fills costs `ms` on a clock by hand (`clockByHand`), three a thread, so
 *  each slice of the rest builds one subtree, and a case acts between the slices. */
function slowBuild(ms: number): ClockByHand {
  const clock = clockByHand();
  const cost = spyOn(treeDrafts, "stableSourceOf").mockImplementation((...args) => {
    clock.advance(ms);
    return stableSourceOfItself(...args);
  });
  restoreBuild = () => {
    cost.mockRestore();
    clock.restore();
  };
  return clock;
}

/** The page's root at `address`, under what the app provides above it. */
function drawPage(address: string): { client: QueryClient; view: RenderResult } {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const view = render(
    <MemoryRouter initialEntries={[address]}>
      <AppProviders client={client}>
        <IssueOutlinePage />
      </AppProviders>
    </MemoryRouter>
  );
  return { client, view };
}

/** Answers the first held call of `read` with `answer`, inside `act`, and runs no task. */
async function answer(read: TreeReadName, with_: TreeAnswer): Promise<void> {
  await waitFor(() => expect(log, `the page sent no ${read} read`).toContain(read));
  const calls = held.get(read) ?? [];
  const resolve = calls.shift();
  if (resolve === undefined) throw new Error(`no call of the ${read} read is held`);
  await act(async () => resolve(with_));
}

/** The node ids of the outline's rows the page holds, in order. */
function rowsOf(view: RenderResult): string[] {
  return [...view.container.querySelectorAll<HTMLElement>(OUTLINE_ROW)].map(
    (row) => row.dataset.nodeId ?? ""
  );
}

/** The outline's row of node `id`. */
function rowOf(view: RenderResult, id: string): HTMLElement {
  const row = view.container.querySelector<HTMLElement>(
    `${OUTLINE_ROW}[data-node-id="${CSS.escape(id)}"]`
  );
  if (row === null) throw new Error(`the outline draws no row of ${id}`);
  return row;
}

/** The view row's control of `preset`, from 1280 px up. */
async function control(view: RenderResult, preset: Preset): Promise<HTMLElement> {
  const toolbar = await view.findByRole("toolbar", { name: CONTROL_LABELS.presets });
  return within(toolbar).getByRole("button", { name: PRESET_NAMES[preset] });
}

/** Presses `button` and runs every render the press asks for, and no task. */
function press(button: HTMLElement): void {
  act(() => button.click());
}

/** Runs the held tasks one at a time until `done` holds, or none is held; answers `done`. */
async function runUntil(done: () => boolean, most = 400): Promise<boolean> {
  for (let ran = 0; ran < most && !done(); ran += 1) {
    if (!(await tasks.runNext())) break;
  }
  return done();
}

/** Lets the browser's frames come, each followed by one held task, until `done` holds: a press
 *  waiting on a read takes the view it left down once its frame is painted (`view-press.tsx`'
 *  `afterPaint`), and draws the view it pressed in the task after. */
async function untilPainted(done: () => boolean): Promise<boolean> {
  for (let turn = 0; turn < 50 && !done(); turn += 1) {
    await waitInAct(20);
    await tasks.runNext();
  }
  return done();
}

/** Whether the owner holds the whole tree: published, with no prefix standing. */
function wholeHeld(): boolean {
  const view = owner.view;
  return (
    view !== undefined &&
    view.firstScreen === undefined &&
    !view.pending &&
    view.root.children.length > 0
  );
}

/** Runs the tasks until the owner publishes a first screen's prefix, and answers it. */
async function untilFirstScreen(what: string, other?: TreeNode): Promise<TreeNode> {
  await runUntil(
    () => owner.view?.firstScreen !== undefined && owner.view.firstScreen !== other,
    40
  );
  const prefix = owner.view?.firstScreen;
  if (prefix === undefined || prefix === other) {
    throw new Error(`${what}: the owner published no first screen's prefix`);
  }
  return prefix;
}

/** The trees built whole from `answer` so far (`buildIssueTree`). */
function wholeBuilds(answer: TreeAnswer = PAGE_TREE): number {
  return builds.mock.calls.filter(([reads]) => reads.tree === answer).length;
}

/** The options of each of the build's chunks asked for since call `from` of the scheduler. */
function chunks(from = 0): { readonly priority?: string; readonly signal?: AbortSignal }[] {
  return posted.mock.calls
    .slice(from)
    .filter(([callback]) => callback.name === "chunk")
    .map(([, options]) => options ?? {});
}

/** The publications of a whole tree after a prefix the page measured. */
function publications(): number {
  return performance.getEntriesByName(PUBLICATION, "measure").length;
}

/** Whether `rows` are the first of `of`, in order, and some. */
function firstOf(rows: readonly string[], of: readonly string[]): boolean {
  return rows.length > 0 && rows.every((id, at) => of[at] === id);
}

/** Loads Conversation's address with the page's threads, and runs the tasks to its prefix. */
async function conversationPrefix(): Promise<{
  client: QueryClient;
  prefix: TreeNode;
  view: RenderResult;
}> {
  const page = drawPage(presetPath(KEY, "conversation"));
  await answer("conversation", PAGE_TREE);
  const prefix = await untilFirstScreen("Conversation's load");
  return { ...page, prefix };
}

// Row 1. During the load, on Conversation's address, the tree read answering builds, walks and
// publishes only the first screen's prefix of whole subtrees; the tree stays pending, so nothing
// is decided on the prefix, and the names read is not asked for it.
test("row 1: the tree read's answer builds, walks and publishes only the first screen's prefix, and the tree stays pending", async () => {
  const { prefix, view } = await conversationPrefix();
  expect(
    prefix.children.map(({ id }) => id),
    "the prefix holds other subtrees than the first screen's"
  ).toEqual(["head-0"]);
  expect(
    owner.view?.root.children,
    "the whole tree was handed to the page with the prefix"
  ).toEqual([]);
  expect(owner.view?.pending, "the tree stopped pending on the prefix").toBe(true);
  expect(owner.view?.building, "the tree read as built on the prefix").toBe(true);
  expect(wholeBuilds(), "the whole tree was built for the prefix").toBe(0);
  expect(
    firstOf(rowsOf(view), PREFIX_ROWS),
    `the outline drew other rows than the prefix's: ${rowsOf(view).join(",")}`
  ).toBe(true);
  expect(
    (api.getReferenceTargets as Mock<typeof api.getReferenceTargets>).mock.calls.filter(
      ([refs]) => refs.length > 0
    ),
    "the names read was asked on the prefix"
  ).toEqual([]);
});

// Row 1, for every fixture, and row 3: the prefix's subtrees are the whole tree's, as its rows
// and the line each chip of them holds its place with; the rest ends in the whole tree, the
// prefix's subtrees the same objects in it, citing what the whole tree cites.
test("row 1 and row 3: for every fixture the prefix's subtrees, rows and chips' lines are the whole tree's, and the rest ends in that tree", async () => {
  // Imported here, not at the top: the cases were written first and run at the base, where this
  // module is not there yet, so this case failed alone and every other case ran and failed on its
  // own assertions.
  const { firstScreenBuild, referenceWalk } = await import("./outline-first-screen");
  for (const { name, reads } of FIXTURES) {
    const tree = reads.tree;
    if (tree === undefined) throw new Error(`${name} holds no tree read`);
    const full = issueTreeModule.buildIssueTree(reads);
    for (const outline of ["conversation", "graph"] as const) {
      const where = `${name}, drawn as ${outline}`;
      const built = firstScreenBuild(
        reads,
        issueTreeModule.outlinePlan(reads, tree),
        outline,
        FIRST_SCREEN_ROWS
      );
      if (built === undefined) throw new Error(`${where}: the fixture took no prefix`);
      const prefix = built.root;
      const count = prefix.children.length;
      expect(count, `${where}: the prefix holds every subtree`).toBeLessThan(full.children.length);
      expect(prefix.children, `${where}: a subtree of the prefix is not the whole tree's`).toEqual(
        full.children.slice(0, count)
      );
      expect(
        [prefix.held, prefix.moreToRead],
        `${where}: the prefix counts what the whole tree does not`
      ).toEqual([full.held, full.moreToRead]);
      const prefixRows = drawnRows(prefix, outline);
      expect(
        prefixRows,
        `${where}: the prefix draws other rows than the whole tree's first`
      ).toEqual(drawnRows(full, outline).slice(0, prefixRows.length));
      const refs = prefixRows.flatMap((row) =>
        row.kind === "node" ? [...row.node.chips, ...row.node.alsoUnder].map(({ ref }) => ref) : []
      );
      expect(
        heldLines(prefix, refs, built.readingOf),
        `${where}: a chip of the prefix holds its place with another line than the whole tree's`
      ).toEqual(heldLines(full, refs));
      while (built.next()) {
        // Each step builds or walks one more subtree after the prefix.
      }
      const whole = built.whole();
      expect(whole.root, `${where}: the rest ends in another tree than the whole build`).toEqual(
        full
      );
      for (const [at, subtree] of prefix.children.entries()) {
        expect(whole.root.children[at], `${where}: subtree ${at} was built again`).toBe(subtree);
      }
      const walk = referenceWalk();
      walk.tree(full);
      expect(whole.refs, `${where}: the walk cites other addresses than the whole tree`).toEqual(
        walk.refs(treeDrafts.declinedAsks(reads.asks))
      );
    }
  }
});

// Row 2. The rest is built in slices, each ending once 60 ms is spent and starting no step that
// would pass 100 ms, each a step of a subtree's drafts filled at 20 ms a turn (three turns a
// thread); the whole tree holds the prefix's subtrees, the same objects, and the rows it draws
// first are the prefix's, where they were.
test("row 2: the rest of the tree is built in slices of at most 100 ms, and the prefix's subtrees and rows stay", async () => {
  const clock = slowBuild(20);
  const { view } = drawPage(presetPath(KEY, "conversation"));
  await answer("conversation", PAGE_TREE);
  const spent: number[] = [];
  let prefix: TreeNode | undefined;
  let drawn: string[] = [];
  for (let ran = 0; ran < 400 && !wholeHeld(); ran += 1) {
    const before = clock.now();
    if (!(await tasks.runNext())) break;
    spent.push(clock.now() - before);
    if (prefix === undefined && owner.view?.firstScreen !== undefined) {
      prefix = owner.view.firstScreen;
      drawn = rowsOf(view);
    }
  }
  expect(
    spent.filter((ms) => ms > SLICE_LIMIT_MS),
    `a task of the build ran past ${SLICE_LIMIT_MS} ms: ${spent.join(",")}`
  ).toEqual([]);
  const building = spent.filter((ms) => ms > 0);
  expect(building.length, "the build was not cut into slices").toBeGreaterThan(2);
  expect(
    building.slice(1, -1).filter((ms) => ms < SLICE_MS),
    `a slice ended before ${SLICE_MS} ms was spent: ${building.join(",")}`
  ).toEqual([]);
  if (prefix === undefined) throw new Error("the owner published no first screen's prefix");
  expect(wholeHeld(), "the whole tree was never published").toBe(true);
  expect(owner.view?.root.children[0], "the prefix's subtree is not the whole tree's").toBe(
    prefix.children[0]
  );
  await tasks.runAll();
  expect(
    rowsOf(view).slice(0, drawn.length),
    "a row the prefix drew moved as the rest came in"
  ).toEqual(drawn);
});

// Row 3. The last slice's publication: the published tree is the whole one, the prefix's subtrees
// the same objects in it, the names read is asked once, with every address of the whole tree, and
// the page makes one `first-screen-publication` measure around that task.
test("row 3: the whole tree is published once, measured once, and the names read is asked once with every address", async () => {
  const placements = spyOn(treeNodes, "treePlacementsFrom");
  try {
    const { prefix } = await conversationPrefix();
    expect(await runUntil(wholeHeld), "the whole tree was never published").toBe(true);
    const root = owner.view?.root;
    expect(
      root?.children.map(({ id }) => id),
      "the whole tree holds other subtrees"
    ).toEqual(HEADS);
    expect(root?.children[0], "the prefix's subtree was built again").toBe(prefix.children[0]);
    const reads = placements.mock.calls.find(([tree]) => tree === PAGE_TREE)?.[1];
    if (reads === undefined || root === undefined) throw new Error("no placement pass was run");
    const { views: _views, ...published } = root;
    expect(published, "the published tree is not the whole build").toEqual(
      issueTreeModule.buildIssueTree(reads)
    );
    expect(publications(), "the whole tree's publication was measured other than once").toBe(1);
    await tasks.runAll();
    const asked = (api.getReferenceTargets as Mock<typeof api.getReferenceTargets>).mock.calls
      .map(([refs]) => refs)
      .filter((refs) => refs.length > 0);
    expect(asked.length, "the names read was asked other than once").toBe(1);
    expect(
      HEADS.map((_head, at) => asked[0]?.some((ref) => ref.includes(`OTHER-${at + 1}`))),
      "the names read was not asked with every address of the whole tree"
    ).toEqual(HEADS.map(() => true));
  } finally {
    placements.mockRestore();
  }
});

// Row 4. While the rest is built, a press on Conversation - back from Spec - draws Conversation's
// first screen from the prefix in the click's task.
test("row 4: a press on Conversation while the rest is built draws its first screen from the prefix in the click's task", async () => {
  slowBuild(20);
  const { view } = await conversationPrefix();
  press(await control(view, "spec"));
  await answer("spec", SPEC_VIEW);
  await runUntil(() => rowsOf(view).length === 0 || wholeHeld(), 40);
  expect(wholeHeld(), "the whole tree came before Spec took Conversation's place").toBe(false);
  expect(rowsOf(view), "the outline stayed drawn under Spec").toEqual([]);
  press(await control(view, "conversation"));
  expect(owner.view?.firstScreen, "the prefix no longer stands").toBeDefined();
  expect(
    firstOf(rowsOf(view), PREFIX_ROWS),
    `the click drew other rows than the prefix's: ${rowsOf(view).join(",")}`
  ).toBe(true);
  expect(wholeBuilds(), "the click built the whole tree").toBe(0);
});

// Row 5. While the rest is built, a press on Spec shows Spec's place loading, and the remaining
// slices are asked for at user-visible priority; Spec draws from the whole tree, as before.
test("row 5: a press on Spec while the rest is built shows it loading, moves the slices to user-visible priority, and Spec draws from the whole tree", async () => {
  slowBuild(20);
  const { view } = await conversationPrefix();
  expect(
    chunks().map(({ priority }) => priority),
    "the rest was not asked for at the background's priority"
  ).toEqual(["background"]);
  const from = posted.mock.calls.length;
  press(await control(view, "spec"));
  expect(
    view.container.querySelector(VIEW_LOADS),
    "Spec's place does not read as loading"
  ).not.toBe(null);
  await answer("spec", SPEC_VIEW);
  expect(view.container.querySelector(SPEC_ROW), "Spec drew before the whole tree").toBeNull();
  expect(await runUntil(wholeHeld), "the whole tree was never published").toBe(true);
  const after = chunks(from).map(({ priority }) => priority);
  expect(after.length, "no slice was asked for after the press").toBeGreaterThan(0);
  expect(after, "a slice after the press was asked for at another priority").toEqual(
    after.map(() => "user-visible")
  );
  await tasks.runAll();
  await waitFor(() =>
    expect(view.container.querySelector(SPEC_ROW), "Spec drew no statement").not.toBeNull()
  );
});

// Row 6. While the rest is built, `j` on the prefix's last row waits for the whole tree's commit,
// and moves then.
test("row 6: j on the prefix's last row waits for the whole tree's commit, and moves then", async () => {
  const { view } = await conversationPrefix();
  await runUntil(() => rowsOf(view).length === PREFIX_ROWS.length || wholeHeld());
  expect(wholeHeld(), "the whole tree came before the prefix's rows").toBe(false);
  const last = rowOf(view, "reply-0b");
  act(() => last.focus());
  const user = userEvent.setup({ delay: null });
  await user.keyboard("j");
  expect(
    document.activeElement?.closest<HTMLElement>("[data-node-row]")?.dataset.nodeId,
    "j moved off the prefix's last row before the whole tree"
  ).toBe("reply-0b");
  expect(await runUntil(wholeHeld), "the whole tree was never published").toBe(true);
  await waitFor(() =>
    expect(
      document.activeElement?.closest<HTMLElement>("[data-node-row]")?.dataset.nodeId,
      "j did not move to the next row once the whole tree was drawn"
    ).toBe("head-1")
  );
});

// Row 7. On Graph's own read, as rows 1 to 3, for Graph's outline.
test("row 7: Graph's own read builds, publishes and measures Graph's first screen's prefix and then its whole tree", async () => {
  const { view } = drawPage(presetPath(KEY, "graph"));
  await answer("graph", GRAPH_TREE);
  const prefix = await untilFirstScreen("Graph's load");
  expect(log, "the load of Graph sent Conversation's read").not.toContain("conversation");
  expect(
    prefix.children.map(({ id }) => id),
    "Graph's prefix holds other subtrees"
  ).toEqual(["head-0"]);
  expect(owner.view?.pending, "Graph's tree stopped pending on the prefix").toBe(true);
  expect(wholeBuilds(GRAPH_TREE), "Graph's whole tree was built for the prefix").toBe(0);
  expect(firstOf(rowsOf(view), PREFIX_ROWS), "Graph drew other rows than the prefix's").toBe(true);
  expect(await runUntil(wholeHeld), "Graph's whole tree was never published").toBe(true);
  expect(owner.view?.root.children[0], "the prefix's subtree was built again").toBe(
    prefix.children[0]
  );
  expect(publications(), "Graph's whole tree's publication was measured other than once").toBe(1);
});

/** One thread of two rows: the answer holds no more than the first screen. */
const ONE_THREAD: TreeAnswer = treeOf(commentNodes(threads("head-", 1, ["a"])));

/** Fifty plan tasks of the issue, which Conversation draws no row of, then three threads: the
 *  first screen needs more than `CHILD_PAGE` subtrees. */
const PAGED_TREE: TreeAnswer = treeOf([
  ...Array.from({ length: 50 }, (_unused, at) => worded(`t${at}`, "plan_task", KEY)),
  ...commentNodes(threads("head-", 3, ["a"])),
]);

// Row 8. An address that names a node, an answer that holds no more than the first screen, and a
// first screen that needs `CHILD_PAGE` subtrees: no prefix, and the whole tree is built at once.
test("row 8: an address naming a node, an answer that fits the first screen, and a prefix past CHILD_PAGE subtrees build the whole tree, as before", async () => {
  const loads: readonly (readonly [string, string, TreeAnswer])[] = [
    ["an address naming a node", `${presetPath(KEY, "conversation")}?node=head-4`, PAGE_TREE],
    ["an answer no larger than the first screen", presetPath(KEY, "conversation"), ONE_THREAD],
    ["a prefix past CHILD_PAGE subtrees", presetPath(KEY, "conversation"), PAGED_TREE],
  ];
  for (const [what, address, tree] of loads) {
    owner = { everFirstScreen: false, view: undefined };
    log = [];
    held = new Map();
    const { view } = drawPage(address);
    await answer("conversation", tree);
    await tasks.runAll();
    expect(owner.everFirstScreen, `${what}: a first screen's prefix was published`).toBe(false);
    expect(wholeBuilds(tree), `${what}: the whole tree was not built at once`).toBeGreaterThan(0);
    expect(wholeHeld(), `${what}: the whole tree was never published`).toBe(true);
    view.unmount();
  }
});

// Row 9. While the rest is built, a read that changes what the tree is built from - the coverage -
// calls the slices off, and the build starts again from the prefix's task.
test("row 9: a read that changes the tree's reads while the rest is built calls the slices off, and the build starts again from the prefix", async () => {
  slowBuild(20);
  const { client, prefix } = await conversationPrefix();
  const pending = chunks().at(-1)?.signal;
  expect(pending, "no slice of the rest was asked for").toBeDefined();
  const coverage = client.getQueryData<IssueCoverage>(issueCoverageQuery(KEY).queryKey);
  if (coverage === undefined) throw new Error("the coverage read never answered");
  await act(async () => {
    client.setQueryData(issueCoverageQuery(KEY).queryKey, { ...coverage, has_plan: true });
  });
  expect(pending?.aborted, "the slice asked for on the old reads was not called off").toBe(true);
  const again = await untilFirstScreen("the build on the new reads", prefix);
  expect(
    again.children.map(({ id }) => id),
    "the new prefix holds other subtrees"
  ).toEqual(["head-0"]);
  expect(await runUntil(wholeHeld), "the whole tree was never published").toBe(true);
  expect(publications(), "a whole tree of the old reads was published").toBe(1);
});

// Row 10. While the rest is built, a press on Graph switches the owner to Graph's read and calls
// off Conversation's slices; Graph's own slices are asked for at the background's priority, as
// a load of Graph asks for them; the placement pass stays held, so a press back to Conversation
// takes up the prefix it built, and once the whole tree is published a press back builds nothing.
test("row 10: a press on Graph calls Conversation's slices off; a press back takes the held build up, and after the whole tree builds nothing", async () => {
  const placements = spyOn(treeNodes, "treePlacementsFrom");
  const placed = () => placements.mock.calls.filter(([tree]) => tree === PAGE_TREE).length;
  try {
    slowBuild(20);
    const { prefix, view } = await conversationPrefix();
    const from = posted.mock.calls.length;
    press(await control(view, "graph"));
    await answer("graph", GRAPH_TREE);
    const graph = await untilFirstScreen("Graph's read after the press", prefix);
    expect(graph, "Graph drew Conversation's prefix").not.toBe(prefix);
    expect(await runUntil(wholeHeld), "Graph's whole tree was never published").toBe(true);
    await tasks.runAll();
    expect(publications(), "Conversation's slices went on under Graph").toBe(1);
    const priorities = chunks(from).map(({ priority }) => priority);
    expect(priorities.length, "Graph's rest was not built in slices").toBeGreaterThan(0);
    expect(priorities, "Graph's slices were asked for at another priority than a load's").toEqual(
      priorities.map(() => "background")
    );
    expect(placed(), "Conversation's answer was placed other than once").toBe(1);

    press(await control(view, "conversation"));
    expect(owner.view?.firstScreen, "the press back did not take the held prefix up").toBe(prefix);
    expect(await runUntil(wholeHeld), "Conversation's whole tree was never published").toBe(true);
    expect(placed(), "the press back placed Conversation's answer again").toBe(1);
    expect(publications(), "Conversation's whole tree was published other than once").toBe(2);
    await tasks.runAll();
    const before = { built: builds.mock.calls.length, placed: placed(), sent: log.length };
    press(await control(view, "graph"));
    press(await control(view, "conversation"));
    expect(rowsOf(view).length, "the press back drew no row in its commit").toBeGreaterThan(0);
    expect(
      { built: builds.mock.calls.length, placed: placed(), sent: log.length },
      "a press back after the whole tree built or sent something"
    ).toEqual(before);
  } finally {
    placements.mockRestore();
  }
});

// Row 11. While a prefix stands without its whole tree, every row is not drawn, so the load's end
// is not read on the prefix; once the whole tree's rows are drawn, it is.
test("row 11: everyRowDrawn waits for the whole tree while a prefix stands", async () => {
  const { view } = await conversationPrefix();
  await runUntil(() => rowsOf(view).length === PREFIX_ROWS.length || wholeHeld());
  expect(wholeHeld(), "the whole tree came before the prefix's rows").toBe(false);
  expect(everyRowDrawn(), "every row read as drawn on the prefix").toBe(false);
  expect(await runUntil(wholeHeld), "the whole tree was never published").toBe(true);
  await tasks.runAll();
  expect(everyRowDrawn(), "the whole tree's rows never read as drawn").toBe(true);
});

// Row 12. A press waiting on the whole tree holds its view's row slices (`holdSlices`), and the
// build's slices run all the same.
test("row 12: the build's slices run while the rows' slices are held", async () => {
  await conversationPrefix();
  act(() => holdSlices(true));
  expect(await runUntil(wholeHeld), "the build's slices waited on the rows' slices").toBe(true);
});

// Row 13. Spec on the stage as the tree read answers: no prefix, and the owner builds the whole
// tree in one task, as before.
test("row 13: with Spec on the stage the tree read's answer builds the whole tree at once", async () => {
  const { view } = drawPage(presetPath(KEY, "spec"));
  await answer("conversation", PAGE_TREE);
  await answer("spec", SPEC_VIEW);
  let builtIn: number | undefined;
  for (let ran = 0; ran < 400 && builtIn === undefined; ran += 1) {
    if (!(await tasks.runNext())) break;
    if (wholeBuilds() > 0) builtIn = ran;
  }
  expect(builtIn, "no task built the whole tree").toBeDefined();
  await tasks.runAll();
  expect(owner.everFirstScreen, "a first screen's prefix was published under Spec").toBe(false);
  await waitFor(() =>
    expect(view.container.querySelector(SPEC_ROW), "Spec drew no statement").not.toBeNull()
  );
});

// Row 14. On Spec's address, a press on Conversation before its tree read answers: the outline is
// mounted with no row, and the answer then runs the prefix's tasks, as rows 1 to 3.
test("row 14: a press on Conversation before its read answers draws no row, and the answer builds its prefix first", async () => {
  const { view } = drawPage(presetPath(KEY, "spec"));
  await waitFor(() =>
    expect(log, "Spec's load sent no Conversation read").toContain("conversation")
  );
  press(await control(view, "conversation"));
  await untilPainted(() => view.container.querySelector("[data-issue-body]") !== null);
  expect(view.container.querySelector("[data-issue-body]"), "the outline is not mounted").not.toBe(
    null
  );
  expect(rowsOf(view), "the outline drew rows before its read answered").toEqual([]);
  await answer("conversation", PAGE_TREE);
  const prefix = await untilFirstScreen("the answer after the press");
  expect(prefix.children.map(({ id }) => id)).toEqual(["head-0"]);
  expect(firstOf(rowsOf(view), PREFIX_ROWS), "the outline drew other rows than the prefix's").toBe(
    true
  );
  expect(await runUntil(wholeHeld), "the whole tree was never published").toBe(true);
  await tasks.runAll();
  expect(rowsOf(view).length, "the whole tree's rows were never drawn").toBe(PAGE_COMMENTS.length);
});

/** Whether a build is of the Spec view's own tree: its read's nodes, with Conversation's threads
 *  as context (`useIssueTree`'s `viewTreeReads`). */
function specViewTree([reads]: Parameters<typeof issueTreeModule.buildIssueTree>): boolean {
  const ids = new Set(reads.tree?.nodes?.map(({ id }) => id));
  return (SPEC_VIEW.nodes ?? []).every(({ id }) => ids.has(id)) && ids.has("head-0");
}

// The pressed view's own tree, after rows 5 and 3. While the rest is built, a press on Spec,
// whose read answers before the rest is built: Spec's own tree, from its answer with the outline's
// as context, is built in a task of its own once the rest is built, asked for at the slices'
// priority, and the whole tree's publication builds no tree; Spec draws from the whole tree, as
// before. The control puts the view tree's build back into the publication (`useIssueTree`'s
// `sliceRest` asking for the publication at once after the last slice): the publication's task
// builds Spec's tree as it draws Spec, and the case fails.
test("the pressed view's own tree: a press on Spec while the rest is built builds Spec's tree in a task of its own, and the whole tree's publication builds none", async () => {
  slowBuild(20);
  const { view } = await conversationPrefix();
  const from = posted.mock.calls.length;
  press(await control(view, "spec"));
  await answer("spec", SPEC_VIEW);
  // Each task run from here: the trees it built, and whether it was the whole tree's publication.
  const runs: {
    readonly built: Parameters<typeof issueTreeModule.buildIssueTree>[];
    readonly published: boolean;
  }[] = [];
  for (let ran = 0; ran < 400 && !wholeHeld(); ran += 1) {
    const before = { built: builds.mock.calls.length, published: publications() };
    if (!(await tasks.runNext())) break;
    runs.push({
      built: builds.mock.calls.slice(before.built),
      published: publications() > before.published,
    });
  }
  expect(wholeHeld(), "the whole tree was never published").toBe(true);
  const publication = runs.findIndex(({ published }) => published);
  const own = runs.findIndex(({ built }) => built.some(specViewTree));
  expect(publication, "the whole tree's publication was not measured").toBeGreaterThanOrEqual(0);
  expect(
    own,
    "no task built Spec's own tree by the whole tree's publication"
  ).toBeGreaterThanOrEqual(0);
  expect(runs[own]?.built.length, "the task that built Spec's tree built another tree too").toBe(1);
  expect(
    own,
    "Spec's tree was not built in a task before the whole tree's publication"
  ).toBeLessThan(publication);
  expect(runs[publication]?.built.length, "the whole tree's publication built a tree").toBe(0);
  // The tasks asked for since the press: Spec's tree once, after the last slice of the rest, at
  // the slices' priority.
  const asked = posted.mock.calls.slice(from).map(([callback, options]) => ({
    name: callback.name,
    priority: options?.priority,
  }));
  const names = asked.map(({ name }) => name);
  expect(
    asked.filter(({ name }) => name === "viewTree").map(({ priority }) => priority),
    "Spec's tree was not asked for once, at the slices' user-visible priority"
  ).toEqual(["user-visible"]);
  expect(
    names.indexOf("viewTree"),
    "Spec's tree was asked for before the rest was built"
  ).toBeGreaterThan(names.lastIndexOf("chunk"));
  await tasks.runAll();
  await waitFor(() =>
    expect(view.container.querySelector(SPEC_ROW), "Spec drew no statement").not.toBeNull()
  );
});

/** The node id of the outline's row that holds the focus, or `no row`. */
function focusedRowId(): string {
  return document.activeElement?.closest<HTMLElement>(OUTLINE_ROW)?.dataset.nodeId ?? "no row";
}

/** Holds a load to row 15, every frame held by hand (`framesByHand`): once `load` has run the
 *  tasks to the commit that draws the first screen, the frame that commit asks for puts the focus
 *  on `target`; a `j` pressed right after moves it once, to `next`; and the whole tree's
 *  publication, and every task and frame after it, moves it no more. `afterJ`, where given, runs
 *  once the `j` has moved the focus, before the whole tree settles. */
async function landsWithFirstScreen(
  load: () => Promise<RenderResult>,
  target: string,
  next: string,
  afterJ?: () => Promise<void>
): Promise<void> {
  const frames = framesByHand();
  const focuses: string[] = [];
  const moved = (event: FocusEvent): void => {
    const row =
      event.target instanceof Element ? event.target.closest<HTMLElement>(OUTLINE_ROW) : null;
    if (row !== null) focuses.push(row.dataset.nodeId ?? "");
  };
  try {
    const view = await load();
    expect(rowsOf(view), "the first screen drew no row of the opening's target").toContain(target);
    await frames.run();
    expect(wholeHeld(), "the whole tree came with the first screen").toBe(false);
    expect(
      focusedRowId(),
      "the frame of the commit that draws the first screen left the focus off its target"
    ).toBe(target);
    document.addEventListener("focusin", moved);
    await userEvent.setup({ delay: null }).keyboard("j");
    await frames.run();
    expect(wholeHeld(), "the whole tree came before the j").toBe(false);
    expect(focusedRowId(), "the j did not move the focus to the next row").toBe(next);
    await afterJ?.();
    expect(await runUntil(wholeHeld), "the whole tree was never published").toBe(true);
    await tasks.runAll();
    await frames.run();
    expect(focuses, "the focus moved other than once, to the next row, from the j on").toEqual([
      next,
    ]);
    expect(focusedRowId(), "the whole tree's settle took the focus off the next row").toBe(next);
  } finally {
    document.removeEventListener("focusin", moved);
    frames.restore();
  }
}

// Row 15. Row 1's prefix published, the address naming nothing and no question waiting: the
// page's opening focus reads the first screen's settle, not the whole tree's, so it lands on the
// first row in the frame of the commit that draws the first screen, with its rows; a `j` pressed
// right after moves it once, to the next row, and it does not move again when the whole tree
// settles. The control puts the opening focus back on the whole tree's settle (`IssueTree`'s
// opening reading `readsSettled` alone): that frame leaves the focus on no row, and the case
// fails.
test("row 15: the opening focus lands with the first screen's rows, and a j pressed right after moves it once", async () => {
  await landsWithFirstScreen(async () => (await conversationPrefix()).view, "head-0", "reply-0a");
});

// Row 15, with a read still out that only marks rows the other reads placed - here the coverage,
// which draws a statement's counts in a place its row holds - and that can say nothing of which
// row the focus goes to (`OutlineReads.firstScreenSettled`): the rows are drawn without it, and
// the opening focus lands with them, as on the first row. The coverage answers after the `j`,
// which builds the prefix again from its task (row 9), and the focus stays where the `j` put it.
// Two controls: the opening waiting on every read beside the tree read (`reads.held`) leaves the
// focus off the first row; and the prefix dropped while the next one builds, in place of the one
// last drawn standing (`useIssueTree`'s `lastFirst`), draws no rows between the two and drops the
// focus.
test("row 15, with the coverage still out: the opening focus lands with the first screen's rows, and a j moves it once", async () => {
  const coverage = Promise.withResolvers<IssueCoverage>();
  stubs.push(spyOn(api, "getIssueCoverage").mockImplementation(() => coverage.promise));
  await landsWithFirstScreen(
    async () => (await conversationPrefix()).view,
    "head-0",
    "reply-0a",
    async () => {
      await act(async () =>
        coverage.resolve({
          gaps: [],
          has_plan: false,
          issue: KEY,
          requirements: [],
          spec_artifact_id: "",
        })
      );
      expect(focusedRowId(), "the coverage's answer took the focus off the next row").toBe(
        "reply-0a"
      );
    }
  );
});

/** A question that waits on the reader, alice, as the asks' read answers it, and Conversation's
 *  read with it in the third subtree, past the first screen's two rows: the prefix runs on to a
 *  screen past it (row 1). */
const WAITING_ASK = {
  ...askRead("q9", "No."),
  answer: null,
  state: "open",
  waiting_on: "human",
  waiting_on_person: "alice",
};
const WAITING_TREE: TreeAnswer = treeOf([
  ...commentNodes(threads("head-", 2, ["a"])),
  worded("q9", "ask", KEY),
  ...commentNodes(threads("head-", 3, ["a"], 2)),
]);

// Row 15, where a question waits on the reader: the opening lands on the question's row, which
// the first screen holds, by the same rule as on the first row.
test("row 15, a question waiting on the reader: the opening focus lands on it with the first screen's rows, and a j moves it once", async () => {
  stubs.push(spyOn(api, "listIssueAskThreads").mockResolvedValue([WAITING_ASK] as never));
  await landsWithFirstScreen(
    async () => {
      const { view } = drawPage(presetPath(KEY, "conversation"));
      await answer("conversation", WAITING_TREE);
      await untilFirstScreen("the load with a question waiting");
      return view;
    },
    "q9",
    "head-2"
  );
});

/** The rows `root` draws as `outline`, the issue's own row left out, as the outline draws them
 *  (`slots/body.tsx`, `IssueTree`). */
function drawnRows(root: TreeNode, outline: "conversation" | "graph"): DrawnRow[] {
  const memo = summaryIn(root, SPEC_SLUG)?.id;
  return treeRows(presetView(root, outline, "", undefined, memo).root).slice(1);
}

/** The line each of `refs` holds its place with under `root`, as the tree's owner holds them
 *  (`HeldChipLinesProvider`), with `readingOf` for an address `root` does not hold. */
function heldLines(
  root: TreeNode,
  refs: readonly string[],
  readingOf?: (reference: string) => DisplayTree | undefined
): Map<string, DisplayTree | undefined> {
  const lines = new Map<string, DisplayTree | undefined>();
  const Line = ({ reference }: { readonly reference: string }): ReactNode => {
    lines.set(reference, useHeldChipLine(reference));
    return null;
  };
  const view = render(
    <HeldChipLinesProvider namesFailed={false} readingOf={readingOf} root={root}>
      {[...new Set(refs)].map((reference) => (
        <Line key={reference} reference={reference} />
      ))}
    </HeldChipLinesProvider>
  );
  view.unmount();
  return lines;
}

/** The issue with a spec, a Verification document and a plan. */
const VERIFICATION_DOCUMENT = artifact("artifact-verification", "verification-md");
const PLAN_DOCUMENT = artifact("artifact-plan", "plan-md");
const DOCUMENTED: IssueDetails = {
  ...issueDetails(),
  artifacts: [SPEC_DOCUMENT, VERIFICATION_DOCUMENT, PLAN_DOCUMENT],
  plan_artifact_id: PLAN_DOCUMENT.id,
  verification_artifact_id: VERIFICATION_DOCUMENT.id,
};

/** A typed block of `document`, at `position` in it, under `parent`, with words of its own. */
function block(
  id: string,
  supertag: string,
  parent: string,
  document: typeof SPEC_DOCUMENT,
  position: number
): TreeAnswerNode {
  return worded(id, supertag, parent, inDocument(document, position));
}

/** The fixtures the prefix is compared with the whole tree on, each with a prefix under the
 *  injected first screen: each source of a placement the placement pass reads. */
const FIXTURES: readonly { readonly name: string; readonly reads: IssueTreeReads }[] = [
  {
    name: "threads of comments",
    reads: {
      issue: ISSUE,
      tree: treeOf(commentNodes(threads("head-", 3, ["a"]))),
      viewer: "alice",
    },
  },
  {
    // A check transcluded under two statements, each of its rows naming the other statement, and
    // a plan task under its statement and again under the statement it serves: one block at two
    // places, drawn at each with another chip of the place it also stands at.
    name: "a check under two statements and a plan task under two",
    reads: {
      coverage: coverageRead(["r1", "r2", "r3"]),
      issue: DOCUMENTED,
      tree: treeOf(
        [
          block("r1", "requirement", KEY, SPEC_DOCUMENT, 0),
          block("c1", "check", "r1", VERIFICATION_DOCUMENT, 0),
          block("t1", "plan_task", "r1", PLAN_DOCUMENT, 0),
          block("r2", "requirement", KEY, SPEC_DOCUMENT, 1),
          block("r3", "requirement", KEY, SPEC_DOCUMENT, 2),
          block("c2", "check", "r3", VERIFICATION_DOCUMENT, 1),
        ],
        [
          treeTuple("serves", "c1", "r1"),
          treeTuple("serves", "c1", "r2"),
          treeTuple("serves", "t1", "r1"),
          treeTuple("serves", "t1", "r3"),
          treeTuple("serves", "c2", "r3"),
        ]
      ),
      viewer: "alice",
    },
  },
  {
    // A decision shaping a statement past the prefix, and an ask drawn in the row of the block it
    // was indexed from, naming what each of the two shaped.
    name: "a decision and an ask merged into its block's row",
    reads: {
      asks: [{ ...askRead("ask-1", "Yes."), artifact_id: SPEC_DOCUMENT.id, block_id: "q1" }],
      issue: ISSUE,
      tree: treeOf(
        [
          block("r1", "requirement", KEY, SPEC_DOCUMENT, 0),
          ...commentNodes(threads("head-", 1, ["a"])),
          block("d1", "decision", KEY, SPEC_DOCUMENT, 2),
          block("q1", "ask", KEY, SPEC_DOCUMENT, 3),
          worded("ask-1", "ask", KEY),
          block("r9", "requirement", KEY, SPEC_DOCUMENT, 4),
        ],
        [
          treeTuple("shaped", "d1", "r9"),
          treeTuple("shaped", "q1", "r1"),
          treeTuple("shaped", "ask-1", "r9"),
        ]
      ),
      viewer: "alice",
    },
  },
  {
    // The spec's memo first, which Conversation draws no row of, and an agent's decision of the
    // decisions read no node holds, drawn after it.
    name: "the memo and a decision no node holds",
    reads: {
      decisions: decisionsRead([decision("d9")]),
      issue: ISSUE,
      tree: treeOf([
        block("m0", "callout", KEY, SPEC_DOCUMENT, 0),
        ...commentNodes(threads("head-", 3, ["a"])),
      ]),
      viewer: "alice",
    },
  },
  {
    // A message under which a node it produced stands, a child issue, and a comment under a kind
    // the page draws no row of.
    name: "a message's thread context, a child issue and a node under an undrawn kind",
    reads: {
      issue: ISSUE,
      tree: treeOf([
        worded("m1", "message", KEY),
        worded("p1", "prose", "m1"),
        treeNode("CORE-2", "issue", KEY, { text: "A child of the issue" }),
        worded("u1", "unknown_kind", KEY),
        commentNode(readComment("c9", 50), "u1"),
        ...commentNodes(threads("head-", 1, ["a"])),
      ]),
      viewer: "alice",
    },
  },
  {
    // A question that waits on the reader in the third subtree: Conversation opens on it, so its
    // prefix runs on to a screen past it.
    name: "a question that waits on the reader past the first screen",
    reads: {
      asks: [
        {
          ...askRead("q9", "No."),
          answer: null,
          state: "open",
          waiting_on: "human",
          waiting_on_person: "alice",
        },
      ],
      issue: ISSUE,
      tree: treeOf([
        ...commentNodes(threads("head-", 2, ["a"])),
        worded("q9", "ask", KEY),
        ...commentNodes(threads("head-", 3, ["a"], 2)),
      ]),
      viewer: "alice",
    },
  },
];
