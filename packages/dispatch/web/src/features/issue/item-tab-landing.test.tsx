import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";

import { currentRead } from "../../__tests__/kept-page";
import { ApiError, api } from "../../api/client";
import { conversationTreeKey } from "../conversation-tree/conversation-tree-key";
import { conversationPage, IDS, KEY, sampleNodes } from "../conversation-tree/tree-fixtures";
import { buildIssuePath, type IssueRoute, treeRowPath } from "../refs/page-routes";
import type { ConversationPage } from "./conversation-switch";
import { type ItemTabLanding, useItemTabLanding } from "./item-tab-landing";
import type { ItemLanding } from "./useItemLanding";

const TREE: Pick<ConversationPage, "threads" | "tree"> = { threads: true, tree: true };
const OUTSIDE = "a-ask-nowhere";

const ask = (id: string): IssueRoute => ({ id, key: KEY, kind: "ask" });
const thread = (record: string): ItemTabLanding => ({
  kind: "opens",
  to: buildIssuePath({ key: KEY, kind: "threads", record }),
});
const row = (id: string): ItemTabLanding => ({ kind: "opens", to: treeRowPath(KEY, id) });

function landAt(
  route: IssueRoute,
  {
    held = true,
    landing,
    page = TREE,
    state = null,
  }: {
    held?: boolean;
    landing?: ItemLanding;
    page?: typeof TREE;
    state?: unknown;
  } = {}
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retryDelay: 1, staleTime: Number.POSITIVE_INFINITY } },
  });
  if (held) {
    client.setQueryData(conversationTreeKey(KEY), {
      pageParams: [null],
      pages: [conversationPage(sampleNodes())],
    });
  }
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const { rerender, result } = renderHook(
    (at: IssueRoute) => {
      const turn: ItemLanding = { id: "id" in at ? at.id : "", kind: "turn", read: currentRead };
      return useItemTabLanding(at, landing ?? turn, page, { search: "", state });
    },
    { initialProps: route, wrapper }
  );
  return { client, go: rerender, result };
}

test("an item the tree holds opens at its row, and one it does not hold opens its thread", () => {
  expect(landAt(ask(IDS.q1)).result.current).toEqual(row(`ask/${IDS.q1}`));
  expect(landAt(ask(OUTSIDE)).result.current).toEqual(thread(OUTSIDE));
  expect(
    landAt(ask(IDS.post)).result.current,
    "a comment's id under another kind names no row of the tree"
  ).toEqual(thread(IDS.post));
});

test("an item of a document that the tree holds opens at its row, and in the document where the reader asks for that", () => {
  const landing: ItemLanding = { id: IDS.q1, kind: "redirect", to: "/issues/CORE-1/spec" };
  expect(landAt(ask(IDS.q1), { landing }).result.current).toEqual(row(`ask/${IDS.q1}`));
  expect(
    landAt(ask(IDS.q1), { landing, state: { inDocument: true } }).result.current
  ).toBeUndefined();
});

test("a page without the tree reads no tree and opens the thread", () => {
  const get = spyOn(api, "get");
  try {
    expect(
      landAt(ask(IDS.q1), { held: false, page: { threads: true, tree: false } }).result.current
    ).toEqual(thread(IDS.q1));
    expect(
      landAt(ask(IDS.q1), { held: false, page: { threads: false, tree: false } }).result.current
    ).toBeUndefined();
    expect(get).not.toHaveBeenCalled();
    expect(
      landAt(ask(IDS.q1), { landing: { id: IDS.q1, kind: "redirect", owner: "CORE-2", to: "/" } })
        .result.current,
      "the item of another issue stays with its redirect"
    ).toBeUndefined();
  } finally {
    get.mockRestore();
  }
});

test("while the page cannot tell if it draws the tree, the item waits also where Threads is asked for", () => {
  const page = { threads: true, tree: undefined };
  expect(landAt(ask(IDS.q1), { held: false, page }).result.current).toEqual({ kind: "waits" });
  expect(
    landAt({ handoffId: "h-1", key: KEY, kind: "handoff" }, { held: false, page }).result.current,
    "a handoff stands in Threads alone"
  ).toEqual(thread("h-1"));
});

test("while the page cannot tell if it has Threads, an item, a thread and a handoff wait, and the Conversation does not", () => {
  const page = { threads: undefined, tree: undefined };
  const landed = (route: IssueRoute) => landAt(route, { held: false, page }).result.current;
  expect(landed(ask(IDS.q1))).toEqual({ kind: "waits" });
  expect(landed({ key: KEY, kind: "threads", record: IDS.q1 })).toEqual({ kind: "waits" });
  expect(landed({ handoffId: "h-1", key: KEY, kind: "handoff" })).toEqual({ kind: "waits" });
  expect(landed({ key: KEY, kind: "conversation" })).toBeUndefined();
});

test("the tree is read beside the item, the page waits for both, and then opens the row", async () => {
  const read = Promise.withResolvers<unknown>();
  const get = spyOn(api, "get").mockReturnValue(read.promise as never);
  try {
    expect(
      landAt(ask(IDS.q1), { held: false, landing: { kind: "pending" } }).result.current
    ).toBeUndefined();
    expect(get, "the tree's read waits for no answer of the item").toHaveBeenCalledTimes(1);
    const { result: landed } = landAt(ask(IDS.q1), { held: false });
    expect(landed.current).toEqual({ kind: "waits" });
    await act(async () => read.resolve(conversationPage(sampleNodes())));
    await waitFor(() => expect(landed.current).toEqual(row(`ask/${IDS.q1}`)));
  } finally {
    get.mockRestore();
  }
});

test("a read of the tree that fails opens the thread at once, before it is sent again", async () => {
  const again = Promise.withResolvers<unknown>();
  const get = spyOn(api, "get")
    .mockRejectedValueOnce(new ApiError(503, { error: "Dispatch is down." }))
    .mockReturnValue(again.promise as never);
  try {
    const { result: landed } = landAt(ask(IDS.q1), { held: false });
    expect(landed.current).toEqual({ kind: "waits" });
    await waitFor(() => expect(landed.current).toEqual(thread(IDS.q1)));
  } finally {
    await act(async () => again.resolve(conversationPage([])));
    get.mockRestore();
  }
});

test("while a held tree is read again, an item it does not hold waits for the answer, and one it holds opens at once", async () => {
  const again = Promise.withResolvers<unknown>();
  const get = spyOn(api, "get").mockReturnValue(again.promise as never);
  try {
    const { client, go, result } = landAt(ask(OUTSIDE));
    expect(result.current).toEqual(thread(OUTSIDE));
    act(() => void client.invalidateQueries({ queryKey: conversationTreeKey(KEY) }));
    await waitFor(() => expect(result.current).toEqual({ kind: "waits" }));
    go(ask(IDS.q1));
    expect(result.current).toEqual(row(`ask/${IDS.q1}`));
    go(ask("a-ask-elsewhere"));
    expect(result.current).toEqual({ kind: "waits" });
    await act(async () => again.resolve(conversationPage(sampleNodes())));
    await waitFor(() => expect(result.current).toEqual(thread("a-ask-elsewhere")));
  } finally {
    get.mockRestore();
  }
});

test("an address with the id in capitals opens the row of the item that was read", () => {
  const landing: ItemLanding = { id: IDS.q1, kind: "turn", read: currentRead };
  expect(landAt(ask(IDS.q1.toUpperCase()), { landing }).result.current).toEqual(
    row(`ask/${IDS.q1}`)
  );
});
