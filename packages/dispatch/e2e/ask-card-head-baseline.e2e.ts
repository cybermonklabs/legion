/** @stack real Measures the merge base's open ask before the card head changes. */
import { createAsk, createIssue, createProject, patchIssue } from "./api";
import { expect, test } from "./test";

const agent = { actor: { id: "e2e-card-head-baseline", kind: "session" as const }, as: "agent" as const };

test("measure the merge-base card head @phone", async ({ page }) => {
  await createProject({ key: "HEAD", name: "Head measurement" });
  const issue = await createIssue({ project: "HEAD", title: "Head measurement issue" });
  await patchIssue(issue.key, { priority: 1 });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Yes" }, { label: "No" }], question: "Should this run?", urgency: "high" },
    agent
  );

  for (const width of [1440, 1024, 390]) {
    await page.setViewportSize({ width, height: 900 });
    await page.goto(width >= 1280 ? `/?item=${ask.id}&assignee=everyone` : "/?assignee=everyone");
    const row = page.locator(`[data-inbox-row="${ask.id}"]`).first();
    await expect(row).toBeVisible();
    if (width < 1280) await row.locator("time").first().click();
    const card = page.locator(`[data-ask-card="${ask.id}"]`).first();
    const body = card.locator("[data-ask-body]").first();
    await expect(body).toBeVisible();
    const surface = width < 1280 ? page.getByTestId("inbox-reading-view") : page.getByTestId("inbox-pane");
    await expect(surface).toBeVisible();
    const bodyBox = await body.boundingBox();
    const surfaceBox = await surface.boundingBox();
    expect(bodyBox).not.toBeNull();
    expect(surfaceBox).not.toBeNull();
    if (bodyBox === null || surfaceBox === null) throw new Error(`No visible card body at ${width}px`);
    const head = bodyBox.y - surfaceBox.y;
    expect(head).toBeGreaterThan(0);
    console.log(`CARD_HEAD_BASE ${JSON.stringify({ width, head, issue: issue.key, ask: ask.id })}`);
  }
});
