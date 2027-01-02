/** @stack real follower and subscriber writes change what the server delivers */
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
import { openAskRecipients, openCardRecipients } from "./ask-card";
import { expect, test } from "./test";
import { asUser } from "./users";

const asker = { kind: "session" as const, id: "e2e-follow-asker" };
const replier = { kind: "session" as const, id: "e2e-follow-replier" };

test("the ask card lists every session that wrote to the ask and a human can unfollow one", async ({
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
    await page.clock.install();
    await page.goto("/");
    const card = page.getByTestId(`ask-${ask.id}`);
    const shut = card.locator("[data-held-foot]").getByRole("region", { name: "Recipients" });
    await expect(shut.locator("[data-ask-reaches]")).toHaveAttribute("aria-expanded", "false");
    await expect(shut.getByRole("list")).toHaveCount(0);
    const followers = await openCardRecipients(card);
    await expect(followers).toContainText("Reaches 2");
    await expect(followers.getByText("Asker (e2e)", { exact: true })).toBeVisible();
    await expect(followers.getByText("Replier (e2e)", { exact: true })).toBeVisible();
    await expect(followers.getByRole("img", { exact: true, name: "Running" })).toHaveCount(2);
    await expect(followers.locator(`[title='${asker.id}']`)).toHaveCount(1);
    await expect(followers.locator(`[title='${replier.id}']`)).toHaveCount(1);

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

    await followAsk(ask.id, replier.id, replier);
    await page.clock.fastForward(MIN_REFETCH_INTERVAL_MS);
    await expect(followers).toContainText("Reaches 2");
    await expect(followers.locator(`[title='${replier.id}']`)).toHaveCount(1);
  } finally {
    await alice.close();
  }
});

test("the ask card lists the issue's subscribers and marks one whose unsubscribe is requested", async ({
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
    const recipients = await openCardRecipients(card);
    await expect(recipients).toContainText("Reaches 2");
    await expect(
      recipients.getByRole("list", { name: "Followers" }).locator(`[title='${asker.id}']`)
    ).toHaveCount(1);
    const viaIssue = recipients.getByRole("list", { name: "Via issue subscription" });
    await expect(recipients).toContainText("via issue subscription");
    await expect(viaIssue.getByText("Watcher (e2e)", { exact: true })).toBeVisible();
    await expect(viaIssue.locator(`[title='${watcher}']`)).toHaveCount(1);
    await expect(viaIssue.getByRole("button", { name: "Unfollow" })).toHaveCount(0);

    const requested = page.waitForRequest(
      (request) =>
        request.method() === "DELETE" &&
        request.url().endsWith(`/api/v2/issues/${issue.key}/subscribers/${watcher}`)
    );
    await viaIssue.getByRole("button", { name: "Unsubscribe" }).click();
    const dialog = page.getByRole("dialog", { name: "Unsubscribe" });
    await expect(dialog).toContainText(
      `Unsubscribe Watcher (e2e) from ${issue.key}? The agent's program ends the subscription when it gets your request, and tells the agent.`
    );
    await dialog.getByRole("button", { name: "Confirm" }).click();
    expect((await requested).headers()["idempotency-key"]).toBeTruthy();

    await expect(viaIssue.getByText("Unsubscribe requested", { exact: true })).toBeVisible();
    await expect(viaIssue.getByRole("button", { name: "Unsubscribe" })).toHaveCount(0);
    await expect(recipients).toContainText("the agent's program has not confirmed it yet");
    await expect(recipients).toContainText("Reaches 2");
    await expect(recipients.locator(`[title='${watcher}']`)).toHaveCount(1);
    await expect(recipients.locator(`[title='${asker.id}']`)).toHaveCount(1);
    await expect
      .poll(async () => (await getUnsubscribeCalls()).some((call) => call.session_id === watcher))
      .toBe(true);
    expect(((await listAskFollowers(ask.id)).followers ?? []).map((row) => row.session_id)).toEqual(
      [asker.id]
    );
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two questions are each opened, left by three ways and confirmed, and both writes are read back.
test("in the panel at the asker's name, Unfollow and Unsubscribe ask over the open panel, which takes the focus back and stays", async ({
  browser,
}) => {
  const watcher = "e2e-panel-watcher";
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Who hears it from the panel" });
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
  const page = await alice.newPage();
  try {
    await page.goto(`/issues/${issue.key}/conversation`);
    const recipients = await openAskRecipients(
      page.locator(`[data-turn] [data-ask-card="${ask.id}"]`)
    );
    for (const action of ["Unsubscribe", "Unfollow"]) {
      const opener = recipients.getByRole("button", { name: action });
      const question = page.getByRole("dialog", { exact: true, name: action });
      for (const [way, leave] of [
        ["Cancel", () => question.getByRole("button", { name: "Cancel" }).click()],
        ["Escape", () => page.keyboard.press("Escape")],
        ["a press beside the question", () => page.mouse.click(8, 8)],
      ] as const) {
        await opener.click();
        await expect(question, `${action} asks, before ${way}`).toBeVisible();
        await leave();
        await expect(question, `${way} closes the question`).toHaveCount(0);
        await expect(opener, `${action} has the focus after ${way}`).toBeFocused();
      }
      await opener.click();
      await question.getByRole("button", { name: "Confirm" }).click();
      await expect(question).toHaveCount(0);
      await expect(opener, `${action} is done`).toHaveCount(0);
    }
    await expect(recipients.getByText("Unsubscribe requested", { exact: true })).toBeVisible();
    await expect
      .poll(async () => (await getUnsubscribeCalls()).some((call) => call.session_id === watcher))
      .toBe(true);
    expect((await listAskFollowers(ask.id)).followers ?? []).toEqual([]);
  } finally {
    await alice.close();
  }
});
