import { expect } from "@playwright/test";
import { settledValue } from "../settled";
import {
  addShapingAsk,
  answeredAskPacket,
  assertUniqueRendererIds,
  chooseAnswer,
  expectAskShapesStatement,
  expectInboxAsk,
  expectSpecColumn,
  nodeRow,
  openView,
  requireCapability,
  root,
  row,
  specShapedBy,
} from "./page";
import type { Scenario, ScenarioCase } from "./scenario-types";

export const DECISION_VARIANTS = [
  "question-waiting-reader",
  "question-waiting-other",
  "question-handed-on",
  "question-declined",
  "question-retracted",
  "question-resolved",
  "question-answered",
  "approval-request",
  "agent-waiting",
  "agent-kept",
  "agent-changed",
  "agent-replaced",
  "agent-proposed",
  "agent-overtaken",
  "agent-reserved",
  "uncertainty-high",
  "uncertainty-medium",
  "uncertainty-low",
  "no-author",
  "no-text-sum",
  "person-decision",
  "restating-block",
] as const;

export const di01: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  assertUniqueRendererIds(fixture.decisions);
  const canonical = await source.request("GET", `/api/v1/issues/${fixture.key}/decisions`);
  await source.record("canonical-decisions", canonical);
  await openView(page, fixture, "decisions");
  for (const decision of fixture.decisions) {
    const packet = nodeRow(page, decision);
    await expect(
      packet.locator("[data-decision-card]"),
      "an agent decision is the shared coherent decision card"
    ).toHaveCount(1);
    await expect(packet).toContainText(decision.words);
    await expect(packet).toContainText(decision.author ?? "Synthetic writer");
    await expect(packet).toContainText("Synthetic measurement may change.");
    await expect(packet.getByRole("button", { name: "Keep", exact: true })).toBeVisible();
    await expect(packet.getByRole("button", { name: "Change", exact: true })).toBeVisible();
  }
};

export const di02: Scenario = async (page, source) => {
  // Reserved/no-author/no-sum controlled records need the supported canonical fixture/read path.
  await requireCapability(page, source, 1);
  const fixture = await source.load("decisions");
  const records = [...fixture.decisions, ...fixture.asks];
  expect(
    DECISION_VARIANTS.filter((variant) => !records.some((record) => record.variant === variant)),
    "every controlled decision variant must have a canonical record"
  ).toEqual([]);
  await openView(page, fixture, "decisions");
  for (const record of records) {
    if (record.variant === "restating-block") {
      await expect(row(page, record.id)).toHaveCount(0);
      continue;
    }
    await expect(row(page, record.id)).toHaveCount(1);
    await expect(row(page, record.id)).toContainText(record.words);
    for (const action of record.actions ?? [])
      await expect(
        row(page, record.id).getByRole("button", { name: action, exact: true })
      ).toBeVisible();
  }
};

export const di03: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  const statement = fixture.statements[0];
  const decision = fixture.decisions[0];
  if (statement === undefined || decision === undefined) {
    throw new Error("shared decision fixture has no shaped statement or recorded decision");
  }
  const ask = await addShapingAsk(fixture, statement);
  assertUniqueRendererIds([...fixture.statements, ...fixture.decisions, ask]);
  await page.goto("/");
  const inbox = page.locator(`[data-inbox-row="${ask.id}"]`);
  await expect(inbox, "the same shaping ask starts in the open Inbox").toHaveCount(1);
  await expect(inbox).toContainText(ask.words);
  await openView(page, fixture, "decisions");
  const packet = nodeRow(page, ask);
  await expect(packet.locator("[data-ask-body]")).toHaveCount(1);
  const answer = "Shapes this statement directly.";
  await packet.getByRole("textbox", { name: "Your answer", exact: true }).fill(answer);
  await chooseAnswer(page, source, ask);
  await expect
    .poll(
      async () =>
        (
          await source.request<{
            ask: { answer: { selected: string[]; text: string | null } | null };
          }>("GET", `/api/v1/asks/${ask.id}`)
        ).ask.answer
    )
    .toMatchObject({ selected: ["Amber"], text: answer });
  await expectAskShapesStatement(fixture, statement, ask);
  await page.reload();
  await expect(packet).toHaveCount(1);
  await expect(packet).toContainText(ask.words);
  await expect(packet).toContainText("Amber");
  await expect(packet).toContainText(answer);
  await expectInboxAsk(page, fixture, ask.id, "Amber");
  await openView(page, fixture, "spec");
  await expect(nodeRow(page, statement)).toContainText(statement.words);
  const column = await expectSpecColumn(page, statement);
  const { provenance } = specShapedBy(page, statement, ask);
  await expect(provenance, "the statement keeps this ask's own Spec packet").toHaveCount(1);
  await expect(provenance, "Spec keeps the same canonical decision context").toContainText(answer);
  await expect(column).toContainText(decision.words);
};

export const di04: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  assertUniqueRendererIds([...fixture.decisions, ...fixture.asks]);
  const answered = fixture.asks.filter((item) => item.answer !== undefined);
  if (answered.length === 0) throw new Error("words-only fixture has no stored answer");
  await openView(page, fixture, "decisions");
  for (const ask of answered) {
    const answer = ask.answer;
    if (answer === undefined || answer.trim() === "") {
      throw new Error(`words-only fixture ask ${ask.id} has no nonempty stored answer`);
    }
    const packet = answeredAskPacket(page, ask.id);
    await expect(row(page, ask.id)).toHaveCount(1);
    await expect(packet.body).toHaveCount(1);
    await expect(packet.answer).toBeVisible();
    await expect(packet.answer).toContainText(answer);
    const occurrences = await settledValue(
      "visible recorded-answer occurrences",
      async () => (await root(page).innerText()).split(answer).length - 1
    );
    expect(occurrences, "a person's answer is never restated as another decision").toBe(1);
    await expect(packet.levels, "a person's answer carries no decision level").toHaveCount(0);
  }
  for (const decision of fixture.decisions) {
    const packet = nodeRow(page, decision);
    await expect(packet).toHaveCount(1);
    await expect(packet.locator("[data-node-author]")).not.toContainText("alice");
    await expect(packet).toContainText("Synthetic writer");
    await expect(packet.getByRole("link")).not.toHaveCount(0);
  }
};

export const decisionCases: readonly ScenarioCase[] = [
  { id: "DI-01", run: di01, base: "fails on shared coherent agent-decision card" },
  { id: "DI-02", run: di02, base: "pending capability row 1" },
  { id: "DI-03", run: di03, base: "fails on real shared Answer action and cross-view context" },
  { id: "DI-04", run: di04, base: "fails on person's whole unrestated shared answer" },
];
