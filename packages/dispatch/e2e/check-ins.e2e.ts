/** @stack real check-in settings, reminders and the Inbox */
import { devices, type Locator, type Page } from "@playwright/test";

import { CONTROL } from "../web/src/components/control-names";
import { setLiveSessions } from "./agents";
import { createComment, createIssue, createProject } from "./api";
import {
  issueCheckIn,
  moveCheckInClock,
  recordReminder,
  turnOnCheckIn,
  writeCheckIn,
} from "./check-ins";
import { control, controlRow } from "./filters";
import { backToList, inboxPane, inboxRow, openCardMore, selectRow } from "./inbox-pane";
import {
  asSession,
  holdReadMarks,
  OTHER_SESSION,
  replyRowId,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { openField } from "./inbox-view";
import { threadsView } from "./issue-page-threads";
import { threadsAt } from "./issue-views";
import { expect, test } from "./test";
import { asUser } from "./users";

const question = "Which package is ready to ship, and what still needs review?";
const upcoming = /^Next check-in in /u;
const twoHourSchedule = /^Next check-in .+, then every 2 hours$/u;
const fourHourSchedule = /^Next check-in .+, then every 4 hours$/u;
const pausedSchedule = "Check-in paused, every 4 hours";

function scheduleIn(card: Locator): Locator {
  return card.locator("[data-check-in-head] [data-check-in-schedule]");
}

async function openSettings(schedule: Locator): Promise<Locator> {
  await schedule.getByRole("button").click();
  const menu = schedule.page().getByRole("menu", { exact: true, name: "Check-in" });
  await expect(menu).toBeVisible();
  return menu;
}

function scheduleDetails(menu: Locator, words: string | RegExp): Locator {
  return menu.getByRole("menuitem", { exact: true, name: words });
}

async function expectScheduleDetails(schedule: Locator, words: string | RegExp): Promise<void> {
  const menu = await openSettings(schedule);
  await expect(scheduleDetails(menu, words)).toBeVisible();
  await schedule.page().keyboard.press("Escape");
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
    const schedule = (page: Page) =>
      scheduleIn(page.locator(`[data-inbox-thread-card="${thread}"]`));
    for (const page of [writer, reader]) {
      await page.setViewportSize({ width: 1440, height: 900 });
      await page.goto(`/issues/${issue.key}`);
      await page.getByRole("link", { name: "See check-in", exact: true }).click();
      await expect(schedule(page)).toHaveText(upcoming);
      await expectScheduleDetails(schedule(page), twoHourSchedule);
    }

    await writer.getByRole("button", { name: "Close issue", exact: true }).click();
    await expect(writer.getByRole("button", { name: "Reopen issue" })).toBeVisible();
    await expect(reader.getByRole("button", { name: "Reopen issue" })).toBeVisible();
    const stopped = "Check-in stopped while the issue is closed";
    await expect.soft(schedule(writer), "the tab that closed the issue").toHaveText(stopped);
    await expect.soft(schedule(reader), "the other tab").toHaveText(stopped);
    for (const page of [writer, reader]) {
      await expectScheduleDetails(
        schedule(page),
        "Check-in every 2 hours, stopped while the issue is closed"
      );
    }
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
      const schedule = scheduleIn(card);
      const trigger = schedule.getByRole("button");
      const menu = page.getByRole("menu", { exact: true, name: "Check-in" });
      const expectLanding = async (target: Locator, action: string) => {
        const active = await page.evaluate(() => document.activeElement?.localName);
        await expect.soft(target, `${action} left the focus on ${active}`).toBeFocused({
          timeout: 5_000,
        });
      };

      await expect(card.locator("[data-inbox-check-in-plain]")).toHaveCount(1);
      await trigger.press("Enter");
      await menu.getByRole("menuitem", { exact: true, name: "Edit the question…" }).press("Enter");
      const edit = page.getByRole("dialog", { name: "The question for this check-in" });
      const field = edit.getByLabel("Question");
      await field.fill(question);
      await createComment(
        issue.key,
        {
          body: "**Overall:** The release is ready for review.\n**Doing:** Checking the release notes.",
          reply_to: thread,
        },
        asSession()
      );
      const head = card.locator("[data-check-in-head]");
      await expect(head).toContainText("The release is ready for review.");
      await expect(head.locator("[data-check-in-head-byline]")).toHaveCount(1);
      await expect(field, "the question draft survived the new report").toHaveValue(question);
      await edit.getByRole("button", { exact: true, name: "Save" }).press("Enter");
      await expect(edit).toHaveCount(0);
      expect((await issueCheckIn(issue.key)).check_in?.prompt).toBe(question);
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
      await expect(schedule).toHaveCount(0);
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
      const releaseMilestones = Promise.withResolvers<void>();
      try {
        const page = await context.newPage();
        await page.clock.install();
        const width = phone ? 390 : 1440;
        await page.setViewportSize({ width, height: width === 390 ? 844 : 900 });
        await page.route(
          (url) =>
            url.pathname === `/api/v2/issues/${issue.key}` &&
            url.searchParams.getAll("include").includes("milestones"),
          async (route) => {
            await releaseMilestones.promise;
            await route.continue();
          }
        );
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
        const schedule = scheduleIn(pane);
        await expect(schedule).toHaveCount(0);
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
        const dialog = page.getByRole("dialog", { name: "The question for this check-in" });
        await expect(dialog).toBeVisible();
        await expect(pane.locator("[data-check-in-head-byline]")).toHaveCount(1);
        const field = dialog.getByLabel("Question");
        await field.fill(question);
        releaseMilestones.resolve();
        await expect(pane.locator("[data-inbox-check-in-plain]")).toHaveCount(1);
        await expect(field, "the question draft survived the milestone read").toHaveValue(question);
        await capture("edit-question");
        await dialog.getByRole("button", { exact: true, name: "Save" }).click();
        await expect(dialog).toHaveCount(0);
        await expect(schedule).toHaveText(upcoming);
        await capture("active");

        let settings = await openSettings(schedule);
        await expect(scheduleDetails(settings, twoHourSchedule)).toBeVisible();
        await settings.getByRole("menuitemradio", { exact: true, name: "Every 4 hours" }).click();
        await expect(schedule).toHaveText(upcoming);
        await expectScheduleDetails(schedule, fourHourSchedule);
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

        settings = await openSettings(schedule);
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

        settings = await openSettings(schedule);
        await settings.getByRole("menuitem", { exact: true, name: "Pause" }).click();
        await expect(schedule).toHaveText("Check-in paused");
        await expectScheduleDetails(schedule, pausedSchedule);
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
        await expect(schedule).toHaveText("Check-in paused");
        const moved = (await issueCheckIn(issue.key)).check_in;
        expect(moved?.id).not.toBe(configured.id);
        expect(moved).toMatchObject({
          interval_hours: 4,
          prompt: question,
          state: "paused",
          thread_id: destination,
        });
        await capture("moved");
        settings = await openSettings(schedule);
        await expect(scheduleDetails(settings, pausedSchedule)).toBeVisible();
        await settings.getByRole("menuitem", { exact: true, name: "Resume" }).click();
        await expect(schedule).toHaveText(upcoming);
        settings = await openSettings(schedule);
        await expect(scheduleDetails(settings, fourHourSchedule)).toBeVisible();
        await settings.getByRole("menuitem", { exact: true, name: "Turn off" }).click();
        await expect(schedule).toHaveCount(0);
        await selectRow(page, replyRowId(thread));
        await expect(line).toHaveCount(0);
        expect((await issueCheckIn(issue.key)).check_in).toBeNull();
        await capture("removed");
      } finally {
        releaseMilestones.resolve();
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
      const schedule = scheduleIn(opened);
      await expect(schedule).toHaveText(upcoming);
      await expect(opened.locator("[data-check-in-line]")).toBeVisible();
      await expect(schedule.getByRole("button")).toHaveCount(editable ? 1 : 0);
      if (editable) {
        await expectScheduleDetails(schedule, twoHourSchedule);
      } else {
        await expect(schedule.getByTitle(twoHourSchedule)).toBeVisible();
      }
    };
    await openCheckIn(await owner.newPage(), `/issues/${watched.key}`, true);
    await openCheckIn(await context.newPage(), `/issues/${watched.key}`, false);

    await page.evaluate(() => localStorage.setItem("dispatch.issue.page:alice", "outline"));
    await openCheckIn(page, `/issues/${watched.key}?conversation=tree`, false);

    await page.goto(`/issues/${watched.key}/threads?issue_page=new`);
    const rows = threadsView(page);
    await expect(rows.locator(`[data-thread-row="${outside}"] [data-thread-kind]`)).toHaveText(
      "Check-in"
    );
    await expect(rows.locator(`[data-thread-row="${plain}"] [data-thread-kind]`)).toHaveText(
      "Comment"
    );
  } finally {
    await context.close();
    await owner.close();
    await moveCheckInClock(0);
  }
});

test(
  "the Threads tab marks the thread of a paused check-in as the Inbox does, and no other thread",
  { tag: "@phone" },
  async ({ browser }, info) => {
    await setLiveSessions([THREAD_SESSION]);
    await createProject({ key: "CORE", name: "Core" });
    const watched = await createIssue({ project: "CORE", title: "Release calendar imports" });
    const own = await createIssue({ project: "CORE", title: "Review calendar imports" });
    const bob = { login: "bob" };
    const checked = (await createComment(watched.key, { body: "Report on the release here." }, bob))
      .id;
    const plain = (
      await createComment(watched.key, { body: "Does the importer keep time zones?" }, bob)
    ).id;
    const listed = await seedCommentThread(own.key, "Report on the review here.", "It starts.");
    for (const [login, key, thread] of [
      ["bob", watched.key, checked],
      ["alice", own.key, listed],
    ] as const) {
      await turnOnCheckIn(login, key, thread, THREAD_SESSION.session_id);
      await writeCheckIn(login, key, { state: "paused" });
    }

    const phone = info.project.name === "iphone";
    const context = await asUser(browser, "alice", phone ? devices["iPhone 13"] : undefined);
    try {
      const page = await context.newPage();
      await page.setViewportSize(
        phone ? { height: 844, width: 390 } : { height: 900, width: 1440 }
      );
      const markOf = (thread: string) =>
        inboxRow(page, replyRowId(thread)).locator("[data-check-in-mark]");
      const look = (mark: Locator) =>
        mark.evaluate((element) => {
          const style = getComputedStyle(element);
          return [element.textContent, style.color, style.fontSize, style.fontWeight];
        });
      await page.goto("/");
      await expect(markOf(listed)).toHaveText("Paused");
      const inInbox = await look(markOf(listed));

      await page.goto(threadsAt(watched.key));
      await expect(inboxRow(page, replyRowId(plain))).toBeVisible();
      await expect(markOf(checked)).toHaveText("Paused");
      await expect(markOf(plain)).toHaveCount(0);
      expect(await look(markOf(checked))).toEqual(inInbox);
    } finally {
      await context.close();
    }
  }
);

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
    const questionDialog = page.getByRole("dialog", { name: "The question for this check-in" });
    await expect(questionDialog).toBeVisible();
    await questionDialog.getByRole("button", { exact: true, name: "Cancel" }).click();
    await expect(scheduleIn(pane)).toHaveText(upcoming);
  } finally {
    await context.close();
  }
});
