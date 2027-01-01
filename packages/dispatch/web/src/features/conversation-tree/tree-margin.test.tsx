import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { issueQuery, whoAmIQuery } from "../../api/queries";
import { MarginSlotProvider } from "../issue-page/margin-slot";
import { DESKTOP_WIDTH, stubViewport } from "../margin/margin-fixture";
import { useMarginLayout } from "../margin/useMarginLayout";
import { conversationTreeKey } from "./conversation-tree-key";
import { conversationPage, IDS, KEY, sampleNodes, treeNode } from "./tree-fixtures";

function draws(viewport: number, path: string, client = new QueryClient()): boolean {
  const restoreViewport = stubViewport(viewport);
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <MarginSlotProvider drawer={undefined}>{children}</MarginSlotProvider>
      </MemoryRouter>
    </QueryClientProvider>
  );
  const hook = renderHook(() => useMarginLayout({}).draws, { wrapper });
  try {
    return hook.result.current;
  } finally {
    hook.unmount();
    restoreViewport();
  }
}

const ROUTES = [
  ["the Inbox", "/"],
  ["Settings", "/settings"],
  ["the agents", "/agents"],
  ["a project's issue list", "/projects/CORE/issues"],
  ["a person", "/people/alice"],
  ["an issue", "/issues/CORE-1"],
  ["an issue's dashboard", "/issues/CORE-1/dashboard"],
  ["an issue's conversation", "/issues/CORE-1/conversation"],
  ["a project document", "/projects/CORE/documents/design-language"],
  ["the conversation tree", "/issues/CORE-1/conversation?conversation=tree"],
] as const;

test("below the compact width the margin is drawn on every route but the conversation tree, as before on the rest", () => {
  for (const viewport of [390, 1024]) {
    expect(ROUTES.map(([name, path]) => [name, draws(viewport, path)])).toEqual(
      ROUTES.map(([name]) => [name, name !== "the conversation tree"])
    );
  }
});

test("at a desktop width the margin is drawn only on issue and document routes, and not on the conversation tree", () => {
  const drawn: readonly string[] = [
    "an issue",
    "an issue's dashboard",
    "an issue's conversation",
    "a project document",
  ];
  expect(ROUTES.map(([name, path]) => [name, draws(DESKTOP_WIDTH, path)])).toEqual(
    ROUTES.map(([name]) => [name, drawn.includes(name)])
  );
});

test("on a child issue whose tree is empty, or whose read is in flight, the switch draws today's page, margin included; a parent issue, or a child with a tree, draws the tree with no margin", () => {
  const path = `/issues/${KEY}/conversation?conversation=tree`;
  const known = (parent: string | null, nodes: ReturnType<typeof sampleNodes> | undefined) => {
    const client = new QueryClient();
    client.setQueryData(issueQuery(KEY).queryKey, { key: KEY, parent } as never);
    if (nodes !== undefined) {
      client.setQueryData(conversationTreeKey(KEY), {
        pageParams: [null],
        pages: [conversationPage(nodes)],
      });
    }
    return client;
  };
  expect([
    draws(DESKTOP_WIDTH, path, known("CORE-0", [])),
    draws(DESKTOP_WIDTH, path, known("CORE-0", sampleNodes())),
    draws(DESKTOP_WIDTH, path, known("CORE-0", undefined)),
    draws(DESKTOP_WIDTH, path, known(null, [])),
    draws(390, path, known("CORE-0", [])),
  ]).toEqual([true, false, true, false, true]);
});

test("in the Spec, Verification and Decisions views the switch keeps today's margin wherever the written document is drawn, beside a requirement of the tree too, and draws none where the issue has no written spec", () => {
  const known = (specSize: number, nodes: ReturnType<typeof sampleNodes> | undefined) => {
    const client = new QueryClient();
    client.setQueryData(issueQuery(KEY).queryKey, {
      artifacts: [{ id: "spec-1", versions: [{ number: 1, size: specSize }] }],
      key: KEY,
      parent: null,
      primary_artifact_id: "spec-1",
    } as never);
    if (nodes !== undefined) {
      client.setQueryData(conversationTreeKey(KEY), {
        pageParams: [null],
        pages: [conversationPage(nodes)],
      });
    }
    return client;
  };
  const post = treeNode({ id: IDS.post, kind: "comment", text: "An invented post." });
  for (const tab of ["spec", "verification", "decisions"]) {
    const path = `/issues/${KEY}/${tab}?conversation=tree`;
    expect([
      draws(DESKTOP_WIDTH, path, known(40, [])),
      draws(DESKTOP_WIDTH, path, known(40, [post])),
      draws(DESKTOP_WIDTH, path, known(40, undefined)),
      draws(DESKTOP_WIDTH, path, known(40, sampleNodes())),
      draws(DESKTOP_WIDTH, path, known(0, [])),
    ]).toEqual([true, true, true, true, false]);
  }
});

test("with no stored choice, the rule draws the tree, and no margin, on an issue with no parent that is not done; a child or a done issue keeps today's margin, and so do the views where the tree holds no work and a spec is written; with no written spec the views draw the tree, and no margin", () => {
  window.localStorage.removeItem("dispatch.conversation.page:alice");
  const known = (parent: string | null, closedAt: string | null, specSize?: number) => {
    const client = new QueryClient();
    client.setQueryData(issueQuery(KEY).queryKey, {
      ...(specSize === undefined
        ? {}
        : {
            artifacts: [{ id: "spec-1", versions: [{ number: 1, size: specSize }] }],
            primary_artifact_id: "spec-1",
          }),
      closed_at: closedAt,
      key: KEY,
      parent,
    } as never);
    return client;
  };
  const conversation = `/issues/${KEY}/conversation`;
  expect([
    draws(DESKTOP_WIDTH, conversation, known(null, null)),
    draws(DESKTOP_WIDTH, conversation, known("CORE-0", null)),
    draws(DESKTOP_WIDTH, conversation, known(null, "2026-12-20T10:00:00Z")),
    draws(DESKTOP_WIDTH, `${conversation}?conversation=today`, known(null, null)),
    draws(DESKTOP_WIDTH, `/issues/${KEY}/spec`, known(null, null, 40)),
    draws(DESKTOP_WIDTH, `/issues/${KEY}/spec`, known(null, null)),
  ]).toEqual([false, true, true, true, true, false]);
});
