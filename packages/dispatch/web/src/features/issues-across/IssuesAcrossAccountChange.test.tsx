import { afterEach, expect, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, cleanup, screen, waitFor } from "@testing-library/react";
import { http } from "msw";

import { answerRequests } from "../../__tests__/network";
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

function issue(key: string, title: string): IssueSummary {
  return {
    key,
    advances: [],
    advances_revision: 0,
    title,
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
    project: "AA",
    created_by: { kind: "user", id: "alice" },
    created_at: "2026-09-10T00:00:00Z",
    updated_at: "2026-09-10T00:00:00Z",
    closed_at: null,
  };
}

// The reader of each account reads their own issues; the names say whose rows are drawn.
const ROWS: Record<string, IssueSummary> = {
  alice: issue("AA-1", "Alice's own issue"),
  bob: issue("BB-1", "Bob's own issue"),
};

test("an account change in another tab draws no row of the reader who left, before the new identity arrives", async () => {
  window.localStorage.setItem(ALICE_PREVIEW, "on");
  window.localStorage.setItem(BOB_PREVIEW, "on");
  let login = "alice";
  const held = Promise.withResolvers<void>();
  let whoAmICalls = 0;
  const reads: string[] = [];
  answerRequests(
    http.get("/api/v2/issues", ({ request }) => {
      reads.push(new URL(request.url).search);
      return Response.json({ items: [ROWS[login]], limit: 100, offset: 0, total: 1 });
    })
  );
  const app = renderApp({
    at: "/issues",
    queryClient: new QueryClient({ defaultOptions: { queries: { retry: false } } }),
    whoAmI: async () => {
      whoAmICalls += 1;
      if (whoAmICalls > 1) await held.promise;
      return { event_head: "0", kind: "user", login };
    },
  });
  const tab = new BroadcastChannel("dispatch-sign-in");
  try {
    expect(await screen.findByRole("row", { name: "AA-1 Alice's own issue" })).toBeVisible();

    login = "bob";
    act(() => {
      tab.postMessage("bob");
    });

    // The reader who left is gone at once, while Dispatch is still asking who is signed in.
    await waitFor(() => expect(whoAmICalls).toBeGreaterThan(1));
    expect(screen.queryByRole("row", { name: "AA-1 Alice's own issue" })).toBeNull();
    expect(screen.queryByText("Alice's own issue")).toBeNull();

    await act(async () => {
      held.resolve();
    });
    expect(await screen.findByRole("row", { name: "BB-1 Bob's own issue" })).toBeVisible();
    expect(screen.queryByRole("row", { name: "AA-1 Alice's own issue" })).toBeNull();
  } finally {
    tab.close();
    app.teardown();
  }
});
