import { expect, test } from "bun:test";
import type { Artifact } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook, waitFor } from "@testing-library/react";
import { http } from "msw";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { answerRequests } from "../../__tests__/network";
import { issueQuery, whoAmIQuery } from "../../api/queries";
import {
  type TreeIssue,
  useConversationHere,
  useThreadsHere,
} from "../conversation-tree/tree-here";
import { keepLines, type Line } from "../conversation-tree/tree-lines";
import { conversationTreeQuery } from "../conversation-tree/useConversationTree";
import { useConversationPage, useThreadsRuledOut } from "./conversation-switch";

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
  client.setQueryData(issueQuery(KEY).queryKey, { ...issue, key: KEY } as never);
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
        threads: page.threads,
        threadsRuledOut: useThreadsRuledOut(search),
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

const TODAY: Choice = {
  shellTree: false,
  threads: false,
  threadsRuledOut: true,
  tree: false,
  views: "today",
};
const TREE: Choice = {
  shellTree: true,
  threads: true,
  threadsRuledOut: false,
  tree: true,
  views: "tree",
};

test("with the tree turned off, an issue with no parent that works in its tree draws today's page and no Threads tab, whatever the reader stored; ?conversation=tree still draws the tree, and ?threads=1 the Threads tab", () => {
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
    "off, ?threads=1": { ...TODAY, threads: true, threadsRuledOut: false },
    "on, nothing asked": TREE,
  });
});

test("a first read of the tree that gets no answer shows today's page, and each later try leaves it there while it is out", async () => {
  window.localStorage.removeItem(STORED);
  const client = new QueryClient({ defaultOptions: { queries: { retryDelay: 1 } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const later = Promise.withResolvers<void>();
  let waits = false;
  answerRequests(
    http.get(`/api/v2/issues/${KEY}/tree`, async () => {
      if (waits) await later.promise;
      return Response.json({ error: "Dispatch is starting" }, { status: 503 });
    })
  );
  const child: TreeIssue = { closed_at: null, conversation_nodes: false, parent: "CORE-9" };
  const spec = { versions: [{ number: 1, size: 20 }] } as Artifact;
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const hook = renderHook(
    () => useConversationPage(KEY, child, { spec, verification: undefined }, "?conversation=tree"),
    { wrapper }
  );
  const { queryKey } = conversationTreeQuery(KEY);
  try {
    expect(hook.result.current).toMatchObject({
      threads: undefined,
      tree: undefined,
      views: "wait",
    });
    await waitFor(() => expect(client.getQueryState(queryKey)?.status).toBe("error"));
    const drawn = hook.result.current;
    expect(drawn.tree).toBeDefined();
    expect(drawn.views).toBe("today");
    waits = true;
    void client.refetchQueries({ queryKey });
    await waitFor(() => expect(client.getQueryState(queryKey)?.fetchStatus).toBe("fetching"));
    hook.rerender();
    expect(hook.result.current).toEqual(drawn);
  } finally {
    hook.unmount();
    later.resolve();
    client.clear();
  }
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

function unknownAt(search: string, stored: { page?: string; conversation?: string }): boolean {
  const pages = "dispatch.issue.page:alice";
  if (stored.page === undefined) window.localStorage.removeItem(pages);
  else window.localStorage.setItem(pages, stored.page);
  if (stored.conversation === undefined) window.localStorage.removeItem(STORED);
  else window.localStorage.setItem(STORED, stored.conversation);
  const client = new QueryClient();
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(issueQuery(KEY).queryKey, { ...TOP, key: KEY } as never);
  const pathname = `/issues/${KEY}/threads`;
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[pathname + search]}>{children}</MemoryRouter>
    </QueryClientProvider>
  );
  const hook = renderHook(
    () => [
      useThreadsHere(pathname, search).unknownToShell,
      useConversationHere(pathname, search).unknownToShell,
    ],
    { wrapper }
  );
  try {
    const [threads, shell] = hook.result.current;
    expect(shell, `the shell and the Threads answer at ${search}`).toBe(threads);
    return threads === true;
  } finally {
    hook.unmount();
    window.localStorage.removeItem(pages);
  }
}

test("the shell knows a Threads address where the page draws the Threads tab, and on the new page, and no other", () => {
  expect({
    "today stored": unknownAt("", { conversation: "today" }),
    "today stored, ?threads=1": unknownAt("?threads=1", { conversation: "today" }),
    "today stored, ?conversation=tree": unknownAt("?conversation=tree", { conversation: "today" }),
    "the rule": unknownAt("", {}),
    "the new page stored": unknownAt("", { conversation: "today", page: "outline" }),
  }).toEqual({
    "today stored": true,
    "today stored, ?threads=1": false,
    "today stored, ?conversation=tree": false,
    "the rule": false,
    "the new page stored": false,
  });
});
