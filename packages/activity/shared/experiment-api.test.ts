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
  states,
  tools,
  model_calls: 812,
  usd: 41.203117,
  usd_unknown: null,
  unpriced: 0,
};
// A grade row, whose checked counts differ from its totals; `later` has the same totals and higher
// checked counts.
const run = {
  repository_id: 1_123_456_789,
  repo: "acme/exp-a",
  branch: "main",
  commit: "a1b2c3",
  release_slug: "linux-grade-6",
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
  totals: { points: 8, functions: 10_794, proofs: 10_794, links: 10_794 },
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
  added: {
    build_functions: 12,
    points: 1,
    from: run.pushed_at,
    through: later.pushed_at,
    covers_window: false,
  },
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
        states,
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
      work_ms: 9_000_000,
      work_ms_reason: null,
      usd: 41.203117,
      usd_reason: null,
      proofs: 1,
    },
    grades: {
      measures: [gradeMeasure("linux-boot"), gradeMeasure("linux-boot-points")],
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
      run_id: "84b7052b908c44e6a0ae79c78ddde88e",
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
            "total.functions": 10_794,
          },
        },
      ],
      reason: null,
    },
    sources: {
      sessions: source,
      calls: source,
      merges: source,
      grades: source,
      record: { observed_at: at, version: "2026-12-26T19:05:02Z", reason: null },
    },
    notes: ["A note."],
  });
}

function collection() {
  return wire({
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
  });
}

const hours = (start: number) => ({
  from: new Date(Date.UTC(2026, 11, 26, start)).toISOString().replace(".000Z", "Z"),
  to: new Date(Date.UTC(2026, 11, 26, start + 1)).toISOString().replace(".000Z", "Z"),
});
// Each period's members are the item route's `total` members for its window; in this example each
// period has the item's split, so its `work_ms` is that split's `work`. A selection's numbers are
// the item route's for its window, the sums of its four periods'.
const period = (start: number) => {
  const { total } = item();
  return {
    ...hours(start),
    proofs: 10,
    work_ms: 9_000_000,
    usd: 10,
    open_ms: total.open_ms,
    open_ms_unknown: total.open_ms_unknown,
    parts: total.parts,
    tools: total.tools,
    tools_unknown: total.tools_unknown,
  };
};
const selection = (start: number) => ({
  experiment: "ACME/experiment:exp-a",
  from: hours(start).from,
  to: hours(start + 3).to,
  proofs: 40,
  proofs_reason: null,
  work_ms: 36_000_000,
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
const comparison = (measures: unknown[]) =>
  wire({
    method: { periods: 4, smallest_proofs: 40, rule: "Each selection is cut into 4 periods." },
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

describe("the item's answer", () => {
  test("accepts a whole answer, and refuses a member the contract does not list, at any depth", () => {
    expect(accepts(experimentItemSchema, item())).toBe(true);
    expect(accepts(experimentItemSchema, { ...item(), extra: 1 })).toBe(false);
    const role = changed(item(), (answer) => answer.roles[0], { extra: 1 });
    expect(accepts(experimentItemSchema, role)).toBe(false);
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

  test.each([
    [
      "total",
      // per_proof.work_ms is null here, since it is null while total.parts.work is.
      (members: object) =>
        changed(
          changed(item(), (answer) => answer.per_proof, {
            work_ms: null,
            work_ms_reason: "The view does not carry this part yet.",
          }),
          (answer) => answer.total,
          members
        ),
    ],
    ["a role", (members: object) => changed(item(), (answer) => answer.roles[0], members)],
    [
      "a session row",
      (members: object) => changed(item(), (answer) => answer.sessions[0], members),
    ],
    [
      "a role's top session",
      (members: object) => changed(item(), (answer) => answer.roles[0]?.top[0], members),
    ],
  ])(
    "in %s, each null part has one entry in parts_unknown, and each entry names a null part",
    (_, answer) => {
      const named = (members: object) => accepts(experimentItemSchema, answer(members));
      for (const part of Object.keys(parts)) {
        const entry = { part, reason: "The view does not carry this part yet." };
        const unknown = { parts: { ...parts, [part]: null } };
        expect([part, named({ ...unknown, parts_unknown: [entry] })]).toEqual([part, true]);
        expect([part, named({ ...unknown, parts_unknown: [] })]).toEqual([part, false]);
        expect([part, named({ ...unknown, parts_unknown: [entry, entry] })]).toEqual([part, false]);
        expect([part, named({ parts_unknown: [entry] })]).toEqual([part, false]);
      }
    }
  );

  test("a tool list holds only known numbers, its gap is one reason, and a session row has no gap", () => {
    const gap = changed(item(), (answer) => answer.total, {
      tools_unknown: "2 of 9 sessions have no hour row in the window.",
    });
    expect(accepts(experimentItemSchema, gap)).toBe(true);
    const listed = changed(item(), (answer) => answer.total, {
      tools_unknown: [{ class: "build", reason: "x" }],
    });
    expect(accepts(experimentItemSchema, listed)).toBe(false);
    const nullMs = changed(item(), (answer) => answer.total, {
      tools: [{ class: "build", ms: null, starts: 1 }],
    });
    expect(accepts(experimentItemSchema, nullMs)).toBe(false);
    const rowGap = changed(item(), (answer) => answer.sessions[0], { tools_unknown: null });
    expect(accepts(experimentItemSchema, rowGap)).toBe(false);
  });

  test.each([
    ["total", "sessions_unknown"],
    ["total", "hours_unknown"],
    ["total", "open_ms_unknown"],
    ["cost", "usd"],
    ["cost", "usd_unknown"],
    ["cost", "calls_unknown"],
    ["others", "sessions_unknown"],
    ["per_proof", "work_ms_reason"],
    ["per_proof", "usd_reason"],
  ] as const)("%s.%s is never left out, also while its number is known", (object, member) => {
    const answer = item();
    Reflect.deleteProperty(answer[object], member);
    expect(accepts(experimentItemSchema, answer)).toBe(false);
  });

  test("a known 0 stays 0", () => {
    const zero = changed(item(), (answer) => answer.cost, { usd: 0, model_calls: 0 });
    expect(accepts(experimentItemSchema, zero)).toBe(true);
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

  test("a role's unmeasured count is known: a failed read of the sessions gives no roles", () => {
    const role = changed(item(), (answer) => answer.roles[0], { unmeasured: null });
    expect(accepts(experimentItemSchema, role)).toBe(false);
  });

  test("each source names its version, and the record is a source of both servers", () => {
    const noVersion = item();
    noVersion.sources.calls = { observed_at: at, reason: null } as typeof source;
    expect(accepts(experimentItemSchema, noVersion)).toBe(false);
    const { record: _, ...withoutRecord } = item().sources;
    expect(accepts(experimentItemSchema, { ...item(), sources: withoutRecord })).toBe(false);
    const unknownRecord = changed(item(), (answer) => answer.record, {
      readings: [],
      reason: "No run has the ID.",
    });
    unknownRecord.sources.record = { observed_at: at, version: null, reason: null } as never;
    expect(accepts(experimentItemSchema, unknownRecord)).toBe(true);
    // A server with no MLflow access configured sends the record as null, with the reason in
    // `sources.record`.
    const noAccess = { ...item(), record: null };
    noAccess.sources.record = { observed_at: null, version: null, reason: "No access." } as never;
    expect(accepts(experimentItemSchema, noAccess)).toBe(true);
    const { record: __, ...noRecord } = item();
    expect(accepts(experimentItemSchema, noRecord)).toBe(false);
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
      readings: [{ at, step: 1, values: { "checked.points": 0 } }],
    });
    expect(accepts(experimentItemSchema, some)).toBe(true);
  });

  test("the top-level item has no label", () => {
    expect(accepts(experimentItemSchema, { ...item(), label: null })).toBe(true);
  });

  test("when the read of the sessions fails, roles is empty", () => {
    const failed = {
      sessions: null,
      unmeasured: null,
      sessions_unknown: "The store refused the read of the sessions.",
    };
    const noRoles = changed({ ...item(), roles: [] }, ({ total }) => total, failed);
    expect(accepts(experimentItemSchema, noRoles)).toBe(true);
    expect(
      accepts(
        experimentItemSchema,
        changed(item(), ({ total }) => total, failed)
      )
    ).toBe(false);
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
      members.reduce((total, member) => total + parts[member], 0);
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
    withGrades({ measures: [{ ...gradeMeasure("linux-boot"), ...members }], reason: null });

  test("keep one item for each measure, also two measures with one commit and equal counts", () => {
    const { measures } = item().grades;
    expect(measures.map(({ measure }) => measure)).toEqual(["linux-boot", "linux-boot-points"]);
    expect(measures[0]?.runs).toEqual(measures[1]?.runs);
    expect(accepts(experimentItemSchema, item())).toBe(true);
    const twice = withGrades({
      measures: [gradeMeasure("linux-boot"), gradeMeasure("linux-boot")],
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
    for (const member of ["repository_id", "release_slug", "decision_url", "totals"]) {
      const answer = item();
      Reflect.deleteProperty(answer.grades.measures[0]?.runs?.[0] ?? {}, member);
      expect([member, accepts(experimentItemSchema, answer)]).toEqual([member, false]);
    }
  });

  test("runs not known makes added not known; before is a graded run", () => {
    const why = "No complete listing covers the window.";
    expect(
      accepts(experimentItemSchema, measureWith({ runs: null, added: null, reason: why }))
    ).toBe(true);
    expect(accepts(experimentItemSchema, measureWith({ runs: null, reason: why }))).toBe(false);
    expect(accepts(experimentItemSchema, measureWith({ before: run }))).toBe(true);
    expect(
      accepts(experimentItemSchema, measureWith({ before: { ...run, state: "awaiting load" } }))
    ).toBe(false);
  });
});

// Each kind of number that can be null, the object that holds it, and its reason member (R8). Each
// case gives the answer with the numbers null and the reason set to `why`.
const nullNumbers: [string, z.ZodType, (why: string | null) => unknown][] = [
  [
    "total.sessions and total.unmeasured, by sessions_unknown",
    experimentItemSchema,
    (why) =>
      changed({ ...item(), roles: [] }, (answer) => answer.total, {
        sessions: null,
        unmeasured: null,
        sessions_unknown: why,
      }),
  ],
  [
    "total.hours, by hours_unknown",
    experimentItemSchema,
    (why) => changed(item(), (answer) => answer.total, { hours: null, hours_unknown: why }),
  ],
  [
    "total.open_ms, by open_ms_unknown",
    experimentItemSchema,
    (why) => changed(item(), (answer) => answer.total, { open_ms: null, open_ms_unknown: why }),
  ],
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
  [
    "cost.model_calls, unpriced and uncosted, by calls_unknown",
    experimentItemSchema,
    (why) =>
      changed(item(), (answer) => answer.cost, {
        model_calls: null,
        unpriced: null,
        uncosted: null,
        calls_unknown: why,
      }),
  ],
  [
    "others.sessions, by sessions_unknown",
    experimentItemSchema,
    (why) => changed(item(), (answer) => answer.others, { sessions: null, sessions_unknown: why }),
  ],
  [
    "others.usd, by usd_unknown",
    experimentItemSchema,
    (why) => changed(item(), (answer) => answer.others, { usd: null, usd_unknown: why }),
  ],
  [
    "a role's usd, by usd_unknown",
    experimentItemSchema,
    (why) => changed(item(), (answer) => answer.roles[0], { usd: null, usd_unknown: why }),
  ],
  [
    "a session row's usd, by usd_unknown",
    experimentItemSchema,
    (why) => changed(item(), (answer) => answer.sessions[0], { usd: null, usd_unknown: why }),
  ],
  [
    "a session row's open_ms, by open_ms_unknown",
    experimentItemSchema,
    (why) =>
      changed(item(), (answer) => answer.sessions[0], { open_ms: null, open_ms_unknown: why }),
  ],
  ...["merges", "proofs", "proof_changes", "unknown"].map(
    (count): [string, z.ZodType, (why: string | null) => unknown] => [
      `delivered.${count}, by reason`,
      experimentItemSchema,
      (why) => changed(item(), (answer) => answer.delivered, { [count]: null, reason: why }),
    ]
  ),
  [
    "per_proof.work_ms, by work_ms_reason",
    experimentItemSchema,
    (why) => changed(item(), (answer) => answer.per_proof, { work_ms: null, work_ms_reason: why }),
  ],
  [
    "per_proof.usd, by usd_reason",
    experimentItemSchema,
    (why) => changed(item(), (answer) => answer.per_proof, { usd: null, usd_reason: why }),
  ],
  ...["build_functions", "build_proofs", "build_links", "points"].map(
    (count): [string, z.ZodType, (why: string | null) => unknown] => [
      `a grade run's ${count}, by the run's reason`,
      experimentItemSchema,
      (why) =>
        changed(item(), (answer) => answer.grades.measures[0]?.runs?.[0], {
          [count]: null,
          reason: why,
        }),
    ]
  ),
  ...["points", "functions", "proofs", "links"].map(
    (total): [string, z.ZodType, (why: string | null) => unknown] => [
      `a grade run's totals.${total}, by the run's reason`,
      experimentItemSchema,
      (why) => {
        const answer = item();
        const graded = answer.grades.measures[0]?.runs?.[0];
        if (graded)
          Object.assign(graded, { totals: { ...graded.totals, [total]: null }, reason: why });
        return answer;
      },
    ]
  ),
  ...["before", "added"].map((member): [string, z.ZodType, (why: string | null) => unknown] => [
    `a grade measure's ${member}, by the measure's reason`,
    experimentItemSchema,
    (why) =>
      changed(item(), (answer) => answer.grades.measures[0], { [member]: null, reason: why }),
  ]),
  [
    "a grade measure's runs and added, by the measure's reason",
    experimentItemSchema,
    (why) =>
      changed(item(), (answer) => answer.grades.measures[0], {
        runs: null,
        added: null,
        reason: why,
      }),
  ],
  [
    "a collection item's sessions, by sessions_unknown",
    experimentCollectionSchema,
    (why) =>
      changed(collection(), (answer) => answer.items[0], {
        sessions: null,
        sessions_unknown: why,
      }),
  ],
  [
    "a selection's proofs, by proofs_reason",
    experimentComparisonSchema,
    (why) =>
      changed(comparison([]), (answer) => answer.selections[0], {
        proofs: null,
        proofs_reason: why,
      }),
  ],
  [
    "a period's open_ms, by open_ms_unknown",
    experimentComparisonSchema,
    (why) =>
      changed(comparison([]), (answer) => answer.selections[0]?.periods[0], {
        open_ms: null,
        open_ms_unknown: why,
      }),
  ],
];

test.each(nullNumbers)(
  "%s: null with its reason is accepted, and with a null reason refused",
  (_, schema, answer) => {
    expect(accepts(schema, answer("The store refused the read."))).toBe(true);
    expect(accepts(schema, answer(null))).toBe(false);
  }
);

test("the collection is a list answer with its window", () => {
  expect(accepts(experimentCollectionSchema, collection())).toBe(true);
  const { window: _, ...withoutWindow } = collection();
  expect(accepts(experimentCollectionSchema, withoutWindow)).toBe(false);
  expect(accepts(experimentCollectionSchema, { ...collection(), limit: 0 })).toBe(false);
});

describe("the comparison's answer", () => {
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
      "part_share:cause_unknown",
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
