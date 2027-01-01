/** @stack real opens the margin ask composer on the live document */
import { setLiveSessions } from "./agents";
import { createAsk, createIssue, createProject, patchIssue } from "./api";
import { openCardRecipients } from "./ask-card";
import { expect, test } from "./test";
import { asUser } from "./users";

test("the project board's columns stay inside the screen @phone @phone-only", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Polish the queue" });
  await patchIssue(issue.key, { status: "todo" });

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto("/projects/CORE");
    await page.getByRole("button", { name: "Board" }).click();
    await expect(page.getByRole("region", { exact: true, name: "Project board" })).toBeVisible();
    const boardCard = page.getByRole("article", { name: `${issue.key} Polish the queue` });
    await boardCard.scrollIntoViewIfNeeded();
    await expect(boardCard).toBeVisible();
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= document.documentElement.clientWidth
      )
    ).toBe(true);
    await page.screenshot({
      path: testInfo.outputPath("polish-project-board.png"),
      fullPage: true,
    });
  } finally {
    await context.close();
  }
});

test("an untitled session reads the same on the Agents page, the ask card, its followers, and the Conversation", async ({
  browser,
}) => {
  const sessionId = "e2e-label-session";
  const label = `session:${sessionId.slice(0, 8)}…`;
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "One label" });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }], question: "Same name everywhere?" },
    { actor: { id: sessionId, kind: "session" }, as: "agent" }
  );
  await setLiveSessions([{ session_id: sessionId, title: "" }]);

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.goto("/agents");
    await expect(page.getByRole("heading", { level: 2, name: label })).toBeVisible();

    await page.goto("/");
    const card = page.getByTestId(`ask-${ask.id}`);
    await expect(card.getByText(label, { exact: true })).toHaveCount(1);
    const recipients = await openCardRecipients(card);
    await expect(recipients).toContainText("Reaches 1");
    await expect(recipients.getByText(label, { exact: true })).toHaveCount(1);

    await page.goto(`/issues/${issue.key}/conversation`);
    const conversation = page.getByRole("region", { name: "Conversation" });
    await expect(conversation.getByTestId(`ask-${ask.id}`)).toContainText(label);
  } finally {
    await context.close();
  }
});
