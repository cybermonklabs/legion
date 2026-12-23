import { expect, spyOn, test } from "bun:test";
import { ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS } from "@legion/contracts/dispatch-api-constants";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { statesOf } from "../../__tests__/registry-states";
import { api } from "../../api/client";
import { projectIssuesQueryKey } from "../../api/queries";
import type { Agent, IssueClaim, IssueSummary } from "../../api/types";
import { useIssueFilters } from "./issue-filters";

function agent(sessionID: string): Agent {
  return {
    session_id: sessionID,
    title: "Implementer",
    dir: "/w",
    host: "host",
    machine_id: "host",
    roles: [],
    capabilities: [],
    last_seen: 1,
    open_asks: 0,
    last_activity: null,
    state: "live",
  };
}

function heldBy(actor: IssueClaim["actor"]): IssueSummary {
  return issue({ claim: { actor, at: "2026-09-24T06:00:00Z" } });
}

function issue(overrides: Partial<IssueSummary> = {}): IssueSummary {
  return {
    advances: [],
    advances_revision: 0,
    route: null,
    repo: null,
    resolved_repo: null,
    due_date: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    key: "CORE-1",
    labels: [],
    last_seq: 0,
    open_asks: 0,
    progress: { tasks: null, children: null },
    parent: null,
    blocked_by: [],
    needs: [],
    primary_artifact_id: "artifact-1",
    assignee: null,
    claim: null,
    components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
    status: "todo",
    priority: null,
    priority_from: null,
    resolved_priority: null,
    rank: "U",
    title: "Core work",
    updated_at: "2026-09-10T00:00:00Z",
    closed_at: overrides.status === "done" ? "2026-09-10T00:00:00Z" : null,
    created_by: null,
    created_at: "2026-09-10T00:00:00Z",
    ...overrides,
  };
}

/** The filters over `listed`, the issues they judge, whose claim holders the registry read
 *  names while the Unclaimed filter is on. */
function renderFilters(
  initialEntry = "/projects/CORE",
  listed: readonly IssueSummary[] = [],
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
) {
  return renderHook(() => useIssueFilters(listed), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(
        MemoryRouter,
        { initialEntries: [initialEntry] },
        createElement(QueryClientProvider, { client }, children)
      ),
  });
}

test("parses every filter from the URL and counts them", () => {
  const hook = renderFilters(
    "/projects/CORE?label=a&label=b&q=ship&needs-you=1&unread=1&status=todo&status=done"
  );
  try {
    expect(hook.result.current.labels).toEqual(["a", "b"]);
    // A `?status=` in the URL is the table's own column filter: this hook neither reads it nor
    // counts or chips it.
    expect(hook.result.current.search).toBe("ship");
    expect(hook.result.current.needsYou).toBe(true);
    expect(hook.result.current.unread).toBe(true);
    expect(hook.result.current.activeFilterCount).toBe(5);
    expect(hook.result.current.activeFilters.map((filter) => filter.label)).toEqual([
      "Label: a",
      "Label: b",
      "Search: ship",
      "Needs you",
      "Unread",
    ]);
  } finally {
    hook.unmount();
  }
});

test("setters round-trip through the URL and clearing removes the parameter", () => {
  const hook = renderFilters();
  try {
    act(() => hook.result.current.setSearch("plan"));
    expect(hook.result.current.search).toBe("plan");
    act(() => hook.result.current.setNeedsYou(true));
    act(() => hook.result.current.setUnread(true));
    act(() => hook.result.current.setLabels(["frontend"]));
    expect(hook.result.current.activeFilterCount).toBe(4);
    // One chip per click, a render between them - as the strip drives it.
    while (hook.result.current.activeFilters.length > 0) {
      act(() => hook.result.current.activeFilters[0]?.remove());
    }
    expect(hook.result.current.activeFilterCount).toBe(0);
    expect(hook.result.current.search).toBe("");
    expect(hook.result.current.labels).toEqual([]);
  } finally {
    hook.unmount();
  }
});

test("matches applies needs-you, unread and search but never status", () => {
  const hook = renderFilters("/projects/CORE?q=ship&needs-you=1&unread=1");
  try {
    const { matches } = hook.result.current;
    const match = issue({ key: "CORE-2", last_seq: 4, open_asks: 1, title: "Ship the work" });
    expect(matches(match, 3)).toBe(true);
    // Status never enters the predicate: the table applies it separately, the Board's columns
    // are the statuses.
    expect(matches({ ...match, status: "done" }, 3)).toBe(true);
    expect(matches({ ...match, open_asks: 0 }, 3)).toBe(false);
    expect(matches(match, 4)).toBe(false);
    expect(matches({ ...match, key: "OTHER-1", title: "Quiet work" }, 3)).toBe(false);
    // The key matches the query too.
    expect(matches({ ...match, key: "SHIP-1", title: "Quiet work" }, 3)).toBe(true);
  } finally {
    hook.unmount();
  }
});

// The Board's search box says "Search by key or title" (`IssueBoard.tsx`), so a word found only
// in another field - a label, the assignee - narrows the Board to nothing.
test("the Board's search matches an issue's key and title alone", () => {
  const hook = renderFilters("/projects/CORE?q=ship");
  try {
    const { matches } = hook.result.current;
    const quiet = issue({ key: "CORE-2", title: "Quiet work" });
    expect(matches({ ...quiet, title: "Ship the work" }, 0)).toBe(true);
    expect(matches({ ...quiet, key: "SHIP-1" }, 0)).toBe(true);
    expect(matches({ ...quiet, labels: ["ship"] }, 0)).toBe(false);
    expect(matches({ ...quiet, assignee: "ship" }, 0)).toBe(false);
  } finally {
    hook.unmount();
  }
});

test("Roots only keeps the issues with no parent and lives in the address as roots=1", () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const hook = renderHook(() => ({ filters: useIssueFilters(), location: useLocation() }), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(
        MemoryRouter,
        { initialEntries: ["/projects/CORE?q=work&roots=1"] },
        createElement(QueryClientProvider, { client }, children)
      ),
  });
  try {
    const root = issue({ key: "CORE-1" });
    const child = issue({ key: "CORE-2", parent: "CORE-1" });
    expect(hook.result.current.filters.roots).toBe(true);
    expect(hook.result.current.filters.activeFilterCount).toBe(2);
    expect(hook.result.current.filters.activeFilters.map((filter) => filter.label)).toEqual([
      "Search: work",
      "Roots only",
    ]);
    expect(hook.result.current.filters.matches(root, 0)).toBe(true);
    expect(hook.result.current.filters.matches(child, 0)).toBe(false);
    // The other narrowings still apply to a root.
    expect(hook.result.current.filters.matches({ ...root, title: "Quiet" }, 0)).toBe(false);

    act(() => hook.result.current.filters.activeFilters[1]?.remove());
    expect(hook.result.current.filters.roots).toBe(false);
    expect(hook.result.current.location.search).toBe("?q=work");
    expect(hook.result.current.filters.matches(child, 0)).toBe(true);

    act(() => hook.result.current.filters.setRoots(true));
    expect(hook.result.current.location.search).toBe("?q=work&roots=1");
    expect(hook.result.current.filters.matches(child, 0)).toBe(false);
  } finally {
    hook.unmount();
  }
});

test("an open Unclaimed filter follows claim and registry heartbeats in either order", async () => {
  const live = agent("session-one");
  const lastSeen = Date.now() - ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS - 60_000;
  const claimed = issue({
    claim: heldBy({ kind: "session", id: live.session_id }).claim,
    claim_liveness: {
      holder_state: "live",
      last_seen: new Date(lastSeen).toISOString(),
      takeable_at: null,
    },
  });
  const agents = spyOn(api, "listAgentStates").mockImplementation(statesOf([live]));
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const hook = renderFilters("/projects/CORE?unclaimed=1", [claimed], client);
  try {
    await waitFor(() => expect(agents).toHaveBeenCalled());
    expect(hook.result.current.matches(claimed, 0)).toBe(false);
    agents.mockImplementation(statesOf([{ ...live, state: "unresponsive", last_seen: lastSeen }]));
    await act(() => client.refetchQueries());
    await waitFor(() => expect(hook.result.current.matches(claimed, 0)).toBe(true));
    const refreshed = {
      ...claimed,
      claim_liveness: {
        holder_state: "live",
        last_seen: new Date().toISOString(),
        takeable_at: null,
      },
    };
    expect(hook.result.current.matches(refreshed, 0)).toBe(false);
  } finally {
    hook.unmount();
    agents.mockRestore();
  }
});

test("unclaimed excludes a claim whose holder is missing from the agent list", async () => {
  const running: IssueClaim["actor"] = { kind: "session", id: "session-one" };
  const unlisted: IssueClaim["actor"] = { kind: "session", id: "session-hidden" };
  const quiet: IssueClaim["actor"] = { kind: "session", id: "session-quiet" };
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([agent(running.id), { ...agent(quiet.id), state: "unresponsive" }])
  );
  const hook = renderFilters("/projects/CORE?unclaimed=1", [
    heldBy(running),
    heldBy(unlisted),
    heldBy(quiet),
  ]);
  try {
    expect(hook.result.current.unclaimed).toBe(true);
    expect(hook.result.current.activeFilterCount).toBe(1);
    expect(hook.result.current.activeFilters.map((filter) => filter.label)).toEqual(["Unclaimed"]);
    expect(hook.result.current.matches(issue(), 0)).toBe(true);
    expect(hook.result.current.matches(heldBy(unlisted), 0)).toBe(false);
    expect(
      hook.result.current.matches(
        {
          ...heldBy(unlisted),
          claim_liveness: { holder_state: "gone", last_seen: null, takeable_at: null },
        },
        0
      )
    ).toBe(true);
    await waitFor(() => expect(hook.result.current.matches(heldBy(quiet), 0)).toBe(true));
    expect(hook.result.current.matches(heldBy(unlisted), 0)).toBe(false);
    expect(hook.result.current.matches(heldBy(running), 0)).toBe(false);
    // A human's claim has no session to end, so it never lapses.
    expect(hook.result.current.matches(heldBy({ kind: "user", id: "alice" }), 0)).toBe(false);
    act(() => hook.result.current.setUnclaimed(false));
    expect(hook.result.current.matches(heldBy(running), 0)).toBe(true);
  } finally {
    hook.unmount();
    agents.mockRestore();
  }
});

// A holder that has only missed its heartbeats is still working the issue, and the server
// refuses a second agent's take, so the filter keeps the issue out of the pickable list. Past
// the claim's grace the server grants that take, and a filter that still hid the issue would
// hide work anyone may pick up (dispatch://INFRA-392).
test("unclaimed holds an unresponsive holder's issue back until its claim is takeable", async () => {
  const stalled: IssueClaim["actor"] = { kind: "session", id: "session-stalled" };
  const quiet = (lastSeen: number): Agent => ({
    ...agent(stalled.id),
    last_seen: lastSeen,
    state: "unresponsive",
  });
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([quiet(Date.now() - (ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS - 60_000))])
  );
  const held = renderFilters("/projects/CORE?unclaimed=1", [heldBy(stalled)]);
  try {
    await waitFor(() => expect(held.result.current.unclaimedUnchecked).toBeUndefined());
    expect(held.result.current.matches(heldBy(stalled), 0)).toBe(false);
  } finally {
    held.unmount();
  }
  agents.mockImplementation(
    statesOf([quiet(Date.now() - (ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS + 60_000))])
  );
  const takeable = renderFilters("/projects/CORE?unclaimed=1", [heldBy(stalled)]);
  try {
    await waitFor(() => expect(takeable.result.current.matches(heldBy(stalled), 0)).toBe(true));
  } finally {
    takeable.unmount();
    agents.mockRestore();
  }
});

test("the query key is the plain list without labels and the labelled list with them", () => {
  expect(projectIssuesQueryKey("CORE", [])).toEqual(["issues", "project", "CORE"]);
  expect(projectIssuesQueryKey("CORE", ["a"])).toEqual([
    "issues",
    "project",
    "CORE",
    "labels",
    ["a"],
  ]);
});
