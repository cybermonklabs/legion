import { expect, test } from "bun:test";
import type { Selection } from "../../../shared/contract";
import { timelineSchema, workTimeClassification } from "../../../shared/timeline";
import { createHandler } from "../../http";
import { type Model, openModel } from "../../model";
import { unknownPlacesDetail, unplacedIssuesDetail } from "../../model/issue-tree";
import { withSelection } from "../../selection";
import { createSources } from "../../sources";
import { dispatchAncestorCap } from "../../sources/queries";
import type { StoreReader } from "../../sources/store";
import type {
  IssueParentRecord,
  IssueRecord,
  MembershipRecord,
  ReadCut,
  Sources,
} from "../../sources/types";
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
    async coverage(cut) {
      return [
        // The store proves which sessions belong to each issue through the cut, as the Timeline's
        // session and time figures need (`membershipProved`).
        {
          source: "memberships",
          host: null,
          through: cut.to,
          state: "complete" as const,
          detail: null,
        },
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

test("a move read before the move of the issue it moves under counts each issue once, as the newest chain places it", async () => {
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
          // SAMPLE-6; this read holds only SAMPLE-5's move, whose chain names SAMPLE-6 under
          // SAMPLE-4, newer than SAMPLE-6's own snapshot.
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
    const [, moved, read] = results as Awaited<ReturnType<typeof readAll>>[];
    if (!moved || !read) throw new Error("three reads");
    const root = (r: typeof moved) =>
      r["SAMPLE-5"] as {
        totals: {
          issues: number | null;
          sessions: number | null;
          timeByState: Record<string, number>;
        };
        snapshots: { state: string; detail: string | null };
      };
    // Before SAMPLE-6's own move is read, and after, the figures are the truth and complete.
    for (const [name, r] of [
      ["moved", moved],
      ["read", read],
    ] as const) {
      expect([name, r.ancestors]).toEqual([
        name,
        ["SAMPLE-5 < SAMPLE-4", "SAMPLE-5 < SAMPLE-6", "SAMPLE-6 < SAMPLE-4"],
      ]);
      expect([name, root(r).snapshots]).toEqual([name, { state: "complete", detail: null }]);
      expect([name, root(r).totals]).toEqual([
        name,
        { issues: 1, sessions: 1, timeByState: { model: 2 * hour } },
      ]);
      expect([name, r.treeHours]).toEqual([
        name,
        { "SAMPLE-4": 3 * hour, "SAMPLE-5": 2 * hour, "SAMPLE-6": 3 * hour },
      ]);
      expect([name, r["walkGap:project"], r["walkGap:all"], r["walkGap:experiments"]]).toEqual([
        name,
        null,
        null,
        null,
      ]);
    }
  } finally {
    model.close();
  }
});

// The records of the test above, with Dispatch's access check (`issueTree`) read at the first two
// cuts. SAMPLE-5's move under SAMPLE-6 is read, but its move back under SAMPLE-4 is not: the store
// wrote that event late. While a refresh reads the check, the checked parents alone place each
// issue, not the newest chain. A later refresh without the check reads every issue again, as the
// store gives a full read, and the newest chain places each issue again.
test("while a refresh reads the access check, its parents place each issue, not the newest chain, and a later refresh without it takes the newest chain again", async () => {
  const model = openModel(":memory:", migrations);
  let step = 0;
  const snapshots = storeSources(
    [
      [
        issue("SAMPLE-4", [], 1),
        issue("SAMPLE-5", ["SAMPLE-4"], 2),
        issue("SAMPLE-6", ["SAMPLE-5", "SAMPLE-4"], 3),
      ],
      [issue("SAMPLE-5", ["SAMPLE-6", "SAMPLE-4"], 110)],
      [],
    ],
    () => step,
    memberships
  );
  // Each issue's parent in Dispatch at the first and second cuts.
  const checked: Record<string, string | null>[] = [
    { "SAMPLE-4": null, "SAMPLE-5": "SAMPLE-4", "SAMPLE-6": "SAMPLE-5" },
    { "SAMPLE-4": null, "SAMPLE-5": "SAMPLE-4", "SAMPLE-6": "SAMPLE-4" },
  ];
  const withCheck: Sources = {
    ...snapshots,
    issueTree: async ({ to, observedAt }) => ({
      state: "complete",
      checkpoint: { to, observedAt, cursor: to, visibilityEpoch: "fixture" },
      base: null,
      issues: Object.entries(checked[step] ?? {}).map(([key, parent]) => ({
        key,
        project: "SAMPLE",
        title: key,
        status: "done",
        parent,
      })),
      removed: [],
    }),
  };
  const tree = (issues: number, sessions: number, hours: number) => ({
    totals: { issues, sessions, timeByState: { model: hours * hour } },
    snapshots: { state: "complete", detail: null },
  });
  // After the second cut: the check puts SAMPLE-5 and SAMPLE-6 both under SAMPLE-4. After the
  // third: the newest chain puts SAMPLE-5 under SAMPLE-6, as the test above reads the same records.
  const expected = [
    {
      name: "checked parents",
      ancestors: ["SAMPLE-5 < SAMPLE-4", "SAMPLE-6 < SAMPLE-4"],
      trees: { "SAMPLE-4": tree(3, 2, 3), "SAMPLE-5": tree(1, 1, 2), "SAMPLE-6": tree(1, 1, 1) },
    },
    {
      name: "newest chain",
      ancestors: ["SAMPLE-5 < SAMPLE-4", "SAMPLE-5 < SAMPLE-6", "SAMPLE-6 < SAMPLE-4"],
      trees: { "SAMPLE-4": tree(3, 2, 3), "SAMPLE-5": tree(1, 1, 2), "SAMPLE-6": tree(2, 2, 3) },
    },
  ];
  try {
    for (const [i, cut] of cuts.entries()) {
      step = i;
      await model.refresh(
        i < 2 ? withCheck : snapshots,
        cut,
        new AbortController().signal,
        refresh()
      );
      const want = expected[i - 1];
      if (want === undefined) continue;
      const { name, ancestors, trees } = want;
      const read = await readAll(model, cut);
      expect([name, read.ancestors]).toEqual([name, ancestors]);
      expect([name, read["SAMPLE-4"], read["SAMPLE-5"], read["SAMPLE-6"]]).toEqual([
        name,
        trees["SAMPLE-4"],
        trees["SAMPLE-5"],
        trees["SAMPLE-6"],
      ]);
      expect([name, read.treeHours]).toEqual([
        name,
        Object.fromEntries(
          Object.entries(trees).map(([root, { totals }]) => [root, totals.timeByState.model])
        ),
      ]);
      expect([name, read.walk, read["walkGap:project"], read["walkGap:all"]]).toEqual([
        name,
        { state: "complete", detail: null },
        null,
        null,
      ]);
    }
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
const chainDetail = unplacedIssuesDetail(2);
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
  // SAMPLE-2's parent HIDDEN-1 is not in the read model, and its snapshot names HIDDEN-1 under
  // SAMPLE-3. SAMPLE-3 then moves under HIDDEN-2, and its snapshot names HIDDEN-2 under SAMPLE-2.
  // With the older chain, the parents would loop; SAMPLE-3's snapshot is the newest that names
  // SAMPLE-2, last, so SAMPLE-2 is a top-level issue and SAMPLE-3 is under it.
  {
    name: "an older chain that would close a loop through a parent outside the read model, over refreshes",
    steps: [
      [issue("SAMPLE-3", [], 1), issue("SAMPLE-2", ["HIDDEN-1", "SAMPLE-3"], 2)],
      [issue("SAMPLE-3", ["HIDDEN-2", "SAMPLE-2"], 110)],
      [],
    ],
    placed: [1, 2],
    snapshots: "complete",
  },
  {
    name: "an older chain that would close a loop through a parent outside the read model, in one read",
    steps: [
      [
        issue("SAMPLE-2", ["HIDDEN-1", "SAMPLE-3"], 2),
        issue("SAMPLE-3", ["HIDDEN-2", "SAMPLE-2"], 110),
      ],
    ],
    placed: [0],
    snapshots: "complete",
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
const threeDetail = unplacedIssuesDetail(3);
// The issues, sessions and hours of each root's tree, as the records read so far place them.
type Trees = Record<string, [issues: number, sessions: number, hours: number]>;
// The parents of SAMPLE-1, SAMPLE-2 and SAMPLE-3 are outside the read model, so each keeps its
// own snapshot's chain.
const chained: Trees = { "SAMPLE-1": [1, 1, 1], "SAMPLE-2": [2, 2, 3], "SAMPLE-3": [1, 1, 4] };
const underOne: Trees = { "SAMPLE-1": [3, 3, 7], "SAMPLE-2": [1, 1, 2], "SAMPLE-3": [2, 2, 6] };
// SAMPLE-3's chain round a loop of parents, as Dispatch follows it: it repeats the loop's issues.
const threeLoop = [
  "HIDDEN-3",
  "SAMPLE-1",
  "HIDDEN-1",
  "SAMPLE-2",
  "HIDDEN-2",
  "SAMPLE-3",
  "HIDDEN-3",
];

test.each<{ name: string; steps: IssueRecord[][]; trees: (Trees | "looped")[]; roots?: string[] }>([
  {
    // The moves of HIDDEN-1, -2 and -3 are not read. SAMPLE-3's snapshot records the loop
    // SAMPLE-3 < HIDDEN-3 < SAMPLE-1 < HIDDEN-1 < SAMPLE-2 < HIDDEN-2 < SAMPLE-3, and it is the
    // newest snapshot that names each issue on it. A newer snapshot of SAMPLE-1 that names
    // HIDDEN-1 alone ends the loop: HIDDEN-1 > SAMPLE-1 > HIDDEN-3 > SAMPLE-3 > HIDDEN-2 > SAMPLE-2.
    name: "three kept chains that loop, over refreshes",
    steps: [
      [
        issue("SAMPLE-1", ["HIDDEN-1", "SAMPLE-2"], 2),
        issue("SAMPLE-2", [], 1),
        issue("SAMPLE-3", [], 3),
      ],
      [issue("SAMPLE-2", ["HIDDEN-2", "SAMPLE-3"], 110), issue("SAMPLE-3", threeLoop, 120)],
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
        issue("SAMPLE-3", threeLoop, 120),
      ],
    ],
    trees: ["looped"],
  },
  {
    // No chain repeats an issue. By their own snapshots the issues would loop, SAMPLE-1 <
    // HIDDEN-1 < SAMPLE-2 < HIDDEN-2 < SAMPLE-3 < HIDDEN-3 < SAMPLE-1, but SAMPLE-3's snapshot is
    // the newest that names SAMPLE-1, last, so SAMPLE-1 is a top-level issue: SAMPLE-1 > HIDDEN-3
    // > SAMPLE-3 > HIDDEN-2 > SAMPLE-2 > HIDDEN-1.
    name: "three kept chains that name each other, over refreshes",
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
    ],
    trees: [chained, underOne, underOne],
  },
  {
    name: "three kept chains that name each other, in one read",
    steps: [
      [
        issue("SAMPLE-1", ["HIDDEN-1", "SAMPLE-2"], 2),
        issue("SAMPLE-2", ["HIDDEN-2", "SAMPLE-3"], 110),
        issue("SAMPLE-3", ["HIDDEN-3", "SAMPLE-1"], 120),
      ],
    ],
    trees: [underOne],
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
    // SAMPLE-5's snapshot records a loop with SAMPLE-6, which SAMPLE-6's newer move ends.
    name: "a loop of parents",
    steps: [
      [
        issue("SAMPLE-4", [], 1),
        issue("SAMPLE-5", ["SAMPLE-4"], 2),
        issue("SAMPLE-6", ["SAMPLE-5", "SAMPLE-4"], 3),
      ],
      [issue("SAMPLE-5", ["SAMPLE-6", "SAMPLE-5", "SAMPLE-6"], 110)],
      [issue("SAMPLE-6", ["SAMPLE-4"], 120)],
    ],
    named: "SAMPLE-6",
    looped: [1],
    detail: unplacedIssuesDetail(2),
  },
  {
    // SAMPLE-3's snapshot records the loop SAMPLE-3 < HIDDEN-2 < SAMPLE-2 < HIDDEN-1 < SAMPLE-3.
    name: "a looping kept chain",
    steps: [
      [
        issue("SAMPLE-2", ["HIDDEN-1", "SAMPLE-3"], 2),
        issue("SAMPLE-3", ["HIDDEN-2", "SAMPLE-2", "HIDDEN-1", "SAMPLE-3", "HIDDEN-2"], 110),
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
        issue("SAMPLE-3", threeLoop, 120),
      ],
    ],
    named: "SAMPLE-2",
    looped: [0],
    detail: threeDetail,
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

/**
 * A snapshot as the store holds it. `listed: false` marks an older snapshot that names its issue's
 * parent and no ancestor list; `issues` reads that parent as its one ancestor.
 */
type Snapshot = IssueRecord & { listed?: false };
const oldIssue = (key: string, parent: string, event: number): Snapshot => ({
  ...issue(key, [parent], event),
  listed: false,
});

/**
 * What the store's `issueParents` read gives: each named issue's parent by the newest snapshot
 * naming it, and the newest snapshot that says that parent.
 */
function storeParents(snapshots: readonly Snapshot[]): IssueParentRecord[] {
  const newest = new Map<string, IssueParentRecord>();
  const newer = (kept: { event: string; owner: string } | null, event: string, owner: string) =>
    kept === null || kept.event < event || (kept.event === event && kept.owner <= owner);
  for (const { key: owner, ancestors, order, listed } of snapshots) {
    const event = order?.snapshot;
    if (ancestors === null || !event) continue;
    const chain = [owner, ...ancestors];
    const stops = listed === false || ancestors.length >= dispatchAncestorCap;
    for (const [place, name] of chain.entries()) {
      if (chain.indexOf(name) !== place) continue;
      const kept = newest.get(name) ?? null;
      const parentKnown = place < chain.length - 1 || !stops;
      const parent = parentKnown ? (chain[place + 1] ?? null) : null;
      const known =
        parentKnown && newer(kept?.known ?? null, event, owner)
          ? { parent, event, owner }
          : (kept?.known ?? null);
      newest.set(
        name,
        kept === null || newer(kept, event, owner)
          ? { key: name, parent, parentKnown, event, owner, known }
          : { ...kept, known }
      );
    }
  }
  return [...newest.values()];
}

/** Each issue's newest event with its newest snapshot, as a full `issues` read gives them. */
function newestRecords(records: readonly IssueRecord[]): IssueRecord[] {
  const newest = new Map<string, IssueRecord>();
  const snapshot = new Map<string, IssueRecord>();
  for (const record of records) {
    const kept = newest.get(record.key);
    if (!kept || (record.order?.newest ?? "") > (kept.order?.newest ?? ""))
      newest.set(record.key, record);
    const keptSnapshot = snapshot.get(record.key);
    if (
      record.ancestors !== null &&
      (!keptSnapshot || (record.order?.snapshot ?? "") > (keptSnapshot.order?.snapshot ?? ""))
    )
      snapshot.set(record.key, record);
  }
  return [...newest].map(([key, record]) => {
    const own = snapshot.get(key);
    return {
      ...(own ?? record),
      ancestors: own?.ancestors ?? null,
      order: { newest: record.order?.newest ?? "", snapshot: own?.order?.snapshot ?? null },
    };
  });
}

/**
 * Sources that read `steps` as the store does: a full read gives each issue's newest event and
 * snapshot among the steps so far, a read after a previous refresh gives the step's records, and
 * `issueParents` answers from every snapshot so far or from the step's.
 */
function storeSources(steps: readonly Snapshot[][], step: () => number, links: M[]): Sources {
  const fed = (cut: ReadCut) =>
    cut.previous === null ? steps.slice(0, step() + 1).flat() : (steps[step()] ?? []);
  return {
    ...sources((cut) => (cut.previous === null ? newestRecords(fed(cut)) : fed(cut)), links),
    async *issueParents(cut) {
      yield* storeParents(fed(cut));
    },
  };
}

const X = (n: number) => `SAMPLE-${n}`;
const H = (n: number) => `HIDDEN-${n}`;
const stepCut = (i: number) => ({
  from: start + i * hour,
  to: end + i * hour,
  observedAt: end + i * hour + 1_000,
});
/** One session of `hours[key]` hours on each issue. */
const hourLinks = (hours: Record<string, number>) =>
  Object.entries(hours).map(([key, h], i) => {
    const from = start + 12 * hour + i * 6 * hour;
    return link(key, `s-${key}`, from, from + h * hour);
  });
type Parents = Record<string, string | null>;
type Figures = {
  totals: { issues: number; sessions: number; timeByState: Record<string, number> };
  snapshots: { state: string; detail: string | null };
};

/** The issues in the read model on `root`'s tree by the true parents. */
function trueTree(truth: Parents, root: string): string[] {
  return Object.keys(truth).filter((key) => {
    const seen = new Set<string>();
    for (let at: string | null = key; at !== null && !seen.has(at); at = truth[at] ?? null) {
      if (at === root) return key.startsWith("SAMPLE-");
      seen.add(at);
    }
    return false;
  });
}

// S-: issues in the read model; H-: issues outside it. `truth` holds the true parent of each
// issue after the step; `reread` stands for a writer that stamps no issue parents, so the
// refresh reads every issue again.
const t19a: Parents = {
  [X(1)]: null,
  [X(2)]: null,
  [X(3)]: null,
  [H(1)]: X(1),
  [X(4)]: H(1),
  [X(5)]: X(3),
};
const t19b: Parents = { ...t19a, [H(1)]: X(2), [X(5)]: H(1) };
const t19c: Parents = { ...t19a, [H(1)]: X(2) };
const t24a: Parents = { ...t19a, [H(2)]: H(1), [X(6)]: H(2) };
const t24b: Parents = { ...t24a, [H(1)]: X(2), [X(5)]: H(1) };
const t24c: Parents = { ...t24b, [X(5)]: X(3) };
const t24d: Parents = { ...t24c, [X(6)]: X(3) };
const t4a: Parents = { [X(10)]: null, [X(20)]: null, [X(1)]: X(10), [X(2)]: X(1) };
const t4b: Parents = { ...t4a, [X(1)]: X(20) };
// HIDDEN-1 to HIDDEN-31: one ancestor fewer than Dispatch names, so a chain that names them and one
// more issue stops at that issue.
const deep31 = Array.from({ length: dispatchAncestorCap - 1 }, (_, i) => H(i + 1));
/** The parents along `chain`, nearest first: each issue under the next, and the last under none. */
const chainParents = (chain: string[]): Parents =>
  Object.fromEntries(chain.map((key, i) => [key, chain[i + 1] ?? null]));
// SAMPLE-1 moves from SAMPLE-10 to SAMPLE-20 (t30b) or to the top (t30d); SAMPLE-3 is 32 links
// under SAMPLE-1.
const t30a: Parents = { [X(10)]: null, [X(20)]: null, [X(1)]: X(10), [X(2)]: X(1), [X(3)]: null };
const t30b: Parents = { ...t30a, ...chainParents([X(3), ...deep31, X(1)]), [X(1)]: X(20) };
const t30c: Parents = { [X(10)]: null, [X(1)]: X(10), [X(2)]: X(1), [X(3)]: null };
const t30d: Parents = { ...t30c, ...chainParents([X(3), ...deep31, X(1)]) };
// SAMPLE-1 moves from SAMPLE-5 to the top, and SAMPLE-5 then moves under SAMPLE-1.
const t30e: Parents = { [X(9)]: null, [X(5)]: null, [X(1)]: X(5), [X(3)]: null };
const t30f: Parents = { [X(9)]: null, ...chainParents([X(3), ...deep31, X(1)]), [X(5)]: X(1) };
// SAMPLE-3 starts as a top-level issue, so that every issue with hours is in the read model.
const s30start = [
  issue(X(3), [], 0),
  issue(X(10), [], 1),
  issue(X(20), [], 2),
  issue(X(1), [X(10)], 3),
  issue(X(2), [X(1), X(10)], 4),
];
const s30bStart = [
  issue(X(3), [], 0),
  issue(X(10), [], 1),
  issue(X(1), [X(10)], 3),
  issue(X(2), [X(1), X(10)], 4),
];

test.each<{
  name: string;
  hours: Record<string, number>;
  steps: { read: Snapshot[]; truth: Parents; reread?: true }[];
}>([
  {
    // HIDDEN-1 moves from SAMPLE-1 to SAMPLE-2, which no read shows; SAMPLE-5's snapshot under
    // HIDDEN-1 shows it, and then SAMPLE-5 moves away. SAMPLE-4's own snapshot still names
    // HIDDEN-1 under SAMPLE-1, but SAMPLE-5's older snapshot is the newest that names HIDDEN-1.
    name: "a snapshot that showed a hidden move, after its issue moves away",
    hours: { [X(1)]: 1, [X(2)]: 2, [X(3)]: 4, [X(4)]: 8, [X(5)]: 16 },
    steps: [
      {
        read: [
          issue(X(1), [], 1),
          issue(X(2), [], 2),
          issue(X(3), [], 3),
          issue(X(4), [H(1), X(1)], 4),
          issue(X(5), [X(3)], 5),
        ],
        truth: t19a,
      },
      { read: [issue(X(5), [H(1), X(2)], 110)], truth: t19b },
      { read: [issue(X(5), [X(3)], 120)], truth: t19c },
      { read: [], truth: t19c },
      { read: [], truth: t19c, reread: true },
      { read: [], truth: t19c },
      { read: [issue(X(4), [H(1), X(2)], 130)], truth: t19c },
    ],
  },
  {
    name: "the same snapshots in one read",
    hours: { [X(1)]: 1, [X(2)]: 2, [X(3)]: 4, [X(4)]: 8, [X(5)]: 16 },
    steps: [
      {
        read: [
          issue(X(1), [], 1),
          issue(X(2), [], 2),
          issue(X(3), [], 3),
          issue(X(4), [H(1), X(1)], 4),
          issue(X(5), [X(3)], 5),
          issue(X(5), [H(1), X(2)], 110),
          issue(X(5), [X(3)], 120),
        ],
        truth: t19c,
      },
    ],
  },
  {
    // As above, and SAMPLE-6's chain names HIDDEN-1 through HIDDEN-2; refreshes that read no new
    // record and full reads come between the moves.
    name: "a hidden move shown by two issues' snapshots, over empty refreshes and full reads",
    hours: { [X(1)]: 1, [X(2)]: 2, [X(3)]: 4, [X(4)]: 8, [X(5)]: 16, [X(6)]: 32 },
    steps: [
      {
        read: [
          issue(X(1), [], 1),
          issue(X(2), [], 2),
          issue(X(3), [], 3),
          issue(X(4), [H(1), X(1)], 4),
          issue(X(6), [H(2), H(1), X(1)], 5),
          issue(X(5), [X(3)], 6),
        ],
        truth: t24a,
      },
      { read: [issue(X(5), [H(1), X(2)], 110)], truth: t24b },
      { read: [], truth: t24b },
      { read: [], truth: t24b, reread: true },
      { read: [], truth: t24b },
      { read: [issue(X(6), [H(2), H(1), X(2)], 120)], truth: t24b, reread: true },
      { read: [], truth: t24b },
      { read: [issue(X(5), [X(3)], 130)], truth: t24c },
      { read: [issue(X(6), [X(3)], 140)], truth: t24d },
      { read: [], truth: t24d },
    ],
  },
  {
    // SAMPLE-1 moves under SAMPLE-20, which no read shows until SAMPLE-2's newer chain does; the
    // move of SAMPLE-1 itself is read after.
    name: "an unread move of an issue in the read model, which a child's newer chain shows",
    hours: { [X(1)]: 1, [X(2)]: 2, [X(10)]: 4, [X(20)]: 8 },
    steps: [
      {
        read: [
          issue(X(10), [], 1),
          issue(X(20), [], 2),
          issue(X(1), [X(10)], 3),
          issue(X(2), [X(1), X(10)], 4),
        ],
        truth: t4a,
      },
      { read: [issue(X(2), [X(1), X(20)], 110)], truth: t4b },
      { read: [issue(X(1), [X(20)], 105)], truth: t4b },
      { read: [], truth: t4b, reread: true },
    ],
  },
  {
    // SAMPLE-2's newer chain shows SAMPLE-1's move, and SAMPLE-3's still newer chain stops at
    // SAMPLE-1 without its parent; SAMPLE-1's own event of the move is read after both.
    name: "a newer chain stops at an issue in the read model after a child's chain showed its move",
    hours: { [X(10)]: 4, [X(20)]: 8, [X(1)]: 1, [X(2)]: 2, [X(3)]: 16 },
    steps: [
      { read: s30start, truth: t30a },
      {
        read: [issue(X(2), [X(1), X(20)], 110), issue(X(3), [...deep31, X(1)], 115)],
        truth: t30b,
      },
      { read: [issue(X(1), [X(20)], 105)], truth: t30b },
      { read: [], truth: t30b, reread: true },
    ],
  },
  {
    // As above, with SAMPLE-1 moved to the top, as Dispatch's depth rule needs for SAMPLE-3.
    name: "a newer chain stops at an issue in the read model after a child's chain showed it at the top",
    hours: { [X(10)]: 4, [X(1)]: 1, [X(2)]: 2, [X(3)]: 16 },
    steps: [
      { read: s30bStart, truth: t30c },
      { read: [issue(X(2), [X(1)], 110), issue(X(3), [...deep31, X(1)], 115)], truth: t30d },
      { read: [issue(X(1), [], 105)], truth: t30d },
    ],
  },
  {
    // As above, and SAMPLE-1's own event of the move is never read.
    name: "a newer chain stops at an issue in the read model whose own move is never read, over an empty refresh and a full read",
    hours: { [X(10)]: 4, [X(1)]: 1, [X(2)]: 2, [X(3)]: 16 },
    steps: [
      { read: s30bStart, truth: t30c },
      { read: [issue(X(2), [X(1)], 110), issue(X(3), [...deep31, X(1)], 115)], truth: t30d },
      { read: [], truth: t30d },
      { read: [], truth: t30d, reread: true },
    ],
  },
  {
    // SAMPLE-1's own event of its move to the top is not read; SAMPLE-5, its parent before, then
    // moves under it, and SAMPLE-3's chain stops at SAMPLE-1. No chain repeats an issue.
    name: "a chain stops at an issue in the read model whose former parent moved under it",
    hours: { [X(9)]: 2, [X(5)]: 4, [X(1)]: 1, [X(3)]: 16 },
    steps: [
      {
        read: [issue(X(3), [], 0), issue(X(9), [], 1), issue(X(5), [], 2), issue(X(1), [X(5)], 3)],
        truth: t30e,
      },
      { read: [issue(X(5), [X(1)], 5), issue(X(3), [...deep31, X(1)], 6)], truth: t30f },
    ],
  },
  {
    // A control: the chain that stops at SAMPLE-1 is older than SAMPLE-2's chain that shows the move.
    name: "a chain that stops at an issue in the read model is older than a child's chain that shows its move",
    hours: { [X(10)]: 4, [X(20)]: 8, [X(1)]: 1, [X(2)]: 2, [X(3)]: 16 },
    steps: [
      { read: s30start, truth: t30a },
      {
        read: [issue(X(3), [...deep31, X(1)], 108), issue(X(2), [X(1), X(20)], 110)],
        truth: t30b,
      },
    ],
  },
])(
  "each issue takes its parent from the newest snapshot that says it, or that names it when the read model holds no snapshot of it, with complete figures: $name",
  async ({ hours, steps }) => {
    const roots = Object.keys(hours);
    const model = openModel(":memory:", migrations);
    let step = 0;
    const input = storeSources(
      steps.map(({ read }) => read),
      () => step,
      hourLinks(hours)
    );
    try {
      for (const [i, { truth, reread }] of steps.entries()) {
        step = i;
        if (reread) model.db.run("UPDATE generation SET issue_parents_generation_id = NULL");
        await model.refresh(input, stepCut(i), new AbortController().signal, refresh());
        const read = await readAll(model, stepCut(i), roots);
        // Each case states the truth for every root it reads, so no root goes unchecked.
        expect(roots.filter((key) => !(key in truth))).toEqual([]);
        for (const root of roots) {
          const tree = trueTree(truth, root);
          const sessions = tree.filter((key) => hours[key] !== undefined);
          const treeHours = sessions.reduce((sum, key) => sum + (hours[key] ?? 0), 0);
          const figures = read[root] as Figures;
          expect([
            i,
            root,
            figures.snapshots.state,
            figures.totals.issues,
            figures.totals.sessions,
            total(figures.totals.timeByState) / hour,
            ((read.treeHours as Record<string, number>)[root] ?? 0) / hour,
          ]).toEqual([i, root, "complete", tree.length, sessions.length, treeHours, treeHours]);
        }
        expect([i, read.walk, read["walkGap:project"], read["walkGap:all"]]).toEqual([
          i,
          { state: "complete", detail: null },
          null,
          null,
        ]);
      }
    } finally {
      model.close();
    }
  }
);

// HIDDEN-1 to HIDDEN-32: as many ancestors as Dispatch names on a chain.
const deep = Array.from({ length: dispatchAncestorCap }, (_, i) => H(i + 1));
const readKinds = ["the store's read of every snapshot", "the newest snapshot of each issue alone"];
const inputOf = (kind: string, steps: Snapshot[][], step: () => number, links: M[]) =>
  kind === readKinds[0]
    ? storeSources(steps, step, links)
    : sources(() => steps[step()] ?? [], links);

test.each(readKinds)(
  "a chain of as many ancestors as Dispatch names leaves its last issue's parent unknown, and the selections that may hold the issues below it say so: %s",
  async (kind) => {
    // In truth HIDDEN-32 is under SAMPLE-8, so SAMPLE-8's tree holds SAMPLE-8 and SAMPLE-1.
    const hours = { [X(8)]: 8, [X(1)]: 1 };
    const steps = [
      [issue(X(8), [], 1), issue(X(1), deep, 10)],
      // SAMPLE-1 moves under SAMPLE-8.
      [issue(X(1), [X(8)], 20)],
    ];
    const model = openModel(":memory:", migrations);
    let step = 0;
    const input = inputOf(kind, steps, () => step, hourLinks(hours));
    try {
      await model.refresh(input, stepCut(0), new AbortController().signal, refresh());
      const cut = await readAll(model, stepCut(0), [...Object.keys(hours), H(32)]);
      const top = cut[X(8)] as Figures;
      const below = cut[X(1)] as Figures;
      // SAMPLE-8's figures are a lower bound with the reason; SAMPLE-1 keeps its links up to
      // HIDDEN-32, and its own tree is complete.
      expect([top.snapshots.state, top.totals.issues, below.snapshots.state]).toEqual([
        "partial",
        1,
        "complete",
      ]);
      expect(top.snapshots.detail).toContain(unknownPlacesDetail(1));
      expect(below.totals).toEqual({ issues: 1, sessions: 1, timeByState: { model: hour } });
      // The tree of HIDDEN-32 itself holds every issue below it.
      expect([(cut[H(32)] as Figures).snapshots, (cut[H(32)] as Figures).totals.issues]).toEqual([
        { state: "complete", detail: null },
        1,
      ]);
      expect(cut.ancestors).toContain(`${X(1)} < ${H(32)}`);
      expect(cut.ancestors).not.toContain(`${X(1)} < ${X(8)}`);
      // The walk's own receipt covers loops only; a project and all projects take the reason.
      expect(cut.walk).toEqual({ state: "complete", detail: null });
      expect(cut["walkGap:project"]).toContain(unknownPlacesDetail(1));
      expect(cut["walkGap:all"]).toContain(unknownPlacesDetail(1));
      step = 1;
      await model.refresh(input, stepCut(1), new AbortController().signal, refresh());
      const moved = await readAll(model, stepCut(1), Object.keys(hours));
      expect([
        (moved[X(8)] as Figures).snapshots,
        (moved[X(8)] as Figures).totals.issues,
        moved["walkGap:project"],
        moved["walkGap:all"],
      ]).toEqual([{ state: "complete", detail: null }, 2, null, null]);
      expect(moved.ancestors).toContain(`${X(1)} < ${X(8)}`);
    } finally {
      model.close();
    }
  }
);

test("an older snapshot that names its issue's parent and no ancestor list leaves that parent's parent unknown", async () => {
  // In truth HIDDEN-1 is under SAMPLE-8.
  const hours = { [X(8)]: 8, [X(1)]: 1 };
  const steps = [[issue(X(8), [], 1), oldIssue(X(1), H(1), 10)], [issue(X(1), [H(1), X(8)], 20)]];
  const model = openModel(":memory:", migrations);
  let step = 0;
  const input = storeSources(steps, () => step, hourLinks(hours));
  try {
    await model.refresh(input, stepCut(0), new AbortController().signal, refresh());
    const old = await readAll(model, stepCut(0), Object.keys(hours));
    const top = old[X(8)] as Figures;
    expect([
      top.snapshots.state,
      top.totals.issues,
      (old[X(1)] as Figures).snapshots.state,
    ]).toEqual(["partial", 1, "complete"]);
    expect(top.snapshots.detail).toContain(unknownPlacesDetail(1));
    expect([old.walk, old["walkGap:project"]]).toEqual([
      { state: "complete", detail: null },
      expect.stringContaining(unknownPlacesDetail(1)),
    ]);
    // A newer snapshot with its chain says HIDDEN-1's parent.
    step = 1;
    await model.refresh(input, stepCut(1), new AbortController().signal, refresh());
    const listed = await readAll(model, stepCut(1), Object.keys(hours));
    expect([(listed[X(8)] as Figures).snapshots, (listed[X(8)] as Figures).totals.issues]).toEqual([
      { state: "complete", detail: null },
      2,
    ]);
  } finally {
    model.close();
  }
});

test.each(readKinds)(
  "an issue in the read model that a newer chain stops at takes the parent its own snapshot says, when that is the newest snapshot that says one: %s",
  async (kind) => {
    // SAMPLE-7's own snapshot puts it under SAMPLE-8; SAMPLE-1's newer chain stops at SAMPLE-7.
    const hours = { [X(8)]: 8, [X(7)]: 4, [X(1)]: 1 };
    const steps = [
      [
        issue(X(8), [], 1),
        issue(X(7), [X(8)], 5),
        issue(X(1), [...deep.slice(0, dispatchAncestorCap - 1), X(7)], 10),
      ],
    ];
    const model = openModel(":memory:", migrations);
    const input = inputOf(kind, steps, () => 0, hourLinks(hours));
    try {
      await model.refresh(input, stepCut(0), new AbortController().signal, refresh());
      const read = await readAll(model, stepCut(0), Object.keys(hours));
      expect([
        (read[X(8)] as Figures).snapshots,
        (read[X(8)] as Figures).totals.issues,
        read["walkGap:project"],
      ]).toEqual([{ state: "complete", detail: null }, 3, null]);
      expect(read.ancestors).toContain(`${X(1)} < ${X(8)}`);
    } finally {
      model.close();
    }
  }
);

const t38a: Parents = { [X(8)]: null, [X(9)]: null, [X(1)]: H(1), [H(1)]: X(8), [X(3)]: null };
const t38b: Parents = { ...t38a, [H(1)]: X(9), [X(3)]: H(1) };
const t38c: Parents = { [X(8)]: null, [X(1)]: H(1), [H(1)]: X(8), [X(3)]: null };
const t38d: Parents = { ...t38c, ...chainParents([X(3), ...deep.slice(1), H(1)]) };

test.each<{
  name: string;
  hours: Record<string, number>;
  steps: { read: Snapshot[]; truth: Parents; reread?: true }[];
  unsure: string[];
}>([
  {
    // SAMPLE-1's chain puts HIDDEN-1, outside the read model, under SAMPLE-8. HIDDEN-1 then moves
    // under SAMPLE-9, which no read shows, and SAMPLE-3's older-format snapshot names HIDDEN-1 as
    // its parent with no ancestor list.
    name: "a newer snapshot names the issue as its parent with no ancestor list",
    hours: { [X(8)]: 8, [X(9)]: 9, [X(1)]: 1, [X(3)]: 4 },
    steps: [
      {
        read: [
          issue(X(3), [], 0),
          issue(X(8), [], 1),
          issue(X(9), [], 2),
          issue(X(1), [H(1), X(8)], 3),
        ],
        truth: t38a,
      },
      { read: [oldIssue(X(3), H(1), 60)], truth: t38b },
      { read: [], truth: t38b, reread: true },
    ],
    unsure: [X(8), X(9)],
  },
  {
    // As above, with HIDDEN-1 moved to the top, and SAMPLE-3's chain of 32 ancestors stopping at it.
    name: "a newer chain of as many ancestors as Dispatch names stops at the issue",
    hours: { [X(8)]: 8, [X(1)]: 1, [X(3)]: 4 },
    steps: [
      { read: [issue(X(3), [], 0), issue(X(8), [], 1), issue(X(1), [H(1), X(8)], 3)], truth: t38c },
      { read: [issue(X(3), [...deep.slice(1), H(1)], 60)], truth: t38d },
      { read: [], truth: t38d, reread: true },
    ],
    unsure: [X(8)],
  },
])(
  "an issue outside the read model takes its parent from the newest snapshot that names it, even when that snapshot does not say it and an older one does: $name",
  async ({ hours, steps, unsure }) => {
    const roots = Object.keys(hours);
    const model = openModel(":memory:", migrations);
    let step = 0;
    const input = storeSources(
      steps.map(({ read }) => read),
      () => step,
      hourLinks(hours)
    );
    try {
      for (const [i, { truth, reread }] of steps.entries()) {
        step = i;
        if (reread) model.db.run("UPDATE generation SET issue_parents_generation_id = NULL");
        await model.refresh(input, stepCut(i), new AbortController().signal, refresh());
        const read = await readAll(model, stepCut(i), roots);
        // After the first step HIDDEN-1's parent is unknown, so SAMPLE-1 and SAMPLE-3 below it may
        // belong to any tree that does not hold HIDDEN-1: those trees' figures are lower bounds.
        const partial = i === 0 ? [] : unsure;
        // Each case states the truth for every root it reads, so no root goes unchecked.
        expect(roots.filter((key) => !(key in truth))).toEqual([]);
        for (const root of roots) {
          const tree = trueTree(truth, root);
          const sessions = tree.filter((key) => hours[key] !== undefined);
          const treeHours = sessions.reduce((sum, key) => sum + (hours[key] ?? 0), 0);
          const figures = read[root] as Figures;
          const shown = [
            figures.totals.issues,
            figures.totals.sessions,
            total(figures.totals.timeByState) / hour,
          ];
          if (partial.includes(root)) {
            expect([i, root, figures.snapshots.state]).toEqual([i, root, "partial"]);
            expect(figures.snapshots.detail).toContain(unknownPlacesDetail(2));
            expect(
              shown.map((n, j) => n <= ([tree.length, sessions.length, treeHours][j] ?? 0))
            ).toEqual([true, true, true]);
          } else {
            expect([i, root, figures.snapshots.state, ...shown]).toEqual([
              i,
              root,
              "complete",
              tree.length,
              sessions.length,
              treeHours,
            ]);
          }
        }
        expect([i, read["walkGap:project"]]).toEqual([
          i,
          i === 0 ? null : expect.stringContaining(unknownPlacesDetail(2)),
        ]);
      }
    } finally {
      model.close();
    }
  }
);

test("a chain that stops at an issue whose own move is not read can give a loop, and the trees that may hold its issues are partial with the reason", async () => {
  // SAMPLE-6 is under SAMPLE-7 by its own snapshot. SAMPLE-6 then moves to the top and SAMPLE-7
  // moves under it, and neither event is read. SAMPLE-5's chain of 32 ancestors names SAMPLE-7
  // under SAMPLE-6 and stops at SAMPLE-6, so SAMPLE-6 keeps the parent its own snapshot says.
  const hours = { [X(8)]: 8, [X(7)]: 4, [X(6)]: 2, [X(5)]: 1 };
  const steps = [
    [issue(X(5), [], 0), issue(X(8), [], 1), issue(X(7), [], 2), issue(X(6), [X(7)], 3)],
    [issue(X(5), [...deep.slice(0, dispatchAncestorCap - 2), X(7), X(6)], 70)],
  ];
  const model = openModel(":memory:", migrations);
  let step = 0;
  const input = storeSources(steps, () => step, hourLinks(hours));
  try {
    await model.refresh(input, stepCut(0), new AbortController().signal, refresh());
    const before = await readAll(model, stepCut(0), Object.keys(hours));
    expect([before.walk, (before[X(7)] as Figures).snapshots, before.ancestors]).toEqual([
      { state: "complete", detail: null },
      { state: "complete", detail: null },
      [`${X(6)} < ${X(7)}`],
    ]);
    step = 1;
    await model.refresh(input, stepCut(1), new AbortController().signal, refresh());
    const read = await readAll(model, stepCut(1), Object.keys(hours));
    // SAMPLE-6 and SAMPLE-7 are on the loop, and SAMPLE-5 is below it.
    expect([read.walk, read.ancestors]).toEqual([
      { state: "partial", detail: unplacedIssuesDetail(3) },
      [],
    ]);
    for (const root of [X(6), X(7)]) {
      const figures = read[root] as Figures;
      expect([root, figures.snapshots.state, figures.totals.issues]).toEqual([root, "partial", 1]);
      expect(figures.snapshots.detail).toContain(unplacedIssuesDetail(3));
    }
  } finally {
    model.close();
  }
});

test("an issue in the read model with no snapshot of its own takes its parent from the newest snapshot that names it", async () => {
  // SAMPLE-2's chain puts SAMPLE-7 under SAMPLE-8; SAMPLE-1's newer chain of 32 ancestors stops at
  // SAMPLE-7, which the read model holds with no snapshot of its own.
  const hours = { [X(8)]: 8, [X(7)]: 4, [X(2)]: 2, [X(1)]: 1 };
  const steps = [
    [
      issue(X(8), [], 1),
      issue(X(7), null, 2),
      issue(X(2), [X(7), X(8)], 3),
      issue(X(1), [...deep31, X(7)], 10),
    ],
  ];
  const model = openModel(":memory:", migrations);
  const input = storeSources(steps, () => 0, hourLinks(hours));
  try {
    await model.refresh(input, stepCut(0), new AbortController().signal, refresh());
    const read = await readAll(model, stepCut(0), Object.keys(hours));
    expect(read.ancestors).toContain(`${X(2)} < ${X(7)}`);
    expect(read.ancestors).not.toContain(`${X(2)} < ${X(8)}`);
    expect([read["walkGap:project"], read["walkGap:all"]]).toEqual([
      expect.stringContaining(unknownPlacesDetail(2)),
      expect.stringContaining(unknownPlacesDetail(2)),
    ]);
  } finally {
    model.close();
  }
});

test("a full read keeps no parent from a snapshot that it no longer reads", async () => {
  // SAMPLE-2's chain shows SAMPLE-1 under SAMPLE-20. Then the store no longer shows SAMPLE-2, and
  // a full read gives SAMPLE-1's own older snapshot, under SAMPLE-10, as the newest that says it.
  const visible = [
    [
      issue(X(10), [], 1),
      issue(X(20), [], 2),
      issue(X(1), [X(10)], 3),
      issue(X(2), [X(1), X(20)], 4),
    ],
    [issue(X(10), [], 1), issue(X(20), [], 2), issue(X(1), [X(10)], 3)],
  ];
  let step = 0;
  const input: Sources = {
    ...sources(() => newestRecords(visible[step] ?? []), hourLinks({ [X(1)]: 1 })),
    async *issueParents() {
      yield* storeParents(visible[step] ?? []);
    },
  };
  const model = openModel(":memory:", migrations);
  try {
    await model.refresh(input, stepCut(0), new AbortController().signal, refresh());
    expect((await readAll(model, stepCut(0), [X(1)])).ancestors).toContain(`${X(1)} < ${X(20)}`);
    step = 1;
    model.db.run("UPDATE generation SET issue_parents_generation_id = NULL");
    await model.refresh(input, stepCut(1), new AbortController().signal, refresh());
    const read = await readAll(model, stepCut(1), [X(1)]);
    expect(read.ancestors).toContain(`${X(1)} < ${X(10)}`);
    expect(read.ancestors).not.toContain(`${X(1)} < ${X(20)}`);
  } finally {
    model.close();
  }
});

test.each(readKinds)(
  "a chain of one ancestor fewer than Dispatch names reaches its top-level issue: %s",
  async (kind) => {
    // HIDDEN-31 is a top-level issue, and SAMPLE-1's chain names it last.
    const hours = { [X(1)]: 1 };
    const steps = [[issue(X(1), deep.slice(0, dispatchAncestorCap - 1), 10)]];
    const model = openModel(":memory:", migrations);
    const input = inputOf(kind, steps, () => 0, hourLinks(hours));
    try {
      await model.refresh(input, stepCut(0), new AbortController().signal, refresh());
      const read = await readAll(model, stepCut(0), [X(1), H(31)]);
      expect([
        (read[H(31)] as Figures).snapshots,
        (read[H(31)] as Figures).totals.issues,
        read["walkGap:project"],
        read["walkGap:all"],
      ]).toEqual([{ state: "complete", detail: null }, 1, null, null]);
      expect(read.ancestors).toContain(`${X(1)} < ${H(31)}`);
    } finally {
      model.close();
    }
  }
);
