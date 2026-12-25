/** @stack real sends refused by the server and held across pages */
import { agentRow, openAgents, plannerSession, seedAgents } from "./agents";
import { createComment, createIssue, createProject } from "./api";
import { openFromSidebar } from "./editor";
import {
  openedRecord,
  openNewComment,
  recordBox,
  recordEntry,
  threadsPath,
  threadsView,
} from "./issue-page-threads";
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

test("a New comment send refused while the reader is on the Inbox is there on the return", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Left the issue mid-send" });
  await createComment(issue.key, { body: "Earlier comment" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(threadsPath(issue.key));
    const docked = await openNewComment(page);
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

    await navigateInApp(page, threadsPath(issue.key));
    await expect(
      page
        .getByTestId("issue-header")
        .getByRole("heading", { level: 1, name: "Left the issue mid-send" })
    ).toBeVisible();
    const back = threadsView(page).getByRole("region", { name: "New comment" }).getByRole("form");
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

test("a Reply refused in one comment's thread stays there when another comment's thread opens", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Two comments, one docked composer" });
  const a = await createComment(issue.key, { body: "Comment A" });
  const b = await createComment(issue.key, { body: "Comment B" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(threadsPath(issue.key, a.id));
    await expect(recordEntry(page, a.id)).toContainText("Comment A");
    const composer = recordBox(page, "foot");
    const field = composer.getByRole("textbox", { exact: true, name: "Reply" });
    const refuse = await refusePosts(page, `**/api/v1/issues/${issue.key}/comments`);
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

    await navigateInApp(page, threadsPath(issue.key, b.id));
    await expect(openedRecord(page)).toHaveAttribute("data-thread-record", b.id);
    await expect(recordEntry(page, b.id)).toContainText("Comment B");
    await expect(recordEntry(page, a.id)).toHaveCount(0);
    await expect(composer.getByText(refusedText)).toHaveCount(0);
    await expect(field).toHaveValue("");

    await navigateInApp(page, threadsPath(issue.key, a.id));
    await expect(openedRecord(page)).toHaveAttribute("data-thread-record", a.id);
    await expect(recordEntry(page, a.id)).toContainText("Comment A");
    await expect(recordEntry(page, b.id)).toHaveCount(0);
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
    await page.goto(threadsPath(issue.key));
    const openThread = async () => {
      await navigateInApp(page, threadsPath(issue.key, earlier.id));
      await expect(openedRecord(page)).toHaveAttribute("data-thread-record", earlier.id);
    };
    await openThread();
    const form = recordBox(page, "foot");
    const field = form.getByRole("textbox", { exact: true, name: "Reply" });
    const refuse = await refusePosts(page, `**/api/v1/issues/${issue.key}/comments`);
    await field.fill("Reply past the deadline");
    await form.getByRole("button", { exact: true, name: "Send" }).click();
    await expect(field).toBeDisabled();

    await page.clock.fastForward(30_500);
    await expect(form.getByText(/^Still sending/)).toBeVisible();
    await navigateInApp(page, threadsPath(issue.key));
    await expect(openedRecord(page)).toHaveCount(0);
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
