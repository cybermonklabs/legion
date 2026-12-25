import { expect, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import type { StoreReader } from "../../sources/store";
import type { EffectInput } from "./contract";
import {
  branchStates,
  type ChangePoint,
  classifyAttempt,
  type EvidenceContext,
  mergeRefMarginMs,
  readEvidence,
  readMerge,
  verifyCriteriaRecord,
} from "./source";
import type { MirrorView } from "./storage";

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

// The fake mirror puts the change at commit 10 of 12 on main. A comparison head contains it;
// `earlier`, the baseline heads' revision, holds only the 9 commits before it.
const earlier = "e0".repeat(20);
function view(
  contained: Record<string, number | null | "absent"> = {},
  heads: readonly string[] = []
): MirrorView {
  return {
    branch: "main",
    length: 12,
    bytes: 4_194_304,
    fetchedAt: changeMs + 4000,
    error: null,
    changeDepth: 10,
    changeChecked: false,
    heads: new Map(
      heads
        .filter((head) => contained[head] !== "absent")
        .map((head) => {
          const value = contained[head];
          return [
            head,
            {
              contained:
                value === undefined || value === "absent" ? (head === earlier ? 9 : 10) : value,
              checked: 12,
              current: true,
              present: true,
              holdsChange: false,
            },
          ];
        })
    ),
  };
}

function context(contained: Record<string, number | null | "absent"> = {}): EvidenceContext {
  return {
    dispatchOrigin: "https://dispatch.example",
    mirror: (repository, change, heads) => {
      expect([repository, change]).toEqual(["example/project", revision]);
      return view(contained, heads);
    },
  };
}

function fixture(rows: Record<string, unknown[]>): StoreReader {
  return async function* (sql, params, decode, querySignal) {
    // Each read gets a signal that the request's aborts, and that a failed sibling read aborts.
    expect(querySignal).toBeInstanceOf(AbortSignal);
    expect(querySignal.aborted).toBe(false);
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

type AttemptRow = [string, string | null, number, string | null, string[]];
function cohortRow(
  cohort: string,
  total: number,
  samples: number[],
  failed: number,
  options: { ids?: string[]; head?: string; attempts?: AttemptRow[] } = {}
) {
  const head = options.head ?? (cohort === "baseline" ? earlier : otherRevision);
  const created = String(cohort === "comparison" ? changeMs + hour : changeMs - hour);
  const attempts =
    options.attempts ??
    ([
      ...samples.map((sample) => [head, String(sample), 0, created, []]),
      ...Array.from({ length: failed }, () => [head, null, 1, created, []]),
      ...Array.from({ length: total - samples.length - failed }, () => [
        head,
        null,
        0,
        created,
        [],
      ]),
    ] as AttemptRow[]);
  return {
    cohort,
    total: String(total),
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
    expect(evidence.containment).toEqual({ contains: 1, lacks: 0, unknown: 0 });
  }
});

test.each([
  ["pull-bases", "the bases read"],
  ["changes", "the change record's read"],
  ["push-destination", "the destination read"],
])("when one store read fails, %s is stopped", async (held, what) => {
  let stopped: Promise<unknown> | undefined;
  const store: StoreReader = async function* (sql, params, decode, querySignal) {
    if (sql.includes("change-effect: workflow-duration")) throw new Error("the store refused");
    if (sql.includes(`change-effect: ${held} `)) {
      // The read may start after the failure, with its signal already aborted.
      stopped = querySignal.aborted
        ? Promise.resolve(querySignal.reason)
        : new Promise((resolve) =>
            querySignal.addEventListener("abort", () => resolve(querySignal.reason), {
              once: true,
            })
          );
      await stopped;
      return;
    }
    yield* fixture({
      changes,
      "push-destination": [push],
      capture: captured,
      "pull-bases": [],
      "branch-pushes": [],
    })(sql, params, decode, querySignal);
  };
  const reading = readEvidence(
    store,
    { ...input, workflowEvent: "pull_request" },
    signal,
    context()
  );
  await expect(reading).rejects.toThrow("the store refused");
  // The held read may start after the failure; `until` waits for it and for its stop.
  expect(await until(`${what} is stopped`, () => stopped)).toEqual(new Error("the store refused"));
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
      "pull-bases": [],
      "branch-pushes": [],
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
  expect(evidence.coverage.map((row) => row.source).slice(0, 3)).toEqual([
    "Git mirror",
    "GitHub Actions workflow attempts: baseline",
    "GitHub Actions workflow attempts: comparison",
  ]);
  expect(evidence.coverage[0]).toMatchObject({
    state: "observed",
    detail:
      "A treeless mirror of example/project (4 MiB). The change is commit 10 of 12 on main's first-parent history.",
  });
  expect(evidence.coverage[1]?.detail).toBe(
    "3 attempts measured: 1 succeeded with a start and an end, 1 failed. The first captured attempt started at 2026-01-01T23:00:00.000Z and the last at 2026-01-01T23:59:00.000Z. The longest gap between this workflow's captured runs, edges included, is 2 hours."
  );
});

test("a mirror whose last fetch failed reads as unknown and says why", async () => {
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
    input,
    signal,
    {
      ...context(),
      mirror: (_repository, _change, heads) => ({
        ...view({}, heads),
        error: "git fetch did not finish within 15 minutes",
      }),
    }
  );
  expect(evidence.coverage[0]).toMatchObject({ source: "Git mirror", state: "unknown" });
  expect(evidence.coverage[0]?.detail).toEndWith(
    "The last fetch failed: git fetch did not finish within 15 minutes"
  );
});

test("the comparison measures only attempts whose revision the mirror shows contains the change", async () => {
  const created = String(changeMs + hour);
  const attempts: AttemptRow[] = [
    [otherRevision, "900", 0, created, []],
    [otherRevision, null, 1, created, []],
    [unrelatedRevision, "100", 0, created, []],
    [unrelatedRevision, null, 1, created, []],
    ["f".repeat(40), "120", 0, created, []],
    ["c".repeat(40), "130", 0, created, []],
    [otherRevision, null, 0, created, []],
  ];
  const evidence = await readEvidence(
    fixture({
      changes,
      "push-destination": [push],
      "workflow-duration": [
        cohortRow("baseline", 3, [1234], 1),
        cohortRow("comparison", 7, [900, 100, 120, 130], 2, { attempts }),
      ],
      capture: captured,
    }),
    input,
    signal,
    context({ [unrelatedRevision]: 9, ["f".repeat(40)]: null, ["c".repeat(40)]: "absent" })
  );
  expect(evidence.comparison).toEqual({ total: 3, failed: 1, samples: [900] });
  expect(evidence.containment).toEqual({ contains: 3, lacks: 2, unknown: 2 });
  expect(evidence.coverage[2]?.detail).toContain(
    "Of 7 captured attempts, 3 tested a revision that contains the change, 2 tested one without it and 2 cannot be placed; only the first group is measured."
  );
  expect(evidence.baseline).toEqual({ total: 3, failed: 1, samples: [1234] });
});

test("the baseline leaves out the change's own pull request and runs that already held the change", async () => {
  const created = String(changeMs - hour);
  const evidence = await readEvidence(
    fixture({
      changes,
      "push-destination": [push],
      "workflow-duration": [
        cohortRow("baseline", 5, [1000, 2000, 3000, 4000, 5000], 0, {
          attempts: [
            [earlier, "1000", 0, created, ["24"]],
            [earlier, "2000", 0, created, ["23"]],
            [earlier, "3000", 0, created, []],
            // A merge-queue run of the change's own revision, and one built on it.
            [revision, "4000", 0, created, []],
            [otherRevision, "5000", 0, created, []],
          ],
        }),
        cohortRow("comparison", 1, [900], 0),
      ],
      capture: captured,
      "pull-bases": [],
    }),
    input,
    signal,
    context()
  );
  expect(evidence.baseline).toEqual({ total: 2, failed: 0, samples: [2000, 3000] });
  expect(evidence.coverage[1]?.detail).toContain(
    "1 attempts on pull request #24 itself are left out, because they ran the change before it merged. 2 attempts whose revision already contains the change are left out, because they tested it."
  );
});

test("a pull request run tests its base, so its creation time can place it", () => {
  const change: ChangePoint = {
    revision,
    branch: "main",
    at: changeMs,
    number: 24,
    landed: "main",
  };
  const bases = new Map([
    [30, ["main"]],
    [31, ["release"]],
    [32, ["release", "main"]],
    [33, ["main", "release"]],
    // A delivery without a recorded base reads as the empty base.
    [34, ["main", ""]],
    [35, [""]],
  ]);
  const mirror = view({ [otherRevision]: 9, ["c".repeat(40)]: "absent" }, [
    otherRevision,
    "c".repeat(40),
  ]);
  const minute = 60_000;
  const window = { since: 0, cutoff: changeMs + 24 * 60 * minute };
  // A push at ten hours moves main on from the merged revision, which closes the merge's state.
  const closeMerge = {
    branch: "main",
    before: revision,
    after: "1".repeat(40),
    at: changeMs + 600 * minute,
  };
  const states = branchStates(change, [closeMerge], mirror, window);
  expect([...states]).toEqual([["main", { from: [changeMs], to: [changeMs + 600 * minute - 1] }]]);
  const classify = (
    attempt: Parameters<typeof classifyAttempt>[0],
    event: string,
    seen: MirrorView | null
  ) => classifyAttempt(attempt, event, change, seen, bases, states);
  const place = (head: string, created: number | null, pulls: number[], event = "pull_request") =>
    classify({ head, created, pulls }, event, mirror);
  const later = changeMs + mergeRefMarginMs;
  expect(place(otherRevision, later, [30])).toBe("contains");
  expect(place("c".repeat(40), later, [30])).toBe("contains");
  expect(place(otherRevision, later - 1, [30])).toBe("unknown");
  // The merge's state needs closing evidence too: without the push after it, nothing places.
  expect(
    classifyAttempt(
      { head: otherRevision, created: later, pulls: [30] },
      "pull_request",
      change,
      mirror,
      bases,
      branchStates(change, [], mirror, window)
    )
  ).toBe("unknown");
  expect(place(otherRevision, changeMs + 4 * minute, [30])).not.toBe("contains");
  expect(place(otherRevision, changeMs + 6 * minute, [30])).toBe("contains");
  // A re-run keeps its run's creation time, so a run created before the merge stays placed by
  // its head, whenever the re-run starts.
  expect(place(otherRevision, changeMs - 3_600_000, [30])).toBe("lacks");
  expect(place(otherRevision, changeMs - 1, [30])).toBe("lacks");
  // A run created after the merge that tested a merge with another base, with a base the store
  // does not name, or with a pull request retargeted at any time, cannot be placed by its base.
  expect(place(otherRevision, later, [31])).toBe("unknown");
  expect(place(otherRevision, later, [32])).toBe("unknown");
  expect(place(otherRevision, later, [33])).toBe("unknown");
  expect(place(otherRevision, later, [34])).toBe("unknown");
  expect(place(otherRevision, later, [35])).toBe("unknown");
  expect(place(otherRevision, later, [30, 34])).toBe("unknown");
  expect(place(otherRevision, later, [30, 31])).toBe("unknown");
  expect(place(otherRevision, later, [30, 30])).toBe("contains");
  // Pushes on main after the merge: one of a revision without the change (a reset), one the
  // mirror cannot place, and one that holds the change again. A run counts only when known states
  // that hold the change cover the five minutes before it.
  const holding = "f".repeat(40);
  const unplaced = "c".repeat(40);
  const resetMirror = view({ [unrelatedRevision]: 9, [holding]: 10, [otherRevision]: 9 }, [
    unrelatedRevision,
    holding,
    otherRevision,
  ]);
  // Each push moves main on from the one before it, the first from the merge, and a last push at
  // ten hours closes the last listed one.
  const pushes = (...rows: [string, number][]) =>
    branchStates(
      change,
      [
        ...rows.map(([after, offset], index) => ({
          branch: "main",
          before: rows[index - 1]?.[0] ?? revision,
          after,
          at: changeMs + offset * minute,
        })),
        { ...closeMerge, before: rows.at(-1)?.[0] ?? revision },
      ],
      resetMirror,
      window
    );
  const runAt = (states: ReturnType<typeof branchStates>, offset: number) =>
    classifyAttempt(
      { head: otherRevision, created: changeMs + offset * minute, pulls: [30] },
      "pull_request",
      change,
      resetMirror,
      bases,
      states
    );
  const reset = pushes([unrelatedRevision, 30], [unplaced, 40], [holding, 60]);
  // 29: on the merge; 33: the reset at 30 is inside the margin; 36: on the reset; 50 and 64: on
  // the unplaced push; 66: on the push that holds it again.
  expect([29, 33, 36, 50, 64, 66].map((offset) => runAt(reset, offset))).toEqual([
    "contains",
    "unknown",
    "unknown",
    "unknown",
    "unknown",
    "contains",
  ]);
  // A push the mirror cannot place leaves main's state unknown, even after the merge held it.
  expect(runAt(pushes([unplaced, 40]), 50)).toBe("unknown");
  // Two pushes at the same moment, in the order their revisions prove: the state after them
  // decides.
  expect(runAt(pushes([holding, 10], [unrelatedRevision, 10]), 60)).toBe("unknown");
  expect(runAt(pushes([unrelatedRevision, 10], [holding, 10]), 60)).toBe("contains");
  expect(runAt(pushes([holding, 10], [holding, 10]), 60)).toBe("contains");
  // Deliveries at one moment in an order their revisions contradict leave the state unknown.
  const contradicted = branchStates(
    change,
    [
      { branch: "main", before: holding, after: unrelatedRevision, at: changeMs + 10 * minute },
      { branch: "main", before: revision, after: holding, at: changeMs + 10 * minute },
      { ...closeMerge, before: unrelatedRevision },
    ],
    resetMirror,
    window
  );
  expect(runAt(contradicted, 60)).toBe("unknown");
  // A push whose `before` is not the previous push's `after` shows a push the store missed, so
  // main's state is unknown from the previous push until the next one.
  const gap = branchStates(
    change,
    [
      { branch: "main", before: revision, after: holding, at: changeMs + 10 * minute },
      { branch: "main", before: unrelatedRevision, after: holding, at: changeMs + 60 * minute },
      { ...closeMerge, before: holding },
    ],
    resetMirror,
    window
  );
  expect([30, 66].map((offset) => runAt(gap, offset))).toEqual(["unknown", "contains"]);
  // The same gap among another branch's pushes, in any order, is still seen.
  const other = (offset: number) => ({
    branch: "release",
    before: holding,
    after: holding,
    at: changeMs + offset * minute,
  });
  const interleaved = branchStates(
    change,
    [
      { ...closeMerge, before: holding },
      { branch: "main", before: unrelatedRevision, after: holding, at: changeMs + 60 * minute },
      other(20),
      { branch: "main", before: revision, after: holding, at: changeMs + 10 * minute },
      other(40),
    ],
    resetMirror,
    window
  );
  expect([30, 66].map((offset) => runAt(interleaved, offset))).toEqual(["unknown", "contains"]);
  // A push back received at 20 minutes without a push time could have come any time after the
  // merge, so a run at 10 minutes is not placed; with its push time at 20 minutes it is.
  const back = {
    branch: "main",
    before: revision,
    after: unrelatedRevision,
    at: changeMs + 20 * minute,
  };
  expect(runAt(branchStates(change, [{ ...back, untimed: true }], resetMirror, window), 10)).toBe(
    "unknown"
  );
  expect(runAt(branchStates(change, [back], resetMirror, window), 10)).toBe("contains");
  expect(place(otherRevision, later, [])).toBe("unknown");
  expect(place(otherRevision, changeMs - 1, [31])).toBe("lacks");
  expect(place(otherRevision, null, [30])).toBe("lacks");
  expect(place(otherRevision, later, [30], "push")).toBe("lacks");
  expect(place("c".repeat(40), later, [30], "push")).toBe("unknown");
  // A run of the change revision itself tested it, with or without a mirror, before or after.
  expect(place(revision, changeMs - 1, [], "push")).toBe("contains");
  expect(classify({ head: revision, created: null, pulls: [] }, "push", null)).toBe("contains");
  expect(classify({ head: otherRevision, created: later, pulls: [30] }, "pull_request", null)).toBe(
    "contains"
  );
  expect(classify({ head: otherRevision, created: later, pulls: [] }, "push", null)).toBe(
    "unknown"
  );
  const ahead = view({ [otherRevision]: 10 }, [otherRevision]);
  expect(classify({ head: otherRevision, created: null, pulls: [] }, "push", ahead)).toBe(
    "contains"
  );
  const stale = { ...view({ [otherRevision]: 9 }, [otherRevision]), changeDepth: 13 };
  expect(classify({ head: otherRevision, created: null, pulls: [] }, "push", stale)).toBe(
    "unknown"
  );
});

// The evidence rule's replays share a change merged into main at `changeMs` and one pull request
// run on main, #30, whose head `otherRevision` lacks the change, so only its base can place it.
const evidenceMinute = 60_000;
const evidenceChange: ChangePoint = {
  revision,
  branch: "main",
  at: changeMs,
  number: 24,
  landed: "main",
};
const holding = "f".repeat(40);
const evidenceMirror = view({ [unrelatedRevision]: 9, [holding]: 10, [otherRevision]: 9 }, [
  unrelatedRevision,
  holding,
  otherRevision,
]);
const evidenceWindow = { since: 0, cutoff: changeMs + 24 * 60 * evidenceMinute };
const evidenceStates = (
  pushes: Parameters<typeof branchStates>[1],
  seen: MirrorView = evidenceMirror,
  window = evidenceWindow
) => branchStates(evidenceChange, pushes, seen, window);
const runAt = (states: ReturnType<typeof branchStates>, offset: number) =>
  classifyAttempt(
    { head: otherRevision, created: changeMs + offset * evidenceMinute, pulls: [30] },
    "pull_request",
    evidenceChange,
    evidenceMirror,
    new Map([[30, ["main"]]]),
    states
  );
const pushAt = (before: string, after: string, offset: number, untimed?: boolean) => ({
  branch: "main",
  before,
  after,
  at: changeMs + offset * evidenceMinute,
  ...(untimed && { untimed }),
});
// A push at ten hours that moves main on from `holding` closes a state of `holding` before it.
const onward = pushAt(holding, "1".repeat(40), 600);
// The mirror's tip for main, read by a fetch that began at `started` and ended at `ended`
// minutes.
const withTip = (tip: string, started: number, ended = started): MirrorView => ({
  ...evidenceMirror,
  tipsAt: changeMs + started * evidenceMinute,
  fetchedAt: changeMs + ended * evidenceMinute,
  tips: new Map([["main", tip]]),
});

test("a gap across the merge record leaves the merge's state unknown", () => {
  // After the merge the store missed a reset: the next push starts from a revision without the
  // change, so nothing closes the merge's state. Control: a push that starts from the merged
  // revision closes it.
  expect(runAt(evidenceStates([pushAt(earlier, holding, 20)]), 10)).toBe("unknown");
  expect(runAt(evidenceStates([pushAt(revision, holding, 20)]), 10)).toBe("contains");
});

test("a last interval with no mirror tip is unknown", () => {
  const last = [pushAt(revision, holding, 10)];
  expect(runAt(evidenceStates(last), 30)).toBe("unknown");
  // Control: the same interval closed by a later push.
  expect(runAt(evidenceStates([...last, onward]), 30)).toBe("contains");
});

test("a mirror tip that differs from the last interval's revision closes nothing", () => {
  const last = [pushAt(revision, holding, 10)];
  expect(runAt(evidenceStates(last, withTip(unrelatedRevision, 60)), 30)).toBe("unknown");
  // Control: the matching tip closes the interval when its fetch began, and not after.
  expect(
    [30, 62].map((offset) => runAt(evidenceStates(last, withTip(holding, 60)), offset))
  ).toEqual(["contains", "unknown"]);
});

test("a mirror tip from a fetch that ended after the cutoff closes nothing", () => {
  const last = [pushAt(revision, holding, 10)];
  const cutoff = { since: 0, cutoff: changeMs + 50 * evidenceMinute };
  expect(
    runAt(
      evidenceStates(last, withTip(holding, 40, 62), {
        since: 0,
        cutoff: changeMs + 61 * evidenceMinute,
      }),
      30
    )
  ).toBe("unknown");
  expect(runAt(evidenceStates(last, withTip(holding, 60), cutoff), 30)).toBe("unknown");
  // Control: a fetch that ended by the cutoff closes it.
  expect(runAt(evidenceStates(last, withTip(holding, 40, 45), cutoff), 30)).toBe("contains");
});

test("a mirror tip closes the last interval when its fetch began", () => {
  // A push may land while the fetch runs, so a run during the fetch is not placed.
  const last = [pushAt(revision, holding, 10)];
  expect(
    [30, 61].map((offset) => runAt(evidenceStates(last, withTip(holding, 40, 62)), offset))
  ).toEqual(["contains", "unknown"]);
  // A fetch that began before the interval started does not show it held.
  expect(runAt(evidenceStates(last, withTip(holding, 5, 30)), 30)).toBe("unknown");
});

test("a delivery whose stored copies disagree closes nothing and starts nothing", () => {
  // The push at 30 minutes moves main on from `holding` (to `holding` again, by one copy), but
  // its copies disagree: it does not close `holding`'s interval, its own interval is unknown even
  // though the next push starts from its revision, and the state from 50 minutes is known again.
  const conflicting = { ...pushAt(holding, holding, 30), conflict: true };
  const states = evidenceStates([
    pushAt(revision, holding, 10),
    conflicting,
    pushAt(holding, holding, 50),
    onward,
  ]);
  expect([20, 45, 56].map((offset) => runAt(states, offset))).toEqual([
    "unknown",
    "unknown",
    "contains",
  ]);
  // Control: the same delivery with agreeing copies closes the interval and holds its own.
  const agreeing = evidenceStates([
    pushAt(revision, holding, 10),
    pushAt(holding, holding, 30),
    pushAt(holding, holding, 50),
    onward,
  ]);
  expect([20, 45].map((offset) => runAt(agreeing, offset))).toEqual(["contains", "contains"]);
});

test("a delivery without a push time is unknown for its own interval", () => {
  // Even when the next push moves the branch on from its revision.
  expect(runAt(evidenceStates([pushAt(revision, holding, 20, true), onward]), 60)).toBe("unknown");
  expect(runAt(evidenceStates([pushAt(revision, holding, 20), onward]), 60)).toBe("contains");
});

test("a delivery without a push time leaves the branch unknown back to the read start", () => {
  // A reset and a restore without push times, received later, could stand for pushes at any
  // earlier moment.
  const timed = [pushAt(revision, holding, 10), pushAt(holding, "1".repeat(40), 30)];
  const later = [
    pushAt("1".repeat(40), unrelatedRevision, 50, true),
    pushAt(unrelatedRevision, "1".repeat(40), 51, true),
  ];
  expect([timed, [...timed, ...later]].map((rows) => runAt(evidenceStates(rows), 20))).toEqual([
    "contains",
    "unknown",
  ]);
});

test("a delivery before the read starts is left out, so the state it began is unknown", () => {
  const early = [pushAt(revision, holding, 10), onward];
  expect(
    [0, 20].map((start) =>
      runAt(
        evidenceStates(early, evidenceMirror, {
          since: changeMs + start * evidenceMinute,
          cutoff: evidenceWindow.cutoff,
        }),
        30
      )
    )
  ).toEqual(["contains", "unknown"]);
});

test("pushes on the base the change merged into are read too, so a reset there is seen", async () => {
  const minute = 60_000;
  const branchesAsked: unknown[] = [];
  const answers = (receipts: unknown[]) =>
    fixture({
      changes,
      "push-destination": [push],
      "workflow-duration": [
        cohortRow("baseline", 1, [1234], 0),
        cohortRow("comparison", 1, [900], 0, {
          attempts: [[earlier, "900", 0, String(changeMs + 60 * minute), ["30"]]],
        }),
      ],
      capture: captured,
      "pull-bases": [{ number: "30", bases: ["main"] }],
      "branch-pushes": receipts,
    });
  const placed = async (receipts: unknown[]) => {
    const store = answers(receipts);
    const watched: StoreReader = (sql, params, decode, querySignal) => {
      if (sql.includes("change-effect: branch-pushes")) branchesAsked.push(params.refs);
      return store(sql, params, decode, querySignal);
    };
    const evidence = await readEvidence(
      watched,
      { ...input, workflowEvent: "pull_request" },
      signal,
      context()
    );
    return evidence.containment;
  };
  // #24 merged into main at 00:00. A push at 02:00 moves main on from the merged revision, which
  // closes the merge's state; without it nothing does. A push back to `earlier`, without the
  // change, at 00:30 ends it early.
  const closing = (before: string) => ({
    branch: "main",
    before,
    after: otherRevision,
    at_ms: String(changeMs + 120 * minute),
  });
  const reset = {
    branch: "main",
    before: revision,
    after: earlier,
    at_ms: String(changeMs + 30 * minute),
  };
  expect(await placed([])).toEqual({ contains: 0, lacks: 0, unknown: 1 });
  expect(await placed([closing(revision)])).toEqual({ contains: 1, lacks: 0, unknown: 0 });
  expect(await placed([reset, closing(earlier)])).toEqual({ contains: 0, lacks: 0, unknown: 1 });
  expect(branchesAsked).toEqual([["refs/heads/main"], ["refs/heads/main"], ["refs/heads/main"]]);
});

test("without a merge record, a pull request run's base is dated only by a push receipt", async () => {
  const minute = 60_000;
  // A hand-entered change on main; the run's head, `earlier`, lacks it.
  const unrecorded = { ...input, number: undefined, workflowEvent: "pull_request" };
  const placed = async (receipts: unknown[]) =>
    (
      await readEvidence(
        fixture({
          "push-destination": [push],
          "workflow-duration": [
            cohortRow("baseline", 1, [1234], 0),
            cohortRow("comparison", 1, [900], 0, {
              attempts: [[earlier, "900", 0, String(changeMs + 60 * minute), ["30"]]],
            }),
          ],
          capture: captured,
          "pull-bases": [{ number: "30", bases: ["main"] }],
          "branch-pushes": receipts,
        }),
        unrecorded,
        signal,
        context()
      )
    ).containment;
  const receipt = (offset: number) => ({
    branch: "main",
    before: earlier,
    after: revision,
    at_ms: String(changeMs + offset * minute),
  });
  const closing = {
    branch: "main",
    before: revision,
    after: otherRevision,
    at_ms: String(changeMs + 120 * minute),
  };
  expect(await placed([])).toEqual({ contains: 0, lacks: 0, unknown: 1 });
  expect(await placed([receipt(55)])).toEqual({ contains: 0, lacks: 0, unknown: 1 });
  expect(await placed([receipt(58), closing])).toEqual({ contains: 0, lacks: 0, unknown: 1 });
  expect(await placed([receipt(55), closing])).toEqual({ contains: 1, lacks: 0, unknown: 0 });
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
    expect(evidence.coverage[1]).toMatchObject({ state: "unknown" });
    expect(evidence.coverage[1]?.detail).toContain(expected);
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
      body: "Follows #19 and acme/x#5.",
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
  expect(verified("https://github.com/example/project/pull/24#issue-1")).toBe(true);
  expect(verified("https://github.com/example/project/issues/19")).toBe(true);
  expect(verified("https://dispatch.example/issues/DEMO-7")).toBe(true);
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
    "https://github.com/example/project/pull/24/files",
    "https://dispatch.example/issues/DEMO-8/spec",
    "https://dispatch.example/issues/DEMO-7/comments/123",
    "https://dispatch.example/issues/DEMO-7/artifacts/plan",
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

test("a key names an issue only as a whole token, and a link names a thread only on github.com", () => {
  const cite = (source: string) => ({
    ...input,
    criteria: { ...input.criteria, sourceKind: "change-record" as const, source },
  });
  const verified = (
    source: string,
    pull: { title?: string; body?: string; branch?: string }
  ): boolean =>
    verifyCriteriaRecord(
      cite(source),
      [{ number: 24, title: "", body: "", branch: "", ...pull }],
      "https://dispatch.example"
    ).verified;
  const issue = "https://dispatch.example/issues/DEMO-7";
  for (const text of ["See DEMO-7X.", "See DEMO-70.", "See XDEMO-7.", "demo-7x"]) {
    expect(verified(issue, { body: text })).toBe(false);
  }
  expect(verified(issue, { branch: "demo-7x/faster" })).toBe(false);
  for (const text of ["See DEMO-7.", "(DEMO-7)", "DEMO-7: faster checks", "fix-DEMO-7-faster"]) {
    expect(verified(issue, { body: text })).toBe(true);
  }
  expect(verified(issue, { branch: "sami/demo-7-faster" })).toBe(true);
  const thread = "https://github.com/example/project/issues/19";
  for (const text of [
    "https://fakegithub.com/example/project/issues/19",
    "https://github.com.evil.example/example/project/issues/19",
    "https://github.com/example/project/issues/190",
    "https://github.com/example/other/issues/19",
    "x#19 and #190",
  ]) {
    expect(verified(thread, { body: `Follows ${text}` })).toBe(false);
  }
  for (const text of [
    "https://github.com/example/project/issues/19.",
    "https://github.com/Example/Project/pull/19/files",
    "#19",
  ]) {
    expect(verified(thread, { body: `Follows ${text}` })).toBe(true);
  }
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
