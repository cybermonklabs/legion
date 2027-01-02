import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { ApiError, api, canReadAgain } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import type { ConversationPage } from "./conversation-wire";
import { KEY, samplePage } from "./tree-fixtures";
import { useConversationHere } from "./tree-here";
import {
  CURSOR_RESTARTS,
  readWholeTree,
  treeReadError,
  treeRetry,
  useConversationTree,
} from "./useConversationTree";

let restore: (() => void) | undefined;

afterEach(() => {
  restore?.();
  restore = undefined;
});

function serve(answer: (cursor: string | null, read: number) => ConversationPage | ApiError) {
  const cursors: (string | null)[] = [];
  const get = spyOn(api, "get").mockImplementation((async (
    _path: string,
    _params: unknown,
    query: { cursor?: string }
  ) => {
    const cursor = query.cursor ?? null;
    cursors.push(cursor);
    const answered = answer(cursor, cursors.length);
    if (answered instanceof ApiError) throw answered;
    return answered;
  }) as never);
  restore = () => get.mockRestore();
  return cursors;
}

const [firstNode, ...laterNodes] = samplePage().nodes;
const first: ConversationPage = {
  ...samplePage(),
  cursor: "after-first",
  nodes: firstNode === undefined ? [] : [firstNode],
};
const second: ConversationPage = { ...samplePage(), cursor: null, nodes: laterNodes };
const STALE_CURSOR_CODES = ["INVALID_QUERY", "PAGE_TOKEN_INVALID"] as const;

for (const code of STALE_CURSOR_CODES) {
  const refused = () => new ApiError(400, { code });

  test(`a cursor refused with ${code} reads the tree again from the first page, and answers every page of the last read`, async () => {
    const cursors = serve((cursor, read) => {
      if (cursor === null) return first;
      return read === 2 ? refused() : second;
    });
    const pages = await readWholeTree("CORE-1", new AbortController().signal);
    expect(cursors).toEqual([null, "after-first", null, "after-first"]);
    expect(pages.pageParams).toEqual([null, "after-first"]);
    expect(pages.pages.flatMap((page) => [...page.nodes])).toEqual([...samplePage().nodes]);
  });

  test(`a cursor refused with ${code} on every read gives up after the last restart and answers the refusal`, async () => {
    const cursors = serve((cursor) => (cursor === null ? first : refused()));
    const read = readWholeTree("CORE-1", new AbortController().signal);
    const refusal = await read.catch((error: Error) => error);
    expect(refusal).toMatchObject({ code, status: 400 });
    expect(
      canReadAgain(treeReadError(refusal as Error)),
      "a read from the first page can help"
    ).toBe(true);
    expect(cursors).toHaveLength(2 * (CURSOR_RESTARTS + 1));
  });

  test(`a refusal of the first page with ${code} is answered at once`, async () => {
    const cursors = serve(() => refused());
    const read = readWholeTree("CORE-1", new AbortController().signal);
    const refusal = await read.catch((error: Error) => error);
    expect(refusal).toMatchObject({ status: 400 });
    expect(canReadAgain(treeReadError(refusal as Error))).toBe(false);
    expect(cursors).toEqual([null]);
  });

  test(`the query client does not read the tree again after ${code}, and still retries a busy server`, () => {
    expect(treeRetry(0, refused())).toBe(false);
    expect(treeRetry(0, new ApiError(503, { code: "DATABASE_BUSY" }))).toBe(true);
  });
}

test("a refusal of a later page for another reason than the query is answered at once, with no restart", async () => {
  const cursors = serve((cursor) =>
    cursor === null ? first : new ApiError(400, { code: "INVALID_INPUT" })
  );
  await expect(readWholeTree("CORE-1", new AbortController().signal)).rejects.toMatchObject({
    code: "INVALID_INPUT",
  });
  expect(cursors).toEqual([null, "after-first"]);
});

for (const kind of ["first", "later"] as const) {
  test(`a ${kind} read of the tree that fails once is sent again while the shell watches the tree`, async () => {
    let failing = kind === "first" ? 1 : 0;
    const cursors = serve(() => {
      if (failing === 0) return { ...samplePage(), cursor: null };
      failing -= 1;
      return new ApiError(502, { code: "BAD_GATEWAY" });
    });
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retryDelay: 1 } } });
    const wrapper = ({ children }: { readonly children: ReactNode }) =>
      createElement(QueryClientProvider, { client }, createElement(MemoryRouter, null, children));
    const { result, unmount } = renderHook(
      () => {
        const read = useConversationTree(KEY, true);
        useConversationHere(`/issues/${KEY}/conversation`, "");
        return read;
      },
      { wrapper }
    );
    try {
      await waitFor(() => expect(result.current.loading).toBe(false));
      if (kind === "later") {
        failing = 1;
        act(() => result.current.retry());
        await waitFor(() => expect(failing).toBe(0));
        await waitFor(() => expect(result.current.retrying).toBe(false));
      }
      expect(result.current.error).toBeNull();
      expect(cursors.length, "the reads that reached the server").toBe(kind === "first" ? 2 : 3);
      expect(result.current.nodes.length).toBe(samplePage().nodes.length);
    } finally {
      unmount();
      client.clear();
    }
  });
}

test("a first read of the tree that failed keeps its error while Retry's read is out, and drops it once that read answers", async () => {
  let failing = true;
  const answer = Promise.withResolvers<void>();
  const get = spyOn(api, "get").mockImplementation((async () => {
    if (failing) throw new ApiError(502, { code: "BAD_GATEWAY" });
    await answer.promise;
    return { ...samplePage(), cursor: null };
  }) as never);
  restore = () => get.mockRestore();
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retryDelay: 1 } } });
  const wrapper = ({ children }: { readonly children: ReactNode }) =>
    createElement(QueryClientProvider, { client }, children);
  const { result, unmount } = renderHook(() => useConversationTree(KEY, true), { wrapper });
  try {
    await waitFor(() => expect(result.current.error).not.toBeNull());
    const failedWith = result.current.error;
    failing = false;
    act(() => result.current.retry());
    await waitFor(() => expect(result.current.retrying).toBe(true));
    expect(result.current.error, "the error left while Retry's read is out").toBe(failedWith);
    expect(result.current.first).toBeUndefined();

    await act(async () => answer.resolve());
    await waitFor(() => expect(result.current.first).toBeDefined());
    expect(result.current.error).toBeNull();
  } finally {
    unmount();
    client.clear();
  }
});
