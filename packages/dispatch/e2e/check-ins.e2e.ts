/** @stack real check-in settings, reminders and the Inbox */
import { devices, type Locator, type Page } from "@playwright/test";

import { CONTROL } from "../web/src/components/control-names";
import { setLiveSessions } from "./agents";
import { createComment, createIssue, createProject } from "./api";
import { issueCheckIn, moveCheckInClock, recordReminder, turnOnCheckIn } from "./check-ins";
import { control, controlRow } from "./filters";
import { backToList, inboxPane, inboxRow, openCardMore, selectRow } from "./inbox-pane";
import {
  holdReadMarks,
  OTHER_SESSION,
  replyRowId,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { openField } from "./inbox-view";
import { withIssuePage } from "./issue-page-option";
import { expect, test } from "./test";
import { asUser } from "./users";

const question = "Which package is ready to ship, and what still needs review?";

async function openSettings(page: Page, foot: Locator): Promise<Locator> {
  await foot.getByRole("button").click();
  const menu = page.getByRole("menu", { exact: true, name: "Check-in" });
  await expect(menu).toBeVisible();
  return menu;
}

test("closing an issue stops its check-in schedule in the writing tab and another tab", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Calendar release" });
  const thread = await seedCommentThread(issue.key, "What is ready?", "The checks are running.");
  await turnOnCheckIn("alice", issue.key, thread, THREAD_SESSION.session_id);

  const context = await asUser(browser, "alice");
  try {
    const writer = await context.newPage();
    const reader = await context.newPage();
    const foot = (page: Page) =>
      page.locator(`[data-inbox-thread-card="${thread}"] [data-check-in-foot-line]`);
    for (const page of [writer, reader]) {
      await page.setViewportSize({ width: 1440, height: 900 });
      await page.goto(`/issues/${issue.key}`);
      await page.getByRole("link", { name: "See check-in", exact: true }).click();
      await expect(foot(page)).toContainText(/Next check-in .+, then every 2 hours/);
    }

    await writer.getByRole("button", { name: "Close issue", exact: true }).click();
    await expect(writer.getByRole("button", { name: "Reopen issue" })).toBeVisible();
    await expect(reader.getByRole("button", { name: "Reopen issue" })).toBeVisible();
    const stopped = "Check-in every 2 hours, stopped while the issue is closed";
    await expect.soft(foot(writer), "the tab that closed the issue").toHaveText(stopped);
    await expect.soft(foot(reader), "the other tab").toHaveText(stopped);
  } finally {
    await context.close();
  }
});

test(
  "keyboard check-in edits return focus and turning off lands it in the thread",
  { tag: "@phone" },
  async ({ browser }, info) => {
    await setLiveSessions([THREAD_SESSION, OTHER_SESSION]);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Calendar release" });
    const thread = await seedCommentThread(issue.key, "What is ready?", "The checks are running.");
    await turnOnCheckIn("alice", issue.key, thread, THREAD_SESSION.session_id);

    const phone = info.project.name === "iphone";
    const context = await asUser(browser, "alice", phone ? devices["iPhone 13"] : undefined);
    try {
      const page = await context.newPage();
      await page.setViewportSize({ width: phone ? 390 : 1440, height: phone ? 844 : 900 });
      await page.goto("/");
      await selectRow(page, replyRowId(thread));
      const card = inboxPane(page).locator(`[data-inbox-thread-card="${thread}"]`);
      const foot = card.locator("[data-check-in-foot-line]");
      const trigger = foot.getByRole("button");
      const menu = page.getByRole("menu", { exact: true, name: "Check-in" });
      const expectLanding = async (target: Locator, action: string) => {
        const active = await page.evaluate(() => document.activeElement?.localName);
        await expect.soft(target, `${action} left the focus on ${active}`).toBeFocused({
          timeout: 5_000,
        });
      };

      await trigger.press("Enter");
      await menu.getByRole("menuitem", { exact: true, name: "Edit the question…" }).press("Enter");
      const edit = page.getByRole("dialog", { name: "The question for this check-in" });
      await edit.getByLabel("Question").fill(question);
      await edit.getByRole("button", { exact: true, name: "Save" }).press("Enter");
      await expect(edit).toHaveCount(0);
      await expectLanding(trigger, "Saving the question");

      await expect(trigger).toBeEnabled();
      await trigger.press("Enter");
      await menu.getByRole("menuitem", { name: /^Agent: Release bot/ }).press("Enter");
      const agent = page.getByRole("dialog", { name: "The agent for this check-in" });
      await agent.getByRole("button", { name: /Release bot/ }).click();
      await page.getByRole("option", { name: /Review bot/ }).click();
      await agent.getByRole("button", { exact: true, name: "Save" }).press("Enter");
      await expect(agent).toHaveCount(0);
      await expectLanding(trigger, "Saving the agent");

      await expect(trigger).toBeEnabled();
      await trigger.press("Enter");
      await menu.getByRole("menuitem", { exact: true, name: "Turn off" }).press("Enter");
      await expect(foot).toHaveCount(0);
      await expectLanding(card, "Turning off the check-in");
    } finally {
      await context.close();
    }
  }
);

for (const colorScheme of ["light", "dark"] as const) {
  test(
    `turn on, edit, pause and remove a check-in that reminds while the Inbox is open (${colorScheme})`,
    { tag: "@phone" },
    async ({ browser }, info) => {
      await moveCheckInClock(0);
      await setLiveSessions([THREAD_SESSION, OTHER_SESSION]);
      await createProject({ key: "CORE", name: "Core" });
      const issue = await createIssue({ project: "CORE", title: "Calendar release" });
      const thread = await seedCommentThread(
        issue.key,
        "Can you prepare the release?",
        "The import works. I am checking recurring events."
      );
      const destination = await seedCommentThread(
        issue.key,
        "Follow up when review starts.",
        "I will keep the release checklist here."
      );
      const phone = info.project.name === "iphone";
      const context = await asUser(browser, "alice", phone ? devices["iPhone 13"] : undefined);
      try {
        const page = await context.newPage();
        await page.clock.install();
        const width = phone ? 390 : 1440;
        await page.setViewportSize({ width, height: width === 390 ? 844 : 900 });
        await page.emulateMedia({ colorScheme, reducedMotion: "reduce" });
        const capture = async (state: string) => {
          const name = `${state}-${width}-${colorScheme}.png`;
          await page.screenshot({
            animations: "disabled",
            path: info.outputPath(name),
            scale: "css",
          });
        };
        await page.goto("/");
        await selectRow(page, replyRowId(thread));
        const pane = inboxPane(page);
        const foot = pane.locator("[data-check-in-foot-line]");
        await expect(foot).toHaveCount(0);
        const more = await openCardMore(pane);
        const offer = more.getByRole("group", {
          exact: true,
          name: "Get a check-in from Release bot",
        });
        await expect(offer.getByRole("menuitem")).toHaveText([
          "Every hour",
          "Every 2 hours",
          "Every 4 hours",
          "Every day",
        ]);
        await capture("turn-on-menu");
        await offer.getByRole("menuitem", { exact: true, name: "Every 2 hours" }).click();
        await expect(foot).toContainText(/Next check-in .+, then every 2 hours/);
        await capture("active");

        let settings = await openSettings(page, foot);
        await settings.getByRole("menuitem", { exact: true, name: "Edit the question…" }).click();
        const dialog = page.getByRole("dialog", { name: "The question for this check-in" });
        await dialog.getByLabel("Question").fill(question);
        await capture("edit-question");
        await dialog.getByRole("button", { exact: true, name: "Save" }).click();
        await expect(dialog).toHaveCount(0);
        settings = await openSettings(page, foot);
        await settings.getByRole("menuitemradio", { exact: true, name: "Every 4 hours" }).click();
        await expect(foot).toContainText(/Next check-in .+, then every 4 hours/);
        await capture("changed");

        const configured = (await issueCheckIn(issue.key)).check_in;
        expect(configured).toMatchObject({
          interval_hours: 4,
          prompt: question,
          session_id: THREAD_SESSION.session_id,
          thread_id: thread,
        });
        if (configured === null || configured.next_due_at === null) {
          throw new Error("the thread has no due check-in");
        }
        await moveCheckInClock(4 * 3600 + 60);
        const recorded = await recordReminder(issue.key, THREAD_SESSION.session_id, configured.id);
        if (!recorded.ok) {
          throw new Error(
            `Recording the reminder failed (HTTP ${recorded.status}, ${recorded.code ?? "no refusal code"}).`
          );
        }
        expect(recorded).toMatchObject({
          reminder: { due_at: configured.next_due_at },
          status: 201,
        });
        const nextDue = recorded.next_due_at;
        await page.clock.setSystemTime(Date.parse(recorded.now) + 60 * 60_000);
        await page.clock.fastForward(31_000);
        const line = pane.locator("[data-check-in-line]");
        await expect(line).toHaveCount(1);
        await line.getByRole("button").click();
        await expect(line).toContainText(question);
        await capture("reminded");
        if (phone) await backToList(page);
        await expect(inboxRow(page, replyRowId(thread))).toContainText(/Silent 1h/);
        await capture("silent-inbox");
        await page.clock.setSystemTime(Date.parse(nextDue) + 9 * 60_000);
        await page.clock.fastForward(31_000);
        await expect(inboxRow(page, replyRowId(thread))).toContainText(/Silent/);
        await page.clock.fastForward(60_000);
        await expect(inboxRow(page, replyRowId(thread))).toContainText(/Not reminded/);
        await capture("not-reminded-inbox");
        if (phone) await selectRow(page, replyRowId(thread));

        settings = await openSettings(page, foot);
        await settings.getByRole("menuitem", { name: /^Agent: Release bot/ }).click();
        const agent = page.getByRole("dialog", { name: "The agent for this check-in" });
        await agent.getByRole("button", { name: /Release bot/ }).click();
        await page
          .getByRole("listbox", { name: "Agent options" })
          .getByRole("option", { name: /Review bot/ })
          .click();
        await capture("edit-agent");
        await agent.getByRole("button", { name: "Save", exact: true }).click();
        await expect(agent).toHaveCount(0);
        expect((await issueCheckIn(issue.key)).check_in?.session_id).toBe(OTHER_SESSION.session_id);

        settings = await openSettings(page, foot);
        await settings.getByRole("menuitem", { exact: true, name: "Pause" }).click();
        await expect(foot).toContainText("Check-in paused, every 4 hours");
        await capture("paused");
        await moveCheckInClock(9 * 3600);
        const refused = await recordReminder(issue.key, OTHER_SESSION.session_id, configured.id);
        expect(refused).toMatchObject({
          code: "CHECK_IN_PAUSED",
          status: 409,
        });
        await selectRow(page, replyRowId(destination));
        const moving = await openCardMore(inboxPane(page));
        await moving.getByRole("menuitem", { name: "Move it here", exact: true }).click();
        await expect(foot).toContainText("Check-in paused, every 4 hours");
        const moved = (await issueCheckIn(issue.key)).check_in;
        expect(moved?.id).not.toBe(configured.id);
        expect(moved).toMatchObject({
          interval_hours: 4,
          prompt: question,
          state: "paused",
          thread_id: destination,
        });
        await capture("moved");
        settings = await openSettings(page, foot);
        await settings.getByRole("menuitem", { exact: true, name: "Resume" }).click();
        await expect(foot).toContainText(/Next check-in .+, then every 4 hours/);
        settings = await openSettings(page, foot);
        await settings.getByRole("menuitem", { exact: true, name: "Turn off" }).click();
        await expect(foot).toHaveCount(0);
        await selectRow(page, replyRowId(thread));
        await expect(line).toHaveCount(0);
        expect((await issueCheckIn(issue.key)).check_in).toBeNull();
        await capture("removed");
      } finally {
        await context.close();
        await moveCheckInClock(0);
      }
    }
  );
}

test("Check-ins lists the reader's quiet thread and the issue links to an exact thread outside the Inbox", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const own = await createIssue({ project: "CORE", title: "Review calendar imports" });
  const watched = await createIssue({ project: "CORE", title: "Release calendar imports" });
  const quiet = (await createComment(own.key, { body: "Report on the review here." })).id;
  const outside = (
    await createComment(watched.key, { body: "Report on the release here." }, { login: "bob" })
  ).id;
  const plain = await seedCommentThread(
    watched.key,
    "Does the importer preserve time zones?",
    "Yes."
  );
  await turnOnCheckIn("alice", own.key, quiet, THREAD_SESSION.session_id);
  await turnOnCheckIn("bob", watched.key, outside, THREAD_SESSION.session_id);

  const owner = await asUser(browser, "bob");
  const context = await asUser(browser, "alice");
  try {
    const configured = (await issueCheckIn(watched.key, "bob")).check_in;
    if (configured === null || configured.next_due_at === null) {
      throw new Error("the release thread has no due check-in");
    }
    await moveCheckInClock(2 * 3600 + 60);
    const recorded = await recordReminder(watched.key, THREAD_SESSION.session_id, configured.id);
    expect(recorded).toMatchObject({ status: 201 });
    const page = await context.newPage();
    await page.goto("/replies");
    await expect(inboxRow(page, replyRowId(plain))).toBeVisible();
    const quietRow = inboxRow(page, replyRowId(quiet));
    await expect(quietRow.getByRole("img", { name: "Check-ins", exact: true })).toBeVisible();

    await page.goto("/?type=check-in");
    await expect(inboxRow(page, replyRowId(quiet))).toBeVisible();
    await expect(inboxRow(page, replyRowId(outside))).toHaveCount(0);
    await expect(inboxRow(page, replyRowId(plain))).toHaveCount(0);
    await selectRow(page, replyRowId(quiet));
    await expect(inboxPane(page)).toContainText("Report on the review here.");

    const openCheckIn = async (issuePage: Page, address: string, editable: boolean) => {
      await issuePage.goto(address);
      await issuePage.getByRole("link", { exact: true, name: "See check-in" }).click();
      const opened = issuePage.locator(`[data-inbox-thread-card="${outside}"]`);
      await expect(opened.getByText("Report on the release here.", { exact: true })).toBeVisible();
      const foot = opened.locator("[data-check-in-foot-line]");
      await expect(foot).toContainText(/Next check-in .+, then every 2 hours/);
      await expect(opened.locator("[data-check-in-line]")).toBeVisible();
      await expect(foot.getByRole("button")).toHaveCount(editable ? 1 : 0);
    };
    await openCheckIn(await owner.newPage(), `/issues/${watched.key}`, true);
    await openCheckIn(await context.newPage(), `/issues/${watched.key}`, false);

    await withIssuePage(context, "alice");
    await page.goto(`/issues/${watched.key}/threads?issue_page=new`);
    const held = inboxRow(page, replyRowId(outside));
    await expect(held.getByRole("img", { name: "Check-ins", exact: true })).toBeVisible();
    await expect(inboxRow(page, replyRowId(plain))).toBeVisible();
    await expect(
      inboxRow(page, replyRowId(plain)).getByRole("img", { name: "Check-ins", exact: true })
    ).toHaveCount(0);

    await page.goto(`/issues/${watched.key}`);
    await page.getByRole("button", { name: "Issue actions" }).click();
    await page.getByRole("menuitem", { exact: true, name: "See check-in" }).click();
    await expect(
      page
        .locator(`[data-inbox-thread-card="${outside}"]`)
        .getByText("Report on the release here.", { exact: true })
    ).toBeVisible();
  } finally {
    await context.close();
    await owner.close();
    await moveCheckInClock(0);
  }
});

test("hiding Check-ins persists and Mark all read preserves their unread status", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Verify calendar imports" });
  const checked = await seedCommentThread(
    issue.key,
    "Send progress here.",
    "The tests are running."
  );
  const plain = await seedCommentThread(issue.key, "Which date format?", "Use ISO dates.");
  await turnOnCheckIn("alice", issue.key, checked, THREAD_SESSION.session_id);

  const context = await asUser(browser, "alice");
  await context.addInitScript(() => {
    const key = "dispatch.inbox.view:alice";
    if (localStorage.getItem(key) === null) localStorage.setItem(key, "type=reply");
  });
  try {
    const page = await context.newPage();
    await holdReadMarks(page);
    await page.setViewportSize({ width: 1440, height: 900 });
    const checkedRow = inboxRow(page, replyRowId(checked));
    const plainRow = inboxRow(page, replyRowId(plain));
    const unread = page.getByLabel("Unread", { exact: true });
    await page.goto("/");
    await expect(checkedRow.locator(unread)).toBeVisible();
    await expect(plainRow.locator(unread)).toBeVisible();
    await page.goto("/replies");
    await expect(checkedRow.locator(unread)).toBeVisible();
    await expect(plainRow.locator(unread)).toBeVisible();

    const types = await openField(page, "type");
    await types.getByRole("option", { name: /^Check-ins, / }).click();
    await expect(checkedRow).toHaveCount(0);
    await expect(plainRow).toBeVisible();
    await page.keyboard.press("Escape");
    await control(controlRow(page), CONTROL.moreMenu).click();
    await page.getByRole("menuitem", { name: "Mark all read", exact: true }).click();
    await expect(plainRow.locator(unread)).toHaveCount(0);

    await page.goto("/");
    await expect(plainRow).toBeVisible();
    await expect(checkedRow).toHaveCount(0);
    await page.goto("/?type=check-in");
    await expect(checkedRow.locator(unread)).toBeVisible();
  } finally {
    await context.close();
  }
});

test("an ordinary thread reads check-in settings only when its More menu opens", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Test the calendar export" });
  const thread = (await createComment(issue.key, { body: "Which fields are exported?" })).id;
  await createComment(
    issue.key,
    { body: "All calendar fields.", reply_to: thread },
    { login: "bob" }
  );

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const reads: string[] = [];
    page.on("request", (request) => {
      const url = new URL(request.url());
      if (
        request.method() === "GET" &&
        url.pathname === `/api/v2/issues/${issue.key}` &&
        url.searchParams.getAll("include").includes("check_in")
      ) {
        reads.push(`${url.pathname}${url.search}`);
      }
    });
    await page.goto("/");
    await selectRow(page, replyRowId(thread));
    const pane = inboxPane(page);
    await expect(pane.getByText("All calendar fields.", { exact: true })).toBeVisible();
    expect(reads).toEqual([]);

    const choose = async () =>
      (await openCardMore(pane)).getByRole("menuitem", { name: "Get a check-in…" }).click();
    await choose();
    const dialog = page.getByRole("dialog", { name: "The agent for this check-in" });
    await expect(dialog).toBeVisible();
    expect(reads).toEqual([`/api/v2/issues/${issue.key}?include=check_in&exclude=artifacts`]);
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
    await expect(
      pane.locator("[data-ask-more]").first(),
      "the shut dialog gives More the focus"
    ).toBeFocused();
    await choose();
    await dialog.getByRole("button", { name: "Get a check-in", exact: true }).click();
    await expect(pane.locator("[data-check-in-foot-line]")).toBeVisible();
  } finally {
    await context.close();
  }
});
