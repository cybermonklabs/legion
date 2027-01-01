/** @stack real throwaway probe: what main's Details draws in its approval row for an issue with no gate. Never merged. */
import { createIssue, createProject } from "./api";
import { gotoIssue, openDetails } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { expect, test } from "./test";
import { asUser } from "./users";

test("sdb main's Details approval row on an issue with no gate", async ({ browser }) => {
  test.setTimeout(180_000);
  await createProject({ key: "PLAIN", name: "Plain" });
  const plain = await createIssue({ project: "PLAIN", spec: "The plan.", title: "Plain root" });
  for (const width of [1440, 390]) {
    const context = await asUser(browser, "alice", { viewport: { height: 900, width } });
    await withIssuePage(context, "alice");
    const page = await context.newPage();
    await gotoIssue(page, `/issues/${plain.key}/conversation`);
    await openDetails(page);
    const steps = page.getByTestId("issue-details-approval-steps");
    await expect(steps.first()).toBeAttached({ timeout: 15_000 }).catch(() => undefined);
    const read = await page.evaluate(() =>
      [...document.querySelectorAll('[data-testid="issue-details-approval-steps"]')].map((box) => ({
        steps: [...box.querySelectorAll("[data-approval-step]")].map(
          (step) => `${step.getAttribute("data-approval-step")}: ${(step.textContent ?? "").trim().slice(0, 80)}`
        ),
        visible: (box as HTMLElement).checkVisibility({ visibilityProperty: true }),
      }))
    );
    console.log(`SDB-MAIN-REVIEW ${width} ${plain.key} ${JSON.stringify(read)}`);
    await context.close();
  }
});
