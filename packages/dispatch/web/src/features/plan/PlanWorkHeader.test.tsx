import { expect, test } from "bun:test";
import { QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";

import { pickNamed } from "../../__tests__/list-picks";
import { answerRequests } from "../../__tests__/network";
import { plannerAgent } from "../../__tests__/search-fixture";
import { type PlanCheckIn, planItemsQuery, planUpdatesKey } from "../../api/plan-items";
import { DispatchQueryClient } from "../../api/query-client";
import { PlanWorkHeader } from "./PlanWorkHeader";

const ISSUE = "CORE-1";
const ITEMS = "/api/v2/issues/CORE-1/items";
const GOAL = "/api/v2/issues/CORE-1/goal";
const UPDATES = "/api/v2/issues/CORE-1/plan-updates";
const ACTOR = { id: "alice", kind: "user" };
const AT = new Date(0).toISOString();

interface GoalFixture {
  ended_at: null;
  end_reason: null;
  goal_id: string;
  holder: { kind: "architect_role" | "session"; session_id: string | null };
  issue: string;
  objective: { plan_link: string; spec: null; title: string };
  started_at: string;
  started_by: typeof ACTOR;
}

function goal(id: string, session: string | null): GoalFixture {
  return {
    ended_at: null,
    end_reason: null,
    goal_id: id,
    holder: { kind: session === null ? "architect_role" : "session", session_id: session },
    issue: ISSUE,
    objective: { plan_link: "https://example.test/plan", spec: null, title: "Ship" },
    started_at: AT,
    started_by: ACTOR,
  };
}

function checkIn(seq: number, note: string, changes: PlanCheckIn["changes"] = null): PlanCheckIn {
  return { actor: ACTOR, at: AT, changes, note, seq };
}

function planState({
  current = null,
  latest = null,
  legion = false,
}: {
  current?: GoalFixture | null;
  latest?: PlanCheckIn | null;
  legion?: boolean;
} = {}) {
  return Response.json({
    closed: { done: 0, dropped: 0 },
    goal: current,
    items: [],
    latest_check_in: latest,
    legion_managed: legion,
  });
}

function renderHeader() {
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  });
  const user = userEvent.setup();
  answerRequests(
    http.get("/auth/whoami", () => Response.json({ event_head: "0", kind: "user", login: "alice" }))
  );

  function Header() {
    const items = useQuery(planItemsQuery(ISSUE));
    return <PlanWorkHeader closed={false} issue={ISSUE} items={items} />;
  }
  function tree(show: boolean) {
    return (
      <MemoryRouter>
        <QueryClientProvider client={client}>{show ? <Header /> : null}</QueryClientProvider>
      </MemoryRouter>
    );
  }
  const view = render(tree(true));
  return { client, show: (show: boolean) => view.rerender(tree(show)), user };
}

test("Legion start ignores a prior box pick and sends a bodyless PUT", async () => {
  let current: GoalFixture | null = null;
  let legion = false;
  const writes: { body: string; contentType: string | null }[] = [];
  answerRequests(
    http.get(ITEMS, () => planState({ current, legion })),
    http.get("/api/v1/agents", () => Response.json([plannerAgent()])),
    http.put(GOAL, async ({ request }) => {
      writes.push({ body: await request.text(), contentType: request.headers.get("content-type") });
      current = goal("legion-goal", null);
      current.holder.session_id = "planner-session";
      return Response.json({ goal: current });
    })
  );
  const { client, user } = renderHeader();
  const start = await screen.findByRole("button", { name: "Start goal" });
  await user.click(screen.getByRole("button", { name: pickNamed("Goal session") }));
  await user.click(await screen.findByRole("option", { name: "Planner" }));
  legion = true;
  await act(() => client.invalidateQueries({ queryKey: planItemsQuery(ISSUE).queryKey }));
  expect(screen.queryByRole("button", { name: pickNamed("Goal session") })).toBeNull();
  act(() => start.focus());
  await user.keyboard("{Enter}");
  expect(await screen.findByRole("button", { name: "Stop goal" })).toHaveFocus();
  expect(writes).toEqual([{ body: "", contentType: null }]);
});

test("box start and Move goal each PUT only the picked session", async () => {
  let current: GoalFixture | null = null;
  const writes: unknown[] = [];
  answerRequests(
    http.get(ITEMS, () => planState({ current })),
    http.get("/api/v1/agents", () =>
      Response.json([
        plannerAgent(),
        plannerAgent({ session_id: "builder-session", title: "Builder" }),
      ])
    ),
    http.put(GOAL, async ({ request }) => {
      writes.push(await request.json());
      current = goal("box-goal", writes.length === 1 ? "planner-session" : "builder-session");
      return Response.json({ goal: current });
    })
  );
  const { user } = renderHeader();
  const start = await screen.findByRole("button", { name: "Start goal" });
  expect(start).toHaveAttribute("aria-disabled", "true");
  await user.click(screen.getByRole("button", { name: pickNamed("Goal session") }));
  await user.click(await screen.findByRole("option", { name: "Planner" }));
  await user.click(start);
  const move = await screen.findByRole("button", { name: "Move goal" });
  expect(screen.getByRole("button", { name: "Stop goal" })).toBeVisible();
  expect(move).toHaveAttribute("aria-disabled", "true");
  await user.click(screen.getByRole("button", { name: pickNamed("Goal session") }));
  const builder = await screen.findByRole("option", { name: "Builder" });
  expect(screen.queryByRole("option", { name: "Planner" })).toBeNull();
  await user.click(builder);
  await user.click(move);
  await waitFor(() => expect(screen.getByText("Goal holder:")).toHaveTextContent("Builder"));
  expect(writes).toEqual([{ session_id: "planner-session" }, { session_id: "builder-session" }]);
});

test("a pending guarded stop stays held after remount and a conflict refreshes the goal", async () => {
  let current = goal("visible:goal", "first");
  const deletes: string[] = [];
  const reply = Promise.withResolvers<Response>();
  answerRequests(
    http.get(ITEMS, () => planState({ current })),
    http.delete(GOAL, ({ request }) => {
      deletes.push(new URL(request.url).search);
      return reply.promise;
    })
  );
  const { show, user } = renderHeader();
  try {
    await user.click(await screen.findByRole("button", { name: "Stop goal" }));
    await waitFor(() => expect(deletes).toEqual(["?goal_id=visible%3Agoal"]));

    show(false);
    show(true);
    const stop = await screen.findByRole("button", { name: "Stop goal" });
    expect(stop).toHaveAttribute("aria-disabled", "true");
    await user.click(stop);

    current = goal("replacement-goal", "other");
    reply.resolve(
      Response.json({ code: "GOAL_CHANGED", error: "The current goal changed." }, { status: 409 })
    );
    expect(await screen.findByRole("alert")).toHaveTextContent("The current goal changed.");
    await waitFor(() => expect(screen.getByText("Goal holder:")).toHaveTextContent("other"));
    expect(deletes).toEqual(["?goal_id=visible%3Agoal"]);
  } finally {
    reply.resolve(Response.json(null));
  }
});

test("a landed stop cannot be sent again after remount while its items refresh is held or fails", async () => {
  const current = goal("visible:goal", null);
  const deletes: string[] = [];
  const stopReply = Promise.withResolvers<void>();
  const refreshReply = Promise.withResolvers<void>();
  let stopped = false;
  let failRefresh = true;
  let refreshes = 0;
  answerRequests(
    http.get(ITEMS, async () => {
      if (!stopped) return planState({ current, legion: true });
      refreshes++;
      await refreshReply.promise;
      return failRefresh
        ? Response.json({ error: "Plan refresh unavailable" }, { status: 503 })
        : planState({ legion: true });
    }),
    http.delete(GOAL, async ({ request }) => {
      deletes.push(new URL(request.url).search);
      await stopReply.promise;
      stopped = true;
      return Response.json({ goal: { ...current, ended_at: AT } });
    })
  );
  const { show, user } = renderHeader();
  const tryStaleStop = async () => {
    const stop = screen.queryByRole("button", { name: "Stop goal" });
    if (stop === null) return;
    await user.click(stop);
    expect(stop).toHaveAttribute("aria-disabled", "true");
  };
  try {
    await user.click(await screen.findByRole("button", { name: "Stop goal" }));
    await waitFor(() => expect(deletes).toEqual(["?goal_id=visible%3Agoal"]));

    show(false);
    show(true);
    stopReply.resolve();
    await waitFor(() => expect(refreshes).toBeGreaterThan(0));

    show(false);
    show(true);
    await tryStaleStop();

    refreshReply.resolve();
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Plan refresh unavailable");
    await tryStaleStop();

    failRefresh = false;
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Start goal" })).not.toHaveAttribute(
        "aria-disabled"
      )
    );
    expect(screen.queryByRole("alert")).toBeNull();
    expect(deletes).toEqual(["?goal_id=visible%3Agoal"]);
  } finally {
    stopReply.resolve();
    refreshReply.resolve();
  }
});

test("an older items response without a goal ID never enables an unguarded stop", async () => {
  const deletes: string[] = [];
  answerRequests(
    http.get(ITEMS, () =>
      Response.json({
        closed: { done: 0, dropped: 0 },
        goal: { holder: { kind: "architect_role" }, started_at: AT },
        items: [],
        latest_check_in: null,
        legion_managed: true,
      })
    ),
    http.delete(GOAL, ({ request }) => {
      deletes.push(request.url);
      return Response.json({ error: "Stop needs a goal ID" }, { status: 400 });
    })
  );
  const { user } = renderHeader();
  const stop = await screen.findByRole("button", { name: "Stop goal" });
  expect(stop).toHaveAttribute("aria-disabled", "true");
  await user.click(stop);
  expect(deletes).toEqual([]);
});

test("Retry reads Plan state again after a mixed-version refusal", async () => {
  let upgraded = false;
  answerRequests(
    http.get(ITEMS, () =>
      upgraded
        ? planState({ legion: true })
        : Response.json({ code: "NO_ROUTE", error: `no route for GET ${ITEMS}` }, { status: 404 })
    )
  );
  const { user } = renderHeader();
  const retry = await screen.findByRole("button", { name: "Retry" });
  expect(screen.getByRole("alert")).toHaveTextContent("a new release of Dispatch is in progress");
  upgraded = true;
  await user.click(retry);
  await screen.findByRole("button", { name: "Start goal" });
});

test("older check-ins do not replace an in-flight refresh and use its new cursor", async () => {
  const cursors: (string | null)[] = [];
  const refresh = Promise.withResolvers<Response>();
  answerRequests(
    http.get(ITEMS, () => planState({ latest: checkIn(20, "Latest note"), legion: true })),
    http.get(UPDATES, ({ request }) => {
      const before = new URL(request.url).searchParams.get("before");
      cursors.push(before);
      if (before !== null) {
        return Response.json({ items: [checkIn(15, "An older note")], next_before: null });
      }
      return cursors.length === 1
        ? Response.json({ items: [checkIn(20, "First history note")], next_before: 20 })
        : refresh.promise;
    })
  );
  const { client, user } = renderHeader();
  try {
    await user.click(await screen.findByRole("button", { name: "Check-in history" }));
    await screen.findByText("First history note");
    const older = screen.getByRole("button", { name: "Older check-ins" });
    act(() => {
      void client.invalidateQueries({ queryKey: planUpdatesKey(ISSUE) });
    });
    await waitFor(() => expect(cursors).toEqual([null, null]));
    expect(older).toHaveAttribute("aria-disabled", "true");
    await user.click(older);
    expect(cursors).toEqual([null, null]);

    refresh.resolve(Response.json({ items: [checkIn(21, "Refreshed note")], next_before: 21 }));
    await screen.findByText("Refreshed note");
    await user.click(older);
    await screen.findByText("An older note");
    expect(screen.getByText("Refreshed note")).toBeVisible();
    expect(cursors).toEqual([null, null, "21"]);
    expect(screen.getByRole("button", { name: "Check-in history" })).toHaveFocus();
  } finally {
    refresh.resolve(Response.json({ items: [], next_before: null }));
  }
});

test("Retry after an older-page refusal reuses that cursor instead of refreshing the first page", async () => {
  const cursors: (string | null)[] = [];
  answerRequests(
    http.get(ITEMS, () => planState({ latest: checkIn(20, "Latest note"), legion: true })),
    http.get(UPDATES, ({ request }) => {
      const before = new URL(request.url).searchParams.get("before");
      cursors.push(before);
      if (before === null) {
        return Response.json({ items: [checkIn(20, "Newest history note")], next_before: 20 });
      }
      return cursors.length === 2
        ? Response.json({ error: "Older notes unavailable" }, { status: 503 })
        : Response.json({ items: [checkIn(15, "Recovered older note")], next_before: null });
    })
  );
  const { user } = renderHeader();
  await user.click(await screen.findByRole("button", { name: "Check-in history" }));
  await user.click(await screen.findByRole("button", { name: "Older check-ins" }));
  const alert = await screen.findByRole("alert");
  expect(alert).toHaveTextContent("Older notes unavailable");
  await user.click(within(alert).getByRole("button", { name: "Retry older check-ins" }));
  await screen.findByText("Recovered older note");
  expect(cursors).toEqual([null, "20", "20"]);
});

test("check-in history shows attribution changes even when their links do not change", async () => {
  const link = "https://example.test/decision";
  const item = { block_id: "task", issue: ISSUE, item_id: "item", title: "Owner item" };
  const otherItem = { ...item, block_id: "other-task", item_id: "other-item" };
  const clearedItem = { ...item, block_id: "cleared-task", item_id: "cleared-item" };
  const changedName = checkIn(21, "Names and confirmation", [
    {
      from: {
        ...item,
        decided_by: { confirmed: true, link, person: "Bob" },
        requested_by: { link, person: "Alice" },
      },
      item_id: "item",
      revision: 2,
      to: {
        ...item,
        decided_by: { confirmed: true, link, person: "Carol" },
        requested_by: { link, person: "Dave" },
      },
    },
    {
      from: { ...otherItem, decided_by: { confirmed: true, link, person: "Eve" } },
      item_id: "other-item",
      revision: 3,
      to: { ...otherItem, decided_by: { confirmed: false, link, person: "Eve" } },
    },
    {
      from: {
        ...clearedItem,
        decided_by: { confirmed: true, link, person: "Frances" },
        reason: "Old reason",
        requested_by: { link, person: "Alice" },
      },
      item_id: "cleared-item",
      revision: 4,
      to: clearedItem,
    },
  ]);
  answerRequests(
    http.get(ITEMS, () => planState({ latest: changedName, legion: true })),
    http.get(UPDATES, () => Response.json({ items: [changedName], next_before: null }))
  );
  const { user } = renderHeader();
  await user.click(await screen.findByRole("button", { name: "Check-in history" }));
  const entries = within(screen.getByRole("list", { name: "Check-in entries" }));
  expect(await entries.findByRole("link", { name: "Requested by Dave" })).toHaveAttribute(
    "href",
    link
  );
  expect(entries.getByRole("link", { name: "Decided by Carol" })).toHaveAttribute("href", link);
  expect(
    entries.getByRole("link", { name: "Decision attributed to Eve (unconfirmed)" })
  ).toHaveAttribute("href", link);
  expect(entries.getByText("Requester cleared")).toBeVisible();
  expect(entries.getByText("Decision cleared")).toBeVisible();
  expect(entries.getByText("Reason cleared")).toBeVisible();
});
