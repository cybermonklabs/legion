import { expect, test } from "bun:test";
import {
  type ExperimentMembership,
  experimentKeyedSessions,
  type LabelTie,
} from "../sources/experiments";
import type { ReadCut, Sources } from "../sources/types";
import { type Model, openModel } from "./index";

const signal = () => new AbortController().signal;
const host = "linux-experiments";
const c0 = { from: 0, to: 100, observedAt: 200 };
const c1 = { from: 20, to: 150, observedAt: 300 };

type Row = {
  sessionId: string;
  experimentId: string;
  startedAt: number;
  endedAt: number | null;
  loadedAt: number;
};
const rows: Row[] = [
  { sessionId: "kept", experimentId: "exp-1", startedAt: 30, endedAt: 90, loadedAt: 50 },
  { sessionId: "leaves", experimentId: "exp-1", startedAt: 5, endedAt: 15, loadedAt: 20 },
  { sessionId: "grows", experimentId: "exp-1", startedAt: 40, endedAt: 60, loadedAt: 60 },
  { sessionId: "grows", experimentId: "exp-1", startedAt: 40, endedAt: 140, loadedAt: 250 },
  { sessionId: "moved", experimentId: "exp-1", startedAt: 30, endedAt: 80, loadedAt: 40 },
  { sessionId: "moved", experimentId: "exp-2", startedAt: 30, endedAt: 80, loadedAt: 270 },
  { sessionId: "fresh", experimentId: "exp-1", startedAt: 120, endedAt: 130, loadedAt: 260 },
  { sessionId: "between", experimentId: "exp-1", startedAt: 110, endedAt: 115, loadedAt: 150 },
];

function store(
  config: { legacy: string | null; root?: string } = { legacy: null },
  stored: readonly Row[] = rows
) {
  const asked: (string[] | "every member")[] = [];
  const sessionIds = [...new Set(stored.map(({ sessionId }) => sessionId))];
  const observed = (cut: ReadCut) => cut.observedAt ?? cut.to;
  async function* experiments(cut: ReadCut): AsyncGenerator<ExperimentMembership> {
    for (const sessionId of sessionIds) {
      if (cut.sessions && !cut.sessions.some((key) => key.sessionId === sessionId)) continue;
      const newest = stored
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
    experimentDefinition: JSON.stringify(config),
    async *changedSessions(cut) {
      for (const sessionId of sessionIds)
        if (
          stored.some(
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

test("a refresh that reads only changed members reads every label row again, with its ties", async () => {
  const model = openModel(":memory:");
  const { sources } = store();
  const pathRows = sources.experiments;
  let ties: LabelTie[] = [
    { issueKey: "ACME-1", role: "worker", startedAt: 30, endedAt: 50 },
    { issueKey: "ACME-2", role: "builder", startedAt: 70, endedAt: 90 },
  ];
  // As the store's label read does, the label rows come whole whichever sessions are asked for.
  sources.experiments = async function* (cut, readSignal, onSessionRow) {
    if (pathRows) yield* pathRows(cut, readSignal, onSessionRow);
    if (ties.length > 0)
      yield {
        experimentId: "ACME/experiment:exp-a",
        host,
        sessionId: "kept",
        title: null,
        role: "builder",
        startedAt: Math.min(...ties.map(({ startedAt }) => startedAt)),
        endedAt: Math.max(...ties.map(({ endedAt }) => endedAt ?? 0)),
        evidence: "issue_label",
        ties,
      };
  };
  const labelled = () => ({
    rows: model.db
      .query(
        "SELECT experiment_id, session_id, started_at, ended_at FROM experiment_memberships WHERE instr(experiment_id, '/') > 0"
      )
      .values(),
    ties: model.db
      .query(
        "SELECT issue_key, role, started_at, ended_at FROM experiment_label_ties ORDER BY issue_key"
      )
      .values(),
  });
  try {
    await model.refresh(sources, c0, signal());
    await model.refresh(sources, c1, signal());
    expect(labelled()).toEqual({
      rows: [["ACME/experiment:exp-a", "kept", 30, 90]],
      ties: [
        ["ACME-1", "worker", 30, 50],
        ["ACME-2", "builder", 70, 90],
      ],
    });
    // ACME-2 loses the label, and no session changes.
    ties = ties.slice(0, 1);
    await model.refresh(sources, { ...c1, observedAt: c1.observedAt + 1 }, signal());
    expect(labelled()).toEqual({
      rows: [["ACME/experiment:exp-a", "kept", 30, 50]],
      ties: [["ACME-1", "worker", 30, 50]],
    });
    expect(
      model.db.query("SELECT experiment_label_ties_generation_id = id FROM generation").values()
    ).toEqual([[1]]);
  } finally {
    model.close();
  }
});

test.each([
  "experiment_keys_generation_id",
  "experiment_cut_notes_generation_id",
  "waiting_rows_generation_id",
])("a generation without %s makes the next refresh read every member", async (stamp) => {
  const model = openModel(":memory:");
  const { sources, asked, whole } = store();
  try {
    await model.refresh(sources, c0, signal());
    model.db.run(`UPDATE generation SET ${stamp} = NULL`);
    await model.refresh(sources, c1, signal());
    expect(asked).toEqual(["every member", "every member"]);
    expect(published(model)).toEqual(await whole({ ...c1, previous: null }));
  } finally {
    model.close();
  }
});

test.each([
  [{ legacy: "legacy-host", root: "/trials/old" }, { legacy: null }],
  [
    { legacy: "legacy-host", root: "/trials/old" },
    { legacy: "other-host", root: "/trials/old" },
  ],
  [
    { legacy: "legacy-host", root: "/trials/old" },
    { legacy: "legacy-host", root: "/trials/new" },
  ],
])(
  "a change of the legacy source from %j to %j makes the next refresh read every member",
  async (first, second) => {
    const model = openModel(":memory:");
    try {
      await model.refresh(store(first).sources, c0, signal());
      const configured = store(second);
      await model.refresh(configured.sources, c1, signal());
      expect(configured.asked).toEqual(["every member"]);
    } finally {
      model.close();
    }
  }
);

test("the saved generation's experiment source is the source's only for the same definition", async () => {
  const model = openModel(":memory:");
  const first = store({ legacy: "legacy-host", root: "/trials/old" }).sources;
  try {
    expect(model.sameExperimentSource(first)).toBe(false);
    await model.refresh(first, c0, signal());
    expect(model.sameExperimentSource(first)).toBe(true);
    expect(
      model.sameExperimentSource(store({ legacy: "legacy-host", root: "/trials/new" }).sources)
    ).toBe(false);
    model.db.run("UPDATE generation SET waiting_rows_generation_id = NULL");
    expect(model.sameExperimentSource(first)).toBe(false);
  } finally {
    model.close();
  }
});

test("a source that states no definition is read whole on every refresh", async () => {
  const model = openModel(":memory:");
  const { sources, asked, whole } = store();
  try {
    await model.refresh({ ...sources, experimentDefinition: undefined }, c0, signal());
    await model.refresh({ ...sources, experimentDefinition: undefined }, c1, signal());
    expect(asked).toEqual(["every member", "every member"]);
    expect(published(model)).toEqual(await whole({ ...c1, previous: null }));
  } finally {
    model.close();
  }
});

test("a session that waits to be added is read again only when a batch of it loaded", async () => {
  const waitingRows: Row[] = [
    { sessionId: "old", experimentId: "exp-1", startedAt: 30, endedAt: 90, loadedAt: 50 },
    { sessionId: "w-a", experimentId: "exp-1", startedAt: 105, endedAt: 120, loadedAt: 120 },
    { sessionId: "w-b", experimentId: "exp-1", startedAt: 105, endedAt: 125, loadedAt: 110 },
    { sessionId: "w-c", experimentId: "exp-1", startedAt: 105, endedAt: 115, loadedAt: 105 },
    { sessionId: "w-a", experimentId: "exp-2", startedAt: 105, endedAt: 120, loadedAt: 350 },
  ];
  const c2 = { from: 40, to: 200, observedAt: 400 };
  const model = openModel(":memory:");
  const { sources, asked, whole } = store({ legacy: null }, waitingRows);
  try {
    await model.refresh(sources, c0, signal());
    await model.refresh(sources, c1, signal(), [], { newMemberLimit: 1 });
    const sessionsOf = (table: string) =>
      model.db.query(`SELECT session_id FROM ${table} ORDER BY 1`).values();
    expect(sessionsOf("experiment_memberships")).toEqual([["old"], ["w-b"]]);
    expect(sessionsOf("waiting_members")).toEqual([["w-a"], ["w-c"]]);
    await model.refresh(sources, c2, signal());
    expect(asked).toEqual(["every member", ["w-a", "w-b", "w-c"], ["w-a"]]);
    expect(published(model)).toEqual(await whole({ ...c2, previous: null }));
  } finally {
    model.close();
  }
});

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
