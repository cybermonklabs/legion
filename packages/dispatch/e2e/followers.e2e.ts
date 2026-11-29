import type { Locator, Page } from "@playwright/test";
import { NETWORK_ERROR_MESSAGE, REQUEST_DEADLINE_MS } from "../web/src/api/client";
import { MIN_REFETCH_INTERVAL_MS } from "../web/src/api/query-refresh";

import { getUnsubscribeCalls, setInterests, setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createProject,
  followAsk,
  getIssueEvents,
  listAskFollowers,
} from "./api";
import { pendingWrites } from "./keyed-writes";
import { expect, test } from "./test";
import { asUser } from "./users";

// Two sessions write to one ask over the API with the agent bearer token: the asker and a
// replier. Both follow the ask (its answer and replies reach them directly) until a human
// removes one from the card.
const asker = { kind: "session" as const, id: "e2e-follow-asker" };
const replier = { kind: "session" as const, id: "e2e-follow-replier" };

/** What the card says when the read of the ask's thread after an Unfollow has not settled, before
 *  why (`FOLLOWERS_NOT_LOADED`, web/src/features/inbox/AskRecipients.tsx). */
const FOLLOWERS_NOT_LOADED = "Could not load the followers.";

/** What the card says when the read of the owner's subscribers after an Unsubscribe has not
 *  settled, before why (`SUBSCRIBERS_NOT_LOADED`, web/src/features/inbox/AskRecipients.tsx). */
const SUBSCRIBERS_NOT_LOADED = "Subscribers unavailable.";

/** Routes this page's `DELETE` of `url` so that it reaches Dispatch and lands, with the browser
 *  offline before the page has its answer: the read the answer starts is one the browser cannot
 *  send. The answer waits for `land`, so the write is out until the row lets it land; `sent`
 *  counts the writes the page made. */
async function landOffline(
  page: Page,
  url: string
): Promise<{ land: () => void; sent: () => number }> {
  const context = page.context();
  const landed = Promise.withResolvers<void>();
  let sent = 0;
  await page.route(url, async (route) => {
    if (route.request().method() !== "DELETE") return route.fallback();
    sent += 1;
    const response = await route.fetch();
    await context.setOffline(true);
    await page.waitForFunction(() => !navigator.onLine);
    await landed.promise;
    await route.fulfill({ response });
  });
  return { land: landed.resolve, sent: () => sent };
}

/** Runs the page's clock past the read bound, the request deadline from the write's answer
 *  (`REQUEST_DEADLINE_MS`, web/src/api/client.ts). TanStack's notifyManager batches its delivery
 *  on a zero-delay page timer, which the last millisecond runs. */
async function runPastReadBound(page: Page): Promise<void> {
  await page.clock.fastForward(REQUEST_DEADLINE_MS);
  await page.clock.runFor(1);
}

/** Reads `line`, the card's line that says why the read after its write has not settled, as
 *  `reason` with its Retry pressable, then presses Retry with the browser still offline: the line
 *  stays, its Retry held and keeping the focus, while the read it makes again is out, and the next
 *  jump past the bound lets Retry go again, the line saying `reason` still. */
async function retryOffline(page: Page, line: Locator, reason: string): Promise<void> {
  await expect(line.locator("p")).toHaveText(reason);
  const retry = line.getByRole("button", { name: "Retry" });
  await expect(retry).not.toHaveAttribute("aria-disabled");
  await retry.click();
  await expect(retry).toHaveAttribute("aria-disabled", "true");
  await expect(retry).toBeFocused();
  await expect(line.locator("p")).toHaveText(reason);
  await runPastReadBound(page);
  await expect(retry, "Retry is still held past the read bound").not.toHaveAttribute(
    "aria-disabled"
  );
  await expect(line.locator("p")).toHaveText(reason);
}

// @pr: A write the server settles: the ask card lists every session that wrote to the ask, and an unfollow takes one off.
test("the ask card lists every session that wrote to the ask and a human can unfollow one @pr", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Who hears the answer" });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship it?" },
    { actor: asker, as: "agent" }
  );
  await createComment(
    issue.key,
    { ask_id: ask.id, body: "Tests are green on my side." },
    { actor: replier, as: "agent" }
  );
  await setLiveSessions([
    { session_id: asker.id, title: "Asker (e2e)" },
    { session_id: replier.id, title: "Replier (e2e)" },
  ]);
  expect(((await listAskFollowers(ask.id)).followers ?? []).map((row) => row.session_id)).toEqual([
    asker.id,
    replier.id,
  ]);

  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  try {
    // The re-follow at the end of the row arrives over the event feed, whose refetch the page
    // holds to one per second (`MIN_REFETCH_INTERVAL_MS`): a page timer its own clock fires.
    await page.clock.install();
    await page.goto("/");
    const card = page.getByTestId(`ask-${ask.id}`);
    const followers = card.getByRole("region", { name: "Recipients" });
    await expect(followers).toContainText("Reaches 2");
    // The routing list is folded at rest; the count names it, and the chips are inside.
    await followers.getByRole("button", { name: /^Reaches/ }).click();
    await expect(followers.getByText("Asker (e2e)", { exact: true })).toBeVisible();
    await expect(followers.getByText("Replier (e2e)", { exact: true })).toBeVisible();
    await expect(followers.getByRole("img", { exact: true, name: "Running" })).toHaveCount(2);
    await expect(followers.locator(`[title='${asker.id}']`)).toHaveCount(1);
    await expect(followers.locator(`[title='${replier.id}']`)).toHaveCount(1);

    // The human removes the replier; the card, the API, and the event log agree.
    await followers
      .getByRole("listitem")
      .filter({ has: page.locator(`[title='${replier.id}']`) })
      .getByRole("button", { name: "Unfollow" })
      .click();
    const dialog = page.getByRole("dialog", { name: "Unfollow" });
    await expect(dialog).toContainText(
      "Unfollow Replier (e2e) from this ask? Its answer and replies will no longer reach them. They will be told."
    );
    await dialog.getByRole("button", { name: "Confirm" }).click();

    await expect(followers).toContainText("Reaches 1");
    await expect(followers.locator(`[title='${replier.id}']`)).toHaveCount(0);
    await expect(followers.locator(`[title='${asker.id}']`)).toHaveCount(1);
    await expect
      .poll(
        async () => ((await listAskFollowers(ask.id)).followers ?? []).map((row) => row.session_id),
        // The server answered the unfollow before the card dropped the chip above, so this is
        // true within a round trip; the default ladder would not look again until 350 ms.
        { intervals: [50, 50, 100, 200, 500] }
      )
      .toEqual([asker.id]);
    const removed = (await getIssueEvents(issue.key)).find(
      (event) => event.type === "ask.follower_removed"
    );
    expect(removed).toMatchObject({
      actor: { id: "alice", kind: "user" },
      payload: { ask_id: ask.id, session_id: replier.id },
    });

    // The replier rejoins over the API; the open card picks it up from the live event feed.
    await followAsk(ask.id, replier.id, replier);
    await page.clock.fastForward(MIN_REFETCH_INTERVAL_MS);
    await expect(followers).toContainText("Reaches 2");
    await expect(followers.locator(`[title='${replier.id}']`)).toHaveCount(1);
  } finally {
    await alice.close();
  }
});

// A session that never wrote to the ask still hears every event on it when its Envoy
// interests cover the owning issue's topic family. The card lists it beside the followers,
// and removing it goes through the issue-subscriber route: the one that stops delivery.
test("the ask card lists the issue's subscribers and removing one cuts the issue subscription", async ({
  browser,
}) => {
  const watcher = "e2e-issue-watcher";
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Who else hears the answer" });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship it?" },
    { actor: asker, as: "agent" }
  );
  await setLiveSessions([
    { session_id: asker.id, title: "Asker (e2e)" },
    { session_id: watcher, title: "Watcher (e2e)" },
  ]);
  await setInterests([
    { session_id: watcher, topics: [`notifications.dispatch.issue.${issue.key}.>`] },
  ]);
  expect(((await listAskFollowers(ask.id)).followers ?? []).map((row) => row.session_id)).toEqual([
    asker.id,
  ]);

  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  try {
    await page.goto("/");
    const card = page.getByTestId(`ask-${ask.id}`);
    const recipients = card.getByRole("region", { name: "Recipients" });
    await expect(recipients).toContainText("Reaches 2");
    await recipients.getByRole("button", { name: /^Reaches/ }).click();
    await expect(
      recipients.getByRole("list", { name: "Followers" }).locator(`[title='${asker.id}']`)
    ).toHaveCount(1);
    const viaIssue = recipients.getByRole("list", { name: "Via issue subscription" });
    await expect(recipients).toContainText("via issue subscription");
    await expect(viaIssue.getByText("Watcher (e2e)", { exact: true })).toBeVisible();
    await expect(viaIssue.locator(`[title='${watcher}']`)).toHaveCount(1);
    await expect(viaIssue.getByRole("button", { name: "Unfollow" })).toHaveCount(0);

    const unsubscribed = page.waitForRequest(
      (request) =>
        request.method() === "DELETE" &&
        request.url().endsWith(`/api/v1/issues/${issue.key}/subscribers/${watcher}`)
    );
    await viaIssue.getByRole("button", { name: "Unsubscribe" }).click();
    const dialog = page.getByRole("dialog", { name: "Unsubscribe" });
    await expect(dialog).toContainText(
      `Unsubscribe Watcher (e2e) from ${issue.key}? They will be told.`
    );
    await dialog.getByRole("button", { name: "Confirm" }).click();
    await unsubscribed;

    await expect(recipients).toContainText("Reaches 1");
    await expect(recipients.locator(`[title='${watcher}']`)).toHaveCount(0);
    await expect(recipients.locator(`[title='${asker.id}']`)).toHaveCount(1);
    await expect
      .poll(async () => (await getUnsubscribeCalls()).some((call) => call.session_id === watcher))
      .toBe(true);
    // The follower route was never touched: the asker still follows.
    expect(((await listAskFollowers(ask.id)).followers ?? []).map((row) => row.session_id)).toEqual(
      [asker.id]
    );
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): runs the page's clock past the 30 s read bound twice.
// INFRA-5613: an unfollow holds every Unfollow of the card through the read of the ask's thread
// that takes the follower off. The unfollow reaches Dispatch and lands, and the browser is
// offline before the page has its answer, so that read is one TanStack pauses and never answers.
// The row proves R1 there: Unfollow is let go at the read bound (`REQUEST_DEADLINE_MS`), the card
// says why where it says its refusals, in the line its Retry is in, and that Retry reads the
// thread again under the same bound without unfollowing again; back online, the read lands, the
// line goes and the card lists the follower no more. On main the first assertion after the jump
// past the bound fails: Unfollow stays disabled.
test("Unfollow is released within the read bound while the page is offline, says why, and tries again", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Who hears the answer offline" });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship it?" },
    { actor: asker, as: "agent" }
  );
  await createComment(
    issue.key,
    { ask_id: ask.id, body: "Tests are green on my side." },
    { actor: replier, as: "agent" }
  );
  await setLiveSessions([
    { session_id: asker.id, title: "Asker (e2e)" },
    { session_id: replier.id, title: "Replier (e2e)" },
  ]);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const unfollow = await landOffline(page, `**/api/v1/asks/${ask.id}/followers/${replier.id}`);
    await page.clock.install();
    await page.goto("/");
    const recipients = page.getByTestId(`ask-${ask.id}`).getByRole("region", {
      name: "Recipients",
    });
    await expect(recipients).toContainText("Reaches 2");
    await recipients.getByRole("button", { name: /^Reaches/ }).click();
    const unfollowReplier = recipients
      .getByRole("listitem")
      .filter({ has: page.locator(`[title='${replier.id}']`) })
      .getByRole("button", { name: "Unfollow" });
    const line = recipients.getByRole("alert").filter({ hasText: FOLLOWERS_NOT_LOADED });
    try {
      await unfollowReplier.click();
      await page
        .getByRole("dialog", { name: "Unfollow" })
        .getByRole("button", { name: "Confirm" })
        .click();
      // The unfollow is out, Unfollow held while it is.
      await expect(pendingWrites(page)).toBeVisible();
      await expect(unfollowReplier).toBeDisabled();
      unfollow.land();
      // The unfollow landed: the shell's account of it goes as it lands, and the hold through the
      // ask's thread (`onSuccess`) begins in that same task, so the bound is running.
      await expect(pendingWrites(page)).toHaveCount(0);
      await expect(unfollowReplier).toBeDisabled();

      await runPastReadBound(page);
      await expect(unfollowReplier, "Unfollow is still held past the read bound").toBeEnabled();
      await retryOffline(page, line, `${FOLLOWERS_NOT_LOADED} ${NETWORK_ERROR_MESSAGE}.`);
    } finally {
      await alice.setOffline(false);
    }

    // Back online, the read lands: the line goes, and the card lists the replier no more. Retry
    // read the thread again and unfollowed nothing again.
    await expect(line).toHaveCount(0);
    await expect(recipients).toContainText("Reaches 1");
    await expect(recipients.locator(`[title='${replier.id}']`)).toHaveCount(0);
    expect(unfollow.sent()).toBe(1);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): runs the page's clock past the 30 s read bound twice.
// INFRA-5613: an unsubscribe holds every Unsubscribe of the card through the read of the issue's
// subscribers that takes the session off. The unsubscribe reaches Dispatch and lands, and the
// browser is offline before the page has its answer, so that read is one TanStack pauses and never
// answers. The row proves R1 there: Unsubscribe is let go at the read bound
// (`REQUEST_DEADLINE_MS`), the card says why where it says its refusals, in the line its Retry is
// in, and that Retry reads the subscribers again under the same bound without unsubscribing
// again; back online, the read lands, the line goes and the card lists the subscriber no more. On
// main the first assertion after the jump past the bound fails: Unsubscribe stays disabled.
test("Unsubscribe is released within the read bound while the page is offline, says why, and tries again", async ({
  browser,
}) => {
  const watcher = "e2e-issue-watcher";
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Who else hears the answer offline" });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship it?" },
    { actor: asker, as: "agent" }
  );
  await setLiveSessions([
    { session_id: asker.id, title: "Asker (e2e)" },
    { session_id: watcher, title: "Watcher (e2e)" },
  ]);
  await setInterests([
    { session_id: watcher, topics: [`notifications.dispatch.issue.${issue.key}.>`] },
  ]);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const unsubscribe = await landOffline(
      page,
      `**/api/v1/issues/${issue.key}/subscribers/${watcher}`
    );
    await page.clock.install();
    await page.goto("/");
    const recipients = page.getByTestId(`ask-${ask.id}`).getByRole("region", {
      name: "Recipients",
    });
    await expect(recipients).toContainText("Reaches 2");
    await recipients.getByRole("button", { name: /^Reaches/ }).click();
    const unsubscribeWatcher = recipients
      .getByRole("list", { name: "Via issue subscription" })
      .getByRole("listitem")
      .filter({ has: page.locator(`[title='${watcher}']`) })
      .getByRole("button", { name: "Unsubscribe" });
    const line = recipients.getByRole("alert").filter({ hasText: SUBSCRIBERS_NOT_LOADED });
    try {
      await unsubscribeWatcher.click();
      await page
        .getByRole("dialog", { name: "Unsubscribe" })
        .getByRole("button", { name: "Confirm" })
        .click();
      // The unsubscribe is out, Unsubscribe held while it is.
      await expect(pendingWrites(page)).toBeVisible();
      await expect(unsubscribeWatcher).toBeDisabled();
      unsubscribe.land();
      // The unsubscribe landed: the shell's account of it goes as it lands, and the hold through
      // the issue's subscribers (`onSuccess`) begins in that same task, so the bound is running.
      await expect(pendingWrites(page)).toHaveCount(0);
      await expect(unsubscribeWatcher).toBeDisabled();

      await runPastReadBound(page);
      await expect(
        unsubscribeWatcher,
        "Unsubscribe is still held past the read bound"
      ).toBeEnabled();
      await retryOffline(page, line, `${SUBSCRIBERS_NOT_LOADED} ${NETWORK_ERROR_MESSAGE}.`);
    } finally {
      await alice.setOffline(false);
    }

    // Back online, the read lands: the line goes, and the card lists the watcher no more. Retry
    // read the subscribers again and unsubscribed nothing again.
    await expect(line).toHaveCount(0);
    await expect(recipients).toContainText("Reaches 1");
    await expect(recipients.locator(`[title='${watcher}']`)).toHaveCount(0);
    expect(unsubscribe.sent()).toBe(1);
  } finally {
    await alice.close();
  }
});
