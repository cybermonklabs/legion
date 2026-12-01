import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, cleanup, render, waitFor } from "@testing-library/react";
import { Profiler, useContext, useId } from "react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import type { Comment, IssueDetails } from "../../api/types";
import { DESKTOP_WIDTH, stubViewport } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { issueDetails, KEY } from "./decisions-filter/decisions-fixtures";
import { holdSlices } from "./drawn-in-slices";
import { IssueOutlinePage } from "./IssueOutlinePage";
import { presetPath } from "./issue-address";
import type { TreeNode } from "./issue-tree";
import * as issueTreeOwnerModule from "./issue-tree-owner";
import { readComment } from "./outline-fixtures";
import * as outlineThreadRead from "./outline-thread-read";
import * as presets from "./presets";
import { type TasksByHand, tasksByHand } from "./slices-fixtures";
import { AppProviders, commentNodes, stubReads, treeOf } from "./slots/stage-fixtures";
import * as specSummary from "./spec-summary";
import * as treeKeys from "./tree-keys";
import type { TreeAnswer } from "./tree-read/tree-read";

/**
 * The whole tree's publication after a first screen's prefix holds the publication's commit and
 * nothing else (`useIssueTree.ts`' `publishWhole`): every reader under the stage moves from the
 * prefix to the whole tree in that one commit, and the task works out nothing its readers derive
 * from the whole tree and makes no second commit. The last slice before it (`sliceWhole`,
 * `wholeSteps`) hands the whole tree's addresses to the page - so the names read is asked for and
 * the names store takes them there, a task earlier - and works out the held chip lines' index
 * (`held-chip-lines.tsx`' `chipLinesOf`), `BodySlot`'s view of the tree (`outline-derived.ts`'
 * `outlineView`, with the spec's summary it leaves out) and the thread marks and the waiting
 * question `IssueTree` reads of that view (`threadMarksOf`, `waitingQuestionOf`), each held by
 * the tree, so the publication's render reads them. The stage hears its readers' builds end by
 * listening (`issue-tree-owner.tsx`' `whileTreesBuilt`), so their end makes no commit of its own.
 *
 * Each case holds every task the page asks for (`tasksByHand`) and runs them one at a time, and
 * injects a first screen of two rows through the window's height, so the page's twelve threads
 * hold more than the first screen. What runs inside a task, synchronously, is that task's: each
 * task is wrapped as the scheduler is asked for it, and the functions that work out the derived
 * parts, React's commits (`Profiler`) and the names read are each noted with the task they ran in.
 *
 * The controls (`jobs/pub2-control-<part>.patch`) each put one moved part back into the
 * publication's render or commit, and the suite fails under each: the held chip lines' index
 * (`held-lines`), `BodySlot`'s view (`view`), the thread marks (`threads`), the waiting question
 * (`waiting`, Conversation's case alone, since Graph opens on no question), the whole tree's
 * addresses handed over in the publication rather than the last slice (`names`), and the stage's
 * builds read in a render again (`builds`).
 */

/** The least height a row of the outline is drawn at (`outline-first-screen.ts`' `MIN_ROW_PX`). */
const MIN_ROW_PX = 28;

/** How many rows the injected first screen holds. */
const FIRST_SCREEN_ROWS = 2;

/** The measure the page makes around the whole tree's publication. */
const PUBLICATION = "first-screen-publication";

const ISSUE: IssueDetails = issueDetails();

/** Conversation's threads: twelve heads, each citing another issue, each with two replies. */
const PAGE_COMMENTS: readonly Comment[] = Array.from({ length: 12 }, (_unused, at) => {
  const head = `head-${at}`;
  return [
    { ...readComment(head, at * 3 + 1), body: `The words of ${head}, after OTHER-${at + 1}.` },
    readComment(`reply-${at}a`, at * 3 + 2, head),
    readComment(`reply-${at}b`, at * 3 + 3, head),
  ];
}).flat();

/** The threads' heads: the whole tree's subtrees under the issue. */
const HEADS = PAGE_COMMENTS.filter((comment) => comment.reply_to === null).length;

/** Which read a call of the tree route is. */
type TreeReadName = "conversation" | "graph" | "view";

/** The browser's scheduler as `tasksByHand` stands it in. */
interface Scheduler {
  postTask(
    callback: () => unknown,
    options?: { readonly priority?: string; readonly signal?: AbortSignal }
  ): Promise<unknown>;
}

/** One task the page asked for, by its place in the order the tasks ran, and its callback's name. */
interface RanTask {
  readonly at: number;
  readonly name: string;
}

/** What a case notes, each with the task it ran in (`undefined` outside every task). */
interface Noted {
  /** Each React commit of the page (`Profiler`). */
  commits: (number | undefined)[];
  /** Each work-out of a part the readers derive from the whole tree, by the part. */
  derived: { readonly part: string; readonly task: number | undefined }[];
  /** Each call of the names read that names an address. */
  names: (number | undefined)[];
  /** The task that made the publication's measure. */
  publication: number | undefined;
  /** Each render of a reader of the owner's tree: the reader, whether it stands under the stage,
   *  and whether it was handed the whole tree. */
  readers: {
    readonly reader: string;
    readonly stage: boolean;
    readonly task: number | undefined;
    readonly whole: boolean;
  }[];
  /** The tasks run, in order. */
  ran: RanTask[];
}

let tasks: TasksByHand;
let noted: Noted;
let current: number | undefined;
let stubs: { mockRestore(): void }[] = [];
let restoreViewport: () => void = () => {};
let height: PropertyDescriptor | undefined;
let held: Map<TreeReadName, ((answer: TreeAnswer) => void)[]> = new Map();

// The functions as their modules define them, read before a case's spy stands in for the export.
const useOwnedIssueTreeItself = issueTreeOwnerModule.useOwnedIssueTree;
const nodesInOrderItself = treeKeys.nodesInOrder;
const threadMarksItself = outlineThreadRead.threadMarks;
const presetViewItself = presets.presetView;
const summaryInItself = specSummary.summaryIn;

/** Whether `root` holds the whole tree: every thread's head under the issue. */
function wholeTree(root: TreeNode): boolean {
  return root.children.length === HEADS;
}

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  noted = { commits: [], derived: [], names: [], publication: undefined, readers: [], ran: [] };
  current = undefined;
  held = new Map();
  performance.clearMeasures(PUBLICATION);
  height = Object.getOwnPropertyDescriptor(window, "innerHeight");
  Object.defineProperty(window, "innerHeight", {
    configurable: true,
    value: FIRST_SCREEN_ROWS * MIN_ROW_PX,
  });
  tasks = tasksByHand();
  const scheduler = Reflect.get(globalThis, "scheduler") as Scheduler;
  const postTask = scheduler.postTask.bind(scheduler);
  const measure = performance.measure.bind(performance);
  stubs = [
    ...stubReads(),
    // Each task, as it runs, is the current one, from its start to its end.
    spyOn(scheduler, "postTask").mockImplementation((callback, options) =>
      postTask(() => {
        const at = noted.ran.length;
        noted.ran.push({ at, name: callback.name });
        current = at;
        try {
          return callback();
        } finally {
          current = undefined;
        }
      }, options)
    ),
    spyOn(performance, "measure").mockImplementation((name, ...rest) => {
      if (name === PUBLICATION) noted.publication = current;
      return measure(name, ...rest);
    }),
    spyOn(api, "getIssue").mockResolvedValue(ISSUE),
    spyOn(api, "listComments").mockResolvedValue([...PAGE_COMMENTS]),
    spyOn(api, "getMyState").mockResolvedValue({}),
    spyOn(api, "listProjectArchitectureSources").mockResolvedValue([]),
    spyOn(api, "getReferenceTargets").mockImplementation(async (refs) => {
      if (refs.length > 0) noted.names.push(current);
      return { targets: [] };
    }),
    // Each tree read is held until the case answers it.
    spyOn(api, "getIssueTree").mockImplementation((_key, query = {}) => {
      const read: TreeReadName =
        query.view !== undefined ? "view" : query.kind === undefined ? "graph" : "conversation";
      const answer = Promise.withResolvers<TreeAnswer>();
      held.set(read, [...(held.get(read) ?? []), answer.resolve]);
      return answer.promise;
    }),
    // The parts the readers derive from the whole tree, each noted where it is worked out of the
    // whole tree: the held chip lines' index and the waiting question walk a tree in order, the
    // view prunes it and looks for the spec's summary in it, and the thread marks walk it.
    spyOn(treeKeys, "nodesInOrder").mockImplementation((root) => {
      if (wholeTree(root)) noted.derived.push({ part: "a tree walked in order", task: current });
      return nodesInOrderItself(root);
    }),
    spyOn(outlineThreadRead, "threadMarks").mockImplementation((root) => {
      if (wholeTree(root)) noted.derived.push({ part: "the thread marks", task: current });
      return threadMarksItself(root);
    }),
    spyOn(presets, "presetView").mockImplementation((root, ...rest) => {
      if (wholeTree(root)) noted.derived.push({ part: "BodySlot's view", task: current });
      return presetViewItself(root, ...rest);
    }),
    spyOn(specSummary, "summaryIn").mockImplementation((root, slug) => {
      if (wholeTree(root)) noted.derived.push({ part: "the spec's summary", task: current });
      return summaryInItself(root, slug);
    }),
    // Every reader of the owner's tree, by the reader, whether it stands under the stage, and
    // whether it was handed the whole tree.
    spyOn(issueTreeOwnerModule, "useOwnedIssueTree").mockImplementation(
      function useNotedTree(issue) {
        const reader = useId();
        const stage = useContext(issueTreeOwnerModule.TreeBuildsContext) !== undefined;
        const tree = useOwnedIssueTreeItself(issue);
        noted.readers.push({ reader, stage, task: current, whole: wholeTree(tree.root) });
        return tree;
      }
    ),
  ];
  restoreViewport = stubViewport(DESKTOP_WIDTH);
});

afterEach(() => {
  cleanup();
  holdSlices(false);
  tasks.restore();
  restoreViewport();
  if (height === undefined) Reflect.deleteProperty(window, "innerHeight");
  else Object.defineProperty(window, "innerHeight", height);
  for (const stub of stubs.reverse()) stub.mockRestore();
});

/** The page at `address`, under what the app provides above it, every commit of it noted. */
function drawPage(address: string): void {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  render(
    <Profiler id="page" onRender={() => noted.commits.push(current)}>
      <MemoryRouter initialEntries={[address]}>
        <AppProviders client={client}>
          <IssueOutlinePage />
        </AppProviders>
      </MemoryRouter>
    </Profiler>
  );
}

/** Answers the first held call of `read` with `answer`, inside `act`, and runs no task. */
async function answer(read: TreeReadName, with_: TreeAnswer): Promise<void> {
  await waitFor(() =>
    expect(held.get(read)?.length ?? 0, `the page sent no ${read} read`).toBeGreaterThan(0)
  );
  const resolve = held.get(read)?.shift();
  if (resolve === undefined) throw new Error(`no call of the ${read} read is held`);
  await act(async () => resolve(with_));
}

/** Runs the held tasks one at a time until the whole tree's publication has run and every task
 *  after it, so none is held. */
async function untilPublished(): Promise<number> {
  for (let ran = 0; ran < 400 && noted.publication === undefined; ran += 1) {
    if (!(await tasks.runNext())) break;
  }
  await tasks.runAll();
  if (noted.publication === undefined) throw new Error("the whole tree's publication never ran");
  return noted.publication;
}

/** Loads `address`, answers its outline read `read` with the page's threads, runs every task, and
 *  holds what the case asks of the whole tree's publication, each finding beside what it should
 *  be, so a failure names every finding that differs. */
async function holdsOnlyItsCommit(address: string, read: TreeReadName): Promise<void> {
  drawPage(address);
  await answer(read, treeOf(commentNodes(PAGE_COMMENTS)));
  const publication = await untilPublished();
  const asked = noted.names[0];
  // Each reader under the stage, by the task it was first handed the whole tree in.
  const stage = noted.readers.filter(({ stage: under }) => under);
  const firstWhole = [...new Set(stage.map(({ reader }) => reader))].map(
    (reader) => stage.find((one) => one.reader === reader && one.whole)?.task ?? "never"
  );
  expect(firstWhole.length, "no reader under the stage read the owner's tree").toBeGreaterThan(0);
  expect(
    {
      commitsInThePublicationsTask: noted.commits.filter((task) => task === publication).length,
      derivedInThePublicationsTask: [
        ...new Set(
          noted.derived.filter(({ task }) => task === publication).map(({ part }) => part)
        ),
      ],
      namesReadAskedBeforeThePublication: asked !== undefined && asked < publication,
      namesReadAskedIn: asked === undefined ? "no task" : noted.ran[asked]?.name,
      namesReadsInThePublicationsTask: noted.names.filter((task) => task === publication).length,
      readersUnderTheStageFirstHandedTheWholeTreeElsewhere: firstWhole.filter(
        (task) => task !== publication
      ),
    },
    `what the whole tree's publication (task ${publication} of ${noted.ran.length}) held`
  ).toEqual({
    commitsInThePublicationsTask: 1,
    derivedInThePublicationsTask: [],
    namesReadAskedBeforeThePublication: true,
    namesReadAskedIn: "wholeSlice",
    namesReadsInThePublicationsTask: 0,
    readersUnderTheStageFirstHandedTheWholeTreeElsewhere: [],
  });
}

// Conversation's load: the publication's task holds its one commit, in which every reader under
// the stage moves to the whole tree; the last slice before it asked for the names read.
test("the whole tree's publication of Conversation holds its one commit and works out nothing its readers derive from the tree", async () => {
  await holdsOnlyItsCommit(presetPath(KEY, "conversation"), "conversation");
});

// Graph's own read, as Conversation's.
test("the whole tree's publication of Graph holds its one commit and works out nothing its readers derive from the tree", async () => {
  await holdsOnlyItsCommit(presetPath(KEY, "graph"), "graph");
});
