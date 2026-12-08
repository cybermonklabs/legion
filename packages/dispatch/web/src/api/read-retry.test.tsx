import { expect, test } from "bun:test";
import { sleep } from "@legion/contracts/dispatch-api-constants";
import {
  focusManager,
  onlineManager,
  QueryClientProvider,
  type QueryKey,
  QueryObserver,
  useQuery,
} from "@tanstack/react-query";
import { act, render, renderHook, screen } from "@testing-library/react";
import type { ReactNode } from "react";

import { onFakeClock, tick } from "../__tests__/fake-clock";
import { StepsTab } from "../features/steps/StepsTab";
import { BackgroundAdmission } from "./background-admission";
import { createApiClient, type ReadAdmission } from "./client";
import { issueStepsQuery } from "./queries";
import { DispatchQueryClient } from "./query-client";
import { refreshQueries } from "./query-refresh";
import {
  BACKGROUND_READ,
  openPageLoadScope,
  personWaitsOn,
  promoteFetchOut,
  readContextOf,
  readerOf,
  readFetchMeta,
  readInBackground,
  readingAs,
} from "./read-purpose";
import { useReadRetry } from "./read-retry";

for (const trigger of ["focus", "hidden reconnect", "interval", "targeted event"] as const) {
  test(`a failed read's ${trigger} stays background with no press and sends nothing behind its gate`, async () => {
    await onFakeClock(async () => {
      const sent: (string | null)[] = [];
      const named: string[] = [];
      let waited = 0;
      const admission: ReadAdmission =
        trigger === "hidden reconnect"
          ? new BackgroundAdmission({
              indexedDB: undefined,
              locks: undefined,
              now: Date.now,
              wait: sleep,
              visibility: focusManager,
            })
          : {
              admit: ({ signal }) => {
                waited += 1;
                const { promise, reject } = Promise.withResolvers<never>();
                signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
                return promise;
              },
            };
      const client = new DispatchQueryClient({
        api: createApiClient(
          async (_path, init) => {
            sent.push(new Headers(init?.headers).get("Dispatch-Web-Read"));
            return Response.json({ code: "DATABASE_BUSY", error: "busy" }, { status: 503 });
          },
          undefined,
          undefined,
          "initial",
          admission
        ),
        defaultOptions: { queries: { retry: false } },
      });
      client.mount();
      openPageLoadScope(client);
      const queryKey = ["issue", "CORE-1", "retry-guard"];
      const observer = new QueryObserver(client, {
        queryKey,
        queryFn: (context) => {
          named.push(readContextOf(context).purpose);
          return readerOf(context).whoAmI();
        },
        refetchInterval: trigger === "interval" ? 2_000 : false,
      });
      const stop = observer.subscribe(() => {});
      try {
        await tick(0);
        expect(observer.getCurrentResult().isError).toBe(true);
        await tick(1_000);
        if (trigger === "focus") {
          focusManager.setFocused(false);
          focusManager.setFocused(true);
        } else if (trigger === "hidden reconnect") {
          onlineManager.setOnline(false);
          focusManager.setFocused(false);
          onlineManager.setOnline(true);
        } else if (trigger === "targeted event") {
          refreshQueries(client, [{ exact: true, queryKey }]);
        }
        await tick(trigger === "interval" ? 1_000 : 0);
        expect(named).toEqual(["initial", "background"]);
        expect(sent).toEqual(["initial"]);
        expect(observer.getCurrentResult().fetchStatus).toBe("fetching");
        expect(waited).toBe(trigger === "hidden reconnect" ? 0 : 1);
        await tick(5_000, 1_000);
        expect(sent).toEqual(["initial"]);
      } finally {
        stop();
        client.clear();
        client.unmount();
        onlineManager.setOnline(true);
        focusManager.setFocused(undefined);
      }
    });
  });
}

for (const purpose of ["initial", "interactive", "background"] as const) {
  test(`personWaitsOn reads ${purpose}, promotion and settlement from the fetch already out`, async () => {
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    const answer = Promise.withResolvers<string>();
    const queryKey = ["person-waits", purpose];
    client.setQueryData(queryKey, "before");
    const query = client.getQueryCache().find({ exact: true, queryKey });
    if (query === undefined) throw new Error("the seeded query is missing");
    let fetch: Promise<string> | undefined;
    try {
      expect(personWaitsOn(client, query)).toBe(false);
      fetch = readingAs(client, purpose === "background" ? BACKGROUND_READ : { purpose }, () =>
        client.fetchQuery({ queryKey, queryFn: () => answer.promise, staleTime: 0 })
      );
      expect(personWaitsOn(client, query)).toBe(purpose !== "background");
      promoteFetchOut(client, query);
      expect(personWaitsOn(client, query)).toBe(true);
      answer.resolve("after");
      await fetch;
      expect(personWaitsOn(client, query)).toBe(false);
    } finally {
      answer.resolve("after");
      await fetch;
      client.clear();
    }
  });
}

test("personWaitsOn sees a mark on a fetch paused before its query function ran, and forgets it when it settles", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.mount();
  const answer = Promise.withResolvers<string>();
  const queryKey = ["person-waits", "paused"];
  let calls = 0;
  const query = client.getQueryCache().build<unknown, Error, unknown, QueryKey>(client, {
    queryKey,
    queryFn: () => {
      calls += 1;
      return answer.promise;
    },
  });
  let fetch: Promise<unknown> | undefined;
  try {
    onlineManager.setOnline(false);
    fetch = query.fetch(undefined, { meta: readFetchMeta(BACKGROUND_READ) });
    expect(query.state.fetchStatus).toBe("paused");
    expect(calls).toBe(0);
    expect(personWaitsOn(client, query)).toBe(false);
    promoteFetchOut(client, query);
    expect(personWaitsOn(client, query)).toBe(true);
    onlineManager.setOnline(true);
    answer.resolve("after");
    await fetch;
    expect(calls).toBe(1);
    expect(personWaitsOn(client, query)).toBe(false);
  } finally {
    answer.resolve("after");
    onlineManager.setOnline(true);
    await fetch;
    client.clear();
    client.unmount();
  }
});

test("useReadRetry retains the failure and redraws a promotion that changes no query state", async () => {
  await onFakeClock(async () => {
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    const answer = Promise.withResolvers<string>();
    const failure = new Error("first load failed");
    const queryKey = ["retry-hook", "first"];
    let calls = 0;
    openPageLoadScope(client);
    const view = renderHook(
      () => {
        const read = useQuery({
          queryKey,
          queryFn: () => (++calls === 1 ? Promise.reject(failure) : answer.promise),
        });
        return { read, ...useReadRetry(read, queryKey) };
      },
      {
        wrapper: ({ children }: { children: ReactNode }) => (
          <QueryClientProvider client={client}>{children}</QueryClientProvider>
        ),
      }
    );
    try {
      await tick(0);
      expect(view.result.current.error).toBe(failure);
      await tick(1_000);
      act(() => {
        void readInBackground(client, () => client.refetchQueries({ queryKey }));
      });
      await tick(0);
      const query = client.getQueryCache().find({ exact: true, queryKey });
      const out = query?.promise;
      const state = query?.state;
      expect(view.result.current.read.error).toBeNull();
      expect(view.result.current.error).toBe(failure);
      expect(view.result.current.retrying).toBe(false);
      act(() => {
        void view.result.current.retry();
      });
      expect(query?.promise).toBe(out);
      expect(query?.state).toBe(state);
      expect(view.result.current.retrying).toBe(true);
      await act(async () => answer.resolve("answered"));
      await tick(0);
      expect(view.result.current.read.data).toBe("answered");
      expect(view.result.current.retrying).toBe(false);
      expect(view.result.current.error).toBeNull();
    } finally {
      answer.resolve("answered");
      view.unmount();
      client.clear();
    }
  });
});

test("useReadRetry starts a fresh interactive read without a window gesture and isolates another key's failure", async () => {
  await onFakeClock(async () => {
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    const answer = Promise.withResolvers<string>();
    const named: string[] = [];
    let calls = 0;
    openPageLoadScope(client);
    const view = renderHook(
      ({ id }: { id: string }) => {
        const queryKey = ["retry-hook", id];
        const read = useQuery({
          queryKey,
          queryFn: (context) => {
            named.push(readContextOf(context).purpose);
            return ++calls === 1 ? Promise.reject(new Error("first key failed")) : answer.promise;
          },
        });
        return { read, ...useReadRetry(read, queryKey) };
      },
      {
        initialProps: { id: "first" },
        wrapper: ({ children }: { children: ReactNode }) => (
          <QueryClientProvider client={client}>{children}</QueryClientProvider>
        ),
      }
    );
    try {
      await tick(0);
      await tick(1_000);
      act(() => {
        void view.result.current.retry();
      });
      await tick(0);
      expect(named).toEqual(["initial", "interactive"]);
      expect(view.result.current.retrying).toBe(true);
      view.rerender({ id: "second" });
      expect(view.result.current.error).toBeNull();
      await act(async () => answer.resolve("answered"));
      await tick(0);
    } finally {
      answer.resolve("answered");
      view.unmount();
      client.clear();
    }
  });
});

test("a Retry joins an untagged paused refetch and sends it as interactive once the network returns", async () => {
  await onFakeClock(async () => {
    const sent: (string | null)[] = [];
    let waited = 0;
    const admission: ReadAdmission = {
      admit: ({ signal }) => {
        waited += 1;
        const { promise, reject } = Promise.withResolvers<never>();
        signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
        return promise;
      },
    };
    const client = new DispatchQueryClient({
      api: createApiClient(
        async (_path, init) => {
          sent.push(new Headers(init?.headers).get("Dispatch-Web-Read"));
          return sent.length === 1
            ? Response.json({ code: "DATABASE_BUSY", error: "busy" }, { status: 503 })
            : Response.json({ event_head: "0", kind: "user", login: "alice" });
        },
        undefined,
        undefined,
        "initial",
        admission
      ),
      defaultOptions: { queries: { retry: false } },
    });
    const queryKey = ["retry-hook", "untagged-paused"];
    openPageLoadScope(client);
    const view = renderHook(
      () => {
        const read = useQuery({ queryKey, queryFn: (context) => readerOf(context).whoAmI() });
        return { read, ...useReadRetry(read, queryKey) };
      },
      {
        wrapper: ({ children }: { children: ReactNode }) => (
          <QueryClientProvider client={client}>{children}</QueryClientProvider>
        ),
      }
    );
    try {
      await tick(0);
      await tick(1_000);
      act(() => {
        onlineManager.setOnline(false);
        void view.result.current.read.refetch();
      });
      await tick(0);
      const query = client.getQueryCache().find({ exact: true, queryKey });
      if (query === undefined) throw new Error("the paused query is missing");
      const out = query.promise;
      expect(query.state.fetchStatus).toBe("paused");
      expect(query.state.fetchMeta).toBeNull();
      expect(personWaitsOn(client, query)).toBe(false);
      act(() => {
        void view.result.current.retry();
      });
      expect(query.promise).toBe(out);
      expect(personWaitsOn(client, query)).toBe(true);
      act(() => onlineManager.setOnline(true));
      await tick(0);
      expect({ sent, waited }).toEqual({ sent: ["initial", "interactive"], waited: 0 });
      expect(view.result.current.read.data?.login).toBe("alice");
      expect(personWaitsOn(client, query)).toBe(false);
    } finally {
      view.unmount();
      client.clear();
      onlineManager.setOnline(true);
    }
  });
});

test("a promotion mark on an untagged paused fetch does not reach its replacement or a settled fetch", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.mount();
  const answer = Promise.withResolvers<string>();
  const query = client.getQueryCache().build<unknown, Error, unknown, QueryKey>(client, {
    queryKey: ["person-waits", "replaced-paused"],
    queryFn: () => answer.promise,
  });
  let next: Promise<unknown> | undefined;
  try {
    onlineManager.setOnline(false);
    const first = query.fetch();
    // This fetch is deliberately cancelled below.
    const cancelled = first.catch(() => undefined);
    expect(personWaitsOn(client, query)).toBe(false);
    promoteFetchOut(client, query);
    expect(personWaitsOn(client, query)).toBe(true);
    await query.cancel();
    await cancelled;
    expect(personWaitsOn(client, query)).toBe(false);
    next = query.fetch();
    expect(query.promise).not.toBe(first);
    expect(personWaitsOn(client, query)).toBe(false);
    promoteFetchOut(client, query);
    expect(personWaitsOn(client, query)).toBe(true);
    onlineManager.setOnline(true);
    answer.resolve("answered");
    await next;
    expect(personWaitsOn(client, query)).toBe(false);
  } finally {
    answer.resolve("answered");
    onlineManager.setOnline(true);
    await next;
    client.clear();
    client.unmount();
  }
});

test("Steps mounted during an already-pending failed refetch say a generic failure without inventing its lost error", async () => {
  await onFakeClock(async () => {
    let waited = 0;
    const admission: ReadAdmission = {
      admit: ({ signal }) => {
        waited += 1;
        const { promise, reject } = Promise.withResolvers<never>();
        signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
        return promise;
      },
    };
    const client = new DispatchQueryClient({
      api: createApiClient(
        async () => Response.json({ code: "DATABASE_BUSY", error: "busy" }, { status: 503 }),
        undefined,
        undefined,
        "initial",
        admission
      ),
      defaultOptions: { queries: { retry: false } },
    });
    await expect(client.fetchQuery(issueStepsQuery("CORE-1"))).rejects.toMatchObject({
      status: 503,
    });
    void readInBackground(client, () => client.prefetchQuery(issueStepsQuery("CORE-1")));
    await tick(0);
    const state = client.getQueryState(issueStepsQuery("CORE-1").queryKey);
    expect(state?.error).toBeNull();
    expect(state?.errorUpdateCount).toBe(1);
    const view = render(
      <QueryClientProvider client={client}>
        <StepsTab active={false} issueKey="CORE-1" />
      </QueryClientProvider>
    );
    try {
      expect(waited).toBe(1);
      expect(screen.getByRole("alert")).toHaveTextContent("Couldn't load the steps of CORE-1.");
      expect(screen.queryByText("Loading steps…")).toBeNull();
      expect(screen.getByRole("button", { name: "Retry" })).not.toHaveAttribute("aria-disabled");
    } finally {
      view.unmount();
      client.clear();
    }
  });
});
