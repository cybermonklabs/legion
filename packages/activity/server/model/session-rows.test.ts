import { expect, test } from "bun:test";
import type { SessionKey, SessionRowNote, Sources } from "../sources/types";
import {
  approximateSessionsSource,
  heldSessionsDetail,
  heldSessionsSource,
  type Model,
  openModel,
  readSessionCutCoverage,
  sessionRowsDetail,
  unknownSessionsSource,
} from "./index";

const signal = () => new AbortController().signal;
const cut = (n: number) => ({ from: 20 * n, to: 100 + 20 * n, observedAt: 200 + 100 * n });
const [c0, c1, c2] = [cut(0), cut(1), cut(2)];
const host = "trials";

/**
 * A store with one issue member (`linked`) and experiment members (`trial-a`, `trial-b`, `early`,
 * `plain`) on one host. A session in `replaced` lost every committed row to a later batch: the
 * reads that need a committed row miss it, and the visible-session and span reads name it as
 * replaced. A session in `rowless` has a committed batch that names it and no session row: the
 * reads miss it, and the visible-session and span reads name it as rowless. A session in `loading`
 * has no committed batch at all: the reads miss it and name nothing. A session in `approximate` keeps an older committed row: its span is the newest row
 * clipped, named approximate. A session in `ended` is shown but no member any more; one in
 * `changed` had a batch loaded since the last cut. `early` has its only record before the second
 * cut's window. A session in `hidden` stays in the membership reads while the span read names it
 * replaced, as a merge between those reads would leave it; one in `hiddenRowless` is named
 * rowless.
 */
function store(state: {
  replaced: Set<string>;
  loading: Set<string>;
  ended: Set<string>;
  approximate?: Set<string>;
  changed?: Set<string>;
  hidden?: Set<string>;
  rowless?: Set<string>;
  hiddenRowless?: Set<string>;
  linkOnly?: "loading" | "replaced" | "rowless";
  resetOnly?: string;
}): Sources {
  const missing = (sessionId: string) =>
    state.replaced.has(sessionId) ||
    state.loading.has(sessionId) ||
    state.rowless?.has(sessionId) === true;
  const member = (sessionId: string) => !missing(sessionId) && !state.ended.has(sessionId);
  const wanted = (cut: { sessions?: readonly SessionKey[] }, sessionId: string) =>
    !cut.sessions || cut.sessions.some((key) => key.sessionId === sessionId);
  const all = ["linked", "trial-a", "trial-b", "early", "plain"];
  const records = (sessionId: string) => (sessionId === "early" ? [10] : [30, 60, 90, 110, 130]);
  const span = (sessionId: string) =>
    sessionId === "early" ? { from: 5, to: 15 } : { from: 10, to: 90 };
  const classified = (sessionId: string) => sessionId !== "early" && sessionId !== "plain";
  return {
    async *issues() {
      yield { key: "DEMO-1", project: "DEMO", title: null, status: null, ancestors: [] };
    },
    async *memberships() {
      if (member("linked") || state.linkOnly)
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
          ...(state.linkOnly && { sessionRowState: state.linkOnly }),
        };
    },
    async *experiments(cut, _signal, onSessionRow) {
      if (state.resetOnly && wanted(cut, state.resetOnly))
        onSessionRow?.({ host, sessionId: state.resetOnly, state: "rowless" });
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
    experimentDefinition: "row-state-fixture",
    async *visibleSessions(cut, _signal, onSessionRow) {
      for (const key of cut.sessions ?? [])
        if (state.replaced.has(key.sessionId)) onSessionRow?.({ ...key, state: "replaced" });
        else if (state.rowless?.has(key.sessionId)) onSessionRow?.({ ...key, state: "rowless" });
        else if (!state.loading.has(key.sessionId)) {
          if (state.approximate?.has(key.sessionId))
            onSessionRow?.({ ...key, state: "approximate" });
          yield key;
        }
    },
    async *activity(cut) {
      for (const sessionId of all)
        if (wanted(cut, sessionId))
          for (const at of records(sessionId))
            if (at >= cut.from && at < cut.to) yield { host, sessionId, at, count: 1 };
    },
    async *transcriptSpans(cut, _signal, onSessionRow) {
      for (const sessionId of all) {
        if (!wanted(cut, sessionId) || state.loading.has(sessionId)) continue;
        const note = (noteState: SessionRowNote["state"]) =>
          onSessionRow?.({ host, sessionId, state: noteState });
        if (state.replaced.has(sessionId) || state.hidden?.has(sessionId)) {
          note("replaced");
          continue;
        }
        if (state.rowless?.has(sessionId) || state.hiddenRowless?.has(sessionId)) {
          note("rowless");
          continue;
        }
        if (state.approximate?.has(sessionId)) note("approximate");
        yield { host, sessionId, ...span(sessionId) };
      }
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
      const changed = [
        state.changed,
        state.replaced,
        state.loading,
        state.ended,
        state.hidden,
        state.rowless,
        state.hiddenRowless,
      ];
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
    spans: count("SELECT count(*) AS n FROM session_spans WHERE session_id = ?"),
    claims: count("SELECT count(*) AS n FROM membership_claims WHERE session_id = ?"),
  };
}
const lines = (model: Model, source: string) =>
  model.db
    .query<{ state: string; detail: string }, [string]>(
      "SELECT state, detail FROM coverage WHERE source = ? ORDER BY detail"
    )
    .all(source);
const empty = () => ({
  replaced: new Set<string>(),
  loading: new Set<string>(),
  ended: new Set<string>(),
});

test("an issue link with no committed session row names the missing member as unknown until its row is present", async () => {
  const model = openModel(":memory:");
  const state: Parameters<typeof store>[0] = { ...empty(), linkOnly: "loading" };
  try {
    const first = await model.refresh(store(state), c0, signal());
    expect(rows(model, "linked")).toEqual({ memberships: 0, experiments: 0, spans: 0, claims: 0 });
    expect(lines(model, unknownSessionsSource)).toEqual([
      {
        state: "unknown",
        detail: expect.stringMatching(/trials.*issue link.*no committed session row/),
      },
    ]);
    expect(readSessionCutCoverage(model.db, first.id, host, "linked")?.state).toBe("unknown");
    state.linkOnly = undefined;
    state.changed = new Set(["linked"]);
    await model.refresh(store(state), c1, signal());
    expect(rows(model, "linked")).toMatchObject({ memberships: 1, spans: 1, claims: 1 });
    expect(lines(model, unknownSessionsSource)).toEqual([]);
  } finally {
    model.close();
  }
});

test.each(["replaced", "rowless"] as const)(
  "a new link-only %s session contributes no markers in cold or incremental reads",
  async (reason) => {
    const model = openModel(":memory:");
    const cold = openModel(":memory:");
    const state: Parameters<typeof store>[0] = { ...empty(), linkOnly: reason };
    const source: Sources = {
      ...store(state),
      async *markers(cut) {
        yield {
          issueKey: "DEMO-1",
          id: "issue-comment",
          at: 50,
          kind: "comment",
          label: "Issue comment",
          href: null,
        };
        if (
          cut.sessions === undefined ||
          cut.sessions.some(({ sessionId }) => sessionId === "linked")
        )
          yield {
            issueKey: "DEMO-1",
            id: "compaction-linked",
            host,
            sessionId: "linked",
            at: 60,
            kind: "compaction",
            label: "Context compacted",
            href: null,
          };
      },
    };
    try {
      await model.refresh(source, c0, signal());
      await model.refresh(source, c1, signal());
      await cold.refresh(source, c1, signal());
      const markers = "SELECT id FROM markers ORDER BY id";
      for (const arm of [cold, model]) {
        expect(rows(arm, "linked").memberships).toBe(0);
        expect(arm.db.query(markers).values()).toEqual([["issue-comment"]]);
      }
    } finally {
      cold.close();
      model.close();
    }
  }
);

test.each(["loading", "replaced", "rowless"] as const)(
  "a link-only %s member keeps its preceding membership and work in full and incremental reads",
  async (reason) => {
    const model = openModel(":memory:");
    const full = openModel(":memory:");
    const state: Parameters<typeof store>[0] = { ...empty() };
    const source: Sources = {
      ...store(state),
      async *markers(cut) {
        if (cut.sessions && !cut.sessions.some(({ sessionId }) => sessionId === "linked")) return;
        yield {
          issueKey: "DEMO-1",
          id: state.linkOnly ? "replacement-compaction" : "saved-compaction",
          host,
          sessionId: "linked",
          at: 60,
          kind: "compaction",
          label: "Context compacted",
          href: null,
        };
      },
    };
    const readWhole = { ...source, changedSessions: undefined };
    const workThrough = "SELECT complete_through FROM session_work_coverage WHERE session_id = ?";
    const workHistory =
      "SELECT from_at, to_at, revision FROM session_work_history WHERE session_id = ?";
    try {
      await model.refresh(source, c0, signal());
      await full.refresh(readWhole, c0, signal());
      expect(model.db.query(workThrough).values("linked")).toEqual([[100]]);
      expect(rows(model, "linked")).toMatchObject({ memberships: 1, claims: 1 });
      state.linkOnly = reason;
      state.changed = new Set(["linked"]);
      const held = await model.refresh(source, c1, signal());
      await full.refresh(readWhole, c1, signal());
      expect(rows(model, "linked")).toMatchObject({ memberships: 1, claims: 1 });
      expect(
        model.db
          .query("SELECT state, reason, data_at FROM session_cut_notes WHERE session_id = ?")
          .get("linked")
      ).toEqual({ state: "held", reason, data_at: 200 });
      expect(readSessionCutCoverage(model.db, held.id, host, "linked")?.state).toBe("held");
      for (const arm of [model, full]) {
        expect(arm.db.query(workThrough).values("linked")).toEqual([[100]]);
        expect(arm.db.query(workHistory).values("linked")).toEqual([[20, 100, "1"]]);
        expect(arm.db.query("SELECT id FROM markers").values()).toEqual([["saved-compaction"]]);
      }
    } finally {
      full.close();
      model.close();
    }
  }
);

test("an unchanged reset-only key stays unknown in an incremental refresh", async () => {
  const model = openModel(":memory:");
  const full = openModel(":memory:");
  const source = store({ ...empty(), resetOnly: "reset-only" });
  try {
    await model.refresh(source, c0, signal());
    await model.refresh(source, c1, signal());
    await full.refresh(source, c1, signal());
    const expected = [
      {
        state: "unknown",
        detail:
          "On trials, a batch the cut committed names 1 session, but the store holds no session row of it, so its span at the cut is unknown: reset-only.",
      },
    ];
    expect(lines(full, unknownSessionsSource)).toEqual(expected);
    expect(lines(model, unknownSessionsSource)).toEqual(expected);
    expect(rows(model, "reset-only")).toEqual({
      memberships: 0,
      experiments: 0,
      spans: 0,
      claims: 0,
    });
  } finally {
    full.close();
    model.close();
  }
});

test("a replaced member that the last generation had is held with its reason and the age of its data", async () => {
  const model = openModel(":memory:");
  const state = { ...empty(), changed: new Set<string>() };
  const data = store(state);
  try {
    await model.refresh(data, c0, signal());
    expect(rows(model, "trial-a")).toMatchObject({ experiments: 1, spans: 1 });
    state.replaced = new Set(["trial-a", "linked"]);
    state.loading = new Set(["trial-b"]);
    await model.refresh(data, c1, signal());
    expect(rows(model, "trial-a")).toMatchObject({ experiments: 1, spans: 1 });
    expect(rows(model, "linked")).toMatchObject({ memberships: 1, claims: 1 });
    expect(lines(model, heldSessionsSource.replaced)).toEqual([
      { state: "partial", detail: heldSessionsDetail(host, 2, c0.observedAt, "replaced") },
    ]);
    expect(lines(model, heldSessionsSource.replaced)[0]?.detail).toBe(
      "2 sessions on trials were named by a committed batch and the store holds only later session rows; the page shows their data of 1 Jan, 00:00 UTC."
    );
    expect(lines(model, heldSessionsSource.loading)).toEqual([
      { state: "partial", detail: heldSessionsDetail(host, 1, c0.observedAt) },
    ]);
    state.replaced = new Set();
    state.loading = new Set();
    await model.refresh(data, c2, signal());
    expect(lines(model, heldSessionsSource.replaced)).toEqual([]);
    expect(lines(model, heldSessionsSource.loading)).toEqual([]);
  } finally {
    model.close();
  }
});

test("a partial merge cannot release a prior member whose retained committed metadata falls outside the window", async () => {
  const model = openModel(":memory:");
  const state = { ...empty(), changed: new Set<string>(), approximate: new Set<string>() };
  const data = store(state);
  try {
    await model.refresh(data, c0, signal());
    state.ended = new Set(["linked"]);
    state.approximate = new Set(["linked"]);
    const held = await model.refresh(data, c1, signal());
    expect(rows(model, "linked")).toMatchObject({ memberships: 1, spans: 1, claims: 1 });
    expect(readSessionCutCoverage(model.db, held.id, host, "linked")).toMatchObject({
      state: "held",
      detail: expect.stringContaining("membership at the cut could not be proved"),
    });
    expect(model.db.query("SELECT data_at FROM held_sessions").all()).toEqual([
      { data_at: c0.observedAt },
    ]);

    state.approximate.clear();
    const exact = await model.refresh(data, c2, signal());
    expect(rows(model, "linked").memberships).toBe(0);
    expect(readSessionCutCoverage(model.db, exact.id, host, "linked")).toBeUndefined();
  } finally {
    model.close();
  }
});

test("a linked Experiment candidate is read again without a newer session write", async () => {
  const model = openModel(":memory:");
  const state = { ...empty(), resetOnly: "linked", linkOnly: "rowless" as const };
  const fixture = store(state);
  const keyedReads: SessionKey[][] = [];
  const data: Sources = {
    ...fixture,
    async *experiments(cut, abort, note) {
      if (cut.sessions) keyedReads.push([...cut.sessions]);
      yield* fixture.experiments?.(cut, abort, note) ?? [];
    },
  };
  try {
    await model.refresh(data, c0, signal());
    expect(rows(model, "linked")).toMatchObject({ memberships: 0, experiments: 0 });
    await model.refresh(data, c1, signal());
    expect(keyedReads).toEqual([[{ host, sessionId: "linked" }]]);
    expect(rows(model, "linked")).toMatchObject({ memberships: 0, experiments: 0 });
  } finally {
    model.close();
  }
});

test("a first refresh names a member whose committed rows the store replaced as unknown by host, never as zero", async () => {
  const model = openModel(":memory:");
  const state = { ...empty(), hidden: new Set(["plain"]) };
  try {
    await model.refresh(store(state), c0, signal());
    expect(rows(model, "plain")).toMatchObject({ experiments: 1 });
    expect(lines(model, unknownSessionsSource)).toEqual([
      { state: "unknown", detail: sessionRowsDetail("replaced", host, ["plain"]) },
    ]);
    expect(lines(model, unknownSessionsSource)[0]?.detail).toBe(
      "On trials, the store has only later session rows for 1 session named by a committed batch, so its span at the cut is unknown: plain."
    );
  } finally {
    model.close();
  }
});

test("a span taken from a later row clipped to the cut is labelled approximate, and an exact one is not", async () => {
  const model = openModel(":memory:");
  const state: Parameters<typeof store>[0] = { ...empty(), approximate: new Set(["trial-b"]) };
  try {
    await model.refresh(store(state), c0, signal());
    expect(rows(model, "trial-b")).toMatchObject({ experiments: 1, spans: 1 });
    expect(lines(model, approximateSessionsSource)).toEqual([
      { state: "partial", detail: sessionRowsDetail("approximate", host, ["trial-b"]) },
    ]);
    expect(lines(model, approximateSessionsSource)[0]?.detail).toBe(
      "On trials, the store could not prove the session row at the cut for 1 session. When both endpoints are recorded, the page shows the newest times clipped to the cut as approximate: trial-b."
    );
    state.approximate = new Set();
    state.changed = new Set(["trial-b"]);
    await model.refresh(store(state), c1, signal());
    expect(lines(model, approximateSessionsSource)).toEqual([]);
  } finally {
    model.close();
  }
});

test("a member the span read names unknown keeps its membership and is named unknown", async () => {
  const model = openModel(":memory:");
  const state = { ...empty(), changed: new Set<string>(), hidden: new Set<string>() };
  const data = store(state);
  try {
    await model.refresh(data, c0, signal());
    state.hidden = new Set(["plain"]);
    state.changed = new Set(["plain"]);
    await model.refresh(data, c1, signal());
    expect(rows(model, "plain")).toMatchObject({ experiments: 1 });
    expect(lines(model, unknownSessionsSource)).toEqual([
      { state: "unknown", detail: sessionRowsDetail("replaced", host, ["plain"]) },
    ]);
  } finally {
    model.close();
  }
});

test("a member a committed batch names with no session row is held as rowless with its age, never as replaced", async () => {
  const model = openModel(":memory:");
  const state = { ...empty(), changed: new Set<string>(), rowless: new Set<string>() };
  const data = store(state);
  try {
    await model.refresh(data, c0, signal());
    state.rowless = new Set(["trial-a"]);
    await model.refresh(data, c1, signal());
    expect(rows(model, "trial-a")).toMatchObject({ experiments: 1, spans: 1 });
    expect(lines(model, heldSessionsSource.replaced)).toEqual([]);
    expect(lines(model, heldSessionsSource.rowless)).toEqual([
      { state: "partial", detail: heldSessionsDetail(host, 1, c0.observedAt, "rowless") },
    ]);
    expect(lines(model, heldSessionsSource.rowless)[0]?.detail).toBe(
      "1 session on trials was named by a batch the cut committed, but the store holds no session row of it; the page shows its data of 1 Jan, 00:00 UTC."
    );
  } finally {
    model.close();
  }
});

test("a first refresh names a member a committed batch names with no session row as unknown by host, never as replaced", async () => {
  const model = openModel(":memory:");
  const state = { ...empty(), hiddenRowless: new Set(["plain"]) };
  try {
    await model.refresh(store(state), c0, signal());
    expect(rows(model, "plain")).toMatchObject({ experiments: 1 });
    expect(lines(model, unknownSessionsSource)).toEqual([
      { state: "unknown", detail: sessionRowsDetail("rowless", host, ["plain"]) },
    ]);
    expect(lines(model, unknownSessionsSource)[0]?.detail).toBe(
      "On trials, a batch the cut committed names 1 session, but the store holds no session row of it, so its span at the cut is unknown: plain."
    );
  } finally {
    model.close();
  }
});
