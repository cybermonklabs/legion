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
        top_unknown: null,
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
    merged_pulls: {
      repositories: ["acme/exp-a"],
      merges: 2,
      reason: null,
      days: [{ day: "2026-12-26T00:00:00Z", merges: 2 }],
      pulls: [
        { repo: "acme/exp-a", number: 41, sha: "d4e5f6", merged_at: "2026-12-26T21:00:00Z" },
        { repo: "acme/exp-a", number: 42, sha: "0a1b2c", merged_at: "2026-12-26T22:00:00Z" },
      ],
    },
    // The grader's counts: a standing reading from before the window starts each, and the window's
    // newest reading ends it.
    proofs: {
      points: {
        start: 3,
        end: 5,
        added: 2,
        from: "2026-12-26T01:00:00Z",
        through: "2026-12-26T23:05:00Z",
        covers_window: true,
        total: 8,
        reason: null,
      },
      functions: {
        start: 40,
        end: 52,
        added: 12,
        from: "2026-12-26T01:00:00Z",
        through: "2026-12-26T23:05:00Z",
        covers_window: true,
        total: 1_000,
        linked: 12,
        unmeasured: 95,
        reason: null,
      },
    },
    per_proof: {
      points: {
        work_ms: 4_500_000,
        work_ms_reason: null,
        usd: 20.601559,
        usd_reason: null,
        added: 2,
      },
      functions: {
        work_ms: 750_000,
        work_ms_reason: null,
        usd: 3.433593,
        usd_reason: null,
        added: 12,
      },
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
        "functions.proved",
        "functions.linked",
        "functions.not_proved",
        "functions.unmeasured",
        "functions.judged",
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
      readings_unknown: null,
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
        label: "experiment:exp-b",
        experiment: "exp-b",
        sessions: null,
        sessions_unknown: "No tie of the label is returned.",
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
  points: 10,
  points_reason: null,
  functions: 20,
  functions_reason: null,
  merges: 2,
  merges_reason: null,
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
  points: 40,
  points_reason: null,
  functions: 80,
  functions_reason: null,
  merges: 8,
  merges_reason: null,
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
// issue-assigned shares whose absolute value exceeds the measure's threshold. Its calibration has
// one held-out experiment with too few judged pairs to be judged, and the answer names it.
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
  unjudged_experiments: [{ experiment: "exp-d", judged_pairs: 7 }],
  issue_difference: 0.2,
  issue_threshold: 0.15,
  spread_threshold: null,
});
// The proof rates: each grader count per agent hour and per dollar. No minimum sample is measured
// for a grader count, so each is not verifiable, with that reason.
const proofRates = [
  "points_per_agent_hour",
  "points_per_dollar",
  "functions_per_agent_hour",
  "functions_per_dollar",
];
const noGraderMinimum = "There is no measured minimum for grader counts.";
const proofRate = (name: string) => ({
  ...measure(name),
  verdict: "not_verifiable",
  reason: noGraderMinimum,
});
// The merge rate: merged pull requests per agent hour. Its `real` verdict is decided under a
// measured false-alarm rate of at most 0.05 and a difference, 0.2, whose absolute value exceeds
// spread_threshold, 0.15: a calibrated multiplier of 1.5 times the spread 0.1. It has no issue
// difference or issue threshold.
const mergeRateName = "merged_pulls_per_agent_hour";
const mergeRate = {
  ...measure(mergeRateName),
  issue_difference: null,
  issue_threshold: null,
  spread_threshold: 0.15,
};
// The example's measures: the four proof rates, the merge rate, a share of each of the 20 parts,
// and a share of its one tool class and of its one role.
const exampleMeasures = [
  ...proofRates,
  mergeRateName,
  ...Object.keys(parts).map((part) => `part_share:${part}`),
  "tool_share:build",
  "role_share:prover",
];
/** The example's answer: `measures` first, then each other measure of the example. */
const comparison = <M extends { measure: string }>(measures: M[]) =>
  wire({
    method: {
      periods: 4,
      margin: 1,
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
    measures: [
      ...measures,
      ...exampleMeasures
        .filter((name) => !measures.some((scored) => scored.measure === name))
        .map((name) =>
          name === mergeRateName
            ? mergeRate
            : proofRates.includes(name)
              ? proofRate(name)
              : measure(name)
        ),
    ],
  });
/**
 * `answer` with each measure unknown in both selections and in the spread, each reason giving every
 * reason its selection holds, and with a share of each tool class that a selection or a period
 * lists, so that an example whose selection or period changes stays a whole answer. The tests of
 * the measures' own rules write their measures out instead.
 */
function measuresUnknown<A extends { selections: object[]; measures: object[] }>(answer: A): A {
  const reasons = (selection: object | undefined) => {
    const texts: unknown[] = [];
    if (selection !== undefined) {
      if ("parts_unknown" in selection && Array.isArray(selection.parts_unknown))
        for (const entry of selection.parts_unknown)
          if (typeof entry === "object" && entry !== null && "reason" in entry)
            texts.push(entry.reason);
      for (const member of ["tools_unknown", "tools_work_unknown", "open_ms_unknown"])
        texts.push(Reflect.get(selection, member));
    }
    const given = texts.filter((text) => typeof text === "string" && text !== "");
    return given.length > 0 ? given.join(" ") : "This example gives the measure no value.";
  };
  const windows = answer.selections.flatMap((selection) => [
    selection,
    ...(Array.isArray(Reflect.get(selection, "periods")) ? Reflect.get(selection, "periods") : []),
  ]);
  const named = new Set(answer.measures.map((scored) => Reflect.get(scored, "measure")));
  for (const window of windows) {
    const listed = Reflect.get(window, "tools");
    for (const tool of Array.isArray(listed) ? listed : []) {
      const share = `tool_share:${Reflect.get(tool ?? {}, "class")}`;
      if (!named.has(share)) answer.measures.push(measure(share));
      named.add(share);
    }
  }
  for (const scored of answer.measures)
    Object.assign(scored, {
      baseline: null,
      baseline_reason: reasons(answer.selections[0]),
      compared: null,
      compared_reason: reasons(answer.selections[1]),
      difference: null,
      spread: null,
      spread_reason: "This example gives the measure no spread.",
      verdict: "not_verifiable",
      reason: "This example decides no verdict.",
    });
  return answer;
}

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
  at: (answer: A) => object | undefined,
  settle: (whole: A) => A = (whole) => whole
): Holder {
  return {
    schema,
    with: (members) => settle(changed(answer(), at, members)),
    without: (member) => {
      const whole = answer();
      Reflect.deleteProperty(at(whole) ?? {}, member);
      return whole;
    },
  };
}

// The grader counts add none here, so per_proof divides nothing whichever part of total is null.
const total = holder(experimentItemSchema, undivided, (answer) => answer.total);
const role = holder(experimentItemSchema, item, (answer) => answer.roles[0]);
const sessionRow = holder(experimentItemSchema, item, (answer) => answer.sessions[0]);
const topSession = holder(experimentItemSchema, item, (answer) => answer.roles[0]?.top[0]);
const cost = holder(experimentItemSchema, item, (answer) => answer.cost);
const others = holder(experimentItemSchema, item, (answer) => answer.others);
const perPoint = holder(experimentItemSchema, item, (answer) => answer.per_proof.points);
const perFunction = holder(experimentItemSchema, item, (answer) => answer.per_proof.functions);
const points = holder(experimentItemSchema, item, (answer) => answer.proofs.points);
const functions = holder(experimentItemSchema, item, (answer) => answer.proofs.functions);
const mergedPulls = holder(experimentItemSchema, item, (answer) => answer.merged_pulls);
// The objects that hold a grader count, and those that divide by one.
const countHolders: [string, Holder][] = [
  ["proofs.points", points],
  ["proofs.functions", functions],
];
const perCountHolders: [string, Holder][] = [
  ["per_proof.points", perPoint],
  ["per_proof.functions", perFunction],
];
const kinds = ["points", "functions"] as const;
// A per_proof count that divides nothing, as it is while its added is not known or not positive.
const notDivided = {
  work_ms: null,
  work_ms_reason: "No count was added in the window.",
  usd: null,
  usd_reason: "No count was added in the window.",
};
/** `item()` whose grader counts each add none, so no per_proof number is divided. */
function undivided() {
  const whole = item();
  for (const kind of kinds) {
    Object.assign(whole.proofs[kind], { end: whole.proofs[kind].start, added: 0 });
    Object.assign(whole.per_proof[kind], { ...notDivided, added: 0 });
  }
  return whole;
}
/**
 * `item()` with its grader count `kind` changed by `members`, and `per` in its per_proof count. By
 * default per_proof is what the route sends: the item's numbers beside the count's reason over a
 * positive added, and no number otherwise.
 */
function withCount(kind: (typeof kinds)[number], members: object, per?: object) {
  const whole = item();
  const count = Object.assign(whole.proofs[kind], members);
  const sent =
    count.added !== null && count.added > 0
      ? { work_ms_reason: count.reason, usd_reason: count.reason }
      : notDivided;
  Object.assign(whole.per_proof[kind], { added: count.added }, per ?? sent);
  return whole;
}
const aSelection = holder(
  experimentComparisonSchema,
  () => comparison([]),
  (answer) => answer.selections[0],
  measuresUnknown
);
const aPeriod = holder(
  experimentComparisonSchema,
  () => comparison([]),
  (answer) => answer.selections[0]?.periods[0],
  measuresUnknown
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
    for (const [name, object] of [
      ...toolHolders,
      ["cost", cost],
      ["merged_pulls", mergedPulls],
      ...countHolders,
      ...perCountHolders,
    ] as const)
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
  ])("the experiment ID %p follows the launcher's rule: %p", (id, valid) => {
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
    ...perCountHolders.flatMap(([name, object]) =>
      (["work_ms_reason", "usd_reason", "added"] as const).map(
        (member) => [name, object, member] as const
      )
    ),
    ...countHolders.flatMap(([name, object]) =>
      (["added", "reason", "covers_window", "total"] as const).map(
        (member) => [name, object, member] as const
      )
    ),
    ["functions", functions, "linked"],
    ["functions", functions, "unmeasured"],
    ["merged_pulls", mergedPulls, "reason"],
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
    ...perCountHolders,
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
    ["a session row's state", sessionRow, (ms: number) => ({ states: { ...states, waiting: ms } })],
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

  test.each(perCountHolders)("%s.work_ms keeps its round-down to a whole millisecond", (_, per) => {
    expect(accepts(per.schema, per.with({ work_ms: 4_500_001 }))).toBe(true);
    expect(accepts(per.schema, per.with({ work_ms: 4_500_000.5 }))).toBe(false);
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

  test("total.hours_unknown is null while total.hours is known", () => {
    const besideHours = changed(item(), (answer) => answer.total, {
      hours_unknown: "transcripts.messages. Replica status unavailable. Results may be incomplete.",
    });
    expect(item().total.hours).not.toBeNull();
    expect(accepts(experimentItemSchema, besideHours)).toBe(false);
    expect(
      accepts(
        experimentItemSchema,
        changed(besideHours, (answer) => answer.total, { hours: null })
      )
    ).toBe(true);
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
      // One nanosecond is another instant, as one millisecond is, and a tenth fraction digit
      // names no instant the routes read.
      for (const [published_at, same] of [
        [version.replace("Z", ".000000001Z"), false],
        [version.replace("Z", ".001Z"), false],
        [version.replace("Z", ".0000000001Z"), false],
        [version.replace("Z", ".000000000Z"), true],
      ] as const)
        expect([name, published_at, sourced(name, { published_at })]).toEqual([
          name,
          published_at,
          same,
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

  test("readings that may miss some of the window say so beside them, and with no reading the reason says why alone", () => {
    const pastRead = "Its record was last read at 2026-12-26T23:00:00Z.";
    const withRecord = (record: object) =>
      accepts(
        experimentItemSchema,
        changed(item(), (whole) => whole.record, record)
      );
    expect(withRecord({ readings_unknown: pastRead })).toBe(true);
    expect(withRecord({ readings_unknown: null })).toBe(true);
    expect(withRecord({ readings_unknown: "" })).toBe(false);
    // Beside readings the record's own reason stays null: it means the record is unknown.
    expect(withRecord({ reason: pastRead })).toBe(false);
    const unknownSource = { version: null, published_at: null, reason: pastRead };
    const unknown = (record: object) => {
      const answer = changed(item(), (whole) => whole.record, record);
      Object.assign(answer.sources.record, unknownSource);
      return accepts(experimentItemSchema, answer);
    };
    expect(unknown({ readings: [], reason: pastRead, readings_unknown: null })).toBe(true);
    expect(unknown({ readings: [], reason: pastRead, readings_unknown: pastRead })).toBe(false);
    const { readings_unknown: _, ...withoutMember } = item().record;
    expect(accepts(experimentItemSchema, { ...item(), record: withoutMember })).toBe(false);
  });

  test("a run the record names without a name has a null run_name, never an empty one", () => {
    const named = (run_name: string | null) =>
      accepts(
        experimentItemSchema,
        changed(item(), (whole) => whole.record, { run_name })
      );
    expect([named("exp-a"), named(null), named("")]).toEqual([true, true, false]);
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
    // A nanosecond after the newest reading is not its time.
    expect(named("2026-12-26T20:05:02.000000001Z")).toBe(false);
  });

  test("a record reading holds only the record's eleven metric keys", () => {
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

  test("a total of 0 sessions and 0 hours has no reason beside it, and a null total has its reason", () => {
    const why = "the store does not show the experiment's membership records complete";
    const total = (members: object) =>
      accepts(
        experimentItemSchema,
        changed({ ...item(), roles: [] }, ({ total }) => total, members)
      );
    const none = { sessions: 0, unmeasured: 0, hours: 0, hours_unknown: null };
    const unknown = { sessions: null, unmeasured: null, hours: null, hours_unknown: why };
    expect(total({ ...none, sessions_unknown: null })).toBe(true);
    expect(total({ ...none, sessions_unknown: why })).toBe(false);
    expect(total({ ...none, sessions_unknown: null, hours_unknown: why })).toBe(false);
    expect(total({ ...none, sessions_unknown: null, unmeasured: 1 })).toBe(false);
    expect(total({ ...unknown, sessions_unknown: why })).toBe(true);
    expect(total({ ...unknown, sessions_unknown: null })).toBe(false);
    expect(total({ ...none, sessions_unknown: null, hours: null })).toBe(false);
  });

  test("merged_pulls counts merges and never proofs: no proof count, kind, changed file or direct push", () => {
    expect(accepts(mergedPulls.schema, mergedPulls.with({}))).toBe(true);
    for (const members of [
      { proofs: 1 },
      { proof_changes: 1 },
      { unknown: 0 },
      { commits: [] },
      { days: [{ day: "2026-12-26T00:00:00Z", merges: 2, proofs: 1 }] },
      { days: [{ day: "2026-12-26T00:00:00Z", merges: null }] },
    ])
      expect([members, accepts(mergedPulls.schema, mergedPulls.with(members))]).toEqual([
        members,
        false,
      ]);
    const pull = (members: object) =>
      accepts(
        experimentItemSchema,
        changed(item(), (answer) => answer.merged_pulls.pulls[0], members)
      );
    expect(pull({ number: null })).toBe(true);
    expect(pull({ kind: "proof" })).toBe(false);
    expect(pull({ changed_paths: [] })).toBe(false);
  });

  test("merged_pulls.merges is null with its reason while the facts do not cover the window", () => {
    const why = "The merge facts do not cover the window.";
    const merges = (members: object) => accepts(mergedPulls.schema, mergedPulls.with(members));
    expect(merges({ merges: null, reason: why })).toBe(true);
    expect(merges({ merges: null, reason: null })).toBe(false);
    // A reason beside a known count says what the facts leave unsettled.
    expect(merges({ reason: "The pull request of 1 merge commit is not known." })).toBe(true);
  });

  test("per_proof's numbers are null while their totals are not known, for each grader count", () => {
    for (const [total, at, members, why] of [
      [
        "total.parts.work",
        (answer: Item) => answer.total,
        {
          parts: { ...parts, work: null },
          parts_unknown: [{ part: "work", reason: "No R6 set covers the window." }],
        },
        { work_ms: null, work_ms_reason: "No R6 set covers the window." },
      ],
      [
        "cost.usd",
        (answer: Item) => answer.cost,
        { usd: null, usd_unknown: "The store refused the read of the calls." },
        { usd: null, usd_reason: "The store refused the read of the calls." },
      ],
    ] as const) {
      const unknown = changed(item(), at, members);
      expect([total, accepts(experimentItemSchema, unknown)]).toEqual([total, false]);
      for (const kind of kinds) {
        const one = changed(changed(item(), at, members), (answer) => answer.per_proof[kind], why);
        expect([total, kind, accepts(experimentItemSchema, one)]).toEqual([total, kind, false]);
      }
      const both = changed(
        changed(changed(item(), at, members), (answer) => answer.per_proof.points, why),
        (answer) => answer.per_proof.functions,
        why
      );
      expect([total, accepts(experimentItemSchema, both)]).toEqual([total, true]);
    }
  });

  test("per_proof's numbers are known while their totals are and the count added is positive", () => {
    const made = "A reason the route never gives.";
    for (const kind of kinds) {
      // The control: the item's own count adds a positive number, and its numbers are known.
      expect([kind, (item().per_proof[kind].added ?? 0) > 0]).toEqual([kind, true]);
      expect([kind, accepts(experimentItemSchema, item())]).toEqual([kind, true]);
      for (const [number, why] of [
        ["work_ms", "work_ms_reason"],
        ["usd", "usd_reason"],
      ] as const) {
        const unknown = changed(item(), (answer) => answer.per_proof[kind], {
          [number]: null,
          [why]: made,
        });
        expect([kind, number, accepts(experimentItemSchema, unknown)]).toEqual([
          kind,
          number,
          false,
        ]);
      }
    }
  });

  describe.each([...kinds])("the grader count proofs.%s", (kind) => {
    const why = "No reading of the record in the window holds the count.";
    // The count with no standing reading: `start` is unknown, `end` is the window's newest.
    const noStart = { start: null, added: null, from: null, covers_window: null, reason: why };
    const refused = (members: object, per?: object) =>
      !accepts(experimentItemSchema, withCount(kind, members, per));

    test("accepts a known change, a known 0 and a negative change, and divides only a positive one", () => {
      expect(refused({})).toBe(false);
      // Over a positive added, per_proof divides each known total.
      expect(refused({}, notDivided)).toBe(true);
      for (const [start, end] of [
        [5, 5],
        [5, 3],
      ] as const) {
        const count = { start, end, added: end - start };
        expect([start, end, refused(count)]).toEqual([start, end, false]);
        // per_proof keeps its known numbers only over a positive added.
        expect([start, end, refused(count, {})]).toEqual([start, end, true]);
      }
    });

    test("added is known exactly when start and end are, and is end minus start", () => {
      expect(refused(noStart)).toBe(false);
      expect(refused({ ...noStart, end: null, through: null })).toBe(false);
      expect(refused({ start: 5, end: 7, added: 2 })).toBe(false);
      expect(refused({ start: 5, end: 7, added: 3 })).toBe(true);
      expect(refused({ added: null, covers_window: null, reason: why })).toBe(true);
      expect(refused({ ...noStart, added: 0, covers_window: true })).toBe(true);
    });

    test("from and through are the times of start and end, null exactly when they are", () => {
      expect(refused({ from: null })).toBe(true);
      expect(refused({ through: null })).toBe(true);
      expect(refused({ ...noStart, from: "2026-12-26T01:00:00Z" })).toBe(true);
      expect(refused({ ...noStart, end: null })).toBe(true);
    });

    test("covers_window is null exactly when added is", () => {
      const inside = { from: "2026-12-26T20:00:00Z", covers_window: false };
      expect(refused(inside)).toBe(false);
      expect(refused({ covers_window: null })).toBe(true);
      expect(refused({ ...noStart, covers_window: false })).toBe(true);
    });

    test("the count's endpoints are readings of the window, or of the seven days before it", () => {
      // The window is 2026-12-26T19:00Z to 2026-12-27T01:00Z, and `from` is 01:00Z before it.
      expect(refused({ from: "2026-12-19T19:00:00Z" })).toBe(false);
      for (const members of [
        { covers_window: false },
        { from: "2026-12-26T20:00:00Z" },
        { through: "2026-12-27T01:00:00Z" },
        { through: "2026-12-26T18:59:59.999Z" },
        { from: "2026-12-26T23:30:00Z", covers_window: false },
        { from: "2026-12-19T18:59:59.999Z" },
      ])
        expect([members, refused(members)]).toEqual([members, true]);
    });

    test("a null added has its reason, and a known count may keep one", () => {
      expect(refused({ ...noStart, reason: null })).toBe(true);
      const missed =
        "The record was last read at 2026-12-26T23:05:00Z, so a later grade is not counted.";
      expect(refused({ reason: missed })).toBe(false);
    });

    test("a reason beside a known per_proof number is the count's own reason", () => {
      const missed =
        "The record was last read at 2026-12-26T23:05:00Z, so a later grade is not counted.";
      const divided = (why: string | null) => ({ work_ms_reason: why, usd_reason: why });
      expect(refused({ reason: missed }, divided(missed))).toBe(false);
      // The server always sends the count's reason there, so a known number with none is refused.
      expect(refused({ reason: missed }, divided(null))).toBe(true);
      expect(refused({ reason: missed }, divided("Another reason."))).toBe(true);
      expect(refused({}, divided(missed))).toBe(true);
    });

    test("start and end are whole counts", () => {
      for (const members of [
        { start: -1, end: 1, added: 2 },
        { start: 2.5, end: 4.5, added: 2 },
      ])
        expect([members, refused(members)]).toEqual([members, true]);
      expect(refused({ start: 2, end: 4, added: 2 })).toBe(false);
    });

    test("per_proof's added is proofs' added", () => {
      const added = item().proofs[kind].added;
      expect(refused({}, { added })).toBe(false);
      expect(refused({}, { added: added + 1 })).toBe(true);
    });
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

  test.each([
    ["a session row", sessionRow],
    ["a role", role],
    ["a role's top session", topSession],
  ] as const)(
    "in %s, model_work + failed_request_in_model = states.model while both parts are known",
    (_, object) => {
      const why = "Session hours give no model time net of failed requests.";
      const split = (net: number | null, failed: number | null, model?: number) =>
        accepts(
          object.schema,
          object.with({
            parts: { ...parts, model_work: net, failed_request_in_model: failed },
            parts_unknown: [
              ...(net === null ? [{ part: "model_work", reason: why }] : []),
              ...(failed === null ? [{ part: "failed_request_in_model", reason: why }] : []),
            ],
            states:
              model === undefined
                ? { tool: states.tool, waiting: states.waiting }
                : { ...states, model },
          })
        );
      expect(split(6_270_000, 30_000, 6_300_000)).toBe(true);
      expect(split(6_270_000, 30_000, 6_300_000.000001)).toBe(false);
      expect(split(6_270_000.000001, 30_000, 6_300_000)).toBe(false);
      expect(split(6_270_000, 30_000.000001, 6_300_000)).toBe(false);
      // A part that is not known leaves nothing to add up.
      expect(split(null, 30_000, 6_300_000.5)).toBe(true);
      expect(split(6_270_000, null, 6_300_000.5)).toBe(true);
      // A state that `states` does not list had no time.
      expect(split(0, 0)).toBe(true);
      expect(split(6_270_000, 30_000)).toBe(false);
      // Each number is the double nearest its nanoseconds: 0.1 + 0.2 is not the double 0.3.
      expect(split(0.1, 0.2, 0.3)).toBe(true);
    }
  );

  test("far past 2^29 ms, a role's model work and failed requests miss states.model only by the doubles' own steps", () => {
    // 8,589,934,592.174218 + 30,000.304038 = 8,589,964,592.478256 ms exactly. The first is sent as
    // its nearest double, which shows as 8,589,934,592.174217, and the doubles' sum is one step
    // (about 1.9 ns) off. 10 ns more is a different duration.
    const split = (model: number) =>
      accepts(
        role.schema,
        role.with({
          parts: {
            ...parts,
            model_work: 8_589_934_592.174217,
            failed_request_in_model: 30_000.304038,
          },
          states: { ...states, model },
        })
      );
    expect(split(8_589_964_592.478256)).toBe(true);
    expect(split(8_589_964_592.478266)).toBe(false);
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

  test("a coverage row keeps each field the projection could not verify as null, and the measure says why", () => {
    const why = "a scoped grade listing does not cover the window";
    const [listing] = gradeMeasure("acme-boot").coverage;
    for (const member of ["covered_from", "covered_until", "listed_at", "state"]) {
      const coverage = [{ ...listing, [member]: null }];
      expect([member, graded({ coverage, runs: null, added: null, reason: why })]).toEqual([
        member,
        true,
      ]);
    }
    const unverified = {
      covered_from: null,
      covered_until: null,
      listed_at: null,
      state: null,
      reason: null,
    };
    expect(graded({ coverage: [unverified], runs: null, added: null, reason: why })).toBe(true);
    expect(graded({ coverage: [unverified], runs: null, added: null, reason: null })).toBe(false);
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
    (why) => {
      // Each per_proof.usd is null while cost.usd is.
      const whole = item();
      for (const perCount of [whole.per_proof.points, whole.per_proof.functions])
        Object.assign(perCount, { usd: null, usd_reason: "No cost." });
      return changed(whole, (answer) => answer.cost, { usd: null, usd_unknown: why });
    },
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
  nullIn("merged_pulls.merges, by reason", mergedPulls, (why) => ({ merges: null, reason: why })),
  // A per_proof number is null while its count adds none, whichever total is known.
  ...kinds.flatMap((kind) => {
    const object = holder(experimentItemSchema, undivided, (answer) => answer.per_proof[kind]);
    return [
      nullIn(`per_proof.${kind}.work_ms, by work_ms_reason`, object, (why) => ({
        work_ms: null,
        work_ms_reason: why,
      })),
      nullIn(`per_proof.${kind}.usd, by usd_reason`, object, (why) => ({
        usd: null,
        usd_reason: why,
      })),
    ];
  }),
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
        ["points", "points_reason"],
        ["functions", "functions_reason"],
        ["merges", "merges_reason"],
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
      verdict: "not_verifiable",
      reason: "The baseline or the compared value is unknown.",
    }))
  ),
  nullIn("a measure's spread, by spread_reason", aMeasure, (why) => ({
    spread: null,
    spread_reason: why,
    verdict: "not_verifiable",
    reason: "The spread is unknown.",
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

  test("each listed item is a confirmed experiment, so it names one", () => {
    const [first, second] = collection().items;
    for (const experiment of [null, "EXP_bad", ""])
      expect([
        experiment,
        accepts(experimentCollectionSchema, {
          ...collection(),
          items: [first, { ...second, experiment }],
        }),
      ]).toEqual([experiment, false]);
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

  test("each item is a label, its experiment and its session count, which is 0 only with no reason beside it, and null only with one", () => {
    const why = "the store does not show the experiment's membership records complete";
    const first = holder(experimentCollectionSchema, collection, (answer) => answer.items[0]);
    expect(accepts(first.schema, first.with({ sessions: 0, sessions_unknown: null }))).toBe(true);
    expect(accepts(first.schema, first.with({ sessions: 0, sessions_unknown: why }))).toBe(false);
    expect(accepts(first.schema, first.with({ sessions: null, sessions_unknown: why }))).toBe(true);
    expect(accepts(first.schema, first.with({ sessions: null, sessions_unknown: null }))).toBe(
      false
    );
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
    for (const name of proofRates)
      expect([name, compares(comparison([proofRate(name)]))]).toEqual([name, true]);
    expect(compares(comparison([mergeRate]))).toBe(true);
    for (const name of [
      "part_share:model_work",
      "part_share:work",
      "part_share:cause_unknown",
      "tool_share:build",
      "role_share:prover",
    ])
      expect([name, compares(comparison([measure(name)]))]).toEqual([name, true]);
    const later = comparison([measure("tool_share:a class the pipeline adds later")]);
    later.selections[1]?.tools.push({
      class: "a class the pipeline adds later",
      ms: 60_000,
      work_ms: 30_000,
      starts: 2,
    });
    expect(compares(later)).toBe(true);
    for (const name of [
      "part_share:no_such_part",
      "tool_share:",
      "role_share:",
      "share",
      "proofs",
      "proofs_per_dollar",
    ])
      expect([name, compares(comparison([measure(name)]))]).toEqual([name, false]);
  });

  test("smallest_open_hours holds a minimum or null for each time-split measure", () => {
    const minimums = (smallest_open_hours: object) =>
      compares(changed(comparison([]), (answer) => answer.method, { smallest_open_hours }));
    expect(minimums({ "part_share:idle": 12.5, "tool_share:edit": null })).toBe(true);
    for (const key of ["points_per_dollar", "part_share:no_such_part", "share"])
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
            reason: "Too few doubled values could be judged across the held-out experiments.",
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
          reason: "The held-out calibration detected fewer than half of the doubled values.",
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

    test("each held-out experiment that could not be judged is named with its judged pairs", () => {
      expect(blocked({ unjudged_experiments: [] })).toBe(true);
      expect(blocked({ unjudged_experiments: [{ experiment: "exp-b", judged_pairs: 0 }] })).toBe(
        true
      );
      for (const entry of [
        { experiment: "", judged_pairs: 7 },
        { experiment: "exp-b", judged_pairs: -1 },
        { experiment: "exp-b", judged_pairs: 7.5 },
        { experiment: "exp-b" },
        { judged_pairs: 7 },
        { experiment: "exp-b", judged_pairs: 7, reason: "Too few judged pairs." },
      ])
        expect([entry, blocked({ unjudged_experiments: [entry] })]).toEqual([entry, false]);
      expect(blocked({ unjudged_experiments: null })).toBe(false);
    });

    test("the four-hour before-and-after part_share:work cell of the 28 December fit: false alarms 4/19, detection 17/64", () => {
      // Pair 3 of the registered pairs, under the pooled fit of 28 December: the cell's held-out
      // false alarms exceed the 0.05 limit. The prediction-bound fit now ships this cell with
      // neither rate measured: only one of its four experiments has 20 judged pairs.
      const pair = {
        ...measure("part_share:work"),
        verdict: "not_verifiable",
        reason: "A held-out experiment exceeded the 5% false-alarm limit.",
        false_alarm_rate: 4 / 19,
        detection_rate: 17 / 64,
        issue_difference: null,
        issue_threshold: null,
      };
      const beforeAfter = <M extends { measure: string }>(scored: M) =>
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
      // An unmeasured detection rate withholds no verdict; only a proof rate has none (below).
      expect(judged({ ...verdict, ...noDetection })).toBe(true);
    });

    test("a proof rate has none, since no minimum sample of a grader count is measured", () => {
      const refusedAt = (value: unknown) =>
        experimentComparisonSchema.safeParse(value).error?.issues.map((issue) => issue.path.at(-1));
      for (const name of proofRates) {
        const rate = (members: object) => comparison([{ ...proofRate(name), ...members }]);
        expect([name, compares(rate({}))]).toEqual([name, true]);
        expect([name, refusedAt(rate({ verdict: "real", reason: null }))]).toEqual([
          name,
          ["verdict"],
        ]);
        expect([
          name,
          refusedAt(rate({ verdict: "too_small_to_tell", reason: null, issue_difference: 0.1 })),
        ]).toEqual([name, ["verdict"]]);
      }
      // The control: the same verdicts on a part share are accepted.
      expect(judged({})).toBe(true);
      expect(judged({ verdict: "too_small_to_tell", issue_difference: 0.1 })).toBe(true);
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

    test("the merge rate's real passes its spread_threshold: the difference's absolute value exceeds it", () => {
      // The members that the schema refuses a merge rate at; undefined when it accepts it.
      const refusedAt = (members: object) =>
        experimentComparisonSchema
          .safeParse(comparison([{ ...mergeRate, ...members }]))
          .error?.issues.map((issue) => issue.path.at(-1));
      expect(refusedAt({})).toBeUndefined();
      expect(refusedAt({ baseline: 0.9, difference: -0.2 })).toBeUndefined();
      expect(refusedAt({ compared: 0.6, difference: 0.1 })).toEqual(["spread_threshold"]);
      expect(refusedAt({ spread_threshold: 0.2 })).toEqual(["spread_threshold"]);
      expect(refusedAt({ spread_threshold: null })).toEqual(["spread_threshold"]);
      expect(refusedAt({ verdict: "too_small_to_tell", spread_threshold: 0.2 })).toBeUndefined();
      // The issue threshold does not decide the merge rate, and spread_threshold does not decide a
      // share.
      expect(
        refusedAt({ issue_difference: 0.2, issue_threshold: 0.15, spread_threshold: null })
      ).toEqual(["spread_threshold"]);
      expect(judged({ issue_threshold: null, spread_threshold: 0.15 })).toBe(false);
      expect(
        refusedAt({
          verdict: "not_verifiable",
          reason:
            "False alarms and detection have not been measured for this measure, form and period length.",
          spread_threshold: null,
        })
      ).toBeUndefined();
    });
  });

  describe("the measures where a number is missing", () => {
    /** `scored` with no value in `member`, for `why`, and so not verifiable. */
    const unknownIn = (
      scored: object,
      member: "baseline" | "compared" | "spread",
      why: string
    ) => ({
      ...scored,
      [member]: null,
      [`${member}_reason`]: why,
      ...(member === "spread" ? {} : { difference: null }),
      verdict: "not_verifiable",
      reason: why,
    });
    const isShare = ({ measure: name }: { measure: string }) => /^(part|tool)_share:/.test(name);
    const partShares = Object.keys(parts).map((part) => `part_share:${part}`);

    test("the measures are the four proof rates, the merge rate, a share of each of the 20 parts, and a share of each listed tool class and role, each once", () => {
      const named = (measures: object[]) => compares({ ...comparison([]), measures });
      const all = comparison([]).measures;
      expect(named(all)).toBe(true);
      for (const name of exampleMeasures)
        expect([name, named(all.filter((scored) => scored.measure !== name))]).toEqual([
          name,
          false,
        ]);
      expect(named([...all, measure("part_share:work")])).toBe(false);
      expect(named([...all, measure("tool_share:edit")])).toBe(false);
      expect(named([...all, measure("role_share:reviewer")])).toBe(false);
      // A class that one period alone lists has its share too.
      const onePeriod = comparison([measure("tool_share:edit")]);
      onePeriod.selections[1]?.periods[2]?.tools.push({
        class: "edit",
        ms: 30_000,
        work_ms: 20_000,
        starts: 9,
      });
      expect(compares(onePeriod)).toBe(true);
    });

    test.each([
      [0, "baseline"],
      [1, "compared"],
    ] as const)(
      "a selection's null open_ms leaves each of the 20 part shares and the tool share null in that selection, each reason giving open_ms_unknown (selection %d, %s)",
      (i, member) => {
        const why = "The session hours of this selection are not published.";
        const answer = (share: (scored: { measure: string }) => object) => {
          const whole = comparison([]);
          changed(whole, (a) => a.selections[i], { open_ms: null, open_ms_unknown: why });
          return {
            ...whole,
            measures: whole.measures.map((scored) => (isShare(scored) ? share(scored) : scored)),
          };
        };
        expect(compares(answer((scored) => unknownIn(scored, member, why)))).toBe(true);
        const shortFirst = `The session records were read only to 01:00. ${why}`;
        expect(compares(answer((scored) => unknownIn(scored, member, shortFirst)))).toBe(true);
        for (const name of [...partShares, "tool_share:build"]) {
          const known = answer((scored) =>
            scored.measure === name ? scored : unknownIn(scored, member, why)
          );
          expect([name, compares(known)]).toEqual([name, false]);
        }
        const otherWords = "The share is unknown.";
        expect(compares(answer((scored) => unknownIn(scored, member, otherWords)))).toBe(false);
      }
    );

    test("a part share whose part is null gives the part's reason, and with open_ms null too, the part's reason first and then open_ms_unknown", () => {
      const open = "The session hours of this selection are not published.";
      const idle = "The idle rule has not run on these sessions.";
      const answer = (reason: string | null, openMs: number | null) => {
        const whole = comparison([]);
        const baseline = whole.selections[0];
        changed(whole, (a) => a.selections[0], {
          open_ms: openMs,
          open_ms_unknown: openMs === null ? open : null,
          parts: { ...baseline?.parts, idle: null },
          parts_unknown: [{ part: "idle", reason: idle }],
        });
        return {
          ...whole,
          measures: whole.measures.map((scored) => {
            if (scored.measure === "part_share:idle")
              return reason === null ? scored : unknownIn(scored, "baseline", reason);
            return openMs === null && isShare(scored)
              ? unknownIn(scored, "baseline", open)
              : scored;
          }),
        };
      };
      expect(compares(answer(`${idle} ${open}`, null))).toBe(true);
      expect(compares(answer(`${open} ${idle}`, null))).toBe(false);
      expect(compares(answer(open, null))).toBe(false);
      expect(compares(answer(idle, null))).toBe(false);
      expect(compares(answer(idle, 56_640_000))).toBe(true);
      expect(compares(answer(null, 56_640_000))).toBe(false);
      // A divisor of 0 leaves every share without a value.
      expect(compares(answer(idle, 0))).toBe(false);
    });

    test("a period's null open_ms leaves the shares' spread null where that period gives the spread", () => {
      const why = "The session hours of this hour are not published.";
      const answer = (
        form: "two_selections" | "before_after",
        [i, p]: [number, number],
        spread: (scored: { measure: string }) => object
      ) => {
        const whole = comparison([]);
        changed(whole, (a) => a.selections[i]?.periods[p], { open_ms: null, open_ms_unknown: why });
        return {
          ...whole,
          form,
          change_at: form === "before_after" ? "2026-12-26T04:00:00Z" : null,
          measures: whole.measures.map((scored) => (isShare(scored) ? spread(scored) : scored)),
        };
      };
      const spreadUnknown = (scored: object) => unknownIn(scored, "spread", why);
      const kept = (scored: object) => scored;
      expect(compares(answer("two_selections", [1, 2], spreadUnknown))).toBe(true);
      expect(compares(answer("two_selections", [1, 2], kept))).toBe(false);
      // In before_after the spread comes from the before periods alone.
      expect(compares(answer("before_after", [1, 2], kept))).toBe(true);
      expect(compares(answer("before_after", [0, 1], kept))).toBe(false);
      expect(compares(answer("before_after", [0, 1], spreadUnknown))).toBe(true);
    });

    test.each([
      ["tools_unknown", { tools_unknown: "2 of 9 sessions in this hour have no hour row." }],
      [
        "tools_work_unknown",
        {
          tools: [{ class: "build", ms: 120_000.000001, work_ms: null, starts: 3 }],
          tools_work_unknown: "Session hours give no tool work by class.",
        },
      ],
    ] as const)(
      "a period whose %s is set leaves the tool share's spread null where that period gives the spread, so not verifiable",
      (_, unknown) => {
        const answer = (
          form: "two_selections" | "before_after",
          [i, p]: [number, number],
          toolShare: (scored: object) => object
        ) => {
          const whole = comparison([]);
          changed(whole, (a) => a.selections[i]?.periods[p], unknown);
          return {
            ...whole,
            form,
            change_at: form === "before_after" ? "2026-12-26T04:00:00Z" : null,
            measures: whole.measures.map((scored) =>
              scored.measure === "tool_share:build" ? toolShare(scored) : scored
            ),
          };
        };
        const why = "The spread is unknown: the tool work of one hour is not known.";
        const spreadUnknown = (scored: object) => unknownIn(scored, "spread", why);
        const kept = (scored: object) => scored;
        const stillReal = (scored: object) => ({ ...scored, spread: null, spread_reason: why });
        expect(compares(answer("two_selections", [1, 2], spreadUnknown))).toBe(true);
        expect(compares(answer("two_selections", [1, 2], kept))).toBe(false);
        expect(compares(answer("two_selections", [1, 2], stillReal))).toBe(false);
        // In before_after an after period's unknown tools decide no verdict; a before period's do.
        expect(compares(answer("before_after", [1, 2], kept))).toBe(true);
        expect(compares(answer("before_after", [0, 1], kept))).toBe(false);
        expect(compares(answer("before_after", [0, 1], spreadUnknown))).toBe(true);
      }
    );

    test("a selection whose tool list is unknown leaves the tool share null there, its reason giving tools_unknown before tools_work_unknown", () => {
      const gap = "2 of 9 sessions have no hour row in the window.";
      const work = "Session hours give no tool work by class.";
      const noWork = { tools: [{ class: "build", ms: 480_000, work_ms: null, starts: 12 }] };
      const answer = (members: object, reason: string | null) => {
        const whole = comparison([]);
        changed(whole, (a) => a.selections[0], members);
        return {
          ...whole,
          measures: whole.measures.map((scored) =>
            scored.measure === "tool_share:build" && reason !== null
              ? unknownIn(scored, "baseline", reason)
              : scored
          ),
        };
      };
      expect(compares(answer({ tools_unknown: gap }, gap))).toBe(true);
      expect(compares(answer({ tools_unknown: gap }, null))).toBe(false);
      expect(compares(answer({ ...noWork, tools_work_unknown: work }, work))).toBe(true);
      expect(compares(answer({ ...noWork, tools_work_unknown: work }, null))).toBe(false);
      const both = { ...noWork, tools_unknown: gap, tools_work_unknown: work };
      expect(compares(answer(both, gap))).toBe(true);
      expect(compares(answer(both, work))).toBe(false);
    });

    test("four equal periods give a spread of 0, which decides no verdict", () => {
      const flat = (members: object) =>
        compares(comparison([{ ...measure("part_share:work"), spread: 0, ...members }]));
      expect(flat({})).toBe(false);
      expect(flat({ verdict: "too_small_to_tell", issue_difference: 0.1 })).toBe(false);
      expect(flat({ verdict: "not_verifiable", reason: "The four periods have one value." })).toBe(
        true
      );
      expect(flat({ spread: 0.000001 })).toBe(true);
    });

    test.each([
      [
        "baseline",
        { baseline: null, baseline_reason: "No agent work is recorded.", difference: null },
      ],
      [
        "compared",
        { compared: null, compared_reason: "No agent work is recorded.", difference: null },
      ],
      ["spread", { spread: null, spread_reason: "One period has no agent work recorded." }],
    ] as const)("a null %s decides no verdict", (_, members) => {
      const scored = (verdict: object) =>
        compares(comparison([{ ...measure("role_share:prover"), ...members, ...verdict }]));
      expect(scored({})).toBe(false);
      expect(scored({ verdict: "not_verifiable", reason: "No agent work is recorded." })).toBe(
        true
      );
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
    expect(compares(comparison([{ ...measure("part_share:work"), reason: "x" }]))).toBe(false);
    expect(compares(comparison([{ ...proofRate("points_per_dollar"), reason: null }]))).toBe(false);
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
  ] as const)(
    "%s's role has its work, and a null work never travels without its reason",
    (_, object) => {
      const roles = (members: object) =>
        compares(
          object.with({
            roles: [{ role: "prover", work_ms: 9_000_000, work_ms_reason: null, ...members }],
          })
        );
      expect(roles({})).toBe(true);
      expect(
        roles({ work_ms: null, work_ms_reason: "No session of the role has a known split." })
      ).toBe(true);
      expect(roles({ work_ms: null, work_ms_reason: null })).toBe(false);
      expect(roles({ extra: 1 })).toBe(false);
      expect(compares(object.with({ roles: [] }))).toBe(true);
    }
  );

  test.each([
    ["a selection", aSelection],
    ["a period", aPeriod],
  ] as const)(
    "%s's role keeps its known work beside a session read that stops before the window's end, as the window's own work does",
    (_, object) => {
      const shortRead =
        "The session records were read only to 2026-12-26T03:30:00Z, before the window's end.";
      expect(
        compares(
          object.with({
            roles: [{ role: "prover", work_ms: 9_000_000, work_ms_reason: shortRead }],
          })
        )
      ).toBe(true);
      expect(compares(object.with({ work_ms_reason: shortRead }))).toBe(true);
    }
  );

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
