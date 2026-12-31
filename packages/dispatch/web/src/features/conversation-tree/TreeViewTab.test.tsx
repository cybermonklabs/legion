import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import { ApiError, api } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { useKeymapScope } from "../shell/keymap";
import * as assemble from "./assemble";
import { conversationTreeKey } from "./conversation-tree-key";
import {
  acceptedNode,
  type ConversationNode,
  type NodeOperation,
  withoutChange,
} from "./conversation-wire";
import TreeViewTab from "./TreeViewTab";
import { conversationPage, KEY, treeNode } from "./tree-fixtures";
import { TREE_WORDS } from "./tree-words";
import type { TreeViewName } from "./views/TreeView";
import * as views from "./views/tree-views";
import { VIEW_IDS, VIEW_ROWS, viewNodes, withChange } from "./views/view-fixtures";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const VIEWS: readonly TreeViewName[] = ["spec", "verification", "decisions"];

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
      view?.querySelector("[data-view-group]")?.previousElementSibling,
      "the first group no longer stands first, so its top line shows under the line"
    ).toBeNull();
    const group = view?.querySelector("[data-view-group]");
    expect(
      group != null &&
        (line.compareDocumentPosition(group) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0,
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

function InIssue({ children }: { readonly children: ReactNode }): ReactNode {
  useKeymapScope("issue");
  return children;
}

const R2_ADDRESS = `dispatch://requirement/${VIEW_IDS.r2}`;
const R2_WORDS = "The Spec shows beside each requirement the person's words that caused it.";
const R2_CHANGE = "The Spec shows the person's words above each requirement.";

async function withSpec(
  body: (spec: {
    readonly sent: NodeOperation[][];
    readonly serve: (nodes: readonly ConversationNode[]) => void;
    readonly answer: (reply: () => { revision: string; state: string }) => void;
    readonly words: (part: "change" | "requirement") => string | undefined;
    readonly press: (name: string) => Promise<void>;
    readonly undo: () => Promise<void>;
    readonly said: () => string | null | undefined;
  }) => Promise<void>
): Promise<void> {
  let nodes: readonly ConversationNode[] = withChange(VIEW_IDS.r2, {
    revision: "48",
    text: R2_CHANGE,
  });
  let held = Promise.withResolvers<() => { revision: string; state: string }>();
  const sent: NodeOperation[][] = [];
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
  const get = spyOn(api, "get").mockImplementation((async (path: string) => {
    if (path !== "/api/v2/issues/{key}/tree") throw new ApiError(404, { code: "NOT_FOUND" });
    return conversationPage(nodes);
  }) as never);
  const send = spyOn(api, "send").mockImplementation((async (request: { body: unknown }) => {
    const { ops } = request.body as { ops: NodeOperation[] };
    sent.push(ops);
    const reply = await held.promise;
    held = Promise.withResolvers();
    const result = reply();
    return { nodes: ops.map((op) => ({ ...result, address: op.node })) };
  }) as never);
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const user = userEvent.setup();
  const page = render(
    <QueryClientProvider client={client}>
      <KeymapProvider>
        <InIssue>
          <TreeViewTab
            hrefOf={(id) => `#${id}`}
            isClosed={false}
            issueKey={KEY}
            onOpen={() => {}}
            view="spec"
            visible
          />
        </InIssue>
      </KeymapProvider>
    </QueryClientProvider>
  );
  const part = (name: "change" | "requirement") =>
    page.container.querySelector<HTMLElement>(`[data-view-${name}="${VIEW_ROWS.r2}"]`);
  try {
    await waitFor(() => expect(part("change")).not.toBeNull());
    await body({
      answer: (reply) => held.resolve(reply),
      press: async (name) => {
        const change = part("change");
        if (change === null) throw new Error("the Spec draws no change to decide");
        await user.click(within(change).getByRole("button", { name }));
      },
      said: () => part("change")?.querySelector('[role="status"]')?.textContent,
      sent,
      serve: (given) => {
        nodes = given;
      },
      undo: () => user.keyboard("{Control>}z{/Control}"),
      words: (name) => part(name)?.textContent ?? undefined,
    });
  } finally {
    page.unmount();
    await act(() => Bun.sleep(0));
    for (const spy of [asks, get, send]) spy.mockRestore();
  }
}

const onlyR2 = (
  nodes: readonly ConversationNode[],
  by: (node: ConversationNode) => ConversationNode
) => nodes.map((node) => (node.id === VIEW_IDS.r2 ? by(node) : node));

for (const { act: name, decided, op, words } of [
  { act: "accept", decided: withoutChange, op: "settle", words: R2_CHANGE },
  { act: "reject", decided: acceptedNode, op: "delete", words: R2_WORDS },
] as const) {
  test(`in the Spec, ${name} of a change draws its outcome before the answer in one write, and Ctrl+Z makes the change wait again beside the accepted words`, async () => {
    const waiting = withChange(VIEW_IDS.r2, { revision: "48", text: R2_CHANGE });
    await withSpec(async (spec) => {
      expect(spec.words("requirement")).toContain(R2_WORDS);
      expect(spec.words("change")).toContain(R2_CHANGE);
      await spec.press(TREE_WORDS.acts[name]);
      expect(spec.words("change"), "drawn before the answer").toBeUndefined();
      expect(spec.words("requirement")).toContain(words);
      expect(spec.sent).toEqual([[{ node: R2_ADDRESS, op, revision: "48" }]]);
      spec.serve(onlyR2(waiting, (node) => ({ ...decided(node), revision: "60" })));
      spec.answer(() => ({ revision: "60", state: "settled" }));
      await waitFor(async () => {
        await spec.undo();
        expect(spec.sent).toHaveLength(2);
      });
      expect(spec.sent[1]).toEqual([{ node: R2_ADDRESS, op: "restore", revision: "60" }]);
      expect(spec.words("requirement")).toContain(R2_WORDS);
      expect(spec.words("change")).toContain(R2_CHANGE);
      spec.serve(onlyR2(waiting, (node) => ({ ...node, revision: "61" })));
      spec.answer(() => ({ revision: "61", state: "proposed" }));
      await act(() => Bun.sleep(0));
      expect(spec.words("change")).toContain(R2_CHANGE);
    });
  });
}

test("in the Spec, a refused Accept puts the change back with the reason", async () => {
  await withSpec(async (spec) => {
    await spec.press(TREE_WORDS.acts.accept);
    spec.answer(() => {
      throw new ApiError(409, { code: "NODE_CHANGED", error: "The node changed." });
    });
    await waitFor(() => expect(spec.said()).toBe(TREE_WORDS.notes.changed));
    expect(spec.words("change")).toContain(R2_CHANGE);
    expect(spec.words("requirement")).toContain(R2_WORDS);
  });
});
