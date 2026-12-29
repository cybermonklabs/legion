import { expect, spyOn, test } from "bun:test";
import type { SessionKey, Sources } from "../sources/types";
import { heldSessionsDetail, type Model, openModel } from "./index";

const hour = 3_600_000;
const signal = () => new AbortController().signal;
const cut = (n: number) => ({ from: 20 * n, to: 100 + 20 * n, observedAt: 200 + 100 * n });
const [c0, c1, c2, c3] = [cut(0), cut(1), cut(2), cut(3)];

/**
 * A store with one issue member (`linked`) and three experiment members (`trial-a`, `trial-b`,
 * `early`) on one host. A session in `loading` is hidden from every read that needs its session
 * row, as the store hides a session whose newest batch is still loading; a session in `ended` is
 * shown but no member any more; a session in `changed` had an earlier batch loaded since the
 * last cut. The change read names each of these, as the store's does: a loading batch, and the
 * batch that ended a membership. `early` has its only record before the second cut's window, so a
 * refresh that moves the window has nothing of it to keep. With `recovery`, the store answers the
 * two recovery reads of the production path, both with no row.
 */
function store(state: {
  loading: Set<string>;
  ended: Set<string>;
  changed?: Set<string>;
  recovery?: boolean;
  /** Sessions the membership reads still return while the store shows no row for them. */
  hidden?: Set<string>;
}): Sources {
  const host = "trials";
  const member = (sessionId: string) =>
    !state.loading.has(sessionId) && !state.ended.has(sessionId);
  const shown = (sessionId: string) =>
    !state.loading.has(sessionId) && !state.hidden?.has(sessionId);
  const wanted = (cut: { sessions?: readonly SessionKey[] }, sessionId: string) =>
    !cut.sessions || cut.sessions.some((key) => key.sessionId === sessionId);
  const all = ["linked", "trial-a", "trial-b", "early", "plain"];
  // `early` has one record at 10; the others have records through the whole run. `early` and
  // `plain` have no classified work, so nothing but the transcript read stages their span.
  const records = (sessionId: string) => (sessionId === "early" ? [10] : [30, 60, 90, 110, 130]);
  const span = (sessionId: string) =>
    sessionId === "early" ? { from: 5, to: 15 } : { from: 10, to: 90 };
  const classified = (sessionId: string) => sessionId !== "early" && sessionId !== "plain";
  const recovery = {
    async *recoverableWork() {},
    async *recoverableWorkProofs() {},
  } satisfies Pick<Sources, "recoverableWork" | "recoverableWorkProofs">;
  return {
    ...(state.recovery ? recovery : {}),
    async *issues() {
      yield { key: "DEMO-1", project: "DEMO", title: null, status: null, ancestors: [] };
    },
    async *memberships() {
      if (member("linked"))
        yield {
          issueKey: "DEMO-1",
          host,
          sessionId: "linked",
          title: null,
          role: "worker",
          startedAt: 10,
          endedAt: 90,
          evidence: ["title"],
          claimPeriods: [{ from: 10, to: 90 }],
        };
    },
    async *experiments(cut) {
      for (const sessionId of ["trial-a", "trial-b", "early", "plain"])
        if (wanted(cut, sessionId) && member(sessionId))
          yield {
            experimentId: "exp-1",
            host,
            sessionId,
            title: null,
            role: "subagent",
            startedAt: 10,
            endedAt: 90,
            evidence: "experiment_path" as const,
          };
    },
    experimentHosts: { modern: host, legacy: null },
    async *visibleSessions(cut) {
      for (const key of cut.sessions ?? [])
        if (shown(key.sessionId)) yield { host: key.host, sessionId: key.sessionId };
    },
    async *activity(cut) {
      for (const sessionId of all)
        if (wanted(cut, sessionId))
          for (const at of records(sessionId))
            if (at >= cut.from && at < cut.to) yield { host, sessionId, at, count: 1 };
    },
    async *transcriptSpans(cut) {
      for (const sessionId of all)
        if (wanted(cut, sessionId) && shown(sessionId))
          yield { host, sessionId, ...span(sessionId) };
    },
    async *intervals(cut) {
      for (const sessionId of all)
        if (wanted(cut, sessionId) && classified(sessionId))
          yield {
            host,
            sessionId,
            classified: { from: 20, to: 80 },
            intervals: [{ from: 20, to: 80, state: "model", classifier: "v1", revision: "1" }],
          };
    },
    async *intervalRevisions(cut) {
      for (const sessionId of all)
        if (wanted(cut, sessionId) && classified(sessionId))
          yield { host, sessionId, revision: "1", certified: true };
    },
    async *changedSessions() {
      const changed = [state.changed, state.loading, state.ended, state.hidden];
      for (const sessionId of new Set(changed.flatMap((sessions) => [...(sessions ?? [])])))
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
}

function rows(model: Model, session: string) {
  const count = (sql: string) => (model.db.query(sql).get(session) as { n: number } | null)?.n ?? 0;
  return {
    memberships: count("SELECT count(*) AS n FROM memberships WHERE session_id = ?"),
    experiments: count("SELECT count(*) AS n FROM experiment_memberships WHERE session_id = ?"),
    activity: count("SELECT count(*) AS n FROM activity WHERE session_id = ?"),
    spans: count("SELECT count(*) AS n FROM session_spans WHERE session_id = ?"),
    claims: count("SELECT count(*) AS n FROM membership_claims WHERE session_id = ?"),
    work: count("SELECT count(*) AS n FROM session_work_coverage WHERE session_id = ?"),
  };
}
const notes = (model: Model) =>
  model.db
    .query<{ detail: string }, []>(
      "SELECT detail FROM coverage WHERE source = 'sessions loading' ORDER BY detail"
    )
    .all()
    .map(({ detail }) => detail);

test("a session the store cannot show at the cut keeps all its rows, and the page says so", async () => {
  const model = openModel(":memory:");
  const state = {
    loading: new Set<string>(),
    ended: new Set<string>(),
    changed: new Set<string>(),
  };
  const data = store(state);
  try {
    await model.refresh(data, c0, signal());
    const before = { trial: rows(model, "trial-a"), linked: rows(model, "linked") };
    expect(before.trial).toMatchObject({ experiments: 1, spans: 1, work: 1 });
    expect(before.trial.activity).toBeGreaterThan(0);
    expect(before.linked).toMatchObject({ memberships: 1, spans: 1 });
    const span = () =>
      model.db.query("SELECT from_at, to_at FROM session_spans WHERE session_id = 'trial-a'").get();
    expect(span()).toEqual({ from_at: 10, to_at: 91 });
    // Their newest batches are loading at the second cut: the store shows no row for them. An
    // earlier batch of trial-a loaded since the last cut, so the store lists it as changed too.
    state.loading = new Set(["trial-a", "linked"]);
    state.changed = new Set(["trial-a"]);
    await model.refresh(data, c1, signal());
    expect(rows(model, "trial-a")).toMatchObject({ experiments: 1, spans: 1, work: 1 });
    // Its data is the last refresh's, clipped to the new window: not read again without its row.
    expect(rows(model, "trial-a").activity).toBe(before.trial.activity);
    expect(span()).toEqual({ from_at: 20, to_at: 91 });
    state.changed = new Set();
    expect(rows(model, "linked")).toMatchObject({ memberships: 1, spans: 1 });
    expect(notes(model)).toEqual([heldSessionsDetail("trials", 2, 200)]);
    expect(notes(model)).toEqual([
      "2 sessions on trials were loading; the page shows their data of 1 Jan, 00:00 UTC.",
    ]);
    // The batches loaded: the next refresh reads them as usual, and the note is gone.
    state.loading = new Set();
    await model.refresh(data, c2, signal());
    expect(rows(model, "trial-a")).toMatchObject({ experiments: 1, spans: 1, work: 1 });
    expect(notes(model)).toEqual([]);
    expect(model.db.query("SELECT count(*) AS n FROM held_sessions").get()).toEqual({ n: 0 });
  } finally {
    model.close();
  }
});

test("a session the store shows that is no member any more leaves", async () => {
  const model = openModel(":memory:");
  const state = { loading: new Set<string>(), ended: new Set<string>() };
  const data = store(state);
  try {
    await model.refresh(data, c0, signal());
    state.ended = new Set(["trial-a"]);
    await model.refresh(data, c1, signal());
    expect(rows(model, "trial-a")).toMatchObject({ experiments: 0, activity: 0 });
    expect(notes(model)).toEqual([]);
  } finally {
    model.close();
  }
});

test("a session the store shows no row for in three refreshes in a row, or for an hour, leaves", async () => {
  const warn = spyOn(console, "warn").mockImplementation(() => undefined);
  const model = openModel(":memory:");
  const state = { loading: new Set<string>(), ended: new Set<string>() };
  const data = store(state);
  try {
    await model.refresh(data, c0, signal());
    state.loading = new Set(["trial-a"]);
    await model.refresh(data, c1, signal());
    await model.refresh(data, c2, signal());
    expect(rows(model, "trial-a").experiments).toBe(1);
    // The data stays the data of the last refresh that read it.
    expect(notes(model)).toEqual([heldSessionsDetail("trials", 1, 200)]);
    await model.refresh(data, c3, signal());
    expect(rows(model, "trial-a")).toMatchObject({ experiments: 0, activity: 0 });
    expect(notes(model)).toEqual([]);
    expect(String(warn.mock.calls.at(-1)?.[0])).toContain("trials trial-a");

    // An hour after it was first held, a session leaves even before its third refresh.
    const timed = openModel(":memory:");
    try {
      state.loading = new Set();
      await timed.refresh(data, c0, signal());
      state.loading = new Set(["trial-a"]);
      await timed.refresh(data, c1, signal());
      expect(rows(timed, "trial-a").experiments).toBe(1);
      await timed.refresh(
        data,
        { from: 40, to: 140, observedAt: c1.observedAt + hour + 1 },
        signal()
      );
      expect(rows(timed, "trial-a").experiments).toBe(0);
    } finally {
      timed.close();
    }
  } finally {
    warn.mockRestore();
    model.close();
  }
});

test("the check reads the store only for the members that a refresh's reads did not return", async () => {
  const model = openModel(":memory:");
  const state = { loading: new Set<string>(), ended: new Set<string>() };
  const data = store(state);
  const asked: string[][] = [];
  const visible = data.visibleSessions;
  data.visibleSessions = (cut, readSignal) => {
    asked.push((cut.sessions ?? []).map(({ sessionId }) => sessionId));
    return visible?.(cut, readSignal) ?? (async function* () {})();
  };
  try {
    await model.refresh(data, c0, signal());
    await model.refresh(data, c1, signal());
    expect(asked).toEqual([]);
    state.loading = new Set(["trial-a"]);
    await model.refresh(data, c2, signal());
    expect(asked).toEqual([["trial-a"]]);
  } finally {
    model.close();
  }
});

test("a full refresh reads a held session's data again, so the line names this cut", async () => {
  const model = openModel(":memory:");
  const state = { loading: new Set<string>(), ended: new Set<string>() };
  const data = store(state);
  // Without a read of what changed, the refresh reads every member again.
  const { changedSessions: _whatChanged, ...full } = data;
  try {
    await model.refresh(data, c0, signal());
    state.loading = new Set(["trial-a", "linked"]);
    await model.refresh(full, c1, signal());
    expect(rows(model, "trial-a")).toMatchObject({ experiments: 1 });
    expect(notes(model)).toEqual([heldSessionsDetail("trials", 2, c1.observedAt)]);
    // The sentence rounds to the minute, so the test reads the time it keeps.
    expect(model.db.query("SELECT DISTINCT data_at FROM held_sessions").all()).toEqual([
      { data_at: c1.observedAt },
    ]);
  } finally {
    model.close();
  }
});

test("a held session keeps the claim periods of the issue it claimed", async () => {
  const model = openModel(":memory:");
  const state = { loading: new Set<string>(), ended: new Set<string>() };
  const data = store(state);
  try {
    await model.refresh(data, c0, signal());
    expect(rows(model, "linked")).toMatchObject({ memberships: 1, claims: 1 });
    state.loading = new Set(["linked"]);
    await model.refresh(data, c1, signal());
    expect(rows(model, "linked")).toMatchObject({ memberships: 1, claims: 1 });
  } finally {
    model.close();
  }
});

test("a member whose records are all before the window is not read again and leaves", async () => {
  const model = openModel(":memory:");
  const state = { loading: new Set<string>(), ended: new Set<string>() };
  const data = store(state);
  const asked: string[][] = [];
  const visible = data.visibleSessions;
  data.visibleSessions = (cut, readSignal) => {
    asked.push((cut.sessions ?? []).map(({ sessionId }) => sessionId));
    return visible?.(cut, readSignal) ?? (async function* () {})();
  };
  try {
    await model.refresh(data, c0, signal());
    expect(rows(model, "early")).toMatchObject({ experiments: 1 });
    // Its last record is at 10, before the second window, and the store shows no row for it.
    state.loading = new Set(["early", "trial-a"]);
    await model.refresh(data, c1, signal());
    expect(asked).toEqual([["trial-a"]]);
    expect(rows(model, "early")).toMatchObject({ experiments: 0 });
  } finally {
    model.close();
  }
});

test("a held session keeps its work when the writer reads the recovery proofs", async () => {
  const model = openModel(":memory:");
  const state = { loading: new Set<string>(), ended: new Set<string>(), recovery: true };
  const data = store(state);
  try {
    await model.refresh(data, c0, signal());
    expect(rows(model, "trial-a")).toMatchObject({ experiments: 1, work: 1 });
    state.loading = new Set(["trial-a"]);
    await model.refresh(data, c1, signal());
    expect(rows(model, "trial-a")).toMatchObject({ experiments: 1, spans: 1, work: 1 });
    expect(notes(model)).toEqual([heldSessionsDetail("trials", 1, c0.observedAt)]);
  } finally {
    model.close();
  }
});

test("a member the store stops showing keeps its span, which its activity alone would narrow", async () => {
  const model = openModel(":memory:");
  const state = {
    loading: new Set<string>(),
    ended: new Set<string>(),
    changed: new Set<string>(),
    hidden: new Set<string>(),
  };
  const data = store(state);
  const span = () =>
    model.db.query("SELECT from_at, to_at FROM session_spans WHERE session_id = 'plain'").get();
  try {
    await model.refresh(data, c0, signal());
    expect(span()).toEqual({ from_at: 10, to_at: 91 });
    // The membership reads still return it, so the guard does not check it; the span read,
    // which takes the rows the store shows at the cut, misses it.
    state.hidden = new Set(["plain"]);
    state.changed = new Set(["plain"]);
    await model.refresh(data, c1, signal());
    expect(rows(model, "plain")).toMatchObject({ experiments: 1 });
    expect(notes(model)).toEqual([]);
    // The kept span starts at the window; its activity alone would start it at 30.
    expect(span()).toEqual({ from_at: 20, to_at: 111 });
  } finally {
    model.close();
  }
});
