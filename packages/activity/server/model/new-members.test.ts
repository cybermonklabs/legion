import { expect, test } from "bun:test";
import type { MembershipRecord, SessionKey, Sources } from "../sources/types";
import { heldSessionsDetail, type Model, openModel, waitingMembersDetail } from "./index";

const signal = () => new AbortController().signal;
const cut = (n: number) => ({ from: 20 * n, to: 100 + 20 * n, observedAt: 200 + 100 * n });
const [c0, c1, c2, c3] = [cut(0), cut(1), cut(2), cut(3)];
const host = "fleet";

type Link = { startedAt: number; endedAt: number | null };

/**
 * A store with one issue member (`old`), the issue members in `issue` and the experiment members
 * in `trials`, each with its link's start and end, on one host. A session in `loading` is hidden
 * from every read that needs its session row. The change read names the sessions in `changed` and
 * those in `loading`, as the store's names a session whose newest batch loads. Each read of
 * activity names the sessions it asked.
 */
function store(state: {
  issue: Map<string, Link>;
  trials?: Map<string, Link>;
  loading?: Set<string>;
  changed?: Set<string>;
}) {
  const asked: (string[] | "all")[] = [];
  const visibleAsked: string[][] = [];
  const shown = (sessionId: string) => !state.loading?.has(sessionId);
  // A session with both an issue link and an experiment membership is one session to every read.
  const members = () =>
    [...new Set(["old", ...state.issue.keys(), ...(state.trials?.keys() ?? [])])].filter(shown);
  const wanted = (cut: { sessions?: readonly SessionKey[] }, sessionId: string) =>
    !cut.sessions || cut.sessions.some((key) => key.sessionId === sessionId);
  const sources: Sources = {
    async *issues() {
      yield { key: "DEMO-1", project: "DEMO", title: null, status: null, ancestors: [] };
    },
    async *memberships() {
      const links: [string, Link][] = [["old", { startedAt: 10, endedAt: 90 }], ...state.issue];
      for (const [sessionId, link] of links)
        if (shown(sessionId))
          yield {
            issueKey: "DEMO-1",
            host,
            sessionId,
            title: null,
            role: "worker",
            ...link,
            evidence: ["title"],
          } satisfies MembershipRecord;
    },
    async *experiments(cut) {
      for (const [sessionId, link] of state.trials ?? [])
        if (wanted(cut, sessionId) && shown(sessionId))
          yield {
            experimentId: "exp-1",
            host,
            sessionId,
            title: null,
            role: "subagent",
            ...link,
            evidence: "experiment_path" as const,
          };
    },
    experimentHosts: { modern: host, legacy: null },
    async *visibleSessions(cut) {
      visibleAsked.push((cut.sessions ?? []).map(({ sessionId }) => sessionId));
      for (const key of cut.sessions ?? []) if (shown(key.sessionId)) yield key;
    },
    async *activity(cut) {
      asked.push(cut.sessions ? cut.sessions.map(({ sessionId }) => sessionId).sort() : "all");
      for (const sessionId of members())
        if (wanted(cut, sessionId))
          for (const at of [30, 60, 90, 110, 130])
            if (at >= cut.from && at < cut.to) yield { host, sessionId, at, count: 1 };
    },
    async *transcriptSpans(cut) {
      for (const sessionId of members())
        if (wanted(cut, sessionId)) yield { host, sessionId, from: 10, to: 90 };
    },
    async *intervals(cut) {
      for (const sessionId of members())
        if (wanted(cut, sessionId))
          yield {
            host,
            sessionId,
            classified: { from: 20, to: 80 },
            intervals: [{ from: 20, to: 80, state: "model", classifier: "v1", revision: "1" }],
          };
    },
    // As the store's read of every member's revisions, this answers for every member, the
    // sessions that wait to be added included.
    async *intervalRevisions(cut) {
      for (const sessionId of members())
        if (wanted(cut, sessionId)) yield { host, sessionId, revision: "1", certified: true };
    },
    async *changedSessions() {
      for (const sessionId of new Set([...(state.changed ?? []), ...(state.loading ?? [])]))
        yield { host, sessionId };
    },
    async *markers() {},
    async coverage(cut) {
      return [{ source: "transcripts", host, through: cut.to, state: "complete", detail: null }];
    },
    async transcript() {
      return [];
    },
  };
  return { sources, asked, visibleAsked };
}

function sessions(model: Model, table: string) {
  return model.db
    .query<{ id: string }, []>(`SELECT DISTINCT session_id AS id FROM ${table} ORDER BY id`)
    .all()
    .map(({ id }) => id);
}
const lines = (model: Model, source: string) =>
  model.db
    .query<{ detail: string; host: string | null; state: string }, [string]>(
      "SELECT detail, host, state FROM coverage WHERE source = ? ORDER BY detail"
    )
    .all(source);

test("a refresh adds at most its limit of new members, the newest work first, and says how many wait", async () => {
  const model = openModel(":memory:");
  const state = { issue: new Map<string, Link>(), changed: new Set<string>() };
  const { sources, asked } = store(state);
  try {
    await model.refresh(sources, c0, signal());
    expect(sessions(model, "memberships")).toEqual(["old"]);
    state.issue = new Map<string, Link>([
      ["s1", { startedAt: 10, endedAt: 40 }],
      ["s2", { startedAt: 10, endedAt: 80 }],
      ["s3", { startedAt: 10, endedAt: null }],
      ["s4", { startedAt: 10, endedAt: 60 }],
      ["s5", { startedAt: 30, endedAt: 80 }],
    ]);
    // The store wrote their links since the last refresh.
    state.changed = new Set(state.issue.keys());
    asked.length = 0;
    await model.refresh(sources, c1, signal(), [], { newMemberLimit: 2 });
    // An open link works now; then the latest end; then the latest start.
    expect(sessions(model, "memberships")).toEqual(["old", "s3", "s5"]);
    expect(lines(model, "sessions being added")).toEqual([
      { detail: waitingMembersDetail(3, 2), host: null, state: "partial" },
    ]);
    expect(waitingMembersDetail(3, 2)).toBe(
      "3 sessions that got an issue are being added, 2 in each refresh; the page counts their work from the refresh that adds them."
    );
    // Nothing of a waiting session is read or kept.
    expect(asked).toEqual([["s3", "s5"]]);
    expect(sessions(model, "activity")).toEqual(["old", "s3", "s5"]);
    expect(sessions(model, "interval_revisions")).toEqual(["old", "s3", "s5"]);
    expect(sessions(model, "session_work_coverage")).toEqual(["old", "s3", "s5"]);

    asked.length = 0;
    state.changed = new Set();
    await model.refresh(sources, c2, signal(), [], { newMemberLimit: 2 });
    expect(sessions(model, "memberships")).toEqual(["old", "s2", "s3", "s4", "s5"]);
    expect(asked).toEqual([["s2", "s4"]]);
    expect(lines(model, "sessions being added").map(({ detail }) => detail)).toEqual([
      "1 session that got an issue is being added, 2 in each refresh; the page counts its work from the refresh that adds it.",
    ]);

    await model.refresh(sources, c3, signal(), [], { newMemberLimit: 2 });
    expect(lines(model, "sessions being added")).toEqual([]);
    // Each waiting session is read in full when it is added, its classifier work too.
    for (const table of ["memberships", "activity", "interval_revisions", "session_work_coverage"])
      expect(sessions(model, table)).toEqual(["old", "s1", "s2", "s3", "s4", "s5"]);
  } finally {
    model.close();
  }
});

test("new experiment members count against the same limit", async () => {
  const model = openModel(":memory:");
  const state = {
    issue: new Map<string, Link>(),
    trials: new Map<string, Link>(),
    changed: new Set<string>(),
  };
  const { sources } = store(state);
  try {
    await model.refresh(sources, c0, signal());
    state.issue = new Map([["s1", { startedAt: 10, endedAt: 50 }]]);
    state.trials = new Map([
      ["t1", { startedAt: 10, endedAt: 70 }],
      ["t2", { startedAt: 10, endedAt: 30 }],
    ]);
    // The new sessions' batches loaded since the last refresh.
    state.changed = new Set(["s1", "t1", "t2"]);
    await model.refresh(sources, c1, signal(), [], { newMemberLimit: 1 });
    expect(sessions(model, "memberships")).toEqual(["old"]);
    expect(sessions(model, "experiment_memberships")).toEqual(["t1"]);
    expect(lines(model, "sessions being added").map(({ detail }) => detail)).toEqual([
      waitingMembersDetail(2, 1),
    ]);
    // t1 is a member of this generation: the issue link it gets next is no new member, so it
    // takes none of the next refresh's room, and the oldest waiting session still waits.
    state.issue = new Map([
      ["s1", { startedAt: 10, endedAt: 50 }],
      ["t1", { startedAt: 10, endedAt: 70 }],
    ]);
    // t1's link was written since the last refresh.
    state.changed = new Set(["t1"]);
    await model.refresh(sources, c2, signal(), [], { newMemberLimit: 1 });
    expect(sessions(model, "memberships")).toEqual(["old", "s1", "t1"]);
    expect(sessions(model, "experiment_memberships")).toEqual(["t1"]);
    expect(lines(model, "sessions being added").map(({ detail }) => detail)).toEqual([
      waitingMembersDetail(1, 1),
    ]);
  } finally {
    model.close();
  }
});

test("a waiting new member is not held, and a held member is not new", async () => {
  const model = openModel(":memory:");
  const state = {
    issue: new Map<string, Link>(),
    loading: new Set<string>(),
    changed: new Set<string>(),
  };
  const { sources, visibleAsked } = store(state);
  try {
    await model.refresh(sources, c0, signal());
    // The old member's newest batch is loading while three sessions get the issue.
    state.loading = new Set(["old"]);
    state.issue = new Map([
      ["s1", { startedAt: 10, endedAt: 40 }],
      ["s2", { startedAt: 10, endedAt: 50 }],
      ["s3", { startedAt: 10, endedAt: 60 }],
    ]);
    // The store wrote their links since the last refresh.
    state.changed = new Set(state.issue.keys());
    await model.refresh(sources, c1, signal(), [], { newMemberLimit: 1 });
    expect(visibleAsked).toEqual([["old"]]);
    expect(sessions(model, "held_sessions")).toEqual(["old"]);
    expect(sessions(model, "memberships")).toEqual(["old", "s3"]);
    expect(lines(model, "sessions loading").map(({ detail }) => detail)).toEqual([
      heldSessionsDetail(host, 1, 200),
    ]);
    expect(lines(model, "sessions being added").map(({ detail }) => detail)).toEqual([
      waitingMembersDetail(2, 1),
    ]);
  } finally {
    model.close();
  }
});

test("the first refresh adds every member", async () => {
  const model = openModel(":memory:");
  const state = {
    issue: new Map<string, Link>([
      ["s1", { startedAt: 10, endedAt: 40 }],
      ["s2", { startedAt: 10, endedAt: 50 }],
    ]),
  };
  const { sources } = store(state);
  try {
    await model.refresh(sources, c0, signal(), [], { newMemberLimit: 1 });
    expect(sessions(model, "memberships")).toEqual(["old", "s1", "s2"]);
    expect(lines(model, "sessions being added")).toEqual([]);
  } finally {
    model.close();
  }
});
