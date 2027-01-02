import { beforeAll, expect, spyOn, test } from "bun:test";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { api } from "../../api/client";
import { standingResultsQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import * as assemble from "./assemble";
import { conversationTreeKey } from "./conversation-tree-key";
import type { ConversationNode } from "./conversation-wire";
import { rowIdOf } from "./row-id";
import TreeViewTab from "./TreeViewTab";
import { conversationPage, KEY, treeNode } from "./tree-fixtures";
import { TREE_WORDS } from "./tree-words";
import type { TreeViewName } from "./views/TreeView";
import * as views from "./views/tree-views";
import { stepHref, VIEW_IDS, viewNodes, viewStep } from "./views/view-fixtures";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const VIEWS: readonly TreeViewName[] = ["spec", "verification", "plan", "decisions"];

const PLAN = {
  hrefOf: stepHref,
  onOpen: () => {},
  steps: [viewStep("t1", "Draw the rows.", [VIEW_IDS.r1])],
};

test("a hidden view draws nothing when the tree changes, the tree is assembled once for all views, and a view is up to date and in its place the moment it is shown", async () => {
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const seed = (nodes: readonly ConversationNode[]) =>
    client.setQueryData(conversationTreeKey(KEY), {
      pageParams: [null],
      pages: [conversationPage(nodes)],
    });
  const nodes = viewNodes();
  seed(nodes);
  client.setQueryData(standingResultsQuery(KEY, true).queryKey, {
    checks: [],
    issue: KEY,
    verification_artifact_id: "",
  });
  const counts = {
    assembled: spyOn(assemble, "assembleTree"),
    decisions: spyOn(views, "decisionEntries"),
    plan: spyOn(views, "planEntries"),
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
          plan={view === "plan" ? PLAN : undefined}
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
    const addedRow = rowIdOf("requirement", added.id);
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
      plan: 0,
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
      plan: 0,
      spec: 0,
      verification: counts.verification.mock.calls.length,
    });
  } finally {
    page.unmount();
    for (const spy of Object.values(counts)) spy.mockRestore();
    asks.mockRestore();
  }
});

interface FailingTree {
  readonly client: QueryClient;
  readonly reads: () => number;
  readonly refuse: (refused: boolean) => void;
  readonly view: () => HTMLElement | null;
  readonly restore: () => void;
}

function drawSpec(nodes: readonly ConversationNode[] | undefined): FailingTree {
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
  let refused = nodes === undefined;
  let reads = 0;
  const get = spyOn(api, "get").mockImplementation((async (path: string) => {
    if (path !== "/api/v2/issues/{key}/tree") throw new Error(`no read of ${path} here`);
    reads += 1;
    if (refused) throw new Error("the tree read failed");
    return conversationPage(nodes ?? viewNodes());
  }) as never);
  const client = new DispatchQueryClient({
    defaultOptions: {
      queries: { retry: false, retryDelay: 0, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  client.setQueryData(standingResultsQuery(KEY, true).queryKey, {
    checks: [],
    issue: KEY,
    verification_artifact_id: "",
  });
  if (nodes !== undefined) {
    client.setQueryData(conversationTreeKey(KEY), {
      pageParams: [null],
      pages: [conversationPage(nodes)],
    });
  }
  const page = render(
    <QueryClientProvider client={client}>
      <TreeViewTab
        hrefOf={(id) => `#${id}`}
        isClosed={false}
        issueKey={KEY}
        onOpen={() => {}}
        view="spec"
        visible
      />
    </QueryClientProvider>
  );
  return {
    client,
    reads: () => reads,
    refuse: (now) => {
      refused = now;
    },
    restore: () => {
      page.unmount();
      get.mockRestore();
      asks.mockRestore();
    },
    view: () => page.container.querySelector<HTMLElement>('[data-tree-view="spec"]'),
  };
}

async function readFails(client: QueryClient): Promise<void> {
  await act(async () => {
    await client.refetchQueries({ queryKey: conversationTreeKey(KEY) });
  });
  expect(client.getQueryState(conversationTreeKey(KEY))?.status, "the read did not fail").toBe(
    "error"
  );
}

test("a view of an empty tree that was read stays when a later read fails", async () => {
  const drawn = drawSpec([]);
  try {
    const view = drawn.view();
    expect(view, "the view of the empty tree was not drawn").not.toBeNull();
    drawn.refuse(true);
    await readFails(drawn.client);
    expect(
      screen.queryByText(TREE_WORDS.failed),
      "the view gave its place to the error"
    ).toBeNull();
    expect(drawn.view(), "the view left the page").toBe(view);
  } finally {
    drawn.restore();
  }
});

test("a first read that fails shows the error in the view's place with Retry, and Retry draws the view", async () => {
  const drawn = drawSpec(undefined);
  try {
    const failed = await screen.findByText(TREE_WORDS.failed);
    expect(drawn.view()).toBeNull();
    const reads = drawn.reads();
    drawn.refuse(false);
    await userEvent.setup().click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(drawn.view()).not.toBeNull());
    expect(failed.isConnected, "the error stayed after the tree was read").toBe(false);
    expect(drawn.reads()).toBe(reads + 1);
  } finally {
    drawn.restore();
  }
});

test("a later read that fails keeps the view and says so in one line with Retry above it; Retry reads the tree and the line leaves", async () => {
  const drawn = drawSpec(viewNodes());
  try {
    const view = drawn.view();
    const first = view?.querySelector("[data-view-requirement]");
    expect(first, "the view drew no requirement").not.toBeNull();
    expect(
      view?.querySelector("[data-tree-refresh]"),
      "a line stood before any read failed"
    ).toBeNull();
    drawn.refuse(true);
    await readFails(drawn.client);
    const line = await waitFor(() => {
      const found = screen
        .queryByText(TREE_WORDS.refreshFailed)
        ?.closest<HTMLElement>("[role=alert]");
      if (found == null) throw new Error("no line says that the tree could not be refreshed");
      return found;
    });
    expect(drawn.view()).toBe(view);
    expect(view?.querySelector("[data-view-requirement]")).toBe(first);
    expect(
      first?.parentElement?.previousElementSibling,
      "the first requirement no longer stands first, so a group's top line shows under the line"
    ).toBeNull();
    expect(
      first != null &&
        (line.compareDocumentPosition(first) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0,
      "the line does not stand above the view"
    ).toBe(true);
    const reads = drawn.reads();
    drawn.refuse(false);
    await userEvent.setup().click(within(line).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(screen.queryByText(TREE_WORDS.refreshFailed)).toBeNull());
    expect(drawn.reads()).toBe(reads + 1);
    expect(view?.querySelector("[data-tree-refresh]"), "the line stayed after the read").toBeNull();
    expect(view?.querySelector("[data-view-requirement]")).toBe(first);
  } finally {
    drawn.restore();
  }
});
