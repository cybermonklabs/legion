import { expect, spyOn, test } from "bun:test";
import type { SessionKey, Sources } from "../sources/types";
import { heldSessionsDetail, type Model, openModel } from "./index";

const hour = 3_600_000;
const signal = () => new AbortController().signal;
const cut = (n: number) => ({ from: 20 * n, to: 100 + 20 * n, observedAt: 200 + 100 * n });
const [c0, c1, c2, c3] = [cut(0), cut(1), cut(2), cut(3)];

/**
 * A store with one issue member (`linked`) and two experiment members (`trial-a`, `trial-b`) on
 * one host. A session in `loading` is hidden from every read that needs its session row, as the
 * store hides a session whose newest batch is still loading; a session in `ended` is shown but no
 * member any more; a session in `changed` had an earlier batch loaded since the last cut.
 */
function store(state: {
  loading: Set<string>;
  ended: Set<string>;
  changed?: Set<string>;
}): Sources {
  const host = "trials";
  const member = (sessionId: string) =>
    !state.loading.has(sessionId) && !state.ended.has(sessionId);
  const wanted = (cut: { sessions?: readonly SessionKey[] }, sessionId: string) =>
    !cut.sessions || cut.sessions.some((key) => key.sessionId === sessionId);
  const all = ["linked", "trial-a", "trial-b"];
  return {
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
        };
    },
    async *experiments() {
      for (const sessionId of ["trial-a", "trial-b"])
        if (member(sessionId))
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
        if (!state.loading.has(key.sessionId)) yield { host: key.host, sessionId: key.sessionId };
    },
    async *activity(cut) {
      for (const sessionId of all)
        if (wanted(cut, sessionId))
          for (const at of [30, 60, 90, 110, 130])
            if (at >= cut.from && at < cut.to) yield { host, sessionId, at, count: 1 };
    },
    async *transcriptSpans(cut) {
      for (const sessionId of all)
        if (wanted(cut, sessionId) && !state.loading.has(sessionId))
          yield { host, sessionId, from: 10, to: 90 };
    },
    async *intervals(cut) {
      for (const sessionId of all)
        if (wanted(cut, sessionId))
          yield {
            host,
            sessionId,
            classified: { from: 20, to: 80 },
            intervals: [{ from: 20, to: 80, state: "model", classifier: "v1", revision: "1" }],
          };
    },
    async *intervalRevisions(cut) {
      for (const sessionId of all)
        if (wanted(cut, sessionId)) yield { host, sessionId, revision: "1", certified: true };
    },
    async *changedSessions() {
      for (const sessionId of state.changed ?? []) yield { host, sessionId };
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
