import { expect } from "@playwright/test";
import { chooseAnswer, expectInboxAsk, openView, requireCapability, root, row } from "./page";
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
  const canonical = await source.request("GET", `/api/v1/issues/${fixture.key}/decisions`);
  await source.record("canonical-decisions", canonical);
  await openView(page, fixture, "decisions");
  for (const decision of fixture.decisions) {
    const packet = row(page, decision.id);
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
  const ask = fixture.asks.find((item) => !item.answer);
  if (ask === undefined) throw new Error("shared decision fixture has no open question");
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
  await expect(row(page, ask.id)).toContainText("Amber");
  await expectInboxAsk(page, fixture, ask.id, "Amber");
  await openView(page, fixture, "spec");
  const shaping = fixture.statements[0];
  if (shaping === undefined) throw new Error("shared decision fixture has no shaped statement");
  await expect(
    row(page, shaping.id).locator("[data-spec-because]"),
    "Spec keeps the same canonical decision context"
  ).toContainText(fixture.decisions[0]?.words ?? "");
};

export const di04: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  await openView(page, fixture, "decisions");
  for (const ask of fixture.asks.filter((item) => item.answer)) {
    await expect(row(page, ask.id).locator("[data-ask-body]")).toHaveCount(1);
    await expect(row(page, ask.id)).toContainText(ask.answer ?? "");
    const occurrences = await root(page).evaluate(
      (element, answer) => (element.textContent ?? "").split(answer).length - 1,
      ask.answer ?? ""
    );
    expect(occurrences, "a person's answer is never restated as another decision").toBe(1);
    await expect(row(page, ask.id).locator("[data-decision-level]")).toHaveCount(0);
  }
  for (const decision of fixture.decisions) {
    await expect(row(page, decision.id).locator("[data-node-author]")).not.toContainText("alice");
    await expect(row(page, decision.id)).toContainText("Synthetic writer");
    await expect(row(page, decision.id).getByRole("link")).not.toHaveCount(0);
  }
};

export const decisionCases: readonly ScenarioCase[] = [
  { id: "DI-01", run: di01, base: "fails on shared coherent agent-decision card" },
  { id: "DI-02", run: di02, base: "pending capability row 1" },
  { id: "DI-03", run: di03, base: "fails on real shared Answer action and cross-view context" },
  { id: "DI-04", run: di04, base: "fails on person's whole unrestated shared answer" },
];
