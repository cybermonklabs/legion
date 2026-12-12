import { expect } from "@playwright/test";
import { answerAsk } from "../api";
import {
  addShapingAsk,
  assertUniqueRendererIds,
  expectAskShapesStatement,
  expectInboxAsk,
  expectSpecColumn,
  expectSpecItem,
  legacyBaseRenderer,
  nodeRow,
  openView,
  press,
  specDecisionRow,
  specProvenance,
  specShapedBy,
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
  await expectSpecItem(page, statement);
  const { provenance, link: sourceLink } = specShapedBy(page, statement, decision);
  await expect(provenance, "the statement names its shaping decision once").toHaveCount(1);
  await expect(
    provenance,
    "the statement keeps its recorded shaping decision within the item"
  ).toContainText(decision.words);
  await expect(sourceLink, "the named decision has one link to it").toHaveCount(1);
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
  await expectSpecItem(page, statement);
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
  const column = await expectSpecColumn(page, absent);
  await expect(
    column,
    "known missing provenance is told without a fabricated decision"
  ).toContainText(/No (?:recorded |shaping )?decision/i);
  await expect(
    column.locator("[data-spec-decision], [data-spec-source], [data-decision-card], a"),
    "a provenance-free statement's own column draws no placeholder decision"
  ).toHaveCount(0);
  await expect(
    nodeRow(page, absent).locator("[data-decision-card], [data-spec-because] a"),
    "a provenance-free statement's own row draws no fabricated decision"
  ).toHaveCount(0);
};

export const sp05: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  const statement = fixture.statements[0];
  if (statement === undefined) throw new Error("Spec action fixture lacks its statement");
  const ask = await addShapingAsk(fixture, statement);
  assertUniqueRendererIds([...fixture.statements, ask]);
  // At most the base's 32-character informed-decision chip, so the base draws these words whole.
  const initialAnswer = "Shapes this statement first.";
  await answerAsk(ask.id, {
    expected_edited_at: null,
    selected: ["Amber"],
    text: initialAnswer,
  });
  await expectAskShapesStatement(fixture, statement, ask);
  await openView(page, fixture, "spec");
  await expect(nodeRow(page, statement)).toContainText(statement.words);
  await expectSpecColumn(page, statement);
  const { provenance, link: packetLink } = specShapedBy(page, statement, ask);
  await expect(provenance, "the statement names its own shaping ask once").toHaveCount(1);
  await expect(provenance).toContainText(initialAnswer);
  // The base lists additional decisions as informed-by links in the statement's own line, each
  // to its own page address; the page adds `?issue_page=new` to the link it draws.
  const askPath = `/issues/${fixture.key}/asks/${ask.id}`;
  const link = legacyBaseRenderer
    ? provenance
        .locator("[data-spec-because-link], [data-spec-informed]")
        .and(
          page.locator(
            `[href=${JSON.stringify(askPath)}], [href^=${JSON.stringify(`${askPath}?`)}]`
          )
        )
    : packetLink;
  await expect(link, "the shaping ask has one link of its own").toHaveCount(1);
  await expect(link, "a statement exposes its canonical shaping decision").toHaveAttribute(
    "href",
    /.+/
  );
  await press(source, link);
  if (legacyBaseRenderer) {
    await expect
      .poll(() => new URL(page.url()).pathname, {
        message: "the Spec link opens the shaping ask's own address",
      })
      .toBe(askPath);
  }
  const packet = nodeRow(page, ask);
  await expect(packet, "the Spec link lands on the same shaping ask").toHaveCount(1);
  await expect(packet).toBeVisible();
  await expect(packet).toContainText(ask.words);
  await expect(packet).toContainText(initialAnswer);
  await expect(packet).toContainText("Amber");
  await expect(packet.locator("[data-ask-body]")).toHaveCount(1);
  await press(source, packet.getByRole("button", { name: "Change answer", exact: true }));
  await expect(packet.getByRole("radio", { name: "Amber", exact: true })).toBeChecked();
  await press(source, packet.getByRole("radio", { name: "Birch", exact: true }));
  const changedAnswer = "Shapes this statement again.";
  await packet.getByRole("textbox", { name: "Your answer", exact: true }).fill(changedAnswer);
  await press(source, packet.getByRole("button", { name: "Save answer", exact: true }));
  await expect
    .poll(
      async () =>
        (
          await source.request<{
            ask: { answer: { selected: string[]; text: string | null } | null };
          }>("GET", `/api/v1/asks/${ask.id}`)
        ).ask.answer
    )
    .toMatchObject({ selected: ["Birch"], text: changedAnswer });
  await page.reload();
  await expect(packet).toHaveCount(1);
  await expect(packet).toContainText(ask.words);
  await expect(packet).toContainText("Birch");
  await expect(packet).toContainText(changedAnswer);
  await expectAskShapesStatement(fixture, statement, ask);
  await openView(page, fixture, "spec");
  await expect(nodeRow(page, statement)).toContainText(statement.words);
  await expectSpecColumn(page, statement);
  await expect(provenance).toHaveCount(1);
  await expect(provenance).toContainText(changedAnswer);
  await expect(link).toHaveCount(1);
  await expectInboxAsk(page, fixture, ask.id, "Birch");
};

export const specCases: readonly ScenarioCase[] = [
  { id: "SP-01", run: sp01, base: "passes as retained statement with its shaping decision" },
  { id: "SP-02", run: sp02, base: "passes as retained" },
  { id: "SP-03", run: sp03, base: "fails on recorded decision words and author beside statement" },
  { id: "SP-04", run: sp04, base: "fails on honest missing-provenance line" },
  { id: "SP-05", run: sp05, base: "fails on canonical shared decision action reached from Spec" },
];
