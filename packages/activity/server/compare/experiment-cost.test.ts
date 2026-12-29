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
  mergesRead,
  prepared,
  proofMerged,
  read as readItem,
} from "../surfaces/experiment/read.fixture";
import { experimentSurface } from "../surfaces/experiment/storage";
import type { NativeCost } from "./method";
import { type ComparisonAnswer, type ItemNumbers, type ItemSource, readComparison } from "./read";

const experiment = "linux-exp-a";
const before = { ref: experiment, from: day.from, to: day.from + 4 * hour };
const after = { ref: experiment, from: before.to, to: before.to + 4 * hour };
const request = { baseline: before, compared: after, changeAt: before.to };

const windowsOf = ({ from, to }: { from: number; to: number }) => [
  { from, to },
  ...[0, 1, 2, 3].map((index) => ({ from: from + index * hour, to: from + (index + 1) * hour })),
];

function proofModel() {
  const model = experimentModel();
  model.db.run("DELETE FROM experiment_memberships WHERE session_id <> 'measured'");
  mergesRead(model);
  for (let index = 0; index < 8; index++)
    for (let proof = 1; proof <= 5; proof++)
      proofMerged(model, index * 5 + proof, day.from + index * hour + proof);
  return model;
}

function costModel(usd: number) {
  const model = proofModel();
  prepared(model, experimentSurface, "g", day.to);
  for (let index = 0; index < 8; index++)
    costHour(model, measured, day.from + index * hour, index % 4 === 0 ? usd : 0);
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
    delivered: { proofs: item.delivered.proofs, reason: item.delivered.reason },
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
      record: itemSource({ observedAt: null, reason: null }),
    },
  };
}

const nativeItems = (model: Model) => async (ref: string, from: number, to: number) => {
  const { item, canonicalCost } = nativeRead(model, ref, from, to);
  return numbersOf(item, canonicalCost);
};

const proofsPerDollar = (answer: ComparisonAnswer) =>
  answer.measures.find(({ measure }) => measure === "proofs_per_dollar");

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

for (const [stored, usd, rate] of [
  [0.0000005, 0.000001, 20_000_000],
  [-0.0000005, -0.000001, -20_000_000],
  [0.000001, 0.000001, 20_000_000],
  [8_589_934_592, null, null],
] as const) {
  test(`the Experiment item, the native comparison and the public comparison agree on a stored cost of ${stored} USD`, async () => {
    using model = costModel(stored);
    const native = await readComparison(nativeItems(model), request);
    const published = await readComparison(
      async (ref, from, to) => numbersOf(readItem(model, { from, to }, [ref])),
      request
    );
    const shown = [usd, usd, 0, 0, 0];

    for (const [index, selection] of [before, after].entries()) {
      const items = windowsOf(selection).map((window) => readItem(model, window).cost);
      expect(items.map((cost) => cost?.usd)).toEqual(shown);
      expect(shownUsd(native, index)).toEqual(shown);
      expect(shownUsd(published, index)).toEqual(shown);
      if (usd === null) {
        expect(items[0]?.usdReason).toContain("8,589,934,592");
        expect(native.selections[index]?.usd_reason).toContain("8,589,934,592");
        expect(native.selections[index]?.periods[0]?.usd_reason).toContain("8,589,934,592");
      }
    }
    for (const answer of [native, published]) {
      const measure = proofsPerDollar(answer);
      expect([measure?.baseline, measure?.compared]).toEqual([rate, rate]);
      if (rate === null) {
        expect(measure?.baseline_reason).toContain("8,589,934,592");
        expect(measure?.compared_reason).toContain("8,589,934,592");
      } else {
        expect([measure?.baseline_reason, measure?.compared_reason]).toEqual([null, null]);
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
  expect(proofsPerDollar(answer)).toMatchObject({
    baseline: 5_000_000,
    baseline_reason: null,
    compared: 5_000_000,
    compared_reason: null,
  });
  expect(internalCostKeys(answer)).toEqual([]);
});

test("the native comparison gives the native read's cost reason after the calls source's short read", async () => {
  using model = proofModel();
  const answer = await readComparison(nativeItems(model), request);
  const rate = proofsPerDollar(answer);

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

test("the native comparison keeps a different route reason after the native read's cost reason", async () => {
  using model = proofModel();
  const answer = await readComparison(async (ref, from, to) => {
    const numbers = await nativeItems(model)(ref, from, to);
    return { ...numbers, cost: { ...numbers.cost, usd_unknown: "ROUTE-COST-REASON" } };
  }, request);
  const rate = proofsPerDollar(answer);

  for (const reason of [answer.selections[0].usd_reason, rate?.baseline_reason]) {
    expectInOrder(reason, "model calls are never read", "not read yet for this window");
    expectInOrder(reason, "not read yet for this window", "ROUTE-COST-REASON");
  }
});
