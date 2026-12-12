import type { components } from "@legion/contracts/dispatch-api";
import { expect, type Locator, type Route } from "@playwright/test";
import {
  lensGraphHref,
  lensNodeId,
} from "../../web/src/features/issue-page/lenses-view/lens-model";
import type { FilterView } from "../../web/src/features/issue-page/outline/outline-source";
import { LENS_CHAIN_LENGTH } from "../fixtures/redesign/lens-chain";
import { checkHostNegative } from "./host-readiness";
import {
  assertUniqueRendererIds,
  canonicalFixture,
  expectSpecItem,
  holdRequest,
  legacyBaseRenderer,
  nodeRow,
  onScreen,
  openActualDocument,
  openView,
  parentOf,
  press,
  readOutlineWalk,
  recordInput,
  requireCapability,
  root,
  row,
  rows,
  specItem,
  wholeText,
  words,
} from "./page";
import {
  type ExpectedLens,
  PendingCapability,
  type Scenario,
  type ScenarioCase,
  type ScenarioFixture,
} from "./scenario-types";

const FILTER_VIEWS: readonly FilterView[] = ["spec", "verification", "decisions", "plan"];
const RAW_REFERENCE_TOKENS = [
  /\blens_block\b/,
  /\blens_kind\b/,
  /\btriggered_by\b/,
  /\bconstrained_by\b/,
  /\bprevented_by\b/,
  /\bhas_kind\b/,
] as const;

function lensData(fixture: ScenarioFixture) {
  if (fixture.lenses === undefined) {
    throw new Error("lenses fixture must supply lenses, risks and constraints");
  }
  return fixture.lenses;
}

function lensButton(container: Locator): Locator {
  return container.getByRole("button", { name: /^Lens$/i });
}

function lensesOnTarget(records: readonly ExpectedLens[], targetSuffix: string): ExpectedLens[] {
  return records.filter((item) => item.on.endsWith(targetSuffix));
}

export const li01: Scenario = async (page, source) => {
  const fixture = await source.load("lenses");
  const lenses = lensData(fixture);
  const comment = fixture.comments[0];
  const statement = fixture.statements[0];
  if (comment === undefined || statement === undefined) {
    throw new Error("lens placement fixture lacks comment or statement");
  }
  const commentLenses = lensesOnTarget(lenses.records, `/comment/${comment.id}`);
  expect(commentLenses).toHaveLength(2);
  await openView(page, fixture, "conversation");
  await recordInput(page, source);
  const drawnConversation = await rows(page).evaluateAll((nodes) =>
    nodes.map((node) => node.getAttribute("data-node-id"))
  );
  const firstPos = drawnConversation.indexOf(commentLenses[0]?.id ?? "");
  const secondPos = drawnConversation.indexOf(commentLenses[1]?.id ?? "");
  expect(firstPos, "first lens drawn under comment in Conversation").toBeGreaterThanOrEqual(0);
  expect(secondPos, "second lens follows first in invocation order").toBeGreaterThan(firstPos);
  await expect.poll(() => parentOf(page, commentLenses[0]?.id ?? "")).toBe(comment.id);

  await openView(page, fixture, "graph");
  const statementLenses = lensesOnTarget(lenses.records, "/spec#b-r-one");
  for (const lens of statementLenses) {
    await expect(row(page, lens.id)).toHaveCount(1);
    await expect.poll(() => parentOf(page, lens.id)).toBe(statement.id);
  }

  await openActualDocument(page, source, fixture);
  const docLenses = lensesOnTarget(lenses.records, `/artifact/${fixture.resource.slug}`);
  for (const lens of docLenses) {
    await expect(root(page).locator(`[data-node-id=${JSON.stringify(lens.id)}]`)).toHaveCount(1);
  }
};

export const li02: Scenario = async (page, source) => {
  const fixture = await source.load("lenses");
  const lenses = lensData(fixture);
  const onStatement = lensesOnTarget(lenses.records, "/spec#b-r-one")[0];
  const onConstraint = lenses.records.find((item) => item.on.startsWith("dispatch://constraint/"));
  const onComment = lensesOnTarget(lenses.records, `/comment/${fixture.comments[0]?.id ?? ""}`)[0];
  if (onStatement === undefined || onConstraint === undefined || onComment === undefined) {
    throw new Error("lens membership fixture lacks statement, constraint or comment lens");
  }
  await openView(page, fixture, "conversation");
  await expect(row(page, onComment.id), "Conversation draws lenses under exchanges").toHaveCount(1);
  await expect(
    row(page, onStatement.id),
    "lens never drags an unproduced statement into Conversation"
  ).toHaveCount(0);
  await expect(
    row(page, onConstraint.id),
    "lens never drags a constraint into Conversation"
  ).toHaveCount(0);

  await openView(page, fixture, "graph");
  await expect(row(page, onStatement.id), "Graph draws lens on unproduced requirement").toHaveCount(
    1
  );
  await expect(row(page, onConstraint.id), "Graph draws lens on constraint").toHaveCount(1);
};

export const li03: Scenario = async (page, source) => {
  const fixture = await source.load("lenses");
  const lenses = lensData(fixture);
  const withVerdict = lenses.records.find((item) => item.verdict !== null);
  const withoutVerdict = lenses.records.find((item) => item.verdict === null);
  if (withVerdict === undefined || withoutVerdict === undefined) {
    throw new Error("lens display fixture requires one lens with verdict and one without");
  }
  await openView(page, fixture, "graph");
  for (const lens of [withVerdict, withoutVerdict]) {
    const target = row(page, lens.id);
    await expect(target).toHaveCount(1);
    await wholeText(target.locator("[data-lens-kind-words]").first(), lens.kindWords);
    await expect(target).toContainText(lens.verdict ?? "No verdict yet");
    if (lens.author !== undefined) {
      await expect(target.locator("[data-node-author]")).toContainText(lens.author);
    }
    if (lens.time !== undefined) {
      await expect(target.locator("time").first()).toHaveAttribute("datetime", lens.time);
    }
  }
};

export const li04: Scenario = async (page, source) => {
  const fixture = await source.load("lenses");
  const lenses = lensData(fixture);
  const withFindings = lenses.records.find((item) => item.findings.length > 0);
  if (withFindings === undefined) throw new Error("lens fixture has no findings");
  await openView(page, fixture, "graph");
  for (const finding of withFindings.findings) {
    const target = row(page, finding.id);
    await expect(target).toHaveCount(1);
    await wholeText(words(target), finding.words);
    await expect.poll(() => parentOf(page, finding.id)).toBe(withFindings.id);
  }
};

export const li05: Scenario = async (page, source) => {
  const fixture = await source.load("lenses");
  const lenses = lensData(fixture);
  const covered = lenses.risks.find((item) => item.checks.length > 0);
  const uncovered = lenses.risks.find((item) => item.checks.length === 0);
  if (covered === undefined || uncovered === undefined) {
    throw new Error("risk fixture requires one covered and one uncovered risk");
  }
  await openView(page, fixture, "graph");
  for (const risk of [covered, uncovered]) {
    const target = row(page, risk.id);
    await expect(target).toHaveCount(1);
    await expect.poll(() => parentOf(page, risk.id)).toBe(risk.lens);
    await expect(target).toContainText(risk.words);
    await expect(target).toContainText(risk.warning);
    await expect(target).toContainText(risk.prevention);
  }
  await expect(row(page, uncovered.id)).toContainText("Prevented by nothing");
  for (const checkId of covered.checks) {
    const block = fixture.checks.find((check) => check.id === checkId)?.block;
    if (!block) throw new Error(`preventing check ${checkId} has no stored block id`);
    await expect(row(page, covered.id)).toContainText(block);
  }
};

export const li06: Scenario = async (page, source) => {
  await requireCapability(page, source, 6);
  const fixture = await source.load("chain");
  const chain = lensData(fixture).chain;
  if (chain === undefined || chain.length < LENS_CHAIN_LENGTH) {
    throw new Error("chain fixture requires all 60 stacked lenses");
  }
  const chainReads: string[] = [];
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (
      request.method() === "GET" &&
      url.pathname === "/api/v2/lenses" &&
      url.searchParams.has("chain")
    ) {
      chainReads.push(url.href);
    }
  });
  await openView(page, fixture, "graph");
  const opener = root(page)
    .getByRole("button", { name: /the whole chain/i })
    .or(root(page).getByRole("link", { name: /the whole chain/i }))
    .first();
  await expect(opener, "node lens chain beyond 50 exposes 'the whole chain'").toBeVisible();
  await press(source, opener);
  await expect.poll(() => chainReads.length).toBe(1);
  const chainPanel = root(page).locator("[data-lens-chain-view], [role='dialog']").first();
  await expect(chainPanel).toBeVisible();
  for (const item of chain) {
    await expect(
      chainPanel.locator(
        `[data-lens-id=${JSON.stringify(item.id)}], [data-node-id=${JSON.stringify(item.id)}]`
      ),
      `whole chain draws lens ${item.id} including tail past 50`
    ).toHaveCount(1);
  }
  expect(chainReads, "chain view loads its whole 60-lens chain in one request").toHaveLength(1);
};

export const li07: Scenario = async (page, source) => {
  const fixture = await source.load("lenses");
  const onAnchored = lensesOnTarget(
    lensData(fixture).records,
    `/comment/${fixture.anchored.id}`
  )[0];
  if (onAnchored === undefined) throw new Error("fixture has no lens on anchored comment");
  await openView(page, fixture, "conversation");
  await expect(
    row(page, onAnchored.id),
    "lens on text comment never becomes an outline row"
  ).toHaveCount(0);
  const thread = page.locator(`[data-margin-item=${JSON.stringify(fixture.anchored.id)}]`);
  await expect(thread).toContainText(onAnchored.kindWords);
};

export const li08: Scenario = async (page, source) => {
  const fixture = await source.load("lenses");
  const statement = fixture.statements[0];
  if (statement === undefined) throw new Error("lens fixture has no Spec statement");
  assertUniqueRendererIds(fixture.statements);
  let pending = false;
  for (const view of FILTER_VIEWS) {
    const hostPending = await checkHostNegative(page, source, fixture, view, "li-08", async () => {
      await expect(
        rows(page).and(page.locator('[data-node-type="lens"]')),
        `filter ${view} draws no lens rows`
      ).toHaveCount(0);
      return { lensRows: 0 };
    });
    pending ||= hostPending;
  }
  await openView(page, fixture, "spec");
  await expect(nodeRow(page, statement), "Spec draws its own statements").toHaveCount(1);
  if (pending) throw new PendingCapability(1);
};

export const li09: Scenario = async (page, source) => {
  const fixture = await source.load("lenses");
  const constraint = lensData(fixture).constraints[0];
  if (constraint === undefined) throw new Error("lenses fixture has no constraint");
  await openView(page, fixture, "graph");
  const target = row(page, constraint.id);
  await expect(target).toHaveCount(1);
  await expect.poll(() => parentOf(page, constraint.id)).toBeNull();
  await wholeText(words(target), constraint.words);
  if (constraint.author !== undefined) {
    await expect(target.locator("[data-node-author]")).toContainText(constraint.author);
  }
  if (constraint.time !== undefined) {
    await expect(target.locator("time").first()).toHaveAttribute("datetime", constraint.time);
  }
};

export const li10: Scenario = async (page, source) => {
  const fixture = await source.load("lenses");
  const statement = fixture.statements[0];
  const constraint = lensData(fixture).constraints[0];
  if (
    statement === undefined ||
    constraint === undefined ||
    statement.id.trim() === "" ||
    constraint.id.trim() === "" ||
    constraint.reference.trim() === "" ||
    constraint.words.trim() === ""
  ) {
    throw new Error("constraint binding fixture lacks statement or constraint identity or words");
  }
  expect(lensNodeId(constraint.reference), "constraint reference names its exact node").toBe(
    constraint.id
  );
  assertUniqueRendererIds(fixture.statements);
  const walk = await readOutlineWalk(source, fixture.key, "graph");
  expect(
    walk.some((answer) =>
      answer.tuples.some(
        (tuple) =>
          tuple.kind === "constrained_by" &&
          tuple.from.id === statement.id &&
          tuple.to.id === constraint.id
      )
    ),
    "the API records this statement constrained_by this constraint"
  ).toBe(true);
  const constraintHref = lensGraphHref(fixture.key, constraint.reference);
  for (const view of ["spec", "graph"] as const) {
    await openView(page, fixture, view);
    const statementRow = nodeRow(page, statement);
    await expect(statementRow, `the bound statement has one row in ${view}`).toHaveCount(1);
    let target = statementRow;
    if (!legacyBaseRenderer) {
      if (view === "spec") {
        await expectSpecItem(page, statement);
        target = specItem(page, statement).locator(
          `:scope > :not([data-spec-because]) > [data-node-row][data-node-id=${JSON.stringify(statement.id)}] + [data-constrained-by]`
        );
      } else {
        target = statementRow.locator(
          "xpath=parent::*[@data-node-renderer]/following-sibling::*[1][@data-constrained-by]"
        );
      }
    }
    await expect(target, `the statement owns one constraint scope in ${view}`).toHaveCount(1);
    await expect(target).toContainText("Constrained by");
    const chip = target.getByRole("link", { name: constraint.words, exact: true });
    await expect(chip, `the bound constraint has one chip in ${view}`).toHaveCount(1);
    await expect(chip).toHaveAttribute("href", constraintHref);
    await expect(chip, `Constrained by chip appears on ${view}`).toBeVisible();
    if (view === "graph") {
      await press(source, chip);
      const constraintRow = row(page, constraint.id);
      await expect(constraintRow, "Graph draws the exact bound constraint once").toHaveCount(1);
      await onScreen(page, constraintRow);
    }
  }
};

export const li11: Scenario = async (page, source) => {
  const fixture = await source.load("lenses");
  const lenses = lensData(fixture);
  const statement = fixture.statements[0];
  const check = fixture.checks[0];
  const result = check?.results[0];
  const decision = fixture.decisions[0];
  const ask = fixture.asks[0];
  const comment = fixture.comments[0];
  const lens = lenses.records[0];
  const finding = lens?.findings[0];
  const risk = lenses.risks[0];
  const constraint = lenses.constraints[0];
  await openView(page, fixture, "graph");
  for (const node of [
    statement,
    check,
    result,
    decision,
    ask,
    comment,
    lens,
    finding,
    risk,
    constraint,
  ]) {
    if (node === undefined) continue;
    const target = row(page, node.id).first();
    await target.focus();
    await expect(lensButton(target), `Lens control stands on kind ${node.kind}`).toBeVisible();
  }
  await openView(page, fixture, "conversation");
  const thread = page.locator(`[data-margin-item=${JSON.stringify(fixture.anchored.id)}]`);
  await expect(lensButton(thread), "Lens control stands on margin thread").toBeVisible();
};

export const li12: Scenario = async (page, source) => {
  await requireCapability(page, source, 6);
  const fixture = await source.load("lenses");
  const comment = fixture.comments[0];
  if (comment === undefined) throw new Error("catalogue fixture has no comment");
  let reads = 0;
  page.on("request", (request) => {
    if (request.method() === "GET" && new URL(request.url()).pathname === "/api/v2/lens-kinds") {
      reads += 1;
    }
  });
  await openView(page, fixture, "conversation");
  const target = row(page, comment.id);
  await target.focus();
  await press(source, lensButton(target));
  await expect(page.getByRole("menuitem", { name: /Pre-mortem|pre-mortem/i })).toBeVisible();
  await page.keyboard.press("Escape");
  await press(source, lensButton(target));
  await expect(page.getByRole("menuitem", { name: /Pre-mortem|pre-mortem/i })).toBeVisible();
  expect(reads, "catalogue is read once and cached across menu opens").toBe(1);
};

export const li12CatalogueLoading: Scenario = async (page, source) => {
  await requireCapability(page, source, 6);
  const fixture = await source.load("lenses");
  const comment = fixture.comments[0];
  if (comment === undefined) throw new Error("catalogue loading fixture has no comment");
  const held = await holdRequest(page, "**/api/v2/lens-kinds*", "GET");
  try {
    await openView(page, fixture, "conversation");
    const target = row(page, comment.id);
    await target.focus();
    await press(source, lensButton(target));
    await held.arrived;
    const menu = page.getByRole("menu");
    await expect(menu).toBeVisible();
    await expect(menu, "held catalogue shows loading, never an empty menu").toContainText(
      /Loading/i
    );
    held.release();
    await expect(menu.getByRole("menuitem").first()).toBeVisible();
    await page.keyboard.press("Escape");
    await press(source, lensButton(target));
    expect(held.requests, "second open sends no second catalogue read").toHaveLength(1);
  } finally {
    await held.dispose();
  }
};

export const li12CatalogueFailed: Scenario = async (page, source) => {
  await requireCapability(page, source, 6);
  const fixture = await source.load("lenses");
  const comment = fixture.comments[0];
  if (comment === undefined) throw new Error("catalogue failure fixture has no comment");
  const fail = (route: Route) => route.abort("failed");
  await page.route("**/api/v2/lens-kinds*", fail);
  await openView(page, fixture, "conversation");
  const target = row(page, comment.id);
  await target.focus();
  await press(source, lensButton(target));
  const menu = page.getByRole("menu");
  await expect(menu).toBeVisible();
  const retry = menu.getByRole("button", { name: "Retry", exact: true });
  await expect(retry, "failed catalogue shows reason and Retry, not an empty menu").toBeVisible();
  await page.unroute("**/api/v2/lens-kinds*", fail);
  await press(source, retry);
  await expect(menu.getByRole("menuitem").first()).toBeVisible();
};

export const li13: Scenario = async (page, source) => {
  await requireCapability(page, source, 6);
  const fixture = await source.load("native");
  const canonical = canonicalFixture(fixture);
  const beforeSpec = await source.request("GET", `/api/v1/artifacts/${fixture.spec.id}/text`);
  const invokes: string[] = [];
  page.on("request", (request) => {
    if (
      request.method() === "POST" &&
      /\/api\/v2\/issues\/[^/]+\/lenses$/.test(new URL(request.url()).pathname)
    ) {
      invokes.push(request.url());
    }
  });
  for (const target of canonical.lensTargets) {
    await openView(page, fixture, target.view);
    const node = row(page, target.id).first();
    await node.focus();
    await press(source, lensButton(node));
    await press(source, page.getByRole("menuitem").first());
    const read = await source.request<components["schemas"]["NodeLenses"]>(
      "GET",
      `/api/v2/lenses?on=${encodeURIComponent(target.reference)}`
    );
    expect(
      (read.lenses ?? []).length,
      `invoked lens reads back for kind ${target.kind}`
    ).toBeGreaterThan(0);
  }
  expect(invokes.length).toBeGreaterThanOrEqual(canonical.lensTargets.length);
  expect(
    await source.request("GET", `/api/v1/artifacts/${fixture.spec.id}/text`),
    "invoking lenses writes no document text"
  ).toEqual(beforeSpec);
};

export const li14: Scenario = async (page, source) => {
  await requireCapability(page, source, 6);
  const fixture = await source.load("paging");
  const branch = fixture.branch;
  if (branch === undefined) throw new Error("paging fixture has no 50-child branch");
  await openView(page, fixture, "conversation");
  const target = row(page, branch.root);
  await target.focus();
  await press(source, lensButton(target));
  await press(source, page.getByRole("menuitem").first());
  const created = rows(page).and(page.locator('[data-node-type="lens"]')).last();
  await onScreen(page, created);
  // onScreen awaited the created lens; its stored node identity is fixed for this row.
  const id = await created.getAttribute("data-node-id");
  expect(id).toBeTruthy();
  if (id !== null) {
    await expect.poll(() => parentOf(page, id)).toBe(branch.root);
  }
};

export const li14InvokeSuccessOutline: Scenario = async (page, source) => {
  await requireCapability(page, source, 6);
  const fixture = await source.load("ordinary");
  const comment = fixture.comments[0];
  if (comment === undefined) throw new Error("outline invoke fixture has no comment");
  await openView(page, fixture, "conversation");
  const held = await holdRequest(page, new RegExp(`/api/v2/issues/${fixture.key}/lenses$`), "POST");
  try {
    const target = row(page, comment.id);
    await target.focus();
    await press(source, lensButton(target));
    await press(source, page.getByRole("menuitem").first());
    await held.arrived;
    await expect(target).toContainText(/Examining/i);
    held.release();
    const created = rows(page).and(page.locator('[data-node-type="lens"]')).last();
    await onScreen(page, created);
  } finally {
    await held.dispose();
  }
};

export const li15: Scenario = async (page, source) => {
  await requireCapability(page, source, 6);
  const fixture = await source.load("ordinary");
  const statement = fixture.statements[0];
  if (statement === undefined) throw new Error("filter invoke fixture has no statement");
  await openView(page, fixture, "spec");
  const target = row(page, statement.id);
  await target.focus();
  await press(source, lensButton(target));
  await press(source, page.getByRole("menuitem").first());
  const status = target
    .locator('[role="status"]')
    .or(root(page).locator('[role="status"]'))
    .first();
  await expect(status, "filter shows one status sentence with a link to Graph").toBeVisible();
  await expect(status.getByRole("link")).toHaveAttribute("href", /\/graph/);
  await expect(target, "focus stays on the origin row in a filter").toBeFocused();
  await expect(rows(page).and(page.locator('[data-node-type="lens"]'))).toHaveCount(0);
};

export const li15InvokeSuccessFilter: Scenario = async (page, source) => {
  await requireCapability(page, source, 6);
  const fixture = await source.load("ordinary");
  const statement = fixture.statements[0];
  if (statement === undefined) throw new Error("filter invoke fixture has no statement");
  await openView(page, fixture, "spec");
  const held = await holdRequest(page, new RegExp(`/api/v2/issues/${fixture.key}/lenses$`), "POST");
  try {
    const target = row(page, statement.id);
    await target.focus();
    await press(source, lensButton(target));
    await press(source, page.getByRole("menuitem").first());
    await held.arrived;
    held.release();
    const status = root(page).locator('[role="status"]').first();
    await expect(status).toBeVisible();
    await expect(status.getByRole("link")).toHaveAttribute("href", /\/graph/);
    await expect(target, "focus remains on the filter row after invoke succeeds").toBeFocused();
  } finally {
    await held.dispose();
  }
};

export const li16: Scenario = async (page, source) => {
  await requireCapability(page, source, 6);
  await li16Refusal(page, source);
  await li16GoneTarget(page, source);
};

export const li16Refusal: Scenario = async (page, source) => {
  await requireCapability(page, source, 6);
  const fixture = await source.load("ordinary");
  const comment = fixture.comments[0];
  if (comment === undefined) throw new Error("refusal fixture has no comment");
  await openView(page, fixture, "conversation");
  await expect(rows(page).and(page.locator('[data-node-type="lens"]'))).toHaveCount(0);
  const routePattern = new RegExp(`/api/v2/issues/${fixture.key}/lenses$`);
  const refuse = (route: Route) =>
    route.fulfill({
      status: 400,
      contentType: "application/json",
      body: JSON.stringify({ code: "LENS_REFUSED", error: "Synthetic canonical lens refusal." }),
    });
  await page.route(routePattern, refuse);
  try {
    const target = row(page, comment.id);
    await target.focus();
    await press(source, lensButton(target));
    await press(source, page.getByRole("menuitem").first());
    await expect(root(page).locator('[role="alert"], [role="status"]').first()).toContainText(
      "Synthetic canonical lens refusal."
    );
    await expect(rows(page).and(page.locator('[data-node-type="lens"]'))).toHaveCount(0);
    await expect(target).toBeFocused();
  } finally {
    await page.unroute(routePattern, refuse);
  }
};

export const li16GoneTarget: Scenario = async (page, source) => {
  await requireCapability(page, source, 6);
  const fixture = await source.load("lenses");
  const deletable = lensData(fixture).records[0];
  if (deletable === undefined) throw new Error("gone-target fixture has no deletable lens");
  await openView(page, fixture, "graph");
  const target = row(page, deletable.id);
  await expect(target, "target lens stands in Graph before deletion").toHaveCount(1);
  const beforeUrl = page.url();
  const expectedBefore = lensData(fixture).records.length;
  const held = await holdRequest(page, new RegExp(`/api/v2/issues/${fixture.key}/lenses$`), "POST");
  try {
    await target.focus();
    await press(source, lensButton(target));
    await press(source, page.getByRole("menuitem").first());
    await held.arrived;
    // Second client deletes the target while Examining is held.
    await source.request(
      "POST",
      `/api/v1/issues/${fixture.key}/nodes/${encodeURIComponent(deletable.reference)}/state`,
      { state: "gone" }
    );
    held.release();
    await expect(root(page).locator('[role="alert"], [role="status"]').first()).toContainText(
      /gone|deleted|removed/i
    );
    await expect(root(page)).not.toContainText(/Examining/i);
    await expect(rows(page).and(page.locator('[data-node-type="lens"]'))).toHaveCount(
      expectedBefore
    );
    expect(page.url(), "reader stays in the same view after gone target").toBe(beforeUrl);
  } finally {
    await held.dispose();
  }
};

export const li17: Scenario = async (page, source) => {
  await requireCapability(page, source, 6);
  await li17InvokePending(page, source);
};

export const li17InvokePending: Scenario = async (page, source) => {
  await requireCapability(page, source, 6);
  const fixture = await source.load("ordinary");
  const comment = fixture.comments[0];
  if (comment === undefined) throw new Error("pending invoke fixture has no comment");
  await openView(page, fixture, "conversation");
  const held = await holdRequest(page, new RegExp(`/api/v2/issues/${fixture.key}/lenses$`), "POST");
  try {
    const target = row(page, comment.id);
    await target.focus();
    await press(source, lensButton(target));
    await press(source, page.getByRole("menuitem").first());
    await held.arrived;
    await expect(target, "Examining stays on target row while pending").toContainText(/Examining/i);
    // Repeated input while pending must send no second invocation.
    await page.keyboard.press("Enter");
    expect(held.requests, "repeated input sends no second invocation").toHaveLength(1);
    held.release();
    const created = rows(page).and(page.locator('[data-node-type="lens"]')).last();
    await onScreen(page, created);
  } finally {
    await held.dispose();
  }
  const stored = await source.request<components["schemas"]["NodeLenses"]>(
    "GET",
    `/api/v2/lenses?on=${encodeURIComponent(`dispatch://${fixture.key}/comment/${comment.id}`)}`
  );
  expect((stored.lenses ?? []).length, "one stored lens produced").toBe(1);
};

export const li18: Scenario = async (page, source) => {
  const fixture = await source.load("lenses");
  await openView(page, fixture, "graph");
  await recordInput(page, source);
  const details = page.getByTestId("desktop-margin-shell").or(page.getByRole("complementary"));
  await expect(details.first(), "Details sidebar stands beside the issue").toBeVisible();
  const references = details
    .locator("[data-references], section")
    .filter({ hasText: /Referenced by|References/i })
    .first();
  await expect(
    references,
    "Details shows references for lenses, findings, risks and constraints"
  ).toBeVisible();
  const text = (await references.innerText()).trim();
  for (const raw of RAW_REFERENCE_TOKENS) {
    expect(text, `Details references must not expose raw token ${raw.source}`).not.toMatch(raw);
  }
  if (fixture.detailsBaseline !== undefined && source.surface.width === 1440) {
    // Details and its references are visible; measure the established sidebar width.
    const box = await details.first().boundingBox();
    expect(box).not.toBeNull();
    if (box !== null) {
      expect(
        Math.abs(box.width - (fixture.detailsBaseline[0]?.width ?? box.width))
      ).toBeLessThanOrEqual(2);
    }
  }
};

export const li19: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  await requireCapability(page, source, 6);
  const fixture = await source.load("native");
  const canonical = canonicalFixture(fixture);
  for (const view of ["conversation", "graph"] as const) {
    await openView(page, fixture, view);
    await recordInput(page, source);
    const memo = page.locator("[data-memo-surface]");
    await expect(memo).toHaveAttribute("data-memo-node-id", canonical.memo.id);
    await memo.focus();
    await expect(lensButton(memo), `memo surface carries Lens control in ${view}`).toBeVisible();
    await press(source, lensButton(memo));
    await press(source, page.getByRole("menuitem").first());
    const memoLens = memo.locator("[data-memo-lens]").last();
    await onScreen(page, memoLens);
    await expect(row(page, canonical.memo.id), "memo never becomes an outline row").toHaveCount(0);
  }
};

export const li20: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  await requireCapability(page, source, 6);
  const fixture = await source.load("native");
  const canonical = canonicalFixture(fixture);
  for (const view of FILTER_VIEWS) {
    await openView(page, fixture, view);
    const memo = page.locator("[data-memo-surface]");
    await expect(memo).toBeVisible();
    await memo.focus();
    await press(source, lensButton(memo));
    await press(source, page.getByRole("menuitem").first());
    const status = memo
      .locator('[role="status"]')
      .or(root(page).locator('[role="status"]'))
      .first();
    await expect(status).toBeVisible();
    await expect(status.getByRole("link")).toHaveAttribute("href", /\/graph/);
    await expect(memo, "focus remains on memo in a filter").toBeFocused();
    await expect(rows(page).and(page.locator('[data-node-type="lens"]'))).toHaveCount(0);
    await expect(row(page, canonical.memo.id)).toHaveCount(0);
  }
};

export const lensCases: readonly ScenarioCase[] = [
  { id: "LI-01", run: li01, base: "fails on lenses drawn under target node in invocation order" },
  { id: "LI-02", run: li02, base: "fails on lens membership in Conversation vs Graph" },
  {
    id: "LI-03",
    run: li03,
    base: "fails on whole lens kind words, verdict or No verdict yet, author and time",
  },
  { id: "LI-04", run: li04, base: "fails on findings nested under their lens" },
  {
    id: "LI-05",
    run: li05,
    base: "fails on risks with warning, prevention and Prevented by nothing",
  },
  { id: "LI-06", run: li06, base: "pending capability row 6" },
  { id: "LI-07", run: li07, base: "fails on lens on text comment standing in margin thread" },
  { id: "LI-08", run: li08, base: "passes as retained" },
  { id: "LI-09", run: li09, base: "fails on top-level constraint rows in Graph" },
  { id: "LI-10", run: li10, base: "fails on Constrained by chips on bound statements" },
  {
    id: "LI-11",
    run: li11,
    base: "fails on Lens control across every drawn kind and margin thread",
  },
  { id: "LI-12", run: li12, base: "pending capability row 6" },
  {
    id: "LI-12",
    state: "lenses/catalogue-loading",
    run: li12CatalogueLoading,
    base: "pending capability row 6",
  },
  {
    id: "LI-12",
    state: "lenses/catalogue-failed",
    run: li12CatalogueFailed,
    base: "pending capability row 6",
  },
  { id: "LI-13", run: li13, base: "pending capability row 6" },
  { id: "LI-14", run: li14, base: "pending capability row 6" },
  {
    id: "LI-14",
    state: "lenses/invoke-success, outline",
    run: li14InvokeSuccessOutline,
    base: "pending capability row 6",
  },
  { id: "LI-15", run: li15, base: "pending capability row 6" },
  {
    id: "LI-15",
    state: "lenses/invoke-success, filter",
    run: li15InvokeSuccessFilter,
    base: "pending capability row 6",
  },
  { id: "LI-16", run: li16, base: "pending capability row 6" },
  {
    id: "LI-16",
    state: "lenses/invoke-refused-gone, refusal",
    run: li16Refusal,
    base: "pending capability row 6",
  },
  {
    id: "LI-16",
    state: "lenses/invoke-refused-gone, gone target",
    run: li16GoneTarget,
    base: "pending capability row 6",
  },
  { id: "LI-17", run: li17, base: "pending capability row 6" },
  {
    id: "LI-17",
    state: "lenses/invoke-pending",
    run: li17InvokePending,
    base: "pending capability row 6",
  },
  {
    id: "LI-18",
    run: li18,
    base: "fails on plain-word Details references for lens/finding/risk/constraint",
  },
  { id: "LI-19", run: li19, base: "pending capability rows 1 and 6" },
  { id: "LI-20", run: li20, base: "pending capability rows 1 and 6" },
];
