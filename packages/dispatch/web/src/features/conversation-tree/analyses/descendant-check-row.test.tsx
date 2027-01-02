import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, waitFor, within } from "@testing-library/react";
import { api } from "../../../api/client";
import { DispatchQueryClient } from "../../../api/query-client";
import { NO_NEAR_CARDS } from "../../../lib/near-cards";
import { NoTooltips } from "../../issue-page/NoTooltips";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { buildIssuePath } from "../../refs/page-routes";
import { TreeRowWordsHeld } from "../../refs/tree-row-words";
import { type AssembledTree, assembleTree, firstLineIn } from "../assemble";
import { fieldLabel } from "../check-fields";
import { conversationTreeKey } from "../conversation-tree-key";
import type { ConversationNode, IssueTreeServingCheck } from "../conversation-wire";
import { rowIdOf } from "../row-id";
import { servedRowsOf } from "../steady-rows";
import { DecidedProvider } from "../TreeDecided";
import { type RowHands, TreeRowItem } from "../TreeRow";
import TreeViewTab from "../TreeViewTab";
import { conversationPage, IDS, KEY, nodeId, sampleNodes } from "../tree-fixtures";
import { VIEW_WORDS } from "../views/view-words";
import { CHILD_KEY, servingCheck } from "./analysis-fixtures";
import { withAnalyses } from "./analysis-nodes";

const R1 = `dispatch://requirement/${IDS.r1}`;
const R3 = `dispatch://requirement/${IDS.r3}`;
const ABOVE = `dispatch://requirement/${nodeId(401)}`;
const R1_ROW = rowIdOf("requirement", IDS.r1);
const R3_ROW = rowIdOf("requirement", IDS.r3);
const UNDER_R1 = `${rowIdOf("check", nodeId(400))}/${R1_ROW}`;
const UNDER_R3 = `${rowIdOf("check", nodeId(400))}/${R3_ROW}`;

const HANDS: RowHands = {
  act: () => undefined,
  closeMenu: () => undefined,
  draft: () => undefined,
  holdDatePicker: () => undefined,
  leave: () => undefined,
  menuAct: () => undefined,
  quote: () => undefined,
  show: () => undefined,
  stopAnswer: () => undefined,
};

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function servedBelow(partial: Partial<IssueTreeServingCheck> = {}): ConversationNode[] {
  const check = servingCheck([R1, R3, ABOVE], partial);
  return sampleNodes().map((node) =>
    node.id === IDS.r1 || node.id === IDS.r3 ? { ...node, served_by_descendants: [check] } : node
  );
}

function drawn(
  tree: AssembledTree,
  id: string,
  words: ReadonlyMap<string, string> = new Map()
): HTMLElement {
  const row = tree.rows.get(id);
  if (row === undefined) throw new Error(`the tree holds no row ${id}`);
  const view = render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <TreeRowWordsHeld words={words}>
        <NoTooltips>
          <DecidedProvider value={{ hrefOf: (each) => `#row-${each}`, tree }}>
            <TreeRowItem
              answering={false}
              asked={false}
              depth={row.depth}
              draft=""
              editing={false}
              folded={false}
              hands={HANDS}
              here={undefined}
              issueKey={KEY}
              maySettle
              mayWrite
              menuItems={[]}
              menuOpen={false}
              near={NO_NEAR_CARDS}
              note={undefined}
              parentNode={row.parent}
              pending={false}
              position={1}
              row={row}
              selected={false}
              serves={servedRowsOf(tree).get(id) ?? []}
              siblings={1}
              tabStop
            />
          </DecidedProvider>
        </NoTooltips>
      </TreeRowWordsHeld>
    </QueryClientProvider>
  );
  return view.container.querySelector<HTMLElement>("[role=treeitem]") ?? view.container;
}

test("the row draws the check's words whole, its issue's key linked to that issue, and its other parents: a drawn statement as a link to its row, another by its address", async () => {
  const tree = assembleTree(withAnalyses(servedBelow()));
  const row = drawn(tree, UNDER_R1);
  expect(row.querySelector("[data-tree-words]")?.textContent).toContain(
    "A row test reads both statements and finds the child's check under each one."
  );
  const issue = within(row).getByRole("link", { name: CHILD_KEY });
  expect(issue.getAttribute("href")).toBe(buildIssuePath({ key: CHILD_KEY, kind: "issue" }));
  const serves = row.querySelector<HTMLElement>(`[data-tree-field="${fieldLabel("serves")}"]`);
  const drawnHere = serves?.querySelector(`a[data-tree-select="${R3_ROW}"]`);
  expect(drawnHere?.getAttribute("href")).toMatch(/^#tree-row-/);
  const r3 = tree.rows.get(R3_ROW);
  expect(drawnHere?.textContent).toBe(r3 === undefined ? "" : firstLineIn(tree, r3, 60));
  expect(
    serves?.querySelector(`[data-tree-serves-elsewhere="${ABOVE}"]`)?.textContent,
    "an unread statement draws as its reference"
  ).not.toBe("");
  expect(serves?.querySelector(`a[data-tree-select="${R1_ROW}"]`), "its own parent").toBeNull();
});

test("a statement the check serves that is not drawn here shows its words once the page reads them", async () => {
  const tree = assembleTree(withAnalyses(servedBelow()));
  const words = "The child issue keeps its own statement above this one.";
  const row = drawn(tree, UNDER_R1, new Map([[ABOVE, words]]));
  await waitFor(() =>
    expect(row.querySelector(`[data-tree-serves-elsewhere="${ABOVE}"]`)?.textContent).toBe(words)
  );
});

test("a statement the check serves that is not drawn here shows the first line of the words the read gives with the check", async () => {
  const words = "The child issue's statement, as the read names it.";
  const tree = assembleTree(
    withAnalyses(
      servedBelow({ serves_statements: [{ address: ABOVE, text: `${words}\nIts second line.` }] })
    )
  );
  const row = drawn(tree, UNDER_R1);
  await waitFor(() =>
    expect(row.querySelector(`[data-tree-serves-elsewhere="${ABOVE}"]`)?.textContent).toBe(words)
  );
});

test("a proposed check of a child issue draws no Accept and no Reject, and a check of this issue draws no issue key", () => {
  const tree = assembleTree(withAnalyses(servedBelow({ state: "proposed" })));
  expect(drawn(tree, UNDER_R3).querySelector("[data-tree-acts]")).toBeNull();
  const own = drawn(tree, rowIdOf("check", IDS.c1));
  expect(own.querySelector("[data-tree-acts]"), "a proposed check of this issue").not.toBeNull();
  expect(within(own).queryByRole("link", { name: CHILD_KEY })).toBeNull();
});

test("Verification draws the child issue's check under each statement it serves, marked with its issue, and it waits for nobody here", async () => {
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(conversationTreeKey(KEY), {
    pageParams: [null],
    pages: [conversationPage(servedBelow({ state: "proposed" }))],
  });
  const page = render(
    <QueryClientProvider client={client}>
      <TreeViewTab
        hrefOf={(id) => `#${id}`}
        isClosed={false}
        issueKey={KEY}
        onOpen={() => {}}
        view="verification"
        visible
      />
    </QueryClientProvider>
  );
  try {
    const checksUnder = (statement: string) =>
      [
        ...page.container.querySelectorAll(
          `[data-view-requirement="${statement}"] [data-view-check]`
        ),
      ].map((each) => each.getAttribute("data-view-check"));
    expect(checksUnder(R1_ROW)).toEqual([rowIdOf("check", IDS.c1), UNDER_R1]);
    expect(checksUnder(R3_ROW)).toEqual([rowIdOf("check", IDS.c2), UNDER_R3]);
    const check = page.container.querySelector<HTMLElement>(`[data-view-check="${UNDER_R3}"]`);
    expect(
      check === null
        ? null
        : within(check).getByRole("link", { name: CHILD_KEY }).getAttribute("href")
    ).toBe(buildIssuePath({ key: CHILD_KEY, kind: "issue" }));
    expect(page.container.textContent).toContain(servingCheck([]).text.replaceAll("**", ""));
    const waits = (id: string) =>
      page.container.querySelector(`[data-view-check="${id}"] [data-view-waits]`)?.textContent;
    expect(waits(UNDER_R3)).toBe(VIEW_WORDS.proposed);
    expect(waits(rowIdOf("check", IDS.c2)), "a proposed check of this issue").toBe(
      VIEW_WORDS.waits
    );
  } finally {
    page.unmount();
    asks.mockRestore();
  }
});
