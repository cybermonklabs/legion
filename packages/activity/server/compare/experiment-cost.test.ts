import { expect, test } from "bun:test";
import type { Model } from "../model";
import { iso, withSelection } from "../selection";
import {
  type Experiment,
  type ExperimentSource,
  modelCostUnverified,
  noToolHistory,
} from "../surfaces/experiment/contract";
import { readExperimentWithCost } from "../surfaces/experiment/read";
import {
  day,
  experimentModel,
  fixtureProject,
  hour,
  read as readItem,
  recordStored,
} from "../surfaces/experiment/read.fixture";
import type { NativeCost } from "./method";
import { type ComparisonAnswer, type ItemNumbers, type ItemSource, readComparison } from "./read";

const experiment = "forest-exp-a";
const before = { ref: experiment, from: day.from, to: day.from + 4 * hour };
const after = { ref: experiment, from: before.to, to: before.to + 4 * hour };
const request = { baseline: before, compared: after, changeAt: before.to };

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
      usd: item.cost.usd,
      usd_unknown: item.cost.usdReason ?? null,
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

function internalCostKeys(value: unknown): string[] {
  const found: string[] = [];
  JSON.parse(JSON.stringify(value), (key, member) => {
    if (key === "canonical" || key === "micros" || key === "displayed") found.push(key);
    return member;
  });
  return found;
}

test("the native and the public comparison give proofs per dollar as unknown with the model cost's reason", async () => {
  using model = gradedModel();
  const native = await readComparison(nativeItems(model), request);
  const published = await readComparison(
    async (ref, from, to) => numbersOf(readItem(model, { from, to }, [ref])),
    request
  );
  const reason = `The model calls are never read. ${modelCostUnverified}`;
  for (const answer of [native, published]) {
    for (const index of [0, 1]) {
      expect(shownUsd(answer, index)).toEqual([null, null, null, null, null]);
      expect(answer.selections[index]?.usd_reason).toBe(reason);
      expect(answer.selections[index]?.periods.map((period) => period.usd_reason)).toEqual([
        reason,
        reason,
        reason,
        reason,
      ]);
    }
    expect(pointsPerDollar(answer)).toMatchObject({
      baseline: null,
      baseline_reason: reason,
      compared: null,
      compared_reason: reason,
      verdict: "not_verifiable",
      reason: noGraderMinimum,
    });
    expect(JSON.stringify(answer)).not.toContain(noToolHistory);
  }
  expect(internalCostKeys(native)).toEqual([]);
});

test("the native comparison divides by a native reader's micro-dollars and shows the item's USD", async () => {
  using model = gradedModel();
  const answer = await readComparison(async (ref, from, to) => {
    const { item } = nativeRead(model, ref, from, to);
    const priced = (from - day.from) % (4 * hour) === 0;
    const numbers = numbersOf(item);
    // A later authorized source would read the calls through the window and price them.
    const calls = itemSource({ observedAt: iso(day.to), reason: null });
    return {
      ...numbers,
      sources: { ...numbers.sources, calls },
      cost: priced
        ? {
            usd: 0.000001,
            usd_unknown: null,
            canonical: { displayed: 0.000004, micros: 4n, reason: null },
          }
        : { usd: 0, usd_unknown: null, canonical: { displayed: 0, micros: 0n, reason: null } },
    };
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

test("the native comparison omits a different public cost reason and keeps the calls coverage note", async () => {
  using model = gradedModel();
  const { item, canonicalCost } = nativeRead(model, before.ref, before.from, before.to);
  expect(item.sources.calls).toEqual({ observedAt: null, reason: null });
  expect(canonicalCost.reason).toBe(modelCostUnverified);
  const expected = `The model calls are never read. ${canonicalCost.reason}`;
  const answer = await readComparison(async (ref, from, to) => {
    const numbers = await nativeItems(model)(ref, from, to);
    return { ...numbers, cost: { ...numbers.cost, usd_unknown: "ROUTE-COST-REASON" } };
  }, request);
  const rate = pointsPerDollar(answer);

  expect(answer.selections[0].usd_reason).toBe(expected);
  expect(rate?.baseline_reason).toBe(expected);
});
