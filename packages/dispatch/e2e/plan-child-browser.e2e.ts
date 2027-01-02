/** @stack real the Plan card follows a private child through the reader's real steps, close and live-event reads */
import type { IssueSteps } from "@legion/contracts";

import { createIssue, createIssueArtifact, createProject, putStep } from "./api";
import { seedFakeGithub } from "./fake-github-helpers";
import { putPlan } from "./issue-page-m";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { expect, type Response, test } from "./test";
import { asUser } from "./users";

const parentTask = "delegate";
const childTask = "implement-parser";
const cardSelector = `#issue-plan-panel [data-plan-task="${parentTask}"]`;
const repository = "example-org/plan-child";
const head = "a".repeat(40);
const merge = "b".repeat(40);
const check = "parser-production";
const step = {
  generation: 1,
  kind: "step" as const,
  role: "implementer",
  step: 1,
  task: childTask,
};

test.skip(({ browserName }) => browserName !== "chromium", "one Chromium run checks each reader");

async function seedBoundChild() {
  await createProject({ key: "PLAN", name: "Public parent plans" });
  await createProject({ key: "VAULT", name: "Private implementations" });
  await seedFakeGithub({
    [repository]: {
      commits: [head, merge],
      contents: "read",
      default_branch: "main",
      installation_id: 101,
      pull_requests: "read",
    },
  });
  const parent = await createIssue({ project: "PLAN", title: "Ship the parser" });
  const child = await createIssue({
    parent: parent.key,
    project: "VAULT",
    repo: repository,
    title: "Implement the parser",
  });
  const { artifact } = await createIssueArtifact(parent.key, {
    content: `:::plan_task{#${parentTask} issue="dispatch://${child.key}"}\nDelegate the parser implementation.\n:::\n`,
    name: "plan.md",
  });
  await putPlan(
    parent.key,
    [{ child_issue: child.key, id: parentTask, needs: [], steps: ["implementer"] }],
    artifact.id
  );
  const childPlan = await createIssueArtifact(child.key, {
    content: `:::plan_task{#${childTask}}\nImplement the parser.\n:::\n`,
    name: "plan.md",
  });
  await putPlan(
    child.key,
    [{ id: childTask, needs: [], steps: ["implementer"] }],
    childPlan.artifact.id
  );
  const failed = crypto.randomUUID();
  const passed = crypto.randomUUID();
  const now = Date.now();
  const earlier = (minutes: number) => new Date(now - minutes * 60_000).toISOString();
  await putStep(child.key, failed, {
    ...step,
    ended_at: earlier(3),
    result: "failed",
    started_at: earlier(4),
  });
  await putStep(child.key, passed, {
    ...step,
    ended_at: earlier(1),
    result: "passed",
    started_at: earlier(2),
  });
  await createIssueArtifact(child.key, {
    content: `:::check{#${check} when="after_merge"}\nProduction serves the parser at the merged commit.\n:::\n`,
    name: "verification.md",
  });
  await sql(
    "update projects set owner = 'alice', visibility = 'private', gated_steps = '{}' where key = 'VAULT'",
    `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
     values (${sqlLiteral(repository)}, 'main', ${sqlLiteral(merge)}, '{}', now())`,
    `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key,
        event_at, checked_at, merged_at, merge_commit_sha, attribution_rule, attribution_complete,
        pull_repository_id, pull_request_id, verified_head_repository, verified_repository_head_sha,
        verified_repository_event_at, verified_repository_pull_repository_id, verified_repository_pull_request_id)
     select ${sqlLiteral(repository)}, 1, ${sqlLiteral(head)}, 'parser', 'main', 'merged',
        ${sqlLiteral(child.key)}, now(), now(), now(), ${sqlLiteral(merge)}, 22, true,
        repository_id, 101, ${sqlLiteral(repository)}, ${sqlLiteral(head)}, now(), repository_id, 101
     from project_repository_ids where project = 'VAULT' and repo = ${sqlLiteral(repository)}`
  );
  const recordedMerge = await sql(
    `select number from pull_request_heads where issue_key = ${sqlLiteral(child.key)}`
  );
  expect(recordedMerge, "the fixture recorded the child's merge").toBe("1");
  return { child: child.key, failed, parent: parent.key, passed };
}

function getResponse(path: string) {
  return (response: Response) =>
    response.request().method() === "GET" && new URL(response.url()).pathname === path;
}

test("Case A: Alice sees the bound child's attempts and pending verification", async ({
  page,
}, testInfo) => {
  const { child, failed, parent, passed } = await seedBoundChild();
  let liveReady = false;
  page.on("websocket", (socket) => {
    if (new URL(socket.url()).pathname !== "/ws/live") return;
    socket.on("framereceived", ({ payload }) => {
      const event: unknown = JSON.parse(String(payload));
      if (event && typeof event === "object" && "type" in event && event.type === "events_start") {
        liveReady = true;
      }
    });
  });
  await page.goto(`/issues/${parent}/plan`);
  const card = page.locator(cardSelector);
  const disclosure = card.getByRole("button", { name: "Steps and runs" });
  const childLink = card.locator(`a[href^="/issues/${child}"]`);
  const childSection = card.locator(
    `section[data-testid="plan-task-child"][data-plan-child="${child}"]`
  );
  const rows = childSection
    .getByRole("table", { name: `Steps of task ${childTask}` })
    .locator("tbody tr");

  await test.step("A1 Closed card links exactly once to the child", async () => {
    await expect(childLink, "A1 the closed card has exactly one link to the child").toHaveCount(1);
    await expect(
      card.getByTestId("plan-task-child-link").locator(`a[href="/issues/${child}"]`)
    ).toHaveText(child);
    await expect(disclosure).toHaveAttribute("aria-expanded", "false");
    await expect(childSection).toHaveCount(0);
    await page.screenshot({ fullPage: true, path: testInfo.outputPath("alice-closed.png") });
  });

  const closeRead = page.waitForResponse(getResponse(`/api/v2/issues/${child}/close`));
  await test.step("A2 Open card shows the failed attempt and its replacement in order", async () => {
    await disclosure.click();
    await expect(childSection).toBeVisible();
    await expect(rows, "A2 two attempts are listed for the child task").toHaveCount(2);
    await expect(rows.nth(0)).toHaveAttribute("data-step-run", failed);
    await expect(rows.nth(0).getByRole("cell", { exact: true, name: "failed" })).toBeVisible();
    await expect(rows.nth(1)).toHaveAttribute("data-step-run", passed);
    await expect(rows.nth(1).getByRole("cell", { exact: true, name: "passed" })).toBeVisible();
    await expect(card.locator("tr[data-step-run]")).toHaveCount(2);
    await expect(card.getByRole("table", { name: `Steps of task ${parentTask}` })).toHaveCount(0);
    await expect(childLink).toHaveCount(1);
    await page.screenshot({ fullPage: true, path: testInfo.outputPath("alice-open.png") });
  });

  await test.step("A3 Close read and card distinguish delivery from pending verification", async () => {
    const response = await closeRead;
    expect(response.ok()).toBe(true);
    expect(await response.json()).toMatchObject({
      blockers: [{ count: 1, keys: [check], rule: "CLOSE_CHECK_PENDING" }],
      state: "open",
    });
    const state = childSection.getByTestId("plan-task-child-state");
    await expect(state).toHaveText("Delivered, pending verification");
    await expect(state).toHaveAttribute("data-plan-child-state", "pending-verification");
    await expect(
      childSection.getByRole("list", { name: `What the close of ${child} waits on` })
    ).toContainText(`Pending verification: ${check}`);
  });

  await test.step("A4 A third attempt arrives without any main-frame navigation", async () => {
    await expect.poll(() => liveReady).toBe(true);
    let navigations = 0;
    page.on("framenavigated", (frame) => {
      if (frame === page.mainFrame()) navigations += 1;
    });
    const running = crypto.randomUUID();
    await putStep(child, running, { ...step, started_at: new Date().toISOString() });
    await expect(rows).toHaveCount(3, { timeout: 15_000 });
    await expect(rows.nth(2)).toHaveAttribute("data-step-run", running);
    await expect(rows.nth(2).getByRole("cell", { exact: true, name: "running" })).toBeVisible();
    await page.screenshot({ fullPage: true, path: testInfo.outputPath("alice-live.png") });
    expect(navigations).toBe(0);
  });
});

test("Case B: Bob sees no link, attempts or child issue in the parent Plan", async ({
  browser,
}, testInfo) => {
  const { child, parent } = await seedBoundChild();
  const reader = await asUser(browser, "bob");
  try {
    const page = await reader.newPage();
    const stepsRead = page.waitForResponse(getResponse(`/api/v1/issues/${parent}/steps`));
    await page.goto(`/issues/${parent}/plan`);
    const card = page.locator(cardSelector);
    const disclosure = card.getByRole("button", { name: "Steps and runs" });
    const noChild = async () => {
      await expect(
        card.locator(`a[href^="/issues/${child}"]`),
        "B the card has no link to the private child"
      ).toHaveCount(0);
      await expect(card.locator('section[data-testid="plan-task-child"]')).toHaveCount(0);
      await expect(card).not.toContainText(child);
      await expect(card.locator("tr[data-step-run]")).toHaveCount(0);
    };
    await test.step("B1 Closed card hides the private child", async () => {
      await expect(disclosure).toHaveAttribute("aria-expanded", "false");
      await noChild();
    });
    await test.step("B2 Open card and its steps response hide the private child", async () => {
      await disclosure.click();
      await expect(disclosure).toHaveAttribute("aria-expanded", "true");
      const response = await stepsRead;
      expect(response.ok()).toBe(true);
      const { tasks }: IssueSteps = await response.json();
      const bound = tasks.find(({ task }) => task === parentTask);
      expect(bound).toBeDefined();
      expect(bound).not.toHaveProperty("child_issue");
      await expect(
        card.getByRole("list", { name: `Planned steps of task ${parentTask}` })
      ).toBeVisible();
      await noChild();
      await page.screenshot({ fullPage: true, path: testInfo.outputPath("bob-open.png") });
    });
  } finally {
    await reader.close();
  }
});
