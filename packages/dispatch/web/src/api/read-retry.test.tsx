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
import { act, type RenderResult, render, renderHook, screen } from "@testing-library/react";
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
  INTERACTIVE_READ,
  openInteractiveScope,
  openPageLoadScope,
  personWaitsOn,
  promoteFetchOut,
  READ_SCOPE_QUIET_MS,
  readContextOf,
  readerOf,
  readFetchMeta,
  readInBackground,
  readingAs,
  watchReadGestures,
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

/** The sign-in check's answer once a slow gate lets it go. */
const SIGNED_IN = { event_head: "0", kind: "user", login: "alice" } as const;

/** A Dispatch whose budget of background starts hands out none: every background read waits for
 *  a start that never comes, and `claims` counts them. The sign-in check, the gate, fails once
 *  where `failsFirst` and then answers only when the row lets it, long after a scope's quiet
 *  wait; the people and project lists answer at once. `sent` keeps each request's path and the
 *  read it named (`Dispatch-Web-Read`). */
function slowGate(failsFirst: boolean) {
  const answer = Promise.withResolvers<Response>();
  const sent: { path: string; read: string | null }[] = [];
  let claims = 0;
  let gateReads = 0;
  const admission: ReadAdmission = {
    admit: ({ signal }) => {
      claims += 1;
      const { promise, reject } = Promise.withResolvers<never>();
      signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
      return promise;
    },
  };
  const client = new DispatchQueryClient({
    api: createApiClient(
      async (input, init) => {
        const path = String(input);
        sent.push({ path, read: new Headers(init?.headers).get("Dispatch-Web-Read") });
        if (path === "/api/v1/users") return Response.json({ users: [{ login: "carol" }] });
        if (path === "/api/v1/projects") return Response.json([]);
        gateReads += 1;
        return failsFirst && gateReads === 1
          ? Response.json({ code: "DATABASE_BUSY", error: "busy" }, { status: 503 })
          : answer.promise;
      },
      undefined,
      undefined,
      "initial",
      admission
    ),
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  return { answer, claims: () => claims, client, sent };
}

// A Retry reads its gate as the person's, and a child the gate's answer mounts needs the same
// ownership: the scope the press stands in is long closed by then, since the gate's answer took
// more than twice the quiet wait. Here the budget hands out no start, so a child that mounts as
// the page's own would wait for ever; it sends at once as the person's read. A Retry pressed
// twice, and an automatic read asked meanwhile, change neither.
for (const retry of [
  "fresh Retry",
  "promoted Retry of a decided background read",
  "promoted Retry of a decided read the network paused",
  "promoted Retry of an undecided read the network paused",
] as const) {
  test(`read ownership: ${retry} keeps the child of a slow gate interactive while admission stays shut`, async () => {
    await onFakeClock(async () => {
      const { answer, claims, client, sent } = slowGate(true);
      const queryKey = ["slow-gate", retry];
      const paused = retry.includes("paused");
      const presses: { refetch?: () => unknown; retry?: () => unknown } = {};
      function Child() {
        const read = useQuery({
          queryKey: ["slow-gate-child", retry],
          queryFn: (context) => readerOf(context).listUsers(),
        });
        return <p>{read.data?.[0]?.login ?? "Child waiting"}</p>;
      }
      function Page() {
        const read = useQuery({ queryKey, queryFn: (context) => readerOf(context).whoAmI() });
        const gate = useReadRetry(read, queryKey);
        presses.refetch = read.refetch;
        presses.retry = gate.retry;
        if (read.data !== undefined) return <Child />;
        return <p>{gate.error === null ? "Gate loading" : "Gate failed"}</p>;
      }
      function Follower() {
        useQuery({
          queryKey: ["after-retry-scope", retry],
          queryFn: (context) => readerOf(context).listProjects(),
        });
        return <p>Follower mounted</p>;
      }
      openPageLoadScope(client);
      const view = render(
        <QueryClientProvider client={client}>
          <Page />
        </QueryClientProvider>
      );
      let follower: RenderResult | undefined;
      try {
        await tick(0);
        expect(screen.getByText("Gate failed")).toBeInTheDocument();
        // The page-load scope closes once the gate's first read has settled and nothing joins it.
        await tick(READ_SCOPE_QUIET_MS * 2);
        sent.length = 0;
        if (retry !== "fresh Retry") {
          act(() => {
            if (paused) onlineManager.setOnline(false);
            if (retry.includes("undecided")) void presses.refetch?.();
            else readInBackground(client, () => void client.refetchQueries({ queryKey }));
          });
          await tick(0);
          expect(sent).toEqual([]);
        }
        act(() => {
          void presses.retry?.();
          void presses.retry?.();
        });
        if (paused) {
          await tick(READ_SCOPE_QUIET_MS * 2 + 1);
          expect(sent).toEqual([]);
          act(() => onlineManager.setOnline(true));
        }
        await tick(0);
        expect(sent.map(({ read }) => read)).toEqual(["interactive"]);

        // An automatic read asked while the gate is out stays the page's own.
        const claimed = claims();
        act(() => {
          readInBackground(client, () => {
            void client.prefetchQuery({
              queryKey: ["automatic-during-retry", retry],
              queryFn: (context) => readerOf(context).listProjects(),
            });
          });
        });
        await tick(READ_SCOPE_QUIET_MS * 2 + 1);
        expect(claims(), "an automatic read took the person's scope").toBeGreaterThan(claimed);
        expect(sent.map(({ path }) => path)).not.toContain("/api/v1/projects");

        await act(async () => {
          answer.resolve(Response.json(SIGNED_IN));
        });
        await tick(100, 25);
        expect(
          sent.filter(({ path }) => path === "/api/v1/users"),
          "the child the gate's answer mounted did not send as the person's read"
        ).toEqual([{ path: "/api/v1/users", read: "interactive" }]);
        expect(screen.getByText("carol")).toBeInTheDocument();

        // Once the person's read has settled and its quiet wait has passed, the scope is gone.
        await tick(READ_SCOPE_QUIET_MS * 2 + 1);
        const settled = sent.length;
        const waiting = claims();
        follower = render(
          <QueryClientProvider client={client}>
            <Follower />
          </QueryClientProvider>
        );
        await tick(0);
        expect(claims(), "a read mounted after the scope settled sent as the person's").toBe(
          waiting + 1
        );
        expect(sent).toHaveLength(settled);
      } finally {
        await act(async () => {
          answer.resolve(Response.json(SIGNED_IN));
          follower?.unmount();
          view.unmount();
          client.clear();
          onlineManager.setOnline(true);
        });
      }
    });
  });
}

// The browser's online event reaches the gesture watcher before TanStack resumes paused reads.
// It must leave the requested gate's ownership intact without lending it to an automatic refetch.
for (const history of ["decided", "undecided"] as const) {
  test(`read ownership: browser reconnect preserves ${history} paused Retry ownership without sending the stale cached refetch`, async () => {
    await onFakeClock(async () => {
      const { answer, claims, client, sent } = slowGate(true);
      const queryKey = ["browser-reconnect-gate", history];
      const reconnectKey = ["browser-reconnect-cached-projects", history];
      let refetch: (() => unknown) | undefined;
      let reconnects = 0;
      function Child() {
        const read = useQuery({
          queryKey: ["browser-reconnect-child", history],
          queryFn: (context) => readerOf(context).listUsers(),
        });
        return <p>{read.data?.[0]?.login ?? "Child waiting"}</p>;
      }
      function Page() {
        const read = useQuery({ queryKey, queryFn: (context) => readerOf(context).whoAmI() });
        const gate = useReadRetry(read, queryKey);
        refetch = read.refetch;
        if (read.data !== undefined) return <Child />;
        return (
          <>
            <p>{gate.error === null ? "Gate loading" : "Gate failed"}</p>
            <button onClick={() => void gate.retry()} type="button">
              Retry
            </button>
          </>
        );
      }
      function CachedProjects() {
        const read = useQuery({
          enabled: true,
          queryKey: reconnectKey,
          queryFn: (context) => {
            reconnects += 1;
            return readerOf(context).listProjects();
          },
          refetchOnMount: false,
          refetchOnReconnect: true,
          staleTime: 0,
        });
        return (
          <p>{read.data === undefined ? "Projects missing" : `Cached projects: ${read.data.length}`}</p>
        );
      }
      function Follower() {
        useQuery({
          queryKey: ["after-browser-reconnect-scope", history],
          queryFn: (context) => readerOf(context).listProjects(),
        });
        return <p>Follower mounted</p>;
      }
      client.setQueryData(reconnectKey, []);
      openPageLoadScope(client);
      const stopWatching = watchReadGestures(client, window);
      const view = render(
        <QueryClientProvider client={client}>
          <Page />
          <CachedProjects />
        </QueryClientProvider>
      );
      let follower: RenderResult | undefined;
      try {
        await tick(0);
        expect(screen.getByText("Gate failed")).toBeInTheDocument();
        expect(screen.getByText("Cached projects: 0")).toBeInTheDocument();
        const automatic = client.getQueryCache().find({ exact: true, queryKey: reconnectKey });
        expect(automatic?.isStale()).toBe(true);
        expect(automatic?.state.fetchStatus).toBe("idle");
        expect(reconnects).toBe(0);
        await tick(READ_SCOPE_QUIET_MS * 2 + 1);
        sent.length = 0;
        act(() => {
          onlineManager.setOnline(false);
          if (history === "undecided") void refetch?.();
          else readInBackground(client, () => void client.refetchQueries({ queryKey }));
        });
        await tick(0);
        const query = client.getQueryCache().find({ exact: true, queryKey });
        if (query === undefined) throw new Error("the paused gate is missing");
        const out = query.promise;
        expect(query.state.fetchStatus).toBe("paused");
        expect(personWaitsOn(client, query)).toBe(false);
        act(() => screen.getByRole("button", { name: "Retry" }).click());
        expect(query.promise).toBe(out);
        expect(personWaitsOn(client, query)).toBe(true);
        await tick(READ_SCOPE_QUIET_MS * 2 + 1);
        expect(query.state.fetchStatus).toBe("paused");
        expect(sent).toEqual([]);
        expect(reconnects).toBe(0);

        const claimed = claims();
        act(() => {
          window.dispatchEvent(new Event("online"));
          onlineManager.setOnline(true);
        });
        await tick(0);
        expect(sent.map(({ read }) => read)).toEqual(["interactive"]);
        expect(query.promise).toBe(out);
        expect(personWaitsOn(client, query)).toBe(true);
        expect(reconnects, "TanStack did not start the stale cached query on reconnect").toBe(1);
        expect(automatic?.state.fetchStatus).toBe("fetching");
        expect(claims(), "the automatic reconnect refetch took the person's scope").toBe(claimed + 1);

        // Keep the gate unanswered beyond the browser event and its scope's quiet wait.
        await tick(READ_SCOPE_QUIET_MS * 2 + 1);
        expect(screen.getByText("Gate failed")).toBeInTheDocument();
        expect(screen.getByText("Cached projects: 0")).toBeInTheDocument();
        expect(sent.filter(({ path }) => path === "/api/v1/projects")).toEqual([]);
        expect(personWaitsOn(client, query)).toBe(true);
        await act(async () => {
          answer.resolve(Response.json(SIGNED_IN));
        });
        await tick(100, 25);
        expect(
          sent.filter(({ path }) => path === "/api/v1/users"),
          "the child the gate's answer mounted did not send as the person's read"
        ).toEqual([{ path: "/api/v1/users", read: "interactive" }]);
        expect(screen.getByText("carol")).toBeInTheDocument();
        expect(screen.getByText("Cached projects: 0")).toBeInTheDocument();
        expect(automatic?.state.fetchStatus).toBe("fetching");
        expect(sent.filter(({ path }) => path === "/api/v1/projects")).toEqual([]);

        await tick(READ_SCOPE_QUIET_MS * 2 + 1);
        const settled = sent.length;
        const waiting = claims();
        follower = render(
          <QueryClientProvider client={client}>
            <Follower />
          </QueryClientProvider>
        );
        await tick(0);
        expect(claims(), "a read mounted after the reconnect scope settled sent as the person's").toBe(
          waiting + 1
        );
        expect(sent).toHaveLength(settled);
      } finally {
        await act(async () => {
          stopWatching();
          answer.resolve(Response.json(SIGNED_IN));
          follower?.unmount();
          view.unmount();
          client.clear();
          onlineManager.setOnline(true);
        });
      }
    });
  });
}

// A fetch that names its read as the person's, by its fetch metadata or by the call that started
// it, keeps that person's scope open until its answer lands and mounts what depends on it. Here
// the gate answers long after the press's scope would have closed on its own, whether the fetch
// ran at once or the network paused it first.
for (const declaration of ["explicit fetch metadata", "readingAs(INTERACTIVE_READ)"] as const) {
  for (const network of ["decided fetch", "network-paused fetch"] as const) {
    test(`read ownership: ${declaration} on a ${network} keeps the child of a slow gate interactive while admission stays shut`, async () => {
      await onFakeClock(async () => {
        const { answer, claims, client, sent } = slowGate(false);
        const queryKey = ["declared-gate", declaration, network];
        function Child() {
          const read = useQuery({
            queryKey: ["declared-gate-child", declaration, network],
            queryFn: (context) => readerOf(context).listUsers(),
          });
          return <p>{read.data?.[0]?.login ?? "Child waiting"}</p>;
        }
        function Page() {
          const gate = useQuery({
            enabled: false,
            queryKey,
            queryFn: (context) => readerOf(context).whoAmI(),
          });
          return gate.data === undefined ? <p>Gate loading</p> : <Child />;
        }
        function Follower() {
          useQuery({
            queryKey: ["after-declared-scope", declaration, network],
            queryFn: (context) => readerOf(context).listProjects(),
          });
          return <p>Follower mounted</p>;
        }
        const view = render(
          <QueryClientProvider client={client}>
            <Page />
          </QueryClientProvider>
        );
        const query = client.getQueryCache().find({ exact: true, queryKey });
        let fetched: Promise<unknown> | undefined;
        let follower: RenderResult | undefined;
        try {
          if (query === undefined) throw new Error("the mounted gate is missing");
          // The press's own scope, which closes on its own once its quiet wait passes.
          openInteractiveScope(client);
          act(() => {
            if (network === "network-paused fetch") onlineManager.setOnline(false);
            fetched = (
              declaration === "explicit fetch metadata"
                ? query.fetch(undefined, { meta: readFetchMeta(INTERACTIVE_READ) })
                : readingAs(client, INTERACTIVE_READ, () => query.fetch())
            ).catch(() => undefined);
          });
          if (network === "network-paused fetch") {
            await tick(READ_SCOPE_QUIET_MS * 2 + 1);
            expect(sent).toEqual([]);
            act(() => onlineManager.setOnline(true));
          }
          await tick(0);
          expect(sent.map(({ read }) => read)).toEqual(["interactive"]);
          await tick(READ_SCOPE_QUIET_MS * 2 + 1);
          expect(screen.getByText("Gate loading")).toBeInTheDocument();

          await act(async () => {
            answer.resolve(Response.json(SIGNED_IN));
            await fetched;
          });
          await tick(100, 25);
          expect(
            sent.filter(({ path }) => path === "/api/v1/users"),
            "the child the gate's answer mounted did not send as the person's read"
          ).toEqual([{ path: "/api/v1/users", read: "interactive" }]);
          expect(screen.getByText("carol")).toBeInTheDocument();
          expect(claims()).toBe(0);

          await tick(READ_SCOPE_QUIET_MS * 2 + 1);
          const settled = sent.length;
          const waiting = claims();
          follower = render(
            <QueryClientProvider client={client}>
              <Follower />
            </QueryClientProvider>
          );
          await tick(0);
          expect(claims(), "a read mounted after the declared scope settled sent as the person's").toBe(
            waiting + 1
          );
          expect(sent).toHaveLength(settled);
        } finally {
          await act(async () => {
            answer.resolve(Response.json(SIGNED_IN));
            follower?.unmount();
            view.unmount();
            client.clear();
            onlineManager.setOnline(true);
            await fetched;
          });
        }
      });
    });
  }
}
