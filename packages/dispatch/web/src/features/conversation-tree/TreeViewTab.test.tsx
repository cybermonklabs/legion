import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";

import { api } from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import * as assemble from "./assemble";
import { conversationTreeKey } from "./conversation-tree-key";
import type { ConversationNode } from "./conversation-wire";
import TreeViewTab from "./TreeViewTab";
import { conversationPage, KEY, treeNode } from "./tree-fixtures";
import type { TreeViewName } from "./views/TreeView";
import * as views from "./views/tree-views";
import { VIEW_IDS, viewNodes } from "./views/view-fixtures";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const VIEWS: readonly TreeViewName[] = ["spec", "verification", "decisions"];

test("a hidden view draws nothing when the tree changes, the tree is assembled once for all views, and a view is up to date and in its place the moment it is shown", async () => {
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const seed = (nodes: readonly ConversationNode[]) =>
    client.setQueryData(conversationTreeKey(KEY), {
      pageParams: [null],
      pages: [conversationPage(nodes)],
    });
  const nodes = viewNodes();
  seed(nodes);
  const counts = {
    assembled: spyOn(assemble, "assembleTree"),
    decisions: spyOn(views, "decisionEntries"),
    spec: spyOn(views, "specGroups"),
    verification: spyOn(views, "verificationEntries"),
  };
  const calls = () =>
    Object.fromEntries(Object.entries(counts).map(([name, spy]) => [name, spy.mock.calls.length]));
  const clear = () => {
    for (const spy of Object.values(counts)) spy.mockClear();
  };
  const draw = (shown: TreeViewName) => (
    <QueryClientProvider client={client}>
      {VIEWS.map((view) => (
        <TreeViewTab
          hrefOf={(id) => `#${id}`}
          isClosed={false}
          issueKey={KEY}
          key={view}
          onOpen={() => {}}
          view={view}
          visible={view === shown}
        />
      ))}
    </QueryClientProvider>
  );
  const page = render(draw("spec"));
  try {
    const viewOf = (name: TreeViewName) =>
      page.container.querySelector<HTMLElement>(`[data-tree-view="${name}"]`);
    const verification = viewOf("verification");
    expect(verification, "Verification was not drawn when it was first opened").not.toBeNull();
    const question = nodes.find((node) => node.id === VIEW_IDS.q1) ?? null;
    const added = treeNode(
      {
        id: "r-added",
        kind: "requirement",
        made_at: "2026-12-22T09:00:00Z",
        state: "proposed",
        text: "A requirement written while Verification is hidden.",
      },
      question
    );
    const addedRow = assemble.rowIdOf("requirement", added.id);
    clear();
    await act(async () => {
      seed([...nodes, added]);
    });
    await waitFor(() =>
      expect(viewOf("spec")?.querySelector(`[data-view-requirement="${addedRow}"]`)).not.toBeNull()
    );
    expect(calls(), "what one change of the tree assembled and drew").toEqual({
      assembled: 1,
      decisions: 0,
      spec: counts.spec.mock.calls.length,
      verification: 0,
    });
    expect(counts.spec.mock.calls.length, "the shown view did not draw the change").toBeGreaterThan(
      0
    );
    expect(
      verification?.querySelector(`[data-view-requirement="${addedRow}"]`),
      "the hidden view drew the change"
    ).toBeNull();
    clear();
    page.rerender(draw("verification"));
    expect(viewOf("verification"), "showing Verification drew it anew").toBe(verification);
    expect(
      verification?.querySelector(`[data-view-requirement="${addedRow}"]`),
      "Verification was not up to date the moment it was shown"
    ).not.toBeNull();
    expect(calls(), "what showing Verification assembled and drew").toEqual({
      assembled: 0,
      decisions: 0,
      spec: 0,
      verification: counts.verification.mock.calls.length,
    });
  } finally {
    page.unmount();
    for (const spy of Object.values(counts)) spy.mockRestore();
    asks.mockRestore();
  }
});
