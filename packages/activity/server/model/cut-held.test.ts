import { expect, spyOn, test } from "bun:test";
import { HostCoverageError, type HostCoverageStatus, SessionCoverageError } from "../sources/store";
import type { SessionKey, Sources } from "../sources/types";
import { changedAfterCutDetail, type Model, openModel, unknownAfterCutDetail } from "./index";

const host = "east";
const signal = () => new AbortController().signal;
const cut = (n: number) => ({ from: 20 * n, to: 200 + 20 * n, observedAt: 300 + 100 * n });
const [c0, c1, c2, c3] = [cut(0), cut(1), cut(2), cut(3)];

function store(state: {
  points: Record<string, number[]>;
  changed?: Set<string>;
  refused?: Set<string>;
  hostRefused?: HostCoverageStatus;
  hostWaitedMs?: number;
  absent?: Set<string>;
}): Sources {
  const sessions = ["steady", "moved"];
  const wanted = (cut: { sessions?: readonly SessionKey[] }, sessionId: string) =>
    !cut.sessions || cut.sessions.some((key) => key.sessionId === sessionId);
  return {
    async *issues() {
      yield { key: "DEMO-1", project: "DEMO", title: null, status: null, ancestors: [] };
    },
    async *memberships() {
      for (const sessionId of sessions.filter((id) => !state.absent?.has(id)))
        yield {
          issueKey: "DEMO-1",
          host,
          sessionId,
          title: null,
          role: "worker",
          startedAt: 0,
          endedAt: null,
          evidence: ["title"],
        };
    },
    async *activity(cut) {
      const read: SessionKey[] = [];
      for (const sessionId of sessions.filter((id) => !state.absent?.has(id)))
        if (wanted(cut, sessionId)) {
          read.push({ host, sessionId });
          for (const at of state.points[sessionId] ?? [])
            if (at >= cut.from && at < cut.to) yield { host, sessionId, at, count: 1 };
        }
      if (state.hostRefused)
        throw new HostCoverageError([{ host, status: state.hostRefused }], state.hostWaitedMs);
      const refused = read.filter(({ sessionId }) => state.refused?.has(sessionId));
      if (refused.length > 0)
        throw new SessionCoverageError(refused.map((key) => ({ ...key, reason: "reset" })));
    },
    async *intervals() {},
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

const points = (model: Model, sessionId: string) =>
  model.db
    .query<{ at: number }, [string]>("SELECT at FROM activity WHERE session_id = ? ORDER BY at")
    .all(sessionId)
    .map(({ at }) => at);
const lines = (model: Model) =>
  model.db
    .query<{ state: string; detail: string }, []>(
      "SELECT state, detail FROM coverage WHERE source = 'sessions changed after the cut' ORDER BY detail"
    )
    .all();

test("a refresh after a generation whose points read a host refuses publishes nothing, and says why", async () => {
  const model = openModel(":memory:");
  const errors = spyOn(console, "error").mockImplementation(() => {});
  const state: Parameters<typeof store>[0] = { points: { steady: [30, 60], moved: [40] } };
  try {
    const first = await model.refresh(store(state), c0, signal());
    state.points.steady = [30, 60, 90];
    state.changed = new Set(["steady"]);
    state.hostRefused = "open_load";
    await expect(model.refresh(store(state), c1, signal())).rejects.toThrow(
      "The transcript store did not prove east at the cut (a load has not committed)"
    );
    expect(model.current()?.id).toBe(first.id);
    expect(model.current()?.observedAt).toBe(c0.observedAt);
    expect(points(model, "steady")).toEqual([30, 60]);
    expect(model.current()?.refreshError).toBe(
      "The transcript store did not prove east at the cut (a load has not committed), so the activity data refresh failed."
    );
    state.hostRefused = undefined;
    const second = await model.refresh(store(state), c1, signal());
    expect(second.id).not.toBe(first.id);
    expect(points(model, "steady")).toEqual([30, 60, 90]);
  } finally {
    errors.mockRestore();
    model.close();
  }
});

test("a refusal after waiting for a load to commit says how long the refresh waited", async () => {
  const model = openModel(":memory:");
  const errors = spyOn(console, "error").mockImplementation(() => {});
  const state: Parameters<typeof store>[0] = { points: { steady: [30, 60], moved: [40] } };
  try {
    await model.refresh(store(state), c0, signal());
    state.changed = new Set(["steady"]);
    state.hostRefused = "open_load";
    state.hostWaitedMs = 1_795_400;
    await expect(model.refresh(store(state), c1, signal())).rejects.toThrow(
      "The transcript store did not prove east at the cut (a load has not committed after 1,795 s of waiting)"
    );
    expect(model.current()?.refreshError).toBe(
      "The transcript store did not prove east at the cut (a load has not committed after 1,795 s of waiting), so the activity data refresh failed."
    );
  } finally {
    errors.mockRestore();
    model.close();
  }
});

test("a session a store change after the cut refuses keeps its last points, and the next refresh reads it again", async () => {
  const model = openModel(":memory:");
  const state: Parameters<typeof store>[0] = { points: { steady: [30], moved: [30, 60] } };
  try {
    await model.refresh(store(state), c0, signal());
    state.points.moved = [30, 60, 90];
    state.points.steady = [30, 70];
    state.changed = new Set(["steady", "moved"]);
    state.refused = new Set(["moved"]);
    await model.refresh(store(state), c1, signal());
    expect(points(model, "moved")).toEqual([30, 60]);
    expect(points(model, "steady")).toEqual([30, 70]);
    expect(lines(model)).toEqual([
      { state: "partial", detail: changedAfterCutDetail(host, 1, c0.observedAt) },
    ]);
    expect(changedAfterCutDetail(host, 1, c0.observedAt)).toBe(
      "1 session on east changed in the store after this refresh's cut; the page shows its activity of 1 Jan, 00:00 UTC."
    );
    await model.refresh(store(state), c2, signal());
    expect(points(model, "moved")).toEqual([60]);
    expect(lines(model)).toEqual([
      { state: "partial", detail: changedAfterCutDetail(host, 1, c0.observedAt) },
    ]);
    state.refused = new Set();
    state.changed = new Set();
    await model.refresh(store(state), c3, signal());
    expect(points(model, "moved")).toEqual([60, 90]);
    expect(lines(model)).toEqual([]);
  } finally {
    model.close();
  }
});

test("a refused new member has unknown activity beside the age of a held member on the same host", async () => {
  const model = openModel(":memory:");
  const state: Parameters<typeof store>[0] = {
    points: { steady: [30, 60], moved: [90] },
    absent: new Set(["moved"]),
  };
  try {
    await model.refresh(store(state), c0, signal());
    state.absent = undefined;
    state.changed = new Set(["steady", "moved"]);
    state.refused = new Set(["steady", "moved"]);
    await model.refresh(store(state), c1, signal());
    expect(points(model, "steady")).toEqual([30, 60]);
    expect(points(model, "moved")).toEqual([]);
    expect(
      model.db
        .query<{ session_id: string; data_at: number | null }, []>(
          "SELECT session_id, data_at FROM cut_held_sessions ORDER BY session_id"
        )
        .all()
    ).toEqual([
      { session_id: "moved", data_at: null },
      { session_id: "steady", data_at: 300 },
    ]);
    expect(lines(model)).toEqual([
      { state: "unknown", detail: expect.stringMatching(/1 session on east.*unknown/) },
      { state: "partial", detail: expect.stringMatching(/1 session on east.*activity of/) },
    ]);
  } finally {
    model.close();
  }
});

test("without the refusal the session's points change in the same refresh", async () => {
  const model = openModel(":memory:");
  const state: Parameters<typeof store>[0] = { points: { steady: [30], moved: [30, 60] } };
  try {
    await model.refresh(store(state), c0, signal());
    state.points.moved = [30, 60, 90];
    state.changed = new Set(["moved"]);
    await model.refresh(store(state), c1, signal());
    expect(points(model, "moved")).toEqual([30, 60, 90]);
    expect(lines(model)).toEqual([]);
  } finally {
    model.close();
  }
});

test("a reset whose batch is still loading at the next refresh fails that refresh; the kept points stay", async () => {
  const model = openModel(":memory:");
  const errors = spyOn(console, "error").mockImplementation(() => {});
  const state: Parameters<typeof store>[0] = { points: { steady: [30], moved: [30, 60] } };
  try {
    await model.refresh(store(state), c0, signal());
    state.points.moved = [90];
    state.changed = new Set(["moved"]);
    state.refused = new Set(["moved"]);
    const held = await model.refresh(store(state), c1, signal());
    state.refused = new Set();
    state.hostRefused = "open_load";
    await expect(model.refresh(store(state), c2, signal())).rejects.toThrow();
    expect(model.current()?.id).toBe(held.id);
    expect(points(model, "moved")).toEqual([30, 60]);
    state.hostRefused = undefined;
    state.changed = new Set();
    await model.refresh(store(state), c3, signal());
    expect(points(model, "moved")).toEqual([90]);
  } finally {
    errors.mockRestore();
    model.close();
  }
});

test("a first refresh publishes without the refused session's points, and its line says unknown", async () => {
  const model = openModel(":memory:");
  const state: Parameters<typeof store>[0] = {
    points: { steady: [30], moved: [30, 60] },
    refused: new Set(["moved"]),
  };
  try {
    const first = await model.refresh(store(state), c0, signal());
    expect(first.refreshError).toBeNull();
    expect(points(model, "moved")).toEqual([]);
    expect(points(model, "steady")).toEqual([30]);
    expect(lines(model)).toEqual([{ state: "unknown", detail: unknownAfterCutDetail(host, 1) }]);
    expect(unknownAfterCutDetail(host, 2)).toBe(
      "2 sessions on east changed in the store after this refresh's cut; their activity is unknown."
    );
  } finally {
    model.close();
  }
});

test("a session a first refresh had no points for stays unknown when refused again, and is read when proven", async () => {
  const model = openModel(":memory:");
  const state: Parameters<typeof store>[0] = {
    points: { steady: [30], moved: [60, 90] },
    refused: new Set(["moved"]),
  };
  try {
    await model.refresh(store(state), c0, signal());
    state.changed = new Set(["moved"]);
    await model.refresh(store(state), c1, signal());
    expect(points(model, "moved")).toEqual([]);
    expect(lines(model)).toEqual([{ state: "unknown", detail: unknownAfterCutDetail(host, 1) }]);
    state.refused = new Set();
    state.changed = new Set();
    await model.refresh(store(state), c2, signal());
    expect(points(model, "moved")).toEqual([60, 90]);
    expect(lines(model)).toEqual([]);
  } finally {
    model.close();
  }
});
