import type { components } from "@legion/contracts/dispatch-api";
import { expect, type Frame, type Page } from "@playwright/test";
import { blockFragment } from "../../web/src/features/refs/block-reference";
import { compareTimestamps } from "../../web/src/lib/timestamps";
import { settledValue } from "../settled";
import {
  assertUniqueRendererIds,
  drawnRowPlacements,
  expectSpecItem,
  holdRequest,
  legacyBaseRenderer,
  nodeRow,
  onScreen,
  openView,
  press,
  rendererNodeId,
  root,
  row,
  viewPath,
  wholeText,
  words,
} from "./page";
import { servingHead } from "./plan";
import {
  type OutlineRead,
  PendingCapability,
  type Scenario,
  type ScenarioCase,
  type ScenarioSource,
} from "./scenario-types";

/** A provider that serves no historical tree content refuses the Verification read at a cut with
 *  exactly this answer. Only all three together leave the historical clause pending. */
const HISTORICAL_READ_REFUSED = {
  status: 400,
  code: "INVALID_QUERY",
  error: "v selects historical content, which this route does not serve",
} as const;

/** The display-tree header the current frontend's client sends on every tree read
 *  (`DispatchApiClient#answered`, `web/src/api/client.ts`). */
const TREE_READ_HEADERS = { "Dispatch-Trees": "1" } as const;

/** Sends the canonical Verification tree read at the issue's named cut itself, apart from the
 *  page, and attaches it with the head the provider serves. Only the exact refusal leaves the case
 *  pending on capability row 1; every other answer must be that historical read, which is
 *  returned. */
async function readVerificationAtCut(
  page: Page,
  source: ScenarioSource,
  key: string,
  cut: number
): Promise<OutlineRead> {
  const path = `/api/v2/issues/${encodeURIComponent(key)}/tree?view=verification&frame=1&v=${cut}`;
  const answer = await page.request.get(path, { headers: TREE_READ_HEADERS });
  const status = answer.status();
  const body = await answer.text();
  const parsed: unknown = await answer.json().catch(() => undefined);
  const field = (name: string): unknown =>
    typeof parsed === "object" && parsed !== null ? Reflect.get(parsed, name) : undefined;
  const code = field("code");
  const message = field("error");
  const refused =
    status === HISTORICAL_READ_REFUSED.status &&
    code === HISTORICAL_READ_REFUSED.code &&
    message === HISTORICAL_READ_REFUSED.error;
  const head = await servingHead(page, "Historical Verification read");
  await source.record("capability-1-historical-verification", {
    head,
    request: { method: "GET", path, headers: TREE_READ_HEADERS },
    answer: { status, code: code ?? null, message: message ?? null, body },
    refused,
  });
  if (refused) throw new PendingCapability(1);
  expect(status, `GET ${path} reads Verification at its cut: ${body}`).toBe(200);
  if (!Array.isArray(field("nodes"))) throw new Error(`GET ${path} answered no tree: ${body}`);
  expect(field("view"), "the read at the cut echoes the Verification scope").toBe("verification");
  return parsed as OutlineRead;
}

export const vt01: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  const nodes = [
    ...fixture.statements,
    ...fixture.checks,
    ...fixture.checks.flatMap((check) => check.results),
  ];
  assertUniqueRendererIds(nodes);
  expect(fixture.statements.length, "fixture includes requirements").toBeGreaterThan(0);
  expect(fixture.checks.length, "fixture includes checks").toBeGreaterThan(0);
  expect(
    fixture.checks.some((check) => new Set(check.serves).size >= 2),
    "fixture includes a check serving distinct requirements"
  ).toBe(true);
  const coverage = await source.request<components["schemas"]["IssueCoverage"]>(
    "GET",
    `/api/v1/issues/${fixture.key}/coverage`
  );
  const results = await source.request<components["schemas"]["IssueCheckResults"]>(
    "GET",
    `/api/v1/issues/${fixture.key}/results`
  );
  if (
    coverage.issue !== fixture.key ||
    coverage.spec_artifact_id !== fixture.spec.id ||
    !Array.isArray(coverage.requirements)
  ) {
    throw new Error("coverage has no requirements for the fixture issue's stored Spec");
  }
  if (
    results.issue !== fixture.key ||
    !results.verification_artifact_id ||
    !Array.isArray(results.checks)
  ) {
    throw new Error("results has no checks for the fixture issue's stored Verification");
  }
  expect(coverage.requirements.length, "stored requirements are nonempty").toBeGreaterThan(0);
  expect(results.checks.length, "stored checks are nonempty").toBeGreaterThan(0);
  expect(coverage.requirements.map((item) => item.ref).sort()).toEqual(
    fixture.statements.map((statement) => statement.reference).sort()
  );
  expect(results.checks.map((item) => item.ref).sort()).toEqual(
    fixture.checks.map((check) => check.reference).sort()
  );
  const expectedPlacements: { id: string; parent: string | null; path: string[] }[] = [];
  for (const statement of fixture.statements) {
    if (
      !statement.id ||
      statement.kind !== "requirement" ||
      !statement.block ||
      !statement.reference
    ) {
      throw new Error("requirement fixture lacks a stored identity, block or reference");
    }
    const stored = coverage.requirements.find((item) => item.ref === statement.reference);
    if (stored === undefined) throw new Error(`coverage has no requirement for ${statement.id}`);
    expect(stored.block_id).toBe(statement.block);
    expect(stored.checks).toBe(
      results.checks.filter((check) => check.serves?.includes(stored.ref)).length
    );
    expectedPlacements.push({ id: statement.id, parent: null, path: [statement.id] });
  }
  for (const check of fixture.checks) {
    if (!check.id || !check.block || !check.reference || !check.artifactId)
      throw new Error("check fixture lacks a stored identity, block, reference or document");
    expect(
      check.results.length,
      "fixture includes multiple immutable observations"
    ).toBeGreaterThan(1);
    expect(check.serves.length, "each fixture check serves a requirement").toBeGreaterThan(0);
    const stored = results.checks.find((item) => item.ref === check.reference);
    if (stored === undefined || !Array.isArray(stored.results) || !Array.isArray(stored.serves))
      throw new Error(`results lacks stored observations or serving references for ${check.id}`);
    expect(stored).toMatchObject({
      artifact_id: check.artifactId,
      block_id: check.block,
      issue_key: fixture.key,
    });
    expect(results.verification_artifact_id).toBe(check.artifactId);
    const served = check.serves.map((id) => {
      const statement = fixture.statements.find((node) => node.id === id);
      if (statement === undefined || !statement.reference)
        throw new Error(`served requirement ${id} has no fixture reference`);
      return statement;
    });
    expect([...stored.serves].sort()).toEqual(
      served.map((statement) => statement.reference).sort()
    );
    expect(stored.results.map((result) => result.id).sort()).toEqual(
      check.results.map((result) => result.id).sort()
    );
    for (const result of check.results) {
      if (!result.id || result.parent !== check.id)
        throw new Error(`result ${result.id} has no recorded fixture check parent`);
    }
    for (const result of stored.results) {
      expect(result).toMatchObject({
        check_artifact_id: stored.artifact_id,
        check_block_id: stored.block_id,
        check_issue_key: stored.issue_key,
      });
    }
    for (const statement of served) {
      expectedPlacements.push({
        id: check.id,
        parent: statement.id,
        path: [statement.id, check.id],
      });
      for (const result of stored.results) {
        expectedPlacements.push({
          id: result.id,
          parent: check.id,
          path: [statement.id, check.id, result.id],
        });
      }
    }
  }
  await openView(page, fixture, "verification");
  await expect(root(page).locator("[data-verification-card]")).toHaveCount(
    coverage.requirements.length
  );
  for (const check of fixture.checks) {
    await expect(nodeRow(page, check)).toHaveCount(check.serves.length);
    for (const id of check.serves) {
      const statement = fixture.statements.find((node) => node.id === id);
      if (statement === undefined) throw new Error(`served requirement ${id} has no fixture node`);
      const card = nodeRow(page, statement).and(page.locator("[data-verification-card]"));
      const placed = nodeRow(page, check).and(card.locator("[data-verification-check]"));
      await expect(card).toHaveCount(1);
      await expect(placed).toHaveCount(1);
      await expect(placed).toContainText(check.words);
      await expect(placed.locator("[data-verification-result]")).toHaveCount(check.results.length);
    }
    for (const result of check.results) {
      await expect(
        nodeRow(page, result),
        "every result is present under each placement of its check"
      ).toHaveCount(check.serves.length);
    }
  }
  const canonicalByRenderer = new Map(nodes.map((node) => [rendererNodeId(node), node.id]));
  const canonicalId = (id: string): string => {
    const canonical = canonicalByRenderer.get(id);
    if (canonical === undefined)
      throw new Error(`VT-01 placement: drawn row ${id} has no stored fixture identity`);
    return canonical;
  };
  await expect
    .poll(
      async () => {
        const drawnIds = new Set(
          await root(page)
            .locator(
              "[data-verification-card], [data-verification-check], [data-verification-result]"
            )
            .evaluateAll((elements) =>
              elements.map((element) => element.getAttribute("data-node-id"))
            )
        );
        return (await drawnRowPlacements(page))
          .filter(({ id }) => drawnIds.has(id))
          .map(({ id, parent, path }) =>
            JSON.stringify({
              id: canonicalId(id),
              parent: parent === null ? null : canonicalId(parent),
              path: path.map(canonicalId),
            })
          )
          .sort();
      },
      { message: "VT-01 placement: every result keeps every stored requirement/check path" }
    )
    .toEqual(expectedPlacements.map((placement) => JSON.stringify(placement)).sort());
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
  expect(fixture.statements.length, "proof context includes requirements").toBeGreaterThan(0);
  await openView(page, fixture, "verification");
  for (const statement of fixture.statements) {
    if (!statement.id || statement.kind !== "requirement" || !statement.block || !statement.words)
      throw new Error("proof-context fixture lacks a requirement identity, block or words");
    const context = nodeRow(page, statement).and(page.locator("[data-verification-card]"));
    await expect(context).toHaveCount(1);
    await expect(words(context)).toBeVisible();
    await wholeText(words(context), statement.words);
    const address = `${viewPath(fixture.key, "spec")}${blockFragment(statement.block)}`;
    const destination = new URL(address, page.url()).href;
    const link = context
      .locator("[data-verification-coverage]")
      .getByRole("link", { name: "Open in Spec", exact: true });
    await expect(link, "proof context has one own Open in Spec link").toHaveCount(1);
    await expect(
      link,
      "proof context links to the same requirement's exact Spec address"
    ).toHaveAttribute("href", address);
    await expect(
      context.getByRole("button", { name: /^(?:Edit statement|Keep|Change)$/ })
    ).toHaveCount(0);
    await press(source, link);
    await expect(page).toHaveURL(destination);
    await expectSpecItem(page, statement);
    const target = nodeRow(page, statement);
    await expect(target).toHaveCount(1);
    await expect(words(target)).toBeVisible();
    await wholeText(words(target), statement.words);
    await onScreen(page, target);
    await openView(page, fixture, "verification");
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
  const checksNeverPassed = async () => {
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
  };
  await openView(page, fixture, "verification");
  await checksNeverPassed();
  // The read the view draws its checks from: the frozen base reads the issue's results, and the
  // current frontend reads the canonical tree in Verification's scope.
  const key = encodeURIComponent(fixture.key);
  const escaped = key.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  const readPath = legacyBaseRenderer
    ? `/api/v1/issues/${key}/results`
    : `/api/v2/issues/${key}/tree`;
  const pattern = legacyBaseRenderer
    ? new RegExp(`/api/v1/issues/${escaped}/results(?:[?#]|$)`)
    : new RegExp(`/api/v2/issues/${escaped}/tree\\?(?=(?:[^#]*&)?view=verification(?:[&#]|$))`);
  let failing = true;
  const held = await holdRequest(page, pattern, "GET", async (route) => {
    if (failing) await route.abort("failed");
    else await route.continue();
  });
  let navigations = 0;
  const navigated = (frame: Frame) => {
    if (frame === page.mainFrame()) navigations += 1;
  };
  try {
    await page.reload();
    const sent = await held.arrived;
    const read = new URL(sent.url());
    expect(read.pathname, "the fault is on this frontend's read").toBe(readPath);
    expect(read.searchParams.get("view")).toBe(legacyBaseRenderer ? null : "verification");
    held.release();
    const retry = root(page).getByRole("button", { name: "Retry", exact: true });
    await expect(retry).toBeVisible();
    await expect(root(page).locator('[data-node-state="passed"]')).toHaveCount(0);
    // A busy Retry asks nothing, and the read's own next attempt would answer in its place.
    await expect(retry).not.toHaveAttribute("aria-busy", "true");
    const faulted = [...held.requests];
    await expect
      .poll(() => faulted.map((request) => request.failure()?.errorText ?? null), {
        message: "every attempt of the read failed in the browser",
      })
      .not.toContain(null);
    await source.record("injected-verification-read-fault", {
      read: `${read.pathname}${read.search}`,
      failures: faulted.map((request) => request.failure()?.errorText ?? null),
    });
    const pressed = held.requests.length;
    failing = false;
    page.on("framenavigated", navigated);
    await press(source, retry);
    await expect
      .poll(() => held.requests.length, { message: "Retry sends the read again" })
      .toBeGreaterThan(pressed);
    const retried = held.requests[pressed];
    if (retried === undefined) throw new Error("Retry sent no read");
    expect(retried.url(), "Retry sends the same read").toBe(sent.url());
    const answer = await retried.response();
    expect(answer?.ok(), "the read Retry sent answers").toBe(true);
    await source.record("verification-read-retry", {
      read: `${read.pathname}${read.search}`,
      status: answer?.status() ?? null,
    });
    await checksNeverPassed();
    await expect(retry, "the answered read takes its Retry away").toHaveCount(0);
    await expect(root(page).locator('[data-node-state="passed"]')).toHaveCount(0);
    expect(navigations, "Retry recovers the read without a navigation").toBe(0);
  } finally {
    page.off("framenavigated", navigated);
    await held.dispose();
  }
  // The historical clause reads the Verification document at its named cut. The one check whose
  // words changed after the cut must first draw its changed words on the current page, so a page
  // that drew current content at the cut could not pass for the cut's.
  const evidence = fixture.missingEvidence;
  if (evidence === undefined) throw new Error("missing fixture has no named Verification cut");
  const changed = fixture.checks.filter((check) => check.id === evidence.check.id);
  expect(changed, "the check changed after the cut is one of the issue's checks").toHaveLength(1);
  expect(changed[0]).toMatchObject({
    artifactId: evidence.check.artifactId,
    block: evidence.check.block,
  });
  expect(evidence.atCut, "the check's words at the cut differ from its later words").not.toBe(
    evidence.afterCut
  );
  const current = nodeRow(page, evidence.check);
  await expect(current).toHaveCount(1);
  await current.scrollIntoViewIfNeeded();
  await expect(words(current)).toBeVisible();
  await wholeText(words(current), evidence.afterCut);
  const historicalRead = await readVerificationAtCut(page, source, fixture.key, evidence.cut);
  const atCut = historicalRead.nodes.filter((node) => node.id === evidence.check.id);
  expect(atCut, "the read at the cut holds the changed check once").toHaveLength(1);
  expect(atCut[0]?.text, "the read at the cut holds the check's words then").toContain(
    evidence.atCut
  );
  expect(atCut[0]?.text, "the read at the cut holds none of its later words").not.toContain(
    evidence.afterCut
  );
  await page.goto(`${viewPath(fixture.key, "verification")}&v=${evidence.cut}`);
  const historical = nodeRow(page, evidence.check);
  await expect(historical).toHaveCount(1);
  await historical.scrollIntoViewIfNeeded();
  await expect(words(historical)).toBeVisible();
  await wholeText(words(historical), evidence.atCut);
  await expect(historical, "the check at the cut draws none of its later words").not.toContainText(
    evidence.afterCut
  );
  await checksNeverPassed();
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
  {
    id: "VT-06",
    run: vt06,
    base: "retains current recovery; historical clause pending only on the exact recorded refusal, otherwise asserts the real Verification cut",
  },
  { id: "VT-07", run: vt07, base: "fails on first 50 unfolded results and exact remainder" },
  { id: "VT-08", run: vt08, base: "passes as retained" },
];
