import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { issueQuery } from "../../api/queries";
import { MarginSlotProvider } from "../issue-page/margin-slot";
import { DESKTOP_WIDTH, stubViewport } from "../margin/margin-fixture";
import { useMarginLayout } from "../margin/useMarginLayout";
import { conversationTreeKey } from "./conversation-wire";
import { conversationPage, KEY, sampleNodes } from "./tree-fixtures";

function draws(viewport: number, path: string, client = new QueryClient()): boolean {
  const restoreViewport = stubViewport(viewport);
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
