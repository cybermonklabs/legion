/** @stack real sends refused by the server and held across pages */
import { agentRow, openAgents, plannerSession, seedAgents, setLiveSessions } from "./agents";
import { createComment, createIssue, createProject } from "./api";
import { pressFaults } from "./design-audits";
import { openFromSidebar } from "./editor";
import { refuseChanges, seedRefusedMove } from "./foot-floats";
import { pendingWrites } from "./keyed-writes";
import { readPresses } from "./press-areas";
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

    const words = page.getByTestId("agent-send-error");
    const lines = await words.evaluate((said) =>
      Math.round(
        said.getBoundingClientRect().height / Number.parseFloat(getComputedStyle(said).lineHeight)
      )
    );
    expect(lines, "the refusal did not wrap, so no button stands under its words").toBeGreaterThan(
      1
    );
    for (const name of ["Retry", "Discard"]) {
      const button = words.locator("..").getByRole("button", { exact: true, name });
      await expect(button, `the held send draws no ${name}`).toBeVisible();
      expect(
        await pressFaults(button, ':has(> [data-testid="agent-send-error"]) :is(p, button)'),
        name
      ).toEqual([]);
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): two refused changes, and a load of the sign-in page after them.
test("on a touch screen each Discard on the sign-in page takes a whole 44 px press that lies over nothing", async ({
  browser,
}) => {
  const first = await seedRefusedMove();
  const second = await createIssue({
    parent: first.parent ?? undefined,
    project: "CORE",
    title: "Another refused move",
  });
  const context = await asUser(browser, "alice", {
    hasTouch: true,
    viewport: { height: 900, width: 1280 },
  });
  const page = await context.newPage();
  try {
    await page.goto("/projects/CORE/issues");
    for (const { key } of [first, second]) {
      await refuseChanges(page, key);
      await page.getByRole("checkbox", { exact: true, name: `Select ${key}` }).check();
    }
    await page.getByRole("toolbar").getByRole("button", { name: "Take out of epic" }).click();
    await expect(
      pendingWrites(page).getByRole("button", { exact: true, name: "Discard" })
    ).toHaveCount(2);
    await context.clearCookies();
    await page.goto("/");
    const discards = page
      .getByRole("region", { name: "Kept changes" })
      .getByRole("button", { exact: true, name: "Discard" });
    await expect(discards).toHaveCount(2);
    for (const { faults, press } of await readPresses(discards)) {
      expect.soft(Math.min(press.height, press.width)).toBeGreaterThanOrEqual(44);
      expect.soft(faults).toEqual([]);
    }
  } finally {
    await context.close();
  }
});
