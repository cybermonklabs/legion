/** @stack real the browser reloads the server-backed Inbox and follows links across routes and tabs. */
import { INBOX_DISMISSED_PAGE } from "@legion/contracts";
import type { Page } from "@playwright/test";

import { openAgents, setLiveSessions } from "./agents";
import {
  createAsk,
  createIssue,
  createProject,
  devSignInPath,
  dismissInbox,
  patchIssue,
  resolveAsk,
} from "./api";
import { barAction, openFilterPanel, shutDisplayMenu } from "./filters";
import {
  clearAssigneeFilter,
  closeAssigneeFilter,
  doneControl,
  hidePhoneOptions,
  inboxSearchBox,
  openFilterFields,
  pressDone,
  showPhoneOptions,
} from "./inbox-filter";
import { inboxRow } from "./inbox-pane";
import {
  asSession,
  seedBulkReplyThreads,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { chooseView, drawnIds, openField } from "./inbox-view";
import { pressOnceTheShellListens } from "./keyboard";
import { expect, test } from "./test";
import { asUser } from "./users";

for (const [how, runs] of [["click", 20], ["late", 5], ["keys", 20]] as const)
  for (let run = 1; run <= runs; run += 1)
test(`PROBE ${how} ${run}`, async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "REVD", name: "Review" });
  const review = await createIssue({ project: "REVD", title: "Review queue" });
  await seedBulkReplyThreads({ count: 1, issueKey: review.key, prefix: "Review" });
  await dismissInbox({ dismiss_through: new Date().toISOString(), issue: review.key });
  const core = await createIssue({ project: "CORE", title: "Mirror retries" });
  await seedBulkReplyThreads({ count: INBOX_DISMISSED_PAGE, issueKey: core.key, prefix: "Mirror" });
  await dismissInbox({ dismiss_through: new Date().toISOString(), issue: core.key });
  const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
  try {
    const page = await context.newPage();
    await page.addInitScript(() => {
      const note = (event: Event) => {
        const target = event.target;
        if (!(target instanceof Element) || !target.closest('[data-inbox-show-more="done"]')) return;
        const marks = document.documentElement.dataset;
        marks.probe = `${marks.probe ?? ""}${event.type}:${event.isTrusted} `;
      };
      document.addEventListener("keydown", note, true);
      document.addEventListener("click", note, true);
    });
    const release = Promise.withResolvers<void>();
    await page.route("**/api/v1/me/replies**", async (route) => {
      if (new URL(route.request().url()).searchParams.has("cursor")) {
        const seen = await page.evaluate(() => {
          const list = document.querySelector('[data-testid="inbox-list"]');
          return {
            fromEnd: list === null ? null : list.scrollHeight - list.clientHeight - list.scrollTop,
            presses: (document.documentElement.dataset.probe ?? "").trim(),
            scrolled: list?.scrollTop ?? null,
          };
        });
        console.log(`PROBE-READ ${how} ${run} ${JSON.stringify(seen)}`);
        await release.promise;
      }
      await route.fallback();
    });
    await page.goto("/?show=done");
    const more = page.locator('[data-inbox-show-more="done"]');
    await expect(more).toHaveText("Show more");
    const held = page.waitForRequest(
      (request) =>
        request.url().includes("/api/v1/me/replies") &&
        new URL(request.url()).searchParams.has("cursor")
    );
    if (how === "keys") {
    await more.evaluate((button: HTMLElement) => button.focus({ preventScroll: true }));
    await expect(more).toBeFocused();
    await page.keyboard.press("Enter");
    } else {
      if (how === "late") {
        await more.scrollIntoViewIfNeeded();
        await held;
      }
      await more.click({ timeout: 5_000 });
    }
    await held;
    const options = await openField(page, "project");
    await page.getByRole("combobox", { name: "Search project" }).fill("REVD");
    await expect(options.getByRole("option")).toHaveCount(0);
    await expect(page.getByText("More rows to read, so a project may be missing.")).toBeVisible();
    await expect(page.getByText("No matching project.", { exact: true })).toHaveCount(0);
    release.resolve();
    await expect(options.getByRole("option", { name: /^REVD/ })).toBeVisible();
  } finally {
    await context.close();
  }
});
