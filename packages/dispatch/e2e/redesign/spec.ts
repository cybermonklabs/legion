import { expect } from "@playwright/test";
import {
  assertUniqueRendererIds,
  chooseAnswer,
  expectInboxAsk,
  nodeRow,
  openView,
  press,
  root,
  specDecisionRow,
  specProvenance,
  wholeText,
  words,
} from "./page";
import type { Scenario, ScenarioCase } from "./scenario-types";

export const sp01: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  const statement = fixture.statements[0];
  const decision = fixture.decisions[0];
  if (statement === undefined || decision === undefined)
    throw new Error("Spec fixture must hold a recorded shaping tie");
  assertUniqueRendererIds([...fixture.statements, ...fixture.decisions]);
  await source.request("GET", `/api/v1/issues/${fixture.key}/decisions`);
  await openView(page, fixture, "spec");
  await wholeText(words(nodeRow(page, statement)), statement.words);
  const provenance = nodeRow(page, statement).locator("[data-spec-because]");
  await expect(
    provenance,
    "the statement keeps its recorded shaping decision within the item"
  ).toContainText(decision.words);
  const sourceLink = provenance.getByRole("link").first();
  await expect(sourceLink).toHaveAttribute("href", /.+/);
  await press(source, sourceLink);
  await expect(specDecisionRow(page, decision)).toBeVisible();
  await page.goBack();
  await expect(nodeRow(page, statement)).toBeVisible();
};

export const sp02: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  const statement = fixture.statements[0];
  if (statement === undefined) throw new Error("shared requirement fixture has no statement");
  assertUniqueRendererIds(fixture.statements);
  const changed = "Zinnia changed requirement words.";
  await openView(page, fixture, "spec");
  await source.request("POST", `/api/v1/artifacts/${fixture.spec.id}/edits`, {
    ops: [{ find: statement.words, op: "replace", with: changed }],
  });
  await expect
    .poll(async () =>
      JSON.stringify(await source.request("GET", `/api/v1/artifacts/${fixture.spec.id}/text`))
    )
    .toContain(changed);
  await expect(nodeRow(page, statement)).toContainText(changed);
  for (const view of ["verification", "spec"] as const) {
    await openView(page, fixture, view);
    await expect(nodeRow(page, statement)).toHaveCount(1);
    await expect(nodeRow(page, statement)).toContainText(changed);
    await page.reload();
    await expect(nodeRow(page, statement)).toContainText(changed);
  }
};

export const sp03: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  const statement = fixture.statements[0];
  const decision = fixture.decisions[0];
  if (statement === undefined || decision === undefined)
    throw new Error("Spec fixture has no shaping decision");
  assertUniqueRendererIds([...fixture.statements, ...fixture.decisions]);
  await openView(page, fixture, "spec");
  const packet = nodeRow(page, statement);
  await expect(words(packet)).toContainText(statement.words);
  await expect(words(packet)).not.toContainText(decision.words);
  const provenance = specProvenance(page, statement, decision);
  await expect(provenance).toHaveCount(1);
  await expect(provenance).toContainText(decision.words);
  await expect(provenance).toContainText(decision.author ?? "Synthetic writer");
  await expect(provenance).not.toContainText("alice");
};

export const sp04: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  const absent = fixture.statements[1];
  if (absent === undefined) throw new Error("Spec fixture has no provenance-free statement");
  assertUniqueRendererIds(fixture.statements);
  await source.request("GET", `/api/v1/issues/${fixture.key}/decisions`);
  await openView(page, fixture, "spec");
  await expect(nodeRow(page, absent)).toContainText(absent.words);
  await expect(
    nodeRow(page, absent),
    "known missing provenance is told without a fabricated decision"
  ).toContainText(/No (?:recorded |shaping )?decision/i);
  await expect(
    nodeRow(page, absent).locator("[data-decision-card], [data-spec-because] a")
  ).toHaveCount(0);
};

export const sp05: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  const statement = fixture.statements[0];
  const ask = fixture.asks.find((item) => !item.answer);
  if (statement === undefined || ask === undefined)
    throw new Error("Spec action fixture lacks its statement or question");
  assertUniqueRendererIds(fixture.statements);
  await openView(page, fixture, "spec");
  const link = nodeRow(page, statement)
    .getByRole("link", { name: /decision|Cedar/i })
    .first();
  await expect(link, "a statement exposes its canonical shaping decision").toHaveAttribute(
    "href",
    /.+/
  );
  await press(source, link);
  await openView(page, fixture, "decisions");
  await chooseAnswer(page, source, ask.id);
  await expect
    .poll(
      async () =>
        (
          await source.request<{ ask: { answer: { selected: string[] } | null } }>(
            "GET",
            `/api/v1/asks/${ask.id}`
          )
        ).ask.answer?.selected
    )
    .toEqual(["Amber"]);
  await page.reload();
  await expect(root(page)).toContainText("Amber");
  await expectInboxAsk(page, fixture, ask.id, "Amber");
};

export const specCases: readonly ScenarioCase[] = [
  { id: "SP-01", run: sp01, base: "passes as retained statement with its shaping decision" },
  { id: "SP-02", run: sp02, base: "passes as retained" },
  { id: "SP-03", run: sp03, base: "fails on recorded decision words and author beside statement" },
  { id: "SP-04", run: sp04, base: "fails on honest missing-provenance line" },
  { id: "SP-05", run: sp05, base: "fails on canonical shared decision action reached from Spec" },
];
