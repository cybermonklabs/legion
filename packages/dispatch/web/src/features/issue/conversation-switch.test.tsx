import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { issueQuery, whoAmIQuery } from "../../api/queries";
import { type TreeIssue, useConversationHere } from "../conversation-tree/tree-here";
import { keepLines, type Line } from "../conversation-tree/tree-lines";
import { useConversationPage } from "./conversation-switch";

const KEY = "CORE-1";
const STORED = "dispatch.conversation.page:alice";
const NOTHING_WRITTEN = { spec: undefined, verification: undefined };
const TOP: TreeIssue = { closed_at: null, conversation_nodes: true, parent: null };

function choiceOn(treeOff: boolean, stored: string | null, search: string, issue = TOP) {
  if (stored === null) window.localStorage.removeItem(STORED);
  else window.localStorage.setItem(STORED, stored);
  const client = new QueryClient();
  client.setQueryData(whoAmIQuery().queryKey, {
    event_head: "0",
    kind: "user",
    login: "alice",
    ...(treeOff ? { conversation_tree_off: true as const } : {}),
  });
  client.setQueryData(issueQuery(KEY, true).queryKey, { ...issue, key: KEY } as never);
  const pathname = `/issues/${KEY}/conversation`;
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[pathname + search]}>{children}</MemoryRouter>
    </QueryClientProvider>
  );
  const hook = renderHook(
    () => {
      const page = useConversationPage(KEY, issue, NOTHING_WRITTEN, search);
      return {
        shellTree: useConversationHere(pathname, search).tree,
        tree: page.tree,
        views: page.views,
      };
    },
    { wrapper }
  );
  try {
    return hook.result.current;
  } finally {
    hook.unmount();
  }
}

type Choice = ReturnType<typeof choiceOn>;

const TODAY: Choice = { shellTree: false, tree: false, views: "today" };
const TREE: Choice = { shellTree: true, tree: true, views: "tree" };

test("with the tree turned off, an issue with no parent that works in its tree draws today's Conversation, whatever the reader stored or ?threads=1 asks; ?conversation=tree still draws the tree", () => {
  expect({
    "off, nothing asked": choiceOn(true, null, ""),
    "off, a stored tree": choiceOn(true, "tree", ""),
    "off, a stored today": choiceOn(true, "today", ""),
    "off, ?conversation=tree": choiceOn(true, null, "?conversation=tree"),
    "off, ?threads=1": choiceOn(true, null, "?threads=1"),
    "on, nothing asked": choiceOn(false, null, ""),
  }).toEqual({
    "off, nothing asked": TODAY,
    "off, a stored tree": TODAY,
    "off, a stored today": TODAY,
    "off, ?conversation=tree": TREE,
    "off, ?threads=1": TODAY,
    "on, nothing asked": TREE,
  });
});

test("a closed issue with nothing in its tree draws the tree while this browser holds a line that is not saved, and today's page once it is", () => {
  const closed = { ...TOP, closed_at: "2026-09-12T10:00:00Z", conversation_nodes: false };
  const line: Line = {
    after: null,
    key: "line:closed",
    kind: "question",
    parent: null,
    text: "Which photo comes first?",
  };
  const treeWith = (lines: readonly Line[]) => {
    keepLines("alice", KEY, lines);
    const { shellTree, tree } = choiceOn(false, null, "", closed);
    return { shellTree, tree };
  };
  try {
    expect({
      "no line": treeWith([]),
      "a line that is not saved": treeWith([line]),
      "the same line, saved": treeWith([{ ...line, savedText: line.text }]),
    }).toEqual({
      "no line": { shellTree: false, tree: false },
      "a line that is not saved": { shellTree: true, tree: true },
      "the same line, saved": { shellTree: false, tree: false },
    });
  } finally {
    keepLines("alice", KEY, []);
  }
});
