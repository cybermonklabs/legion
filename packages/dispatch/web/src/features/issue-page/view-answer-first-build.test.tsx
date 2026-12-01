import { afterEach, beforeAll, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, cleanup, type RenderResult, render, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import type { Comment, DisplayTree, IssueDetails } from "../../api/types";
import { DESKTOP_WIDTH, stubViewport } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { issueDetails, KEY, SPEC_DOCUMENT } from "./decisions-filter/decisions-fixtures";
import { holdSlices } from "./drawn-in-slices";
import { IssueOutlinePage } from "./IssueOutlinePage";
import { presetPath } from "./issue-address";
import * as issueTreeModule from "./issue-tree";
import { readComment } from "./outline-fixtures";
import { CONTROL_LABELS, PRESET_NAMES, type Preset } from "./page-words";
import { clockByHand, type TasksByHand, tasksByHand } from "./slices-fixtures";
import { AppProviders, commentNodes, inDocument, stubReads } from "./slots/stage-fixtures";
import { coverageRead } from "./spec-filter/spec-fixtures";
import * as treeDrafts from "./tree-drafts";
import { treeAnswer, treeNode } from "./tree-read/tree-fixtures";
import type { TreeAnswer } from "./tree-read/tree-read";
import type { IssueTreeView } from "./useIssueTree";
import * as useIssueTreeModule from "./useIssueTree";

/**
 * A filter's view answer that comes during the outline's first build - its first screen's prefix
 * published and the rest built in slices (`outline-first-screen.ts`) - waits for that build, as an
 * answer that changes what the tree reads of it does (`useIssueTree.ts`, its views held beside
 * the built tree): until the first build no tree of the tree read's answer is held, so the view's
 * tree would be built from its answer alone, its statements drawn from it, and built again with
 * the outline's as context, its statements' marks changing then. So no tree of the view's answer
 * alone is built, no statement is drawn before the whole tree's publication, and the view's tree
 * is built once, with the outline's: in the task of its own after the last slice (`useBuiltTree`'s
 * `sliceRest`, `viewTree`), or in the publication where that task did not run. A view answer that
 * comes while the outline is built again over a tree it holds still draws at once
 * (`view-answer-while-building.test.tsx`).
 *
 * The Plan view's read is left out, so no plan task closes the branch for another reason.
 */

const useIssueTreeItself = useIssueTreeModule.useIssueTree;
const MIN_ROW_PX = 28;
const PUBLICATION = "first-screen-publication";
const SPEC_ROW = "[data-spec-statement]";
const THREE = '[data-testid="issue-three-things"]';

function reading(text: string): DisplayTree {
  return { content: [{ content: [{ text, type: "text" }], type: "paragraph" }], type: "doc" };
}

function threads(count: number): Comment[] {
  return Array.from({ length: count }, (_unused, at) => {
    const head = `head-${at}`;
    const minute = at * 3 + 1;
    return [
      { ...readComment(head, minute), body: `The words of ${head}, after OTHER-${at + 1}.` },
      readComment(`reply-${at}a`, minute + 1, head),
      readComment(`reply-${at}b`, minute + 2, head),
    ];
  }).flat();
}

const ISSUE: IssueDetails = issueDetails();
const PAGE_COMMENTS = threads(12);
function statement(id: string, position: number, role?: "query") {
  return {
    ...treeNode(id, "requirement", KEY, {
      ...inDocument(SPEC_DOCUMENT, position),
      text: `**${id.toUpperCase()}.** The page draws ${id}.`,
    }),
    ...(role === undefined ? {} : { role }),
  };
}

/** Conversation's read: the spec's two statements and twelve threads. */
const PAGE_TREE: TreeAnswer = treeAnswer([
  treeNode(KEY, "issue", null),
  statement("r1", 1),
  statement("r2", 2),
  ...commentNodes(PAGE_COMMENTS),
]);

/** Spec's view read: the memo callout and the two statements, the view's own nodes. */
const MEMO_TEXT = "It is a page. It matters to readers. It is done when it draws.";
const SPEC_VIEW: TreeAnswer = treeAnswer(
  [
    treeNode(KEY, "issue", null),
    {
      ...treeNode("memo", "callout", KEY, {
        ...inDocument(SPEC_DOCUMENT, 0),
        text: MEMO_TEXT,
        text_tree: reading(MEMO_TEXT),
      }),
      role: "query" as const,
    },
    statement("r1", 1, "query"),
    statement("r2", 2, "query"),
  ],
  [],
  { view: "spec" }
);

type TreeReadName = "conversation" | "graph" | "plan" | "spec" | "verification" | "decisions";

let tasks: TasksByHand;
let builds: Mock<typeof issueTreeModule.buildIssueTree>;
let stubs: { mockRestore(): void }[] = [];
let restoreViewport: () => void = () => {};
let height: PropertyDescriptor | undefined;
let restoreBuild: () => void = () => {};
let owner: { view: IssueTreeView | undefined };
let log: TreeReadName[] = [];
let held: Map<TreeReadName, ((answer: TreeAnswer) => void)[]> = new Map();

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  owner = { view: undefined };
  log = [];
  held = new Map();
  performance.clearMeasures(PUBLICATION);
  height = Object.getOwnPropertyDescriptor(window, "innerHeight");
  Object.defineProperty(window, "innerHeight", { configurable: true, value: 2 * MIN_ROW_PX });
  tasks = tasksByHand();
  builds = spyOn(issueTreeModule, "buildIssueTree");
  stubs = [
    ...stubReads(),
    spyOn(api, "getIssue").mockResolvedValue(ISSUE),
    spyOn(api, "getIssueCoverage").mockResolvedValue(coverageRead(["r1", "r2"])),
    spyOn(api, "listComments").mockResolvedValue([...PAGE_COMMENTS]),
    spyOn(api, "getMyState").mockResolvedValue({}),
    spyOn(api, "listProjectArchitectureSources").mockResolvedValue([]),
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
        if (warmMount !== true) owner.view = view;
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
  tasks.restore();
  restoreViewport();
  builds.mockRestore();
  if (height === undefined) Reflect.deleteProperty(window, "innerHeight");
  else Object.defineProperty(window, "innerHeight", height);
  for (const stub of stubs.reverse()) stub.mockRestore();
});

const stableSourceOfItself = treeDrafts.stableSourceOf;
function slowBuild(ms: number): void {
  const clock = clockByHand();
  const cost = spyOn(treeDrafts, "stableSourceOf").mockImplementation((...args) => {
    clock.advance(ms);
    return stableSourceOfItself(...args);
  });
  restoreBuild = () => {
    cost.mockRestore();
    clock.restore();
  };
}

function drawPage(address: string): RenderResult {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  return render(
    <MemoryRouter initialEntries={[address]}>
      <AppProviders client={client}>
        <IssueOutlinePage />
      </AppProviders>
    </MemoryRouter>
  );
}

async function answer(read: TreeReadName, with_: TreeAnswer): Promise<void> {
  await waitFor(() => expect(log, `the page sent no ${read} read`).toContain(read));
  const resolve = (held.get(read) ?? []).shift();
  if (resolve === undefined) throw new Error(`no call of the ${read} read is held`);
  await act(async () => resolve(with_));
}

async function control(view: RenderResult, preset: Preset): Promise<HTMLElement> {
  const toolbar = await view.findByRole("toolbar", { name: CONTROL_LABELS.presets });
  return within(toolbar).getByRole("button", { name: PRESET_NAMES[preset] });
}

function wholeHeld(): boolean {
  const view = owner.view;
  return (
    view !== undefined &&
    view.firstScreen === undefined &&
    !view.pending &&
    view.root.children.length > 0
  );
}

/** The Spec view's own builds so far: each tree built from Spec's answer, alone or with the
 *  outline's as context. */
function specBuilds(): string[] {
  return builds.mock.calls
    .filter(([reads]) => reads.tree?.view === "spec")
    .map(([reads]) => {
      const ids = new Set(reads.tree?.nodes?.map(({ id }) => id));
      return `${ids.has("head-0") ? "with-outline" : "answer-alone"}:${reads.targets === undefined ? "no-names" : "names"}:${reads.coverage === undefined ? "no-coverage" : "coverage"}`;
    });
}

/** What the page draws that reads Spec's view tree. */
interface Drawing {
  /** Each statement row of the Spec view, by its outer HTML. */
  readonly rows: string[];
  /** Each "In short" head's words. */
  readonly three: string[];
}

function drawing(view: RenderResult): Drawing {
  return {
    rows: [...view.container.querySelectorAll<HTMLElement>(SPEC_ROW)].map((row) => row.outerHTML),
    three: [...view.container.querySelectorAll<HTMLElement>(THREE)].map(
      (head) => head.textContent ?? ""
    ),
  };
}

test("a Spec answer that comes during the outline's first build waits for it: no tree of its answer alone is built, no statement is drawn before the whole tree's publication, and Spec's tree is built once, with the outline's", async () => {
  slowBuild(20);
  const view = drawPage(presetPath(KEY, "conversation"));
  await answer("conversation", PAGE_TREE);
  for (let ran = 0; ran < 40 && owner.view?.firstScreen === undefined; ran += 1) {
    if (!(await tasks.runNext())) break;
  }
  expect(owner.view?.firstScreen, "no first screen's prefix was published").toBeDefined();
  const spec = await control(view, "spec");
  act(() => spec.click());
  await answer("spec", SPEC_VIEW);
  // Before each task up to the whole tree's publication: the statements Spec has drawn.
  const early: number[] = [];
  for (let ran = 0; ran < 400 && !wholeHeld(); ran += 1) {
    early.push(drawing(view).rows.length);
    if (!(await tasks.runNext())) break;
  }
  expect(wholeHeld(), "the whole tree was never published").toBe(true);
  expect(
    specBuilds().filter((build) => build.startsWith("answer-alone")),
    "a tree of Spec's answer alone was built before the whole tree's publication"
  ).toEqual([]);
  expect(Math.max(0, ...early), "Spec drew statements before the whole tree's publication").toBe(0);
  await tasks.runAll();
  await waitFor(() => expect(drawing(view).rows.length, "Spec drew no statement").toBe(2));
  // Every tree of Spec's answer the page built, from the press on: none of its answer alone, and
  // one with the outline's, whether `viewTree` or the publication built it.
  expect(
    specBuilds().filter((build) => build.startsWith("answer-alone")),
    "a tree of Spec's answer alone was built"
  ).toEqual([]);
  expect(specBuilds(), "Spec's tree was built other than once, with the outline's").toEqual([
    "with-outline:no-names:coverage",
  ]);
  expect(drawing(view).three.join(""), "In short drew no sentence of the memo").toContain(
    "It is a page."
  );
});
