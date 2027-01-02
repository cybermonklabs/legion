/** @stack real the issue's Activity page reads its record and agents signed in, moves when the issue gets a new event, and opens an agent's page that Back leaves */
import { claimIssue, createComment, createIssue, createProject, patchIssue } from "./api";
import { expect, test } from "./test";

const agent = {
  actor: { id: "e2e-activity-detail-agent", kind: "session" as const },
  as: "agent" as const,
};

test("the issue's Activity page lists the issue's events newest first, moves with a new one, and opens an agent's page", async ({
  page,
}) => {
  await createProject({ key: "INFRA", name: "Infra" });
  const issue = await createIssue({
    project: "INFRA",
    title: "Move grading jobs onto the Kueue cluster queue",
  });
  await claimIssue(issue.key, agent);
  await createComment(issue.key, { body: "The manifests point at the new queue." }, agent);
  await patchIssue(issue.key, { status: "needs_review" });
  await createComment(issue.key, { body: "Keep the old queue for one day." });

  await page.goto(`/activity/issues/${issue.key}`);
  const activity = page.getByTestId("activity-issue");
  await expect(activity.getByRole("heading", { level: 1 })).toContainText(issue.key);
  const wait = activity.getByTestId("activity-issue-wait");
  await expect(wait).toContainText("Waits for an agent to act on alice’s comment");
  const rows = activity.locator("[data-event-id]");
  await expect(rows.first()).toBeVisible();
  await expect(rows.first()).toContainText("alice");
  await expect(rows.first()).toContainText("Keep the old queue for one day.");
  await expect(rows.filter({ hasText: "moved to needs review" })).toHaveCount(1);
  await expect(rows.filter({ hasText: "claimed the issue" })).toHaveCount(1);
  expect(await rows.count()).toBeGreaterThanOrEqual(4);

  await createComment(issue.key, { body: "The old queue is drained." }, agent);
  await expect(rows.first()).toContainText("The old queue is drained.");
  await expect(wait).toContainText("Waits for review");

  const lane = activity.locator(`[data-chart-row="${agent.actor.id}"]`);
  await lane.getByRole("link").first().click();
  const session = page.getByTestId("activity-session");
  await expect(session.getByRole("heading", { level: 1 })).toContainText(issue.key);
  await expect(session.getByRole("link", { name: `← ${issue.key}` })).toBeVisible();
  await page.goBack();
  await expect(activity.getByRole("heading", { level: 1 })).toContainText(issue.key);
  await expect(rows.first()).toContainText("The old queue is drained.");
});
