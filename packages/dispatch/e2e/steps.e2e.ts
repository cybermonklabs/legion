/** @stack real the attempt is the server's count of the daemon's writes, and a start written twice
 *  keeps the server's first */
import { readFileSync } from "node:fs";

import type { Response } from "@playwright/test";

import {
  createIssue,
  createIssueArtifact,
  createNamedVersion,
  createProject,
  putStep,
} from "./api";
import { putPlan } from "./issue-page-m";
import { navigateInApp } from "./sends";
import { expect, type Page, test } from "./test";

const runDay = new Date(Date.now() + 86_400_000).toISOString().slice(0, 10);
const at = (time: string) => `${runDay}T${time}:00Z`;
const planCorpus = readFileSync(
  new URL(
    "../../envoy/internal/dispatch/pmdoc/testdata/corpus/requirements-tasks-and-checks.md",
    import.meta.url
  ),
  "utf8"
);
const [paddingTask] = readFileSync(
  new URL(
    "../../envoy/internal/dispatch/pmdoc/testdata/corpus/editor-frames-plan_task.md",
    import.meta.url
  ),
  "utf8"
).split("\n\n", 1);

// SLOW(>=2s): four writes of three runs through the daemon's route, two issues' tabs read, and one
test("Plan opens only the addressed task and lists each run of its steps @phone", async ({
  page,
}, testInfo) => {
  await createProject({ key: "LEG", name: "Legion" });
  const issue = await createIssue({ project: "LEG", title: "Records its steps" });
  const never = await createIssue({ project: "LEG", title: "Never ran in Legion" });
  const { artifact } = await createIssueArtifact(issue.key, {
    name: "plan.md",
    content: planCorpus.replaceAll("CORE-1", issue.key),
  });
  await putPlan(
    issue.key,
    [
      { id: "t1", needs: [], steps: ["implementer"] },
      { id: "t2", needs: ["t1"], steps: ["planner", "implementer", "tester", "reviewer"] },
    ],
    artifact.id
  );
  const identity = (role: string, step: number, type: string) => ({
    agent: `legion-leg-${issue.key.toLowerCase()}-${role}`,
    generation: 1,
    kind: "step" as const,
    role,
    step,
    task: "t2",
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
  await putStep(issue.key, review, { ...reviewer, started_at: at("10:01") });
  await putStep(issue.key, crypto.randomUUID(), { ...implementer, started_at: at("10:31") });

  await page.goto(`/issues/${issue.key}/plan`);
  const plan = page.getByRole("tabpanel", { name: "Plan" });
  const task = plan.locator('[data-plan-task="t2"]');
  const docs = plan.locator('[data-plan-task="t1"]');
  await expect(task).toContainText("Sort the drawn asks by urgency");
  await expect(docs).toContainText("Read the issue's open asks");
  await expect(page.getByRole("tab", { exact: true, name: "Steps" })).toHaveCount(0);
  await expect(task.getByRole("table")).toBeHidden();
  const disclosure = task.getByText("Steps and runs", { exact: true });
  await disclosure.evaluate((element) => element.scrollIntoView({ block: "end" }));
  await disclosure.click();
  await expect(task.getByRole("list", { name: "Planned steps of task t2" })).toContainText(
    "4 reviewer failed"
  );
  const table = task.getByRole("table", { name: "Steps of task t2" });
  const rows = table.locator("tbody tr");
  await expect(rows).toHaveCount(3);
  await expect(rows.first().getByRole("cell").first()).toBeInViewport({ ratio: 1 });
  await expect(rows.nth(0)).toContainText("implementer");
  await expect(rows.nth(0)).toContainText("anthropic/claude-opus-5");
  await expect(rows.nth(1).getByRole("cell").nth(8)).toHaveText("failed, returned to step 2");
  await expect(rows.nth(1).locator("time").first()).toHaveAttribute("datetime", at("10:00"));
  await expect(rows.nth(2).getByRole("cell").nth(5)).toHaveText("2");
  await expect(rows.nth(2).getByRole("cell").nth(8)).toHaveText("running");
  await expect(rows.nth(1).getByRole("cell").nth(9)).toHaveText("openai/gpt-6.1-sol");
  await expect(rows.nth(1).getByRole("cell").nth(10)).toHaveText(
    "openai/gpt-6.1-sol=41(93%),anthropic/claude-opus-5=3(7%)"
  );
  await expect(rows.nth(0).getByRole("cell").nth(9)).toHaveText("—");
  await expect(rows.nth(0).getByRole("cell").nth(10)).toHaveText("unknown");
  await expect(rows.nth(2).getByRole("cell").nth(10)).toHaveText("running");
  const answeredBy = rows.nth(1).getByRole("cell").nth(10);
  await answeredBy.scrollIntoViewIfNeeded();
  await expect(answeredBy).toBeInViewport({ ratio: 1 });
  await page.screenshot({
    fullPage: true,
    path: testInfo.outputPath("plan-task-runs.png"),
  });

  await page.goto(`/issues/${issue.key}/steps?task=t2#b-t2`);
  await expect(page.getByRole("tab", { name: "Plan", selected: true })).toBeVisible();
  await expect(page.getByRole("tab", { exact: true, name: "Steps" })).toHaveCount(0);
  await expect(task.getByRole("table", { name: "Steps of task t2" })).toBeVisible();
  await expect(task.getByText("Steps and runs", { exact: true })).toBeInViewport();
  await expect(docs.locator("details")).not.toHaveAttribute("open", "");
  await expect(page).toHaveURL(/\/plan\?task=t2#b-t2$/);

  const otherRuns = plan.getByText("Other task runs", { exact: true });
  const otherEmpty = plan.getByRole("region", { name: "Other task runs empty state" });
  await otherRuns.click();
  await expect(otherEmpty).toHaveText("No runs for tasks without a Plan card.");
  await expect(task.getByRole("table", { name: "Steps of task t2" })).toBeVisible();

  let historyUnavailable = true;
  await page.route(`**/api/v1/issues/${issue.key}/steps`, (route) =>
    historyUnavailable
      ? route.fulfill({
          status: 503,
          json: { code: "UNAVAILABLE", error: "history unavailable" },
        })
      : route.fallback()
  );
  await page.goto(`/issues/${issue.key}/steps?task=old-task`);
  await expect(page).toHaveURL(/\/plan\?task=old-task$/);
  const failure = plan.getByRole("alert").filter({ hasText: "history unavailable" });
  await expect(failure).toBeVisible();
  historyUnavailable = false;
  await failure.getByRole("button", { name: "Retry" }).click();
  await expect(failure).toHaveCount(0);
  await expect(otherEmpty).toHaveText("No runs for tasks without a Plan card.");

  historyUnavailable = true;
  await page.goto(`/issues/${issue.key}/steps`);
  await expect(failure).toBeVisible();
  historyUnavailable = false;
  await failure.getByRole("button", { name: "Retry" }).click();
  await expect(failure).toHaveCount(0);
  await expect(table).toBeVisible();
  await expect(docs.locator("details")).not.toHaveAttribute("open", "");

  await page.goto(`/issues/${never.key}/steps`);
  await expect(otherEmpty).toHaveText("No runs for tasks without a Plan card.");
});

async function historicalTask(steps = ["reviewer"]) {
  await createProject({ key: "HIST", name: "Historical runs" });
  const issue = await createIssue({ project: "HIST", title: "A task left the current Plan" });
  const { artifact } = await createIssueArtifact(issue.key, {
    name: "plan.md",
    content: planCorpus.replaceAll("CORE-1", issue.key),
  });
  const { artifact: previous } = await createIssueArtifact(issue.key, {
    name: "earlier.md",
    content: planCorpus.replaceAll("CORE-1", issue.key).replaceAll("t1", "old-task"),
  });
  await putPlan(issue.key, [{ id: "old-task", needs: [], steps: ["implementer"] }], previous.id);
  const run = {
    agent: `legion-hist-${issue.key.toLowerCase()}-implementer`,
    kind: "step" as const,
    result: "passed" as const,
    role: "implementer",
    step: 1,
    type: "implementation",
  };
  await putStep(issue.key, crypto.randomUUID(), {
    ...run,
    ended_at: at("09:40"),
    generation: 1,
    started_at: at("09:00"),
    task: "old-task",
  });
  await putPlan(
    issue.key,
    [
      { id: "t1", needs: [], steps: ["implementer"] },
      { id: "t2", needs: ["t1"], steps },
    ],
    artifact.id,
    { generation: 2 }
  );
  return { issue, artifact, run: { ...run, generation: 2 } };
}

async function holdPlanText(page: Page) {
  const text = Promise.withResolvers<void>();
  let reads = 0;
  await page.route("**/api/v1/artifacts/*/text", async (route) => {
    reads += 1;
    await text.promise;
    await route.continue();
  });
  return { reads: () => reads, release: text.resolve };
}

// SLOW(>=2s): The original issue page draws Plan text while its task blocks are still pending.
test("a cold saved Steps link respects scrolling before the task cards load @phone", async ({
  page,
}) => {
  const { issue, artifact } = await historicalTask();
  const blocks = Promise.withResolvers<void>();
  const requested = Promise.withResolvers<void>();
  await page.route(`**/api/v1/artifacts/${artifact.id}/blocks`, async (route) => {
    requested.resolve();
    await blocks.promise;
    await route.continue();
  });
  const plan = page.getByRole("tabpanel", { name: "Plan" });
  const title = page.getByRole("heading", { name: issue.title, exact: true });
  await page.setViewportSize({ width: page.viewportSize()?.width ?? 1280, height: 420 });
  try {
    await page.goto(`/issues/${issue.key}/steps?task=old-task`);
    await requested.promise;
    await expect(plan.getByTestId("plan-loading")).toBeVisible();
    await expect(plan.getByRole("article", { name: "Document" })).toContainText(
      "No answered ask is drawn"
    );
    await page.mouse.move((page.viewportSize()?.width ?? 1280) / 2, 300);
    await page.mouse.wheel(0, 5000);
    await expect(title).not.toBeInViewport();
    await page.mouse.wheel(0, -5000);
    await expect(title).toBeInViewport({ ratio: 1 });
  } finally {
    blocks.resolve();
  }
  const table = plan.getByRole("table", { name: "Steps of task old-task" });
  await expect(table.locator("time").first()).toHaveAttribute("datetime", at("09:00"));
  await expect(title).toBeInViewport({ ratio: 1 });
  await expect(table).not.toBeInViewport();
});

// SLOW(>=2s): Opens both generations of a Plan and waits for the historical document.
test("a saved Steps link opens a historical task instead of the newest run @phone", async ({
  page,
}) => {
  const { issue, run } = await historicalTask();
  const plan = page.getByRole("tabpanel", { name: "Plan" });
  const old = plan.getByRole("table", { name: "Steps of task old-task" });
  const current = plan.getByRole("table", { name: "Steps of task t1" });
  await page.goto(`/issues/${issue.key}/steps`);
  await expect(old).toBeVisible();
  await putStep(issue.key, crypto.randomUUID(), {
    ...run,
    ended_at: at("10:50"),
    started_at: at("10:45"),
    task: "t1",
  });
  await page.goto(`/issues/${issue.key}/steps`);
  await expect(current).toBeVisible();
  await expect(old).toBeHidden();

  const text = await holdPlanText(page);
  try {
    await page.goto(`/issues/${issue.key}/steps?task=old-task`);
    await expect(old).toBeVisible();
    await expect.poll(text.reads).toBeGreaterThan(0);
  } finally {
    text.release();
  }
  await expect(page).toHaveURL(/\/plan\?task=old-task$/);
  await expect(page.getByRole("tab", { name: "Plan", selected: true })).toBeVisible();
  await expect(plan.locator('[data-plan-task="old-task"]')).toHaveCount(0);
  await expect(plan.getByText("Other task runs", { exact: true })).toBeVisible();
  await expect(old).toBeVisible();
  await expect(old.locator("tbody tr")).toHaveCount(1);
  await expect(old.locator("tbody tr")).toContainText("passed");
  await expect(old.locator("time").first()).toHaveAttribute("datetime", at("09:00"));
  const history = plan.locator("details[open]").filter({
    has: page.locator("summary").filter({ hasText: /^Other task runs$/ }),
  });
  const saved = history.getByRole("table", { name: "Steps of task old-task" });
  const editor = plan.getByRole("article", { name: "Document", exact: true });
  await expect(editor).toContainText("No answered ask is drawn");
  await expect(saved.locator("tbody tr").getByRole("cell").first()).toBeInViewport({ ratio: 1 });
  await expect(current).toBeHidden();
  await expect(plan.locator("[data-plan-task] details[open]")).toHaveCount(0);
});

for (const action of ["scrolls away", "goes Back to Plan"]) {
  // SLOW(>=2s): Hold the document until the saved run opens and the reader leaves it.
  test(`a late Plan document keeps the reader's place after the reader ${action} @phone`, async ({
    page,
  }) => {
    const { issue } = await historicalTask();
    const width = page.viewportSize()?.width ?? 1280;
    await page.setViewportSize({ width, height: 480 });
    const plan = page.getByRole("tabpanel", { name: "Plan" });
    const title = page.getByRole("heading", { name: issue.title, exact: true });
    const old = plan.getByRole("table", { name: "Steps of task old-task" });
    const text = await holdPlanText(page);
    try {
      await page.goto(`/issues/${issue.key}/plan`);
      await expect.poll(text.reads).toBeGreaterThan(0);
      await expect(title).toBeInViewport();
      if (action === "goes Back to Plan") {
        // Browser restoration could put the title back after an unwanted scroll.
        await page.evaluate(() => {
          history.scrollRestoration = "manual";
        });
      }
      await navigateInApp(page, `/issues/${issue.key}/plan?task=old-task`);
      await expect(old).toBeInViewport();
      await expect(title).not.toBeInViewport();
      await page.mouse.move(width / 2, 300);
      await page.mouse.wheel(0, -2000);
      await expect(title).toBeInViewport();
      if (action === "goes Back to Plan") {
        await page.goBack();
        await expect(page).toHaveURL(/\/plan$/);
        await expect(old).toBeVisible();
        await expect.soft(title, "Back scrolled to the unaddressed disclosure").toBeInViewport();
      } else {
        await expect(page).toHaveURL(/\/plan\?task=old-task$/);
      }
    } finally {
      text.release();
    }
    const editor = plan.getByRole("article", { name: "Document", exact: true });
    await expect(editor).toContainText("No answered ask is drawn");
    await expect(old).toBeVisible();
    await expect(title, "the late document scrolled away from the title").toBeInViewport();
    await expect(old).not.toBeInViewport();
  });
}

async function delayedSteps(
  page: Page,
  action: "back" | "scroll" | "stay",
  id: "t2" | "old-task" = "t2"
) {
  // Wrap the planned steps so the first row needs the final scroll even on a phone.
  const { issue, run } = await historicalTask(
    action === "stay" ? ["reviewer", "implementer", "tester", "reviewer", "merger"] : undefined
  );
  await putStep(issue.key, crypto.randomUUID(), {
    ...run,
    ended_at: at("10:50"),
    role: "reviewer",
    started_at: at("10:45"),
    task: "t2",
    type: "review",
  });
  const steps = Promise.withResolvers<void>();
  let reads = 0;
  await page.route(`**/api/v1/issues/${issue.key}/steps`, async (route) => {
    reads += 1;
    await steps.promise;
    await route.continue();
  });
  const plan = page.getByRole("tabpanel", { name: "Plan" });
  const address = new RegExp(`/plan\\?task=${id}$`);
  const historical = id === "old-task";
  const label = historical ? "Other task runs" : "Steps and runs";
  const task = historical
    ? plan.locator("details").filter({ has: page.getByText(label, { exact: true }) })
    : plan.locator('[data-plan-task="t2"]');
  const loading = task.getByText("Loading steps…", { exact: true });
  const title = page.getByRole("heading", { name: issue.title, exact: true });
  const edit = page.getByRole("button", { name: "Edit title", exact: true });
  try {
    await page.goto(`/issues/${issue.key}/plan`);
    const editor = plan.getByRole("article", { name: "Document", exact: true });
    await expect(editor).toContainText("No answered ask is drawn");
    await expect(title).toBeInViewport({ ratio: 1 });
    await page.evaluate(() => {
      history.scrollRestoration = "manual";
    });
    await navigateInApp(page, `/issues/${issue.key}/plan?task=${id}`);
    await expect(page).toHaveURL(address);
    await expect.poll(() => reads).toBeGreaterThan(0);
    await expect(loading).toBeVisible();
    await expect(task.getByText(label, { exact: true })).toBeInViewport();
    await expect(title).not.toBeInViewport();
    if (action === "back") {
      await page.goBack();
      await expect(page).toHaveURL(/\/plan$/);
      await expect(loading).toBeVisible();
    }
    if (action !== "stay") {
      await page.mouse.move((page.viewportSize()?.width ?? 1280) / 2, 300);
      await page.mouse.wheel(0, -5000);
      await expect(title).toBeInViewport({ ratio: 1 });
      await edit.focus();
      await page.keyboard.press("Tab");
      await expect(edit).not.toBeFocused();
      await page.keyboard.press("Shift+Tab");
      await expect(edit).toBeFocused();
      await expect(loading).toBeVisible();
    }
  } finally {
    steps.resolve();
  }
  const table = task.getByRole("table", { name: `Steps of task ${id}` });
  await expect(table).toContainText(historical ? "implementer" : "reviewer");
  await expect(table.locator("time").first()).toHaveAttribute(
    "datetime",
    at(historical ? "09:00" : "10:45")
  );
  await expect(page).toHaveURL(action === "back" ? /\/plan$/ : address);
  if (action === "stay") {
    await expect(table.locator("tbody tr").getByRole("cell").first()).toBeInViewport({ ratio: 1 });
    await expect(title).not.toBeInViewport();
    return;
  }
  await expect(edit).toBeFocused();
  await expect(title, "late Steps moved the reader away from the title").toBeInViewport({
    ratio: 1,
  });
  await expect(table).not.toBeInViewport();
}

// SLOW(>=2s): Wait for the Plan document and hold the current task's Steps across browser Back.
test("Back to Plan keeps the title in view when the current task's steps arrive @phone", async ({
  page,
}) => {
  await delayedSteps(page, "back");
});

// SLOW(>=2s): Hold the current task's Steps while the reader scrolls back to the title.
test("Late Steps keep the title in view when the reader scrolls away from t2 @phone", async ({
  page,
}) => {
  await delayedSteps(page, "scroll");
});

// SLOW(>=2s): Load the whole document before revealing the current task's delayed run.
test("Late Steps reveal the first cell when the reader stays on t2 @phone", async ({ page }) => {
  await delayedSteps(page, "stay");
});

for (const action of ["stay", "scroll", "back"] as const) {
  // SLOW(>=2s): The document arrives before the first read of an older task's history.
  test(`Historical Steps arrive after ${action} @phone`, async ({ page }) => {
    await delayedSteps(page, action, "old-task");
  });
}

// SLOW(>=2s): Open a saved Steps address on the preview and read both generations.
test("the preview opens a saved Steps link in Plan @phone", async ({ page }) => {
  const { issue } = await historicalTask();
  await page.goto(`/issues/${issue.key}/steps?issue_page=new&task=old-task`);
  const preview = page.locator("[data-issue-page]");
  await expect(preview.locator("[data-plan-body]")).toBeVisible();
  const saved = preview.getByRole("table", { name: "Steps of task old-task" });
  await expect(saved.locator("time").first()).toHaveAttribute("datetime", at("09:00"));
  await expect(saved.getByRole("cell").first()).toBeInViewport({ ratio: 1 });
  await expect(preview.getByText("Other task runs", { exact: true })).toBeFocused();
  await expect(preview.locator("[data-plan-task] details[open]")).toHaveCount(0);
});

// SLOW(>=2s): Open Conversation, then use real keys to reach the preview's Plan filter.
test("the preview reaches the Plan filter with t e @phone", async ({ page }) => {
  const { issue } = await historicalTask();
  await page.goto(`/issues/${issue.key}/conversation?issue_page=new`);
  const preview = page.locator("[data-issue-page]");
  await expect(preview.getByRole("tree").first()).toBeVisible();
  await page.keyboard.press("t");
  await page.keyboard.press("e");
  await expect(page).toHaveURL(`/issues/${issue.key}/plan?issue_page=new`);
  const first = preview.locator("[data-plan-chart] [data-node-row]").first();
  await expect(first).toBeFocused();
  await expect(first).toBeInViewport();
  await expect(preview.locator('[data-plan-task="t1"]')).toBeVisible();
});

// SLOW(>=2s): The settled Plan remains open and receives focus from an outside control.
test("t e focuses the already open Plan without changing its address @phone", async ({ page }) => {
  const { issue } = await historicalTask();
  const path = `/issues/${issue.key}/plan?issue_page=new#b-t1`;
  await page.goto(path);
  const row = page.locator('[data-plan-chart] [data-node-row][tabindex="0"]');
  await expect(row).toBeFocused();
  const titleControl = page.getByRole("button", { name: "Edit title", exact: true });
  await titleControl.focus();
  await expect(titleControl).toBeFocused();
  await page.keyboard.press("t");
  await page.keyboard.press("e");
  await expect(page).toHaveURL(path);
  await expect(row).toBeFocused();
});

// SLOW(>=2s): Follow a bare link without discarding the previous read from the page cache.
test("a warm bare Steps link selects the fresh run over cached history @phone", async ({
  page,
}) => {
  const { issue, run } = await historicalTask();
  await page.goto(`/issues/${issue.key}/plan?task=old-task`);
  const plan = page.getByRole("tabpanel", { name: "Plan" });
  const old = plan.getByRole("table", { name: "Steps of task old-task" });
  await expect(old).toBeVisible();
  await navigateInApp(page, `/issues/${issue.key}/activity`);
  await expect(plan).toBeHidden();
  await putStep(issue.key, crypto.randomUUID(), {
    ...run,
    ended_at: at("10:50"),
    started_at: at("10:45"),
    task: "t1",
  });
  const read = page.waitForResponse(
    (response) => response.url().endsWith(`/api/v1/issues/${issue.key}/steps`) && response.ok()
  );
  await navigateInApp(page, `/issues/${issue.key}/steps`);
  await read;
  const current = plan.locator('[data-plan-task="t1"]').getByRole("table");
  await expect(current.locator("time").first()).toHaveAttribute("datetime", at("10:45"));
  await expect(current.getByRole("cell").first()).toBeInViewport({ ratio: 1 });
  await expect(old).toBeHidden();
});

// SLOW(>=2s): Read the reused task across three generations and two layouts.
test("a reused task ID keeps the earlier version and separates unrelated runs @phone", async ({
  page,
}) => {
  await createProject({ key: "TURN", name: "Reused tasks" });
  const issue = await createIssue({ project: "TURN", title: "Documents reuse t1" });
  const { artifact } = await createIssueArtifact(issue.key, {
    name: "plan.md",
    content: planCorpus.replaceAll("CORE-1", issue.key),
  });
  const { artifact: previous } = await createIssueArtifact(issue.key, {
    name: "earlier.md",
    content: planCorpus.replaceAll("CORE-1", issue.key),
  });
  const tasks = [{ id: "t1", needs: [], steps: ["implementer"] }];
  const unbound = await recordTurn(issue.key, "t1", "implementer", 1, at("09:00"));
  await putPlan(issue.key, tasks, previous.id, { generation: 2 });
  const unrelated = await recordTurn(issue.key, "t1", "implementer", 2, at("09:30"));
  const currentPlan = { generation: 3, id: crypto.randomUUID() };
  await putPlan(issue.key, tasks, artifact.id, currentPlan);
  const revised = await createNamedVersion(artifact.id, "The revised plan");
  expect(revised.number).toBe(2);
  const earlier = await recordTurn(issue.key, "t1", "implementer", 3);
  await putPlan(issue.key, tasks, artifact.id, { ...currentPlan, version: revised.number });
  const current = await recordTurn(issue.key, "t1", "implementer", 3, at("11:00"));
  const read = page.waitForResponse(`**/api/v1/issues/${issue.key}/steps`);
  await page.goto(`/issues/${issue.key}/steps?task=t1`);
  expect(await (await read).json()).toMatchObject({
    tasks: [
      {
        document: { artifact_id: artifact.id, version: 2 },
        planned: [{ name: "implementer", state: "passed", step: 1 }],
        steps: [
          { generation: 1, id: unbound, plan_document: null },
          {
            generation: 2,
            id: unrelated,
            plan_document: { artifact_id: previous.id, version: 1 },
          },
          { generation: 3, id: earlier, plan_document: { artifact_id: artifact.id, version: 1 } },
          { generation: 3, id: current, plan_document: { artifact_id: artifact.id, version: 2 } },
        ],
        task: "t1",
      },
    ],
  });
  for (const preview of [false, true]) {
    if (preview) await page.goto(`/issues/${issue.key}/steps?task=t1&issue_page=new`);
    const plan = preview
      ? page.locator("[data-issue-page]")
      : page.getByRole("tabpanel", { name: "Plan" });
    const card = plan.locator('[data-plan-task="t1"]');
    await expect(card.locator("tbody tr")).toHaveCount(2);
    await expect(card.getByRole("list", { name: "Planned steps of task t1" })).toContainText(
      "1 implementer passed"
    );
    await expect(card.locator(`[data-step-run="${earlier}"]`)).toContainText("Plan v1");
    const currentRow = card.locator(`[data-step-run="${current}"]`);
    await expect(currentRow).toBeVisible();
    await expect(currentRow).not.toContainText("Plan v2");
    await plan.getByText("Other task runs", { exact: true }).click();
    const separate = plan.locator("details").filter({ hasText: "Other task runs" });
    await expect(separate.locator("tbody tr")).toHaveCount(2);
    const unboundRow = separate.locator(`[data-step-run="${unbound}"]`);
    await expect(unboundRow).toBeVisible();
    await expect(unboundRow).not.toContainText(/Plan v\d+/);
    const unrelatedRow = separate.locator(`[data-step-run="${unrelated}"]`);
    await expect(unrelatedRow).toBeVisible();
    await expect(unrelatedRow).toContainText("Plan v1");
  }
});

async function recordTurn(
  key: string,
  task: string,
  role: string,
  generation = 1,
  started = new Date().toISOString()
) {
  const id = crypto.randomUUID();
  await putStep(key, id, {
    agent: `legion-turn-${key.toLowerCase()}-${role}`,
    ended_at: started,
    generation,
    kind: "step",
    result: "passed",
    role,
    started_at: started,
    step: 1,
    task,
    type: role === "planner" ? "planning" : "implementation",
  });
  return id;
}

// SLOW(>=2s): Return to a mounted Plan after a new run while holding its next Steps read.
test("a warm named Steps link chooses from the new answer @phone", async ({ page }) => {
  const { issue, artifact } = await historicalTask();
  const tasks = [{ id: "t1", needs: [], steps: ["implementer"] }];
  const { artifact: previous } = await createIssueArtifact(issue.key, {
    name: "previous.md",
    content: planCorpus.replaceAll("CORE-1", issue.key),
  });
  await putPlan(issue.key, tasks, previous.id, { generation: 3 });
  const older = await recordTurn(issue.key, "t1", "implementer", 3, at("10:00"));
  await putPlan(issue.key, tasks, artifact.id, { generation: 4 });
  const endpoint = `**/api/v1/issues/${issue.key}/steps`;
  const plan = page.getByRole("tabpanel", { name: "Plan" });
  const history = plan.locator("details").filter({ hasText: "Other task runs" });
  const card = plan.locator('[data-plan-task="t1"]');
  type StepsAnswer = { tasks?: { task: string; steps: unknown[] }[] };
  const previousRead = Promise.withResolvers<StepsAnswer>();
  const releasePrevious = Promise.withResolvers<void>();
  const currentRead = Promise.withResolvers<void>();
  const releaseCurrent = Promise.withResolvers<void>();
  let hold = false;
  let captured = false;
  await page.route(endpoint, async (route) => {
    if (!hold) {
      await route.continue();
    } else if (!captured) {
      captured = true;
      const response = await route.fetch();
      previousRead.resolve((await response.json()) as StepsAnswer);
      await releasePrevious.promise;
      await route.fulfill({ response });
    } else {
      currentRead.resolve();
      await releaseCurrent.promise;
      await route.continue();
    }
  });
  let current: string;
  let answer: Promise<Response>;
  try {
    await page.goto(`/issues/${issue.key}/plan?task=t1`);
    await expect(history.locator(`[data-step-run="${older}"]`)).toBeVisible();
    hold = true;
    const stale = await previousRead.promise;
    expect(stale.tasks?.find(({ task }) => task === "t1")?.steps).toMatchObject([
      { generation: 3, id: older, plan_document: { artifact_id: previous.id } },
    ]);
    await navigateInApp(page, `/issues/${issue.key}/activity`);
    await expect(plan).toBeHidden();
    current = await recordTurn(issue.key, "t1", "implementer", 4, at("10:30"));
    answer = page.waitForResponse(
      async (response) =>
        response.url().endsWith(`/issues/${issue.key}/steps`) &&
        (await response.text()).includes(current)
    );
    await navigateInApp(page, `/issues/${issue.key}/plan?task=t1`);
    await expect(plan).toBeVisible();
    releasePrevious.resolve();
    await currentRead.promise;
    await expect(history).not.toHaveAttribute("open", "");
  } finally {
    releasePrevious.resolve();
    releaseCurrent.resolve();
  }
  const fresh = (await (await answer).json()) as StepsAnswer;
  expect(fresh.tasks?.find(({ task }) => task === "t1")?.steps).toMatchObject([
    { generation: 3, id: older, plan_document: { artifact_id: previous.id } },
    { generation: 4, id: current, plan_document: { artifact_id: artifact.id } },
  ]);
  await expect(card.locator(`[data-step-run="${current}"]`)).toBeVisible();
  await expect(history).not.toHaveAttribute("open", "");
});

for (const layout of ["original", "preview"]) {
  const preview = layout === "preview";
  const suffix = preview ? "&issue_page=new" : "";

  // SLOW(>=2s): Read the actual default workflow before opening its planned roles.
  test(`a default run stays separate from the planned roles in ${layout} @phone`, async ({
    page,
  }) => {
    await createProject({ key: "TURN", name: "Default plan" });
    const issue = await createIssue({ project: "TURN", title: "Default task" });
    await createIssueArtifact(issue.key, {
      name: "plan.md",
      content: planCorpus.replaceAll("CORE-1", issue.key).replaceAll("t1", "default"),
    });
    const steps = ["planner", "implementer", "tester", "reviewer", "acceptance:owner"];
    await putPlan(issue.key, [{ id: "default", needs: [], steps }], null);
    const run = await recordTurn(issue.key, "default", "planner");
    const read = page.waitForResponse(`**/api/v1/issues/${issue.key}/steps`);
    await page.goto(`/issues/${issue.key}/steps?task=default${suffix}`);
    expect(await (await read).json()).toMatchObject({
      tasks: [
        {
          document: null,
          planned: expect.arrayContaining([{ name: "planner", state: "passed", step: 1 }]),
          steps: [{ id: run, plan_document: null }],
          task: "default",
        },
      ],
    });
    const other = page.locator("details").filter({ hasText: "Other task runs" });
    await expect(other.locator(`[data-step-run="${run}"]`)).toBeVisible();
    const card = page.locator('[data-plan-task="default"]');
    await expect(card.locator("details[open]")).toHaveCount(0);
    await card.getByText("Steps and runs", { exact: true }).click();
    const roles = card.getByRole("list", { name: "Planned steps of task default" });
    await expect(roles.getByRole("listitem")).toHaveCount(steps.length);
    await expect(roles).not.toContainText("planner passed");
    await expect(roles).toContainText("planner");
    await expect(roles.getByRole("listitem").first()).toHaveText("1 planner");
    await expect(card.getByRole("table")).toHaveCount(0);
    await expect(card).not.toContainText("No step of task default has run yet");
  });

  for (const change of ["held", "background"]) {
    // SLOW(>=2s): Catch-up reads after the reader has scrolled away from a reused task ID.
    test(`a ${change} Steps answer keeps the reader's place in ${layout} @phone`, async ({
      page,
    }) => {
      await createProject({ key: "TURN", name: "Changed document" });
      const issue = await createIssue({ project: "TURN", title: "Two documents reuse a task" });
      const padding = Array.from({ length: 8 }, (_, i) =>
        paddingTask.replace("t-frames", `prior-${i}`)
      ).join("\n\n");
      const { artifact } = await createIssueArtifact(issue.key, {
        name: "plan.md",
        content: `${padding}\n\n${planCorpus.replaceAll("CORE-1", issue.key)}`,
      });
      const tasks = [{ id: "t1", needs: [], steps: ["implementer"] }];
      const { artifact: previous } = await createIssueArtifact(issue.key, {
        name: "earlier.md",
        content: planCorpus.replaceAll("CORE-1", issue.key),
      });
      await putPlan(issue.key, tasks, previous.id);
      const old = await recordTurn(issue.key, "t1", "implementer", 1, at("09:00"));
      await putPlan(issue.key, tasks, artifact.id, { generation: 2 });
      const endpoint = `**/api/v1/issues/${issue.key}/steps`;
      const held = Promise.withResolvers<void>();
      const requested = Promise.withResolvers<void>();
      await page.route(endpoint, async (route) => {
        requested.resolve();
        if (change === "held") await held.promise;
        await route.continue();
      });
      const card = page.locator('[data-plan-task="t1"]');
      const other = page.locator("details").filter({ hasText: "Other task runs" });
      const row = other.locator(`[data-step-run="${old}"]`);
      const title = page.getByRole("heading", { name: issue.title, exact: true });
      const answer = page.waitForResponse(endpoint);
      await page.setViewportSize({ width: page.viewportSize()?.width ?? 1280, height: 420 });
      try {
        const path = `/issues/${issue.key}/plan?task=t1${suffix}`;
        if (preview) {
          await page.goto(path);
        } else {
          await page.goto(`/issues/${issue.key}/plan`);
          const editor = page.getByRole("article", { name: "Document", exact: true });
          await expect(editor).toContainText("No answered ask is drawn");
          await navigateInApp(page, path);
        }
        await requested.promise;
        if (change === "held") {
          await expect(card.getByText("Loading steps…")).toBeVisible();
        } else {
          await expect(row).toBeVisible();
        }
        if (preview) {
          await expect.poll(() => page.evaluate(() => window.scrollY)).toBeGreaterThan(0);
        } else {
          await expect(title).not.toBeInViewport();
        }
        await page.mouse.move((page.viewportSize()?.width ?? 1280) / 2, 300);
        await page.mouse.wheel(0, -5000);
        await expect(title).toBeInViewport({ ratio: 1 });
        if (preview) await expect.poll(() => page.evaluate(() => window.scrollY)).toBe(0);
      } finally {
        held.resolve();
      }
      const document = { artifact_id: artifact.id, version: 1 };
      const oldTurn = { id: old, plan_document: { artifact_id: previous.id, version: 1 } };
      expect(await (await answer).json()).toMatchObject({
        tasks: [
          {
            document,
            planned: [{ name: "implementer", state: "not started", step: 1 }],
            steps: [oldTurn],
            task: "t1",
          },
        ],
      });
      await expect(row).toBeVisible();
      if (change === "background") {
        const current = await recordTurn(issue.key, "t1", "implementer", 2, at("10:00"));
        const fresh = await page.waitForResponse(async (response) => {
          if (!response.url().endsWith(`/api/v1/issues/${issue.key}/steps`)) return false;
          return (await response.text()).includes(current);
        });
        expect(await fresh.json()).toMatchObject({
          tasks: [
            {
              document,
              planned: [{ name: "implementer", state: "passed", step: 1 }],
              steps: [oldTurn, { id: current, plan_document: document }],
            },
          ],
        });
        await expect(other.getByRole("list")).toHaveCount(0);
        await expect(row).toBeVisible();
      }
      await expect(title).toBeInViewport({ ratio: 1 });
      if (preview) await expect.poll(() => page.evaluate(() => window.scrollY)).toBe(0);
      await expect(card.locator("details[open]")).toHaveCount(0);
      await expect(row).not.toBeInViewport();
      if (change === "background") {
        await card.getByText("Steps and runs", { exact: true }).click();
        await expect(card.getByRole("table")).toBeVisible();
        await expect(card.getByRole("list", { name: "Planned steps of task t1" })).toContainText(
          "1 implementer passed"
        );
        await expect(row).toBeVisible();
      }
    });
  }
}

for (const task of ["", "&task=old-task"]) {
  // SLOW(>=2s): Refuse the saved preview read until its single Retry control is pressed.
  test(`the preview shows one Retry for a failed Steps link ${task} @phone`, async ({ page }) => {
    const { issue } = await historicalTask();
    let refuse = true;
    await page.route(`**/api/v1/issues/${issue.key}/steps`, (route) =>
      refuse
        ? route.fulfill({ status: 503, json: { code: "UNAVAILABLE", error: "history down" } })
        : route.continue()
    );
    await page.goto(`/issues/${issue.key}/steps?issue_page=new${task}`);
    const plan = page.locator("[data-plan-body]");
    const retry = plan.getByRole("button", { name: "Retry", exact: true });
    await expect(plan.locator('[data-plan-unreadable="steps"]')).toBeVisible();
    await expect(retry).toHaveCount(1);
    refuse = false;
    await retry.click();
    await expect(retry).toHaveCount(0);
    await expect(plan.getByRole("table", { name: "Steps of task old-task" })).toBeVisible();
  });
}

// SLOW(>=2s): Refuse a catch-up after a good response, then let the single Retry refresh it.
test("the preview keeps its runs and offers one Retry when a later read fails @phone", async ({
  page,
}) => {
  const { issue } = await historicalTask();
  const endpoint = `**/api/v1/issues/${issue.key}/steps`;
  let refuse = false;
  await page.clock.install();
  await page.route(endpoint, (route) =>
    refuse
      ? route.fulfill({ status: 503, json: { code: "UNAVAILABLE", error: "history down" } })
      : route.continue()
  );
  await page.goto(`/issues/${issue.key}/plan?task=old-task&issue_page=new`);
  const plan = page.locator("[data-issue-page]");
  const saved = plan.getByRole("table", { name: "Steps of task old-task" });
  await expect(saved).toBeVisible();
  const refused = page.waitForResponse(
    (response) => response.url().endsWith(`/issues/${issue.key}/steps`) && response.status() === 503
  );
  refuse = true;
  await page.clock.pauseAt((await page.evaluate(() => Date.now())) + 500);
  await page.clock.runFor(2_500);
  await refused;
  await page.clock.runFor(16);
  const retry = plan.getByRole("button", { name: "Retry", exact: true });
  await expect(retry).toHaveCount(1);
  await expect(saved).toBeVisible();
  const current = await recordTurn(issue.key, "t1", "implementer", 2, at("10:00"));
  const replay = page.waitForResponse(
    async (response) =>
      response.url().endsWith(`/issues/${issue.key}/steps`) &&
      (await response.text()).includes(current)
  );
  refuse = false;
  await retry.click({ force: true });
  await replay;
  await page.clock.resume();
  await expect(retry).toHaveCount(0);
  await expect(saved).toBeVisible();
  await plan.locator('[data-plan-task="t1"]').getByText("Steps and runs").click();
  await expect(plan.locator(`[data-step-run="${current}"]`)).toBeVisible();
});
