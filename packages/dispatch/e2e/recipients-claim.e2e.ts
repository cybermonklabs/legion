/** @stack real claims and routes the server computes, with live card updates */
import { MIN_REFETCH_INTERVAL_MS } from "../web/src/api/query-refresh";

import { setLiveSessions } from "./agents";
import {
  claimIssue,
  createAsk,
  createIssue,
  createProject,
  getAsk,
  getIssue,
  patchIssue,
  putIssueState,
  releaseClaim,
} from "./api";
import { openCardRecipients } from "./ask-card";
import { inboxRow } from "./inbox-pane";
import { inboxAnswerAsks, inboxRead, withInboxAnswerAsks } from "./pick-writes";
import { expect, test } from "./test";
import { asUser } from "./users";

const asker = { kind: "session" as const, id: "e2e-reach-asker" };
const claimant = { kind: "session" as const, id: "e2e-reach-claimant" };
const routed = "e2e-reach-routed";
const ROSTER = { intervals: [50, 50, 100, 200, 500], timeout: 15_000 };

test("the ask card lists the issue's claimant and route, and drops the claimant on release without a reload", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Who else hears the answer" });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship it?" },
    { actor: asker, as: "agent" }
  );
  await claimIssue(issue.key, { actor: claimant, as: "agent" });
  await patchIssue(issue.key, { route: `session:${routed}` });
  await setLiveSessions([
    { session_id: asker.id, title: "Asker (e2e)" },
    { session_id: claimant.id, title: "Claimant (e2e)" },
    { session_id: routed, title: "Routed (e2e)" },
  ]);
  const read = await getAsk(ask.id);
  expect((read.followers ?? []).map((row) => row.session_id)).toEqual([asker.id]);
  expect([read.claimant, read.route]).toEqual([claimant.id, `session:${routed}`]);

  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  try {
    await page.goto("/");
    const card = page.getByTestId(`ask-${ask.id}`);
    const recipients = await openCardRecipients(card);
    await expect(recipients).toContainText("Reaches 3");
    await expect(
      recipients.getByRole("list", { name: "Followers" }).locator(`[title='${asker.id}']`)
    ).toHaveCount(1);
    const viaIssue = recipients.getByRole("list", { name: "Via claim or route" });
    const claimRow = viaIssue
      .getByRole("listitem")
      .filter({ has: page.locator(`[title='${claimant.id}']`) });
    await expect(claimRow).toContainText("Claimant (e2e)");
    await expect(claimRow).toContainText("via claim");
    const routeRow = viaIssue
      .getByRole("listitem")
      .filter({ has: page.locator(`[title='${routed}']`) });
    await expect(routeRow).toContainText("Routed (e2e)");
    await expect(routeRow).toContainText("via route");
    await expect(viaIssue.getByRole("button")).toHaveCount(0);
    await expect(recipients.getByRole("img", { exact: true, name: "Running" })).toHaveCount(3);
    await expect(claimRow.getByRole("link", { name: "Claimant (e2e)" })).toHaveAttribute(
      "href",
      `/agents/${claimant.id}/live`
    );

    await recipients
      .getByRole("listitem")
      .filter({ has: page.locator(`[title='${asker.id}']`) })
      .getByRole("button", { name: "Unfollow" })
      .click();
    const dialog = page.getByRole("dialog", { name: "Unfollow" });
    await expect(dialog).toContainText(
      "Unfollow Asker (e2e) from this ask? Its answer and replies will no longer reach them. They will be told."
    );
    await dialog.getByRole("button", { name: "Cancel" }).click();
    await expect(dialog).toHaveCount(0);

    await releaseClaim(issue.key, { actor: claimant, as: "agent" });
    await expect(recipients).toContainText("Reaches 2");
    await expect(recipients.locator(`[title='${claimant.id}']`)).toHaveCount(0);
    await expect(routeRow).toContainText("via route");
    await expect(recipients.locator(`[title='${asker.id}']`)).toHaveCount(1);
  } finally {
    await alice.close();
  }
});

test("a follower that holds the claim is listed once, and unfollowing it says the claim still reaches it", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "The asker works the issue" });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship it?" },
    { actor: asker, as: "agent" }
  );
  await claimIssue(issue.key, { actor: asker, as: "agent" });
  await setLiveSessions([
    { session_id: asker.id, title: "Asker (e2e)" },
    { roles: ["reviewer"], session_id: routed, title: "Reviewer (e2e)" },
  ]);
  const probe = await createIssue({
    project: "CORE",
    title: "A roster probe for the reviewer role",
  });
  await patchIssue(probe.key, { route: "role:reviewer" });
  await expect.poll(async () => (await getIssue(probe.key)).route_holder, ROSTER).toBe(routed);

  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  try {
    await page.clock.install();
    await page.goto("/");
    const card = page.getByTestId(`ask-${ask.id}`);
    const recipients = await openCardRecipients(card);
    await expect(recipients).toContainText("Reaches 1");
    await expect(recipients.locator(`[title='${asker.id}']`)).toHaveCount(1);
    await expect(recipients.getByRole("list", { name: "Via claim or route" })).toHaveCount(0);

    await recipients.getByRole("button", { name: "Unfollow" }).click();
    const dialog = page.getByRole("dialog", { name: "Unfollow" });
    await expect(dialog).toContainText(
      "Unfollow Asker (e2e) from this ask? A person's answer and replies still reach them through the claim. They will be told."
    );
    await dialog.getByRole("button", { name: "Confirm" }).click();

    const viaIssue = recipients.getByRole("list", { name: "Via claim or route" });
    await expect(viaIssue.getByRole("listitem")).toHaveCount(1);
    await expect(viaIssue).toContainText("via claim");
    await expect(recipients.getByRole("list", { name: "Followers" })).toHaveCount(0);
    await expect(recipients).toContainText("Reaches 1");

    await patchIssue(issue.key, { route: "role:reviewer" });
    await page.clock.fastForward(MIN_REFETCH_INTERVAL_MS);
    await expect(recipients).toContainText("Reaches 2");
    const roleRow = viaIssue
      .getByRole("listitem")
      .filter({ has: page.locator(`[title='${routed}']`) });
    await expect(roleRow).toContainText("Reviewer (e2e)");
    await expect(roleRow).toContainText("via route (role:reviewer)");
    await expect(roleRow.getByRole("img", { exact: true, name: "Running" })).toHaveCount(1);
  } finally {
    await alice.close();
  }
});

test("a role route held by the claimant is counted once, under the claim that names its holder", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "The claimant holds the route" });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship it?" },
    { actor: asker, as: "agent" }
  );
  await claimIssue(issue.key, { actor: claimant, as: "agent" });
  await patchIssue(issue.key, { route: "role:e2e-reach-implementer" });
  await setLiveSessions([
    { session_id: asker.id, title: "Asker (e2e)" },
    { roles: ["e2e-reach-implementer"], session_id: claimant.id, title: "Claimant (e2e)" },
  ]);
  await expect
    .poll(async () => {
      const read = await getAsk(ask.id);
      return [read.claimant, read.route, read.route_holder];
    }, ROSTER)
    .toEqual([claimant.id, "role:e2e-reach-implementer", claimant.id]);

  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  try {
    await page.goto("/");
    const card = page.getByTestId(`ask-${ask.id}`);
    const recipients = await openCardRecipients(card);
    await expect(recipients).toContainText("Reaches 2");
    const viaIssue = recipients.getByRole("list", { name: "Via claim or route" });
    await expect(viaIssue.getByRole("listitem")).toHaveCount(1);
    const holderRow = viaIssue.getByRole("listitem");
    await expect(holderRow.locator(`[title='${claimant.id}']`)).toHaveText("Claimant (e2e)");
    await expect(holderRow).toContainText("via claim");
    await expect(holderRow.getByRole("img", { exact: true, name: "Running" })).toHaveCount(1);
    await expect(recipients.locator("[title='role:e2e-reach-implementer']")).toHaveCount(0);
    await expect(recipients.locator(`[title='${claimant.id}']`)).toHaveCount(1);
  } finally {
    await alice.close();
  }
});

test("unfollowing a follower while a role route's holder is unknown says the route may still reach it, under the issue page's marker", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "The listener did not answer" });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship it?" },
    { actor: asker, as: "agent" }
  );
  await patchIssue(issue.key, { route: "role:reviewer" });
  await setLiveSessions([{ roles: ["reviewer"], session_id: asker.id, title: "Asker (e2e)" }]);
  await expect
    .poll(async () => {
      const read = await getAsk(ask.id);
      return [read.route, read.route_status, read.route_holder];
    }, ROSTER)
    .toEqual(["role:reviewer", "live", asker.id]);

  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  const unknownReach = {
    route_holder: null,
    route_status: "unknown",
    route_status_reason: "unreachable",
  };
  await page.route(
    (url) => url.pathname === `/api/v1/issues/${issue.key}`,
    async (route) => {
      if (route.request().method() !== "GET") return route.fallback();
      const response = await route.fetch();
      const body = (await response.json()) as Record<string, unknown>;
      await route.fulfill({ json: { ...body, ...unknownReach }, response });
    }
  );
  await page.route(`**/api/v2/asks/${ask.id}?include=thread`, async (route) => {
    const response = await route.fetch();
    const body = (await response.json()) as { readonly thread: Record<string, unknown> };
    await route.fulfill({
      json: { ...body, thread: { ...body.thread, ...unknownReach } },
      response,
    });
  });
  await page.route(inboxRead, async (route) => {
    const response = await route.fetch();
    await route.fulfill({
      json: withInboxAnswerAsks(await response.json(), (row) =>
        row.id === ask.id ? { ...row, thread: { ...row.thread, ...unknownReach } } : row
      ),
      response,
    });
  });
  try {
    await page.goto(`/issues/${issue.key}`);
    const headerMarker = page.getByTestId("issue-route-unknown");
    await expect(headerMarker).toHaveText("Route reach unknown");
    const headerTitle = await headerMarker.getAttribute("title");
    expect(headerTitle).toBe(
      "The Envoy listener did not answer, so Dispatch cannot tell whether anyone receives this route."
    );

    await page.goto("/");
    const card = page.getByTestId(`ask-${ask.id}`);
    const recipients = await openCardRecipients(card);
    await expect(recipients).toContainText("Reaches 1 + route (unknown)");
    const routeRow = recipients
      .getByRole("list", { name: "Via claim or route" })
      .getByRole("listitem")
      .filter({ has: page.locator("[title='role:reviewer']") });
    await expect(routeRow).toContainText("via route");
    const rowMarker = routeRow.getByText("Route reach unknown");
    await expect(rowMarker).toHaveAttribute("title", headerTitle ?? "");

    await recipients
      .getByRole("list", { name: "Followers" })
      .getByRole("listitem")
      .filter({ has: page.locator(`[title='${asker.id}']`) })
      .getByRole("button", { name: "Unfollow" })
      .click();
    const dialog = page.getByRole("dialog", { name: "Unfollow" });
    await expect(dialog).toContainText(
      "Unfollow Asker (e2e) from this ask? A person's answer and replies may still reach them through the route: Dispatch could not tell who holds it. They will be told."
    );
    await expect(dialog).not.toContainText("will no longer reach them");
  } finally {
    await page.unrouteAll({ behavior: "ignoreErrors" });
    await alice.close();
  }
});

test("a route change in a status write moves the open card's route row without a reload, and a close that also moves the route withdraws the card the reader is answering in place", async ({
  browser,
}) => {
  const moved = "e2e-reach-routed-next";
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "The route moves, then it closes" });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship it?" },
    { actor: asker, as: "agent" }
  );
  await patchIssue(issue.key, { route: `session:${routed}` });
  await setLiveSessions([
    { session_id: asker.id, title: "Asker (e2e)" },
    { session_id: routed, title: "Routed (e2e)" },
    { session_id: moved, title: "Routed next (e2e)" },
  ]);

  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  try {
    await page.clock.install();
    await page.goto("/");
    const card = page.getByTestId(`ask-${ask.id}`);
    const recipients = await openCardRecipients(card);
    await expect(recipients).toContainText("Reaches 2");
    const viaIssue = recipients.getByRole("list", { name: "Via claim or route" });
    const routeRow = (session: string) =>
      viaIssue.getByRole("listitem").filter({ has: page.locator(`[title='${session}']`) });
    await expect(routeRow(routed)).toContainText("via route");

    await patchIssue(issue.key, { route: `session:${moved}`, status: "in_progress" });
    await page.clock.fastForward(MIN_REFETCH_INTERVAL_MS);
    await expect(routeRow(moved)).toContainText("Routed next (e2e)");
    await expect(routeRow(moved)).toContainText("via route");
    await expect(recipients.locator(`[title='${routed}']`)).toHaveCount(0);
    await expect(recipients).toContainText("Reaches 2");

    const typed = "Ship it once the route lands.";
    await card.locator("[data-ask-answer]").fill(typed);

    await patchIssue(issue.key, { route: `session:${routed}`, status: "done" });
    await page.clock.fastForward(MIN_REFETCH_INTERVAL_MS);
    await expect(card).toContainText("Withdrawn when alice closed the issue");
    const frame = page.locator(`[data-ask-card="${ask.id}"]`);
    await expect(frame.first()).toContainText("Withdrawn when alice closed the issue");
    await expect(frame.getByRole("button", { exact: true, name: "Reply" })).toBeVisible();
    await expect(frame.locator("[data-ask-reaches]")).toHaveAttribute("aria-expanded", "false");
    await expect(card).toBeVisible();
    await expect(page.getByTestId("ask-unsent-answer")).toContainText(typed);
    await expect(inboxRow(page, ask.id)).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

test("a claim that lands while the Inbox is loading reaches the card that mounts from the earlier list", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Claimed mid-load" });
  const other = await createIssue({ project: "CORE", title: "An unrelated rename target" });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship it?" },
    { actor: asker, as: "agent" }
  );
  await putIssueState(other.key, { pinned: true });
  await setLiveSessions([
    { session_id: asker.id, title: "Asker (e2e)" },
    { session_id: claimant.id, title: "Claimant (e2e)" },
  ]);

  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  const firstFetched = Promise.withResolvers<void>();
  const releaseFirst = Promise.withResolvers<void>();
  let staleClaimant: unknown;
  let inboxRequests = 0;
  await page.route(inboxRead, async (route) => {
    inboxRequests += 1;
    if (inboxRequests === 1) {
      const response = await route.fetch();
      staleClaimant = inboxAnswerAsks(await response.json()).find((row) => row.id === ask.id)
        ?.thread.claimant;
      firstFetched.resolve();
      await releaseFirst.promise;
      await route.fulfill({ response });
      return;
    }
    await route.fallback();
  });
  const streamOpened = page.waitForEvent(
    "websocket",
    (socket) => new URL(socket.url()).pathname === "/ws/live"
  );
  const pinnedListRead = () =>
    page.waitForRequest((request) => {
      const url = new URL(request.url());
      return url.pathname === "/api/v1/issues" && url.searchParams.get("pinned") === "true";
    });
  try {
    const firstPinnedRead = pinnedListRead();
    const navigation = page.goto("/");
    await Promise.all([firstFetched.promise, streamOpened, firstPinnedRead]);
    expect(staleClaimant).toBeNull();

    await claimIssue(issue.key, { actor: claimant, as: "agent" });
    const renameHandled = pinnedListRead();
    await patchIssue(other.key, { title: "Renamed after the claim" });
    await renameHandled;
    releaseFirst.resolve();
    await navigation;

    const card = page.getByTestId(`ask-${ask.id}`);
    const recipients = await openCardRecipients(card);
    await expect(recipients).toContainText("Reaches 2");
    const claimRow = recipients
      .getByRole("list", { name: "Via claim or route" })
      .getByRole("listitem")
      .filter({ has: page.locator(`[title='${claimant.id}']`) });
    await expect(claimRow).toContainText("Claimant (e2e)");
    await expect(claimRow).toContainText("via claim");
  } finally {
    releaseFirst.resolve();
    await page.unrouteAll({ behavior: "ignoreErrors" });
    await alice.close();
  }
});
