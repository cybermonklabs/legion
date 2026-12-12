import type { components } from "@legion/contracts/dispatch-api";
import { expect, type Locator, type Page, type Route } from "@playwright/test";
import { outlineKind } from "../../web/src/features/issue-page/outline/node-kind-tables";
import { CONTROL_LABELS } from "../../web/src/features/issue-page/page-words";
import { createIssueArtifact, dashboardOrigin, putStep } from "../api";
import { TASK_COUNT } from "../fixtures/redesign/task-graph";
import { settledValue } from "../settled";
import { loadOutlinePages } from "./outline-reads";
import {
  assertUniqueRendererIds,
  holdRequest,
  legacyBaseRenderer,
  nodeRow,
  openView,
  press,
  readOutlineWindows,
  recordInput,
  rendererNodeId,
  requireCapability,
  root,
  row,
  wholeText,
  words,
} from "./page";
import {
  type ExpectedTask,
  PendingCapability,
  type Scenario,
  type ScenarioCase,
  type ScenarioFixture,
  type ScenarioSource,
} from "./scenario-types";

const ACCEPTED_SIZES = [
  { minutes: 45, value: "45m" },
  { minutes: 120, value: "2h" },
  { minutes: 90, value: "1h30m" },
  { minutes: 1, value: "1m" },
  { minutes: 10_000, value: "10000m" },
  { minutes: 10_000, value: "166h40m" },
] as const;

const REFUSED_SIZES = ["2d", "0m", "-1m", "10001m"] as const;
const INVALID_STORED_SIZES = ["1h30", "2d"] as const;
const NO_STORED_FORM_PRODUCER = "no stored-form producer at this provider";

const PROSE_ESTIMATE = "Estimated 2h.";

/** A provider that serves no `view=plan` refuses the current frontend's Plan read with this exact
 *  answer: its `/api/v2` query decoder names the views it takes in the top-level `error`. */
const PLAN_VIEW_REFUSED = {
  status: 400,
  code: "INVALID_QUERY",
  error: 'view takes conversation, graph, spec, verification, decisions; "plan" is none of them',
} as const;
const SERVING_HEAD = /^[0-9a-f]{40}$/;

/** The display-tree header the current frontend's client sends on every read
 *  (`DispatchApiClient#answered`, `web/src/api/client.ts`). That client also names its loaded entry
 *  chunk in `Dispatch-Web-Build`, which Dispatch only writes on the request's access-log line; this
 *  read runs before any page loads and has no build of its own to name, so it sends none. */
const PLAN_READ_HEADERS = { "Dispatch-Trees": "1" } as const;

/** The edit route wraps an undeclared attribute in `with` as INVALID_OP, before its generic
 *  INVALID_MARKDOWN branch. Only this complete, source-traced refusal identifies absent size. */
const SIZE_UNDECLARED = {
  status: 400,
  code: "INVALID_OP",
  error:
    'operation 0: invalid document operation field "with": markdown is not a Proof document: ' +
    'outside Proof schema: typed block "plan_task" does not declare attribute "size"',
} as const;

const SIZE_PROBE_WORDS = "Synthetic size probe task.";

function planData(fixture: ScenarioFixture) {
  if (fixture.plan === undefined) {
    throw new Error("plan fixture must supply tasks, chain, cycle, descendant and overtaken");
  }
  return fixture.plan;
}

function planTaskLookup(tasks: readonly ExpectedTask[]) {
  const byId = new Map(tasks.map((task) => [task.id, task]));
  return (id: string) => {
    const task = byId.get(id);
    if (task === undefined) throw new Error(`Plan fixture has no task metadata for ${id}`);
    return task;
  };
}

function stepRow(page: Page, task: Pick<ExpectedTask, "id" | "slug" | "block" | "issue">) {
  const id = rendererNodeId(task);
  return root(page)
    .locator(
      `[data-plan-step][data-node-id=${JSON.stringify(id)}], ` +
        `[data-node-row][data-node-id=${JSON.stringify(id)}]`
    )
    .filter({ hasText: new RegExp(`${task.block.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}|\\S`) });
}

/** The pinned base's task-owned chart row has one planned-position `[data-plan-bar]`, whose
 *  value is the task's id (`PlanFilterBody.tsx`'s `BarRow`), and no actual bar marker. */
function plannedBar(container: Locator): Locator {
  return container.locator(
    legacyBaseRenderer ? "[data-plan-bar]" : '[data-plan-bar="planned"], [data-gantt-bar="planned"]'
  );
}

function actualBar(container: Locator): Locator {
  return container.locator('[data-plan-bar="actual"], [data-gantt-bar="actual"]');
}

async function orderedTaskIds(page: Page): Promise<string[]> {
  return root(page)
    .locator("[data-plan-step], [data-node-row][data-node-type='plan_task'], [data-plan-bar-row]")
    .evaluateAll((elements) =>
      elements
        .map(
          (element) =>
            element.getAttribute("data-node-id") ?? element.getAttribute("data-task-id") ?? ""
        )
        .filter((id) => id !== "")
    );
}

function parsedJson(text: string): unknown {
  try {
    return JSON.parse(text);
  } catch {
    return undefined;
  }
}

/** `/healthz.commit` identifies the serving build. Its `schema_version` is the store migration,
 *  not the block schema version served by `/api/v1/schema/blocks`. */
export async function servingHead(page: Page, what: string): Promise<string> {
  const health = await page.request.get("/healthz");
  const healthBody = await health.text();
  const served = health.ok() ? parsedJson(healthBody) : undefined;
  const head =
    typeof served === "object" && served !== null ? Reflect.get(served, "commit") : undefined;
  if (typeof head !== "string" || !SERVING_HEAD.test(head)) {
    throw new Error(
      `${what} has no valid serving head: GET /healthz ${health.status()} ${healthBody}`
    );
  }
  return head;
}

/** Sends the current frontend's own Plan read (`canonicalOutlinePath`,
 *  `web/src/features/issue-page/outline/outline-client.ts`) and holds the case pending on
 *  capability row 1 only when the provider answers with exactly `PLAN_VIEW_REFUSED`, recorded with
 *  the head that provider serves. Any other answer, a 200 among them, goes on to the case's own
 *  assertions. The pinned base reads Plan another way, so it sends no such read. */
export async function requirePlanView(
  page: Page,
  source: ScenarioSource,
  fixture: ScenarioFixture
): Promise<void> {
  if (legacyBaseRenderer) return;
  const path = `/api/v2/issues/${encodeURIComponent(fixture.key)}/tree?view=plan&frame=1`;
  const answer = await page.request.get(path, { headers: PLAN_READ_HEADERS });
  const status = answer.status();
  if (status !== PLAN_VIEW_REFUSED.status) return;
  const body = await answer.text();
  const refusal = parsedJson(body);
  if (
    typeof refusal !== "object" ||
    refusal === null ||
    Reflect.get(refusal, "code") !== PLAN_VIEW_REFUSED.code ||
    Reflect.get(refusal, "error") !== PLAN_VIEW_REFUSED.error
  ) {
    return;
  }
  const head = await servingHead(page, "Plan view refusal");
  await source.record("capability-1-plan-view", {
    head,
    request: { method: "GET", path, headers: PLAN_READ_HEADERS },
    answer: { status, body },
  });
  throw new PendingCapability(1);
}

/** The edit route matches rendered words, not directive markup. Replace the complete same-id
 *  block with its original attributes and words, adding size to the original size-less opening. */
function sizeWrite(markdown: string, task: Pick<ExpectedTask, "block" | "words">, size: string) {
  const prefix = `:::plan_task{#${task.block}`;
  const openings = markdown
    .split("\n")
    .filter((line) => line === `${prefix}}` || line.startsWith(`${prefix} `));
  expect(openings, `task ${task.block} has one stored opening`).toHaveLength(1);
  const opening = openings[0];
  if (opening === undefined || !opening.endsWith("}")) {
    throw new Error(`task ${task.block} has no complete stored opening`);
  }
  expect(opening, "the original task has no size attribute").not.toMatch(/\bsize\s*=/);
  return {
    find: task.words,
    op: "replace",
    with: `${opening.slice(0, -1)} size="${size}"}\n${task.words}\n:::`,
  };
}

/** Probe a separate real document so acceptance cannot change the case's target task. Keep the
 *  answer before reading provenance; only the exact refusal with a consistent older schema is
 *  pending. Every other answer returns with its provenance to the case's own assertions. */
async function requireSizePath(page: Page, source: ScenarioSource, key: string) {
  const { artifact } = await createIssueArtifact(key, {
    content: `:::plan_task{#size-probe}\n${SIZE_PROBE_WORDS}\n:::\n`,
    name: "size-probe.md",
  });
  const stored = await source.request<components["schemas"]["ArtifactText"]>(
    "GET",
    `/api/v1/artifacts/${artifact.id}/text?blocks=true`
  );
  const tasks = stored.blocks?.filter((block) => block.type === "plan_task") ?? [];
  const task = tasks[0];
  if (tasks.length !== 1 || task === undefined) {
    throw new Error(`size probe document ${artifact.id} holds ${tasks.length} plan tasks, not one`);
  }
  const path = `/api/v1/artifacts/${artifact.id}/edits`;
  const write = {
    ops: [sizeWrite(stored.markdown, { block: task.id, words: SIZE_PROBE_WORDS }, "45m")],
  };
  const answer = await page.request.post(path, {
    data: write,
    headers: { Origin: dashboardOrigin },
  });
  const status = answer.status();
  const body = await answer.text();
  const refusal = parsedJson(body);
  const code =
    typeof refusal === "object" && refusal !== null ? Reflect.get(refusal, "code") : undefined;
  const message =
    typeof refusal === "object" && refusal !== null ? Reflect.get(refusal, "error") : undefined;
  const refused =
    status === SIZE_UNDECLARED.status &&
    code === SIZE_UNDECLARED.code &&
    message === SIZE_UNDECLARED.error;
  const probe = {
    probe: {
      artifact: artifact.id,
      slug: artifact.slug,
      ref_key: artifact.ref_key,
      block: task.id,
      id: `${artifact.ref_key}#${task.id}`,
    },
    request: { method: "POST", path, headers: { Origin: dashboardOrigin }, body: write },
    answer: { status, code: code ?? null, message: message ?? null, body },
    refused,
  };
  await source.record("size-probe-answer", { probe: probe.probe, answer: probe.answer });
  const head = await servingHead(page, "Size path probe");
  const schema = await source.request<components["schemas"]["BlockSchemaRead"]>(
    "GET",
    "/api/v1/schema/blocks"
  );
  await source.record("capability-8-size-probe", {
    ...probe,
    head,
    schemaVersion: schema?.version ?? null,
  });
  if (!Number.isInteger(schema?.version) || schema.version <= 0 || !Array.isArray(schema.types)) {
    throw new Error(`Size path probe has no valid served block schema: ${JSON.stringify(schema)}`);
  }
  if (refused) {
    const planTaskType = schema.types.find((item) => item.name === "plan_task");
    expect(planTaskType, "size refusal has a served plan_task declaration").toBeDefined();
    const attributes = planTaskType?.attributes;
    if (typeof attributes !== "object" || attributes === null || Array.isArray(attributes)) {
      throw new Error("Size path refusal has no served plan_task attribute declarations");
    }
    expect(
      Object.hasOwn(attributes, "size"),
      "undeclared-size refusal must not contradict a served size declaration"
    ).toBe(false);
    expect(
      schema.version,
      "undeclared-size refusal must predate block schema version 16"
    ).toBeLessThan(16);
    throw new PendingCapability(8);
  }
  return { head, schema, probe };
}

/** Only genuine producer targets can prove the stored-form clause. An absent producer leaves it
 *  pending; a supplied list must prove both exact stored values, their real identities, and one
 *  No estimate row without a planned bar each. Actual bars are independent of estimates. */
async function storedSizeForms(
  page: Page,
  source: ScenarioSource,
  fixture: ScenarioFixture
): Promise<boolean> {
  const targets = planData(fixture).storedSizes;
  if (targets === undefined) {
    await source.record("pl-09-stored-forms", { pending: NO_STORED_FORM_PRODUCER });
    return true;
  }
  expect(Array.isArray(targets), "stored-form producer targets are a list").toBe(true);
  expect(
    targets.map((task) => task.size).sort(),
    "the writer stored one task for each invalid stored form"
  ).toEqual([...INVALID_STORED_SIZES].sort());
  expect(
    new Set(targets.map((task) => task.id)).size,
    "each stored form names a task of its own"
  ).toBe(targets.length);
  assertUniqueRendererIds(targets);
  const documents = new Map<
    string,
    {
      artifact: components["schemas"]["ArtifactWithTrees"];
      blocks: components["schemas"]["ArtifactBlock"][];
    }
  >();
  await openView(page, fixture, "plan");
  for (const task of targets) {
    expect(task.id, "stored-form canonical identity is nonempty").toMatch(/\S/);
    expect(task.block, "stored-form block identity is nonempty").toMatch(/\S/);
    expect(task.artifactId, "stored-form document identity is nonempty").toMatch(/\S/);
    expect(task.issue, "stored-form target names this Plan issue").toBe(fixture.key);
    expect(task.kind, "stored-form target is a plan task").toBe("plan_task");
    let document = documents.get(task.artifactId);
    if (document === undefined) {
      const [artifact, blocks] = await Promise.all([
        source.request<components["schemas"]["ArtifactWithTrees"]>(
          "GET",
          `/api/v1/artifacts/${task.artifactId}`
        ),
        source.request<components["schemas"]["ArtifactBlock"][]>(
          "GET",
          `/api/v1/artifacts/${task.artifactId}/blocks`
        ),
      ]);
      document = { artifact, blocks };
      documents.set(task.artifactId, document);
    }
    const { artifact, blocks } = document;
    expect(artifact.ref_key, "stored-form document has a canonical ref_key").toMatch(/\S/);
    expect(artifact.id, "stored-form document read names the producer's document").toBe(
      task.artifactId
    );
    expect(artifact.issue_key, "stored-form task belongs to this Plan issue").toBe(fixture.key);
    if (task.slug !== undefined) {
      expect(task.slug, "stored-form renderer slug names the actual document").toBe(artifact.slug);
    }
    expect(task.id, `stored form ${task.size} names its task by canonical id`).toBe(
      `${artifact.ref_key}#${task.block}`
    );
    const stored = blocks.filter((block) => block.id === task.block);
    expect(stored, `stored form ${task.size} is one block of its document`).toHaveLength(1);
    expect(stored[0]?.type, `stored form ${task.size} is a plan task`).toBe("plan_task");
    expect(
      stored[0]?.attributes?.find((attr) => attr.name === "size")?.value,
      `stored form ${task.size} reads back as it was stored`
    ).toBe(task.size);
    const target = nodeRow(page, task);
    await expect(target, `stored form ${task.size}'s task is drawn once`).toHaveCount(1);
    await expect(target, `stored form ${task.size} states No estimate`).toContainText(
      /No estimate/i
    );
    await expect(
      plannedBar(target),
      `invalid stored form ${task.size} never draws a planned bar`
    ).toHaveCount(0);
  }
  await source.record("pl-09-stored-forms", {
    targets: targets.map(({ id, artifactId, block, size }) => ({ id, artifactId, block, size })),
  });
  return false;
}

export const pl01: Scenario = async (page, source) => {
  const fixture = await source.load("plan");
  const plan = planData(fixture);
  assertUniqueRendererIds(plan.tasks);
  const [blocks, steps] = await Promise.all([
    source.request<components["schemas"]["ArtifactBlock"][]>(
      "GET",
      `/api/v1/artifacts/${plan.artifact.id}/blocks`
    ),
    source.request<{ tasks: components["schemas"]["StepTask"][] }>(
      "GET",
      `/api/v1/issues/${fixture.key}/steps`
    ),
  ]);
  await source.record("plan-canonical-read", {
    blockCount: blocks.length,
    stepTaskCount: steps.tasks.length,
  });
  const taskBlocks = new Map([...plan.tasks, plan.descendant].map((task) => [task.id, task.block]));
  const statements = [...fixture.statements, ...(fixture.canonical?.criteria ?? [])];
  const statementBlocks = new Map(statements.map((node) => [node.id, node.block]));
  await requirePlanView(page, source, fixture);
  await openView(page, fixture, "plan");
  await recordInput(page, source);
  for (const task of plan.tasks.slice(0, 10)) {
    const block = blocks.find((item) => item.id === task.block);
    expect(block, `plan block ${task.block} exists in API read`).toBeDefined();
    const target = nodeRow(page, task).or(stepRow(page, task)).first();
    await expect(target).toBeVisible();
    await wholeText(words(target), task.words);
    for (const need of task.needs) {
      const needBlock = taskBlocks.get(need);
      if (!needBlock) throw new Error(`needed task ${need} has no stored block id`);
      await expect(target).toContainText(needBlock);
    }
    for (const served of task.serves) {
      const servedBlock = statementBlocks.get(served);
      if (!servedBlock) throw new Error(`served statement ${served} has no stored block id`);
      await expect(target).toContainText(servedBlock);
    }
    const stepRecord = steps.tasks.find((item) => item.task === task.block);
    if (stepRecord === undefined || (stepRecord.steps?.length ?? 0) === 0) {
      await expect(
        target.locator('[data-plan-state="running"], [data-plan-state="passed"]')
      ).toHaveCount(0);
    }
  }
};

export const pl02: Scenario = async (page, source) => {
  const fixture = await source.load("plan");
  const plan = planData(fixture);
  expect(plan.chain.length, "long chain fixture has 43 ordered tasks").toBe(43);
  assertUniqueRendererIds(plan.tasks);
  const taskFor = planTaskLookup(plan.tasks);
  const drawnId = (id: string) => rendererNodeId(taskFor(id));
  await requirePlanView(page, source, fixture);
  await openView(page, fixture, "plan");
  const drawn = await orderedTaskIds(page);
  for (const id of plan.chain) {
    expect(drawn, `chain task ${id} is drawn whole in Plan`).toContain(drawnId(id));
  }
  const positions = new Map(drawn.map((id, index) => [id, index]));
  const cycleSet = new Set(plan.cycle);
  for (const task of plan.tasks) {
    if (cycleSet.has(task.id) || plan.overtaken.includes(task.id)) continue;
    const taskIndex = positions.get(drawnId(task.id));
    expect(taskIndex, `task ${task.id} appears in Plan order`).toBeDefined();
    for (const need of task.needs) {
      if (cycleSet.has(need)) continue;
      const needIndex = positions.get(drawnId(need));
      expect(needIndex, `dependency ${need} appears in Plan order`).toBeDefined();
      if (taskIndex !== undefined && needIndex !== undefined) {
        expect(needIndex, `${need} must come before ${task.id}`).toBeLessThan(taskIndex);
      }
    }
  }
};

export const pl03: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("plan");
  const plan = planData(fixture);
  await openView(page, fixture, "plan");
  const childRow = root(page)
    .locator("[data-plan-step], [data-node-row]")
    .filter({ hasText: plan.descendant.issue })
    .filter({ hasText: plan.descendant.words });
  await expect(childRow, "child-issue task stands in Plan marked with its issue key").toHaveCount(
    1
  );
  await expect(childRow).toContainText(plan.descendant.issue);
};

export const pl04: Scenario = async (page, source) => {
  const fixture = await source.load("plan");
  const plan = planData(fixture);
  expect(plan.cycle).toHaveLength(3);
  await openView(page, fixture, "plan");
  const cycleRegion = root(page).locator("[data-plan-cycle], [data-plan-cycle-row]");
  await expect(cycleRegion.first(), "cycle group is rendered visibly").toBeVisible();
  for (const id of plan.cycle) {
    const task = plan.tasks.find((item) => item.id === id);
    expect(task).toBeDefined();
    if (task === undefined) throw new Error(`cycle task ${id} missing from plan fixture`);
    await expect(row(page, task.id).or(cycleRegion).first()).toContainText(task.words);
  }
};

export const pl05: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("plan");
  const plan = planData(fixture);
  assertUniqueRendererIds(plan.tasks);
  const taskFor = planTaskLookup(plan.tasks);
  const overtaken = plan.overtaken.map(taskFor);
  const cycle = plan.cycle.map(taskFor);
  expect(overtaken.length).toBeGreaterThan(0);
  expect(cycle.length, "the fixture has an explicit cycle to represent").toBeGreaterThan(0);
  const overtakenIds = new Set(plan.overtaken);
  const cycleIds = new Set(plan.cycle);
  const live = plan.tasks.filter((task) => !overtakenIds.has(task.id));
  expect(live.length, "expected live steps come from the fixture").toBeGreaterThan(0);
  for (const task of cycle) {
    expect(overtakenIds.has(task.id), "cycle members belong to the expected live steps").toBe(
      false
    );
  }
  const individualLive = legacyBaseRenderer ? live.filter((task) => !cycleIds.has(task.id)) : live;
  expect(individualLive.length, "the fixture has individual live steps").toBeGreaterThan(0);
  const livePlacementIds = individualLive.map((task) => rendererNodeId(task));
  const overtakenTargets = overtaken.map((task) => ({
    task,
    target: nodeRow(page, task),
    wrapper: legacyBaseRenderer
      ? undefined
      : root(page).locator(`[data-plan-task-id=${JSON.stringify(task.id)}]`),
  }));
  await requirePlanView(page, source, fixture);
  await openView(page, fixture, "plan");
  for (const task of individualLive) {
    await expect(nodeRow(page, task), `expected live task ${task.id} is present once`).toHaveCount(
      1
    );
  }
  for (const { task, target, wrapper } of overtakenTargets) {
    await expect(target, `expected overtaken task ${task.id} is present once`).toHaveCount(1);
    if (wrapper !== undefined) {
      await expect(wrapper).toHaveCount(1);
      await expect(target.and(wrapper.locator("[data-node-row]"))).toHaveCount(1);
    }
  }
  if (legacyBaseRenderer) {
    const cycleRow = root(page).locator("[data-node-row][data-plan-cycle-row]");
    await expect(cycleRow, "the pinned base represents the cycle as one row").toHaveCount(1);
    const represented = await settledValue("Plan cycle membership", () =>
      cycleRow.evaluate((element) => ({
        id: element.getAttribute("data-node-id"),
        members: (element.getAttribute("data-plan-cycle-row") ?? "").split(/\s+/).filter(Boolean),
      }))
    );
    const expectedCycleIds = cycle.map((task) => rendererNodeId(task));
    expect(represented.members.sort()).toEqual([...expectedCycleIds].sort());
    expect(expectedCycleIds, "the cycle row represents one of its recorded members").toContain(
      represented.id
    );
    if (represented.id === null)
      throw new Error("the Plan cycle row has no representative identity");
    livePlacementIds.push(represented.id);
  }
  const drawn = await settledValue("Plan ordered task identities", () => orderedTaskIds(page));
  const liveIndices = livePlacementIds.map((id) => {
    const index = drawn.indexOf(id);
    expect(index, `expected live placement ${id} is in Plan order`).toBeGreaterThanOrEqual(0);
    return index;
  });
  expect(liveIndices.length, "the full expected live placement set is present").toBeGreaterThan(0);
  const lastLive = Math.max(...liveIndices);
  for (const { task, target, wrapper } of overtakenTargets) {
    const id = rendererNodeId(task);
    const index = drawn.indexOf(id);
    expect(index, `overtaken task ${task.id} is drawn after live steps`).toBeGreaterThan(lastLive);
    await expect(plannedBar(target), "overtaken task has no planned position").toHaveCount(0);
    await expect(target).not.toHaveAttribute("data-plan-start", /\d+/);
    if (wrapper !== undefined) {
      await expect(wrapper).not.toHaveAttribute("data-plan-position");
    }
  }
};

export const pl06: Scenario = async (page, source) => {
  const fixture = await source.load("plan");
  const plan = planData(fixture);
  assertUniqueRendererIds(plan.tasks);
  await requirePlanView(page, source, fixture);
  await openView(page, fixture, "plan");
  const first = plan.tasks[0];
  if (first === undefined) throw new Error("plan fixture has no tasks");
  await expect(nodeRow(page, first).or(stepRow(page, first)).first()).toBeVisible();
  for (const task of plan.tasks.filter((item) => item.size === undefined).slice(0, 10)) {
    const target = nodeRow(page, task).or(stepRow(page, task)).first();
    await expect(target, `size-less task ${task.id} is drawn`).toBeVisible();
    await expect(plannedBar(target), "size-less task draws no synthetic unit bar").toHaveCount(0);
    await expect(
      target.locator("[data-plan-bar]"),
      "main's synthetic one-unit bar is absent where size or start is unknown"
    ).toHaveCount(0);
  }
};

export const pl07: Scenario = async (page, source) => {
  const fixture = await source.load("plan");
  const plan = planData(fixture);
  assertUniqueRendererIds(plan.tasks);
  await requirePlanView(page, source, fixture);
  await openView(page, fixture, "plan");
  const first = plan.tasks[0];
  const second = plan.tasks[1];
  if (first === undefined || second === undefined) {
    throw new Error("plan fixture requires at least two chained tasks");
  }
  const firstRow = nodeRow(page, first).or(stepRow(page, first)).first();
  await expect(firstRow, "size-less task is drawn").toBeVisible();
  await expect(plannedBar(firstRow)).toHaveCount(0);
  await expect(firstRow, "size-less task states No estimate").toContainText(/No estimate/i);

  const secondRow = nodeRow(page, second).or(stepRow(page, second)).first();
  await expect(secondRow, "task with unknown start is drawn").toBeVisible();
  await expect(plannedBar(secondRow)).toHaveCount(0);
  await expect(
    secondRow,
    "task with unknown start states No estimate or the waited-on blocker"
  ).toContainText(new RegExp(`No estimate|${first.block}`, "i"));
};

/** Plan's timed rule: no "No estimate" before the frontend's Plan read answers. */
export const pl07ReadOrder: Scenario = async (page, source) => {
  const fixture = await source.load("plan");
  const plan = planData(fixture);
  await requirePlanView(page, source, fixture);
  const readPath = legacyBaseRenderer
    ? `/api/v1/artifacts/${plan.artifact.id}/blocks`
    : `/api/v2/issues/${encodeURIComponent(fixture.key)}/tree`;
  const escaped = readPath.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  const pattern = legacyBaseRenderer
    ? new RegExp(`^https?://[^/?#]+${escaped}$`)
    : new RegExp(`^https?://[^/?#]+${escaped}\\?(?:view=plan&frame=1|frame=1&view=plan)$`);
  const held = await holdRequest(page, pattern, "GET");
  try {
    await page.goto(`/issues/${fixture.key}/plan?issue_page=new`);
    await expect(root(page)).toHaveCount(1);
    await held.arrived;
    await expect(
      root(page).getByText("No estimate", { exact: false }),
      "No estimate must never paint before the plan blocks read answers"
    ).toHaveCount(0);
    held.release();
    await expect(
      root(page).getByText("No estimate", { exact: false }).first(),
      "No estimate paints once the blocks read answers"
    ).toBeVisible();
  } finally {
    await held.dispose();
  }
};

/** Prepend the prose witness because the pinned base's `useNodeLine`/`firstLineOf` draws only
 *  the task's first sentence; retain the original words in the stored document. */
export const pl08: Scenario = async (page, source) => {
  const fixture = await source.load("plan");
  const plan = planData(fixture);
  const first = plan.tasks[0];
  if (first === undefined) throw new Error("plan fixture has no first task");
  await requirePlanView(page, source, fixture);
  await openView(page, fixture, "plan");
  const estimated = `${PROSE_ESTIMATE} ${first.words}`;
  await source.request("POST", `/api/v1/artifacts/${plan.artifact.id}/edits`, {
    ops: [{ find: first.words, op: "replace", with: estimated }],
  });
  const stored = await source.request<{ markdown: string }>(
    "GET",
    `/api/v1/artifacts/${plan.artifact.id}/text`
  );
  expect(stored.markdown, "stored prose keeps the witness and all original task words").toContain(
    estimated
  );
  const start = new Date(Date.now() - 3_600_000).toISOString();
  const end = new Date(Date.now() - 1_800_000).toISOString();
  await putStep(fixture.key, crypto.randomUUID(), {
    agent: "synthetic-worker",
    ended_at: end,
    generation: 1,
    kind: "step",
    model: "synthetic/model",
    result: "passed",
    role: "implementer",
    started_at: start,
    step: 1,
    task: first.block,
    type: "implementation",
  });
  await page.reload();
  const target = row(page, first.id).or(stepRow(page, first)).first();
  await expect(target).toContainText(PROSE_ESTIMATE);
  await expect(
    plannedBar(target),
    "prose estimate and actual times give no planned bar"
  ).toHaveCount(0);
  await expect(target).toContainText(/No estimate/i);
};

export const pl09: Scenario = async (page, source) => {
  const fixture = await source.load("plan");
  const plan = planData(fixture);
  const first = plan.tasks[0];
  if (first === undefined) throw new Error("size-path fixture has no task");
  // Validate supplied targets before a missing size capability can leave the case pending.
  const storedFormsPending = await storedSizeForms(page, source, fixture);
  await requireSizePath(page, source, fixture.key);
  const before = await source.request<{ markdown: string }>(
    "GET",
    `/api/v1/artifacts/${plan.artifact.id}/text`
  );
  for (const bad of REFUSED_SIZES) {
    const response = await page.request.post(`/api/v1/artifacts/${plan.artifact.id}/edits`, {
      data: { ops: [sizeWrite(before.markdown, first, bad)] },
      headers: { Origin: dashboardOrigin },
    });
    const status = response.status();
    const body = await response.text();
    await source.record(`pl-09-size-${bad}`, {
      artifact: plan.artifact.id,
      task: first.id,
      block: first.block,
      size: bad,
      answer: { status, body },
    });
    expect(status, `invalid size ${bad} must be refused`).toBeGreaterThanOrEqual(400);
    expect(body, `refusal for ${bad} names size`).toMatch(/size/i);
  }
  expect(
    await source.request<{ markdown: string }>("GET", `/api/v1/artifacts/${plan.artifact.id}/text`)
  ).toEqual(before);

  const good = await page.request.post(`/api/v1/artifacts/${plan.artifact.id}/edits`, {
    data: { ops: [sizeWrite(before.markdown, first, "45m")] },
    headers: { Origin: dashboardOrigin },
  });
  await source.record("pl-09-size-45m", {
    artifact: plan.artifact.id,
    task: first.id,
    block: first.block,
    answer: { status: good.status(), body: await good.text() },
  });
  expect(good.ok(), "valid size write succeeds on the real size path").toBe(true);
  const blocks = await source.request<components["schemas"]["ArtifactBlock"][]>(
    "GET",
    `/api/v1/artifacts/${plan.artifact.id}/blocks`
  );
  const readBack = blocks.find((item) => item.id === first.block);
  await source.record("pl-09-size-readback", {
    artifact: plan.artifact.id,
    task: first.id,
    block: readBack,
  });
  expect(readBack?.attributes?.find((attr) => attr.name === "size")?.value).toBe("45m");

  if (storedFormsPending) throw new PendingCapability(8, NO_STORED_FORM_PRODUCER);
};

export const pl10: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  const { head: providerHead, schema, probe } = await requireSizePath(page, source, fixture.key);
  const evidence = source.capabilities[8];
  expect(evidence, "known-time proof records capability row 8 evidence").toBeDefined();
  expect(evidence?.carryingCommits.length ?? 0, "carrying commits are recorded").toBeGreaterThan(0);
  expect(
    evidence?.readyCases.length ?? 0,
    "independent ready-path cases are recorded"
  ).toBeGreaterThan(0);
  expect(
    evidence?.testedHead,
    "capability row 8 evidence was tested on the head this provider serves"
  ).toBe(providerHead);
  const planTaskType = schema.types?.find((item) => item.name === "plan_task");
  expect(planTaskType, "served block schema declares plan_task").toBeDefined();
  expect(
    Reflect.has(planTaskType?.attributes ?? {}, "size"),
    "served schema carries real plan_task.size, never a fixture bypass"
  ).toBe(true);
  expect(probe.answer.status, "the independent real size write succeeds").toBe(200);
  const blocks = await source.request<components["schemas"]["ArtifactBlock"][]>(
    "GET",
    `/api/v1/artifacts/${probe.probe.artifact}/blocks`
  );
  const written = blocks.find((block) => block.id === probe.probe.block);
  expect(
    written?.attributes?.find((attr) => attr.name === "size")?.value,
    "the independent real size write reads back as 45m"
  ).toBe("45m");
  await source.record("pl-10-real-size-path", {
    carryingCommits: evidence?.carryingCommits ?? [],
    probe: probe.probe,
    providerHead,
    schemaVersion: schema.version,
    testedHead: evidence?.testedHead ?? null,
  });
};

const PL11_WIDTHS = [390, 760, 761, 900, 1440] as const;

async function pl11StepState(target: Locator) {
  return settledValue("Plan step fold state", () =>
    target.evaluate((element) => {
      const control = element.querySelector("button[data-node-bullet]");
      return {
        id: element.getAttribute("data-node-id"),
        expanded: element.getAttribute("aria-expanded"),
        control: {
          name: control?.getAttribute("aria-label"),
          expanded: control?.getAttribute("aria-expanded"),
        },
        details: [...element.querySelectorAll("[data-plan-step-detail]")].map(
          (detail) => detail.textContent
        ),
      };
    })
  );
}

/** Both renderers move row focus synchronously on keydown. Observe each real press at keyup,
 * without refocusing its destination or adding a wait to every step of the complete walk. */
async function pl11KeyboardOrder(page: Page, width: number) {
  const surface = root(page).locator(
    legacyBaseRenderer ? "[data-plan-chart]" : '[data-plan-view][role="tree"]'
  );
  const selector = legacyBaseRenderer
    ? "[data-plan-bar-row], [data-plan-cycle-row]"
    : "[data-node-row]";
  await expect(surface, "Plan has one keyboard surface").toHaveCount(1);
  const layout = await settledValue(`Plan row positions at ${width}px`, () =>
    surface.evaluate((element, rowSelector) => {
      const origin = element.getBoundingClientRect();
      const body = element.closest("[data-plan-body]");
      const frame = element.closest("[data-body-frame]");
      return {
        viewport: { width: innerWidth, height: innerHeight },
        allocatedFrameWidth: frame?.getBoundingClientRect().width ?? null,
        planContainerWidth: body?.parentElement?.getBoundingClientRect().width ?? null,
        rows: [...element.querySelectorAll<HTMLElement>(rowSelector)].map((row) => {
          const rect = row.getBoundingClientRect();
          const cycle = row.getAttribute("data-plan-cycle-row");
          return {
            id: row.getAttribute("data-node-id"),
            role: row.getAttribute("role"),
            tabIndex: row.tabIndex,
            tabIndexAttribute: row.getAttribute("tabindex"),
            cycle: cycle === null ? null : cycle.split(/\s+/).filter(Boolean),
            layout: row.getAttribute("data-node-layout"),
            // Relative positions retain the complete order even when focus scrolls an ancestor.
            top: rect.top - origin.top,
            left: rect.left - origin.left,
            width: rect.width,
            height: rect.height,
          };
        }),
      };
    }, selector)
  );
  const visual = [...layout.rows].sort(
    (left, right) => left.top - right.top || left.left - right.left
  );
  expect(visual.length, "Plan renders more than one navigable row").toBeGreaterThan(1);
  const invalidRows = visual.filter(
    (item) =>
      item.id === null ||
      !/\S/.test(item.id) ||
      item.role !== "treeitem" ||
      (item.tabIndexAttribute !== "-1" && item.tabIndexAttribute !== "0") ||
      item.width <= 0 ||
      item.height <= 0
  );
  expect(
    invalidRows,
    "every navigable Plan row has a real identity, row focus and a drawn box"
  ).toEqual([]);
  const visualIds = visual.map((item) => {
    if (item.id === null) throw new Error("a navigable Plan row has no identity");
    return item.id;
  });
  expect(new Set(visualIds).size, "incidental duplicate rows cannot supply the walk").toBe(
    visualIds.length
  );
  expect(
    new Set(visual.map(({ top, left }) => `${top},${left}`)).size,
    "visual order has distinct measured row positions"
  ).toBe(visual.length);
  const firstId = visualIds[0];
  if (firstId === undefined) throw new Error("Plan has no first visual row");
  const first = row(page, firstId).and(surface.locator(selector));
  // One initial row focus is setup. Every subsequent move below is a real keyboard press.
  await first.focus();
  await expect(first).toBeFocused();
  const recorder = await surface.evaluateHandle((element, rowSelector) => {
    type RowFocus = {
      id: string | null;
      rowFocused: boolean;
      viewportTop: number | null;
      viewportBottom: number | null;
      surfaceTop: number | null;
      windowScrollY: number;
    };
    const focus = (): RowFocus => {
      const active = document.activeElement;
      const rowFocused =
        active instanceof HTMLElement && element.contains(active) && active.matches(rowSelector);
      const rect = rowFocused ? active.getBoundingClientRect() : null;
      return {
        id: rowFocused ? active.getAttribute("data-node-id") : null,
        rowFocused,
        viewportTop: rect?.top ?? null,
        viewportBottom: rect?.bottom ?? null,
        surfaceTop: rect === null ? null : rect.top - element.getBoundingClientRect().top,
        windowScrollY: scrollY,
      };
    };
    const keys: Readonly<Record<string, true>> = {
      ArrowDown: true,
      ArrowUp: true,
      Home: true,
      End: true,
    };
    const initialFocus = focus();
    let before: { key: string; trusted: boolean; focus: RowFocus } | undefined;
    const steps: {
      key: string;
      trusted: boolean;
      from: RowFocus | null;
      to: RowFocus;
    }[] = [];
    const down = (event: KeyboardEvent) => {
      if (keys[event.key] === true) {
        before = { key: event.key, trusted: event.isTrusted, focus: focus() };
      }
    };
    const up = (event: KeyboardEvent) => {
      if (keys[event.key] !== true) return;
      steps.push({
        key: event.key,
        trusted: before?.key === event.key && before.trusted && event.isTrusted,
        from: before?.focus ?? null,
        to: focus(),
      });
      before = undefined;
    };
    window.addEventListener("keydown", down, true);
    window.addEventListener("keyup", up, true);
    return {
      read: () => ({ initialFocus, steps }),
      stop: () => {
        window.removeEventListener("keydown", down, true);
        window.removeEventListener("keyup", up, true);
      },
    };
  }, selector);
  try {
    for (let index = 1; index < visualIds.length; index += 1) {
      await page.keyboard.press("ArrowDown");
    }
    for (const key of ["ArrowDown", "Home", "ArrowUp", "End"]) {
      await page.keyboard.press(key);
    }
    const trace = await recorder.evaluate((recording) => recording.read());
    return { configuredViewport: page.viewportSize(), ...layout, visualIds, ...trace };
  } finally {
    await recorder.evaluate((recording) => recording.stop());
    await recorder.dispose();
  }
}

export const pl11: Scenario = async (page, source) => {
  const fixture = await source.load("plan");
  const plan = planData(fixture);
  expect(plan.tasks, "the original fixture supplies every owner task").toHaveLength(TASK_COUNT - 1);
  const tasks = legacyBaseRenderer ? [...plan.tasks] : [...plan.tasks, plan.descendant];
  assertUniqueRendererIds(tasks);
  const expectedIds = tasks.map((task) => rendererNodeId(task));
  expect(new Set(expectedIds).size, "fixture task identities are distinct").toBe(tasks.length);
  const first = plan.tasks[0];
  if (first === undefined) throw new Error("plan fixture has no first step");
  await requirePlanView(page, source, fixture);
  const walk = legacyBaseRenderer
    ? undefined
    : await readOutlineWindows(source, fixture.key, "plan");
  if (walk !== undefined) {
    const servedIds = new Set(
      walk.flatMap((answer) =>
        answer.nodes.filter((node) => outlineKind(node) === "plan_task").map((node) => node.id)
      )
    );
    expect([...servedIds].sort(), "the served Plan contains the complete fixture task set").toEqual(
      [...expectedIds].sort()
    );
  }
  await source.record("pl-11-task-identities", {
    tasks: tasks.map((task) => ({
      canonicalId: task.id,
      rendererId: rendererNodeId(task),
      block: task.block,
      issue: task.issue,
    })),
    servedPages: walk ?? null,
  });
  await openView(page, fixture, "plan");
  await recordInput(page, source);
  if (walk !== undefined) {
    await source.record(
      "pl-11-loaded-pages",
      await loadOutlinePages(page, source, fixture.key, "plan", walk)
    );
  }
  const originalViewport = { width: source.surface.width, height: source.surface.height };
  let cycleIds: string[] = [];
  if (legacyBaseRenderer) {
    const taskFor = planTaskLookup(plan.tasks);
    cycleIds = plan.cycle.map((id) => rendererNodeId(taskFor(id))).sort();
  }
  try {
    await page.setViewportSize({ width: 390, height: originalViewport.height });
    if (legacyBaseRenderer) {
      await source.record("pl-11-opening", {
        comparison: "no-base-comparison-surface",
        frontend: "33c09deb8c61b701d1a26b5cb90338e34dd2e05b",
        source: "web/src/features/issue-page/plan-filter/PlanFilterBody.tsx",
        reason: "PlanChart has no Fold/Unfold control or closed-step detail surface.",
        executed: false,
      });
    } else {
      const target = nodeRow(page, first);
      const control = target.locator("button[data-node-bullet]");
      const detail = target.locator("[data-plan-step-detail]");
      await expect(target, "the opening witness is one real fixture step").toHaveCount(1);
      await expect(control, "the step has one own fold control").toHaveCount(1);
      await expect(control).toHaveAccessibleName(CONTROL_LABELS.fold);
      await expect(control).toHaveAttribute("aria-expanded", "true");
      await expect(detail).toHaveCount(1);
      await expect(detail).toBeVisible();
      await press(source, control);
      await expect(target).toHaveAttribute("aria-expanded", "false");
      await expect(control).toHaveAccessibleName(CONTROL_LABELS.unfold);
      await expect(control).toHaveAttribute("aria-expanded", "false");
      await expect(
        detail,
        "folding removes the step's detail before its one Unfold press"
      ).toHaveCount(0);
      await source.record("pl-11-opening-closed", {
        viewport: page.viewportSize(),
        input: source.surface.hasTouch ? "touch" : "mouse",
        state: await pl11StepState(target),
      });
      await press(source, control);
      await expect(
        detail,
        "one Unfold press draws the step's own detail without a second press"
      ).toHaveCount(1);
      await expect(detail).toBeVisible();
      await expect(detail.getByRole("link")).toHaveCount(1);
      await expect(detail.getByRole("link")).toHaveText(first.id);
      await expect(target).toHaveAttribute("aria-expanded", "true");
      await expect(control).toHaveAccessibleName(CONTROL_LABELS.fold);
      await expect(control).toHaveAttribute("aria-expanded", "true");
      await source.record("pl-11-opening", {
        viewport: page.viewportSize(),
        input: source.surface.hasTouch ? "touch" : "mouse",
        state: await pl11StepState(target),
      });
    }
    await expect(nodeRow(page, first), "Plan has drawn its real first fixture task").toBeVisible();
    for (const width of PL11_WIDTHS) {
      await page.setViewportSize({ width, height: originalViewport.height });
      const measurement = await pl11KeyboardOrder(page, width);
      await source.record(`pl-11-keyboard-${width}`, measurement);
      const { rows, visualIds, initialFocus, steps } = measurement;
      expect(measurement.viewport).toEqual({ width, height: originalViewport.height });
      expect(measurement.planContainerWidth, "Plan has a measured allocation").toBeGreaterThan(0);
      if (!legacyBaseRenderer) expect(measurement.allocatedFrameWidth).toBeGreaterThan(0);
      const firstId = visualIds[0];
      const lastId = visualIds.at(-1);
      if (firstId === undefined || lastId === undefined) {
        throw new Error("Plan keyboard measurement has no visual boundaries");
      }
      expect(initialFocus).toMatchObject({ id: firstId, rowFocused: true });
      const expectedSteps = visualIds.slice(1).map((id, at) => ({
        key: "ArrowDown",
        from: visualIds[at],
        to: id,
      }));
      expectedSteps.push(
        { key: "ArrowDown", from: lastId, to: lastId },
        { key: "Home", from: lastId, to: firstId },
        { key: "ArrowUp", from: firstId, to: firstId },
        { key: "End", from: firstId, to: lastId }
      );
      expect(
        steps.map((step) => ({
          key: step.key,
          from: step.from?.id,
          to: step.to.id,
        })),
        `actual keyboard focus follows every visual row and both boundaries at ${width}px`
      ).toEqual(expectedSteps);
      expect(
        steps.map((step) => ({
          trusted: step.trusted,
          fromRow: step.from?.rowFocused,
          toRow: step.to.rowFocused,
        })),
        `every transition at ${width}px is a trusted key press between actual row elements`
      ).toEqual(expectedSteps.map(() => ({ trusted: true, fromRow: true, toRow: true })));
      const represented = rows.flatMap((item) => (item.cycle === null ? [item.id] : item.cycle));
      expect(represented.sort(), `the complete task set is drawn at ${width}px`).toEqual(
        [...expectedIds].sort()
      );
      const cycleRows = rows.filter((item) => item.cycle !== null);
      if (legacyBaseRenderer) {
        expect(cycleRows, "the base's focusable cycle row is part of the visual walk").toHaveLength(
          1
        );
        const cycle = cycleRows[0];
        expect(cycle?.cycle?.slice().sort()).toEqual(cycleIds);
        expect(cycleIds).toContain(cycle?.id);
      } else {
        expect(cycleRows, "current Plan draws cycle members as their own rows").toHaveLength(0);
      }
    }
  } finally {
    await page.setViewportSize(originalViewport);
    const restored = await settledValue("Plan restored viewport and allocation", () =>
      root(page).evaluate((element) => ({
        viewport: { width: innerWidth, height: innerHeight },
        allocatedFrameWidth:
          element.querySelector("[data-body-frame]")?.getBoundingClientRect().width ?? null,
      }))
    );
    await source.record("pl-11-restored-viewport", {
      configuredViewport: page.viewportSize(),
      ...restored,
      hasTouch: source.surface.hasTouch,
    });
    expect(restored.viewport).toEqual(originalViewport);
  }
};

export const pl12: Scenario = async (page, source) => {
  const fixture = await source.load("plan");
  const plan = planData(fixture);
  const stepsPattern = new RegExp(`/api/v[12]/issues/${fixture.key}/steps`);

  // Loading state.
  const held = await holdRequest(page, stepsPattern, "GET");
  try {
    await page.goto(`/issues/${fixture.key}/plan?issue_page=new`);
    await held.arrived;
    await expect(
      root(page).locator('[role="status"], [aria-busy="true"], [data-plan-loading]').first(),
      "loading state renders while steps read is held"
    ).toBeVisible();
    await expect(root(page).getByText(/no plan|empty plan/i)).toHaveCount(0);
    held.release();
  } finally {
    await held.dispose();
  }

  // Failed read with Retry, never empty plan.
  const abort = (route: Route) => route.abort("failed");
  await page.route(stepsPattern, abort);
  await page.reload();
  const retry = root(page).getByRole("button", { name: "Retry", exact: true });
  await expect(retry, "failed read offers explicit Retry").toBeVisible();
  await expect(root(page).getByText(/no plan|empty plan/i)).toHaveCount(0);
  await page.unroute(stepsPattern, abort);
  await press(source, retry);
  const first = plan.tasks[0];
  if (first !== undefined) {
    await expect(row(page, first.id).or(stepRow(page, first)).first()).toBeVisible();
  }

  // Empty plan state on an issue with no plan artifact/tasks.
  const ordinary = await source.load("ordinary");
  await openView(page, ordinary, "plan");
  await expect(
    root(page)
      .getByText(/no plan|no tasks|empty/i)
      .first(),
    "empty plan explains that no tasks are recorded"
  ).toBeVisible();
};

export const pl13: Scenario = async (page, source) => {
  await requireCapability(page, source, 8);
  await requireCapability(page, source, 9);
  const fixture = await source.load("plan");
  const plan = planData(fixture);
  const blocker = plan.tasks[0];
  const dependent = plan.tasks[1];
  if (blocker === undefined || dependent === undefined) {
    throw new Error("timing fixture requires blocker and dependent tasks");
  }
  await openView(page, fixture, "plan");
  const stored = await source.request<{ markdown: string }>(
    "GET",
    `/api/v1/artifacts/${plan.artifact.id}/text`
  );
  await source.request("POST", `/api/v1/artifacts/${plan.artifact.id}/edits`, {
    ops: [sizeWrite(stored.markdown, blocker, "1h"), sizeWrite(stored.markdown, dependent, "30m")],
  });
  await page.reload();
  const blockerBar = plannedBar(row(page, blocker.id).or(stepRow(page, blocker)).first());
  const dependentBar = plannedBar(row(page, dependent.id).or(stepRow(page, dependent)).first());
  await expect(blockerBar).toHaveCount(1);
  await expect(dependentBar).toHaveCount(1);
  // Both planned bars are rendered after reload; read their derived timing attributes together.
  const blockerEnd = Number(await blockerBar.getAttribute("data-to"));
  const dependentStart = Number(await dependentBar.getAttribute("data-from"));
  expect(Number.isFinite(blockerEnd) && Number.isFinite(dependentStart)).toBe(true);
  expect(
    dependentStart,
    "dependent task starts no earlier than its blocker's derived finish"
  ).toBeGreaterThanOrEqual(blockerEnd);
};

export const pl14: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  await requireCapability(page, source, 9);
  const fixture = await source.load("plan");
  const plan = planData(fixture);
  await openView(page, fixture, "plan");
  const childRow = root(page)
    .locator("[data-plan-step], [data-node-row]")
    .filter({ hasText: plan.descendant.issue });
  await expect(childRow).toHaveCount(1);
  await expect(
    plannedBar(childRow),
    "child task with unavailable timing draws no planned bar"
  ).toHaveCount(0);
  await expect(
    actualBar(childRow),
    "child task with unavailable timing draws no invented actual bar"
  ).toHaveCount(0);
  await expect(childRow, "child task names its issue key as the reason").toContainText(
    plan.descendant.issue
  );
};

export const pl15: Scenario = async (page, source) => {
  await requireCapability(page, source, 8);
  await requireCapability(page, source, 9);
  const fixture = await source.load("plan");
  const plan = planData(fixture);
  await openView(page, fixture, "plan");
  const targets = plan.tasks
    .filter((task) => task.needs.length === 0 || task.block === "t1")
    .slice(0, 1);
  const extra = plan.tasks.slice(46, 51);
  const seeded = [...targets, ...extra];
  expect(seeded.length, "need six tasks for the six accepted size bounds").toBe(
    ACCEPTED_SIZES.length
  );
  const stored = await source.request<{ markdown: string }>(
    "GET",
    `/api/v1/artifacts/${plan.artifact.id}/text`
  );
  await source.request("POST", `/api/v1/artifacts/${plan.artifact.id}/edits`, {
    ops: ACCEPTED_SIZES.map((entry, index) => {
      const task = seeded[index];
      if (task === undefined) throw new Error(`missing task slot ${index}`);
      return sizeWrite(stored.markdown, task, entry.value);
    }),
  });
  const blocks = await source.request<components["schemas"]["ArtifactBlock"][]>(
    "GET",
    `/api/v1/artifacts/${plan.artifact.id}/blocks`
  );
  await page.reload();
  for (let index = 0; index < ACCEPTED_SIZES.length; index += 1) {
    const entry = ACCEPTED_SIZES[index];
    const task = seeded[index];
    if (entry === undefined || task === undefined) continue;
    const readBack = blocks.find((item) => item.id === task.block);
    expect(
      readBack?.attributes?.find((attr) => attr.name === "size")?.value,
      `size ${entry.value} reads back from API as written`
    ).toBe(entry.value);
    const bar = plannedBar(row(page, task.id).or(stepRow(page, task)).first());
    await expect(bar, `size ${entry.value} draws one planned bar`).toHaveCount(1);
    const from = Number(await bar.getAttribute("data-from"));
    const to = Number(await bar.getAttribute("data-to"));
    expect(to - from, `planned span for ${entry.value} equals ${entry.minutes} minutes`).toBe(
      entry.minutes
    );
  }
};

export const pl16: Scenario = async (page, source) => {
  await requireCapability(page, source, 8);
  await requireCapability(page, source, 9);
  const fixture = await source.load("plan");
  const plan = planData(fixture);
  const first = plan.tasks[0];
  if (first === undefined) throw new Error("plan fixture has no first task");
  await openView(page, fixture, "plan");
  const stored = await source.request<{ markdown: string }>(
    "GET",
    `/api/v1/artifacts/${plan.artifact.id}/text`
  );
  await source.request("POST", `/api/v1/artifacts/${plan.artifact.id}/edits`, {
    ops: [sizeWrite(stored.markdown, first, "45m")],
  });
  const startMs = Date.now() - 7_200_000;
  const endMs = startMs + 7_200_000;
  await putStep(fixture.key, crypto.randomUUID(), {
    agent: "synthetic-worker",
    ended_at: new Date(endMs).toISOString(),
    generation: 1,
    kind: "merge",
    model: "synthetic/model",
    result: "passed",
    role: "merger",
    started_at: new Date(startMs).toISOString(),
    step: 1,
    task: first.block,
    type: "merge",
  });
  await page.reload();
  const target = row(page, first.id).or(stepRow(page, first)).first();
  const planned = plannedBar(target);
  const actual = actualBar(target);
  await expect(planned, "sized task draws its planned bar").toHaveCount(1);
  await expect(actual, "task with step records draws its separate actual bar").toHaveCount(1);
  const plannedSpan =
    Number(await planned.getAttribute("data-to")) - Number(await planned.getAttribute("data-from"));
  const actualSpan =
    Number(await actual.getAttribute("data-to")) - Number(await actual.getAttribute("data-from"));
  expect(plannedSpan, "planned bar equals recorded 45m estimate").toBe(45);
  expect(actualSpan, "actual bar equals recorded 2h merge span").toBe(120);
};

export const pl17: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  await requireCapability(page, source, 8);
  await requireCapability(page, source, 9);
  const fixture = await source.load("plan");
  const plan = planData(fixture);
  const own = plan.tasks.find((task) => task.block === plan.descendant.block);
  if (own === undefined) throw new Error("plan fixture lacks same-id task for descendant identity");
  await openView(page, fixture, "plan");
  const stored = await source.request<{ markdown: string }>(
    "GET",
    `/api/v1/artifacts/${plan.artifact.id}/text`
  );
  await source.request("POST", `/api/v1/artifacts/${plan.artifact.id}/edits`, {
    ops: [sizeWrite(stored.markdown, own, "45m")],
  });
  const startMs = Date.now() - 3_600_000;
  await putStep(fixture.key, crypto.randomUUID(), {
    agent: "synthetic-worker",
    ended_at: new Date(startMs + 3_600_000).toISOString(),
    generation: 1,
    kind: "step",
    model: "synthetic/model",
    result: "passed",
    role: "implementer",
    started_at: new Date(startMs).toISOString(),
    step: 1,
    task: own.block,
    type: "implementation",
  });
  await page.reload();
  const ownRow = root(page)
    .locator("[data-plan-step], [data-node-row]")
    .filter({ hasText: own.words });
  const descendantRow = root(page)
    .locator("[data-plan-step], [data-node-row]")
    .filter({ hasText: plan.descendant.issue });
  await expect(ownRow).toHaveCount(1);
  await expect(descendantRow).toHaveCount(1);
  await expect(plannedBar(ownRow)).toHaveCount(1);
  await expect(actualBar(ownRow)).toHaveCount(1);
  await expect(plannedBar(descendantRow), "descendant never inherits own task's size").toHaveCount(
    0
  );
  await expect(
    actualBar(descendantRow),
    "descendant never inherits own task's actual bar"
  ).toHaveCount(0);
  await expect(descendantRow).toContainText(plan.descendant.issue);
};

export const planCases: readonly ScenarioCase[] = [
  { id: "PL-01", run: pl01, base: "fails on Plan steps reading canonical blocks and steps" },
  { id: "PL-02", run: pl02, base: "fails on 43-task dependency chain order" },
  { id: "PL-03", run: pl03, base: "pending capability row 1" },
  { id: "PL-04", run: pl04, base: "fails on cycle tasks drawn whole without omission" },
  { id: "PL-05", run: pl05, base: "pending capability row 1" },
  { id: "PL-06", run: pl06, base: "fails on removing main's synthetic one-unit bars" },
  { id: "PL-07", run: pl07, base: "fails on unknown planned times explaining why without a bar" },
  {
    id: "PL-07",
    state: "plan/read-order",
    run: pl07ReadOrder,
    base: "fails on holding No estimate until plan blocks read answers",
  },
  {
    id: "PL-08",
    run: pl08,
    base: "fails on prose estimate and actual times giving no planned bar",
  },
  { id: "PL-09", run: pl09, base: "pending capability row 8" },
  { id: "PL-10", run: pl10, base: "pending capability row 8" },
  {
    id: "PL-11",
    run: pl11,
    base: "no base opening surface; chart keyboard skips a visually focusable cycle row",
  },
  { id: "PL-12", run: pl12, base: "fails on Plan loading, failed Retry and empty states" },
  { id: "PL-13", run: pl13, base: "pending capability rows 8 and 9" },
  { id: "PL-14", run: pl14, base: "pending capability rows 1 and 9" },
  { id: "PL-15", run: pl15, base: "pending capability rows 8 and 9" },
  { id: "PL-16", run: pl16, base: "pending capability rows 8 and 9" },
  { id: "PL-17", run: pl17, base: "pending capability rows 1, 8 and 9" },
];
