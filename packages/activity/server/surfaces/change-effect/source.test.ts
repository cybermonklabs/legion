import { expect, test } from "bun:test";
import type { StoreReader } from "../../sources/store";
import type { EffectInput } from "./contract";
import { readEvidence, readMerge } from "./source";

const revision = "a".repeat(40);
const otherRevision = "b".repeat(40);
const changeAt = "2026-01-02T00:00:00.000Z";
const changeMs = Date.parse(changeAt);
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
    minSamples: 1,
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

const captured = [{ baseline: 1, comparison: 1 }];
const cohortRow = (
  cohort: string,
  total: string,
  samples: string[],
  failed: string,
  ids = ["116"]
) => ({
  cohort,
  total,
  samples,
  failed,
  workflow_ids: ids,
  first_ms: String(changeMs - 3_600_000),
  last_ms: String(changeMs - 60_000),
  through_ms: String(latestReceipt),
  unplaced: "0",
});

test("a merge without an independent push is not a destination observation", async () => {
  const evidence = await readEvidence(
    fixture({ changes, "push-destination": [], "workflow-duration": [], capture: captured }),
    input,
    signal
  );
  expect(evidence.changes[0]).toMatchObject({ number: 24, revision, at: changeAt });
  expect(evidence.destination.state).toBe("unknown");
  expect(evidence.baseline).toEqual({ total: null, failed: null, samples: [] });
  expect(evidence.comparison).toEqual({ total: null, failed: null, samples: [] });
});

test("a push of the named pull request's actual merge revision disproves a wrong input revision", async () => {
  for (const changeAtEntered of [changeAt, "2026-01-01T23:00:00.000Z"]) {
    const evidence = await readEvidence(
      fixture({ changes, "push-destination": [push], "workflow-duration": [], capture: captured }),
      { ...input, changeAt: changeAtEntered, revision: otherRevision },
      signal
    );
    expect(evidence.destination).toMatchObject({
      state: "mismatch",
      revision,
      href: "https://github.com/example/project/actions/runs/42",
    });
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
    signal
  );
  expect(workflows).toEqual([".github/workflows/main.yaml"]);
});

test("workflow samples keep successful durations in milliseconds and count failures apart", async () => {
  const evidence = await readEvidence(
    fixture({
      changes,
      "push-destination": [push],
      "workflow-duration": [
        cohortRow("baseline", "3", ["1234"], "1"),
        cohortRow("comparison", "1", ["900"], "0"),
      ],
      capture: captured,
    }),
    input,
    signal
  );
  expect(evidence.destination.state).toBe("observed");
  expect(evidence.baseline).toEqual({ total: 3, failed: 1, samples: [1234] });
  expect(evidence.comparison).toEqual({ total: 1, failed: 0, samples: [900] });
  expect(evidence.coverage[0]?.detail).toBe(
    "3 captured attempts: 1 succeeded with a start and an end, 1 failed. The first captured attempt started at 2026-01-01T23:00:00.000Z and the last at 2026-01-01T23:59:00.000Z."
  );
});

test("an attempt or marker the store cannot place leaves the population unknown", async () => {
  for (const extra of [
    [{ ...cohortRow("baseline", "0", [], "0", []), cohort: "unplaced", unplaced: "4" }],
    [],
  ]) {
    const unplacedInWindow = extra.length === 0;
    const evidence = await readEvidence(
      fixture({
        changes,
        "push-destination": [push],
        "workflow-duration": [
          {
            ...cohortRow("baseline", "2", ["1234", "1300"], "0"),
            unplaced: unplacedInWindow ? "1" : "0",
          },
          cohortRow("comparison", "1", ["900"], "0"),
          ...extra,
        ],
        capture: captured,
      }),
      input,
      signal
    );
    expect(evidence.baseline).toEqual({ total: null, failed: 0, samples: [1234, 1300] });
    expect(evidence.comparison.total).toBe(unplacedInWindow ? 1 : null);
  }
});

test("a window the store was not capturing at both edges has an unknown population", async () => {
  const evidence = await readEvidence(
    fixture({
      changes,
      "push-destination": [push],
      "workflow-duration": [
        cohortRow("baseline", "2", ["1234", "1300"], "0"),
        cohortRow("comparison", "1", ["900"], "0"),
      ],
      capture: [{ baseline: 0, comparison: 1 }],
    }),
    input,
    signal
  );
  expect(evidence.baseline).toEqual({ total: null, failed: null, samples: [] });
  expect(evidence.comparison.total).toBe(1);
  expect(evidence.coverage[0]).toMatchObject({ state: "unknown" });
  expect(evidence.coverage[0]?.detail).toContain("It was not capturing the whole window");
});

test("a reused workflow path cannot compare two workflow identities", async () => {
  const evidence = await readEvidence(
    fixture({
      changes,
      "push-destination": [push],
      "workflow-duration": [
        cohortRow("baseline", "1", ["1234"], "0"),
        cohortRow("comparison", "1", ["900"], "0", ["117"]),
      ],
      capture: captured,
    }),
    input,
    signal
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
    {
      ...input,
      destination: "production",
    },
    signal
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
          through_ms: String(changeMs),
        },
      ],
      "push-destination": [],
      "merged-counts": [{ cohort: "comparison", total: "12", through_ms: String(latestReceipt) }],
    }),
    { ...input, metric: "ci-wait" },
    signal,
    [24, 32, 33]
  );
  expect(evidence.baseline).toEqual({ total: null, failed: null, samples: [] });
  expect(evidence.comparison).toEqual({ total: null, failed: null, samples: [] });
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
