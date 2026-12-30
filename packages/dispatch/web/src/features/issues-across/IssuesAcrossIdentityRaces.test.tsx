import { afterEach, expect, test } from "bun:test";
import { notifyManager, QueryClient } from "@tanstack/react-query";
import { act, cleanup, screen, waitFor } from "@testing-library/react";
import { http } from "msw";
import { answerRequests } from "../../__tests__/network";
import { ApiError } from "../../api/client";
import { oneTaskNotifications } from "../../api/notify-scheduler";
import { APP_QUERY_DEFAULTS, DispatchQueryClient } from "../../api/query-client";
import type { IssueSummary } from "../../api/types";
import { renderApp } from "../../app-sign-out-fixture";
import { userPreferenceStorageKey } from "../shell/userPreference";
import { issue } from "./issues-across-fixture";

const ALICE_PREVIEW = userPreferenceStorageKey("alice", "issues.across");
const BOB_PREVIEW = userPreferenceStorageKey("bob", "issues.across");

afterEach(() => {
  cleanup();
  window.localStorage.removeItem(ALICE_PREVIEW);
  window.localStorage.removeItem(BOB_PREVIEW);
});

// Alice sees two open issues, Bob one, so the summary line names whose list is drawn.
const ROWS: Record<string, IssueSummary[]> = {
  alice: [issue("AA-1"), issue("AA-2")],
  bob: [issue("BB-1")],
};

const title = (login: string) =>
  login === "alice" ? "2 open issues in board order." : "1 open issue in board order.";
const named = (login: string, head = "0") => ({ event_head: head, kind: "user" as const, login });
const gone = () => new ApiError(401, { code: "NO_IDENTITY", error: "Sign in" });
function issueReads(current: () => string) {
  for (const storageKey of [ALICE_PREVIEW, BOB_PREVIEW])
    window.localStorage.setItem(storageKey, "on");
  const callers: string[] = [];
  answerRequests(
    http.post("/api/v2/delivery-rank", () => Response.json({ order: [], stack_lending: [] })),
    http.get("/api/v2/issues", () => {
      const login = current();
      callers.push(login);
      const items = ROWS[login] ?? [];
      return Response.json({ items, total: items.length, offset: 0, limit: 100 });
    })
  );
  return callers;
}

test("cancels a pre-signal identity request and cancels the replacement on a second signal", async () => {
  let login = "alice";
  const calls: string[] = [];
  const old = Promise.withResolvers<void>();
  const superseded = Promise.withResolvers<void>();
  const newer = Promise.withResolvers<void>();
  const readers = issueReads(() => login);
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
  });
  const app = renderApp({
    at: "/issues",
    queryClient: client,
    whoAmI: async () => {
      const call = login;
      calls.push(call);
      if (calls.length === 2) await old.promise;
      if (calls.length === 3) await superseded.promise;
      if (calls.length === 4) await newer.promise;
      return named(call);
    },
  });
  const tab = new BroadcastChannel("dispatch-sign-in");
  try {
    await screen.findByText(title("alice"));
    act(() => {
      void client.invalidateQueries({ queryKey: ["whoami"] });
    });
    await waitFor(() => expect(calls).toEqual(["alice", "alice"]));
    login = "bob";
    act(() => tab.postMessage("bob"));
    await waitFor(() => expect(calls).toEqual(["alice", "alice", "bob"]));
    expect(screen.queryByText(title("alice"))).toBeNull();
    act(() => tab.postMessage(null));
    await waitFor(() => expect(calls).toEqual(["alice", "alice", "bob", "bob"]));
    await act(async () => {
      old.resolve();
      superseded.resolve();
    });
    expect(screen.queryByText(/open issue/)).toBeNull();
    expect(client.getQueryData<ReturnType<typeof named>>(["whoami"])).toEqual(named("alice"));
    await act(async () => newer.resolve());
    await screen.findByText(title("bob"));
    expect(readers).toEqual(["alice", "bob"]);
  } finally {
    tab.close();
    app.teardown();
  }
});

test("null announces nobody, 401 shows sign-in and purges an unscoped read, then Bob enters", async () => {
  let login = "alice";
  const held = Promise.withResolvers<void>();
  let calls = 0;
  issueReads(() => login);
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
  });
  const app = renderApp({
    at: "/issues",
    queryClient: client,
    whoAmI: async () => {
      calls += 1;
      if (calls === 2) await held.promise;
      if (login === "") throw gone();
      return named(login);
    },
  });
  const tab = new BroadcastChannel("dispatch-sign-in");
  try {
    await screen.findByText(title("alice"));
    client.setQueryData(["issue", "AA-1"], { title: "Alice only" });
    login = "";
    act(() => tab.postMessage(null));
    await waitFor(() => expect(calls).toBe(2));
    expect(screen.queryByText(title("alice"))).toBeNull();
    await act(async () => held.resolve());
    await screen.findByRole("link", { name: "Sign in with Google" });
    expect(client.getQueryData(["issue", "AA-1"])).toBeUndefined();
    expect(client.getQueryData<ReturnType<typeof named>>(["whoami"])).toEqual(named("alice"));
    login = "bob";
    act(() => tab.postMessage("bob"));
    await screen.findByText(title("bob"));
    expect(screen.queryByText(title("alice"))).toBeNull();
    expect(client.getQueryData<ReturnType<typeof named>>(["whoami"])).toEqual(named("bob"));
  } finally {
    tab.close();
    app.teardown();
  }
});

test("a pre-signal success queued for React cannot release Bob's hold", async () => {
  notifyManager.setScheduler(oneTaskNotifications());
  let login = "alice";
  let calls = 0;
  const waiting = Promise.withResolvers<void>();
  const started = Promise.withResolvers<void>();
  issueReads(() => login);
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
  });
  const app = renderApp({
    at: "/issues",
    queryClient: client,
    whoAmI: async () => {
      calls += 1;
      const current = login;
      if (current === "bob") {
        started.resolve();
        await waiting.promise;
      }
      return named(current, String(calls));
    },
  });
  const tab = new BroadcastChannel("dispatch-sign-in");
  try {
    await screen.findByText(title("alice"));
    await act(async () => {
      await client.refetchQueries({ queryKey: ["whoami"] });
      expect(client.getQueryData<ReturnType<typeof named>>(["whoami"])).toEqual(
        named("alice", "2")
      );
      login = "bob";
      tab.postMessage("bob");
      await Promise.race([
        started.promise,
        Bun.sleep(2_000).then(() => {
          throw new Error(
            `Bob’s replacement was not started; calls=${calls}, state=${client.getQueryState(["whoami"])?.fetchStatus}`
          );
        }),
      ]);
    });
    expect(client.getQueryState(["whoami"])?.fetchStatus).toBe("fetching");
    expect(screen.queryByText(title("alice"))?.textContent ?? null).toBeNull();
  } finally {
    await act(async () => waiting.resolve());
    tab.close();
    app.teardown();
    notifyManager.setScheduler((notify) => notify());
  }
});

test("Back to a browser-restored page verifies the current login before drawing its old list", async () => {
  let login = "alice";
  let identities = 0;
  const drawnWhenAsked: boolean[] = [];
  const held = Promise.withResolvers<void>();
  const readers = issueReads(() => login);
  const app = renderApp({
    at: "/issues",
    queryClient: new DispatchQueryClient({ defaultOptions: { queries: APP_QUERY_DEFAULTS } }),
    whoAmI: async () => {
      identities += 1;
      if (identities > 1) {
        drawnWhenAsked.push(screen.queryByRole("table", { name: "Issues across projects" }) !== null);
        await held.promise;
      }
      return named(login);
    },
  });
  try {
    expect(await screen.findByText(title("alice"))).toBeVisible();
    expect(identities).toBe(1);
    login = "bob";
    act(() => {
      window.dispatchEvent(Object.assign(new Event("pageshow"), { persisted: true }));
    });
    expect(screen.queryByRole("table", { name: "Issues across projects" })).toBeNull();
    expect(identities).toBe(2);
    expect(drawnWhenAsked).toEqual([false]);
    expect(readers).toEqual(["alice"]);
    await act(async () => held.resolve());
    expect(await screen.findByText(title("bob"))).toBeVisible();
    expect(readers).toEqual(["alice", "bob"]);
  } finally {
    held.resolve();
    app.teardown();
  }
});

test("Alice's preview cannot preload or open the Issues page for Bob", async () => {
  const reads = issueReads(() => "bob");
  window.localStorage.removeItem(BOB_PREVIEW);
  const { preloadRoute, routeAt } = await import("../../route-table");
  expect(preloadRoute(routeAt("/issues"))).toBeUndefined();
  const app = renderApp({ at: "/issues", whoAmI: async () => named("bob") });
  try {
    await screen.findByRole("heading", { name: "Page not found" });
    expect(reads).toEqual([]);
  } finally {
    app.teardown();
  }
});
