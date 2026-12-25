import { expect, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { migrate, openModel } from "../../model";
import { type Params, type StoreReader, StoreResponseError } from "../../sources/store";
import type { Sources } from "../../sources/types";
import { refresh as refreshSurface, migrations as surfaceMigrations } from "./index";
import { publishedAgentWorkWindow } from "./read";
import {
  type AgentWorkAggregate,
  type AgentWorkSession,
  readAgentWork,
  readAgentWorkBucketEvidence,
  readAgentWorkEvidence,
} from "./source";
import { indexKeys, migrations, prepareAgentWorkPart, refresh, sessionHosts } from "./storage";
import { hasCurrentSummaryCells } from "./summary-cell-read";
import { publishSummaries } from "./summary-snapshot";

const quarter = 900_000;
const signal = new AbortController().signal;
const recipient = ["host-a", "session"] as const;
const sender = ["host-b", "ses_sender"] as const;
const other = ["host-b", "session"] as const;
const allSessions = [recipient, sender, other];
const cut = { from: 1, to: 2 * quarter + 1, observedAt: 4 * quarter, previous: null };
const closed = { ...cut, from: quarter, to: 2 * quarter };
const modelDirectory = temporaryDirectories("activity-agent-work");
const silent: StoreReader = async function* () {};

const modelFixture: Sources = {
  async *issues() {
    for (const key of ["DEMO-1", "DEMO-2", "DEMO-3"])
      yield { key, project: "DEMO", title: null, status: null, ancestors: [] };
  },
  async *memberships() {
    for (const [pair, issueKey] of [
      [recipient, "DEMO-1"],
      [sender, "DEMO-2"],
      [other, "DEMO-3"],
    ] as const)
      yield {
        host: pair[0],
        sessionId: pair[1],
        issueKey,
        title: null,
        role: null,
        startedAt: quarter,
        endedAt: 3 * quarter,
        evidence: ["title"],
      };
    yield {
      host: sender[0],
      sessionId: sender[1],
      issueKey: "DEMO-3",
      title: null,
      role: null,
      startedAt: quarter,
      endedAt: 3 * quarter,
      evidence: ["claim"],
      claimPeriods: [{ from: quarter + 30, to: quarter + 35 }],
    };
  },
  async *transcriptSpans() {
    for (const [host, sessionId] of allSessions)
      yield { host, sessionId, from: 0, to: 3 * quarter };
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

const group = {
  host: recipient[0],
  sessionId: recipient[1],
  bucketAt: quarter,
  kind: "command",
  name: "git",
  count: 2,
  timed: 1,
  durationMs: 15,
  outputTokens: null,
  channel: null,
  peerSession: null,
  firstAt: quarter + 20,
  lastAt: quarter + 22,
} as const satisfies AgentWorkAggregate;
const tally: AgentWorkAggregate[] = [
  group,
  { ...group, kind: "model", name: "model-fixture", timed: 0, durationMs: null, outputTokens: 14 },
  {
    ...group,
    kind: "compaction",
    name: "Context compacted",
    count: 1,
    timed: 0,
    durationMs: null,
    lastAt: group.firstAt,
  },
  {
    ...group,
    kind: "message",
    name: sender[1],
    channel: "envoy-agent",
    timed: 0,
    durationMs: null,
    peerSession: sender[1],
  },
  {
    ...group,
    kind: "message",
    name: sender[1],
    channel: "codex-agent",
    timed: 0,
    durationMs: null,
    peerSession: sender[1],
    firstAt: quarter + 29,
    lastAt: quarter + 36,
  },
  {
    ...group,
    kind: "message",
    name: sender[1],
    channel: "dispatch-relay",
    timed: 0,
    durationMs: null,
    peerSession: sender[1],
  },
];

function fixtureReader(reads: Params[], usesSurfaceBudget = false): StoreReader {
  return async function* (sql, params, decode, readSignal) {
    if (usesSurfaceBudget) expect(readSignal?.aborted).toBe(false);
    else expect(readSignal).toBe(signal);
    reads.push(params);
    const hosts = params.hosts as readonly string[];
    const sessions = params.sessions as readonly string[] | undefined;
    const includes = ([host, id]: AgentWorkSession) =>
      hosts.includes(host) && sessions?.includes(id);
    const inside = (at: number) => Number(params.from) <= at && at < Number(params.to);
    if (sql.includes("sumOrNull(f.durationMs)")) {
      const extra = Number(params.observedAt) > cut.observedAt ? { ...group, count: 3 } : group;
      const newlyClosed = {
        ...group,
        host: other[0],
        sessionId: other[1],
        bucketAt: 2 * quarter,
        firstAt: 2 * quarter + 2,
        lastAt: 2 * quarter + 4,
      };
      const rows = [extra, ...tally.slice(1), newlyClosed];
      for (const row of rows) {
        if (
          row.bucketAt >= Number(params.bucketFrom) &&
          inside(row.bucketAt) &&
          includes([row.host, row.sessionId])
        )
          yield decode(row);
      }
    } else if (sql.includes("AS neighbor") || sql.includes("neighborTimes")) {
      yield decode({
        host: recipient[0],
        sessionId: recipient[1],
        at: quarter + 20,
        id: "compact",
        beforeAt: quarter + 19,
        beforeText: "Read",
        afterAt: quarter + 21,
        afterText: "Write",
      });
    } else if (sql.includes("SELECT at, id, piece")) {
      const at = quarter + 20;
      const entries =
        params.kind === "compaction"
          ? [{ at, id: "compaction-compact", piece: "Stored summary" }]
          : [
              { at, id: "command-b", piece: "git status" },
              { at, id: "command-a", piece: "git log" },
            ];
      const limited = entries.filter(
        (entry) => params.hasAfter === 0 || entry.id < String(params.afterId)
      );
      for (const entry of limited.slice(0, Number(params.limit))) yield decode(entry);
    } else if (sql.includes("session_id AS id, title")) {
      if (includes(recipient) && inside(quarter + 50))
        yield decode({
          host: recipient[0],
          sessionId: recipient[1],
          at: quarter + 50,
          id: "child",
          title: null,
          role: "Worker",
          format: "omp",
          endedAt: quarter + 51,
        });
    } else if (sql.includes("AS origin") && includes(recipient)) {
      yield decode({
        host: recipient[0],
        sessionId: recipient[1],
        at: quarter + 85,
        id: "task-return",
        origin: "custom:async-result",
        text: '<task-result id="Worker" status="completed"><output>The build succeeded.</output></task-result>',
      });
    } else if (sql.includes("task_context") && includes([recipient[0], "child"])) {
      yield decode({ detail: "Check the build." });
    } else if (sql.includes("FROM transcripts.tool_calls") && sessions === undefined) {
      if (hosts.includes(recipient[0]) && inside(quarter + 20))
        yield decode({ host: recipient[0], sessionId: recipient[1] });
      if (hosts.includes(other[0]) && inside(2 * quarter + 2))
        yield decode({ host: other[0], sessionId: other[1] });
    }
  };
}

test("the normal writer publishes closed, attributed quarters without an individual event table", async () => {
  const model = openModel(":memory:", migrations);
  try {
    const { id } = await model.refresh(modelFixture, cut, signal, refresh(fixtureReader([], true)));
    expect(
      model.db.query("SELECT name FROM sqlite_schema WHERE name = 'agent_work_events'").get()
    ).toBeNull();
    expect(
      model.db.query("SELECT name FROM sqlite_schema WHERE name = 'agent_work_buckets'").get()
    ).toBeNull();
    expect(
      model.db
        .query("SELECT id,buckets_id,complete_from,complete_to FROM agent_work_generation")
        .get()
    ).toEqual({ id, buckets_id: id, complete_from: quarter, complete_to: 2 * quarter });
    expect(
      model.db
        .query(`SELECT kind,count,timed,duration_ms,output_tokens,first_at,last_at FROM agent_work_activity
      ORDER BY kind`)
        .all()
    ).toEqual([
      {
        kind: "command",
        count: 2,
        timed: 1,
        duration_ms: 15,
        output_tokens: null,
        first_at: quarter + 20,
        last_at: quarter + 22,
      },
      {
        kind: "compaction",
        count: 1,
        timed: 0,
        duration_ms: null,
        output_tokens: null,
        first_at: quarter + 20,
        last_at: quarter + 20,
      },
      {
        kind: "model",
        count: 2,
        timed: 0,
        duration_ms: null,
        output_tokens: 14,
        first_at: quarter + 20,
        last_at: quarter + 22,
      },
    ]);
    expect(
      model.db
        .query(
          "SELECT channel,peer_host,source_issue,target_issue FROM agent_work_deliveries ORDER BY channel"
        )
        .all()
    ).toEqual([
      { channel: "codex-agent", peer_host: sender[0], source_issue: null, target_issue: "DEMO-1" },
      {
        channel: "dispatch-relay",
        peer_host: sender[0],
        source_issue: null,
        target_issue: "DEMO-1",
      },
      {
        channel: "envoy-agent",
        peer_host: sender[0],
        source_issue: "DEMO-2",
        target_issue: "DEMO-1",
      },
    ]);
    expect(
      model.db.query("SELECT child_session,started_at,ended_at FROM agent_work_launches").get()
    ).toEqual({ child_session: "child", started_at: quarter + 50, ended_at: quarter + 51 });
  } finally {
    model.close();
  }
});

test("a restarted writer keeps a retained quarter and discovers just-closed source keys", async () => {
  const path = join(modelDirectory(), "model.sqlite");
  const model = openModel(path, migrations);
  try {
    const oldRanges = { ...cut, from: 0 };
    const first = await model.refresh(
      modelFixture,
      oldRanges,
      signal,
      refresh(fixtureReader([], true), path)
    );
    const oldCount = model.db.query("SELECT count(*) AS n FROM agent_work_activity").get();
    expect(oldCount).toEqual({ n: 3 });
    const reads: Params[] = [];
    const [restarted] = refresh(fixtureReader(reads), path);
    const later = {
      ...cut,
      to: 3 * quarter + 500,
      previous: cut.observedAt,
      observedAt: cut.observedAt + 1,
    };
    const update = await restarted.prepare(later, signal, {
      allSessions,
      changedSessions: [],
      previousGeneration: first.id,
      previousTo: oldRanges.to,
    });
    expect(
      reads.filter(({ bucketFrom }) => bucketFrom !== undefined).map(({ bucketFrom }) => bucketFrom)
    ).toEqual([2 * quarter]);
    expect(() =>
      model.db.transaction(() => {
        update(model.db, "abandoned");
        throw new Error("Abort publication.");
      })()
    ).toThrow("Abort publication.");
    expect(model.db.query("SELECT id FROM agent_work_generation").get()).toEqual({ id: first.id });
    expect(model.db.query("SELECT count(*) AS n FROM agent_work_activity").get()).toEqual(oldCount);
    const [retry] = refresh(fixtureReader([]), path);
    const write = await retry.prepare(later, signal, {
      allSessions,
      changedSessions: [],
      previousGeneration: first.id,
      previousTo: oldRanges.to,
    });
    model.db.transaction(() => write(model.db, "published"))();
    expect(
      model.db
        .query(
          "SELECT host, bucket_at, count FROM agent_work_activity WHERE kind = 'command' ORDER BY bucket_at"
        )
        .all()
    ).toEqual([
      { host: recipient[0], bucket_at: quarter, count: 2 },
      { host: other[0], bucket_at: 2 * quarter, count: 2 },
    ]);
  } finally {
    model.close();
  }
});

test("a classifier upgrade hides prepared names and rebuilds a retained window", async () => {
  const path = join(modelDirectory(), "model.sqlite");
  const model = openModel(
    path,
    surfaceMigrations.filter(({ id }) => id !== "agent-work.007")
  );
  try {
    const first = await model.refresh(
      modelFixture,
      cut,
      signal,
      refreshSurface(fixtureReader([], true))
    );
    const names = model.db.query(
      "SELECT name,count,timed,duration_ms FROM agent_work_activity WHERE kind = 'command'"
    );
    const summaryNames = model.db.query(
      "SELECT DISTINCT name FROM agent_work_summary_cells WHERE kind = 'command'"
    );
    model.db.exec(`UPDATE agent_work_activity SET name = 'cd' WHERE kind = 'command';
      UPDATE agent_work_summary_cells SET name = 'cd' WHERE kind = 'command';`);
    expect(publishedAgentWorkWindow(model.db, first.id)).toEqual({
      from: quarter,
      to: 2 * quarter,
    });
    expect(hasCurrentSummaryCells(model.db, first.id)).toBe(true);
    expect(names.all()).toEqual([{ name: "cd", count: 2, timed: 1, duration_ms: 15 }]);
    expect(summaryNames.all()).toEqual([{ name: "cd" }]);

    migrate(model.db, surfaceMigrations);
    expect(model.current()?.id).toBe(first.id);
    expect(publishedAgentWorkWindow(model.db, first.id)).toBeNull();
    expect(hasCurrentSummaryCells(model.db, first.id)).toBe(false);

    const reads: Params[] = [];
    const [restarted] = refresh(fixtureReader(reads), path);
    const write = await restarted.prepare({ ...cut, previous: first.observedAt }, signal, {
      allSessions,
      changedSessions: [],
      previousGeneration: first.id,
      previousTo: first.to,
    });
    expect(
      reads
        .filter(({ bucketFrom }) => bucketFrom !== undefined)
        .map(({ bucketFrom, hosts, sessions }) => ({ bucketFrom, hosts, sessions }))
    ).toEqual([
      { bucketFrom: quarter, hosts: [recipient[0]], sessions: [recipient[1]] },
      { bucketFrom: quarter, hosts: [sender[0], other[0]], sessions: [sender[1], other[1]] },
    ]);
    const next = await model.refresh(modelFixture, cut, signal, [
      {
        surface: "agent-work",
        async prepare() {
          return (db, id) => {
            write(db, id);
            publishSummaries(db, id, cut.from, cut.to, first.id);
            return undefined;
          };
        },
      },
    ]);
    expect(next.id).not.toBe(first.id);
    expect(publishedAgentWorkWindow(model.db, next.id)).toEqual({ from: quarter, to: 2 * quarter });
    expect(hasCurrentSummaryCells(model.db, next.id)).toBe(true);
    expect(names.all()).toEqual([{ name: "git", count: 2, timed: 1, duration_ms: 15 }]);
    expect(summaryNames.all()).toEqual([{ name: "git" }]);
  } finally {
    model.close();
  }
});

test("opens only the admitted bucket and raw cursor and reads one selected launch", async () => {
  const reads: Params[] = [];
  const store = fixtureReader(reads);
  const request = {
    host: recipient[0],
    sessionId: recipient[1],
    bucketAt: quarter,
    kind: "command" as const,
    name: "git",
    channel: null,
    after: null,
    limit: 1,
  };
  const first = await readAgentWorkBucketEvidence(store, closed, request, signal);
  expect(first.rows.map(({ id, detail }) => ({ id, detail }))).toEqual([
    { id: "command-b", detail: "git status" },
  ]);
  const second = await readAgentWorkBucketEvidence(
    store,
    closed,
    { ...request, after: first.next },
    signal
  );
  expect(second.rows.map(({ id }) => id)).toEqual(["command-a"]);
  const compaction = await readAgentWorkBucketEvidence(
    store,
    closed,
    { ...request, kind: "compaction", name: "Context compacted" },
    signal
  );
  expect(compaction.rows[0]).toMatchObject({
    detail: "Stored summary",
    before: { at: quarter + 19, text: "Read" },
    after: { at: quarter + 21, text: "Write" },
  });
  expect(
    reads.every(
      ({ hosts, sessions }) =>
        JSON.stringify(hosts) === JSON.stringify([recipient[0]]) &&
        JSON.stringify(sessions) === JSON.stringify([recipient[1]])
    )
  ).toBe(true);
  const launch = await readAgentWorkEvidence(
    store,
    closed,
    {
      host: recipient[0],
      sessionId: recipient[1],
      at: quarter + 50,
      kind: "subagent",
      id: "subagent-child",
      childSession: "child",
    },
    signal
  );
  expect(launch).toEqual({
    detail: "Check the build.",
    result: "The build succeeded.",
    before: null,
    after: null,
  });
  const n = reads.length;
  expect(
    await readAgentWorkBucketEvidence(store, closed, { ...request, bucketAt: quarter + 1 }, signal)
  ).toEqual({ rows: [], next: null });
  expect(reads.length).toBe(n);
});

test("rejects transcript text crossing the aggregate boundary and rejects invalid session keys", async () => {
  const faulty: StoreReader = async function* (sql, _params, decode) {
    if (sql.includes("sumOrNull(f.durationMs)")) yield decode({ ...group, detail: "git status" });
  };
  const [step] = refresh(faulty);
  await expect(
    step.prepare(cut, signal, { allSessions: [recipient], changedSessions: [] })
  ).rejects.toThrow("invalid Agent work");
  const [clean] = refresh(silent);
  await expect(
    clean.prepare(cut, signal, { allSessions: [["", "session"]], changedSessions: [] })
  ).rejects.toThrow("nonempty host and session");
});

test("splits only over-budget aggregate batches that have returned no rows", async () => {
  const calls: number[] = [];
  let partial = false;
  const store: StoreReader = async function* (_sql, params, decode, _signal, seconds) {
    const sessions = params.sessions as readonly string[];
    calls.push(sessions.length);
    expect(seconds).toBe(30);
    if (!partial && sessions.length > 1) throw new StoreResponseError(500, 241);
    yield decode({ ...group, sessionId: sessions[0] });
    if (partial) throw new StoreResponseError(500, 241);
  };
  const keys = [recipient, [recipient[0], "second"]] as const;
  expect(
    (await Array.fromAsync(readAgentWork(store, closed, keys, signal))).map(
      ({ sessionId }) => sessionId
    )
  ).toEqual([recipient[1], "second"]);
  expect(calls).toEqual([2, 1, 1]);
  calls.length = 0;
  partial = true;
  await expect(Array.fromAsync(readAgentWork(store, closed, keys, signal))).rejects.toThrow(
    "ClickHouse 241"
  );
  expect(calls).toEqual([2]);
});

test("a membership-only change refreshes attribution and records both endpoints without fetching transcript facts", async () => {
  const model = openModel(":memory:", migrations);
  try {
    const reads: Params[] = [];
    const [step] = refresh(fixtureReader(reads, true));
    const first = await model.refresh(modelFixture, cut, signal, [step]);
    reads.length = 0;
    const write = await step.prepare(
      { ...cut, previous: cut.observedAt, observedAt: cut.observedAt + 1 },
      signal,
      {
        allSessions,
        changedSessions: [sender],
        previousGeneration: first.id,
        previousTo: cut.to,
      },
      model.db
    );
    expect(reads.some(({ bucketFrom }) => bucketFrom !== undefined)).toBe(false);
    model.db.transaction(() => {
      model.db.run(
        "DELETE FROM memberships WHERE issue_key = 'DEMO-2' AND host = ? AND session_id = ?",
        [...sender]
      );
      model.db.run(
        "UPDATE generation SET id = ?1, session_spans_generation_id = ?1, membership_claims_generation_id = ?1",
        ["membership-only"]
      );
      write(model.db, "membership-only");
    })();
    expect(
      model.db
        .query("SELECT source_issue FROM agent_work_deliveries WHERE channel = 'envoy-agent'")
        .get()
    ).toEqual({ source_issue: null });
    expect(model.db.query("SELECT * FROM agent_work_refresh_sessions").all()).toEqual([
      { host: sender[0], session_id: sender[1] },
    ]);
    expect(model.db.query("SELECT * FROM agent_work_refresh_quarters ORDER BY host").all()).toEqual(
      [
        { host: recipient[0], session_id: recipient[1], bucket_at: quarter },
        { host: sender[0], session_id: sender[1], bucket_at: quarter },
      ]
    );
  } finally {
    model.close();
  }
});

test("keeps the prefix, records both moved quarters, and deletes a reset session with no replacements", async () => {
  const model = openModel(":memory:", migrations);
  const base = { from: 0, to: 5 * quarter, observedAt: 6 * quarter };
  const oldRows = [
    { ...group, bucketAt: 0, firstAt: 10, lastAt: 20 },
    { ...group, bucketAt: quarter, firstAt: quarter + 10, lastAt: quarter + 20 },
    { ...group, bucketAt: 2 * quarter, firstAt: 2 * quarter + 10, lastAt: 2 * quarter + 20 },
  ];
  let phase = "cold";
  const suffixes: unknown[] = [];
  const store: StoreReader = async function* (sql, params, decode) {
    if (sql.includes("sumOrNull(f.durationMs)")) {
      if (!(params.hosts as readonly string[]).includes(recipient[0])) return;
      if (phase !== "cold") suffixes.push(params.suffixes);
      const rows =
        phase === "cold"
          ? oldRows
          : phase === "moved"
            ? [
                ...oldRows.slice(0, 1),
                oldRows[2],
                {
                  ...group,
                  bucketAt: 3 * quarter,
                  firstAt: 3 * quarter + 10,
                  lastAt: 3 * quarter + 20,
                },
              ]
            : [];
      for (const row of rows)
        if (row && row.bucketAt >= Number(params.bucketFrom)) yield decode(row);
    } else if (sql.includes("max(whole) AS wholeSession") && phase === "moved") {
      yield decode({
        host: recipient[0],
        sessionId: recipient[1],
        earliestAt: quarter + 10,
        wholeSession: 0,
        launchTouched: 0,
      });
    } else if (sql.includes("FROM transcripts.resets FINAL")) {
      expect(params.hosts).toEqual(["host-a", "host-b"]);
      if (phase === "reset") yield decode({ host: recipient[0], sessionId: recipient[1] });
    }
  };
  try {
    const [step] = refresh(store);
    const cold = await model.refresh(modelFixture, base, signal, [step]);
    phase = "moved";
    const later = { ...base, observedAt: base.observedAt + 1, previous: base.observedAt };
    const warm = await step.prepare(
      later,
      signal,
      {
        allSessions,
        changedSessions: [recipient],
        previousGeneration: cold.id,
        previousTo: base.to,
      },
      model.db
    );
    model.db.transaction(() => {
      warm(model.db, "moved");
      model.db.run("UPDATE generation SET id = 'moved', observed_at = ?", [later.observedAt]);
    })();
    expect(suffixes).toEqual([[quarter]]);
    expect(
      model.db.query("SELECT bucket_at FROM agent_work_activity ORDER BY bucket_at").all()
    ).toEqual([{ bucket_at: 0 }, { bucket_at: 2 * quarter }, { bucket_at: 3 * quarter }]);
    expect(
      model.db.query("SELECT bucket_at FROM agent_work_refresh_quarters ORDER BY bucket_at").all()
    ).toEqual([{ bucket_at: quarter }, { bucket_at: 3 * quarter }]);
    phase = "reset";
    const next = await step.prepare(
      { ...later, observedAt: later.observedAt + 1, previous: later.observedAt },
      signal,
      {
        allSessions,
        changedSessions: [],
        previousGeneration: "moved",
        previousTo: base.to,
      },
      model.db
    );
    model.db.transaction(() => next(model.db, "reset"))();
    expect(suffixes).toEqual([[quarter], [0]]);
    expect(model.db.query("SELECT * FROM agent_work_activity").all()).toEqual([]);
    expect(
      model.db.query("SELECT bucket_at FROM agent_work_refresh_quarters ORDER BY bucket_at").all()
    ).toEqual([{ bucket_at: 0 }, { bucket_at: 2 * quarter }, { bucket_at: 3 * quarter }]);
  } finally {
    model.close();
  }
});

test("a displaced archived receipt replaces the first surviving replay and leaves the earlier retained bucket intact", async () => {
  const path = join(modelDirectory(), "model.sqlite");
  const model = openModel(path, migrations);
  const base = { from: 0, to: 5 * quarter, observedAt: 6 * quarter };
  let phase = "cold";
  const suffixes: unknown[] = [];
  const archived = {
    ...group,
    kind: "message",
    channel: "envoy-agent",
    peerSession: sender[1],
    timed: 0,
    durationMs: null,
    bucketAt: 0,
    firstAt: 45,
    lastAt: 55,
    count: 1,
  };
  const surviving = {
    ...archived,
    bucketAt: 2 * quarter,
    firstAt: 2 * quarter + 10,
    lastAt: 2 * quarter + 10,
  };
  const store: StoreReader = async function* (sql, params, decode) {
    if (sql.includes("sumOrNull(f.durationMs)")) {
      if (!(params.hosts as readonly string[]).includes(recipient[0])) return;
      if (phase === "archive") suffixes.push(params.suffixes);
      const rows = phase === "cold" ? [group, archived] : [surviving];
      for (const row of rows) if (row.bucketAt >= Number(params.bucketFrom)) yield decode(row);
    } else if (sql.includes("min(retained.at)")) {
      expect(params.sessions).toEqual([recipient[1]]);
      yield decode({ host: recipient[0], sessionId: recipient[1], earliestAt: surviving.firstAt });
    }
  };
  try {
    const [step] = refresh(store, path);
    const first = await model.refresh(modelFixture, base, signal, [step]);
    phase = "archive";
    const late = await step.prepare(
      { ...base, from: quarter, previous: base.observedAt, observedAt: base.observedAt + 1 },
      signal,
      { allSessions, changedSessions: [], previousGeneration: first.id, previousTo: base.to }
    );
    model.db.transaction(() => {
      model.db.run(
        "UPDATE generation SET id = ?1, session_spans_generation_id = ?1, membership_claims_generation_id = ?1",
        ["new"]
      );
      late(model.db, "new");
    })();
    expect(suffixes).toEqual([[2 * quarter]]);
    expect(model.db.query("SELECT bucket_at FROM agent_work_activity").all()).toEqual([
      { bucket_at: quarter },
    ]);
    expect(model.db.query("SELECT bucket_at FROM agent_work_deliveries").all()).toEqual([
      { bucket_at: 2 * quarter },
    ]);
    expect(
      model.db
        .query(
          "SELECT bucket_at, count(*) n FROM agent_work_refresh_quarters GROUP BY bucket_at ORDER BY bucket_at"
        )
        .all()
    ).toEqual([
      { bucket_at: 0, n: 2 },
      { bucket_at: 2 * quarter, n: 2 },
    ]);
  } finally {
    model.close();
  }
});

const mirroredSender = [recipient[0], sender[1]] as const;

function mirroredFixture(includesMirror: () => boolean, changed: () => boolean): Sources {
  return {
    ...modelFixture,
    async *memberships(range, signal) {
      yield* modelFixture.memberships(range, signal);
      if (includesMirror())
        yield {
          host: mirroredSender[0],
          sessionId: mirroredSender[1],
          issueKey: "DEMO-1",
          title: null,
          role: null,
          startedAt: quarter,
          endedAt: 3 * quarter,
          evidence: ["title"],
        };
    },
    async *transcriptSpans(range) {
      const keys =
        range.sessions ??
        (includesMirror() ? [...allSessions, mirroredSender] : allSessions).map(
          ([host, sessionId]) => ({ host, sessionId })
        );
      for (const { host, sessionId } of keys) yield { host, sessionId, from: 0, to: 3 * quarter };
    },
    async *changedSessions() {
      if (changed()) yield { host: mirroredSender[0], sessionId: mirroredSender[1] };
    },
  };
}

const directDelivery = `SELECT count, peer_session, peer_host, source_issue, target_issue
  FROM agent_work_deliveries WHERE channel = 'envoy-agent'`;
const ambiguousDelivery = {
  count: 2,
  peer_session: sender[1],
  peer_host: null,
  source_issue: null,
  target_issue: "DEMO-1",
};

test("a mirrored sender stays unresolved even when one copy shares the recipient host", async () => {
  const model = openModel(":memory:", migrations);
  try {
    await model.refresh(
      mirroredFixture(
        () => true,
        () => false
      ),
      cut,
      signal,
      refresh(fixtureReader([], true))
    );
    expect(model.db.query(directDelivery).get()).toEqual(ambiguousDelivery);
  } finally {
    model.close();
  }
});

test("warm attribution clears the sender host when a mirror appears or was previously resolved", async () => {
  const model = openModel(":memory:", migrations);
  const reads: Params[] = [];
  const steps = refresh(fixtureReader(reads, true));
  let hasMirror = false;
  let addedMirror = false;
  const fixture = mirroredFixture(
    () => hasMirror,
    () => addedMirror
  );
  try {
    await model.refresh(fixture, cut, signal, steps);
    expect(model.db.query(directDelivery).get()).toEqual({
      ...ambiguousDelivery,
      peer_host: sender[0],
      source_issue: "DEMO-2",
    });
    hasMirror = true;
    addedMirror = true;
    await model.refresh(fixture, { ...cut, observedAt: cut.observedAt + 1 }, signal, steps);
    expect(model.db.query(directDelivery).get()).toEqual(ambiguousDelivery);

    model.db.run(
      `UPDATE agent_work_deliveries SET peer_host = ?, source_issue = target_issue
      WHERE channel = 'envoy-agent'`,
      [mirroredSender[0]]
    );
    addedMirror = false;
    reads.length = 0;
    await model.refresh(fixture, { ...cut, observedAt: cut.observedAt + 2 }, signal, steps);
    expect(model.db.query(directDelivery).get()).toEqual(ambiguousDelivery);
    expect(reads.some(({ bucketFrom }) => bucketFrom !== undefined)).toBe(false);
  } finally {
    model.close();
  }
});

test("a fill groups interleaved native keys into host-local capture batches", async () => {
  const keys = Array.from(
    { length: 200 },
    (_, index) =>
      [
        ["host-a", `session-${index}`],
        ["host-b", `session-${index}`],
      ] as const
  ).flat();
  const observed: [string, number][] = [];
  const store: StoreReader = async function* (sql, params, decode) {
    if (sql.includes("namedTallies")) {
      const hosts = params.hosts as string[];
      const sessions = params.sessions as string[];
      const host = hosts[0];
      expect(hosts.every((value) => value === host)).toBe(true);
      observed.push([host as string, sessions.length]);
      for (const sessionId of sessions) yield decode({ ...group, host, sessionId });
    } else if (
      sql.includes("SELECT DISTINCT host, session_id AS sessionId FROM transcripts.messages")
    ) {
      for (const [host, sessionId] of keys) yield decode({ host, sessionId });
    }
  };
  const part = await prepareAgentWorkPart(
    store,
    closed,
    closed,
    indexKeys(keys),
    sessionHosts(keys),
    signal
  );
  expect(part.keyCount).toBe(400);
  expect(part.rowCount).toBe(400);
  expect(observed.sort()).toEqual([
    ["host-a", 200],
    ["host-b", 200],
  ]);
});
