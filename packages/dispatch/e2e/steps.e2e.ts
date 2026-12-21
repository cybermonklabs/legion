/** @stack real the attempt is the server's count of the daemon's writes, and a start written twice
 *  keeps the server's first */
import { createIssue, createProject, putStep } from "./api";
import { withIssuePage } from "./issue-page-option";
import { expect, test } from "./test";

// Plan preserves every run Legion recorded, even when it matches no current task.

const at = (time: string) => `2026-11-16T${time}:00Z`;

// SLOW(>=2s): four writes of three runs through the daemon's route, two issues' tabs read, and one
// screenshot of the table scrolled to its last columns, which the review of the tab reads.
test("the Steps address opens Plan with each recorded run and attempt", async ({
  page,
}, testInfo) => {
  await createProject({ key: "LEG", name: "Legion" });
  const issue = await createIssue({ project: "LEG", title: "Records its steps" });
  const never = await createIssue({ project: "LEG", title: "Never ran in Legion" });
  const identity = (role: string, step: number, type: string) => ({
    agent: `legion-leg-${issue.key.toLowerCase()}-${role}`,
    generation: 1,
    kind: "step" as const,
    role,
    step,
    task: "default",
    type,
  });
  const implementer = identity("implementer", 2, "implementation");
  const reviewer = identity("reviewer", 4, "review");

  await putStep(issue.key, crypto.randomUUID(), {
    ...implementer,
    ended_at: at("09:40"),
    model: "anthropic/claude-opus-5",
    result: "passed",
    started_at: at("09:00"),
  });
  const review = crypto.randomUUID();
  await putStep(issue.key, review, {
    ...reviewer,
    answers: [
      { calls: 41, model: "openai/gpt-6.1-sol" },
      { calls: 3, model: "anthropic/claude-opus-5" },
    ],
    ended_at: at("10:30"),
    model: "openai/gpt-6.1-sol",
    result: "failed",
    returned_to: 2,
    set_model: "openai/gpt-6.1-sol",
    started_at: at("10:00"),
  });
  // A second start of the same run at another moment, which no daemon write carries (its start
  // and its end write one moment, and its only second start is a retry of the same body): the
  // record keeps the start it holds.
  await putStep(issue.key, review, { ...reviewer, started_at: at("10:01") });
  await putStep(issue.key, crypto.randomUUID(), { ...implementer, started_at: at("10:31") });

  await page.goto(`/issues/${issue.key}/steps`);
  await expect(page.getByRole("tab", { name: "Plan" })).toHaveAttribute("aria-selected", "true");
  await expect(page.getByRole("tab", { name: "Steps" })).toHaveCount(0);
  await page.getByRole("button", { name: "Runs of default (3)" }).click();
  const table = page.getByRole("table", { name: "Steps of task default" });
  const rows = table.locator("tbody tr");
  await expect(rows).toHaveCount(3);
  await expect(rows.nth(0)).toContainText("implementer");
  await expect(rows.nth(0)).toContainText("anthropic/claude-opus-5");
  await expect(rows.nth(1).getByRole("cell").nth(8)).toHaveText("failed, returned to step 2");
  await expect(rows.nth(1).locator("time").first()).toHaveAttribute("datetime", at("10:00"));
  // The second run of the implementation step: its attempt is the server's count, and it runs.
  await expect(rows.nth(2).getByRole("cell").nth(5)).toHaveText("2");
  await expect(rows.nth(2).getByRole("cell").nth(8)).toHaveText("running");
  // Set model and Answered by follow Result. The review names both, the implementer's ended run
  // names neither, and the run that has not ended has no answers yet.
  await expect(rows.nth(1).getByRole("cell").nth(9)).toHaveText("openai/gpt-6.1-sol");
  await expect(rows.nth(1).getByRole("cell").nth(10)).toHaveText(
    "openai/gpt-6.1-sol=41(93%),anthropic/claude-opus-5=3(7%)"
  );
  await expect(rows.nth(0).getByRole("cell").nth(9)).toHaveText("—");
  await expect(rows.nth(0).getByRole("cell").nth(10)).toHaveText("unknown");
  await expect(rows.nth(2).getByRole("cell").nth(10)).toHaveText("running");
  await rows.nth(1).scrollIntoViewIfNeeded();
  // Beside the margin the table is wider than its card, which scrolls it. The shot is of the card
  // scrolled to its end, so it shows Result, Set model and Answered by whole.
  await table.evaluate((element) => {
    const box = element.parentElement;
    if (box !== null) box.scrollLeft = box.scrollWidth;
  });
  await expect(rows.nth(1).getByRole("cell").nth(10)).toBeInViewport({ ratio: 1 });
  await page.screenshot({
    fullPage: true,
    path: testInfo.outputPath("steps-tab-answered-by.png"),
  });

  await page.goto(`/issues/${never.key}/steps`);
  await expect(page.getByRole("region", { name: "Plan empty state" })).toHaveText(
    new RegExp(`${never.key} has no plan document`)
  );

  await withIssuePage(page.context(), "alice");
  await page.goto(`/issues/${issue.key}/steps`);
  const unmatched = page.getByRole("region", { name: "Runs without a matching plan task" });
  const disclosure = unmatched.getByRole("button", { name: "Runs of default (3)" });
  await expect(disclosure).toBeFocused();
  await page.keyboard.press("t");
  await page.keyboard.press("e");
  await expect(page).toHaveURL(new RegExp(`/issues/${issue.key}/plan$`));
  await expect(disclosure).toBeFocused();
});
