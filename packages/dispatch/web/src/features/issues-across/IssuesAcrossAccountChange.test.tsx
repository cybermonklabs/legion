import { afterEach, expect, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, cleanup, screen, waitFor } from "@testing-library/react";
import { http } from "msw";
import { answerRequests } from "../../__tests__/network";
import { ApiError } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import type { IssueSummary } from "../../api/types";
import { renderApp } from "../../app-sign-out-fixture";
import { userPreferenceStorageKey } from "../shell/userPreference";

const ALICE_PREVIEW = userPreferenceStorageKey("alice", "issues.across");
const BOB_PREVIEW = userPreferenceStorageKey("bob", "issues.across");

afterEach(() => {
  cleanup();
  window.localStorage.removeItem(ALICE_PREVIEW);
  window.localStorage.removeItem(BOB_PREVIEW);
});

function issue(key: string): IssueSummary {
  return {
    key,
    advances: [],
    advances_revision: 0,
    title: `Work ${key}`,
    status: "todo",
    priority: null,
    resolved_priority: null,
    priority_from: null,
    rank: key,
    labels: [],
    parent: null,
    blocked_by: [],
    needs: [],
    assignee: null,
    claim: null,
    components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
    route: null,
    repo: null,
    resolved_repo: null,
    due_date: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    last_seq: 2,
    open_asks: 0,
    progress: { tasks: null, children: null },
    primary_artifact_id: "spec",
    created_by: { kind: "user", id: "alice" },
    created_at: "2026-09-10T00:00:00Z",
    updated_at: "2026-09-10T00:00:00Z",
    closed_at: null,
  };
}

// Alice sees two open issues, Bob one, so the summary line names whose list is drawn.
const ROWS: Record<string, IssueSummary[]> = {
  alice: [issue("AA-1"), issue("AA-2")],
  bob: [issue("BB-1")],
};

test("an account change signalled by another tab drops the reader who left at once, and shows the new reader only their own list", async () => {
  window.localStorage.setItem(ALICE_PREVIEW, "on");
  window.localStorage.setItem(BOB_PREVIEW, "on");
  let login = "alice";
  const held = Promise.withResolvers<void>();
  let whoAmICalls = 0;
  const reads: { login: string; search: string }[] = [];
  answerRequests(
    http.get("/api/v2/issues", ({ request }) => {
      const who = login;
      reads.push({ login: who, search: new URL(request.url).search });
      return Response.json({ items: ROWS[who], limit: 100, offset: 0, total: ROWS[who].length });
    })
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const app = renderApp({
    at: "/issues",
    queryClient,
    whoAmI: async () => {
      whoAmICalls += 1;
      if (whoAmICalls > 1) await held.promise;
      return { event_head: "0", kind: "user", login };
    },
  });
  const tab = new BroadcastChannel("dispatch-sign-in");
  try {
    expect(await screen.findByText("2 open issues in board order.")).toBeVisible();

    login = "bob";
    act(() => {
      tab.postMessage("bob");
    });

    // The reader who left is gone at once, while Dispatch is still asking who is signed in.
    await waitFor(() => expect(whoAmICalls).toBeGreaterThan(1));
    expect(screen.queryByText("2 open issues in board order.")).toBeNull();
    expect(screen.queryByText(/open issue/)).toBeNull();

    await act(async () => {
      held.resolve();
    });
    expect(await screen.findByText("1 open issue in board order.")).toBeVisible();
    expect(screen.queryByText("2 open issues in board order.")).toBeNull();

    // No word of Alice's rows is on screen under Bob's count.
    expect(screen.queryByText("Work AA-1")).toBeNull();
    expect(screen.queryByText("Work AA-2")).toBeNull();

    // Each reader's list was read under their own identity; Bob's read is a fresh one.
    expect(reads.map((read) => read.login)).toEqual(["alice", "bob"]);

    // The list Dispatch holds is keyed by the reader it belongs to, so Alice's list could not
    // have been shown under Bob's name even if it had stayed in the cache.
    expect(
      queryClient
        .getQueryCache()
        .findAll()
        .map((query) => query.queryKey)
        .filter((key) => key[0] === "issues-across")
    ).toEqual([["issues-across", "bob", "open-rank"]]);
  } finally {
    tab.close();
    app.teardown();
  }
});

test("an identity read that fails after an account change never draws the reader who left again", async () => {
  window.localStorage.setItem(ALICE_PREVIEW, "on");
  window.localStorage.setItem(BOB_PREVIEW, "on");
  let whoAmICalls = 0;
  answerRequests(
    http.get("/api/v2/issues", () =>
      Response.json({ items: ROWS.alice, limit: 100, offset: 0, total: 2 })
    )
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const app = renderApp({
    at: "/issues",
    queryClient,
    whoAmI: async () => {
      whoAmICalls += 1;
      if (whoAmICalls > 1) throw new ApiError(503, { code: "INTERNAL", error: "Read failed" });
      return { event_head: "0", kind: "user", login: "alice" };
    },
  });
  const tab = new BroadcastChannel("dispatch-sign-in");
  try {
    expect(await screen.findByText("2 open issues in board order.")).toBeVisible();
    act(() => {
      tab.postMessage("bob");
    });
    await waitFor(() => expect(whoAmICalls).toBeGreaterThan(1));
    await act(async () => {
      await Bun.sleep(300);
    });
    // Dispatch was told nothing, so it draws nobody: never Alice's list again.
    expect(screen.queryByText("2 open issues in board order.")).toBeNull();
    expect(screen.queryByText(/open issue/)).toBeNull();
  } finally {
    tab.close();
    app.teardown();
  }
});

test("an identity refresh that learns the new reader before the signal arrives drops the first reader's list", async () => {
  window.localStorage.setItem(ALICE_PREVIEW, "on");
  window.localStorage.setItem(BOB_PREVIEW, "on");
  let login = "alice";
  const reads: string[] = [];
  answerRequests(
    http.get("/api/v2/issues", () => {
      reads.push(login);
      return Response.json({
        items: ROWS[login],
        limit: 100,
        offset: 0,
        total: ROWS[login].length,
      });
    })
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const app = renderApp({
    at: "/issues",
    queryClient,
    whoAmI: async () => ({ event_head: "0", kind: "user", login }),
  });
  const tab = new BroadcastChannel("dispatch-sign-in");
  try {
    expect(await screen.findByText("2 open issues in board order.")).toBeVisible();
    // A read of Alice's that no page of hers cleans up on its own.
    queryClient.setQueryData(["asks", "alice"], { items: ["Alice's ask"] });

    // A background refresh learns Bob before any tab announces him.
    login = "bob";
    await act(async () => {
      await queryClient.refetchQueries({ queryKey: whoAmIQuery().queryKey });
    });
    expect(await screen.findByText("1 open issue in board order.")).toBeVisible();
    expect(screen.queryByText("2 open issues in board order.")).toBeNull();

    // Nothing Alice read is left in the cache for the new reader's shell to draw.
    expect(queryClient.getQueryData(["asks", "alice"])).toBeUndefined();
    const keysHeld = queryClient
      .getQueryCache()
      .findAll()
      .map((query) => JSON.stringify(query.queryKey));
    expect(keysHeld.filter((key) => key.includes("alice"))).toEqual([]);

    // The announcement that follows finds nothing of Alice's left to show.
    act(() => {
      tab.postMessage("bob");
    });
    await act(async () => {
      await Bun.sleep(300);
    });
    expect(screen.queryByText("2 open issues in board order.")).toBeNull();
    expect(reads).toEqual(["alice", "bob"]);
  } finally {
    tab.close();
    app.teardown();
  }
});

test("neither an answer kept from before the change nor one that lands after it shows a row of the reader who left", async () => {
  window.localStorage.setItem(ALICE_PREVIEW, "on");
  window.localStorage.setItem(BOB_PREVIEW, "on");
  let login = "alice";
  const late = Promise.withResolvers<void>();
  const landed: string[] = [];
  answerRequests(
    http.get("/api/v2/issues", async () => {
      const who = login;
      // Alice's second read is still on its way when Bob signs in, and lands after he is drawn.
      if (who === "alice" && landed.length === 1) await late.promise;
      landed.push(who);
      return Response.json({ items: ROWS[who], limit: 100, offset: 0, total: ROWS[who].length });
    })
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const app = renderApp({
    at: "/issues",
    queryClient,
    whoAmI: async () => ({ event_head: "0", kind: "user", login }),
  });
  const tab = new BroadcastChannel("dispatch-sign-in");
  try {
    expect(await screen.findByText("2 open issues in board order.")).toBeVisible();

    // An account-dependent read of Alice's that no page of hers cleans up, kept from before.
    queryClient.setQueryData(["inbox"], { items: ["Alice's inbox row"] });
    // A second read of Alice's list, held on its way.
    await act(async () => {
      void queryClient.refetchQueries({ queryKey: ["issues-across", "alice", "open-rank"] });
      await Promise.resolve();
    });

    login = "bob";
    act(() => {
      tab.postMessage("bob");
    });
    expect(await screen.findByText("1 open issue in board order.")).toBeVisible();

    // Now Alice's held read lands, under her name, after Bob is drawn.
    await act(async () => {
      late.resolve();
      await Promise.resolve();
    });
    await waitFor(() => expect(landed).toContain("alice"));

    expect(screen.queryByText("2 open issues in board order.")).toBeNull();
    expect(screen.queryByText("Work AA-1")).toBeNull();
    expect(screen.queryByText("Work AA-2")).toBeNull();
    expect(queryClient.getQueryData(["inbox"])).toBeUndefined();
    expect(
      queryClient
        .getQueryCache()
        .findAll()
        .map((query) => query.queryKey)
        .filter((key) => key[0] === "issues-across" && key[1] === "alice")
    ).toEqual([]);
  } finally {
    late.resolve();
    tab.close();
    app.teardown();
  }
});
