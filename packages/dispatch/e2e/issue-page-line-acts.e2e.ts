/** @stack real
 *  The rows seed an issue, its comments and two live agents through the API, and read the
 *  outline, Threads and New thread that the server's answers draw. */

import type { Browser, Page } from "@playwright/test";

import { presetPath } from "../web/src/features/issue-page/issue-address";
import { listedSession, setLiveSessions } from "./agents";
import { createAsk, createComment, createIssue, createProject } from "./api";
import { itemOf, waitingOf } from "./dashboard-support";
import { gotoIssue } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { runClockUntil } from "./keyed-writes";
import { expectRoomOfLateLine } from "./sends";
import { expect, test } from "./test";
import { withAlice } from "./users";

test.use({ conversation: "rule" });

interface Talk {
  readonly key: string;
  readonly reply: string;
  readonly thread: string;
}

async function seedTalk(): Promise<Talk> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Small controls on the page" });
  const thread = await createComment(issue.key, { body: "k" });
  const reply = await createComment(issue.key, {
    body: "The one that the project names.",
    reply_to: thread.id,
  });
  await createComment(issue.key, { body: "A second thread, under the first." });
  await setLiveSessions([
    listedSession("planner-session", "Planner"),
    listedSession("reviewer-session", "Reviewer"),
  ]);
  return { key: issue.key, reply: reply.id, thread: thread.id };
}

function touchPage(browser: Browser, check: (page: Page) => Promise<void>): Promise<void> {
  return withAlice(
    browser,
    async (page) => {
      await withIssuePage(page.context(), "alice");
      await check(page);
    },
    { hasTouch: true, viewport: { height: 900, width: 1280 } }
  );
}

// SLOW(>=2s): an answer is refused on the page's clock until Dashboard offers to stop it.
test("on a touch screen the line of a late answer in Dashboard takes room only where Stop trying is lower than its press", async ({
  browser,
}) => {
  const { key } = await seedTalk();
  const ask = await createAsk(
    key,
    { question: "Which release?" },
    { actor: { id: "planner-session", kind: "session" }, as: "agent" }
  );
  await touchPage(browser, async (page) => {
    await page.route(`**/api/v1/asks/${ask.id}/answer`, (route) => route.abort());
    await page.clock.install();
    await gotoIssue(page, presetPath(key, "dashboard"));
    const card = itemOf(waitingOf(page.locator("main")), { id: ask.id, kind: "question" });
    await card.locator("[data-ask-answer]").fill("The next one");
    await card.locator("[data-ask-answer]").press("ControlOrMeta+Enter");
    const stop = card.getByRole("button", { exact: true, name: "Stop trying" });
    await runClockUntil(page, expect(stop).toBeVisible({ timeout: 60_000 }));
    for (const [width, room] of [
      [1280, 12],
      [1000, 0],
    ] as const) {
      await page.setViewportSize({ height: 900, width });
      await expectRoomOfLateLine(stop, room, `Stop trying under an answer at ${width} px`);
    }
  });
});
