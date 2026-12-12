import { expect, test } from "bun:test";
import { onlineManager, QueryObserver } from "@tanstack/react-query";
import { act } from "@testing-library/react";

import { onFakeClock, tick } from "../__tests__/fake-clock";
import { createApiClient, type ReadAdmission } from "./client";
import { DispatchQueryClient } from "./query-client";
import {
  openInteractiveScope,
  READ_SCOPE_QUIET_MS,
  readContextOf,
  readerOf,
  watchReadGestures,
} from "./read-purpose";

test("a cold requested observer paused offline keeps its opening purpose through reconnect", async () => {
  await onFakeClock(async () => {
    const sent: { path: string; read: string | null }[] = [];
    const decided: string[] = [];
    let claims = 0;
    const admission: ReadAdmission = {
      admit: ({ signal }) => {
        claims += 1;
        const { promise, reject } = Promise.withResolvers<never>();
        if (signal?.aborted) reject(signal.reason);
        else signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
        return promise;
      },
    };
    const client = new DispatchQueryClient({
      api: createApiClient(
        async (input, init) => {
          sent.push({
            path: String(input),
            read: new Headers(init?.headers).get("Dispatch-Web-Read"),
          });
          return Response.json({ users: [{ login: "bob" }] });
        },
        undefined,
        undefined,
        "initial",
        admission
      ),
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
    const options = {
      enabled: false,
      queryKey: ["cold-requested-offline-people"],
      queryFn: (context: Parameters<typeof readerOf>[0]) => {
        decided.push(readContextOf(context).purpose);
        return readerOf(context).listUsers();
      },
    };
    const observer = new QueryObserver(client, options);
    client.mount();
    const stopWatching = watchReadGestures(client, window);
    const unsubscribe = observer.subscribe(() => {});
    try {
      onlineManager.setOnline(false);
      // The picker opens a scope and enables its existing observer. It does not make an
      // explicit readingAs call or give this first fetch explicit purpose metadata.
      act(() => {
        openInteractiveScope(client);
        observer.setOptions({ ...options, enabled: true });
      });
      await tick(0);
      expect(observer.getCurrentResult().fetchStatus).toBe("paused");
      expect(decided).toEqual([]);
      expect(sent).toEqual([]);
      expect(claims).toBe(0);

      await tick(READ_SCOPE_QUIET_MS * 2 + 1);
      act(() => {
        window.dispatchEvent(new Event("online"));
        onlineManager.setOnline(true);
      });
      await tick(0);
      console.log("cold-requested-offline", JSON.stringify({ decided, claims, sent }));
      expect(sent, "the cold requested users read waited for background admission").toEqual([
        { path: "/api/v1/users", read: "interactive" },
      ]);
      expect(observer.getCurrentResult().data).toEqual([{ login: "bob" }]);
      expect(claims).toBe(0);
    } finally {
      await act(async () => {
        stopWatching();
        unsubscribe();
        await client.cancelQueries();
        client.clear();
        client.unmount();
        onlineManager.setOnline(true);
      });
    }
  });
});
