/** @stack real the issue, its parent, its claim, its route, its comments, its question and the
 *  live agents are written through the API; the refused writes are the ones a case says it refuses */

import type { Browser, Locator, Page } from "@playwright/test";

import { CONTROL_LABELS, NODE_REFERENCES_WORDS } from "../web/src/features/issue-page/page-words";
import { listedSession, setLiveSessions } from "./agents";
import {
  claimIssue,
  createAsk,
  createComment,
  createIssue,
  createProject,
  patchIssue,
} from "./api";
import { itemOf, waitingOf } from "./dashboard-support";
import { pressFaults } from "./design-audits";
import { asSession } from "./inbox-threads";
import { detailsControl, issuePage, marginShell } from "./issue-page";
import { runClockUntil } from "./keyed-writes";
import { readPresses } from "./press-areas";
import { expectRoomOfLateLine } from "./sends";
import { expect, test } from "./test";
import { comment } from "./tree-arrivals";
import { withAlice } from "./users";

const WIDE = { height: 900, width: 1280 };

async function seedTalk(): Promise<string> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Small controls on the page" });
  const thread = await createComment(issue.key, { body: "k" });
  await createComment(issue.key, { body: "The one that the project names.", reply_to: thread.id });
  await createComment(issue.key, { body: "A second thread, under the first." });
  await setLiveSessions([
    listedSession("planner-session", "Planner"),
    listedSession("reviewer-session", "Reviewer"),
  ]);
  return issue.key;
}

interface Wide {
  readonly child: string;
  readonly parent: string;
}

async function seedWide(): Promise<Wide> {
  const project = "WMWMWMWMWM";
  await createProject({ key: project, name: "Wide letters" });
  const parent = await createIssue({ project, title: "The parent" });
  const child = await createIssue({ parent: parent.key, project, title: "Its child" });
  await patchIssue(child.key, { route: "role:architect" });
  await claimIssue(child.key, asSession());
  return { child: child.key, parent: parent.key };
}

async function expectSharedSquare(
  control: Locator,
  what: string,
  neighbours: string
): Promise<void> {
  await expect(control, `${what} is not one control`).toHaveCount(1);
  await expect(control, `${what} is not a shared control`).toHaveAttribute("data-design-focus", "");
  await expect(control, `${what} leaves the page's palette`).toHaveAttribute(
    "data-palette",
    "page"
  );
  expect.soft(await pressFaults(control, neighbours), what).toEqual([]);
}

function touchPage(browser: Browser, check: (page: Page) => Promise<void>): Promise<void> {
  return withAlice(browser, check, { hasTouch: true, viewport: WIDE });
}

async function openOnePage(page: Page, key: string, tab: string): Promise<void> {
  await page.goto(`/issues/${key}/${tab}?conversation=tree&issue_page=new`);
  await expect(issuePage(page).locator("[data-identity-block]")).toBeVisible();
  await expect(detailsControl(page)).toBeVisible();
  expect(
    await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches),
    "UNKNOWN: the window has no coarse pointer, so no press square stands"
  ).toBe(true);
}

async function openDetails(page: Page): Promise<Locator> {
  const details = marginShell(page);
  if (!(await details.isVisible())) await detailsControl(page).tap();
  await expect(details, "Details is not open").toBeVisible();
  return details;
}

// SLOW(>=2s): a sign-in on a touch screen and a load of the page with Details open.
test("on a touch screen the controls of Details' parent, claim and route hold press squares that cover no neighbour, and a parent's key of wide letters shares no line with its Edit", async ({
  browser,
}) => {
  const { child, parent } = await seedWide();
  await touchPage(browser, async (page) => {
    await openOnePage(page, child, "conversation");
    const details = await openDetails(page);
    const control = (name: string) => details.getByRole("button", { exact: true, name });
    const key = details
      .locator(`[data-issue-line="${parent}"]`)
      .getByRole("link", { exact: true, name: parent });
    await expect(key, "Details draws no link to the parent").toBeVisible();
    const keyBox = await key.boundingBox();
    const editBox = await control(CONTROL_LABELS.edit_parent).boundingBox();
    if (keyBox === null || editBox === null) throw new Error("the parent's key or Edit has no box");
    expect(
      Math.max(editBox.y - (keyBox.y + keyBox.height), keyBox.y - (editBox.y + editBox.height)),
      "the parent's key shares a line with its Edit"
    ).toBeGreaterThan(0);
    for (const name of [
      CONTROL_LABELS.edit_parent,
      `Release the claim on ${child}`,
      "Messages default to role:architect",
    ]) {
      await expectSharedSquare(control(name), name, "[data-details-property] :is(a, button, time)");
    }
  });
});

// SLOW(>=2s): a sign-in on a touch screen and a load of the tree with Details open.
test("on a touch screen a comment that has the focus in the tree shows its facts in Details, whose Pin, Resolve and What references this hold press squares that cover no neighbour", async ({
  browser,
}) => {
  const { child } = await seedWide();
  const issue = `dispatch://${child}`;
  const cited = await comment(child, issue, "The comment that the next one names.", false);
  await comment(child, issue, `It answers ${issue}/comment/${cited} here.`, false);
  await touchPage(browser, async (page) => {
    await openOnePage(page, child, "conversation");
    const details = await openDetails(page);
    const row = page
      .getByRole("tree", { exact: true, name: "Conversation tree" })
      .locator(`[data-tree-row="comment/${cited}"]`);
    await expect(row, "the tree draws no row of the cited comment").toBeVisible();
    await row.focus();
    await expect(row, "the cited comment's row took no focus").toBeFocused();
    const facts = details.getByTestId("focused-node-facts");
    await expect(
      facts,
      "the comment that has the focus in the tree is not the node of Details' facts"
    ).toHaveAttribute("data-focused-node", cited);
    const references = facts.getByRole("button", {
      exact: true,
      name: NODE_REFERENCES_WORDS.what_references,
    });
    await references.click();
    await expect(facts.getByRole("link", { name: /^It answers/ })).toBeVisible();
    for (const one of [
      facts.getByRole("button", { exact: true, name: CONTROL_LABELS.pin }),
      facts.getByRole("button", { exact: true, name: CONTROL_LABELS.resolve }),
      references,
    ]) {
      await expectSharedSquare(
        one,
        `${one} of a comment`,
        '[data-testid="focused-node-facts"] :is(a, button)'
      );
    }
  });
});

// SLOW(>=2s): a sign-in on a touch screen and a load of Dashboard with Details open.
test("on a touch screen Unfollow and Unpin of a question in Details press apart", async ({
  browser,
}) => {
  const key = await seedTalk();
  const kim = listedSession("planner-session", "Kim");
  await setLiveSessions([kim]);
  const ask = await createAsk(
    key,
    { question: "Which release?" },
    { actor: { id: kim.session_id, kind: "session" }, as: "agent" }
  );
  await touchPage(browser, async (page) => {
    await openOnePage(page, key, "dashboard");
    const details = await openDetails(page);
    const card = itemOf(waitingOf(page.locator("main")), { id: ask.id, kind: "question" });
    await card.locator("[data-ask-answer]").focus();
    const facts = details.getByTestId("focused-node-facts");
    await expect(
      facts,
      "the question that has the focus in Dashboard is not the node of Details' facts"
    ).toHaveAttribute("data-focused-node", ask.id);
    await facts.getByRole("button", { exact: true, name: CONTROL_LABELS.pin }).click();
    for (const name of ["Unfollow", CONTROL_LABELS.unpin]) {
      const control = facts.getByRole("button", { exact: true, name });
      await expect(control).toBeVisible();
      const [read] = await readPresses(control);
      expect.soft(read?.press.height, `the press of ${name}`).toBeGreaterThanOrEqual(44);
      expect.soft(read?.press.width, `the press of ${name}`).toBeGreaterThanOrEqual(44);
      expect.soft(read?.faults, `what the press of ${name} lies over`).toEqual([]);
    }
  });
});

// SLOW(>=2s): a comment is refused on the page's clock until the page offers to stop it.
test("on a touch screen a late comment's Stop trying covers no control of the box, and its held words keep the page's colour", async ({
  browser,
}) => {
  const key = await seedTalk();
  const reached = Promise.withResolvers<void>();
  const answer = Promise.withResolvers<void>();
  let holds = false;
  await touchPage(browser, async (page) => {
    await page.route(`**/api/v1/issues/${key}/comments`, async (route) => {
      if (route.request().method() !== "POST") return route.fallback();
      if (holds) {
        reached.resolve();
        await answer.promise;
      }
      return route.fulfill({
        json: { code: "UNAVAILABLE", error: "Dispatch is down." },
        status: 503,
      });
    });
    await page.clock.install();
    await openOnePage(page, key, "threads");
    await page.getByRole("button", { exact: true, name: "New thread" }).click();
    const box = page
      .getByRole("region", { exact: true, name: "New thread" })
      .getByRole("form", { name: "Comment composer" });
    const field = box.getByRole("textbox", { exact: true, name: "Comment" });
    await field.fill("A comment Dispatch never takes.");
    await field.press("ControlOrMeta+Enter");
    const stop = box.getByRole("button", { exact: true, name: "Stop trying" });
    await runClockUntil(page, expect(stop).toBeVisible({ timeout: 60_000 }));
    for (const [width, room] of [
      [1280, 12],
      [1000, 0],
    ] as const) {
      await page.setViewportSize({ height: 900, width });
      await expectSharedSquare(
        stop,
        `Stop trying at ${width} px`,
        "[data-issue-threads-new] form :is(button, textarea)"
      );
      await expectRoomOfLateLine(stop, room, `Stop trying under a comment at ${width} px`);
    }

    holds = true;
    await runClockUntil(page, reached.promise);
    await stop.click();
    const held = box.getByRole("button", { exact: true, name: "Stopping…" });
    await expect(held).toHaveAttribute("aria-disabled", "true");
    const quiet = await held.evaluate((button) => {
      const words = document.createElement("i");
      words.style.color = "var(--color-page-quiet)";
      button.after(words);
      const { color } = getComputedStyle(words);
      words.remove();
      return color;
    });
    await expect(held).toHaveCSS("color", quiet);
    await expect(held).toHaveCSS("opacity", "1");
    answer.resolve();
  });
});
