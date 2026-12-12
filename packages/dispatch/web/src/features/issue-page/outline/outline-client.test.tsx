import { afterEach, describe, expect, spyOn, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";

import { ApiError, api } from "../../../api/client";
import { canonicalOutlineKey, canonicalOutlinePath, useCanonicalOutline } from "./outline-client";
import {
  type CanonicalTreeRead,
  decodeOutlineResponse,
  type OutlineHost,
  openOutline,
} from "./outline-source";

const clients: QueryClient[] = [];
const stubs: { mockRestore(): void }[] = [];

afterEach(() => {
  cleanup();
  for (const client of clients.splice(0)) client.clear();
  for (const stub of stubs.splice(0)) stub.mockRestore();
});

/** Start with the same captured real-server answer used by Verification's canonical tests. */
function captured(): CanonicalTreeRead {
  const http = readFileSync(
    join(import.meta.dir, "fixtures/tree-read/answers/ru2-client/0028-verification-0.http"),
    "utf8"
  );
  const separator = /\r?\n\r?\n/.exec(http);
  if (separator === null) throw new Error("The captured tree answer has no body.");
  const result = decodeOutlineResponse(
    JSON.parse(http.slice(separator.index + separator[0].length)),
    { issue: "WIRE-1", retry: () => {}, view: "verification" }
  );
  if (result.kind === "failed") throw new Error(result.message);
  return result.read;
}

function clientFor(view: OutlineHost = "verification") {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  clients.push(client);
  const hook = renderHook(() => useCanonicalOutline("WIRE-1", view), {
    wrapper: ({ children }: { readonly children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
  return { client, ...hook };
}

describe("the canonical query owner", () => {
  test("keys keep issue, view and request scope separate; paths encode stored ids", () => {
    const state = openOutline("WIRE-1", "graph");
    if (state?.request === undefined) throw new Error("Graph has no initial request.");
    const node = "WIRE-1/spec#criterion with spaces";
    const path = canonicalOutlinePath(
      { ...state.request, cursor: "server/cursor+one" },
      { depth: 4, node }
    );
    const url = new URL(path, "https://dispatch.example");
    expect(url.pathname).toBe("/api/v2/issues/WIRE-1/tree");
    expect(Object.fromEntries(url.searchParams)).toEqual({
      view: "graph",
      frame: "1",
      cursor: "server/cursor+one",
      depth: "4",
      node,
    });
    expect(canonicalOutlineKey("WIRE-1")).toEqual(["issue", "WIRE-1", "tree"]);
    expect(canonicalOutlineKey("WIRE-1", "graph", { node })).not.toEqual(
      canonicalOutlineKey("WIRE-1", "graph")
    );
    expect(canonicalOutlineKey("WIRE-1", "graph")).not.toEqual(
      canonicalOutlineKey("WIRE-1", "verification")
    );
  });

  test.each([undefined, "graph"])(
    "a missing or wrong scope echo (%s) fails until Retry",
    async (view) => {
      const answer = captured();
      const fetch = spyOn(api, "fetch")
        .mockResolvedValueOnce({ ...answer, view })
        .mockResolvedValueOnce(answer);
      const legacy = spyOn(api, "getIssueCoverage");
      stubs.push(fetch, legacy);
      const hook = clientFor();
      await waitFor(() => expect(hook.result.current.failure?.code).toBe("OUTLINE_VIEW_MISMATCH"));
      expect(hook.result.current.source).toBeUndefined();
      expect(fetch).toHaveBeenCalledTimes(1);
      await act(async () => hook.result.current.retry());
      await waitFor(() => expect(hook.result.current.source?.pages).toHaveLength(1));
      expect(hook.result.current.failure).toBeUndefined();
      expect(fetch).toHaveBeenCalledTimes(2);
      expect(legacy).not.toHaveBeenCalled();
    }
  );

  test("a failed refresh retains the held rows and retries the canonical read alone", async () => {
    const fetch = spyOn(api, "fetch")
      .mockResolvedValueOnce(captured())
      .mockRejectedValueOnce(new ApiError(503, { code: "UNAVAILABLE", error: "Unavailable." }))
      .mockResolvedValueOnce(captured());
    stubs.push(fetch);
    const hook = clientFor();
    await waitFor(() => expect(hook.result.current.source).toBeDefined());
    const held = hook.result.current.source;
    await act(async () =>
      hook.client.invalidateQueries({ queryKey: canonicalOutlineKey("WIRE-1") })
    );
    await waitFor(() => expect(hook.result.current.failure?.status).toBe(503));
    expect(hook.result.current.source).toBe(held);
    await act(async () => hook.result.current.retry());
    await waitFor(() => expect(hook.result.current.failure).toBeUndefined());
    expect(fetch).toHaveBeenCalledTimes(3);
    for (const [path] of fetch.mock.calls) expect(path).toContain("/api/v2/issues/WIRE-1/tree?");
  });

  test("a continuation waits for a press, and repeated input sends only one page read", async () => {
    const answer = captured();
    const fetch = spyOn(api, "fetch")
      .mockResolvedValueOnce({ ...answer, cursor: "next-page", next_cursor: "next-page" })
      .mockResolvedValueOnce({ ...answer, cursor: null, next_cursor: null });
    stubs.push(fetch);
    const hook = clientFor();
    await waitFor(() => expect(hook.result.current.source?.nextCursor).toBe("next-page"));
    expect(fetch).toHaveBeenCalledTimes(1);
    act(() => {
      hook.result.current.requestPage("press");
      hook.result.current.requestPage("press");
    });
    await waitFor(() => expect(hook.result.current.source?.pages).toHaveLength(2));
    expect(fetch).toHaveBeenCalledTimes(2);
    expect(fetch.mock.calls[1]?.[0]).toContain("cursor=next-page");
    expect(hook.result.current.source?.counts).toEqual(answer.counts);
  });

  test("an invalidated cursor restarts at page one on Retry", async () => {
    const answer = captured();
    const fetch = spyOn(api, "fetch")
      .mockResolvedValueOnce({ ...answer, cursor: "old-cursor", next_cursor: "old-cursor" })
      .mockRejectedValueOnce(new ApiError(400, { code: "INVALID_QUERY", error: "Invalid cursor." }))
      .mockResolvedValueOnce(answer);
    stubs.push(fetch);
    const hook = clientFor();
    await waitFor(() => expect(hook.result.current.source?.nextCursor).toBe("old-cursor"));
    act(() => hook.result.current.requestPage("press"));
    await waitFor(() => expect(hook.result.current.failure?.restart).toBe(true));
    expect(fetch).toHaveBeenCalledTimes(2);
    await act(async () => hook.result.current.retry());
    await waitFor(() => expect(fetch).toHaveBeenCalledTimes(3));
    const last = new URL(fetch.mock.calls[2]?.[0] ?? "", "https://dispatch.example");
    expect(last.searchParams.has("cursor")).toBe(false);
  });

  test.each(["dashboard", "threads", "documents"] as const)("%s sends no tree read", (view) => {
    const fetch = spyOn(api, "fetch");
    stubs.push(fetch);
    const hook = clientFor(view);
    expect(hook.result.current.source).toBeUndefined();
    expect(fetch).not.toHaveBeenCalled();
  });
});
