import { expect, test } from "bun:test";
import { hashKey, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { type ReactNode, useRef } from "react";

import type { Admission } from "../../api/background-admission";
import { createApiClient, type ReadAdmission } from "../../api/client";
import {
  dismissedThreadsQuery,
  myAgreementsQuery,
  myAnswersQuery,
  whoAmIQuery,
} from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { readInBackground } from "../../api/read-purpose";
import { replyRow } from "../threads/replies-fixture";
import { answerEntry, answersPage } from "./done-fixture";
import { useInboxThreadRows } from "./useInboxThreadRows";

/** The real client's admission boundary, held until the test admits it or a person promotes it. */
function heldAdmission() {
  const waiting: { grant: (admission: Admission) => void }[] = [];
  const admission: ReadAdmission = {
    admit({ signal }) {
      if (signal?.aborted === true) return Promise.reject(signal.reason);
      const deferred = Promise.withResolvers<Admission>();
      const entry = { grant: deferred.resolve };
      waiting.push(entry);
      signal?.addEventListener(
        "abort",
        () => {
          const index = waiting.indexOf(entry);
          if (index !== -1) waiting.splice(index, 1);
          deferred.reject(signal.reason);
        },
        { once: true }
      );
      return deferred.promise;
    },
  };
  return {
    admission,
    waiting: () => waiting.length,
    grant: () => waiting.shift()?.grant({ started: () => {} }),
  };
}

for (const source of ["answers", "dismissed"] as const) {
  for (const promoted of [false, true]) {
    test(`${source} paging waits as background and ${promoted ? "a press joins it interactively" : "admission keeps its background purpose"}`, async () => {
      const held = heldAdmission();
      const response = Promise.withResolvers<Response>();
      const sent: { path: string; purpose: string | null }[] = [];
      const reader = createApiClient(
        async (path, init) => {
          sent.push({
            path: String(path),
            purpose: new Headers(init?.headers).get("Dispatch-Web-Read"),
          });
          return response.promise;
        },
        undefined,
        undefined,
        "refuse",
        held.admission
      );
      const client = new DispatchQueryClient({
        api: reader,
        defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
      });
      client.setQueryData(whoAmIQuery().queryKey, {
        event_head: "0",
        kind: "user",
        login: "alice",
      });
      const answers = source === "answers" ? answersPage([answerEntry()], 2) : answersPage([]);
      client.setQueryData(myAnswersQuery().queryKey, { pageParams: [0], pages: [answers] });
      client.setQueryData(dismissedThreadsQuery().queryKey, {
        pageParams: [undefined],
        pages: [
          {
            as_of: "2026-10-12T02:00:00Z",
            limit: 200,
            offset: 0,
            next_cursor: source === "dismissed" ? "next" : undefined,
            rows: source === "dismissed" ? [replyRow("thread-1")] : [],
            total: source === "dismissed" ? 2 : 0,
          },
        ],
      });
      client.setQueryData(myAgreementsQuery(["ask-1"]).queryKey, {
        limit: 200,
        offset: 0,
        rows: [],
        total: 0,
      });
      const key =
        source === "answers" ? myAnswersQuery().queryKey : dismissedThreadsQuery().queryKey;
      const query = client.getQueryCache().get(hashKey(key));
      if (query === undefined) throw new Error("the seeded page is missing");
      const keptAt: ReadonlyMap<string, string> = new Map();
      const view = renderHook(
        () => {
          const listRef = useRef<HTMLElement | null>(null);
          return useInboxThreadRows({ asksOnly: false, keptAt, listRef, show: "done" });
        },
        {
          wrapper: ({ children }: { children: ReactNode }) => (
            <QueryClientProvider client={client}>{children}</QueryClientProvider>
          ),
        }
      );
      const lastPage =
        source === "answers"
          ? answersPage([], 1, 1)
          : { as_of: "2026-10-12T02:00:00Z", limit: 200, offset: 1, rows: [], total: 1 };
      try {
        await waitFor(() => expect(view.result.current.prefetchMore).toBeDefined());
        await act(async () => view.result.current.prefetchMore?.());
        expect(sent).toEqual([]);
        expect(held.waiting()).toBe(1);
        expect(view.result.current.showingMore).toBe(false);
        const originalFetch = query.promise;
        expect(originalFetch).toBeDefined();
        await act(async () => {
          if (promoted) view.result.current.showMore?.();
          else held.grant();
        });
        await waitFor(() => expect(sent).toHaveLength(1));
        expect(sent[0]?.purpose).toBe(promoted ? "interactive" : "background");
        expect(query.promise).toBe(originalFetch);
        expect(view.result.current.showingMore).toBe(promoted);
        expect(held.waiting()).toBe(0);
        await act(async () => {
          response.resolve(Response.json(lastPage));
          await originalFetch;
        });
        await waitFor(() => expect(view.result.current.showingMore).toBe(false));
        expect(sent).toHaveLength(1);
      } finally {
        await act(async () => {
          response.resolve(Response.json(lastPage));
          await query.promise?.catch(() => {});
        });
        view.unmount();
        client.clear();
      }
    });
  }
}

test("every page of an automatic Agree-mark read keeps its background purpose and admission", async () => {
  const held = heldAdmission();
  const sent: { purpose: string | null; offset: string | null }[] = [];
  const reader = createApiClient(
    async (path, init) => {
      const offset = new URL(String(path), "http://test.local").searchParams.get("offset");
      sent.push({ offset, purpose: new Headers(init?.headers).get("Dispatch-Web-Read") });
      return Response.json({
        limit: 200,
        offset: Number(offset),
        rows: [
          {
            agreed_at: "2026-10-08T07:00:00Z",
            answer_at: "2026-10-08T03:00:00Z",
            answer_event_id: Number(offset) + 101,
            ask_id: "ask-1",
            current: true,
          },
        ],
        total: 2,
      });
    },
    undefined,
    undefined,
    "refuse",
    held.admission
  );
  const client = new DispatchQueryClient({ api: reader });
  const answer = readInBackground(client, () => client.fetchQuery(myAgreementsQuery(["ask-1"])));
  try {
    await waitFor(() => expect(held.waiting()).toBe(1));
    expect(sent).toEqual([]);
    held.grant();
    await waitFor(() => expect(sent).toHaveLength(1));
    await waitFor(() => expect(held.waiting()).toBe(1));
    expect(sent).toEqual([{ offset: "0", purpose: "background" }]);
    held.grant();
    const marks = await answer;
    expect(marks.rows?.map((mark) => mark.answer_event_id)).toEqual([101, 102]);
    expect(sent).toEqual([
      { offset: "0", purpose: "background" },
      { offset: "1", purpose: "background" },
    ]);
    expect(held.waiting()).toBe(0);
  } finally {
    client.clear();
    await answer.catch(() => {});
  }
});
