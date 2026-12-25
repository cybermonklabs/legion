/** @stack real it asserts the counts and the titles the server groups a workspace into */
import { shownAgentRows } from "./agents";
import { expectTimeout } from "./expect-timeout";
import { askCard, inboxRow } from "./inbox-pane";
import { openedRecord, threadRows, threadsPath } from "./issue-page-threads";
import { navigateInApp } from "./sends";
import { expect, test } from "./test";
import { asUser } from "./users";
import { seedWorkspace } from "./workspace";

// SLOW(>=2s): the whole workspace seed, the four surfaces it has to fill and three full-page
test("the seeded workspace fills every surface the person scope opens", async ({
  browser,
}, testInfo) => {
  const seeded = await seedWorkspace({ boundMs: expectTimeout });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    await expect(await askCard(page, seeded.asks.blocking)).toHaveAttribute(
      "aria-label",
      "Urgency: Blocking"
    );
    await expect(page.getByRole("button", { name: /^Snoozed \(1\)/ })).toBeVisible();
    await expect(inboxRow(page, seeded.asks.snoozed)).toBeHidden();
    await expect(
      (await askCard(page, seeded.asks.rotate)).getByRole("button", {
        expanded: false,
        name: /Reviewer/,
      })
    ).toBeVisible();
    await expect(inboxRow(page, seeded.asks.document)).toContainText("Runbook");
    await page.screenshot({ path: testInfo.outputPath("workspace-inbox.png"), fullPage: true });

    await navigateInApp(page, "/agents");
    const agents = page.getByRole("region", { name: "Agents" });
    const idle = agents.getByTestId("agents-group-toggle-idle");
    const quiet = agents.getByTestId("agents-group-toggle-quiet");
    const shownTitles = shownAgentRows(page).locator("h2");
    await expect(idle).toHaveAccessibleName("Idle (1)");
    await expect(quiet).toHaveAccessibleName("Quiet (1)");
    await expect
      .poll(async () => (await shownTitles.allTextContents()).sort())
      .toEqual(["Archivist", "Observer", "Planner", "Reviewer", "Tester"]);
    await idle.click();
    await quiet.click();
    await expect
      .poll(async () => (await shownTitles.allTextContents()).sort())
      .toEqual(["Planner", "Reviewer", "Tester"]);
    await idle.click();
    await quiet.click();
    const plannerCard = agents
      .locator("article")
      .filter({ has: page.getByRole("heading", { level: 2, name: "Planner" }) });
    await plannerCard.getByRole("button", { exact: true, name: "Planner" }).click();
    await expect(
      plannerCard.getByRole("list", { name: "Conversation with Planner" })
    ).toContainText("Half-way; the seed is next.");
    await page.screenshot({ path: testInfo.outputPath("workspace-agents.png"), fullPage: true });

    await navigateInApp(page, `/agents/broadcasts/${seeded.broadcast.id}`);
    const broadcast = page.getByRole("region", { name: "Broadcast" });
    await expect(broadcast.getByRole("article")).toHaveText([/Tester/, /Observer/, /Planner/]);
    await expect(broadcast.getByText("1 of 3 answered")).toBeVisible();
    await page.screenshot({ path: testInfo.outputPath("workspace-broadcast.png"), fullPage: true });

    const issueKey = seeded.issues.broadcastOrder;
    await navigateInApp(page, threadsPath(issueKey, seeded.asks.answered));
    await expect(openedRecord(page).getByText("Ship the recipient-order fix?")).toBeVisible();
    await navigateInApp(page, threadsPath(issueKey));
    const mention = threadRows(page).filter({
      hasText: "@Tester please re-run the broadcast spec",
    });
    await expect(mention).toHaveCount(1);
    await mention.getByRole("link").click();
    await expect(openedRecord(page)).toContainText("@Tester please re-run the broadcast spec");
    await expect(openedRecord(page).getByText("Re-ran: 2 passed.")).toBeVisible();
    await page.screenshot({
      path: testInfo.outputPath("workspace-threads.png"),
      fullPage: true,
    });
  } finally {
    await alice.close();
  }
});
