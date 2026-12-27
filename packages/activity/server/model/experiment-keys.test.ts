import { expect, test } from "bun:test";
import { type ExperimentMembership, experimentKeyedSessions } from "../sources/experiments";
import type { ReadCut, Sources } from "../sources/types";
import { type Model, openModel } from "./index";

const signal = () => new AbortController().signal;
const host = "linux-experiments";
const c0 = { from: 0, to: 100, observedAt: 200 };
const c1 = { from: 20, to: 150, observedAt: 300 };

// One stored row of a session, as each transcript batch writes it, with the time its batch loaded.
type Row = {
  sessionId: string;
  experimentId: string;
  startedAt: number;
  endedAt: number | null;
  loadedAt: number;
};
const rows: Row[] = [
  // Unchanged, and still in the second window: kept, not read again.
  { sessionId: "kept", experimentId: "exp-1", startedAt: 30, endedAt: 90, loadedAt: 50 },
  // Unchanged, and ends before the second window starts: leaves without a read.
  { sessionId: "leaves", experimentId: "exp-1", startedAt: 5, endedAt: 15, loadedAt: 20 },
  // A batch loaded since the first refresh moves its end.
  { sessionId: "grows", experimentId: "exp-1", startedAt: 40, endedAt: 60, loadedAt: 60 },
  { sessionId: "grows", experimentId: "exp-1", startedAt: 40, endedAt: 140, loadedAt: 250 },
  // A batch loaded since the first refresh moves it to another experiment.
  { sessionId: "moved", experimentId: "exp-1", startedAt: 30, endedAt: 80, loadedAt: 40 },
  { sessionId: "moved", experimentId: "exp-2", startedAt: 30, endedAt: 80, loadedAt: 270 },
  // A session first loaded since the first refresh.
  { sessionId: "fresh", experimentId: "exp-1", startedAt: 120, endedAt: 130, loadedAt: 260 },
  // Started after the first window's end and loaded before its observation: no member of the first
  // window, a member of the second, with no batch loaded since the first observation.
  { sessionId: "between", experimentId: "exp-1", startedAt: 110, endedAt: 115, loadedAt: 150 },
];

/**
 * The store: an experiment read gives each session's newest row whose batch loaded before the
 * observation, when it overlaps the window, for every session or only for `cut.sessions`; the
 * change read names the sessions with a batch loaded since `cut.previous`. `config` names the
 * legacy host the source reads.
 */
function store(config: { legacy: string | null } = { legacy: null }) {
  const asked: (string[] | "every member")[] = [];
  const sessionIds = [...new Set(rows.map(({ sessionId }) => sessionId))];
  const observed = (cut: ReadCut) => cut.observedAt ?? cut.to;
  async function* experiments(cut: ReadCut): AsyncGenerator<ExperimentMembership> {
    for (const sessionId of sessionIds) {
      if (cut.sessions && !cut.sessions.some((key) => key.sessionId === sessionId)) continue;
      const newest = rows
        .filter((row) => row.sessionId === sessionId && row.loadedAt < observed(cut))
        .at(-1);
      if (!newest || newest.startedAt >= cut.to || (newest.endedAt ?? newest.startedAt) < cut.from)
        continue;
      const { experimentId, startedAt, endedAt } = newest;
      yield {
        experimentId,
        host,
        sessionId,
        title: null,
        role: null,
        startedAt,
        endedAt,
        evidence: "experiment_path",
      };
    }
  }
  const sources: Sources = {
    async *issues() {},
    async *memberships() {},
    async *experiments(cut) {
      asked.push(cut.sessions?.map(({ sessionId }) => sessionId).sort() ?? "every member");
      yield* experiments(cut);
    },
    experimentHosts: { modern: host, legacy: config.legacy },
    async *changedSessions(cut) {
      for (const sessionId of sessionIds)
        if (
          rows.some(
            (row) =>
              row.sessionId === sessionId &&
              row.loadedAt >= (cut.previous ?? 0) &&
              row.loadedAt < observed(cut)
          )
        )
          yield { host, sessionId };
    },
    async *activity() {},
    async *intervals() {},
    async *markers() {},
    async coverage() {
      return [];
    },
    async transcript() {
      return [];
    },
  };
  // A whole read at a cut, the reference each refresh's published rows must equal.
  const whole = async (cut: ReadCut) =>
    (await Array.fromAsync(experiments(cut)))
      .map(({ experimentId, sessionId, startedAt, endedAt }) => ({
        experimentId,
        sessionId,
        startedAt,
        endedAt,
      }))
      .sort((a, b) => a.sessionId.localeCompare(b.sessionId));
  return { sources, asked, whole };
}

const published = (model: Model) =>
  model.db
    .query(
      `SELECT experiment_id AS experimentId, session_id AS sessionId, started_at AS startedAt,
        ended_at AS endedAt FROM experiment_memberships ORDER BY session_id`
    )
    .all();

// A refresh after a full one reads only the experiment members a batch loaded since the previous
// window's end names, and keeps every other member that still overlaps the window, so its rows
// equal a whole read at its cut. Fails if the writer reads every member again, reads a session it
// keeps, keeps one past the window, or reads the changes only from the previous observation, which
// misses a session that started after the previous window and loaded before its observation.
test("a refresh after a full one reads only the experiment members that changed and keeps the others in the window", async () => {
  const model = openModel(":memory:");
  const { sources, asked, whole } = store();
  try {
    await model.refresh(sources, c0, signal());
    expect(published(model)).toEqual(await whole({ ...c0, previous: null }));
    await model.refresh(sources, c1, signal());
    expect(published(model)).toEqual(await whole({ ...c1, previous: null }));
    const changed = [
      ...new Set(
        rows
          .filter(({ loadedAt }) => loadedAt >= c0.to && loadedAt < c1.observedAt)
          .map(({ sessionId }) => sessionId)
      ),
    ].sort();
    expect(asked).toEqual(["every member", changed]);
  } finally {
    model.close();
  }
});

// The keys of members that wait to be added and of held members are kept with the generation; a
// writer from before them publishes without them, so the next refresh reads every member. Fails
// if the writer keys its read on a generation whose writer kept no keys.
test("a generation whose writer kept no experiment keys makes the next refresh read every member", async () => {
  const model = openModel(":memory:");
  const { sources, asked, whole } = store();
  try {
    await model.refresh(sources, c0, signal());
    model.db.run("UPDATE generation SET experiment_keys_generation_id = NULL");
    await model.refresh(sources, c1, signal());
    expect(asked).toEqual(["every member", "every member"]);
    expect(published(model)).toEqual(await whole({ ...c1, previous: null }));
  } finally {
    model.close();
  }
});

// A source that reads another legacy host reads members the last generation never asked for, so
// the refresh after the change reads every member. Fails if the writer keeps the last members
// across a change of the source's hosts.
test("a change of the legacy experiment host makes the next refresh read every member", async () => {
  const model = openModel(":memory:");
  try {
    await model.refresh(store().sources, c0, signal());
    const configured = store({ legacy: "legacy-host" });
    await model.refresh(configured.sources, c1, signal());
    expect(configured.asked).toEqual(["every member"]);
  } finally {
    model.close();
  }
});

// A keyed read costs a fixed amount for each part of sessions, so past a number of sessions it costs
// more than a read of every member. A refresh whose changed, held and waiting members pass that
// number reads every member; one at the number reads by key. Fails if the writer reads by key
// however many sessions it must read again, or reads every member at the number.
test.each([
  [experimentKeyedSessions, "by key"],
  [experimentKeyedSessions + 1, "every member"],
])("a refresh with %i changed members reads them %s", async (count, expected) => {
  const model = openModel(":memory:");
  const asked: (number | "every member")[] = [];
  const sources: Sources = {
    ...store().sources,
    // biome-ignore lint/correctness/useYield: the test reads which sessions are asked for, so the store answers no row.
    async *experiments(cut) {
      asked.push(cut.sessions?.length ?? "every member");
    },
    async *changedSessions() {
      for (let index = 0; index < count; index++) yield { host, sessionId: `changed-${index}` };
    },
  };
  try {
    await model.refresh(sources, c0, signal());
    await model.refresh(sources, c1, signal());
    expect(asked).toEqual(["every member", expected === "by key" ? count : "every member"]);
  } finally {
    model.close();
  }
});
