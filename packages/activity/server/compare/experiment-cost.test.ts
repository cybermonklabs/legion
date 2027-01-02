import { expect, test } from "bun:test";
import type { Model } from "../model";
import { iso, withSelection } from "../selection";
import type { Experiment, ExperimentSource } from "../surfaces/experiment/contract";
import { readExperimentWithCost } from "../surfaces/experiment/read";
import {
  costHour,
  day,
  experimentModel,
  fixtureProject,
  hour,
  measured,
  prepared,
  read as readItem,
  recordStored,
} from "../surfaces/experiment/read.fixture";
import { experimentSurface } from "../surfaces/experiment/storage";
import type { NativeCost } from "./method";
import { type ComparisonAnswer, type ItemNumbers, type ItemSource, readComparison } from "./read";

const experiment = "forest-exp-a";
const before = { ref: experiment, from: day.from, to: day.from + 4 * hour };
const after = { ref: experiment, from: before.to, to: before.to + 4 * hour };
const request = { baseline: before, compared: after, changeAt: before.to };

const windowsOf = ({ from, to }: { from: number; to: number }) => [
  { from, to },
  ...[0, 1, 2, 3].map((index) => ({ from: from + index * hour, to: from + (index + 1) * hour })),
];

/** The grader counts 5 more point theorems in each hour, over a standing 0 the hour before. */
function gradedModel() {
  const model = experimentModel();
  model.db.run("DELETE FROM experiment_memberships WHERE session_id <> 'measured'");
  recordStored(model, {
    readings: [-1, 0, 1, 2, 3, 4, 5, 6, 7].map((index) => ({
      at: day.from + index * hour + 1,
      step: index + 1,
      values: { "checked.points": 5 * (index + 1) },
    })),
  });
  return model;
}

function costModel(usd: number | null) {
  const model = gradedModel();
  prepared(model, experimentSurface, "g", day.to);
  for (let index = 0; index < 8; index++) {
    const price = index % 4 === 0 ? usd : 0;
    costHour(model, measured, day.from + index * hour, price ?? 0, price === null ? 1 : 0);
  }
  return model;
}

function nativeRead(model: Model, ref: string, from: number, to: number) {
  return withSelection(
    model,
    { scope: { kind: "experiments", ids: [ref] }, window: { from: iso(from), to: iso(to) } },
    (selected) => readExperimentWithCost(model.db, selected, { project: fixtureProject })
  );
}

function itemSource({
  observedAt,
  reason,
  version = null,
  publishedAt = null,
}: ExperimentSource & { version?: string | null; publishedAt?: string | null }): ItemSource {
  return { observed_at: observedAt, reason, version, published_at: publishedAt };
}

function numbersOf(item: Experiment, canonical?: NativeCost): ItemNumbers {
  return {
    proofs: {
      points: { added: item.proofs.points.added, reason: item.proofs.points.reason },
      functions: { added: item.proofs.functions.added, reason: item.proofs.functions.reason },
    },
    merged_pulls: { merges: item.mergedPulls.merges, reason: item.mergedPulls.reason },
    cost: {
      usd: item.cost?.usd ?? null,
      usd_unknown: item.cost?.usdReason ?? null,
      ...(canonical === undefined ? {} : { canonical }),
    },
    total: {
      open_ms: null,
      open_ms_unknown: "Agent time is outside this cost fixture.",
      parts: { work: item.total.parts?.work ?? null },
      parts_unknown: [],
      parts_may_include: [],
      tools: [],
      tools_unknown: null,
      tools_work_unknown: null,
    },
    roles: [],
    sources: {
      sessions: itemSource(item.sources.sessions),
      calls: itemSource(item.sources.calls),
      merges: itemSource(item.sources.merges),
      grades: itemSource(item.sources.grades),
      record: itemSource(item.sources.record),
    },
  };
}

const nativeItems = (model: Model) => async (ref: string, from: number, to: number) => {
  const { item, canonicalCost } = nativeRead(model, ref, from, to);
  return numbersOf(item, canonicalCost);
};

const pointsPerDollar = (answer: ComparisonAnswer) =>
  answer.measures.find(({ measure }) => measure === "points_per_dollar");
const noGraderMinimum = "There is no measured minimum for grader counts.";

const shownUsd = (answer: ComparisonAnswer, index: number) => {
  const selection = answer.selections[index];
  return [selection?.usd, ...(selection?.periods.map((period) => period.usd) ?? [])];
};

function expectInOrder(reason: string | null | undefined, first: string, second: string) {
  const text = reason ?? "";
  expect(text).toContain(first);
  expect(text).toContain(second);
  expect(text.indexOf(first)).toBeLessThan(text.indexOf(second));
}

function internalCostKeys(value: unknown): string[] {
  const found: string[] = [];
  JSON.parse(JSON.stringify(value), (key, member) => {
    if (key === "canonical" || key === "micros" || key === "displayed") found.push(key);
    return member;
  });
  return found;
}

for (const [stored, usd, rate, cause] of [
  [0.0000005, 0.000001, 20_000_000, null],
  [-0.0000005, null, null, "a negative model cost in the source"],
  [0.000001, 0.000001, 20_000_000, null],
  [8_589_934_592, null, null, "8,589,934,592"],
  [null, null, null, "1 model call with no price"],
] as const) {
  const description = stored === null ? "an unpriced model call" : `a stored cost of ${stored} USD`;
  test(`the Experiment item, the native comparison and the public comparison agree on ${description}`, async () => {
    using model = costModel(stored);
    const native = await readComparison(nativeItems(model), request);
    const published = await readComparison(
      async (ref, from, to) => numbersOf(readItem(model, { from, to }, [ref])),
      request
    );
    const shown = [usd, usd, 0, 0, 0];

    const itemReasons = [before, after].map((selection) => {
      const windows = windowsOf(selection).map(({ from, to }) =>
        nativeRead(model, selection.ref, from, to)
      );
      expect(windows.map(({ item }) => item.cost?.usd)).toEqual(shown);
      if (cause !== null) {
        for (const { item, canonicalCost } of windows.slice(0, 2)) {
          expect(item.tools.state).toBe("costed");
          expect(canonicalCost.micros).toBeNull();
          expect(canonicalCost.reason).toContain(cause);
          expect(item.cost?.usdReason).toBe(canonicalCost.reason);
        }
      }
      return windows.map(({ item }) => item.cost?.usdReason ?? null);
    });
    for (const answer of [native, published]) {
      for (const [index, [whole, ...periods]] of itemReasons.entries()) {
        expect(shownUsd(answer, index)).toEqual(shown);
        expect(answer.selections[index]?.usd_reason).toBe(whole);
        expect(answer.selections[index]?.periods.map((period) => period.usd_reason)).toEqual(
          periods
        );
      }
      const measure = pointsPerDollar(answer);
      expect([measure?.baseline, measure?.compared]).toEqual([rate, rate]);
      if (rate === null) {
        expect(measure).toMatchObject({
          baseline_reason: itemReasons[0]?.[0],
          compared_reason: itemReasons[1]?.[0],
          verdict: "not_verifiable",
          reason: noGraderMinimum,
        });
      } else {
        const spreadReason =
          "The spread is unknown: the period from 2026-12-26T01:00:00Z to 2026-12-26T02:00:00Z has no value (The model cost in the window is 0, and the measure divides by it.).";
        expect(measure).toMatchObject({
          baseline_reason: null,
          compared_reason: null,
          difference: 0,
          verdict: "not_verifiable",
          spread: null,
          spread_reason: spreadReason,
          reason: noGraderMinimum,
          detection_rate: null,
          detection_rate_reason: "The detection rate has not been measured.",
        });
      }
    }
    expect(internalCostKeys(native)).toEqual([]);
  });
}

test("the native comparison divides by the native read's micro-dollars and shows the item's USD", async () => {
  using model = costModel(0.000001);
  const answer = await readComparison(async (ref, from, to) => {
    const { item, canonicalCost } = nativeRead(model, ref, from, to);
    return numbersOf(
      item,
      canonicalCost.micros === 1n
        ? { displayed: 0.000004, micros: 4n, reason: null }
        : canonicalCost
    );
  }, request);

  expect(shownUsd(answer, 0)).toEqual([0.000001, 0.000001, 0, 0, 0]);
  expect(shownUsd(answer, 1)).toEqual([0.000001, 0.000001, 0, 0, 0]);
  expect(pointsPerDollar(answer)).toMatchObject({
    baseline: 5_000_000,
    baseline_reason: null,
    compared: 5_000_000,
    compared_reason: null,
  });
  expect(internalCostKeys(answer)).toEqual([]);
});

test("the native comparison gives the native read's cost reason after the calls source's short read", async () => {
  using model = gradedModel();
  const answer = await readComparison(nativeItems(model), request);
  const rate = pointsPerDollar(answer);

  expect(shownUsd(answer, 0)).toEqual([null, null, null, null, null]);
  expect(shownUsd(answer, 1)).toEqual([null, null, null, null, null]);
  expect([rate?.baseline, rate?.compared, rate?.verdict]).toEqual([null, null, "not_verifiable"]);
  for (const reason of [
    answer.selections[0].usd_reason,
    answer.selections[1].usd_reason,
    rate?.baseline_reason,
    rate?.compared_reason,
  ])
    expectInOrder(reason, "model calls are never read", "not read yet for this window");
  expect(internalCostKeys(answer)).toEqual([]);
});

test("the native comparison omits a different public cost reason and keeps the calls coverage reason", async () => {
  using model = gradedModel();
  const { item, canonicalCost } = nativeRead(model, before.ref, before.from, before.to);
  expect(item.sources.calls.observedAt).toBeNull();
  expect(item.sources.calls.reason).toBeTruthy();
  expect(canonicalCost.reason).toBeTruthy();
  const expected = `The model calls are never read: ${item.sources.calls.reason}. ${canonicalCost.reason}`;
  const answer = await readComparison(async (ref, from, to) => {
    const numbers = await nativeItems(model)(ref, from, to);
    return { ...numbers, cost: { ...numbers.cost, usd_unknown: "ROUTE-COST-REASON" } };
  }, request);
  const rate = pointsPerDollar(answer);

  expect(answer.selections[0].usd_reason).toBe(expected);
  expect(rate?.baseline_reason).toBe(expected);
});
