import { expect, test } from "bun:test";
import type { Selection } from "../../../shared/contract";
import { timelineSchema, workTimeClassification } from "../../../shared/timeline";
import { createHandler } from "../../http";
import { type Model, openModel } from "../../model";
import { withSelection } from "../../selection";
import { createSources } from "../../sources";
import type { StoreReader } from "../../sources/store";
import type { IssueRecord, MembershipRecord, ReadCut, Sources } from "../../sources/types";
import type { StoreTrace } from "../ask/evidence";
import { createQuery, withPrior } from "../ask/query";
import { parseQuestion } from "../ask/question";
import { readModel } from "../ask/read";
import { readIssueHours } from "../overview/checkin/hours";
import { migrations, refresh, routes } from "./index";

const start = Date.UTC(2025, 3, 6);
const hour = 3_600_000;
const day = 24 * hour;
const end = start + 7 * day;
const cuts = [
  { from: start, to: end, observedAt: end + 1_000 },
  { from: start + hour, to: end + hour, observedAt: end + hour + 1_000 },
  { from: start + 2 * hour, to: end + 2 * hour, observedAt: end + 2 * hour + 1_000 },
];
const at = (issuedAt: number, eventId: number) =>
  `${String(issuedAt).padStart(15, "0")}${String(eventId).padStart(20, "0")}${String(issuedAt).padStart(15, "0")}`;
const issue = (key: string, ancestors: string[] | null, event: number): IssueRecord => ({
  key,
  project: "SAMPLE",
  title: key,
  status: "done",
  ancestors,
  order: { newest: at(event, event), snapshot: ancestors === null ? null : at(event, event) },
});
type M = MembershipRecord & { endedAt: number };
const link = (issueKey: string, sessionId: string, from: number, to: number): M => ({
  issueKey,
  host: "fixture-east",
  sessionId,
  startedAt: from,
  endedAt: to,
  title: null,
  role: "worker",
  evidence: ["title"],
});
// SAMPLE-5 holds a 2 h session, SAMPLE-6 a 1 h session.
const memberships: M[] = [
  link("SAMPLE-5", "s5", start + day, start + day + 2 * hour),
  link("SAMPLE-6", "s6", start + 2 * day, start + 2 * day + hour),
];

function sources(read: (cut: ReadCut) => IssueRecord[], links: M[] = memberships): Sources {
  return {
    async *issues(cut) {
      yield* read(cut);
    },
    async *memberships() {
      yield* links;
    },
    async *transcriptSpans() {
      for (const { host, sessionId, startedAt, endedAt } of links)
        yield { host, sessionId, from: startedAt, to: endedAt - 1 };
    },
    async *activity() {
      for (const { host, sessionId, startedAt } of links)
        yield { host, sessionId, at: startedAt, count: 1 };
    },
    async *intervalRevisions() {
      for (const { host, sessionId } of links)
        yield { host, sessionId, revision: "1", certified: true };
    },
    async *intervals() {
      for (const { host, sessionId, startedAt: from, endedAt: to } of links) {
        const interval = {
          from,
          to,
          state: "model",
          classifier: workTimeClassification.classifierVersion,
          revision: "1",
        };
        yield { host, sessionId, classified: interval, intervals: [interval] };
      }
    },
    async *markers() {},
    async *changedSessions() {},
    async coverage() {
      return [
        {
          source: "intervals",
          host: "fixture-east",
          through: end + 3 * hour,
          state: "complete" as const,
          detail: null,
        },
        {
          source: "transcripts",
          host: "fixture-east",
          through: end + 3 * hour,
          state: "complete" as const,
          detail: null,
        },
      ];
    },
    async transcript() {
      return [];
    },
  };
}

async function readAll(
  model: Model,
  cut: (typeof cuts)[number],
  roots = ["SAMPLE-4", "SAMPLE-5", "SAMPLE-6"]
) {
  const handle = createHandler(routes({ model, sources: sources(() => []) }));
  const window = { from: new Date(cut.from).toISOString(), to: new Date(cut.to).toISOString() };
  const out: Record<string, unknown> = {};
  for (const root of roots) {
    const response = await handle(
      new Request(`http://localhost/api/timeline?${new URLSearchParams({ root, ...window })}`, {
        headers: { "Tailscale-User-Login": "fixture@example.test" },
      })
    );
    const body = timelineSchema.parse(await response.json());
    const snaps = body.receipt.coverage.find(({ source }) => source === "issue snapshots");
    out[root] = {
      totals: {
        issues: body.totals.issues,
        sessions: body.totals.sessions,
        timeByState: body.totals.timeByState,
      },
      snapshots: snaps && { state: snaps.state, detail: snaps.detail },
    };
  }
  for (const scope of [
    { kind: "project" as const, project: "SAMPLE" },
    { kind: "all" as const },
    { kind: "experiments" as const, ids: ["exp-a"] },
  ])
    out[`walkGap:${scope.kind}`] = withSelection(
      model,
      { scope, window },
      (read) => read.walkGap ?? null
    );
  out.treeHours = withSelection(
    model,
    { scope: { kind: "project", project: "SAMPLE" }, window },
    (read) => Object.fromEntries(readIssueHours(model.db, read, roots, cut.from, cut.to) ?? [])
  );
  out.ancestors = model.db
    .query<{ a: string; i: string }, []>(
      "SELECT ancestor AS a, issue_key AS i FROM issue_ancestors ORDER BY i, a"
    )
    .all()
    .map(({ a, i }) => `${i} < ${a}`);
  out.walk = model.db
    .query<{ state: string; detail: string | null }, []>(
      "SELECT state, detail FROM coverage WHERE source = 'issue tree'"
    )
    .get();
  return out;
}

const total = (time: Record<string, number>) => Object.values(time).reduce((a, b) => a + b, 0);

test("a loop that an unread move makes counts no issue twice: no figure before the move is read exceeds the one after", async () => {
  const model = openModel(":memory:", migrations);
  let step = 0;
  const input = sources(() =>
    step === 0
      ? [
          issue("SAMPLE-4", [], 1),
          issue("SAMPLE-5", ["SAMPLE-4"], 2),
          issue("SAMPLE-6", ["SAMPLE-5", "SAMPLE-4"], 3),
        ]
      : step === 1
        ? // SAMPLE-6 moved out from under SAMPLE-5 to sit under SAMPLE-4, then SAMPLE-5 moved under
          // SAMPLE-6; this read holds only SAMPLE-5's move, so the parents loop.
          [issue("SAMPLE-5", ["SAMPLE-6", "SAMPLE-4"], 110)]
        : [issue("SAMPLE-6", ["SAMPLE-4"], 105)]
  );
  try {
    const results = [];
    for (const [i, cut] of cuts.entries()) {
      step = i;
      await model.refresh(input, cut, new AbortController().signal, refresh());
      results.push(await readAll(model, cut));
    }
    const [, looped, read] = results as Awaited<ReturnType<typeof readAll>>[];
    if (!looped || !read) throw new Error("three reads");
    // While the loop stands, no issue in it keeps an ancestor link from going round it.
    expect(looped.ancestors).toEqual([]);
    expect(read.ancestors).toEqual([
      "SAMPLE-5 < SAMPLE-4",
      "SAMPLE-5 < SAMPLE-6",
      "SAMPLE-6 < SAMPLE-4",
    ]);
    const root = (r: typeof looped) =>
      r["SAMPLE-5"] as {
        totals: {
          issues: number | null;
          sessions: number | null;
          timeByState: Record<string, number>;
        };
        snapshots: { state: string; detail: string | null };
      };
    // The root's figures while the loop stands are partial with the loop's reason, and none of
    // them exceeds the truth that the next read shows.
    expect(root(looped).snapshots.state).toBe("partial");
    expect(root(looped).snapshots.detail).toContain("never reach a top-level issue");
    expect(root(read).snapshots).toEqual({ state: "complete", detail: null });
    expect(root(read).totals).toEqual({ issues: 1, sessions: 1, timeByState: { model: 2 * hour } });
    expect(root(looped).totals.issues ?? 0).toBeLessThanOrEqual(root(read).totals.issues ?? 0);
    expect(root(looped).totals.sessions ?? 0).toBeLessThanOrEqual(root(read).totals.sessions ?? 0);
    expect(total(root(looped).totals.timeByState)).toBeLessThanOrEqual(
      total(root(read).totals.timeByState)
    );
    // The same holds for the hours of each issue's tree in a project.
    const hours = (r: typeof looped) => r.treeHours as Record<string, number>;
    expect(hours(read)).toEqual({
      "SAMPLE-4": 3 * hour,
      "SAMPLE-5": 2 * hour,
      "SAMPLE-6": 3 * hour,
    });
    for (const key of ["SAMPLE-4", "SAMPLE-5", "SAMPLE-6"])
      expect([key, (hours(looped)[key] ?? 0) <= (hours(read)[key] ?? 0)]).toEqual([key, true]);
    // A project and all projects keep the loop's reason for those hours until the move is read;
    // an experiment selection reads no walk.
    expect(looped["walkGap:project"]).toContain("never reach a top-level issue");
    expect(looped["walkGap:all"]).toContain("never reach a top-level issue");
    expect([read["walkGap:project"], read["walkGap:all"], looped["walkGap:experiments"]]).toEqual([
      null,
      null,
      null,
    ]);
  } finally {
    model.close();
  }
});

// SAMPLE-2 holds a 1 h session, SAMPLE-3 a 2 h session.
const chainLinks: M[] = [
  link("SAMPLE-2", "s2", start + day, start + day + hour),
  link("SAMPLE-3", "s3", start + 2 * day, start + 2 * day + 2 * hour),
];
const chainRoots = ["SAMPLE-2", "SAMPLE-3"];
const chainDetail =
  "2 issues in the read model have parents that cannot be followed to a top-level issue, because the snapshot of an issue among them names one of its own descendants as its ancestor. Their ancestors are unknown.";
// In truth SAMPLE-3 is under SAMPLE-2, so SAMPLE-2's tree holds 2 issues, 2 sessions and 3 h, and
// SAMPLE-3's holds 1, 1 and 2 h.
const chainTruth = {
  "SAMPLE-2": { issues: 2, sessions: 2, hours: 3 },
  "SAMPLE-3": { issues: 1, sessions: 1, hours: 2 },
};

// The steps of each shape, the steps after which the walk places SAMPLE-3 under SAMPLE-2 as
// `chainTruth` says, and the issue-snapshot receipt there.
const newestShapes: {
  name: string;
  steps: IssueRecord[][];
  placed: number[];
  snapshots: string;
}[] = [
  {
    // SAMPLE-2's parent HIDDEN-1 is not in the read model, and its snapshot names HIDDEN-1 under
    // SAMPLE-3. HIDDEN-1 then moves away, which no read shows, and SAMPLE-3 moves under SAMPLE-2.
    // SAMPLE-3's snapshot is the newest that names HIDDEN-1, and it places HIDDEN-1 under
    // HIDDEN-9. The last read holds no new record.
    name: "a parent outside the read model, over refreshes",
    steps: [
      [issue("SAMPLE-3", [], 1), issue("SAMPLE-2", ["HIDDEN-1", "SAMPLE-3"], 2)],
      [issue("SAMPLE-3", ["SAMPLE-2", "HIDDEN-1", "HIDDEN-9"], 110)],
      [],
    ],
    placed: [1, 2],
    snapshots: "complete",
  },
  {
    name: "a parent outside the read model, in one read",
    steps: [
      [
        issue("SAMPLE-2", ["HIDDEN-1", "SAMPLE-3"], 2),
        issue("SAMPLE-3", ["SAMPLE-2", "HIDDEN-1", "HIDDEN-9"], 110),
      ],
    ],
    placed: [0],
    snapshots: "complete",
  },
  {
    // SAMPLE-9 is in the read model with no snapshot. SAMPLE-3's snapshot is the newest that names
    // it, last, so SAMPLE-9 is a top-level issue.
    name: "a parent with no snapshot",
    steps: [
      [
        issue("SAMPLE-3", [], 1),
        issue("SAMPLE-9", null, 1),
        issue("SAMPLE-2", ["SAMPLE-9", "SAMPLE-3"], 2),
      ],
      [issue("SAMPLE-3", ["SAMPLE-2", "SAMPLE-9"], 110)],
    ],
    placed: [1],
    snapshots: "partial",
  },
];

test.each(newestShapes)(
  "an issue whose parent has no snapshot is placed by the newest snapshot that names that parent: $name",
  async ({ steps, placed, snapshots }) => {
    const model = openModel(":memory:", migrations);
    let step = 0;
    const input = sources(() => steps[step] ?? [], chainLinks);
    try {
      for (const [i, cut] of cuts.slice(0, steps.length).entries()) {
        step = i;
        await model.refresh(input, cut, new AbortController().signal, refresh());
        if (!placed.includes(i)) continue;
        const read = await readAll(model, cut, chainRoots);
        expect([i, read.walk, read["walkGap:project"], read["walkGap:all"]]).toEqual([
          i,
          { state: "complete", detail: null },
          null,
          null,
        ]);
        for (const [root, truth] of Object.entries(chainTruth)) {
          const figures = read[root] as {
            totals: { issues: number; sessions: number; timeByState: Record<string, number> };
            snapshots: { state: string; detail: string | null };
          };
          const treeHours = (read.treeHours as Record<string, number>)[root] ?? 0;
          expect([
            i,
            root,
            figures.snapshots.state,
            figures.totals.issues,
            figures.totals.sessions,
            total(figures.totals.timeByState),
            treeHours,
          ]).toEqual([
            i,
            root,
            snapshots,
            truth.issues,
            truth.sessions,
            truth.hours * hour,
            truth.hours * hour,
          ]);
        }
      }
    } finally {
      model.close();
    }
  }
);

test.each<{ name: string; steps: IssueRecord[][]; looped: number[] }>([
  {
    // SAMPLE-2's parent HIDDEN-1 is not in the read model, and its snapshot names HIDDEN-1 under
    // SAMPLE-3. SAMPLE-3 then moves under HIDDEN-2, and its snapshot names HIDDEN-2 under
    // SAMPLE-2: a loop that no record resolves, since a move that no read shows broke it. The
    // last read holds no new record.
    name: "a parent outside the read model, over refreshes",
    steps: [
      [issue("SAMPLE-3", [], 1), issue("SAMPLE-2", ["HIDDEN-1", "SAMPLE-3"], 2)],
      [issue("SAMPLE-3", ["HIDDEN-2", "SAMPLE-2"], 110)],
      [],
    ],
    looped: [1, 2],
  },
  {
    name: "a parent outside the read model, in one read",
    steps: [
      [
        issue("SAMPLE-2", ["HIDDEN-1", "SAMPLE-3"], 2),
        issue("SAMPLE-3", ["HIDDEN-2", "SAMPLE-2"], 110),
      ],
    ],
    looped: [0],
  },
  {
    // SAMPLE-9 is in the read model with no snapshot; SAMPLE-2's snapshot names it under SAMPLE-3.
    name: "a parent with no snapshot",
    steps: [
      [
        issue("SAMPLE-3", [], 1),
        issue("SAMPLE-9", null, 1),
        issue("SAMPLE-2", ["SAMPLE-9", "SAMPLE-3"], 2),
      ],
      [issue("SAMPLE-3", ["HIDDEN-2", "SAMPLE-2"], 110)],
    ],
    looped: [1],
  },
])("a loop through kept chains counts no issue twice: $name", async ({ steps, looped }) => {
  const model = openModel(":memory:", migrations);
  let step = 0;
  const input = sources(() => steps[step] ?? [], chainLinks);
  try {
    for (const [i, cut] of cuts.slice(0, steps.length).entries()) {
      step = i;
      await model.refresh(input, cut, new AbortController().signal, refresh());
      if (!looped.includes(i)) continue;
      const read = await readAll(model, cut, chainRoots);
      // While the chain loops, no issue on it keeps an ancestor link, and the walk's receipt
      // says why, also after a refresh that reads no new record.
      expect([i, read.ancestors]).toEqual([i, []]);
      expect([i, read.walk]).toEqual([i, { state: "partial", detail: chainDetail }]);
      expect([i, read["walkGap:project"], read["walkGap:all"]]).toEqual([
        i,
        chainDetail,
        chainDetail,
      ]);
      for (const [root, truth] of Object.entries(chainTruth)) {
        const figures = read[root] as {
          totals: { issues: number; sessions: number; timeByState: Record<string, number> };
          snapshots: { state: string; detail: string | null };
        };
        expect([i, root, figures.snapshots.state]).toEqual([i, root, "partial"]);
        expect(figures.snapshots.detail).toContain(chainDetail);
        // Each figure is a lower bound: the root alone, never an issue counted twice.
        expect([i, root, figures.totals.issues, figures.totals.sessions]).toEqual([i, root, 1, 1]);
        expect(figures.totals.issues).toBeLessThanOrEqual(truth.issues);
        expect(total(figures.totals.timeByState)).toBeLessThanOrEqual(truth.hours * hour);
        const treeHours = (read.treeHours as Record<string, number>)[root] ?? 0;
        expect([i, root, treeHours <= truth.hours * hour]).toEqual([i, root, true]);
      }
    }
  } finally {
    model.close();
  }
});

// SAMPLE-1 holds a 1 h session, SAMPLE-2 a 2 h session, SAMPLE-3 a 4 h session and SAMPLE-4 an
// 8 h session.
const keptLinks: M[] = [
  link("SAMPLE-1", "k1", start + day, start + day + hour),
  link("SAMPLE-2", "k2", start + 2 * day, start + 2 * day + 2 * hour),
  link("SAMPLE-3", "k3", start + 3 * day, start + 3 * day + 4 * hour),
  link("SAMPLE-4", "k4", start + 4 * day, start + 4 * day + 8 * hour),
];
const keptRoots = ["SAMPLE-1", "SAMPLE-2", "SAMPLE-3"];
const ownHours: Record<string, number> = { "SAMPLE-1": 1, "SAMPLE-2": 2, "SAMPLE-3": 4 };
const threeDetail =
  "3 issues in the read model have parents that cannot be followed to a top-level issue, because the snapshot of an issue among them names one of its own descendants as its ancestor. Their ancestors are unknown.";
// The issues, sessions and hours of each root's tree, as the records read so far place them.
type Trees = Record<string, [issues: number, sessions: number, hours: number]>;
// The parents of SAMPLE-1, SAMPLE-2 and SAMPLE-3 are outside the read model, so each keeps its
// own snapshot's chain.
const chained: Trees = { "SAMPLE-1": [1, 1, 1], "SAMPLE-2": [2, 2, 3], "SAMPLE-3": [1, 1, 4] };
const underOne: Trees = { "SAMPLE-1": [3, 3, 7], "SAMPLE-2": [1, 1, 2], "SAMPLE-3": [2, 2, 6] };

test.each<{ name: string; steps: IssueRecord[][]; trees: (Trees | "looped")[]; roots?: string[] }>([
  {
    // Each chain is true when it is written; the moves of HIDDEN-1, -2 and -3 are not read. The
    // newest snapshot that names each HIDDEN issue places it under the next issue on its chain:
    // SAMPLE-1 < HIDDEN-1 < SAMPLE-2 < HIDDEN-2 < SAMPLE-3 < HIDDEN-3 < SAMPLE-1, a loop that no
    // record resolves. A newer snapshot of SAMPLE-1 that names HIDDEN-1 alone ends it: HIDDEN-1 >
    // SAMPLE-1 > SAMPLE-3 > SAMPLE-2.
    name: "three kept chains that loop, over refreshes",
    steps: [
      [
        issue("SAMPLE-1", ["HIDDEN-1", "SAMPLE-2"], 2),
        issue("SAMPLE-2", [], 1),
        issue("SAMPLE-3", [], 3),
      ],
      [
        issue("SAMPLE-2", ["HIDDEN-2", "SAMPLE-3"], 110),
        issue("SAMPLE-3", ["HIDDEN-3", "SAMPLE-1"], 120),
      ],
      [],
      [issue("SAMPLE-1", ["HIDDEN-1"], 130)],
    ],
    trees: [chained, "looped", "looped", underOne],
  },
  {
    name: "three kept chains that loop, in one read",
    steps: [
      [
        issue("SAMPLE-1", ["HIDDEN-1", "SAMPLE-2"], 2),
        issue("SAMPLE-2", ["HIDDEN-2", "SAMPLE-3"], 110),
        issue("SAMPLE-3", ["HIDDEN-3", "SAMPLE-1"], 120),
      ],
    ],
    trees: ["looped"],
  },
  {
    // As above, but SAMPLE-3's snapshot also names HIDDEN-1, last. It is the newest snapshot that
    // names HIDDEN-1, so HIDDEN-1 is a top-level issue and no chain loops: HIDDEN-1 > SAMPLE-1 >
    // HIDDEN-3 > SAMPLE-3 > HIDDEN-2 > SAMPLE-2, from the read that holds it on.
    name: "three kept chains that the newest snapshot places, over refreshes",
    steps: [
      [
        issue("SAMPLE-1", ["HIDDEN-1", "SAMPLE-2"], 2),
        issue("SAMPLE-2", [], 1),
        issue("SAMPLE-3", [], 3),
      ],
      [
        issue("SAMPLE-2", ["HIDDEN-2", "SAMPLE-3"], 110),
        issue("SAMPLE-3", ["HIDDEN-3", "SAMPLE-1", "HIDDEN-1"], 120),
      ],
      [],
    ],
    trees: [chained, underOne, underOne],
  },
  {
    name: "three kept chains that the newest snapshot places, in one read",
    steps: [
      [
        issue("SAMPLE-1", ["HIDDEN-1", "SAMPLE-2"], 2),
        issue("SAMPLE-2", ["HIDDEN-2", "SAMPLE-3"], 110),
        issue("SAMPLE-3", ["HIDDEN-3", "SAMPLE-1", "HIDDEN-1"], 120),
      ],
    ],
    trees: [underOne],
  },
  {
    // No loop, and every record is true: SAMPLE-2 < HIDDEN-2 < SAMPLE-3, and then SAMPLE-3 moves
    // under SAMPLE-1, so SAMPLE-2 is under SAMPLE-1 too.
    name: "a kept chain through an issue that moves",
    steps: [
      [
        issue("SAMPLE-1", [], 1),
        issue("SAMPLE-3", [], 2),
        issue("SAMPLE-2", ["HIDDEN-2", "SAMPLE-3"], 3),
      ],
      [issue("SAMPLE-3", ["SAMPLE-1"], 110)],
    ],
    trees: [{ "SAMPLE-1": [1, 1, 1], "SAMPLE-2": [1, 1, 2], "SAMPLE-3": [2, 2, 6] }, underOne],
  },
  {
    // No loop, and every record is true: SAMPLE-2 < HIDDEN-2 < SAMPLE-3 < SAMPLE-1, and then
    // SAMPLE-3 moves under SAMPLE-4. SAMPLE-2's chain still names SAMPLE-1 past SAMPLE-3, but
    // SAMPLE-3 takes its parent from its own snapshot, so SAMPLE-2 is under SAMPLE-4 alone, also
    // over a refresh that reads no new record.
    name: "a kept chain past an issue that moves",
    steps: [
      [
        issue("SAMPLE-1", [], 1),
        issue("SAMPLE-4", [], 4),
        issue("SAMPLE-3", ["SAMPLE-1"], 3),
        issue("SAMPLE-2", ["HIDDEN-2", "SAMPLE-3", "SAMPLE-1"], 2),
      ],
      [issue("SAMPLE-3", ["SAMPLE-4"], 110)],
      [],
    ],
    trees: [
      {
        "SAMPLE-1": [3, 3, 7],
        "SAMPLE-2": [1, 1, 2],
        "SAMPLE-3": [2, 2, 6],
        "SAMPLE-4": [1, 1, 8],
      },
      {
        "SAMPLE-1": [1, 1, 1],
        "SAMPLE-2": [1, 1, 2],
        "SAMPLE-3": [2, 2, 6],
        "SAMPLE-4": [3, 3, 14],
      },
      {
        "SAMPLE-1": [1, 1, 1],
        "SAMPLE-2": [1, 1, 2],
        "SAMPLE-3": [2, 2, 6],
        "SAMPLE-4": [3, 3, 14],
      },
    ],
    roots: [...keptRoots, "SAMPLE-4"],
  },
])(
  "an issue outside the read model takes its parent from the newest snapshot that names it: $name",
  async ({ steps, trees, roots = keptRoots }) => {
    const model = openModel(":memory:", migrations);
    let step = 0;
    const links = keptLinks.filter(({ issueKey }) => roots.includes(issueKey));
    const input = sources(() => steps[step] ?? [], links);
    const cut = (i: number) => ({
      from: start + (i * hour) / 2,
      to: end + (i * hour) / 2,
      observedAt: end + (i * hour) / 2 + 1_000,
    });
    try {
      for (step = 0; step < steps.length; step++) {
        await model.refresh(input, cut(step), new AbortController().signal, refresh());
        const read = await readAll(model, cut(step), roots);
        const expected = trees[step];
        if (expected === undefined) throw new Error(`No expected trees for step ${step}`);
        for (const root of roots) {
          const figures = read[root] as {
            totals: { issues: number; sessions: number; timeByState: Record<string, number> };
            snapshots: { state: string; detail: string | null };
          };
          const treeHours = (read.treeHours as Record<string, number>)[root] ?? 0;
          const shown = [
            figures.totals.issues,
            figures.totals.sessions,
            total(figures.totals.timeByState) / hour,
          ];
          // While the chains loop, each root counts itself alone, with the walk's reason, and so
          // do its tree hours.
          const own = ownHours[root] ?? -1;
          const [issues, sessions, hours] =
            expected === "looped" ? [1, 1, own] : (expected[root] ?? [-1, -1, -1]);
          expect([step, root, figures.snapshots.state, shown, treeHours / hour]).toEqual([
            step,
            root,
            expected === "looped" ? "partial" : "complete",
            [issues, sessions, hours],
            hours,
          ]);
          if (expected === "looped") expect(figures.snapshots.detail).toContain(threeDetail);
        }
        expect([step, (read.ancestors as string[]).length === 0, read.walk]).toEqual(
          expected === "looped"
            ? [step, true, { state: "partial", detail: threeDetail }]
            : [step, false, { state: "complete", detail: null }]
        );
        expect([step, read["walkGap:project"], read["walkGap:all"]]).toEqual(
          expected === "looped" ? [step, threeDetail, threeDetail] : [step, null, null]
        );
      }
    } finally {
      model.close();
    }
  }
);

const noStore: StoreReader = () => {
  throw new Error("Unexpected store read");
};

/** Ask's answer to `question`, read from the model alone. */
async function ask(model: Model, selection: Selection, question: string, to: number) {
  const sources = createSources({}, noStore);
  const { parsed, focus } = withPrior(parseQuestion(question, new Set(["SAMPLE"]), to), undefined);
  const traces: StoreTrace[] = [];
  return createQuery({
    complete: async () => {
      throw new Error("Unexpected model call");
    },
    reader: readModel,
  })({
    deps: { model, sources, store: noStore, dispatchOrigin: "https://dispatch.example.test" },
    input: { question, mode: undefined },
    parsed,
    selection,
    focus,
    prior: undefined,
    store: noStore,
    sources,
    traces,
    signal: new AbortController().signal,
    onReading: () => undefined,
  });
}

test.each<{
  name: string;
  steps: IssueRecord[][];
  named: string;
  looped: number[];
  detail: string;
}>([
  {
    name: "a loop of parents",
    steps: [
      [
        issue("SAMPLE-4", [], 1),
        issue("SAMPLE-5", ["SAMPLE-4"], 2),
        issue("SAMPLE-6", ["SAMPLE-5", "SAMPLE-4"], 3),
      ],
      [issue("SAMPLE-5", ["SAMPLE-6", "SAMPLE-4"], 110)],
      [issue("SAMPLE-6", ["SAMPLE-4"], 105)],
    ],
    named: "SAMPLE-6",
    looped: [1],
    detail: "never reach a top-level issue",
  },
  {
    // The newest snapshot that names HIDDEN-1 places it under SAMPLE-3, and the one that names
    // HIDDEN-2 places it under SAMPLE-2: a loop that no record resolves.
    name: "a looping kept chain",
    steps: [
      [
        issue("SAMPLE-2", ["HIDDEN-1", "SAMPLE-3"], 2),
        issue("SAMPLE-3", ["HIDDEN-2", "SAMPLE-2"], 110),
      ],
    ],
    named: "SAMPLE-3",
    looped: [0],
    detail: chainDetail,
  },
  {
    name: "a loop through three kept chains",
    steps: [
      [
        issue("SAMPLE-1", ["HIDDEN-1", "SAMPLE-2"], 2),
        issue("SAMPLE-2", ["HIDDEN-2", "SAMPLE-3"], 110),
        issue("SAMPLE-3", ["HIDDEN-3", "SAMPLE-1"], 120),
      ],
    ],
    named: "SAMPLE-2",
    looped: [0],
    detail: "3 issues in the read model have parents that cannot be followed",
  },
])(
  "Ask's answer about an issue in a project takes the walk's reason: $name",
  async ({ steps, named, looped, detail }) => {
    const model = openModel(":memory:", migrations);
    let step = 0;
    const input = sources(() => steps[step] ?? [], []);
    try {
      for (const [i, cut] of cuts.slice(0, steps.length).entries()) {
        step = i;
        await model.refresh(input, cut, new AbortController().signal, refresh());
        const window = {
          from: new Date(cut.from).toISOString(),
          to: new Date(cut.to).toISOString(),
        };
        for (const scope of [
          { kind: "project" as const, project: "SAMPLE" },
          { kind: "all" as const },
        ]) {
          const answer = await ask(
            model,
            { scope, window },
            `How many issues are under ${named}?`,
            cut.to
          );
          expect(answer.focus?.named).toEqual([named]);
          const snapshots = answer.receipt.coverage.find(
            ({ source, host }) => source === "issue snapshots" && host === null
          );
          // While the parents loop, the count of the named issue and its descendants is a lower
          // bound with the walk's reason; once the loop is gone, the receipt proves it again.
          if (looped.includes(i)) {
            expect([i, scope.kind, snapshots?.state]).toEqual([i, scope.kind, "partial"]);
            expect(snapshots?.detail).toContain(detail);
          } else expect([i, scope.kind, snapshots?.state]).toEqual([i, scope.kind, "complete"]);
          // An answer that names no issue picks its issues by project, not through the walk, so its
          // receipt keeps the project's own state even while the parents loop.
          const plain = await ask(model, { scope, window }, "How many issues are there?", cut.to);
          expect(plain.focus).toBeNull();
          const plainSnapshots = plain.receipt.coverage.find(
            ({ source, host }) => source === "issue snapshots" && host === null
          );
          expect([i, scope.kind, plainSnapshots?.state]).toEqual([i, scope.kind, "complete"]);
        }
      }
    } finally {
      model.close();
    }
  }
);
