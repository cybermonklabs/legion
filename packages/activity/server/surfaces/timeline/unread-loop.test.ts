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

test.each<{ name: string; steps: IssueRecord[][]; looped: number[] }>([
  {
    // SAMPLE-2's parent HIDDEN-1 is not in the read model, and its snapshot names HIDDEN-1 under
    // SAMPLE-3. HIDDEN-1 then moves away, which no read shows, and SAMPLE-3 moves under SAMPLE-2.
    // The last read holds no new record.
    name: "a parent outside the read model, over refreshes",
    steps: [
      [issue("SAMPLE-3", [], 1), issue("SAMPLE-2", ["HIDDEN-1", "SAMPLE-3"], 2)],
      [issue("SAMPLE-3", ["SAMPLE-2", "HIDDEN-1", "HIDDEN-9"], 110)],
      [],
    ],
    looped: [1, 2],
  },
  {
    name: "a parent outside the read model, in one read",
    steps: [
      [
        issue("SAMPLE-2", ["HIDDEN-1", "SAMPLE-3"], 2),
        issue("SAMPLE-3", ["SAMPLE-2", "HIDDEN-1", "HIDDEN-9"], 110),
      ],
    ],
    looped: [0],
  },
  {
    // SAMPLE-9 is in the read model with no snapshot, so SAMPLE-2 keeps its own snapshot's chain.
    name: "a parent with no snapshot",
    steps: [
      [
        issue("SAMPLE-3", [], 1),
        issue("SAMPLE-9", null, 1),
        issue("SAMPLE-2", ["SAMPLE-9", "SAMPLE-3"], 2),
      ],
      [issue("SAMPLE-3", ["SAMPLE-2", "SAMPLE-9"], 110)],
    ],
    looped: [1],
  },
])(
  "a kept chain that names an issue's own descendant counts no issue twice: $name",
  async ({ steps, looped }) => {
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
          expect([i, root, figures.totals.issues, figures.totals.sessions]).toEqual([
            i,
            root,
            1,
            1,
          ]);
          expect(figures.totals.issues).toBeLessThanOrEqual(truth.issues);
          expect(total(figures.totals.timeByState)).toBeLessThanOrEqual(truth.hours * hour);
          const treeHours = (read.treeHours as Record<string, number>)[root] ?? 0;
          expect([i, root, treeHours <= truth.hours * hour]).toEqual([i, root, true]);
        }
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
    name: "a looping kept chain",
    steps: [
      [
        issue("SAMPLE-2", ["HIDDEN-1", "SAMPLE-3"], 2),
        issue("SAMPLE-3", ["SAMPLE-2", "HIDDEN-1", "HIDDEN-9"], 110),
      ],
    ],
    named: "SAMPLE-3",
    looped: [0],
    detail: chainDetail,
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
