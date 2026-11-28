import { afterEach, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { type RenderResult, render, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import { DESKTOP_WIDTH, stubViewport } from "../margin/margin-fixture";
import { issueDetails, KEY, SPEC_DOCUMENT, SPEC_SLUG } from "./decisions-filter/decisions-fixtures";
import { presetPath } from "./issue-address";
import type { TreeNode } from "./issue-tree";
import * as issueTreeModule from "./issue-tree";
import { TWO_THREADS, waitInAct } from "./outline-fixtures";
import * as outlineReads from "./outline-reads";
import { BodySlot } from "./slots/body";
import { ProvidersSlot } from "./slots/providers";
import { AppProviders, commentNodes, inDocument, stubReads, treeOf } from "./slots/stage-fixtures";
import { specSummary } from "./spec-summary";
import { nodesInOrder } from "./tree-keys";
import { treeAnswer, treeNode } from "./tree-read/tree-fixtures";
import { type TreeAnswer, viewKey } from "./tree-read/tree-read";

/**
 * Conversation's body (`slots/body.tsx`) leaves out the memo its own tree holds, and finds it in
 * that tree alone. Conversation's read holds no callout, so on every load the summary's walk of
 * the outline's tree found none, and the body then built the Spec view's whole merged tree
 * (`useIssueTree.ts`' `trees`) inside its own render to look there: 19 to 33 ms of Conversation's
 * render at 1440 px. The body prunes only a node its own tree holds (`presets.ts`'
 * `conversationView`), so a memo found only in the Spec view's tree pruned nothing, and the body
 * draws the same rows without it. The head and the Contents pane still read the summary from that
 * tree (`specSummary`).
 */

// The hook as its module defines it, read before the case's spy stands in for the module's
// export, which every import of it - the body's included - reads from then on.
const useOutlineReadsItself = outlineReads.useOutlineReads;

/** The ids of Conversation's threads, each reply after its head: the rows the body draws of them. */
const THREAD_ROWS = ["head-a", "reply-a", "head-b", "reply-b"];

/** The tree the body was last drawn from, as its reads gave it to the body. */
let drawn: { root?: TreeNode } = {};
let builds: Mock<typeof issueTreeModule.buildIssueTree>;
let stubs: { mockRestore(): void }[] = [];
let restoreViewport: () => void = () => {};

beforeEach(() => {
  drawn = {};
  stubs = [
    ...stubReads(),
    spyOn(api, "listComments").mockResolvedValue([...TWO_THREADS]),
    spyOn(outlineReads, "useOutlineReads").mockImplementation(function useBodyReads(given) {
      const held = useOutlineReadsItself(given);
      drawn.root = held.root;
      return held;
    }),
  ];
  builds = spyOn(issueTreeModule, "buildIssueTree");
  restoreViewport = stubViewport(DESKTOP_WIDTH);
});

afterEach(() => {
  restoreViewport();
  builds.mockRestore();
  for (const stub of stubs) stub.mockRestore();
});

/** How many trees were built from the Spec view's read so far. */
function specBuilds(): number {
  return builds.mock.calls.filter(([reads]) => reads.tree?.view === "spec").length;
}

/** The Spec view's read, held as a load holds it: the spec's first block, a callout, its memo. */
function specRead(): TreeAnswer {
  return treeAnswer(
    [treeNode(KEY, "issue", null), treeNode("memo", "callout", KEY, inDocument(SPEC_DOCUMENT))],
    [],
    { view: "spec" }
  );
}

/**
 * Conversation's body alone at Conversation's address, under the page's providers, with
 * `outline` for Conversation's read and `spec` for the Spec view's read the page holds, once its
 * reads have answered and its rows are drawn: the tree it drew them from, and the rows' ids in
 * their order.
 */
async function drawBody(
  outline: TreeAnswer,
  spec: TreeAnswer
): Promise<{ readonly root: TreeNode; readonly rows: string[]; readonly view: RenderResult }> {
  const issue = issueDetails();
  const route = { key: KEY, kind: "issue" } as const;
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(viewKey(KEY, "spec"), spec);
  stubs.push(
    spyOn(api, "getIssueTree").mockImplementation(async (_key, query = {}) =>
      query.view === undefined ? outline : query.view === "spec" ? spec : treeOf([])
    )
  );
  const view = render(
    <MemoryRouter initialEntries={[presetPath(KEY, "conversation")]}>
      <AppProviders client={client}>
        <ProvidersSlot issue={issue} route={route}>
          <BodySlot issue={issue} route={route} />
        </ProvidersSlot>
      </AppProviders>
    </MemoryRouter>
  );
  const rows = () =>
    [...view.container.querySelectorAll<HTMLElement>("[data-node-row]")].map(
      (row) => row.dataset.nodeId ?? ""
    );
  await waitFor(() => {
    expect(client.isFetching(), "a read of the load is still out").toBe(0);
    expect(drawn.root?.views?.spec, "the outline's tree holds no Spec view's read").toBe(spec);
    expect(rows(), "the body drew no row of Conversation's threads").toEqual(
      expect.arrayContaining(THREAD_ROWS)
    );
  });
  // Long enough for a render the last answer started to have run.
  await waitInAct(50);
  const root = drawn.root;
  if (root === undefined) throw new Error("the body drew no tree");
  return { root, rows: rows(), view };
}

test("Conversation's body draws the same rows and builds no Spec view's tree where its own tree holds no memo", async () => {
  const spec = specRead();
  const { root, rows, view } = await drawBody(treeOf(commentNodes(TWO_THREADS)), spec);
  try {
    expect(
      nodesInOrder(root).filter(({ type }) => type === "callout"),
      "Conversation's tree holds a memo"
    ).toEqual([]);
    expect(rows, "the body drew other rows than Conversation's threads").toEqual(THREAD_ROWS);
    expect(specBuilds(), "the body's render built the Spec view's tree").toBe(0);
    // The summary the head reads is still the Spec view's memo, and finding it builds that
    // view's tree now: so no render built it before, and the spy sees such a build.
    expect(specSummary(root, SPEC_SLUG)?.id, "the Spec view's tree holds no memo").toBe(
      "spec#b-memo"
    );
    expect(specBuilds(), "the summary found the memo with no build of the Spec view's tree").toBe(
      1
    );
  } finally {
    view.unmount();
  }
});

// The memo is the spec's first block where that block is a callout; a callout the read places
// after another block of the spec is no memo (`TreeNode.memo`), and the body draws its row.
test("Conversation's body draws no row of the memo its own tree holds, and draws the spec's other callout", async () => {
  const outline = treeOf([
    treeNode("memo", "callout", KEY, inDocument(SPEC_DOCUMENT)),
    treeNode("note", "callout", KEY, inDocument(SPEC_DOCUMENT, 1)),
    ...commentNodes(TWO_THREADS),
  ]);
  const { root, rows, view } = await drawBody(outline, specRead());
  try {
    expect(
      nodesInOrder(root).map(({ id }) => id),
      "Conversation's tree holds no memo and no other callout"
    ).toEqual(expect.arrayContaining(["spec#b-memo", "spec#b-note"]));
    expect(rows, "the body drew a row of the memo").not.toContain("spec#b-memo");
    expect(rows, "the body drew other rows than the spec's other callout and the threads").toEqual(
      expect.arrayContaining([...THREAD_ROWS, "spec#b-note"])
    );
    expect(rows, "the body drew a row twice, or a row of no node of its tree").toHaveLength(
      THREAD_ROWS.length + 1
    );
    expect(specBuilds(), "the body's render built the Spec view's tree").toBe(0);
  } finally {
    view.unmount();
  }
});
