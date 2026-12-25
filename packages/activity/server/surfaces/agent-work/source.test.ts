import { expect, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { openModel } from "../../model";
import { type Params, type StoreReader, StoreResponseError } from "../../sources/store";
import type { Sources } from "../../sources/types";
import {
  type AgentWorkAggregate,
  type AgentWorkSession,
  readAgentWork,
  readAgentWorkBucketEvidence,
  readAgentWorkEvidence,
} from "./source";
import { migrations, refresh } from "./storage";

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

function fixtureReader(reads: Params[]): StoreReader {
  return async function* (sql, params, decode, readSignal) {
    expect(readSignal).toBe(signal);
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
    } else if (
      sql.includes("FROM transcripts.tool_calls") &&
      sessions === undefined &&
      hosts.includes(other[0])
    ) {
      yield decode({ host: other[0], sessionId: other[1] });
    }
  };
}

test("the normal writer publishes closed, attributed quarters without an individual event table", async () => {
  const model = openModel(":memory:", migrations);
  try {
    const { id } = await model.refresh(modelFixture, cut, signal, refresh(fixtureReader([])));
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
      refresh(fixtureReader([]), path)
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
