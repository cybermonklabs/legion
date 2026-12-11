import type { components } from "@legion/contracts/dispatch-api";
import { expect, type Route } from "@playwright/test";
import {
  canonicalFixture,
  holdRequest,
  onScreen,
  openView,
  parentOf,
  press,
  readProperty,
  recordInput,
  requireCapability,
  root,
  row,
  rows,
  wholeText,
  words,
} from "./page";
import type { Scenario, ScenarioCase } from "./scenario-types";

export const cr01: Scenario = async (page, source) => {
  await requireCapability(page, source, 5);
  const fixture = await source.load("native");
  const canonical = canonicalFixture(fixture);
  expect(
    canonical.criteria.length,
    "native fixture holds criteria under exchanges"
  ).toBeGreaterThan(0);
  for (const view of ["conversation", "graph"] as const) {
    await openView(page, fixture, view);
    for (const criterion of canonical.criteria) {
      const target = row(page, criterion.id);
      await expect(target).toHaveCount(1);
      await wholeText(words(target), criterion.words);
      await expect(target.locator("[data-node-kind]")).toContainText(/criterion/i);
      if (criterion.parent !== undefined) {
        await expect.poll(() => parentOf(page, criterion.id)).toBe(criterion.parent);
      }
      if (criterion.author !== undefined) {
        await expect(target.locator("[data-node-author]")).toContainText(criterion.author);
      }
      if (criterion.time !== undefined) {
        await expect(target.locator("time").first()).toHaveAttribute("datetime", criterion.time);
      }
    }
  }
};

export const cr02: Scenario = async (page, source) => {
  await requireCapability(page, source, 5);
  const fixture = await source.load("native");
  const canonical = canonicalFixture(fixture);
  const criterion = canonical.criteria[0];
  const statement = fixture.statements.find((item) => item.parent === criterion?.id);
  if (criterion === undefined || statement === undefined) {
    throw new Error("criterion fixture requires a statement placed under a criterion");
  }
  await openView(page, fixture, "graph");
  await expect(row(page, statement.id)).toHaveCount(1);
  await expect.poll(() => parentOf(page, statement.id)).toBe(criterion.id);
  expect(await parentOf(page, statement.id)).not.toBe(fixture.key);
};

export const cr03: Scenario = async (page, source) => {
  await requireCapability(page, source, 5);
  const fixture = await source.load("native");
  const canonical = canonicalFixture(fixture);
  expect(canonical.criteria.length).toBeGreaterThan(0);
  await openView(page, fixture, "spec");
  for (const criterion of canonical.criteria) {
    const target = row(page, criterion.id);
    await expect(target).toHaveCount(1);
    await expect(target.locator("[data-node-kind]")).toContainText(/criterion/i);
    await expect(target.locator("[data-node-kind]")).not.toContainText(/requirement/i);
  }
  const total = fixture.statements.length + canonical.criteria.length;
  await expect(
    root(page)
      .getByRole("button", { name: new RegExp(`^Spec\\b.*\\b${total}\\b`) })
      .or(root(page).locator("[data-spec-count]"))
      .first(),
    "Spec count includes criteria beside requirements"
  ).toContainText(String(total));
};

export const cr04: Scenario = async (page, source) => {
  const fixture = await source.load("criteria");
  const readings = fixture.readings ?? [];
  expect(readings.length, "criteria fixture seeds a reading under a decision").toBeGreaterThan(0);
  await openView(page, fixture, "graph");
  await recordInput(page, source);
  for (const reading of readings) {
    const target = row(page, reading.id);
    await expect(target).toHaveCount(1);
    await wholeText(words(target), reading.words);
    if (reading.parent !== undefined) {
      await expect.poll(() => parentOf(page, reading.id)).toBe(reading.parent);
    }
    await expect(target.locator("[data-node-author]")).toContainText(
      reading.author ?? "Synthetic writer"
    );
    await expect(target.locator("[data-node-author]")).not.toContainText("alice");
  }
};

export const cr05: Scenario = async (page, source) => {
  const fixture = await source.load("criteria");
  const reading = fixture.readings?.[0];
  const answeredAsk = fixture.asks.find((item) => item.answer !== undefined);
  if (reading === undefined || answeredAsk === undefined) {
    throw new Error("Decisions reading fixture requires a decision reading and an answered ask");
  }
  await openView(page, fixture, "decisions");
  await expect(row(page, reading.id), "agent decision keeps its reading in Decisions").toHaveCount(
    1
  );
  if (reading.parent !== undefined) {
    await expect.poll(() => parentOf(page, reading.id)).toBe(reading.parent);
  }
  await expect(
    rows(page)
      .and(page.locator('[data-node-type="reading"]'))
      .filter({ has: page.locator(`[data-parent-id=${JSON.stringify(answeredAsk.id)}]`) }),
    "answered ask draws no readings in Decisions"
  ).toHaveCount(0);
};

export const cr06: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("native");
  const canonical = canonicalFixture(fixture);
  const childCheck = canonical.childChecks[0];
  if (childCheck === undefined) throw new Error("native fixture has no child check");
  await openView(page, fixture, "verification");
  const placements = row(page, childCheck.id);
  await expect(placements, "child check stands once under each served statement").toHaveCount(
    childCheck.serves.length
  );
  for (let index = 0; index < childCheck.serves.length; index += 1) {
    const card = placements.nth(index);
    await expect(card).toContainText(childCheck.issue);
    await expect(card.getByRole("link", { name: new RegExp(childCheck.issue) })).toHaveAttribute(
      "href",
      new RegExp(`/issues/${childCheck.issue}`)
    );
  }
  await openView(page, fixture, "graph");
  const underChild = await parentOf(page, childCheck.id);
  expect(underChild, "child check never stands under the child issue's own row").not.toBe(
    childCheck.issue
  );
};

export const cr07: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("native");
  const canonical = canonicalFixture(fixture);
  const childCheck = canonical.childChecks[0];
  const childResult = childCheck?.results[0];
  if (childCheck === undefined || childResult === undefined) {
    throw new Error("native fixture requires a child check with a result");
  }
  await openView(page, fixture, "conversation");
  await expect(
    row(page, childResult.id),
    "Conversation draws no result for child check"
  ).toHaveCount(0);
  for (const view of ["verification", "graph"] as const) {
    await openView(page, fixture, view);
    await expect(row(page, childCheck.id).first()).toBeVisible();
    await expect(
      row(page, childResult.id).first(),
      `${view} draws child check results`
    ).toBeVisible();
  }
};

export const cr08: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("native");
  const canonical = canonicalFixture(fixture);
  const childCheck = canonical.childChecks[0];
  if (childCheck === undefined) throw new Error("native fixture has no child check");
  const coverage = await source.request<components["schemas"]["IssueCoverage"]>(
    "GET",
    `/api/v1/issues/${fixture.key}/coverage`
  );
  if (coverage.spec_artifact_id !== fixture.spec.id || !Array.isArray(coverage.requirements)) {
    throw new Error("coverage fixture has no requirements for its recorded Spec artifact");
  }
  const statements = [...fixture.statements, ...canonical.criteria];
  await openView(page, fixture, "verification");
  for (const served of childCheck.serves) {
    const statement = statements.find((node) => node.id === served);
    if (!statement?.block) throw new Error(`served statement ${served} has no stored block id`);
    const expected = coverage.requirements.find((item) => item.block_id === statement.block);
    expect(expected).toBeDefined();
    if (expected === undefined) {
      throw new Error(`coverage has no requirement for stored block ${statement.block}`);
    }
    await expect(row(page, served)).toContainText(new RegExp(`${expected.checks} check`));
  }
  const childSection = root(page).locator(`[data-child-row=${JSON.stringify(childCheck.issue)}]`);
  await expect(childSection.locator(`[data-node-id=${JSON.stringify(childCheck.id)}]`)).toHaveCount(
    0
  );
};

export const cr09: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("native");
  const canonical = canonicalFixture(fixture);
  const childTask = canonical.childTasks[0];
  if (childTask === undefined) throw new Error("native fixture has no child plan task");
  for (const view of ["graph", "plan"] as const) {
    await openView(page, fixture, view);
    const target = root(page)
      .locator("[data-plan-step], [data-node-row]")
      .filter({ hasText: childTask.issue })
      .filter({ hasText: childTask.words });
    await expect(target, `child plan task stands in ${view}`).toHaveCount(1);
  }
};

export const cr10: Scenario = async (page, source) => {
  await requireCapability(page, source, 5);
  const fixture = await source.load("native");
  expect(fixture.mode).toBe("node");
  const canonical = canonicalFixture(fixture);
  const targetNode = canonical.criterionTargets[0];
  if (targetNode === undefined) throw new Error("native fixture has no criterion target");
  await openView(page, fixture, "conversation");
  await recordInput(page, source);
  const target = row(page, targetNode.id);
  await target.focus();
  const action = target.getByRole("button", { name: "Write a criterion", exact: true });
  await expect(action).toBeVisible();
  await press(source, action);
  const composer = root(page).locator("[data-criterion-composer], [role='dialog']").first();
  await expect(composer).toBeVisible();
  if (targetNode.author !== undefined) {
    await expect(composer, "criterion box names target author").toContainText(targetNode.author);
  }
  await expect(composer, "criterion box names target kind").toContainText(
    new RegExp(targetNode.kind, "i")
  );
  await wholeText(words(target), targetNode.words);
};

export const cr11: Scenario = async (page, source) => {
  await requireCapability(page, source, 5);
  const fixture = await source.load("native");
  const canonical = canonicalFixture(fixture);
  const targetNode = canonical.criterionTargets[0];
  if (targetNode === undefined) throw new Error("native fixture has no criterion target");
  const draft = "Cedar exact criterion words.";
  await openView(page, fixture, "conversation");
  const target = row(page, targetNode.id);
  await target.focus();
  await press(source, target.getByRole("button", { name: "Write a criterion", exact: true }));
  await root(page).getByRole("textbox").last().fill(draft);
  await press(
    source,
    root(page)
      .getByRole("button", { name: /Send|Write|Save/i })
      .last()
  );
  await expect
    .poll(async () => JSON.stringify(await readProperty(source, canonical.nodes)))
    .toContain(draft);
  const nodesRead = JSON.stringify(await readProperty(source, canonical.nodes));
  expect(nodesRead).toContain("criterion");
  expect(nodesRead).toContain(canonical.criterionWrite.author);
};

export const cr11WritePending: Scenario = async (page, source) => {
  await requireCapability(page, source, 5);
  const fixture = await source.load("native");
  const canonical = canonicalFixture(fixture);
  const targetNode = canonical.criterionTargets[0];
  if (targetNode === undefined) throw new Error("native fixture has no criterion target");
  const draft = "Birch pending criterion draft.";
  await openView(page, fixture, "conversation");
  const held = await holdRequest(
    page,
    new RegExp(canonical.criterionWrite.path.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")),
    canonical.criterionWrite.method
  );
  try {
    const target = row(page, targetNode.id);
    await target.focus();
    await press(source, target.getByRole("button", { name: "Write a criterion", exact: true }));
    await root(page).getByRole("textbox").last().fill(draft);
    const submit = root(page)
      .getByRole("button", { name: /Send|Write|Save/i })
      .last();
    await press(source, submit);
    const sent = await held.arrived;
    expect(sent.postData() ?? "", "write carries exact draft words").toContain(draft);
    await expect(
      submit.or(root(page).locator('[aria-busy="true"], [data-pending="true"]')).first()
    ).toBeVisible();
    held.release();
  } finally {
    await held.dispose();
  }
  await expect
    .poll(async () => JSON.stringify(await readProperty(source, canonical.nodes)))
    .toContain(draft);
};

export const cr12: Scenario = async (page, source) => {
  await requireCapability(page, source, 5);
  const fixture = await source.load("native");
  const canonical = canonicalFixture(fixture);
  const targetNode = canonical.criterionTargets[0];
  if (targetNode === undefined) throw new Error("native fixture has no criterion target");
  const draft = "Dune criterion focused past fifty children.";
  await openView(page, fixture, "conversation");
  const target = row(page, targetNode.id);
  await target.focus();
  await press(source, target.getByRole("button", { name: "Write a criterion", exact: true }));
  await root(page).getByRole("textbox").last().fill(draft);
  await press(
    source,
    root(page)
      .getByRole("button", { name: /Send|Write|Save/i })
      .last()
  );
  const created = rows(page)
    .and(page.locator('[data-node-type="criterion"]'))
    .filter({ hasText: draft });
  await expect(created).toHaveCount(1);
  await onScreen(page, created);
};

export const cr13: Scenario = async (page, source) => {
  await requireCapability(page, source, 5);
  await cr13WriteSuccess(page, source);
};

export const cr13WriteSuccess: Scenario = async (page, source) => {
  await requireCapability(page, source, 5);
  const fixture = await source.load("native");
  const canonical = canonicalFixture(fixture);
  const targetNode = canonical.criterionTargets[0];
  if (targetNode === undefined) throw new Error("native fixture has no criterion target");
  const beforeVersion = Number(await readProperty(source, canonical.version));
  const draft = "Elm version-advancing criterion.";
  await openView(page, fixture, "conversation");
  const held = await holdRequest(
    page,
    new RegExp(canonical.criterionWrite.path.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")),
    canonical.criterionWrite.method
  );
  try {
    const target = row(page, targetNode.id);
    await target.focus();
    await press(source, target.getByRole("button", { name: "Write a criterion", exact: true }));
    await root(page).getByRole("textbox").last().fill(draft);
    await press(
      source,
      root(page)
        .getByRole("button", { name: /Send|Write|Save/i })
        .last()
    );
    await held.arrived;
    held.release();
  } finally {
    await held.dispose();
  }
  await expect
    .poll(async () => Number(await readProperty(source, canonical.version)))
    .toBeGreaterThan(beforeVersion);
  await expect(
    root(page)
      .getByText(/changed since/i)
      .first(),
    "earlier approval reads changed since after criterion creation"
  ).toBeVisible();
  const approval = await readProperty(source, canonical.approval);
  expect(JSON.stringify(approval)).not.toContain('"current":true');
};

export const cr14: Scenario = async (page, source) => {
  await requireCapability(page, source, 5);
  await cr14WriteRefused(page, source);
};

export const cr14WriteRefused: Scenario = async (page, source) => {
  await requireCapability(page, source, 5);
  const fixture = await source.load("native");
  const canonical = canonicalFixture(fixture);
  const targetNode = canonical.criterionTargets[0];
  if (targetNode === undefined) throw new Error("native fixture has no criterion target");
  const beforeVersion = Number(await readProperty(source, canonical.version));
  const beforeNodes = await readProperty(source, canonical.nodes);
  const draft = "Fern preserved draft on refusal.";
  await openView(page, fixture, "conversation");
  const routePattern = new RegExp(
    canonical.criterionWrite.path.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")
  );
  const refuse = (route: Route) =>
    route.fulfill({
      status: 400,
      contentType: "application/json",
      body: JSON.stringify({ code: "CRITERION_REFUSED", error: "Synthetic criterion refusal." }),
    });
  await page.route(routePattern, refuse);
  try {
    const target = row(page, targetNode.id);
    await target.focus();
    await press(source, target.getByRole("button", { name: "Write a criterion", exact: true }));
    const textbox = root(page).getByRole("textbox").last();
    await textbox.fill(draft);
    await press(
      source,
      root(page)
        .getByRole("button", { name: /Send|Write|Save/i })
        .last()
    );
    await expect(root(page).locator('[role="alert"], [role="status"]').first()).toContainText(
      "Synthetic criterion refusal."
    );
    await expect(textbox, "refusal keeps the typed draft text").toHaveValue(draft);
  } finally {
    await page.unroute(routePattern, refuse);
  }
  expect(Number(await readProperty(source, canonical.version)), "Spec version unchanged").toBe(
    beforeVersion
  );
  expect(await readProperty(source, canonical.nodes), "no node stored on refusal").toEqual(
    beforeNodes
  );
};

export const cr15: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  expect(fixture.mode).toBe("document");
  const beforeSpec = await source.request("GET", `/api/v1/artifacts/${fixture.spec.id}/text`);
  const writes: string[] = [];
  page.on("request", (request) => {
    if (
      !["GET", "HEAD"].includes(request.method()) &&
      /\/(edits|nodes|operations)(\/|$)/.test(new URL(request.url()).pathname)
    ) {
      writes.push(`${request.method()} ${request.url()}`);
    }
  });
  await openView(page, fixture, "conversation");
  await recordInput(page, source);
  for (const node of [...fixture.asks, ...fixture.comments.slice(0, 1)]) {
    const target = row(page, node.id);
    await expect(target, "document-mode exchange row is drawn").toHaveCount(1);
    await target.focus();
    await expect(
      target
        .getByRole("button", { name: "Write a criterion", exact: true })
        .and(page.locator(':not([aria-disabled="true"]):not(:disabled)')),
      "D1: document-mode owner has no active Write a criterion control"
    ).toHaveCount(0);
  }
  expect(writes, "document-mode owner sends no criterion or document-text write").toEqual([]);
  expect(await source.request("GET", `/api/v1/artifacts/${fixture.spec.id}/text`)).toEqual(
    beforeSpec
  );
};

export const criteriaCases: readonly ScenarioCase[] = [
  { id: "CR-01", run: cr01, base: "pending capability row 5" },
  { id: "CR-02", run: cr02, base: "pending capability row 5" },
  { id: "CR-03", run: cr03, base: "pending capability row 5" },
  { id: "CR-04", run: cr04, base: "fails on readings drawn under decision as agent's words" },
  { id: "CR-05", run: cr05, base: "fails on agent decision readings shown and answered ask none" },
  { id: "CR-06", run: cr06, base: "pending capability row 1" },
  { id: "CR-07", run: cr07, base: "pending capability row 1" },
  { id: "CR-08", run: cr08, base: "pending capability row 1" },
  { id: "CR-09", run: cr09, base: "pending capability row 1" },
  { id: "CR-10", run: cr10, base: "pending capability row 5" },
  { id: "CR-11", run: cr11, base: "pending capability row 5" },
  {
    id: "CR-11",
    state: "criteria/write-pending",
    run: cr11WritePending,
    base: "pending capability row 5",
  },
  { id: "CR-12", run: cr12, base: "pending capability row 5" },
  { id: "CR-13", run: cr13, base: "pending capability row 5" },
  {
    id: "CR-13",
    state: "criteria/write-success",
    run: cr13WriteSuccess,
    base: "pending capability row 5",
  },
  { id: "CR-14", run: cr14, base: "pending capability row 5" },
  {
    id: "CR-14",
    state: "criteria/write-refused",
    run: cr14WriteRefused,
    base: "pending capability row 5",
  },
  {
    id: "CR-15",
    run: cr15,
    base: "fails on Conversation exchange row proving D1 read-only criterion",
  },
];
