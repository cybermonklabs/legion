import { describe, expect, test } from "bun:test";
import { z } from "zod";
import {
  experimentCollectionSchema,
  experimentComparisonSchema,
  experimentItemSchema,
} from "./experiment-api";

// The answers below are wire examples written out from the API design's section "The experiment
// routes: the agreed contract", never built from a schema's own lists, so a schema that loses or
// gains a member fails a test.

const at = "2026-12-27T01:30:00Z";
// One session's time split, with `states` below. Its parts hold the design's three sums: the parts
// of `open_ms`, the causes of the waits, and `model_work + failed_request_in_model = states.model`
// (a test below adds them up).
const parts = {
  work: 9_000_000,
  model_work: 6_270_000,
  failed_request_in_model: 30_000,
  waiting: 3_600_000,
  stalled: 300_000,
  interrupted: 240_000,
  outside_classifier: 600_000,
  residual_gap: 60_000,
  unknown: 360_000,
  build_wait: 1_200_000,
  ci_wait: 900_000,
  merge_queue_wait: 300_000,
  person_wait: 0,
  refused_model_call: 60_000,
  failed_model_request: 150_000,
  agent_wait: 600_000,
  command_wait: 480_000,
  idle: 540_000,
  interrupted_other: 60_000,
  cause_unknown: 180_000,
};
const states = { model: 6_300_000, tool: 2_700_000, waiting: 3_600_000 };
// `ms` is the open time of the class's calls, `work_ms` its share of the tool work; each is exact to
// the nanosecond.
const tools = [{ class: "build", ms: 120_000.000001, work_ms: 90_000.5, starts: 3 }];
// The session hours' source: its `published_at` is the instant its `version` names.
const source = {
  observed_at: at,
  version: "2026-12-27T01:10:00Z",
  published_at: "2026-12-27T01:10:00Z",
  reason: null,
};
const session = {
  host: "linux-experiments",
  session_id: "s-1",
  role: "prover",
  issue_key: "ACME-12",
  started_at: "2026-12-26T19:04:00Z",
  ended_at: "2026-12-26T23:00:00Z",
  hours: 4,
  hours_unknown: null,
  open_ms: 14_160_000,
  open_ms_unknown: null,
  parts,
  parts_unknown: [],
  parts_may_include: [],
  states,
  tools,
  tools_unknown: null,
  tools_work_unknown: null,
  model_calls: 812,
  calls_unknown: null,
  usd: 41.203117,
  usd_unknown: null,
  unpriced: 0,
};
// A grade row, whose checked counts differ from its totals; `later` has the same totals and higher
// checked counts, and `baseline` is a graded run of the seven days before the window.
const run = {
  repository_id: 1_123_456_789,
  repo: "acme/exp-a",
  branch: "main",
  commit: "a1b2c3",
  release_slug: "acme-grade-6",
  release_commit: "9f8e7d",
  run_id: 12_345_678_901,
  run_attempt: 1,
  pushed_at: "2026-12-26T20:00:00Z",
  graded_at: "2026-12-26T20:40:00Z",
  loaded_at: "2026-12-26T20:45:00Z",
  state: "graded",
  reason: null,
  decision_url: "https://github.com/acme/exp-a/actions/runs/12345678901",
  build_functions: 51,
  build_proofs: 49,
  build_links: 51,
  points: 0,
  totals: { points: 8, functions: 1_000, proofs: 1_000, links: 1_000 },
};
const later = {
  ...run,
  commit: "d4e5f6",
  run_id: 12_345_699_000,
  pushed_at: "2026-12-26T22:00:00Z",
  graded_at: "2026-12-26T22:40:00Z",
  loaded_at: "2026-12-26T22:45:00Z",
  decision_url: "https://github.com/acme/exp-a/actions/runs/12345699000",
  build_functions: 63,
  build_proofs: 60,
  build_links: 63,
  points: 1,
};
const baseline = {
  ...run,
  commit: "0f1e2d",
  run_id: 12_345_600_000,
  pushed_at: "2026-12-25T20:00:00Z",
  graded_at: "2026-12-25T20:40:00Z",
  loaded_at: "2026-12-25T20:45:00Z",
  decision_url: "https://github.com/acme/exp-a/actions/runs/12345600000",
  build_functions: 40,
  points: 0,
};
// With no `before`, `added` runs from the window's oldest graded run to its newest.
const added = {
  build_functions: 12,
  points: 1,
  from: run.pushed_at,
  through: later.pushed_at,
  covers_window: false,
};
// A measure of the grades. The item holds two measures with one commit and equal counts: they
// stay two items.
const gradeMeasure = (name: string) => ({
  measure: name,
  coverage: [
    {
      covered_from: "2026-12-26T19:00:00Z",
      covered_until: "2026-12-27T01:00:00Z",
      listed_at: "2026-12-27T01:05:00Z",
      state: "complete",
      reason: null,
    },
  ],
  before: null,
  runs: [run, later],
  added,
  reason: "No graded run in the seven days before the window.",
});

/** A fresh copy through JSON, as a client reads it: no two members share an object. */
const wire = <T>(value: T): T => JSON.parse(JSON.stringify(value));

function item() {
  return wire({
    experiment: "exp-a",
    label: "experiment:exp-a",
    window: { from: "2026-12-26T19:00:00Z", to: "2026-12-27T01:00:00Z" },
    total: {
      sessions: 1,
      sessions_unknown: null,
      hours: 4,
      hours_unknown: null,
      open_ms: 14_160_000,
      open_ms_unknown: null,
      parts,
      parts_unknown: [],
      parts_may_include: [
        {
          part: "idle",
          reason: "May include refused model calls (lost intervals: the store refused the read).",
        },
      ],
      unmeasured: 0,
      tools,
      tools_unknown: null,
      tools_work_unknown: null,
    },
    roles: [
      {
        role: "prover",
        sessions: 1,
        sessions_unknown: null,
        hours: 4,
        hours_unknown: null,
        parts,
        parts_unknown: [],
        parts_may_include: [],
        states,
        tools,
        tools_unknown: null,
        tools_work_unknown: null,
        model_calls: 812,
        calls_unknown: null,
        usd: 41.203117,
        usd_unknown: null,
        unpriced: 0,
        unmeasured: 0,
        top: [session],
      },
    ],
    sessions: [session],
    cost: {
      usd: 41.203117,
      usd_unknown: null,
      model_calls: 812,
      unpriced: 0,
      uncosted: 0,
      calls_unknown: null,
    },
    others: {
      hosts: ["linux-experiments"],
      sessions: 2,
      sessions_unknown: null,
      usd: 3.5,
      usd_unknown: null,
      tools,
      tools_unknown: null,
      tools_work_unknown: null,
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
          changed_paths: [{ path: "proofs/a.v", reason: null }],
        },
      ],
      commits: [
        {
          repo: "acme/exp-a",
          sha: "0a1b2c",
          committed_at: "2026-12-26T22:00:00Z",
          kind: "proof_change",
          changed_paths: [{ path: "proofs/b.v", reason: "The facts give no count for this file." }],
        },
      ],
    },
    per_proof: {
      work_ms: 9_000_000,
      work_ms_reason: null,
      usd: 41.203117,
      usd_reason: null,
      proofs: 1,
    },
    grades: {
      measures: [gradeMeasure("acme-boot"), gradeMeasure("acme-boot-points")],
      reason: null,
    },
    record: {
      metrics: [
        "checked.points",
        "total.points",
        "checked.built.functions",
        "checked.built.proofs",
        "checked.built.links",
        "total.functions",
      ],
      run_id: "0123456789abcdef0123456789abcdef",
      run_name: "exp-a",
      repository: "acme/exp-a",
      readings: [
        {
          at: "2026-12-26T19:05:02Z",
          step: 1_798_311_902_000,
          values: {
            "checked.points": 0,
            "total.points": 8,
            "checked.built.functions": 51,
            "checked.built.proofs": 51,
            "checked.built.links": 51,
            "total.functions": 1_000,
          },
        },
      ],
      reason: null,
    },
    sources: {
      sessions: source,
      calls: source,
      // The merge facts' version is the store's opaque name of a publication, and their
      // `published_at` is that publication's run time.
      merges: {
        observed_at: at,
        version: "publication-41",
        published_at: "2026-12-27T01:08:00Z",
        reason: null,
      },
      grades: {
        observed_at: at,
        version: "2026-12-27T01:05:00Z",
        published_at: "2026-12-27T01:05:00Z",
        reason: null,
      },
      record: {
        observed_at: at,
        version: "2026-12-26T19:05:02Z",
        published_at: "2026-12-26T19:05:02Z",
        reason: null,
      },
    },
    notes: ["A note."],
  });
}
type Item = ReturnType<typeof item>;

function collection() {
  return wire({
    items: [
      {
        label: "experiment:exp-a",
        experiment: "exp-a",
        sessions: 12,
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
    total_unknown: null,
    limit: 50,
    offset: 0,
    window: { from: "2026-12-26T19:00:00Z", to: "2026-12-27T01:00:00Z" },
  });
}

const hours = (start: number) => ({
  from: new Date(Date.UTC(2026, 11, 26, start)).toISOString().replace(".000Z", "Z"),
  to: new Date(Date.UTC(2026, 11, 26, start + 1)).toISOString().replace(".000Z", "Z"),
});
// Each period's members are the item route's for its window; in this example each period has the
// session's split. A selection's numbers are the item route's for its window, the sums of its four
// periods'.
const period = (start: number) => ({
  ...hours(start),
  proofs: 10,
  proofs_reason: null,
  work_ms: 9_000_000,
  work_ms_reason: null,
  usd: 10,
  usd_reason: null,
  open_ms: 14_160_000,
  open_ms_unknown: null,
  open_ms_reason: null,
  parts,
  parts_unknown: [],
  parts_reason: null,
  parts_may_include: [],
  tools,
  tools_unknown: null,
  tools_work_unknown: null,
  tools_reason: null,
  roles: [{ role: "prover", work_ms: 9_000_000, work_ms_reason: null }],
  sources: item().sources,
});
const selection = (start: number) => ({
  experiment: "ACME/experiment:exp-a",
  from: hours(start).from,
  to: hours(start + 3).to,
  proofs: 40,
  proofs_reason: null,
  work_ms: 36_000_000,
  work_ms_reason: null,
  usd: 40,
  usd_reason: null,
  open_ms: 56_640_000,
  open_ms_unknown: null,
  open_ms_reason: null,
  parts: Object.fromEntries(Object.entries(parts).map(([part, ms]) => [part, ms * 4])),
  parts_unknown: [],
  parts_reason: null,
  parts_may_include: [],
  tools: [{ class: "build", ms: 480_000, work_ms: 360_000, starts: 12 }],
  tools_unknown: null,
  tools_work_unknown: null,
  tools_reason: null,
  roles: [{ role: "prover", work_ms: 36_000_000, work_ms_reason: null }],
  periods: [period(start), period(start + 1), period(start + 2), period(start + 3)],
  sources: item().sources,
});
// A `real` verdict, decided under a measured false-alarm rate of at most 0.05 and a difference in
// issue-assigned shares whose absolute value exceeds the measure's threshold.
const measure = (name: string) => ({
  measure: name,
  baseline: 0.5,
  baseline_reason: null,
  compared: 0.7,
  compared_reason: null,
  difference: 0.2,
  spread: 0.1,
  spread_reason: null,
  verdict: "real",
  reason: null,
  false_alarm_rate: 0.04,
  false_alarm_rate_reason: null,
  detection_rate: 0.8,
  detection_rate_reason: null,
  issue_difference: 0.2,
  issue_threshold: 0.15,
});
const comparison = (measures: unknown[]) =>
  wire({
    method: {
      periods: 4,
      margin: 1,
      smallest_proofs: 40,
      smallest_open_hours: {
        "part_share:work": 24,
        "tool_share:build": 24,
        "role_share:prover": null,
      },
      rule: "Each selection is cut into 4 periods.",
    },
    form: "two_selections",
    change_at: null,
    selections: [selection(0), selection(4)],
    measures,
  });

const accepts = (schema: z.ZodType, value: unknown) => schema.safeParse(value).success;

/** `answer`, with `members` assigned into the object that `at` picks from it. */
function changed<A>(answer: A, at: (answer: A) => object | undefined, members: object): A {
  Object.assign(at(answer) ?? {}, members);
  return answer;
}

/** An object of an answer, as a test changes it: with members assigned, or with one left out. */
interface Holder {
  schema: z.ZodType;
  with: (members: object) => unknown;
  without: (member: string) => unknown;
}
function holder<A>(
  schema: z.ZodType,
  answer: () => A,
  at: (answer: A) => object | undefined
): Holder {
  return {
    schema,
    with: (members) => changed(answer(), at, members),
    without: (member) => {
      const whole = answer();
      Reflect.deleteProperty(at(whole) ?? {}, member);
      return whole;
    },
  };
}

// per_proof.work_ms is null here, since it is null while total.parts.work is.
const total = holder(
  experimentItemSchema,
  () =>
    changed(item(), (answer) => answer.per_proof, {
      work_ms: null,
      work_ms_reason: "The view does not carry this part yet.",
    }),
  (answer) => answer.total
);
const role = holder(experimentItemSchema, item, (answer) => answer.roles[0]);
const sessionRow = holder(experimentItemSchema, item, (answer) => answer.sessions[0]);
const topSession = holder(experimentItemSchema, item, (answer) => answer.roles[0]?.top[0]);
const cost = holder(experimentItemSchema, item, (answer) => answer.cost);
const others = holder(experimentItemSchema, item, (answer) => answer.others);
const perProof = holder(experimentItemSchema, item, (answer) => answer.per_proof);
const aSelection = holder(
  experimentComparisonSchema,
  () => comparison([]),
  (answer) => answer.selections[0]
);
const aPeriod = holder(
  experimentComparisonSchema,
  () => comparison([]),
  (answer) => answer.selections[0]?.periods[0]
);
const aMeasure = holder(
  experimentComparisonSchema,
  () => comparison([measure("part_share:work")]),
  (answer) => answer.measures[0] as object
);

// The objects that carry a time split (`total`, each role, each session and each period), and those
// that carry a tool list (the same, and `others`).
const splitHolders: [string, Holder][] = [
  ["total", total],
  ["a role", role],
  ["a session row", sessionRow],
  ["a role's top session", topSession],
  ["a comparison selection", aSelection],
  ["a comparison period", aPeriod],
];
const toolHolders: [string, Holder][] = [...splitHolders, ["others", others]];
const rowHolders: [string, Holder][] = [
  ["a role", role],
  ["a session row", sessionRow],
  ["a role's top session", topSession],
];

describe("the item's answer", () => {
  test("accepts a whole answer, and refuses a member the contract does not list, at any depth", () => {
    expect(accepts(experimentItemSchema, item())).toBe(true);
    expect(accepts(experimentItemSchema, { ...item(), extra: 1 })).toBe(false);
    for (const [name, object] of [...toolHolders, ["cost", cost], ["per_proof", perProof]] as const)
      expect([name, accepts(object.schema, object.with({ extra: 1 }))]).toEqual([name, false]);
    const row = changed(item(), (answer) => answer.sessions[0], { title: "a title" });
    expect(accepts(experimentItemSchema, row)).toBe(false);
    const { model_work: _, ...withoutModelWork } = parts;
    const missing = changed(item(), (answer) => answer.total, { parts: withoutModelWork });
    expect(accepts(experimentItemSchema, missing)).toBe(false);
    const unnamed = changed(item(), (answer) => answer.total, {
      parts_unknown: [{ part: "no_such_part", reason: "x" }],
    });
    expect(accepts(experimentItemSchema, unnamed)).toBe(false);
  });

  // The cases of the label parser's test, from the design's table of labels.
  test.each([
    ["exp--a", true],
    ["exp-a-", true],
    ["a".repeat(30), true],
    ["a".repeat(31), false],
    ["a", false],
    ["exp_a", false],
    ["EXP-a-02", false],
    ["9lives", false],
  ])("the experiment ID %p follows LINUX-3995's rule: %p", (id, valid) => {
    expect(accepts(experimentItemSchema, { ...item(), experiment: id })).toBe(valid);
  });

  test("the item always names its experiment: a label with no experiment answers 400", () => {
    expect(accepts(experimentItemSchema, { ...item(), experiment: null })).toBe(false);
  });

  test.each(splitHolders)(
    "in %s, each null part has one entry in parts_unknown, and each entry names a null part",
    (_, object) => {
      const named = (members: object) => accepts(object.schema, object.with(members));
      for (const part of Object.keys(parts)) {
        const entry = { part, reason: "The view does not carry this part yet." };
        const unknown = { parts: { ...parts, [part]: null }, parts_may_include: [] };
        expect([part, named({ ...unknown, parts_unknown: [entry] })]).toEqual([part, true]);
        expect([part, named({ ...unknown, parts_unknown: [] })]).toEqual([part, false]);
        expect([part, named({ ...unknown, parts_unknown: [entry, entry] })]).toEqual([part, false]);
        expect([part, named({ parts_unknown: [entry] })]).toEqual([part, false]);
      }
    }
  );

  test.each(splitHolders)(
    "in %s, parts_may_include names known parts, each at most once, each with its reason",
    (_, object) => {
      const listed = (members: object) => accepts(object.schema, object.with(members));
      const entry = {
        part: "idle",
        reason: "May include refused model calls (lost intervals: the store refused the read).",
      };
      expect(listed({ parts_may_include: [entry] })).toBe(true);
      // A server that runs no such rule sends an empty list.
      expect(listed({ parts_may_include: [] })).toBe(true);
      const nullIdle = {
        parts: { ...parts, idle: null },
        parts_unknown: [{ part: "idle", reason: "No R6 set covers the window." }],
        parts_may_include: [],
      };
      expect(listed(nullIdle)).toBe(true);
      expect(listed({ ...nullIdle, parts_may_include: [entry] })).toBe(false);
      expect(listed({ parts_may_include: [entry, { ...entry, reason: "Another rule." }] })).toBe(
        false
      );
      expect(listed({ parts_may_include: [{ part: "idle", reason: "" }] })).toBe(false);
      expect(listed({ parts_may_include: [{ part: "idle", reason: null }] })).toBe(false);
      expect(listed({ parts_may_include: [{ part: "no_such_part", reason: "x" }] })).toBe(false);
      for (const member of ["parts", "parts_unknown", "parts_may_include"])
        expect([member, accepts(object.schema, object.without(member))]).toEqual([member, false]);
    }
  );

  test.each(toolHolders)(
    "in %s, each tool class has a known ms and starts, and work_ms is null in every item together, beside tools_work_unknown",
    (_, object) => {
      const why = "Session hours give no tool work by class.";
      const two = (work: [number | null, number | null], reason: string | null) =>
        accepts(
          object.schema,
          object.with({
            tools: [
              { class: "build", ms: 120_000, work_ms: work[0], starts: 3 },
              { class: "edit", ms: 30_000, work_ms: work[1], starts: 9 },
            ],
            tools_work_unknown: reason,
          })
        );
      expect(two([90_000, 20_000], null)).toBe(true);
      expect(two([null, null], why)).toBe(true);
      expect(two([null, null], null)).toBe(false);
      expect(two([null, 20_000], why)).toBe(false);
      expect(two([90_000, null], why)).toBe(false);
      for (const tool of [
        { class: "build", ms: null, work_ms: null, starts: 3 },
        { class: "build", ms: 120_000, work_ms: null, starts: null },
        { class: "build", ms: 120_000, starts: 3 },
      ])
        expect([
          tool,
          accepts(object.schema, object.with({ tools: [tool], tools_work_unknown: why })),
        ]).toEqual([tool, false]);
      // A list that misses some sessions' calls says so as a whole, beside its known numbers.
      const gap = { tools_unknown: "2 of 9 sessions have no hour row in the window." };
      expect(accepts(object.schema, object.with(gap))).toBe(true);
      const byClass = { tools_unknown: [{ class: "build", reason: "x" }] };
      expect(accepts(object.schema, object.with(byClass))).toBe(false);
      for (const member of ["tools", "tools_unknown", "tools_work_unknown"])
        expect([member, accepts(object.schema, object.without(member))]).toEqual([member, false]);
    }
  );

  test.each([
    ["total", total, "sessions_unknown"],
    ["total", total, "hours_unknown"],
    ["total", total, "open_ms_unknown"],
    ...rowHolders.flatMap(([name, object]) =>
      ["hours", "hours_unknown", "model_calls", "calls_unknown", "unpriced"].map(
        (member) => [name, object, member] as const
      )
    ),
    ["cost", cost, "usd"],
    ["cost", cost, "usd_unknown"],
    ["cost", cost, "calls_unknown"],
    ["others", others, "sessions_unknown"],
    ["a role", role, "sessions"],
    ["a role", role, "sessions_unknown"],
    ["per_proof", perProof, "work_ms_reason"],
    ["per_proof", perProof, "usd_reason"],
  ] as const)("%s's %s is never left out, also while its number is known", (_, object, member) => {
    expect(accepts(object.schema, object.without(member))).toBe(false);
  });

  test.each(rowHolders)("%s's hours_unknown is null while its hours count is known", (_, row) => {
    expect(accepts(row.schema, row.with({ hours: 0 }))).toBe(true);
    const beside = { hours_unknown: "No hour of the session is published yet." };
    expect(accepts(row.schema, row.with(beside))).toBe(false);
  });

  test("a role's hours are null when a session of the role has no published hour", () => {
    const unpublished = { hours: null, hours_unknown: "No hour of the session is published yet." };
    const roleUnknown = {
      hours: null,
      hours_unknown: "1 session of the role has no published hour.",
    };
    for (const [name, at] of [
      ["a top session", (answer: Item) => answer.roles[0]?.top[0]],
      ["a session row", (answer: Item) => answer.sessions[0]],
    ] as const) {
      const roleKnown = changed(item(), at, unpublished);
      expect([name, accepts(experimentItemSchema, roleKnown)]).toEqual([name, false]);
      const both = changed(roleKnown, (answer) => answer.roles[0], roleUnknown);
      expect([name, accepts(experimentItemSchema, both)]).toEqual([name, true]);
    }
    // A session of another role leaves this role's count known.
    const otherRole = { ...session, session_id: "s-2", role: "reviewer", ...unpublished };
    expect(accepts(experimentItemSchema, { ...item(), sessions: [session, otherRole] })).toBe(true);
  });

  test.each(rowHolders)(
    "in %s, model_calls and unpriced are null together under calls_unknown, which is null while they are known",
    (_, row) => {
      const why = "No hour of the session is published yet.";
      const calls = (members: object) => accepts(row.schema, row.with(members));
      expect(calls({ model_calls: null, unpriced: null, calls_unknown: why })).toBe(true);
      expect(calls({ model_calls: null, calls_unknown: why })).toBe(false);
      expect(calls({ unpriced: null, calls_unknown: why })).toBe(false);
      // A published zero is 0, with no reason.
      expect(calls({ model_calls: 0, unpriced: 0 })).toBe(true);
      expect(calls({ model_calls: 0, unpriced: 0, calls_unknown: why })).toBe(false);
    }
  );

  test("a known 0 stays 0", () => {
    const zero = changed(item(), (answer) => answer.cost, { usd: 0, model_calls: 0 });
    expect(accepts(experimentItemSchema, zero)).toBe(true);
  });

  test.each([
    ["cost", cost],
    ["others", others],
    ["per_proof", perProof],
    ...rowHolders,
    ["a comparison selection", aSelection],
    ["a comparison period", aPeriod],
  ] as const)("%s's usd is rounded to 6 decimal places", (_, object) => {
    expect(accepts(object.schema, object.with({ usd: 7.654321 }))).toBe(true);
    expect(accepts(object.schema, object.with({ usd: 2_468.5 }))).toBe(true);
    expect(accepts(object.schema, object.with({ usd: 7.6543219 }))).toBe(false);
  });

  // The server computes each duration in integer nanoseconds and sends the exact decimal number of
  // milliseconds: 1 ns is 0.000001 ms.
  test.each([
    ["total.open_ms", total, (ms: number) => ({ open_ms: ms })],
    ["a part of total", total, (ms: number) => ({ parts: { ...parts, idle: ms } })],
    ["a session row's open_ms", sessionRow, (ms: number) => ({ open_ms: ms })],
    ["a part of a role", role, (ms: number) => ({ parts: { ...parts, work: ms } })],
    ["a session row's state", sessionRow, (ms: number) => ({ states: { ...states, model: ms } })],
    ["a role's state", role, (ms: number) => ({ states: { ...states, tool: ms } })],
    ["a tool's ms", others, (ms: number) => ({ tools: [{ ...tools[0], ms }] })],
    ["a tool's work_ms", topSession, (ms: number) => ({ tools: [{ ...tools[0], work_ms: ms }] })],
    ["a comparison selection's work_ms", aSelection, (ms: number) => ({ work_ms: ms })],
    ["a comparison period's open_ms", aPeriod, (ms: number) => ({ open_ms: ms })],
    [
      "a comparison period role's work_ms",
      holder(
        experimentComparisonSchema,
        () => comparison([]),
        (answer) => answer.selections[0]?.periods[0]?.roles[0]
      ),
      (ms: number) => ({ work_ms: ms }),
    ],
  ] as const)(
    "%s is exact to the nanosecond: milliseconds with at most 6 decimal places",
    (_, object, members) => {
      for (const [ms, valid] of [
        [0.000001, true],
        [1_234.567891, true],
        [9_000_000, true],
        [1_234.5678912, false],
        [-0.000001, false],
      ] as const)
        expect([ms, accepts(object.schema, object.with(members(ms)))]).toEqual([ms, valid]);
    }
  );

  test("per_proof.work_ms keeps its round-down to a whole millisecond", () => {
    expect(accepts(perProof.schema, perProof.with({ work_ms: 9_000_001 }))).toBe(true);
    expect(accepts(perProof.schema, perProof.with({ work_ms: 9_000_000.5 }))).toBe(false);
  });

  test("numbers that share one reason are null together", () => {
    const why = "The store refused the read of the sessions.";
    for (const members of [
      { model_calls: null },
      { unpriced: null },
      { uncosted: null },
      { model_calls: null, unpriced: null },
    ])
      expect(
        accepts(
          experimentItemSchema,
          changed(item(), (answer) => answer.cost, { ...members, calls_unknown: why })
        )
      ).toBe(false);
    for (const members of [{ sessions: null }, { unmeasured: null }])
      expect(
        accepts(
          experimentItemSchema,
          changed({ ...item(), roles: [] }, (answer) => answer.total, {
            ...members,
            sessions_unknown: why,
          })
        )
      ).toBe(false);
  });

  test("per_proof's reasons are null while their numbers are known; elsewhere a reason may stand beside a known number", () => {
    for (const reason of ["work_ms_reason", "usd_reason"])
      expect(
        accepts(
          experimentItemSchema,
          changed(item(), (answer) => answer.per_proof, { [reason]: "x" })
        )
      ).toBe(false);
    const besideOpen = changed(item(), (answer) => answer.total, {
      open_ms_unknown: "2 sessions have no transcript span.",
    });
    expect(accepts(experimentItemSchema, besideOpen)).toBe(true);
    const besideUsd = changed(item(), (answer) => answer.cost, {
      usd_unknown: "1 session's calls are not priced yet.",
    });
    expect(accepts(experimentItemSchema, besideUsd)).toBe(true);
  });

  describe("a role whose session count is not known", () => {
    const uncertain = {
      reason: "uncertain_session",
      detail: "1 session of the role has a second live tie that is not resolved.",
    };
    const counted = (members: object) => {
      const answer = changed(item(), (whole) => whole.roles[0], members);
      return [answer.roles.map((each) => each.role), accepts(experimentItemSchema, answer)];
    };

    test("keeps its place in roles, with a null count and its reason", () => {
      expect(counted({ sessions: null, sessions_unknown: uncertain })).toEqual([["prover"], true]);
      expect(counted({ sessions: null, sessions_unknown: null })).toEqual([["prover"], false]);
      expect(counted({ sessions_unknown: uncertain })).toEqual([["prover"], false]);
      const unsaid = changed(item(), (whole) => whole.roles[0], { sessions: null });
      Reflect.deleteProperty(unsaid.roles[0] ?? {}, "sessions_unknown");
      expect(accepts(experimentItemSchema, unsaid)).toBe(false);
      for (const wrong of [
        uncertain.detail,
        { reason: uncertain.reason },
        { detail: uncertain.detail },
        { ...uncertain, reason: "" },
        { ...uncertain, detail: "" },
        { ...uncertain, extra: 1 },
      ])
        expect([wrong, counted({ sessions: null, sessions_unknown: wrong })]).toEqual([
          wrong,
          [["prover"], false],
        ]);
    });

    test("has its unmeasured count null under the same reason, and only then", () => {
      const unknown = { sessions: null, sessions_unknown: uncertain };
      expect(counted({ ...unknown, unmeasured: null })).toEqual([["prover"], true]);
      expect(counted({ unmeasured: null })).toEqual([["prover"], false]);
      expect(counted({ ...unknown, unmeasured: null, sessions_unknown: null })).toEqual([
        ["prover"],
        false,
      ]);
    });

    test("stays in roles beside a total that a partial read leaves unknown", () => {
      const why = "1 session of the experiment has a second live tie that is not resolved.";
      const partial = changed(
        changed(item(), (whole) => whole.roles[0], { sessions: null, sessions_unknown: uncertain }),
        ({ total }) => total,
        { sessions: null, unmeasured: null, sessions_unknown: why, hours: null, hours_unknown: why }
      );
      expect([
        partial.roles.map((each) => each.role),
        accepts(experimentItemSchema, partial),
      ]).toEqual([["prover"], true]);
    });
  });

  test("each source gives its read time, the newest publication read, that publication's time, and why it is behind", () => {
    for (const name of ["sessions", "calls", "merges", "grades", "record"] as const)
      for (const member of ["observed_at", "version", "published_at", "reason"]) {
        const answer = item();
        Reflect.deleteProperty(answer.sources[name], member);
        expect([name, member, accepts(experimentItemSchema, answer)]).toEqual([
          name,
          member,
          false,
        ]);
      }
    const { record: _, ...withoutRecord } = item().sources;
    expect(accepts(experimentItemSchema, { ...item(), sources: withoutRecord })).toBe(false);
  });

  test("a source's published_at is the instant of its version, except the merge facts' opaque version", () => {
    const sourced = (
      name: "sessions" | "calls" | "merges" | "grades" | "record",
      members: object
    ) =>
      accepts(
        experimentItemSchema,
        changed(item(), (answer) => answer.sources[name], members)
      );
    for (const name of ["sessions", "calls", "grades", "record"] as const) {
      const { version } = item().sources[name];
      const sameInstant = version.replace("Z", ".000Z");
      expect([name, sourced(name, { published_at: sameInstant })]).toEqual([name, true]);
      expect([name, sourced(name, { published_at: "2026-12-27T00:10:00Z" })]).toEqual([
        name,
        false,
      ]);
    }
    expect(sourced("merges", { published_at: "2026-12-26T23:00:00Z" })).toBe(true);
  });

  test("the record is unknown with no reading and a reason, and its source then names no version", () => {
    const why = "No run has the ID.";
    const unknownSource = { observed_at: at, version: null, published_at: null, reason: why };
    const withRecord = (record: object, recordSource: object = unknownSource) => {
      const answer = changed(item(), (whole) => whole.record, record);
      Object.assign(answer.sources.record, recordSource);
      return accepts(experimentItemSchema, answer);
    };
    expect(withRecord({ readings: [], reason: why })).toBe(true);
    expect(withRecord({ readings: [] })).toBe(false);
    expect(withRecord({ reason: why })).toBe(false);
    const { record: recordSource } = item().sources;
    expect(withRecord({ readings: [], reason: why }, { ...recordSource, reason: why })).toBe(false);
    // A server with no MLflow access configured sends the record as null, with the reason in
    // `sources.record`.
    const noAccess = { ...item(), record: null };
    Object.assign(noAccess.sources.record, { ...unknownSource, observed_at: null });
    expect(accepts(experimentItemSchema, noAccess)).toBe(true);
    Object.assign(noAccess.sources.record, recordSource);
    expect(accepts(experimentItemSchema, noAccess)).toBe(false);
    const { record: __, ...noRecord } = item();
    expect(accepts(experimentItemSchema, noRecord)).toBe(false);
  });

  test("a known record's source names its newest reading", () => {
    const next = { at: "2026-12-26T20:05:02Z", step: 1_798_315_502_000, values: {} };
    const readings = [...item().record.readings, next];
    const named = (time: string) => {
      const answer = changed(item(), (whole) => whole.record, { readings });
      Object.assign(answer.sources.record, { version: time, published_at: time });
      return accepts(experimentItemSchema, answer);
    };
    expect(named(next.at)).toBe(true);
    expect(named("2026-12-26T19:05:02Z")).toBe(false);
  });

  test("a record reading holds only LINUX-3995's six metric keys", () => {
    const other = changed(item(), (answer) => answer.record, {
      readings: [{ at, step: 1, values: { "checked.points": 0, "derived.rate": 1 } }],
    });
    expect(accepts(experimentItemSchema, other)).toBe(false);
    const listed = changed(item(), (answer) => answer.record, {
      metrics: ["checked.points", "derived.rate"],
    });
    expect(accepts(experimentItemSchema, listed)).toBe(false);
    const some = changed(item(), (answer) => answer.record, {
      readings: [{ at: "2026-12-26T19:05:02Z", step: 1, values: { "checked.points": 0 } }],
    });
    expect(accepts(experimentItemSchema, some)).toBe(true);
  });

  test("the top-level item has no label", () => {
    expect(accepts(experimentItemSchema, { ...item(), label: null })).toBe(true);
  });

  test("when the read of the sessions fails, total.hours is not known", () => {
    const why = "The store refused the read of the sessions.";
    const failed = { sessions: null, unmeasured: null, sessions_unknown: why };
    const noHours = { ...failed, hours: null, hours_unknown: why };
    const noRoles = changed({ ...item(), roles: [] }, ({ total }) => total, noHours);
    expect(accepts(experimentItemSchema, noRoles)).toBe(true);
    const hoursKnown = changed({ ...item(), roles: [] }, ({ total }) => total, failed);
    expect(accepts(experimentItemSchema, hoursKnown)).toBe(false);
  });

  test("total.sessions is never 0: a read with no eligible tie gives null with the reason", () => {
    const zero = changed(item(), ({ total }) => total, { sessions: 0 });
    expect(accepts(experimentItemSchema, zero)).toBe(false);
  });

  test("a day's null count needs delivered's reason, as delivered's own counts do", () => {
    for (const count of ["merges", "proofs", "proof_changes"])
      for (const [why, accepted] of [
        ["No coverage of the day.", true],
        [null, false],
      ] as const) {
        const answer = changed(item(), (day) => day.delivered.days[0], { [count]: null });
        Object.assign(answer.delivered, { reason: why });
        expect([count, why, accepts(experimentItemSchema, answer)]).toEqual([count, why, accepted]);
      }
  });

  test("a change lists its files, each with the reason the proof rule could not read it", () => {
    for (const [name, at] of [
      ["a pull", (answer: Item) => answer.delivered.pulls[0]],
      ["a direct push", (answer: Item) => answer.delivered.commits[0]],
    ] as const) {
      const lists = (changed_paths: unknown) =>
        accepts(experimentItemSchema, changed(item(), at, { changed_paths }));
      const read = { path: "proofs/c.v", reason: null };
      const unread = {
        path: "proofs/d.v",
        reason: "The merge facts give no reason for this file.",
      };
      expect([name, lists([read, unread])]).toEqual([name, true]);
      // A merge whose comparison is unavailable lists no file.
      expect([name, lists([])]).toEqual([name, true]);
      for (const wrong of [
        ["proofs/c.v"],
        null,
        [{ path: "proofs/c.v" }],
        [{ ...read, reason: "" }],
      ])
        expect([name, wrong, lists(wrong)]).toEqual([name, wrong, false]);
    }
  });

  test("per_proof's numbers are null while proofs is not known or 0, or while their totals are not known", () => {
    const why = { work_ms_reason: "No delivered proof in the window.", usd_reason: "No proof." };
    for (const proofs of [null, 0]) {
      const both = changed(item(), (answer) => answer.per_proof, {
        proofs,
        work_ms: null,
        usd: null,
        ...why,
      });
      expect([proofs, accepts(experimentItemSchema, both)]).toEqual([proofs, true]);
      for (const known of [
        { work_ms: 9_000_000, work_ms_reason: null },
        { usd: 41.2, usd_reason: null },
      ])
        expect([
          proofs,
          known,
          accepts(
            experimentItemSchema,
            changed(both, (answer) => answer.per_proof, known)
          ),
        ]).toEqual([proofs, known, false]);
    }
    const noWork = changed(item(), (answer) => answer.total, {
      parts: { ...parts, work: null },
      parts_unknown: [{ part: "work", reason: "No R6 set covers the window." }],
    });
    expect(accepts(experimentItemSchema, noWork)).toBe(false);
    const workUnknown = changed(noWork, (answer) => answer.per_proof, {
      work_ms: null,
      work_ms_reason: "No R6 set covers the window.",
    });
    expect(accepts(experimentItemSchema, workUnknown)).toBe(true);
    const noUsd = changed(item(), (answer) => answer.cost, {
      usd: null,
      usd_unknown: "The store refused the read of the calls.",
    });
    expect(accepts(experimentItemSchema, noUsd)).toBe(false);
    const usdUnknown = changed(noUsd, (answer) => answer.per_proof, {
      usd: null,
      usd_reason: "The store refused the read of the calls.",
    });
    expect(accepts(experimentItemSchema, usdUnknown)).toBe(true);
  });

  test("the wire example's parts hold the design's three sums", () => {
    const sum = (...members: (keyof typeof parts)[]) =>
      members.reduce((whole, member) => whole + parts[member], 0);
    expect(
      sum(
        "work",
        "waiting",
        "stalled",
        "interrupted",
        "outside_classifier",
        "residual_gap",
        "unknown"
      )
    ).toBe(session.open_ms);
    expect(sum("waiting", "interrupted", "outside_classifier", "failed_request_in_model")).toBe(
      sum(
        "refused_model_call",
        "failed_model_request",
        "build_wait",
        "ci_wait",
        "merge_queue_wait",
        "person_wait",
        "agent_wait",
        "command_wait",
        "idle",
        "interrupted_other",
        "cause_unknown"
      )
    );
    expect(sum("model_work", "failed_request_in_model")).toBe(states.model);
  });
});

describe("the item's grades", () => {
  const withGrades = (grades: unknown) => ({ ...item(), grades });
  const measureWith = (members: object) =>
    withGrades({ measures: [{ ...gradeMeasure("acme-boot"), ...members }], reason: null });
  const graded = (members: object) => accepts(experimentItemSchema, measureWith(members));

  test("keep one item for each measure, also two measures with one commit and equal counts", () => {
    const { measures } = item().grades;
    expect(measures.map(({ measure: name }) => name)).toEqual(["acme-boot", "acme-boot-points"]);
    expect(measures[0]?.runs).toEqual(measures[1]?.runs);
    expect(accepts(experimentItemSchema, item())).toBe(true);
    const twice = withGrades({
      measures: [gradeMeasure("acme-boot"), gradeMeasure("acme-boot")],
      reason: null,
    });
    expect(accepts(experimentItemSchema, twice)).toBe(false);
  });

  test("accept a read with no measure beside its reason, and refuse a member that a measure or a run does not list", () => {
    expect(
      accepts(experimentItemSchema, withGrades({ measures: [], reason: "No grade read yet." }))
    ).toBe(true);
    const byRepository = withGrades({
      repositories: [],
      functions_added: null,
      points_added: null,
      covers_window: false,
      reason: "No grade read yet.",
    });
    expect(accepts(experimentItemSchema, byRepository)).toBe(false);
    for (const member of ["measure", "coverage", "before", "runs", "added", "reason"]) {
      const answer = item();
      Reflect.deleteProperty(answer.grades.measures[0] ?? {}, member);
      expect([member, accepts(experimentItemSchema, answer)]).toEqual([member, false]);
    }
    for (const member of Object.keys(run)) {
      const answer = item();
      Reflect.deleteProperty(answer.grades.measures[0]?.runs?.[0] ?? {}, member);
      expect([member, accepts(experimentItemSchema, answer)]).toEqual([member, false]);
    }
    for (const member of Object.keys(added)) {
      const answer = item();
      Reflect.deleteProperty(answer.grades.measures[0]?.added ?? {}, member);
      expect([member, accepts(experimentItemSchema, answer)]).toEqual([member, false]);
    }
  });

  test("a run's fields other than its counts are sent as the reader returns them, null included, with no reason", () => {
    const counts = ["build_functions", "build_proofs", "build_links", "points", "totals"];
    const nulls = Object.fromEntries(
      Object.keys(run)
        .filter((member) => !counts.includes(member) && member !== "reason")
        .map((member) => [member, null])
    );
    expect(Object.keys(nulls)).toHaveLength(13);
    expect(graded({ runs: [run, later, { ...later, ...nulls }] })).toBe(true);
  });

  test("a run's totals are its denominators: a null total needs no reason", () => {
    for (const member of ["points", "functions", "proofs", "links"]) {
      const totals = { ...run.totals, [member]: null };
      expect([member, graded({ runs: [{ ...run, totals }, later] })]).toEqual([member, true]);
    }
  });

  test("runs not known makes added not known; before is a graded run", () => {
    const why = "No complete listing covers the window.";
    expect(graded({ runs: null, added: null, reason: why })).toBe(true);
    expect(graded({ runs: null, reason: why })).toBe(false);
    const fromBefore = { ...added, from: baseline.pushed_at, covers_window: true };
    expect(graded({ before: baseline, added: fromBefore, reason: null })).toBe(true);
    const awaiting = { ...baseline, state: "awaiting load" };
    expect(graded({ before: awaiting, added: fromBefore, reason: null })).toBe(false);
  });

  test("added covers the window exactly when its first endpoint is before", () => {
    const fromBefore = { ...added, from: baseline.pushed_at };
    const endpoints = (before: object | null, covers_window: boolean) =>
      graded({
        before,
        added: { ...fromBefore, covers_window },
        reason: before === null ? "No graded run in the seven days before the window." : null,
      });
    expect(endpoints(baseline, true)).toBe(true);
    expect(endpoints(baseline, false)).toBe(false);
    expect(endpoints(null, false)).toBe(true);
    expect(endpoints(null, true)).toBe(false);
  });

  test("each count of added is null on its own, under a measure reason that names it", () => {
    for (const [field, other] of [
      ["build_functions", "points"],
      ["points", "build_functions"],
    ] as const) {
      const unknown = (reason: string | null) =>
        graded({ added: { ...added, [field]: null }, reason });
      expect([field, unknown(`No baseline; the newest run's ${field} is not known.`)]).toEqual([
        field,
        true,
      ]);
      expect([field, unknown(`No baseline; the newest run's ${other} is not known.`)]).toEqual([
        field,
        false,
      ]);
      expect([field, unknown(null)]).toEqual([field, false]);
    }
  });

  test("with no graded run in the window, added is null with the reason, never 0", () => {
    const covered = { ...added, from: baseline.pushed_at, covers_window: true };
    expect(graded({ runs: [], added: null, reason: "No graded run in the window." })).toBe(true);
    expect(graded({ before: baseline, runs: [], added: covered, reason: null })).toBe(false);
    const awaiting = [{ ...later, state: "awaiting load" }];
    expect(graded({ before: baseline, runs: awaiting, added: covered, reason: null })).toBe(false);
  });

  test("with no before, added needs two graded runs in the window", () => {
    expect(
      graded({ before: baseline, runs: [later], added: { ...added, covers_window: true } })
    ).toBe(true);
    expect(graded({ runs: [later] })).toBe(false);
    const why = "No graded run in the seven days before the window, and one in the window.";
    expect(graded({ runs: [later], added: null, reason: why })).toBe(true);
  });
});

// Each kind of number that can be null, the object that holds it, and its reason member (R8). Each
// case gives the answer with the numbers null and the reason set to `why`.
type NullCase = [string, z.ZodType, (why: string | null) => unknown];
const nullIn = (
  name: string,
  object: Holder,
  members: (why: string | null) => object
): NullCase => [name, object.schema, (why) => object.with(members(why))];
const roleHoursUnknown = {
  hours: null,
  hours_unknown: "1 session of the role has no published hour.",
};
const nullNumbers: NullCase[] = [
  [
    "total.sessions and total.unmeasured, by sessions_unknown",
    experimentItemSchema,
    (why) =>
      changed({ ...item(), roles: [] }, (answer) => answer.total, {
        sessions: null,
        unmeasured: null,
        sessions_unknown: why,
        hours: null,
        hours_unknown: "The store refused the read of the sessions.",
      }),
  ],
  nullIn("total.hours, by hours_unknown", total, (why) => ({ hours: null, hours_unknown: why })),
  nullIn("total.open_ms, by open_ms_unknown", total, (why) => ({
    open_ms: null,
    open_ms_unknown: why,
  })),
  [
    "cost.usd, by usd_unknown",
    experimentItemSchema,
    (why) =>
      changed(
        changed(item(), (answer) => answer.per_proof, { usd: null, usd_reason: "No cost." }),
        (answer) => answer.cost,
        { usd: null, usd_unknown: why }
      ),
  ],
  nullIn("cost.model_calls, unpriced and uncosted, by calls_unknown", cost, (why) => ({
    model_calls: null,
    unpriced: null,
    uncosted: null,
    calls_unknown: why,
  })),
  nullIn("others.sessions, by sessions_unknown", others, (why) => ({
    sessions: null,
    sessions_unknown: why,
  })),
  nullIn("others.usd, by usd_unknown", others, (why) => ({ usd: null, usd_unknown: why })),
  nullIn("a role's hours, by hours_unknown", role, (why) => ({ hours: null, hours_unknown: why })),
  nullIn("a role's sessions, by sessions_unknown", role, (why) => ({
    sessions: null,
    sessions_unknown: why === null ? null : { reason: "uncertain_session", detail: why },
  })),
  [
    "a session row's hours, by hours_unknown",
    experimentItemSchema,
    (why) =>
      changed(
        changed(item(), (answer) => answer.roles[0], roleHoursUnknown),
        (answer) => answer.sessions[0],
        {
          hours: null,
          hours_unknown: why,
        }
      ),
  ],
  [
    "a role's top session's hours, by hours_unknown",
    experimentItemSchema,
    (why) =>
      changed(
        changed(item(), (answer) => answer.roles[0], roleHoursUnknown),
        (answer) => answer.roles[0]?.top[0],
        {
          hours: null,
          hours_unknown: why,
        }
      ),
  ],
  ...rowHolders.flatMap(([name, row]) => [
    nullIn(`${name}'s model_calls and unpriced, by calls_unknown`, row, (why) => ({
      model_calls: null,
      unpriced: null,
      calls_unknown: why,
    })),
    nullIn(`${name}'s usd, by usd_unknown`, row, (why) => ({ usd: null, usd_unknown: why })),
  ]),
  ...(
    [
      ["a session row", sessionRow],
      ["a role's top session", topSession],
    ] as const
  ).map(([name, row]) =>
    nullIn(`${name}'s open_ms, by open_ms_unknown`, row, (why) => ({
      open_ms: null,
      open_ms_unknown: why,
    }))
  ),
  ...toolHolders.map(([name, object]) =>
    nullIn(`the work_ms of ${name}'s tool list, by tools_work_unknown`, object, (why) => ({
      tools: [{ class: "build", ms: 120_000, work_ms: null, starts: 3 }],
      tools_work_unknown: why,
    }))
  ),
  ...["merges", "proofs", "proof_changes", "unknown"].map((count) =>
    nullIn(
      `delivered.${count}, by reason`,
      holder(experimentItemSchema, item, (answer) => answer.delivered),
      (why) => ({ [count]: null, reason: why })
    )
  ),
  nullIn("per_proof.work_ms, by work_ms_reason", perProof, (why) => ({
    work_ms: null,
    work_ms_reason: why,
  })),
  nullIn("per_proof.usd, by usd_reason", perProof, (why) => ({ usd: null, usd_reason: why })),
  ...["build_functions", "build_proofs", "build_links", "points"].map((count) =>
    nullIn(
      `a grade run's ${count}, by the run's reason`,
      holder(experimentItemSchema, item, (answer) => answer.grades.measures[0]?.runs?.[0]),
      (why) => ({ [count]: null, reason: why })
    )
  ),
  ...["before", "added"].map((member) =>
    nullIn(
      `a grade measure's ${member}, by the measure's reason`,
      holder(experimentItemSchema, item, (answer) => answer.grades.measures[0]),
      (why) => ({ [member]: null, reason: why })
    )
  ),
  nullIn(
    "a grade measure's runs and added, by the measure's reason",
    holder(experimentItemSchema, item, (answer) => answer.grades.measures[0]),
    (why) => ({ runs: null, added: null, reason: why })
  ),
  nullIn(
    "sources.merges.published_at, by the source's reason",
    holder(experimentItemSchema, item, (answer) => answer.sources.merges),
    (why) => ({ published_at: null, reason: why })
  ),
  ...(["sessions", "calls", "grades"] as const).map((name) =>
    nullIn(
      `sources.${name}.version and published_at, by the source's reason`,
      holder(experimentItemSchema, item, (answer) => answer.sources[name]),
      (why) => ({ version: null, published_at: null, reason: why })
    )
  ),
  nullIn(
    "a collection item's sessions, by sessions_unknown",
    holder(experimentCollectionSchema, collection, (answer) => answer.items[0]),
    (why) => ({ sessions: null, sessions_unknown: why })
  ),
  ...(
    [
      ["a comparison selection", aSelection],
      ["a comparison period", aPeriod],
    ] as const
  ).flatMap(([name, object]) =>
    (
      [
        ["proofs", "proofs_reason"],
        ["work_ms", "work_ms_reason"],
        ["usd", "usd_reason"],
        ["open_ms", "open_ms_unknown"],
      ] as const
    ).map(([number, reason]) =>
      nullIn(`${name}'s ${number}, by ${reason}`, object, (why) => ({
        [number]: null,
        [reason]: why,
      }))
    )
  ),
  nullIn(
    "a comparison period's role work_ms, by work_ms_reason",
    holder(
      experimentComparisonSchema,
      () => comparison([]),
      (answer) => answer.selections[0]?.periods[0]?.roles[0]
    ),
    (why) => ({ work_ms: null, work_ms_reason: why })
  ),
  nullIn(
    "a comparison selection's role work_ms, by work_ms_reason",
    holder(
      experimentComparisonSchema,
      () => comparison([]),
      (answer) => answer.selections[0]?.roles[0]
    ),
    (why) => ({ work_ms: null, work_ms_reason: why })
  ),
  ...(
    [
      ["baseline", "baseline_reason"],
      ["compared", "compared_reason"],
    ] as const
  ).map(([number, reason]) =>
    nullIn(`a measure's ${number} and difference, by ${reason}`, aMeasure, (why) => ({
      [number]: null,
      difference: null,
      [reason]: why,
    }))
  ),
  nullIn("a measure's spread, by spread_reason", aMeasure, (why) => ({
    spread: null,
    spread_reason: why,
  })),
];

test.each(nullNumbers)(
  "%s: null with its reason is accepted, and with a null reason refused",
  (_, schema, answer) => {
    expect(accepts(schema, answer("The store refused the read."))).toBe(true);
    expect(accepts(schema, answer(null))).toBe(false);
  }
);

describe("the collection's answer", () => {
  test("is a list answer with its window, and no generation pin", () => {
    expect(accepts(experimentCollectionSchema, collection())).toBe(true);
    for (const member of ["items", "total", "total_unknown", "limit", "offset", "window"]) {
      const answer = collection();
      Reflect.deleteProperty(answer, member);
      expect([member, accepts(experimentCollectionSchema, answer)]).toEqual([member, false]);
    }
    expect(accepts(experimentCollectionSchema, { ...collection(), limit: 0 })).toBe(false);
    expect(accepts(experimentCollectionSchema, { ...collection(), generation: "g-1" })).toBe(false);
  });

  test("total is null with total_unknown while the list may be incomplete, never 0 beside an unverified candidate", () => {
    const listed = (members: object) =>
      accepts(experimentCollectionSchema, { ...collection(), ...members });
    const candidate = {
      reason: "unverified_candidate",
      detail: "experiment:exp-b is linked to the project and not verified.",
    };
    const refused = {
      reason: "membership_refused",
      detail: "The membership replica refused the read.",
    };
    // Zero confirmed items beside one unverified candidate.
    expect(listed({ items: [], total: null, total_unknown: candidate })).toBe(true);
    expect(listed({ items: [], total: 0, total_unknown: candidate })).toBe(false);
    expect(listed({ total: null, total_unknown: refused })).toBe(true);
    expect(listed({ total: null, total_unknown: null })).toBe(false);
    expect(listed({ total: 2, total_unknown: refused })).toBe(false);
    // A known empty list is 0.
    expect(listed({ items: [], total: 0, total_unknown: null })).toBe(true);
    for (const wrong of [
      { ...candidate, reason: "not_listed_yet" },
      { reason: "unverified_candidate" },
      { ...candidate, detail: "" },
      { ...candidate, extra: 1 },
      "unverified_candidate",
    ])
      expect([wrong, listed({ total: null, total_unknown: wrong })]).toEqual([wrong, false]);
  });

  test("a window the read model does not cover answers empty items and a null total with window_not_covered, never 0", () => {
    const listed = (members: object) =>
      accepts(experimentCollectionSchema, { ...collection(), ...members });
    const outside = {
      reason: "window_not_covered",
      detail: "The read model covers 2026-12-20T00:00:00Z to 2026-12-24T00:00:00Z.",
    };
    expect(listed({ items: [], total: null, total_unknown: outside })).toBe(true);
    expect(listed({ items: [], total: 0, total_unknown: outside })).toBe(false);
    expect(listed({ items: [], total: 0, total_unknown: null })).toBe(true);
    expect(listed({ total: 2, total_unknown: outside })).toBe(false);
    for (const wrong of [
      { ...outside, detail: "" },
      { reason: outside.reason },
      { ...outside, reason: "window_outside" },
    ])
      expect([wrong, listed({ items: [], total: null, total_unknown: wrong })]).toEqual([
        wrong,
        false,
      ]);
  });

  test("each item is a label, its experiment and its session count, which is never 0: a label with no returned tie has a null count", () => {
    const first = holder(experimentCollectionSchema, collection, (answer) => answer.items[0]);
    expect(accepts(first.schema, first.with({ sessions: 0 }))).toBe(false);
    expect(accepts(first.schema, first.with({ issues: ["ACME-12"] }))).toBe(false);
    for (const member of ["label", "experiment", "sessions", "sessions_unknown"])
      expect([member, accepts(first.schema, first.without(member))]).toEqual([member, false]);
  });
});

describe("the comparison's answer", () => {
  const compares = (value: unknown) => accepts(experimentComparisonSchema, value);

  test("accepts a whole answer, and refuses a member the contract does not list or leaves out, at any depth", () => {
    expect(compares(comparison([measure("part_share:work")]))).toBe(true);
    const method = holder(
      experimentComparisonSchema,
      () => comparison([]),
      (answer) => answer.method
    );
    for (const [name, object, members] of [
      ["method", method, Object.keys(comparison([]).method)],
      ["a selection", aSelection, Object.keys(selection(0))],
      ["a period", aPeriod, Object.keys(period(0))],
      ["a measure", aMeasure, Object.keys(measure("part_share:work"))],
    ] as const) {
      expect([name, compares(object.with({ extra: 1 }))]).toEqual([name, false]);
      for (const member of members)
        expect([name, member, compares(object.without(member))]).toEqual([name, member, false]);
    }
  });

  test("a measure is a pattern over the parts, any tool class and any role, not a closed list", () => {
    for (const name of [
      "proofs_per_agent_hour",
      "proofs_per_dollar",
      "part_share:model_work",
      "part_share:work",
      "part_share:cause_unknown",
      "tool_share:build",
      "tool_share:a class the pipeline adds later",
      "role_share:prover",
    ])
      expect([name, compares(comparison([measure(name)]))]).toEqual([name, true]);
    for (const name of ["part_share:no_such_part", "tool_share:", "role_share:", "share", "proofs"])
      expect([name, compares(comparison([measure(name)]))]).toEqual([name, false]);
  });

  test("smallest_open_hours holds a minimum or null for each time-split measure", () => {
    const minimums = (smallest_open_hours: object) =>
      compares(changed(comparison([]), (answer) => answer.method, { smallest_open_hours }));
    expect(minimums({ "part_share:idle": 12.5, "tool_share:edit": null })).toBe(true);
    for (const key of ["proofs_per_dollar", "part_share:no_such_part", "share"])
      expect([key, minimums({ [key]: 12 })]).toEqual([key, false]);
    expect(minimums({ "part_share:idle": -1 })).toBe(false);
  });

  test("the method cuts each selection into 4 periods, with a margin of 0 or more", () => {
    const method = (members: object) =>
      compares(changed(comparison([]), (answer) => answer.method, members));
    expect(method({ periods: 5 })).toBe(false);
    expect(method({ margin: 1.5 })).toBe(true);
    expect(method({ margin: -1 })).toBe(false);
  });

  test("margin is deprecated: still sent, and no verdict depends on it", () => {
    const method = (margin: number, scored: object) =>
      compares(
        changed(comparison([{ ...measure("part_share:work"), ...scored }]), (a) => a.method, {
          margin,
        })
      );
    // The difference 0.2 is under 5 times the spread 0.1, and the verdict is still real.
    expect(method(5, {})).toBe(true);
    // The difference 0.2 is over 0 times the spread 0.1, and the verdict is too small to tell.
    expect(method(0, { verdict: "too_small_to_tell", issue_difference: 0.1 })).toBe(true);
  });

  test("a null or absent smallest_open_hours entry sets no minimum, so the measure can still have a verdict", () => {
    expect(compares(comparison([measure("part_share:idle")]))).toBe(true);
    expect(compares(comparison([measure("role_share:prover")]))).toBe(true);
  });

  // The reasons that T3's module gives for a rate it has not measured.
  const noFalseAlarms = {
    false_alarm_rate: null,
    false_alarm_rate_reason: "The false-alarm rate has not been measured.",
  };
  const noDetection = {
    detection_rate: null,
    detection_rate_reason: "The detection rate has not been measured.",
  };

  describe("a measure's false-alarm and detection rates", () => {
    const blocked = (members: object) =>
      compares(
        comparison([
          {
            ...measure("part_share:work"),
            verdict: "not_verifiable",
            reason:
              "Too few observed period pairs could be judged across all held-out experiments.",
            issue_difference: null,
            issue_threshold: null,
            ...members,
          },
        ])
      );

    // T3's fitCalibration gave both mixed cells: false alarms 0/20 with detection unmeasured, and
    // detection 20/20 with false alarms unmeasured.
    test.each([
      [
        "both known, neither with a reason",
        {
          false_alarm_rate: 1 / 20,
          detection_rate: 9 / 20,
          reason: "The held-out calibration detected fewer than half of the doubled shares.",
        },
      ],
      ["both null, each with its own reason", { ...noFalseAlarms, ...noDetection }],
      [
        "false alarms known with no reason, detection null with its reason",
        { false_alarm_rate: 0 / 20, ...noDetection },
      ],
      [
        "detection known with no reason, false alarms null with its reason",
        { detection_rate: 20 / 20, ...noFalseAlarms },
      ],
    ] as const)("each rate is known or null on its own: %s", (_, members) => {
      expect(blocked(members)).toBe(true);
    });

    test("a null rate gives its own reason, which the other rate's reason does not stand for", () => {
      expect(blocked({ false_alarm_rate: null })).toBe(false);
      expect(blocked({ detection_rate: null })).toBe(false);
      expect(blocked({ ...noDetection, false_alarm_rate: null })).toBe(false);
      expect(blocked({ ...noFalseAlarms, detection_rate: null })).toBe(false);
    });

    test.each([
      ["false_alarm_rate", noFalseAlarms.false_alarm_rate_reason],
      ["detection_rate", noDetection.detection_rate_reason],
    ] as const)("a reason beside a known %s is refused", (rate, why) => {
      expect(blocked({ [`${rate}_reason`]: why })).toBe(false);
      expect(blocked({ [rate]: null, [`${rate}_reason`]: why })).toBe(true);
    });

    test.each(["false_alarm_rate", "detection_rate"])(
      "%s is a fraction from 0 to 1: a rate above 1 or below 0 is refused",
      (rate) => {
        for (const [value, valid] of [
          [0, true],
          [1, true],
          [4 / 19, true],
          [17 / 64, true],
          [1.000001, false],
          [21, false],
          [-0.01, false],
          [-Number.MIN_VALUE, false],
        ] as const)
          expect([value, blocked({ [rate]: value })]).toEqual([value, valid]);
      }
    );

    test("the shipped four-hour before-and-after part_share:work cell: false alarms 4/19, detection 17/64", () => {
      // T3Lead6's registered Pair 3: the cell's held-out false alarms exceed the 0.05 limit.
      const pair = {
        ...measure("part_share:work"),
        verdict: "not_verifiable",
        reason: "A held-out experiment exceeded the 5% false-alarm limit.",
        false_alarm_rate: 4 / 19,
        detection_rate: 17 / 64,
        issue_difference: null,
        issue_threshold: null,
      };
      const beforeAfter = (scored: object) =>
        compares({
          ...comparison([scored]),
          form: "before_after",
          change_at: "2026-12-26T04:00:00Z",
        });
      expect(beforeAfter(pair)).toBe(true);
      expect(beforeAfter({ ...pair, false_alarm_rate_reason: pair.reason })).toBe(false);
      expect(
        beforeAfter({
          ...pair,
          verdict: "real",
          reason: null,
          issue_difference: 0.2,
          issue_threshold: 0.15,
        })
      ).toBe(false);
    });
  });

  describe("a verdict other than not_verifiable", () => {
    const judged = (members: object) =>
      compares(comparison([{ ...measure("part_share:work"), ...members }]));

    test.each([
      ["real", {}],
      ["too_small_to_tell", { verdict: "too_small_to_tell", issue_difference: 0.1 }],
    ] as const)("%s is decided under a measured false-alarm rate of at most 0.05", (_, verdict) => {
      expect(judged({ ...verdict, false_alarm_rate: 0.05 })).toBe(true);
      expect(judged({ ...verdict, false_alarm_rate: 0.050001 })).toBe(false);
      expect(judged({ ...verdict, false_alarm_rate: 4 / 19 })).toBe(false);
      expect(judged({ ...verdict, ...noFalseAlarms })).toBe(false);
      // The contract withholds a verdict for an unmeasured detection rate from proof rates only.
      expect(judged({ ...verdict, ...noDetection })).toBe(true);
    });

    test("a proof rate has none while its detection rate is unmeasured", () => {
      const proofRate = (members: object) =>
        compares(comparison([{ ...measure("proofs_per_dollar"), ...members }]));
      expect(proofRate({})).toBe(true);
      expect(proofRate(noDetection)).toBe(false);
      expect(proofRate({ verdict: "too_small_to_tell", ...noDetection })).toBe(false);
      expect(
        proofRate({
          ...noDetection,
          verdict: "not_verifiable",
          reason: "Detection has not been measured for proof rates.",
        })
      ).toBe(true);
    });

    test("real passes the measure's issue_threshold: the issue difference's absolute value exceeds it", () => {
      expect(judged({ issue_difference: -0.2 })).toBe(true);
      expect(judged({ issue_difference: 0.15 })).toBe(false);
      expect(judged({ issue_difference: -0.1 })).toBe(false);
      expect(judged({ issue_threshold: null })).toBe(false);
      expect(judged({ issue_difference: null })).toBe(false);
      expect(
        judged({
          verdict: "not_verifiable",
          reason: "The issue contributions for one or both selections are unavailable.",
          issue_difference: null,
          issue_threshold: null,
        })
      ).toBe(true);
    });
  });

  test("a not_verifiable verdict gives its reason, and the other verdicts none", () => {
    const blocked = {
      ...measure("tool_share:build"),
      verdict: "not_verifiable",
      spread: null,
      spread_reason: "A period's tools_work_unknown is set.",
      reason: "A period's tools_work_unknown is set.",
    };
    expect(compares(comparison([blocked]))).toBe(true);
    expect(compares(comparison([{ ...blocked, reason: null }]))).toBe(false);
    expect(compares(comparison([{ ...measure("proofs_per_dollar"), reason: "x" }]))).toBe(false);
  });

  test("a measure's reasons are null while their numbers are known, and difference is null exactly when baseline or compared is", () => {
    const scored = (members: object) =>
      compares(comparison([{ ...measure("part_share:work"), ...members }]));
    for (const reason of ["baseline_reason", "compared_reason", "spread_reason"])
      expect([reason, scored({ [reason]: "x" })]).toEqual([reason, false]);
    const why = "The baseline's open_ms is not known.";
    expect(scored({ baseline: null, baseline_reason: why })).toBe(false);
    expect(scored({ difference: null })).toBe(false);
  });

  test.each([
    ["a selection", aSelection],
    ["a period", aPeriod],
  ] as const)("%s's role has its work and the reason that work is not known", (_, object) => {
    const roles = (members: object) =>
      compares(
        object.with({
          roles: [{ role: "prover", work_ms: 9_000_000, work_ms_reason: null, ...members }],
        })
      );
    expect(roles({})).toBe(true);
    expect(roles({ work_ms_reason: "x" })).toBe(false);
    expect(roles({ extra: 1 })).toBe(false);
    expect(compares(object.with({ roles: [] }))).toBe(true);
  });

  test("a change date makes the form before_after, and its absence two_selections", () => {
    const formed = (form: string, change_at: string | null) =>
      compares({ ...comparison([]), form, change_at });
    expect(formed("two_selections", null)).toBe(true);
    expect(formed("before_after", "2026-12-26T04:00:00Z")).toBe(true);
    expect(formed("before_after", null)).toBe(false);
    expect(formed("two_selections", "2026-12-26T04:00:00Z")).toBe(false);
  });

  test("a comparison has two selections of four periods", () => {
    const one = comparison([]);
    one.selections = [selection(0)];
    expect(compares(one)).toBe(false);
    const three = comparison([]);
    three.selections[0]?.periods.pop();
    expect(compares(three)).toBe(false);
  });
});

test("the JSON Schema that the v2 document publishes keeps each schema's members, and says that the server checks the rules between them", () => {
  const published = z.fromJSONSchema(
    z.toJSONSchema(experimentItemSchema, { target: "draft-2020-12" })
  );
  expect(published.safeParse(item()).success).toBe(true);
  expect(published.safeParse({ ...item(), extra: 1 }).success).toBe(false);
  for (const schema of [
    experimentItemSchema,
    experimentCollectionSchema,
    experimentComparisonSchema,
  ])
    expect(z.toJSONSchema(schema, { target: "draft-2020-12" }).description).toBe(
      "A number that is not known is null, and its reason member says why (INFRA-2946 R8). The server checks that rule, and the other rules between members, before it answers; this JSON Schema does not state them."
    );
});
