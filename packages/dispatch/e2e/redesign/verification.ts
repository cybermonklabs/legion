import type { components } from "@legion/contracts/dispatch-api";
import { encodeBlockId } from "@legion/contracts/dispatch-block-ref";
import { expect } from "@playwright/test";
import { compareTimestamps } from "../../web/src/lib/timestamps";
import { settledValue } from "../settled";
import {
  assertUniqueRendererIds,
  nodeRow,
  openView,
  parentOf,
  press,
  rendererNodeId,
  root,
  row,
  wholeText,
  words,
} from "./page";
import type { Scenario, ScenarioCase } from "./scenario-types";

export const vt01: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  assertUniqueRendererIds([...fixture.statements, ...fixture.checks]);
  await source.request("GET", `/api/v1/issues/${fixture.key}/coverage`);
  await source.request("GET", `/api/v1/issues/${fixture.key}/results`);
  await openView(page, fixture, "verification");
  for (const check of fixture.checks) {
    expect(
      check.results.length,
      "fixture includes multiple immutable observations"
    ).toBeGreaterThan(1);
    if (check.serves.length > 0)
      await expect(nodeRow(page, check)).toHaveCount(check.serves.length);
    for (const statement of check.serves) {
      const served = fixture.statements.find((node) => node.id === statement);
      if (served === undefined)
        throw new Error(`served statement ${statement} has no fixture node`);
      const block = served.block;
      if (!block) throw new Error(`served statement ${statement} has no stored block id`);
      const fragment = `#b-${encodeBlockId(block)}`;
      const placed = nodeRow(page, check).filter({
        has: page.locator(`[data-node-parent-line] [href*=${JSON.stringify(fragment)}]`),
      });
      await expect(nodeRow(page, served)).toHaveCount(1);
      await expect(placed.or(nodeRow(page, check)).first()).toContainText(check.words);
    }
    for (const result of check.results) {
      await expect(
        row(page, result.id),
        "every result is present under each placement of its check"
      ).toHaveCount(check.serves.length);
      await expect.poll(() => parentOf(page, result.id)).toBe(rendererNodeId(check));
    }
  }
};

export const vt02: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  assertUniqueRendererIds([...fixture.statements, ...fixture.checks]);
  await openView(page, fixture, "verification");
  const statement = fixture.statements[0];
  const check = fixture.checks[0];
  const result = check?.results[0];
  if (statement === undefined || check === undefined || result === undefined)
    throw new Error("nested-flow fixture lacks a complete evidence chain");
  await wholeText(words(nodeRow(page, statement)), statement.words);
  const boxes = await Promise.all(
    [statement, check, result].map((node) => words(nodeRow(page, node).first()).boundingBox())
  );
  const [requirementBox, checkBox, resultBox] = boxes;
  expect(requirementBox).not.toBeNull();
  expect(checkBox).not.toBeNull();
  expect(resultBox).not.toBeNull();
  if (!requirementBox || !checkBox || !resultBox)
    throw new Error("evidence text has no visible box");
  expect(
    checkBox.y,
    "check text follows requirement text, never a parallel column"
  ).toBeGreaterThanOrEqual(requirementBox.y + requirementBox.height);
  expect(checkBox.x).toBeGreaterThan(requirementBox.x);
  expect(resultBox.y).toBeGreaterThanOrEqual(checkBox.y + checkBox.height);
  expect(resultBox.x).toBeGreaterThanOrEqual(checkBox.x);
};

export const vt03: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  assertUniqueRendererIds([
    ...fixture.statements,
    ...fixture.checks,
    ...fixture.checks.flatMap((check) => check.results),
  ]);
  const statement = fixture.statements[1];
  if (statement === undefined || statement.kind !== "requirement" || statement.block !== "r-two") {
    throw new Error("displayed-flow fixture lacks its second requirement r-two");
  }
  const check = fixture.checks.find((item) => item.serves.includes(statement.id));
  const results = check?.results
    .map((node) => {
      if (node.time === undefined)
        throw new Error(`evidence result ${node.id} has no recorded time`);
      return { node, time: node.time };
    })
    .sort((left, right) => compareTimestamps(right.time, left.time));
  const result = results?.[0]?.node;
  if (check === undefined || result === undefined) {
    throw new Error("displayed-flow fixture lacks a requirement, its serving check or its result");
  }
  if (result.parent !== check.id)
    throw new Error(`result ${result.id} has no recorded check parent`);
  await openView(page, fixture, "verification");
  await expect(root(page).locator("[data-verification-card]")).toHaveCount(
    fixture.statements.length
  );
  await expect(
    root(page).locator(
      "[data-spec-cell]:visible, [data-spec-because]:visible, [data-spec-head]:visible"
    ),
    "Verification has no visible Spec shaping-decision/provenance region, even when stacked"
  ).toHaveCount(0);

  const requirement = nodeRow(page, statement).and(page.locator("[data-verification-card]"));
  const placedCheck = nodeRow(page, check).and(requirement.locator("[data-verification-check]"));
  const placedResult = placedCheck.locator(
    `[data-verification-result][data-node-id=${JSON.stringify(rendererNodeId(result))}]`
  );
  const chain = [
    { node: statement, item: requirement },
    { node: check, item: placedCheck },
    { node: result, item: placedResult },
  ];
  for (const { node, item } of chain) {
    await expect(item).toHaveCount(1);
    await expect(words(item)).toBeVisible();
    await wholeText(words(item), node.words);
  }
  const [requirementBox, checkBox, resultBox] = await settledValue(
    "displayed requirement/check/result flow",
    () => Promise.all(chain.map(({ item }) => words(item).boundingBox()))
  );
  expect(requirementBox).not.toBeNull();
  expect(checkBox).not.toBeNull();
  expect(resultBox).not.toBeNull();
  if (!requirementBox || !checkBox || !resultBox)
    throw new Error("evidence text has no visible box");
  for (const box of [requirementBox, checkBox, resultBox]) {
    expect(box.width).toBeGreaterThan(0);
    expect(box.height).toBeGreaterThan(0);
  }
  expect(checkBox.y, "check text follows its requirement").toBeGreaterThanOrEqual(
    requirementBox.y + requirementBox.height
  );
  expect(checkBox.x).toBeGreaterThan(requirementBox.x);
  expect(resultBox.y, "result text follows its check").toBeGreaterThanOrEqual(
    checkBox.y + checkBox.height
  );
  expect(resultBox.x).toBeGreaterThanOrEqual(checkBox.x);
};

export const vt04: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  assertUniqueRendererIds(fixture.statements);
  await openView(page, fixture, "verification");
  for (const statement of fixture.statements) {
    const context = nodeRow(page, statement);
    await expect(
      context.getByRole("link", { name: "Open in Spec", exact: true }),
      "proof context links to the same node in Spec"
    ).toHaveAttribute("href", /.+/);
    await expect(
      context.getByRole("button", { name: /^(?:Edit statement|Keep|Change)$/ })
    ).toHaveCount(0);
  }
};

export const vt05: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  expect(
    fixture.checks.some((check) => new Set(check.serves).size >= 2),
    "VT-05 fixture must hold a check serving at least two distinct requirements"
  ).toBe(true);
  assertUniqueRendererIds([...fixture.statements, ...fixture.checks]);
  const coverage = await source.request<components["schemas"]["IssueCoverage"]>(
    "GET",
    `/api/v1/issues/${fixture.key}/coverage`
  );
  if (coverage.spec_artifact_id !== fixture.spec.id || !Array.isArray(coverage.requirements)) {
    throw new Error("coverage fixture has no requirements for its recorded Spec artifact");
  }
  await openView(page, fixture, "verification");
  for (const check of fixture.checks)
    await expect(nodeRow(page, check)).toHaveCount(check.serves.length);
  for (const statement of fixture.statements) {
    if (!statement.block) throw new Error(`statement ${statement.id} has no stored block id`);
    const expected = coverage.requirements.find((item) => item.block_id === statement.block);
    expect(expected).toBeDefined();
    if (expected === undefined) {
      throw new Error(`coverage has no requirement for stored block ${statement.block}`);
    }
    const card = nodeRow(page, statement).and(page.locator("[data-verification-card]"));
    await expect(card).toHaveCount(1);
    const checks = card.locator("[data-verification-check]");
    await expect(checks).toHaveCount(expected.checks);
    const expectedCheckIds = fixture.checks
      .filter((check) => check.serves.includes(statement.id))
      .map((check) => rendererNodeId(check))
      .sort();
    await expect
      .poll(() =>
        checks.evaluateAll((nodes) => nodes.map((node) => node.getAttribute("data-node-id")).sort())
      )
      .toEqual(expectedCheckIds);
  }
};

export const vt06: Scenario = async (page, source) => {
  const fixture = await source.load("missing");
  assertUniqueRendererIds([...fixture.statements, ...fixture.checks]);
  await openView(page, fixture, "verification");
  for (const check of fixture.checks) {
    await expect(nodeRow(page, check).first()).toHaveCount(1);
    await expect(
      nodeRow(page, check)
        .first()
        .locator("[data-node-state]")
        .filter({ hasText: /^Passed$/ }),
      "missing, historical, changed or retracted evidence is never Passed"
    ).toHaveCount(0);
  }
  const pattern = `**/api/v*/issues/${fixture.key}/results*`;
  await page.route(pattern, (route) => route.abort("failed"));
  await page.reload();
  await expect(root(page).getByRole("button", { name: "Retry", exact: true })).toBeVisible();
  await expect(root(page).locator('[data-node-state="passed"]')).toHaveCount(0);
  await page.unroute(pattern);
  const version = await source.request<{ versions?: { number: number }[] }>(
    "GET",
    `/api/v1/artifacts/${fixture.spec.id}`
  );
  const cut = version.versions?.at(-1)?.number;
  expect(cut, "historical evidence case uses an actual stored cut").toBeDefined();
  await page.goto(`/issues/${fixture.key}/verification?v=${cut}&issue_page=new`);
  await expect(root(page).locator('[data-node-state="passed"]')).toHaveCount(0);
};

export const vt07: Scenario = async (page, source) => {
  const fixture = await source.load("results");
  await openView(page, fixture, "verification");
  for (const check of fixture.checks) {
    const total = check.total ?? check.results.length;
    const visible = check.results.slice(0, 50);
    for (const result of visible)
      await expect(row(page, result.id), "the first 50 results start unfolded").toHaveCount(
        check.serves.length
      );
    if (total > 50) {
      const more = root(page)
        .getByRole("button", {
          name: new RegExp(`(?:next 50|50 more).*${total - 50}.*(?:left|remain)`, "i"),
        })
        .first();
      await press(source, more);
    }
    for (const result of check.results)
      await expect(row(page, result.id)).toHaveCount(check.serves.length);
  }
};

export const vt08: Scenario = async (page, source) => {
  const fixture = await source.load("results");
  const namedCommit = fixture.namedCommit;
  expect(namedCommit).toBe("a".repeat(40));
  if (namedCommit === undefined)
    throw new Error("selector fixture has no independently expected eligible commit");
  const canonical = await source.request("GET", `/api/v1/issues/${fixture.key}/results`);
  await source.record("eligible-result-selector-input", canonical);
  await openView(page, fixture, "verification");
  await expect(root(page).locator("[data-verification-commit]")).toContainText(
    namedCommit.slice(0, 8)
  );
  await expect(root(page).locator("[data-verification-commit]")).not.toContainText("bbbbbbbb");
};

export const verificationCases: readonly ScenarioCase[] = [
  { id: "VT-01", run: vt01, base: "fails on every result present under its check" },
  { id: "VT-02", run: vt02, base: "fails on whole text in nested vertical flow" },
  { id: "VT-03", run: vt03, base: "fails on absence of parallel content columns" },
  { id: "VT-04", run: vt04, base: "fails on proof-context Open in Spec link" },
  { id: "VT-05", run: vt05, base: "passes as retained" },
  { id: "VT-06", run: vt06, base: "passes as retained" },
  { id: "VT-07", run: vt07, base: "fails on first 50 unfolded results and exact remainder" },
  { id: "VT-08", run: vt08, base: "passes as retained" },
];
