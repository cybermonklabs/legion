/** @stack real the installed Dispatch serves the goal, check-ins and workflow snapshots */
import type { PlanItem, PlanItems } from "../web/src/api/plan-items";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import { proof } from "./acceptance/broker-session";
import { setLiveSessions } from "./agents";
import {
  baseUrl,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
  patchIssue,
  putIssueRoleHolders,
  userHeaders,
} from "./api";
import { fakeBrokerToken, jwkThumbprint } from "./fake-broker-token";
import { usesFakeBroker } from "./harness-broker";
import { planDocument, planTaskText, specDocument } from "./issue-layout-seed-text";
import { expectIssuePageDrawn } from "./issue-page-g";
import { withIssuePage } from "./issue-page-option";
import { sessionIds } from "./session-ids";
import { expect, test } from "./test";
import { assertPageFits } from "./unclipped";

const PROJECT = "GOAL";
const FIRST = sessionIds.planner;
const NEXT = sessionIds.reviewer;

async function brokerCaller(session: string, scope: string) {
  const { privateKey } = await crypto.subtle.generateKey(
    { name: "ECDSA", namedCurve: "P-256" },
    true,
    ["sign", "verify"]
  );
  const key = await crypto.subtle.exportKey("jwk", privateKey);
  const token = fakeBrokerToken({
    active: true,
    client_id: "dispatch-token-exchange",
    exp: Math.floor(Date.now() / 1000) + 3600,
    jkt: await jwkThumbprint(key),
    person: "alice",
    project_scope: "named",
    projects: [PROJECT],
    scope,
    session,
  });
  return async (method: string, path: string, body: object) => {
    const url = new URL(path, baseUrl).href;
    const response = await fetch(url, {
      body: JSON.stringify(body),
      headers: {
        Authorization: `DPoP ${token}`,
        "Content-Type": "application/json",
        DPoP: await proof(key, method, url, token),
        "Idempotency-Key": crypto.randomUUID(),
      },
      method,
    });
    if (!response.ok)
      throw new Error(`${method} ${path}: ${response.status} ${await response.text()}`);
    return response;
  };
}

async function readItems(key: string): Promise<PlanItems> {
  const path = `/api/v2/issues/${key}/items`;
  const response = await fetch(new URL(path, baseUrl), { headers: await userHeaders() });
  if (!response.ok) throw new Error(`${path}: ${response.status} ${await response.text()}`);
  return response.json();
}

function ownerItem(data: PlanItems, block: string): PlanItem & { revision: number } {
  const item = data.items.find(({ block_id }) => block_id === block);
  if (item?.kind !== "owner" || item.revision === undefined) {
    throw new Error(`Fixture has no owner item with a revision for ${block}`);
  }
  return { ...item, revision: item.revision };
}

// SLOW(>=2s): writes a selected plan, run, issue ask, check-ins and task-state snapshots,
// then exercises the browser's live data without reloading.
test("Plan follows recorded task states, check-ins, and accepted work in one open view", async ({
  context,
  page,
}, info) => {
  test.skip(!usesFakeBroker, "this run's Dispatch does not read the fixture broker");
  await createProject({ key: PROJECT, name: "Goal fixture" });
  await setLiveSessions([
    { last_seen: Date.now(), session_id: FIRST, title: "Plan Architect" },
    { last_seen: Date.now(), session_id: NEXT, title: "Review Session" },
  ]);
  await withIssuePage(context, "alice");
  const parent = await createIssue({
    labels: ["legion"],
    project: PROJECT,
    title: "Legion parent",
  });
  const issue = await createIssue({
    parent: parent.key,
    project: PROJECT,
    spec: specDocument({ openQuestion: false, requirements: 3, summary: false }),
    title: "Plan with an attestation and an owner wait",
  });
  const plan = (
    await createIssueArtifact(issue.key, {
      content: planDocument({ issueKey: issue.key, planTasks: 4, requirements: 3 }),
      name: "plan.md",
    })
  ).artifact;
  const daemon = await brokerCaller(`legion-daemon:${PROJECT}`, "legion-status");
  const owner = await brokerCaller(FIRST, "");
  const planId = crypto.randomUUID();
  // The step and plan have separate outbox writes. The run keeps the plan the daemon
  // named even when Dispatch receives the run first.
  const at = new Date().toISOString();
  await daemon("PUT", `/api/v1/issues/${issue.key}/steps/${crypto.randomUUID()}`, {
    ended_at: at,
    generation: 1,
    kind: "step",
    plan_document: { artifact_id: plan.id, version: 1 },
    plan_id: planId,
    result: "passed",
    role: "implementer",
    started_at: at,
    step: 1,
    task: "t1",
    type: "implementation",
  });
  await daemon("PUT", `/api/v1/issues/${issue.key}/plans/${planId}`, {
    artifact_id: plan.id,
    generation: 1,
    source: "owner",
    tasks: [{ id: "t1", needs: [], steps: ["implementer"] }],
    version: 1,
  });
  await editArtifact(plan.id, {
    ops: [{ find: planTaskText(1), op: "replace", with: `${planTaskText(1)} Verify the rollout.` }],
  });
  await daemon("PUT", `/api/v1/issues/${issue.key}/plans/${planId}`, {
    artifact_id: plan.id,
    generation: 1,
    source: "owner",
    tasks: [{ id: "t1", needs: [], steps: ["implementer"] }],
    version: 2,
  });
  const otherPlan = (
    await createIssueArtifact(issue.key, {
      content: ":::plan_task{#t1}\nReview a different plan.\n:::",
      name: "other-plan.md",
    })
  ).artifact;
  await daemon("PUT", `/api/v1/issues/${issue.key}/steps/${crypto.randomUUID()}`, {
    ended_at: at,
    generation: 1,
    kind: "step",
    plan_document: { artifact_id: otherPlan.id, version: 1 },
    plan_id: crypto.randomUUID(),
    result: "failed",
    role: "reviewer",
    started_at: at,
    step: 1,
    task: "t1",
    type: "review",
  });
  await putIssueRoleHolders(issue.key, [{ role: "architect", session: FIRST }]);
  const updateTaskState = (seq: number, state: "passed" | "done") =>
    daemon("PUT", `/api/v2/issues/${issue.key}/task-state-set`, {
      plan_generation: 1,
      seq,
      tasks: [{ state, task_id: "t1" }],
    });
  await updateTaskState(1, "passed");
  const ask = await createAsk(issue.key, {
    question: "Confirm the **rollout window**?",
  });
  const askRef = `dispatch://${issue.key}/ask/${ask.id}`;
  const checkin = (note: string, changes: object[]) =>
    owner("POST", `/api/v2/issues/${issue.key}/plan-updates`, { changes, note });
  const before = await readItems(issue.key);
  expect(before.legion_managed).toBe(true);
  const waiting = ownerItem(before, "t2");
  const done = ownerItem(before, "t3");
  const removed = ownerItem(before, "t4");
  await checkin("Waiting for the rollout window", [
    {
      check_at: new Date(Date.now() + 3600_000).toISOString(),
      holder_session: FIRST,
      item_id: waiting.item_id,
      revision: waiting.revision,
      state: "waiting",
      waits_on: { kind: "ask", ref: askRef },
    },
    {
      evidence_url: `dispatch://${issue.key}`,
      item_id: done.item_id,
      revision: done.revision,
      state: "done",
    },
  ]);
  if (process.env.DISPATCH_S5_NEGATIVE_CONTROL !== "removed") {
    await editArtifact(plan.id, { ops: [{ block: "t4", op: "delete" }] });
  }
  const seeded = await readItems(issue.key);
  expect(seeded.items).toHaveLength(4);
  expect(seeded.items.find(({ item_id }) => item_id === removed.item_id)).toMatchObject({
    state: "open",
  });
  expect(seeded.items.find(({ block_id }) => block_id === "t1")).toMatchObject({
    plan_document: { artifact_id: plan.id, version: 2 },
    plan_id: planId,
    steps: [{ name: "implementer", state: "passed", step: 1 }],
    task_id: "t1",
    task_state: "passed",
  });

  await page.setViewportSize({ width: 390, height: 844 });
  await page.route(new RegExp(`/api/v2/issues/${issue.key}/plan-updates(?:\\?|$)`), (route) => {
    const url = new URL(route.request().url());
    url.searchParams.set("limit", "1");
    return route.continue({ url: url.href });
  });
  await page.goto(`/issues/${issue.key}/steps`);
  const body = page.locator("[data-plan-body]");
  const row = (id: string) => body.locator(`[data-node-id="${plan.slug}#b-${id}"]`);
  await expect(row("t1")).toContainText("Awaiting attestation");
  await expect(row("t2").locator("[data-plan-item-state]")).toHaveText("Waiting");
  await expect(row("t2")).toContainText("Plan Architect");
  const waitLink = row("t2").getByRole("link", {
    exact: true,
    name: "Ask: Confirm the rollout window?",
  });
  await expect(waitLink).toHaveText("Ask: Confirm the rollout window?");
  await expect(waitLink).toHaveAttribute("href", `/issues/${issue.key}/asks/${ask.id}`);
  await expect(row("t3").locator("[data-plan-item-state]")).toHaveText("Done");
  const removedRow = body.getByRole("list", { name: "Items without a plan block" });
  await expect(removedRow).toContainText(planTaskText(4));
  await expect(body.getByText("Removed from plan")).toBeVisible();
  expect(ownerItem(seeded, "t4").removed_at).toEqual(expect.any(String));
  await row("t1").getByRole("button", { name: "Runs of t1 (1)" }).click();
  const planned = row("t1").getByRole("list", { name: "Planned steps of task t1" });
  await expect(planned).toContainText("implementer passed");
  const taskRuns = row("t1").getByRole("table", { name: "Steps of task t1" });
  await expect(taskRuns.getByRole("cell", { name: "Plan version 1" })).toBeVisible();
  await expect(taskRuns.getByRole("cell", { name: "implementer", exact: true })).toBeVisible();
  await expect(taskRuns.getByRole("cell", { name: "reviewer", exact: true })).toHaveCount(0);
  const unmatched = body.getByRole("region", { name: "Runs without a matching plan task" });
  await unmatched.getByRole("button", { name: "Runs of t1 (1)" }).click();
  const unmatchedRuns = unmatched.getByRole("table", { name: "Steps of task t1" });
  await expect(unmatchedRuns.getByRole("cell", { name: "reviewer", exact: true })).toBeVisible();
  await expect(unmatchedRuns.getByRole("cell", { name: "implementer", exact: true })).toHaveCount(
    0
  );
  await assertPageFits(page);

  if (process.env.DISPATCH_S5_NEGATIVE_CONTROL !== "task-state") await updateTaskState(2, "done");
  await expect(row("t1").locator("[data-plan-item-state]")).toHaveText("Done");
  await expect(row("t1")).not.toContainText("Awaiting attestation");
  await body.getByRole("button", { name: "Check-in history" }).click();
  const entries = body.getByRole("list", { name: "Check-in entries" });
  await expect(entries.getByText("Waiting for the rollout window", { exact: true })).toBeVisible();
  const currentWait = ownerItem(seeded, "t2");
  const currentRemoved = ownerItem(seeded, "t4");
  await checkin("Rollout is confirmed; verify the retired task", [
    {
      evidence_url: askRef,
      item_id: currentWait.item_id,
      revision: currentWait.revision,
      state: "done",
    },
    {
      check_at: new Date(Date.now() + 3600_000).toISOString(),
      holder_session: NEXT,
      item_id: currentRemoved.item_id,
      revision: currentRemoved.revision,
      state: "waiting",
      waits_on: { kind: "ask", ref: askRef },
    },
  ]);
  await expect(row("t2").locator("[data-plan-item-state]")).toHaveText("Done");
  await expect(removedRow).toContainText("Review Session");
  await expect(removedRow.locator("[data-plan-item-state]")).toHaveText("Waiting");
  const updated = "Rollout is confirmed; verify the retired task";
  const entry = entries.locator(":scope > li").filter({ hasText: updated });
  await expect(body.locator("p").filter({ hasText: /^Latest check-in:/ })).toHaveText(
    `Latest check-in: ${updated}`
  );
  await expect(entry).toContainText("State: Waiting → Done");
  await expect(entry).toContainText("State: Open → Waiting");
  await expect(entry).toContainText("Review Session");

  const request = await createComment(issue.key, { body: "Please check the rollout links." });
  await owner("POST", `/api/v1/artifacts/${plan.id}/edits`, {
    ops: [
      {
        after: "end",
        markdown: `:::plan_task{#t5}\n${planTaskText(5)}\n:::`,
        op: "insert",
      },
    ],
  });
  const accepted = ownerItem(await readItems(issue.key), "t5");
  await checkin("Accepted the rollout link check", [
    {
      item_id: accepted.item_id,
      requested_by: { link: `dispatch://${issue.key}/comment/${request.id}`, person: "alice" },
      revision: accepted.revision,
    },
  ]);
  await expect(row("t5")).toContainText(planTaskText(5));
  await expect(row("t5").getByRole("link", { name: "Requested by alice" })).toBeVisible();
  const history = body.getByRole("region", { name: "Plan check-ins" });
  const older = history.getByRole("button", { name: "Older check-ins" });
  await expect(entries.getByText("Accepted the rollout link check")).toBeVisible();
  await older.click();
  await expect(entries.getByText(updated)).toBeVisible();
  await older.click();
  await expect(entries.getByText("Waiting for the rollout window", { exact: true })).toBeVisible();
  await expect(older).toHaveCount(0);
  await expect
    .poll(() => history.evaluate((section) => section.contains(document.activeElement)))
    .toBe(true);

  await page.screenshot({ fullPage: true, path: info.outputPath("plan-phone.png") });
  const after = await readItems(issue.key);
  await info.attach("plan-revisions", {
    body: Buffer.from(
      JSON.stringify({
        accepted: ownerItem(after, "t5").revision,
        checkInAfter: after.latest_check_in?.seq,
        checkInBefore: seeded.latest_check_in?.seq,
        itemsBefore: seeded.items.map(({ item_id }) => item_id),
        removed: ownerItem(after, "t4").revision,
        waiting: ownerItem(after, "t2").revision,
      })
    ),
    contentType: "application/json",
  });

  await page.goto(presetPath(issue.key, "conversation"));
  await expectIssuePageDrawn(page);
  await page.getByRole("treeitem").filter({ hasText: "Confirm the rollout window?" }).focus();
  await page.keyboard.press("t");
  await page.keyboard.press("e");
  await expect(page).toHaveURL(new RegExp(`/issues/${issue.key}/plan$`));
  await expect(row("t1")).toContainText("Done");

  // A stored run belongs to the document's task even when Legion no longer runs the issue.
  await patchIssue(parent.key, { labels: [] });
  const manual = await readItems(issue.key);
  expect(manual.legion_managed).toBe(false);
  expect(manual.items.find(({ block_id }) => block_id === "t1")?.kind).toBe("owner");
  await expect(row("t1").locator("[data-plan-item-state]")).toHaveText("Open");
  await row("t1").getByRole("button", { name: "Runs of t1 (1)" }).click();
  await expect(taskRuns.getByRole("cell", { name: "Plan version 1" })).toBeVisible();
  await expect(taskRuns.getByRole("cell", { name: "reviewer", exact: true })).toHaveCount(0);

  await patchIssue(parent.key, { labels: ["legion"] });
  await expect(row("t1").locator("[data-plan-item-state]")).toHaveText("Done");
  await editArtifact(plan.id, { ops: [{ block: "t1", op: "delete" }] });
  const stillRegistered = (await readItems(issue.key)).items.find(
    ({ task_id }) => task_id === "t1"
  );
  expect(stillRegistered?.plan_document).toEqual({ artifact_id: plan.id, version: 2 });
  await expect(row("t1")).toHaveCount(0);
  await removedRow.getByRole("button", { name: "Runs of t1 (1)" }).click();
  await expect(removedRow.getByRole("cell", { name: "Plan version 1" })).toBeVisible();
  await expect(removedRow.getByRole("list", { name: "Planned steps of task t1" })).toContainText(
    "implementer passed"
  );
});

// SLOW(>=2s): waits for the real run and item reads in the opposite order to their delivery.
test("the Steps address hands focus to a default plan when its items read answers", async ({
  context,
  page,
}) => {
  test.skip(!usesFakeBroker, "this run's Dispatch does not read the fixture broker");
  await createProject({ key: PROJECT, name: "Goal fixture" });
  const issue = await createIssue({ labels: ["legion"], project: PROJECT, title: "Default task" });
  const daemon = await brokerCaller(`legion-daemon:${PROJECT}`, "legion-status");
  const planId = crypto.randomUUID();
  await daemon("PUT", `/api/v1/issues/${issue.key}/plans/${planId}`, {
    generation: 1,
    source: "default",
    tasks: [{ id: "default", needs: [], steps: ["implementer"] }],
  });
  await daemon("PUT", `/api/v1/issues/${issue.key}/steps/${crypto.randomUUID()}`, {
    generation: 1,
    kind: "step",
    plan_id: planId,
    role: "implementer",
    started_at: new Date().toISOString(),
    step: 1,
    task: "default",
    type: "implementation",
  });
  expect((await readItems(issue.key)).items).toContainEqual(
    expect.objectContaining({ kind: "legion", plan_id: planId, task_id: "default" })
  );
  const reply = Promise.withResolvers<void>();
  await withIssuePage(context, "alice");
  await page.route(`**/api/v2/issues/${issue.key}/items`, async (route) => {
    await reply.promise;
    await route.continue();
  });
  try {
    await page.goto(`/issues/${issue.key}/steps`);
    const unmatched = page.getByRole("region", { name: "Runs without a matching plan task" });
    await expect(unmatched.getByRole("button", { name: "Runs of default (1)" })).toBeFocused();
    reply.resolve();
    const extra = page.getByRole("list", { name: "Items without a plan block" });
    await expect(extra.getByRole("button", { name: "Runs of default (1)" })).toBeFocused();
    await expect(unmatched).toHaveCount(0);
    await page.keyboard.press("Enter");
    await expect(extra.getByRole("table", { name: "Steps of task default" })).toBeVisible();
  } finally {
    reply.resolve();
  }
});

// SLOW(>=2s): creates a Legion claim and exercises both goal writes through the Plan header.
test("a person restarts and stops a Legion goal without picking a session", async ({
  context,
  page,
}) => {
  await createProject({ key: PROJECT, name: "Goal fixture" });
  await setLiveSessions([{ last_seen: Date.now(), session_id: FIRST, title: "Plan Architect" }]);
  const issue = await createIssue({ labels: ["legion"], project: PROJECT, title: "A Legion goal" });
  await putIssueRoleHolders(issue.key, [{ role: "architect", session: FIRST }]);
  await withIssuePage(context, "alice");
  await page.goto(presetPath(issue.key, "plan"));
  const body = page.locator("[data-plan-body]");
  const path = `/api/v2/issues/${issue.key}/goal`;
  await expect(body.getByText("Goal holder:")).toContainText("Plan Architect");
  const prior = (await readItems(issue.key)).goal;
  expect(prior?.goal_id).toEqual(expect.any(String));
  const stopping = page.waitForRequest(
    (request) => request.method() === "DELETE" && new URL(request.url()).pathname === path
  );
  await body.getByRole("button", { name: "Stop goal" }).click();
  expect(new URL((await stopping).url()).searchParams.get("goal_id")).toBe(prior?.goal_id ?? "");
  const startGoal = body.getByRole("button", { name: "Start goal" });
  await expect(startGoal).toBeFocused();
  await expect(startGoal).toBeEnabled();
  await expect(body.getByRole("button", { name: /^Goal session/ })).toHaveCount(0);
  const starting = page.waitForRequest(
    (request) => request.method() === "PUT" && new URL(request.url()).pathname === path
  );
  await page.keyboard.press("Enter");
  const start = await starting;
  expect(start.postData()).toBeNull();
  expect(await start.headerValue("content-type")).toBeNull();
  await expect(body.getByRole("button", { name: "Stop goal" })).toBeFocused();
  await body.getByRole("button", { name: "Stop goal" }).click();
  await expect(startGoal).toBeFocused();
});

// SLOW(>=2s): opens an empty Plan and makes real person-authenticated goal writes.
test("a person starts, moves and stops a box goal on an empty Plan", async ({ context, page }) => {
  await createProject({ key: PROJECT, name: "Goal fixture" });
  await setLiveSessions([
    { last_seen: Date.now(), session_id: FIRST, title: "Box Worker" },
    { last_seen: Date.now(), session_id: NEXT, title: "Review Session" },
  ]);
  const issue = await createIssue({ project: PROJECT, title: "No plan document" });
  await withIssuePage(context, "alice");
  await page.goto(presetPath(issue.key, "plan"));
  const body = page.locator("[data-plan-body]");
  await expect(body.getByRole("button", { name: "Start goal" })).toHaveAttribute(
    "aria-disabled",
    "true"
  );
  await body.getByRole("button", { name: /^Goal session/ }).click();
  await page.getByRole("option", { name: "Box Worker" }).click();
  const path = `/api/v2/issues/${issue.key}/goal`;
  const starting = page.waitForRequest(
    (request) => request.method() === "PUT" && new URL(request.url()).pathname === path
  );
  await body.getByRole("button", { name: "Start goal" }).click();
  expect((await starting).postDataJSON()).toEqual({ session_id: FIRST });
  await expect(body.getByText("Goal holder:")).toContainText("Box Worker");
  expect((await readItems(issue.key)).goal?.holder.session_id).toBe(FIRST);
  await body.getByRole("button", { name: /^Goal session/ }).click();
  await expect(page.getByRole("option", { name: "Box Worker" })).toHaveCount(0);
  await page.getByRole("option", { name: "Review Session" }).click();
  const moving = page.waitForRequest(
    (request) => request.method() === "PUT" && new URL(request.url()).pathname === path
  );
  await body.getByRole("button", { name: "Move goal" }).click();
  expect((await moving).postDataJSON()).toEqual({ session_id: NEXT });
  await expect(body.getByText("Goal holder:")).toContainText("Review Session");
  expect((await readItems(issue.key)).goal?.holder.session_id).toBe(NEXT);
  await body.getByRole("button", { name: "Stop goal" }).click();
  await expect(body.getByRole("button", { name: "Start goal" })).toBeVisible();
  const stopped = (await readItems(issue.key)).goal;
  expect(stopped === null || Boolean(stopped.ended_at)).toBe(true);
});
