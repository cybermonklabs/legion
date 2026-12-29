/** @stack real sends refused by the server and held across pages */
import { agentRow, openAgents, plannerSession, seedAgents, setLiveSessions } from "./agents";
import { createComment, createIssue, createProject } from "./api";
import { openFromSidebar } from "./editor";
import {
  answeredPost,
  MESSAGE_REFUSED,
  navigateInApp,
  refusePosts,
  WRITE_REFUSED,
  WRITE_REFUSED_TEXT,
} from "./sends";
import { expandedState } from "./settled";
import { expect, test } from "./test";
import { asUser } from "./users";

const refusedText = WRITE_REFUSED_TEXT;

test("a docked Conversation send refused while the reader is on the Inbox is there on the return", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Left the issue mid-send" });
  await createComment(issue.key, { body: "Earlier comment" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const docked = page.getByRole("form", { name: "Comment composer" }).last();
    const field = docked.getByLabel("Comment");
    const refuse = await refusePosts(page, `**/api/v1/issues/${issue.key}/comments`);
    await field.fill("Sent before leaving");
    await docked.getByRole("button", { exact: true, name: "Send" }).click();
    await expect(field).toBeDisabled();

    await navigateInApp(page, "/");
    await expect(page.locator("main").getByRole("heading", { name: "Inbox" })).toBeVisible();
    const refused = answeredPost(
      page,
      `/api/v1/issues/${issue.key}/comments`,
      WRITE_REFUSED.status
    );
    refuse();
    await refused;

    await navigateInApp(page, `/issues/${issue.key}/conversation`);
    await expect(
      page
        .getByTestId("issue-header")
        .getByRole("heading", { level: 1, name: "Left the issue mid-send" })
    ).toBeVisible();
    const back = page.getByRole("form", { name: "Comment composer" }).last();
    await expect(back.getByText(refusedText)).toBeVisible();
    await expect(back.getByLabel("Comment")).toHaveValue("Sent before leaving");
  } finally {
    await alice.close();
  }
});

test("an Agents row send refused while the reader is on the Inbox is there on the return", async ({
  browser,
}) => {
  await seedAgents();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await openAgents(page);
    const row = agentRow(page, plannerSession.session_id);
    const field = row.getByRole("textbox", { name: "Comment" });
    const refuse = await refusePosts(page, "**/api/v1/agents/*/messages", MESSAGE_REFUSED);
    await page.keyboard.press("j");
    await page.keyboard.press("Enter");
    await expect(field).toBeFocused();
    await page.keyboard.type("Status please");
    await page.keyboard.press("Control+Enter");
    await expect(field).toBeDisabled();

    await openFromSidebar(page, "Inbox");
    await expect(row).toHaveCount(0);
    const refused = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        response.url().includes("/api/v1/agents/") &&
        response.status() === MESSAGE_REFUSED.status
    );
    refuse();
    await refused;
    await openFromSidebar(page, "Agents");
    const planner = row.getByRole("button", { exact: true, name: "Planner" });
    if ((await expandedState("the Planner row", planner)) === "shut") await planner.click();
    await expect(row.getByText(`Couldn't send — ${MESSAGE_REFUSED.error}`)).toBeVisible();
    await expect(field).toHaveValue("Status please");
  } finally {
    await alice.close();
  }
});

test("a docked Reply on a different comment redirects onto the one whose refusal it holds", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Two comments, one docked composer" });
  const a = await createComment(issue.key, { body: "Comment A" });
  const b = await createComment(issue.key, { body: "Comment B" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const composer = page.getByRole("form", { name: "Comment composer" }).last();
    const field = composer.getByLabel("Comment");
    const refuse = await refusePosts(page, `**/api/v1/issues/${issue.key}/comments`);
    await page
      .locator(`[data-turn="comment:${a.id}"]`)
      .getByRole("button", { name: "Reply" })
      .click();
    await field.fill("Reply meant for A");
    await composer.getByRole("button", { exact: true, name: "Send" }).click();
    await expect(field).toBeDisabled();
    const refused = answeredPost(
      page,
      `/api/v1/issues/${issue.key}/comments`,
      WRITE_REFUSED.status
    );
    refuse();
    await refused;
    await expect(composer.getByText(refusedText)).toBeVisible();

    await page
      .locator(`[data-turn="comment:${b.id}"]`)
      .getByRole("button", { name: "Reply" })
      .click();
    await expect(composer.getByText(/Comment A/)).toBeVisible();
    await expect(composer.getByText(/Comment B/)).toHaveCount(0);
    await expect(composer.getByText(refusedText)).toBeVisible();
    await expect(field).toHaveValue("Reply meant for A");
  } finally {
    await alice.close();
  }
});

test("a thread's own reply refused after the reader left it past the deadline is there when the thread opens again", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Left a thread past the deadline" });
  const earlier = await createComment(issue.key, { body: "Earlier comment" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.clock.install();
    await page.goto(`/issues/${issue.key}/conversation`);
    const turn = page.locator(`[data-turn="comment:${earlier.id}"]`);
    const openThread = async () => {
      await turn.getByRole("button", { name: "Expand thread" }).click();
      await expect(turn.getByRole("button", { name: "Collapse thread" })).toBeVisible();
    };
    await openThread();
    const form = turn.getByRole("form", { name: "Comment composer" });
    const field = form.getByRole("textbox", { name: "Reply" });
    const refuse = await refusePosts(page, `**/api/v1/issues/${issue.key}/comments`);
    await field.fill("Reply past the deadline");
    await form.getByRole("button", { exact: true, name: "Send" }).click();
    await expect(field).toBeDisabled();

    await page.clock.fastForward(30_500);
    await expect(form.getByText(/^Still sending/)).toBeVisible();
    await turn.getByRole("button", { name: "Collapse thread" }).click();
    await expect(turn.getByRole("button", { name: "Expand thread" })).toBeVisible();
    await expect(field).toHaveCount(0);
    const refused = answeredPost(
      page,
      `/api/v1/issues/${issue.key}/comments`,
      WRITE_REFUSED.status
    );
    refuse();
    await refused;

    await openThread();
    await expect(form.getByText(refusedText)).toBeVisible();
    await expect(field).toHaveValue("Reply past the deadline");
    await expect(field).toBeEnabled();
  } finally {
    await alice.close();
  }
});

const LONG_REFUSAL = {
  ...MESSAGE_REFUSED,
  error:
    "the session has not answered since it was last seen, and Dispatch keeps the message until it does or until you discard it here",
};

test("the held send's buttons keep their press areas off its words at 1280 px by touch", async ({
  browser,
}) => {
  await setLiveSessions([plannerSession]);
  const context = await asUser(browser, "alice", { hasTouch: true });
  const page = await context.newPage();
  try {
    await page.setViewportSize({ height: 900, width: 1280 });
    await page.goto(`/agents/${plannerSession.session_id}/live`);
    const input = page.getByTestId("agent-composer").locator("textarea");
    await expect(input).toBeVisible();
    const refuse = await refusePosts(
      page,
      `**/api/v1/agents/${plannerSession.session_id}/messages`,
      LONG_REFUSAL
    );
    await input.fill("and this one is refused");
    await page.getByRole("button", { exact: true, name: "Send" }).click();
    refuse();
    await expect(page.getByTestId("agent-send-error")).toBeVisible();

    const seen = await page.evaluate(() => {
      const found = document.querySelector('[data-testid="agent-send-error"]');
      const row = found?.parentElement;
      if (found === null || row === null || row === undefined) return null;
      const areaOf = (node: Element) => {
        const box = node.getBoundingClientRect();
        const before = getComputedStyle(node, "::before");
        const grown = before.position === "absolute";
        const width = Math.max(box.width, grown ? Number.parseFloat(before.width) || 0 : 0);
        const height = Math.max(box.height, grown ? Number.parseFloat(before.height) || 0 : 0);
        const middleX = box.left + box.width / 2;
        const middleY = box.top + box.height / 2;
        return {
          bottom: middleY + height / 2,
          left: middleX - width / 2,
          right: middleX + width / 2,
          top: middleY - height / 2,
        };
      };
      const over = found.getBoundingClientRect();
      const reaches: string[] = [];
      for (const button of row.querySelectorAll("button")) {
        const area = areaOf(button);
        const across = Math.min(area.right, over.right) - Math.max(area.left, over.left);
        const down = Math.min(area.bottom, over.bottom) - Math.max(area.top, over.top);
        if (across > 0.5 && down > 0.5)
          reaches.push(
            `${(button.textContent ?? "").trim()} reaches ${down.toFixed(1)} px over the words`
          );
      }
      const lineHeight = Number.parseFloat(getComputedStyle(found).lineHeight);
      const end = document.elementFromPoint(over.right - 6, over.bottom - 2);
      return {
        end: end === null ? "nothing" : end.tagName.toLowerCase(),
        lines: Math.round(over.height / lineHeight),
        reaches,
      };
    });
    expect(seen, "the page drew no held send").not.toBeNull();
    expect(
      seen?.lines ?? 0,
      "the refusal did not wrap, so no button stands under its words"
    ).toBeGreaterThan(1);
    expect(seen?.reaches ?? []).toEqual([]);
    expect(seen?.end, "the end of the words answers for a button, not for the words").toBe("p");
  } finally {
    await context.close();
  }
});
