import { afterEach, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, cleanup, render, waitFor } from "@testing-library/react";
import { type ReactNode, useCallback, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import type { Comment, IssueDetails } from "../../api/types";
import { DESKTOP_WIDTH, stubViewport } from "../margin/margin-fixture";
import { useCountsAfterDrawing } from "./counts-after-drawing";
import { issueDetails, KEY } from "./decisions-filter/decisions-fixtures";
import { SLICE_LIMIT_MS } from "./drawn-in-slices";
import { presetPath } from "./issue-address";
import type { TreeNode } from "./issue-tree";
import * as issueTreeModule from "./issue-tree";
import {
  IssueTreeOwnerProvider,
  newTreeBuilds,
  TreeBuildsContext,
  useOwnedIssueTree,
} from "./issue-tree-owner";
import { readComment } from "./outline-fixtures";
import { type ClockByHand, clockByHand, type TasksByHand, tasksByHand } from "./slices-fixtures";
import { ProvidersSlot } from "./slots/providers";
import { AppProviders, commentNodes, stubReads, treeOf } from "./slots/stage-fixtures";
import * as treeDrafts from "./tree-drafts";
import { type TreeAnswer, viewQuery } from "./tree-read/tree-read";

/**
 * A held filter's view's tree is built in the background in slices, as the outline's rest and the
 * Decisions view's tree are (`useIssueTree.ts`' `viewTreeSteps`, `askForViewTree`): the merge of its
 * answer with the outline's in a slice of its own, its plan in one step, then one subtree under the
 * issue a step, each slice a task of its own that ends once `SLICE_MS` is spent and starts no step
 * that would pass `SLICE_LIMIT_MS`, and the tree held once whole, so a later read of it is a
 * lookup. The owner builds it (`issue-tree-owner.tsx`' `useViewTreesBuilt`), and so do the view
 * row's counts, which read Verification's tree (`counts-after-drawing.ts`); the two take up the
 * same slices.
 *
 * Each case lets the load settle, then holds Verification's answer and runs every task that asks
 * for one at a time (`tasksByHand`) on a clock by hand (`clockByHand`), on which each draft a
 * build fills costs 20 ms, three a thread (`slowBuild`): Verification's tree holds the outline's
 * twelve threads as its context (`viewTreeReads`), so it takes 720 ms to build whole. In the
 * owner's case the merge costs 50 ms too (`MERGE_MS`). The control
 * (`jobs/vts-slices-control.patch`) builds the tree in one task again, and both cases fail on that
 * task's length; the control `jobs/vts-merge-control.patch` puts the merge back into the plan's
 * slice, and the owner's case fails on the task that merges and plans, and on its length.
 */

const ISSUE: IssueDetails = issueDetails();

/** Conversation's threads: twelve heads, each with two replies. */
const PAGE_COMMENTS: readonly Comment[] = Array.from({ length: 12 }, (_unused, at) => [
  readComment(`head-${at}`, at * 3 + 1),
  readComment(`reply-${at}a`, at * 3 + 2, `head-${at}`),
  readComment(`reply-${at}b`, at * 3 + 3, `head-${at}`),
]).flat();

/** What the merge of Verification's answer with the outline's costs on the clock by hand, in the
 *  owner's case. */
const MERGE_MS = 50;

/** What one draft a build fills costs on the clock by hand. */
const DRAFT_MS = 20;

// The functions as their modules define them, read before a case's spy stands in for the export.
const stableSourceOfItself = treeDrafts.stableSourceOf;
const outlinePlanItself = issueTreeModule.outlinePlan;

let stubs: { mockRestore(): void }[] = [];
let restoreViewport: () => void = () => {};
let tasks: TasksByHand;
let builds: Mock<typeof issueTreeModule.buildIssueTree>;
/** Puts back what a case's slowed build stood in for (`slowBuild`). */
let restoreBuild: () => void = () => {};

beforeEach(() => {
  stubs = [
    ...stubReads(),
    spyOn(api, "listComments").mockResolvedValue([...PAGE_COMMENTS]),
    spyOn(api, "getIssueTree").mockImplementation(async (_key, query = {}) =>
      query.view === undefined ? treeOf(commentNodes(PAGE_COMMENTS)) : treeOf([])
    ),
  ];
  builds = spyOn(issueTreeModule, "buildIssueTree");
  restoreViewport = stubViewport(DESKTOP_WIDTH);
  tasks = tasksByHand();
});

afterEach(() => {
  cleanup();
  restoreBuild();
  restoreBuild = () => {};
  tasks.restore();
  restoreViewport();
  builds.mockRestore();
  for (const stub of stubs) stub.mockRestore();
});

/** Each draft a build fills from now on costs `DRAFT_MS` on a clock by hand, and is counted. */
function slowBuild(): { readonly clock: ClockByHand; readonly filled: () => number } {
  const clock = clockByHand();
  const cost = spyOn(treeDrafts, "stableSourceOf").mockImplementation((...args) => {
    clock.advance(DRAFT_MS);
    return stableSourceOfItself(...args);
  });
  restoreBuild = () => {
    cost.mockRestore();
    clock.restore();
  };
  return { clock, filled: () => cost.mock.calls.length };
}

/** What a case reads of the page: the owner's tree as the stage reads it, and the view row's
 *  count of Verification's tree, where its counts are drawn. */
interface Drawn {
  counted?: number;
  root?: TreeNode;
}

function StageReader({ drawn }: { readonly drawn: Drawn }): ReactNode {
  const [stageBuilds] = useState(newTreeBuilds);
  return (
    <TreeBuildsContext.Provider value={stageBuilds}>
      <RootReader drawn={drawn} />
    </TreeBuildsContext.Provider>
  );
}

function RootReader({ drawn }: { readonly drawn: Drawn }): ReactNode {
  drawn.root = useOwnedIssueTree(ISSUE).root;
  return null;
}

/** The view row's counts, beside the stage: they count from Verification's tree, which their
 *  first task builds where it is not built yet (`useCountsAfterDrawing`). */
function CountsReader({ drawn }: { readonly drawn: Drawn }): ReactNode {
  const { root } = useOwnedIssueTree(ISSUE);
  const count = useCallback(() => root.views?.trees?.verification?.children.length ?? -1, [root]);
  drawn.counted = useCountsAfterDrawing(root, count);
  return null;
}

/** The page's owner on Conversation's address, with the stage's reader of its tree and, where
 *  `counts` is set, the view row's counts beside the stage. Answers how to unmount it. */
function drawPage(client: QueryClient, drawn: Drawn, counts: boolean): () => void {
  const view = render(
    <MemoryRouter initialEntries={[presetPath(KEY, "conversation")]}>
      <AppProviders client={client}>
        <ProvidersSlot issue={ISSUE} route={{ key: KEY, kind: "issue" }}>
          <IssueTreeOwnerProvider issue={ISSUE}>
            <StageReader drawn={drawn} />
            {counts ? <CountsReader drawn={drawn} /> : null}
          </IssueTreeOwnerProvider>
        </ProvidersSlot>
      </AppProviders>
    </MemoryRouter>
  );
  return () => view.unmount();
}

/** Runs the load's tasks until every read has answered and the outline holds its threads, and
 *  then every task left, so none is held but what a later answer asks for. */
async function settled(client: QueryClient, drawn: Drawn): Promise<void> {
  await waitFor(async () => {
    await tasks.runAll();
    expect(client.isFetching(), "a read of the load is still out").toBe(0);
    expect(
      drawn.root?.children.some((child) => child.id === "head-11"),
      "the outline was never built from the load's reads"
    ).toBe(true);
  });
  await act(async () => {
    await tasks.runAll();
  });
}

/** What the tasks after Verification's answer did: what each spent on the clock by hand, the
 *  trees they built whole (`buildIssueTree`), each with what that build answered, how many drafts
 *  they filled, and in which task, by its place among them, each read of the answer's nodes - the
 *  merge of the answer with the outline's - and each plan of a tree (`outlinePlan`) came. */
interface AfterAnswer {
  readonly built: readonly {
    readonly call: Parameters<typeof issueTreeModule.buildIssueTree>;
    readonly root: TreeNode | undefined;
  }[];
  readonly filled: number;
  readonly merges: readonly number[];
  readonly plans: readonly number[];
  readonly spent: readonly number[];
}

/** Verification's answer, whose nodes cost `ms` on the clock by hand the first time they are read
 *  - by the merge with the outline's answer (`viewTreeReads`) - and say each time they are read
 *  (`read`). */
function mergedAt(clock: ClockByHand, read: () => void, ms: number): TreeAnswer {
  const answer = treeOf([]);
  const nodes = answer.nodes;
  let charged = false;
  Object.defineProperty(answer, "nodes", {
    enumerable: true,
    get: () => {
      read();
      if (!charged) clock.advance(ms);
      charged = true;
      return nodes;
    },
  });
  return answer;
}

/** Holds Verification's answer once the load has settled, its merge costing `mergeMs` on the
 *  clock by hand (`mergedAt`), and runs every task it asks for one at a time, each draft the
 *  builds fill slowed (`slowBuild`). */
async function verificationHeld(
  client: QueryClient,
  drawn: Drawn,
  mergeMs = 0
): Promise<AfterAnswer> {
  await settled(client, drawn);
  const { clock, filled } = slowBuild();
  const from = builds.mock.calls.length;
  // The task running, by its place among those run after the answer; -1 outside them.
  let at = -1;
  const merges: number[] = [];
  const plans: number[] = [];
  const planned = spyOn(issueTreeModule, "outlinePlan").mockImplementation((...args) => {
    plans.push(at);
    return outlinePlanItself(...args);
  });
  try {
    await act(async () => {
      client.setQueryData(
        viewQuery(KEY, "verification").queryKey,
        mergedAt(clock, () => merges.push(at), mergeMs)
      );
    });
    await waitFor(() =>
      expect(drawn.root?.views?.verification, "the owner holds no Verification view").toBeDefined()
    );
    const spent: number[] = [];
    for (let ran = 0; ran < 400; ran += 1) {
      const before = clock.now();
      at = ran;
      if (!(await tasks.runNext())) break;
      spent.push(clock.now() - before);
    }
    at = -1;
    return {
      built: builds.mock.calls.slice(from).map((call, index) => ({
        call,
        root: builds.mock.results[from + index]?.value as TreeNode | undefined,
      })),
      filled: filled(),
      merges,
      plans,
      spent,
    };
  } finally {
    planned.mockRestore();
  }
}

/** Holds that Verification's tree was built in more than one task, none past `SLICE_LIMIT_MS`, and
 *  held once whole; answers that one build. */
function heldInSlices(after: AfterAnswer): AfterAnswer["built"][number] {
  const { built, spent } = after;
  expect(
    spent.filter((ms) => ms > 0).length,
    `Verification's tree was built in one task: the tasks spent ${spent.join(", ")} ms`
  ).toBeGreaterThan(1);
  expect(
    Math.max(...spent),
    `a task that built Verification's tree ran past ${SLICE_LIMIT_MS} ms: ${spent.join(", ")}`
  ).toBeLessThanOrEqual(SLICE_LIMIT_MS);
  expect(built.length, "Verification's tree was not held once whole, and no other tree").toBe(1);
  const [one] = built;
  if (one === undefined) throw new Error("no tree was built after Verification's answer");
  return one;
}

test("a held Verification view's tree is built by the owner in slices of at most 100 ms, holds buildIssueTree's tree of the same reads, and a read after the slices is a lookup", async () => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const drawn: Drawn = {};
  const unmount = drawPage(client, drawn, false);
  try {
    const after = await verificationHeld(client, drawn, MERGE_MS);
    const held = heldInSlices(after);
    // The merge in a task of its own: no task merges Verification's answer and plans its tree.
    const merging = [...new Set(after.merges)];
    expect(merging, "the answer's nodes were read outside the merge's one task").toHaveLength(1);
    expect(
      after.plans,
      `the task that merged Verification's answer with the outline's (${merging.join(", ")}) also made its plan`
    ).toEqual([expect.any(Number)]);
    expect(after.plans[0], "the plan came before the merge, or in its task").toBeGreaterThan(
      merging[0] ?? Number.POSITIVE_INFINITY
    );
    const [reads] = held.call;
    expect(
      reads.tree?.nodes?.some(({ id }) => id === "head-0"),
      "the tree built is not Verification's, with the outline's threads as context"
    ).toBe(true);
    // A read of the tree after the slices: the tree they held, and no draft filled - the clock by
    // hand, still slowed, stands - and no build.
    const before = { builds: builds.mock.calls.length, now: performance.now() };
    const read = drawn.root?.views?.trees?.verification;
    expect(read, "a read after the slices handed another tree than they held").toBe(held.root);
    expect(
      [builds.mock.calls.length - before.builds, performance.now() - before.now],
      "a read after the slices built the tree again"
    ).toEqual([0, 0]);
    expect(
      held.root,
      "the slices held another tree than buildIssueTree builds of the same reads"
    ).toEqual(issueTreeModule.buildIssueTree(reads));
  } finally {
    unmount();
  }
});

test("the view row's counts take up the owner's slices of Verification's tree: no draft is filled twice, and they count from the tree held", async () => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const drawn: Drawn = {};
  const unmount = drawPage(client, drawn, true);
  try {
    const after = await verificationHeld(client, drawn);
    const held = heldInSlices(after);
    const [reads] = held.call;
    // The drafts one build of the same reads fills, on the clock by hand still slowed.
    const before = performance.now();
    issueTreeModule.buildIssueTree(reads);
    expect(
      after.filled,
      "the owner and the counts filled a draft of Verification's tree twice"
    ).toBe((performance.now() - before) / DRAFT_MS);
    expect(drawn.counted, "the counts did not count from Verification's tree").toBe(12);
  } finally {
    unmount();
  }
});
