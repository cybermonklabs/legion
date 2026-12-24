import { expect, test } from "bun:test";
import type { StoreReader } from "../../sources/store";
import type { Containment } from "./ancestry";
import type { EffectInput } from "./contract";
import { type EvidenceContext, readEvidence, readMerge, verifyCriteriaRecord } from "./source";

const revision = "a".repeat(40);
const otherRevision = "b".repeat(40);
const unrelatedRevision = "e".repeat(40);
const changeAt = "2026-01-02T00:00:00.000Z";
const changeMs = Date.parse(changeAt);
const hour = 3_600_000;
const latestReceipt = changeMs + 3000;
const input: EffectInput = {
  repository: "example/project",
  changeKind: "merge",
  number: 24,
  changeAt,
  revision,
  destination: "refs/heads/main",
  metric: "workflow-duration",
  workflow: ".github/workflows/check.yaml",
  workflowEvent: "push",
  workflowBranch: "main",
  baseline: { from: "2026-01-01T00:00:00Z", to: changeAt },
  comparison: { from: "2026-01-02T00:01:00Z", to: "2026-01-03T00:00:00Z" },
  cutoff: "2026-01-04T00:00:00Z",
  criteria: {
    medianPercent: 75,
    medianMinutes: null,
    minSamples: 20,
    maxMissingPercent: 10,
    sourceKind: "reader",
    source: null,
  },
};

const changes = [
  {
    number: "24",
    merge_ms: String(changeMs),
    revision,
    base: "main",
    latest_transition: "closed",
    title: "Speed up the checks",
    body: "Follows #19.",
    branch: "demo-7/faster-checks",
    through_ms: String(changeMs + 1000),
  },
];
const push = {
  id: "42",
  revision,
  at_ms: String(changeMs + 2000),
  through_ms: String(latestReceipt),
};
const signal = new AbortController().signal;

function context(classes: Record<string, Containment> = {}): EvidenceContext {
  return {
    dispatchOrigin: "https://dispatch.example",
    ancestry: {
      classify: async (repository, change, heads, querySignal) => {
        expect([repository, change, querySignal]).toEqual(["example/project", revision, signal]);
        return new Map(heads.map((head) => [head, classes[head] ?? "contains"]));
      },
    },
  };
}

function fixture(rows: Record<string, unknown[]>): StoreReader {
  return async function* (sql, params, decode, querySignal) {
    expect(querySignal).toBe(signal);
    expect(params.repository).toBe("example/project");
    expect(params.cutoffMs).toBe(Date.parse(input.cutoff));
    const name = sql.match(/^\/\* change-effect: ([\w-]+) \*\//)?.[1];
    const result = name === undefined ? undefined : rows[name];
    if (result === undefined) throw new Error(`Unexpected store query: ${name}`);
    for (const row of result) yield decode(row);
  };
}

const windowEdges = (from: number, to: number, gapHours = 2) => ({
  before: String(from - hour),
  first: String(from + hour),
  last: String(to - hour),
  gap: String(gapHours * hour),
  after: String(to + 60_000),
});
function captureRow(
  baseline = windowEdges(changeMs - 24 * hour, changeMs),
  comparison = windowEdges(changeMs + 60_000, changeMs + 24 * hour)
) {
  return Object.fromEntries(
    Object.entries({ baseline, comparison }).flatMap(([cohort, edges]) =>
      Object.entries(edges).map(([edge, value]) => [`${cohort}_${edge}`, value])
    )
  );
}
const captured = [captureRow()];

function cohortRow(
  cohort: string,
  total: number,
  samples: number[],
  failed: number,
  options: { ids?: string[]; head?: string; attempts?: unknown[] } = {}
) {
  const head = options.head ?? otherRevision;
  const attempts =
    options.attempts ??
    (cohort === "comparison"
      ? [
          ...samples.map((sample) => [head, String(sample), 0]),
          ...Array.from({ length: failed }, () => [head, null, 1]),
          ...Array.from({ length: total - samples.length - failed }, () => [head, null, 0]),
        ]
      : []);
  return {
    cohort,
    total: String(total),
    samples: samples.map(String),
    failed: String(failed),
    attempts,
    workflow_ids: options.ids ?? ["116"],
    first_ms: String(changeMs - hour),
    last_ms: String(changeMs - 60_000),
    through_ms: String(latestReceipt),
    unplaced: "0",
  };
}

test("a merge without an independent push is not a destination observation", async () => {
  const evidence = await readEvidence(
    fixture({ changes, "push-destination": [], "workflow-duration": [], capture: captured }),
    input,
    signal,
    context()
  );
  expect(evidence.changes[0]).toMatchObject({ number: 24, revision, at: changeAt });
  expect(evidence.destination.state).toBe("unknown");
  expect(evidence.baseline).toEqual({ total: null, failed: null, samples: [] });
  expect(evidence.comparison).toEqual({ total: null, failed: null, samples: [] });
});

test("a wrong input revision changes the destination verdict, not the measured population", async () => {
  for (const changeAtEntered of [changeAt, "2026-01-01T23:00:00.000Z"]) {
    const evidence = await readEvidence(
      fixture({
        changes,
        "push-destination": [push],
        "workflow-duration": [
          cohortRow("baseline", 1, [1234], 0),
          cohortRow("comparison", 1, [900], 0),
        ],
        capture: captured,
      }),
      { ...input, changeAt: changeAtEntered, revision: otherRevision },
      signal,
      context()
    );
    expect(evidence.destination).toMatchObject({
      state: "mismatch",
      revision,
      href: "https://github.com/example/project/actions/runs/42",
    });
    expect(evidence.containment).toEqual({ contains: 1, lacks: 0, unchecked: 0 });
  }
});

test("the destination read uses the destination workflow, not the measured one", async () => {
  const workflows: unknown[] = [];
  const store: StoreReader = (sql, params, decode, querySignal) => {
    if (sql.includes("change-effect: push-destination")) workflows.push(params.workflow);
    return fixture({
      changes,
      "push-destination": [push],
      "workflow-duration": [],
      capture: captured,
    })(sql, params, decode, querySignal);
  };
  await readEvidence(
    store,
    { ...input, workflowEvent: "pull_request", destinationWorkflow: ".github/workflows/main.yaml" },
    signal,
    context()
  );
  expect(workflows).toEqual([".github/workflows/main.yaml"]);
});

test("workflow samples keep successful durations in milliseconds and count failures apart", async () => {
  const evidence = await readEvidence(
    fixture({
      changes,
      "push-destination": [push],
      "workflow-duration": [
        cohortRow("baseline", 3, [1234], 1),
        cohortRow("comparison", 1, [900], 0),
      ],
      capture: captured,
    }),
    input,
    signal,
    context()
  );
  expect(evidence.destination.state).toBe("observed");
  expect(evidence.baseline).toEqual({ total: 3, failed: 1, samples: [1234] });
  expect(evidence.comparison).toEqual({ total: 1, failed: 0, samples: [900] });
  expect(evidence.coverage[0]?.detail).toBe(
    "3 attempts measured: 1 succeeded with a start and an end, 1 failed. The first captured attempt started at 2026-01-01T23:00:00.000Z and the last at 2026-01-01T23:59:00.000Z. The longest gap between this workflow's captured runs, edges included, is 2 hours."
  );
});

test("the comparison measures only attempts whose revision contains the change", async () => {
  const attempts = [
    [otherRevision, "900", 0],
    [otherRevision, null, 1],
    [unrelatedRevision, "100", 0],
    [unrelatedRevision, null, 1],
    ["f".repeat(40), "120", 0],
    [otherRevision, null, 0],
  ];
  const evidence = await readEvidence(
    fixture({
      changes,
      "push-destination": [push],
      "workflow-duration": [
        cohortRow("baseline", 3, [1234], 1),
        cohortRow("comparison", 6, [900, 100, 120], 2, { attempts }),
      ],
      capture: captured,
    }),
    input,
    signal,
    context({ [unrelatedRevision]: "lacks", ["f".repeat(40)]: "unknown" })
  );
  expect(evidence.comparison).toEqual({ total: 3, failed: 1, samples: [900] });
  expect(evidence.containment).toEqual({ contains: 3, lacks: 2, unchecked: 1 });
  expect(evidence.coverage[1]?.detail).toContain(
    "Of 6 captured attempts, 3 ran a revision that contains the change, 2 ran one without it and 1 are not yet checked against GitHub"
  );
  expect(evidence.baseline).toEqual({ total: 3, failed: 1, samples: [1234] });
});

test("an attempt or marker the store cannot place leaves the population unknown", async () => {
  for (const extra of [
    [{ ...cohortRow("baseline", 0, [], 0, { ids: [] }), cohort: "unplaced", unplaced: "4" }],
    [],
  ]) {
    const unplacedInWindow = extra.length === 0;
    const evidence = await readEvidence(
      fixture({
        changes,
        "push-destination": [push],
        "workflow-duration": [
          { ...cohortRow("baseline", 2, [1234, 1300], 0), unplaced: unplacedInWindow ? "1" : "0" },
          cohortRow("comparison", 1, [900], 0),
          ...extra,
        ],
        capture: captured,
      }),
      input,
      signal,
      context()
    );
    expect(evidence.baseline).toEqual({ total: null, failed: 0, samples: [1234, 1300] });
    expect(evidence.comparison.total).toBe(unplacedInWindow ? 1 : null);
  }
});

test("a gap in the selected workflow's receipts, or a missing edge, leaves the window unknown", async () => {
  const baselineFrom = changeMs - 24 * hour;
  const cases = [
    { baseline: windowEdges(baselineFrom, changeMs, 7), expected: "is 7 hours" },
    { baseline: { ...windowEdges(baselineFrom, changeMs), before: "0" }, expected: "no receipt" },
    { baseline: { ...windowEdges(baselineFrom, changeMs), after: "0" }, expected: "no receipt" },
    {
      baseline: { ...windowEdges(baselineFrom, changeMs), before: String(baselineFrom - 7 * hour) },
      expected: "is 8 hours",
    },
  ];
  for (const { baseline, expected } of cases) {
    const evidence = await readEvidence(
      fixture({
        changes,
        "push-destination": [push],
        "workflow-duration": [
          cohortRow("baseline", 2, [1234, 1300], 0),
          cohortRow("comparison", 1, [900], 0),
        ],
        capture: [captureRow(baseline)],
      }),
      input,
      signal,
      context()
    );
    expect(evidence.baseline).toEqual({ total: null, failed: null, samples: [] });
    expect(evidence.comparison.total).toBe(1);
    expect(evidence.coverage[0]).toMatchObject({ state: "unknown" });
    expect(evidence.coverage[0]?.detail).toContain(expected);
  }
});

test("a reused workflow path cannot compare two workflow identities", async () => {
  const evidence = await readEvidence(
    fixture({
      changes,
      "push-destination": [push],
      "workflow-duration": [
        cohortRow("baseline", 1, [1234], 0),
        cohortRow("comparison", 1, [900], 0, { ids: ["117"] }),
      ],
      capture: captured,
    }),
    input,
    signal,
    context()
  );
  expect(evidence.baseline.total).toBeNull();
  expect(evidence.comparison.total).toBeNull();
});

test("a GitHub environment needs its own success receipt", async () => {
  const evidence = await readEvidence(
    fixture({
      changes,
      "deployment-destination": [],
      "workflow-duration": [],
      capture: captured,
    }),
    { ...input, destination: "production" },
    signal,
    context()
  );
  expect(evidence.destination).toMatchObject({ state: "unknown", at: null, revision: null });
});

test("CI wait preserves observed merges without mislabelling a partial cohort as the denominator", async () => {
  const evidence = await readEvidence(
    fixture({
      changes: [
        ...changes,
        {
          number: "32",
          merge_ms: null,
          revision: "",
          base: "",
          latest_transition: "opened",
          title: "Open work",
          body: "",
          branch: "",
          through_ms: String(changeMs),
        },
      ],
      "push-destination": [],
      "merged-counts": [{ cohort: "comparison", total: "12", through_ms: String(latestReceipt) }],
    }),
    { ...input, metric: "ci-wait" },
    signal,
    { ...context(), changeNumbers: [24, 32, 33] }
  );
  expect(evidence.baseline).toEqual({ total: null, failed: null, samples: [] });
  expect(evidence.comparison).toEqual({ total: null, failed: null, samples: [] });
  expect(evidence.containment).toBeNull();
  expect(evidence.changes).toEqual([
    {
      number: 24,
      state: "merged",
      revision,
      at: changeAt,
      href: "https://github.com/example/project/pull/24",
    },
    {
      number: 32,
      state: "open",
      revision: null,
      at: null,
      href: "https://github.com/example/project/pull/32",
    },
    {
      number: 33,
      state: "unknown",
      revision: null,
      at: null,
      href: "https://github.com/example/project/pull/33",
    },
  ]);
  expect(
    evidence.coverage.find((row) => row.source === "Merged pull requests: comparison")
  ).toMatchObject({
    state: "unknown",
    detail: expect.stringContaining("12"),
  });
});

test("only the change's own record earns the change-record label", () => {
  const pulls = [
    {
      number: 24,
      title: "Speed up the checks",
      body: "Follows #19 and theorem/x#5.",
      branch: "demo-7/faster-checks",
    },
    { number: 30, title: "Tidy DEMO-70", body: "", branch: "" },
  ];
  const cite = (source: string) => ({
    ...input,
    criteria: { ...input.criteria, sourceKind: "change-record" as const, source },
  });
  const verified = (source: string, origin: string | null = "https://dispatch.example") =>
    verifyCriteriaRecord(cite(source), pulls, origin).verified;
  expect(verified("https://github.com/example/project/pull/24")).toBe(true);
  expect(verified("https://github.com/example/project/pull/24/files#diff")).toBe(true);
  expect(verified("https://github.com/example/project/issues/19")).toBe(true);
  expect(verified("https://dispatch.example/issues/DEMO-7/spec?version=3#r1")).toBe(true);
  expect(
    verifyCriteriaRecord(
      cite("https://dispatch.example/issues/DEMO-7/spec"),
      pulls,
      "https://dispatch.example"
    ).detail
  ).toBe("Pull request #24 names DEMO-7.");
  for (const source of [
    "https://example.org/unrelated",
    "https://github.com/example/project/pull/25",
    "https://github.com/example/other/pull/24",
    "https://github.com/example/project/issues/5",
    "https://dispatch.example/issues/DEMO-8/spec",
    "https://elsewhere.example/issues/DEMO-7/spec",
  ]) {
    expect(verified(source)).toBe(false);
  }
  expect(verified("https://dispatch.example/issues/DEMO-7/spec", null)).toBe(false);
  expect(
    verifyCriteriaRecord(
      cite("https://dispatch.example/issues/DEMO-7/spec"),
      pulls.slice(1),
      "https://dispatch.example"
    ).verified
  ).toBe(false);
  expect(verifyCriteriaRecord(input, pulls, null)).toEqual({
    verified: false,
    detail: "The reader set these criteria.",
  });
});

test("a merge lookup returns the merge receipt and the push workflows on its revision", async () => {
  const merge = await readMerge(
    fixture({
      changes,
      "merge-workflows": [
        { path: ".github/workflows/check.yaml", id: "42", at_ms: String(changeMs + 2000) },
        { path: ".github/workflows/lint.yaml", id: "43", at_ms: String(changeMs + 5000) },
      ],
    }),
    "example/project",
    24,
    Date.parse(input.cutoff),
    signal
  );
  expect(merge).toEqual({
    number: 24,
    revision,
    mergedAt: changeAt,
    base: "main",
    href: "https://github.com/example/project/pull/24",
    workflows: [
      {
        path: ".github/workflows/check.yaml",
        at: new Date(changeMs + 2000).toISOString(),
        href: "https://github.com/example/project/actions/runs/42",
      },
      {
        path: ".github/workflows/lint.yaml",
        at: new Date(changeMs + 5000).toISOString(),
        href: "https://github.com/example/project/actions/runs/43",
      },
    ],
  });
});

test("an open pull request has no merge to look up", async () => {
  const merge = await readMerge(
    fixture({
      changes: [
        { ...changes[0], merge_ms: null, revision: "", base: "", latest_transition: "opened" },
      ],
    }),
    "example/project",
    24,
    Date.parse(input.cutoff),
    signal
  );
  expect(merge).toBeNull();
});
