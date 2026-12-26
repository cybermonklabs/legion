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

    // Each reader's list was read under their own identity; Bob's read is a fresh one.
    expect(reads.map((read) => read.login)).toEqual(["alice", "bob"]);
  } finally {
    tab.close();
    app.teardown();
  }
});
