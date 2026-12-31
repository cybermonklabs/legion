import { expect, test } from "bun:test";
import { timelineSchema, workTimeClassification } from "../../../shared/timeline";
import { createHandler } from "../../http";
import { type Model, openModel } from "../../model";
import { withSelection } from "../../selection";
import type { IssueRecord, MembershipRecord, ReadCut, Sources } from "../../sources/types";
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
const issue = (key: string, ancestors: string[], event: number): IssueRecord => ({
  key,
  project: "SAMPLE",
  title: key,
  status: "done",
  ancestors,
  order: { newest: at(event, event), snapshot: at(event, event) },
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

function sources(read: (cut: ReadCut) => IssueRecord[]): Sources {
  return {
    async *issues(cut) {
      yield* read(cut);
    },
    async *memberships() {
      yield* memberships;
    },
    async *transcriptSpans() {
      for (const { host, sessionId, startedAt, endedAt } of memberships)
        yield { host, sessionId, from: startedAt, to: endedAt - 1 };
    },
    async *activity() {
      for (const { host, sessionId, startedAt } of memberships)
        yield { host, sessionId, at: startedAt, count: 1 };
    },
    async *intervalRevisions() {
      for (const { host, sessionId } of memberships)
        yield { host, sessionId, revision: "1", certified: true };
    },
    async *intervals() {
      for (const { host, sessionId, startedAt: from, endedAt: to } of memberships) {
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

async function readAll(model: Model, cut: (typeof cuts)[number]) {
  const handle = createHandler(routes({ model, sources: sources(() => []) }));
  const window = { from: new Date(cut.from).toISOString(), to: new Date(cut.to).toISOString() };
  const out: Record<string, unknown> = {};
  for (const root of ["SAMPLE-4", "SAMPLE-5", "SAMPLE-6"]) {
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
    (read) =>
      Object.fromEntries(
        readIssueHours(model.db, read, ["SAMPLE-4", "SAMPLE-5", "SAMPLE-6"], cut.from, cut.to) ?? []
      )
  );
  out.ancestors = model.db
    .query<{ a: string; i: string }, []>(
      "SELECT ancestor AS a, issue_key AS i FROM issue_ancestors ORDER BY i, a"
    )
    .all()
    .map(({ a, i }) => `${i} < ${a}`);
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
