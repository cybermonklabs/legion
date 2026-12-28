import { describe, expect, test } from "bun:test";
import { z } from "zod";
import {
  experimentCollectionSchema,
  experimentComparisonSchema,
  experimentItemSchema,
  experimentParts,
  recordMetrics,
} from "./experiment-api";

const at = "2026-12-27T01:30:00Z";
const parts = Object.fromEntries(experimentParts.map((part, index) => [part, 60_000 * index]));
const tools = [{ class: "build", ms: 120_000, starts: 3 }];
const source = { observed_at: at, version: "2026-12-27T01:10:00Z", reason: null };
const session = {
  host: "linux-experiments",
  session_id: "s-1",
  role: "prover",
  issue_key: "ACME-12",
  started_at: "2026-12-26T19:04:00Z",
  ended_at: "2026-12-26T23:00:00Z",
  hours: 4,
  open_ms: 14_160_000,
  open_ms_unknown: null,
  parts,
  parts_unknown: [],
  states: { working: 9_000_000, waiting: 600_000 },
  tools,
  model_calls: 812,
  usd: 41.203117,
  usd_unknown: null,
  unpriced: 0,
};
const grade = {
  commit: "a1b2c3",
  pushed_at: "2026-12-26T20:00:00Z",
  graded_at: "2026-12-26T20:40:00Z",
  functions: 12,
  proofs: 14,
  links: 12,
  points: 0,
  reason: null,
};

// A copy each time: tests change members of the answer, and the rows above are shared.
function item() {
  return structuredClone({
    experiment: "exp-a",
    label: "experiment:exp-a",
    window: { from: "2026-12-26T19:00:00Z", to: "2026-12-27T01:00:00Z" },
    total: {
      sessions: 1,
      hours: 4,
      open_ms: 14_160_000,
      open_ms_unknown: null,
      parts,
      parts_unknown: [],
      unmeasured: 0,
      tools,
      tools_unknown: null,
    },
    roles: [
      {
        role: "prover",
        sessions: 1,
        parts,
        parts_unknown: [],
        states: { working: 9_000_000 },
        tools,
        tools_unknown: null,
        model_calls: 812,
        usd: 41.203117,
        usd_unknown: null,
        unpriced: 0,
        unmeasured: 0,
        top: [session],
      },
    ],
    sessions: [session],
    cost: { usd: 41.203117, usd_unknown: null, model_calls: 812, unpriced: 0, uncosted: 0 },
    others: {
      hosts: ["linux-experiments"],
      sessions: 2,
      usd: 3.5,
      usd_unknown: null,
      tools,
      tools_unknown: null,
    },
    delivered: {
      repositories: ["acme/exp-a"],
      merges: 2,
      proofs: 1,
      proof_changes: 1,
      unknown: 0,
      reason: null,
      days: [{ day: "2026-12-26T00:00:00Z", merges: 2, proofs: 1, proof_changes: 1 }],
      pulls: [
        {
          repo: "acme/exp-a",
          number: 41,
          sha: "d4e5f6",
          merged_at: "2026-12-26T21:00:00Z",
          kind: "proof",
          changed_paths: ["proofs/a.v"],
        },
      ],
      commits: [
        {
          repo: "acme/exp-a",
          sha: "0a1b2c",
          committed_at: "2026-12-26T22:00:00Z",
          kind: "proof_change",
          changed_paths: ["proofs/b.v"],
        },
      ],
    },
    per_proof: {
      work_ms: 1_000,
      work_ms_reason: null,
      usd: 41.203117,
      usd_reason: null,
      proofs: 1,
    },
    grades: {
      repositories: [
        {
          repo: "acme/exp-a",
          before: null,
          grades: [grade],
          added: {
            functions: 12,
            points: 0,
            from: grade.pushed_at,
            through: grade.pushed_at,
            covers_window: false,
          },
        },
      ],
      functions_added: 12,
      points_added: 0,
      covers_window: false,
      reason: null,
    },
    record: {
      metrics: [...recordMetrics],
      run_id: "84b7052b908c44e6a0ae79c78ddde88e",
      run_name: "exp-a",
      repository: "acme/exp-a",
      readings: [
        { at: "2026-12-26T19:05:02Z", step: 1_767_985_502_000, values: { "checked.points": 0 } },
      ],
      reason: null,
    },
    sources: { sessions: source, calls: source, merges: source, grades: source, record: source },
    notes: ["A note."],
  });
}

const accepts = (schema: z.ZodType, value: unknown) => schema.safeParse(value).success;

describe("the item's answer", () => {
  test("accepts a whole answer, and refuses a member the contract does not list, at any depth", () => {
    expect(accepts(experimentItemSchema, item())).toBe(true);
    expect(accepts(experimentItemSchema, { ...item(), extra: 1 })).toBe(false);
    const role = item();
    Object.assign(role.roles[0] ?? {}, { extra: 1 });
    expect(accepts(experimentItemSchema, role)).toBe(false);
    const row = item();
    Object.assign(row.sessions[0] ?? {}, { title: "a title" });
    expect(accepts(experimentItemSchema, row)).toBe(false);
  });

  test("model_work is one of the parts, and a part that is not known is null with its reason", () => {
    expect(experimentParts).toContain("model_work");
    const unknown = item();
    unknown.total.parts = { ...parts, model_work: null } as unknown as typeof parts;
    unknown.total.parts_unknown = [
      { part: "model_work", reason: "The view does not carry model work yet." },
    ] as never;
    expect(accepts(experimentItemSchema, unknown)).toBe(true);
    const { model_work: _, ...withoutModelWork } = parts;
    const missing = item();
    missing.total.parts = withoutModelWork as typeof parts;
    expect(accepts(experimentItemSchema, missing)).toBe(false);
    const unnamed = item();
    unnamed.total.parts_unknown = [{ part: "no_such_part", reason: "x" }] as never;
    expect(accepts(experimentItemSchema, unnamed)).toBe(false);
  });

  test("a tool list holds only known numbers, its gap is one reason, and a session row has no gap", () => {
    const gap = item();
    Object.assign(gap.total, { tools_unknown: "2 of 9 sessions have no hour row in the window." });
    expect(accepts(experimentItemSchema, gap)).toBe(true);
    const listed = item();
    Object.assign(listed.total, { tools_unknown: [{ class: "build", reason: "x" }] });
    expect(accepts(experimentItemSchema, listed)).toBe(false);
    const nullMs = item();
    nullMs.total.tools = [{ class: "build", ms: null, starts: 1 }] as never;
    expect(accepts(experimentItemSchema, nullMs)).toBe(false);
    const rowGap = item();
    Object.assign(rowGap.sessions[0] ?? {}, { tools_unknown: null });
    expect(accepts(experimentItemSchema, rowGap)).toBe(false);
  });

  test("an unknown number is null beside its reason, never left out, and a known 0 stays 0", () => {
    const unknown = item();
    Object.assign(unknown.total, { open_ms: null, open_ms_unknown: "No transcript span." });
    Object.assign(unknown.cost, {
      usd: null,
      usd_unknown: "3 sessions made tool calls and no model call.",
    });
    Object.assign(unknown.delivered, { proofs: null, reason: "A merge's kind is unknown." });
    Object.assign(unknown.per_proof, {
      work_ms: null,
      work_ms_reason: "A merge's kind is unknown.",
      usd: null,
      usd_reason: "3 sessions made tool calls and no model call.",
      proofs: null,
    });
    expect(accepts(experimentItemSchema, unknown)).toBe(true);
    const { usd: _, ...withoutUsd } = item().cost;
    expect(accepts(experimentItemSchema, { ...item(), cost: withoutUsd })).toBe(false);
    const { usd_reason: __, ...withoutUsdReason } = item().per_proof;
    expect(accepts(experimentItemSchema, { ...item(), per_proof: withoutUsdReason })).toBe(false);
    const zero = item();
    Object.assign(zero.cost, { usd: 0 });
    expect(accepts(experimentItemSchema, zero)).toBe(true);
  });

  test("each source names its version, and the record is a source of both servers", () => {
    const noVersion = item();
    noVersion.sources.calls = { observed_at: at, reason: null } as typeof source;
    expect(accepts(experimentItemSchema, noVersion)).toBe(false);
    const { record: _, ...withoutRecord } = item().sources;
    expect(accepts(experimentItemSchema, { ...item(), sources: withoutRecord })).toBe(false);
    const unknownRecord = item();
    Object.assign(unknownRecord.record, { readings: [], reason: "No run has the ID." });
    unknownRecord.sources.record = { observed_at: at, version: null, reason: null } as never;
    expect(accepts(experimentItemSchema, unknownRecord)).toBe(true);
    // A server with no MLflow access configured sends the record as null (API design v28).
    const noAccess = { ...item(), record: null };
    noAccess.sources.record = { observed_at: null, version: null, reason: "No access." } as never;
    expect(accepts(experimentItemSchema, noAccess)).toBe(true);
    const { record: __, ...noRecord } = item();
    expect(accepts(experimentItemSchema, noRecord)).toBe(false);
  });

  test("a record reading holds only LINUX-3995's six metric keys", () => {
    const other = item();
    other.record.readings = [
      { at, step: 1, values: { "checked.points": 0, "derived.rate": 1 } },
    ] as never;
    expect(accepts(experimentItemSchema, other)).toBe(false);
    const every = item();
    every.record.readings = [
      { at, step: 1, values: Object.fromEntries(recordMetrics.map((key) => [key, 3])) },
    ] as never;
    expect(accepts(experimentItemSchema, every)).toBe(true);
  });

  test("the top-level item has no label", () => {
    expect(accepts(experimentItemSchema, { ...item(), label: null })).toBe(true);
  });
});

test("the collection is a list answer with its window", () => {
  const collection = {
    items: [
      {
        label: "experiment:exp-a",
        experiment: "exp-a",
        sessions: 13_448,
        sessions_unknown: null,
      },
      {
        label: "experiment:EXP_bad",
        experiment: null,
        sessions: null,
        sessions_unknown: "No repository.",
      },
    ],
    total: 2,
    limit: 50,
    offset: 0,
    window: { from: "2026-12-26T19:00:00Z", to: "2026-12-27T01:00:00Z" },
  };
  expect(accepts(experimentCollectionSchema, collection)).toBe(true);
  const { window: _, ...withoutWindow } = collection;
  expect(accepts(experimentCollectionSchema, withoutWindow)).toBe(false);
  expect(accepts(experimentCollectionSchema, { ...collection, limit: 0 })).toBe(false);
});

describe("the comparison's answer", () => {
  const { total } = item();
  const hours = (start: number) => ({
    from: new Date(Date.UTC(2026, 11, 26, start)).toISOString().replace(".000Z", "Z"),
    to: new Date(Date.UTC(2026, 11, 26, start + 1)).toISOString().replace(".000Z", "Z"),
  });
  // Each period takes the item route's own `total` members for its window.
  const period = (start: number) => ({
    ...hours(start),
    proofs: 5,
    work_ms: total.parts.work ?? 0,
    usd: 10,
    open_ms: total.open_ms,
    open_ms_unknown: total.open_ms_unknown,
    parts: total.parts,
    tools: total.tools,
    tools_unknown: total.tools_unknown,
  });
  const selection = (start: number) => ({
    experiment: "ACME/experiment:exp-a",
    from: hours(start).from,
    to: hours(start + 3).to,
    proofs: 20,
    proofs_reason: null,
    work_ms: 4_000,
    usd: 40,
    periods: [period(start), period(start + 1), period(start + 2), period(start + 3)],
    sources: item().sources,
  });
  const measure = (name: string) => ({
    measure: name,
    baseline: 0.5,
    compared: 0.7,
    difference: 0.2,
    spread: 0.1,
    verdict: "real",
    reason: null,
  });
  const comparison = (measures: unknown[]) => ({
    method: { periods: 4, smallest_proofs: 20, rule: "Each selection is cut into 4 periods." },
    form: "two_selections",
    change_at: null,
    selections: [selection(0), selection(4)],
    measures,
  });

  test("a period carries the item route's parts and tools", () => {
    expect(accepts(experimentComparisonSchema, comparison([]))).toBe(true);
    const noTools = comparison([]);
    const { tools: _, ...withoutTools } = noTools.selections[0]?.periods[0] ?? period(0);
    Object.assign(noTools.selections[0] ?? {}, {
      periods: [withoutTools, period(1), period(2), period(3)],
    });
    expect(accepts(experimentComparisonSchema, noTools)).toBe(false);
  });

  test("a measure is a pattern over the parts, any tool class and any role, not a closed list", () => {
    for (const name of [
      "proofs_per_agent_hour",
      "proofs_per_dollar",
      "part_share:model_work",
      "part_share:work",
      "tool_share:build",
      "tool_share:a class the pipeline adds later",
      "role_share:prover",
    ])
      expect([name, accepts(experimentComparisonSchema, comparison([measure(name)]))]).toEqual([
        name,
        true,
      ]);
    for (const name of ["part_share:no_such_part", "tool_share:", "role_share:", "share", "proofs"])
      expect([name, accepts(experimentComparisonSchema, comparison([measure(name)]))]).toEqual([
        name,
        false,
      ]);
  });

  test("a not_verifiable verdict gives its reason, and the other verdicts none", () => {
    const blocked = {
      ...measure("tool_share:build"),
      verdict: "not_verifiable",
      spread: null,
      reason: "open_ms_unknown",
    };
    expect(accepts(experimentComparisonSchema, comparison([blocked]))).toBe(true);
    expect(accepts(experimentComparisonSchema, comparison([{ ...blocked, reason: null }]))).toBe(
      false
    );
    expect(
      accepts(
        experimentComparisonSchema,
        comparison([{ ...measure("proofs_per_dollar"), reason: "x" }])
      )
    ).toBe(false);
  });

  test("a comparison has two selections of four periods", () => {
    const one = comparison([]);
    one.selections = [selection(0)];
    expect(accepts(experimentComparisonSchema, one)).toBe(false);
  });
});

test("each schema keeps its rules in the JSON Schema that the v2 document publishes", () => {
  const published = z.fromJSONSchema(
    z.toJSONSchema(experimentItemSchema, { target: "draft-2020-12" })
  );
  expect(published.safeParse(item()).success).toBe(true);
  expect(published.safeParse({ ...item(), extra: 1 }).success).toBe(false);
  for (const schema of [experimentCollectionSchema, experimentComparisonSchema])
    expect(() => z.toJSONSchema(schema, { target: "draft-2020-12" })).not.toThrow();
});
