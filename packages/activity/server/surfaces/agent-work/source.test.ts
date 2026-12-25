import { Database } from "bun:sqlite";
import { expect, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { createHandler } from "../../http";
import type { WriteGeneration } from "../../model";
import { type Params, type StoreReader, StoreResponseError } from "../../sources/store";
import type { Sources } from "../../sources/types";
import { registerSurfaces } from "../../surface-registry";
import * as timeline from "../timeline";
import * as agentWork from "./index";
import { readAgentWork, readAgentWorkEvidence } from "./source";
import { migrations, refresh } from "./storage";

const signal = new AbortController().signal;
const allSessions = [
  ["host-a", "session"],
  ["host-b", "session"],
  ["host-b", "ses_sender"],
] as const;
const cut = { from: 0, to: 100, observedAt: 200, previous: null };

function fixtureReader(reads: Params[]): StoreReader {
  const metadata = {
    peerSession: null,
    peerHost: null,
    channel: null,
    durationMs: null,
    outputTokens: null,
  };
  const facts = [
    {
      ...metadata,
      host: "host-b",
      at: 10,
      id: "command-2",
      kind: "command",
      name: "git",
      durationMs: "3",
    },
    { ...metadata, host: "host-a", at: 20, id: "command-1", kind: "command", name: "sleep" },
    {
      ...metadata,
      host: "host-a",
      at: 25,
      id: "model-1",
      kind: "model",
      name: "model-example",
      outputTokens: "31",
    },
    {
      ...metadata,
      host: "host-a",
      at: 25,
      id: "model-1",
      kind: "model",
      name: "model-example",
      outputTokens: "31",
    },
    {
      ...metadata,
      host: "host-a",
      at: 30,
      id: "message-envoy-first-0",
      kind: "message",
      name: "Unknown sender",
      channel: "envoy",
    },
    {
      ...metadata,
      host: "host-a",
      at: 30,
      id: "message-envoy-second-0",
      kind: "message",
      name: "ses_sender",
      channel: "envoy-agent",
      peerSession: "ses_sender",
    },
    {
      ...metadata,
      host: "host-a",
      at: 32,
      id: "message-alias",
      kind: "message",
      name: "Reviewer (unresolved)",
      channel: "irc",
    },
    {
      ...metadata,
      host: "host-a",
      at: 35,
      id: "compaction-compact",
      kind: "compaction",
      name: "Context compacted",
    },
  ];
  return async function* (sql, params, decode, readSignal) {
    expect(readSignal).toBe(signal);
    reads.push(params);
    const hosts = params.hosts as readonly string[];
    const sessions = params.sessions as readonly string[] | undefined;
    const visible = ({ host, at }: { host: string; at: number }) =>
      hosts.includes(host) && at >= Number(params.from) && at < Number(params.to);
    if (sql.includes("entryId AS id")) {
      for (const row of facts) {
        if (visible(row) && sessions?.includes("session"))
          yield decode({ ...row, sessionId: "session" });
      }
    } else if (sql.includes("AS beforeAt")) {
      yield decode({
        host: "host-a",
        sessionId: "session",
        at: 35,
        id: "compact",
        beforeAt: 33,
        beforeText: "Read",
        afterAt: 36,
        afterText: "Write",
      });
    } else if (sql.includes("captureId IN")) {
      if (params.eventAt === 35)
        yield decode({
          host: "host-a",
          sessionId: "session",
          at: 35,
          id: "compact",
          channel: "compaction",
          text: "Summary",
        });
    } else if (sql.includes("session_id AS id, title")) {
      const row = {
        host: "host-a",
        sessionId: "session",
        at: 40,
        id: "child",
        title: null,
        role: "Worker",
        format: "omp",
      };
      if (visible(row) && sessions?.includes("session")) yield decode(row);
    } else if (sql.includes("AS origin") && Number(params.observedAt) >= 250) {
      yield decode({
        host: "host-a",
        sessionId: "session",
        at: 85,
        id: "task-return",
        origin: "custom:async-result",
        text: '<task-result id="Worker" status="completed"><output>The build succeeded.</output></task-result>',
      });
    } else if (
      sql.includes("AS parentSession") &&
      hosts.includes("host-a") &&
      sessions?.includes("child")
    ) {
      yield decode({ host: "host-a", sessionId: "child", parentSession: "session" });
    } else if (sql.includes("task_context") && sessions?.includes("child")) {
      yield decode({ detail: "Check the build." });
    }
  };
}

test("publishes keyed evidence and replaces only dirty sessions after the initial publication", async () => {
  using db = new Database(":memory:");
  const reads: Params[] = [];
  const [step] = refresh(fixtureReader(reads));
  for (const migration of migrations) db.run(migration.sql);
  db.run("CREATE TABLE generation (id TEXT)");
  db.run("INSERT INTO generation VALUES ('before-start')");
  const apply = (id: string, write: WriteGeneration) =>
    db.transaction(() => {
      write(db, id);
      db.run("UPDATE generation SET id = ?", [id]);
    })();
  const first = await step.prepare({ ...cut, previous: 150 }, signal, {
    allSessions,
    changedSessions: [],
    previousGeneration: "before-start",
  });
  apply("first", first);
  expect(reads.length).toBeGreaterThan(0);
  expect(db.query("SELECT id FROM agent_work_generation").get()).toEqual({ id: "first" });
  expect(
    db
      .query(`SELECT host, kind, name, duration_ms, output_tokens, peer_session, peer_host
    FROM agent_work_events ORDER BY at, id`)
      .all()
  ).toEqual([
    {
      host: "host-b",
      kind: "command",
      name: "git",
      duration_ms: 3,
      output_tokens: null,
      peer_session: null,
      peer_host: null,
    },
    {
      host: "host-a",
      kind: "command",
      name: "sleep",
      duration_ms: null,
      output_tokens: null,
      peer_session: null,
      peer_host: null,
    },
    {
      host: "host-a",
      kind: "model",
      name: "model-example",
      duration_ms: null,
      output_tokens: 31,
      peer_session: null,
      peer_host: null,
    },
    {
      host: "host-a",
      kind: "message",
      name: "Unknown sender",
      duration_ms: null,
      output_tokens: null,
      peer_session: null,
      peer_host: null,
    },
    {
      host: "host-a",
      kind: "message",
      name: "ses_sender",
      duration_ms: null,
      output_tokens: null,
      peer_session: "ses_sender",
      peer_host: "host-b",
    },
    {
      host: "host-a",
      kind: "message",
      name: "Reviewer (unresolved)",
      duration_ms: null,
      output_tokens: null,
      peer_session: null,
      peer_host: null,
    },
    {
      host: "host-a",
      kind: "compaction",
      name: "Context compacted",
      duration_ms: null,
      output_tokens: null,
      peer_session: null,
      peer_host: null,
    },
    {
      host: "host-a",
      kind: "subagent",
      name: "Worker",
      duration_ms: null,
      output_tokens: null,
      peer_session: "child",
      peer_host: "host-a",
    },
  ]);
  expect(db.query("SELECT result FROM agent_work_events WHERE kind = 'subagent'").get()).toEqual({
    result: null,
  });
  expect(
    db.query("SELECT before_at, after_at FROM agent_work_events WHERE kind = 'compaction'").get()
  ).toEqual({ before_at: null, after_at: null });
  expect(
    db
      .query(
        "SELECT count,timed,duration_ms,output_tokens FROM agent_work_buckets WHERE kind='model'"
      )
      .get()
  ).toEqual({ count: 1, timed: 0, duration_ms: null, output_tokens: 31 });
  expect(
    db
      .query(
        "SELECT count,timed,duration_ms,output_tokens FROM agent_work_buckets WHERE name='git'"
      )
      .get()
  ).toEqual({ count: 1, timed: 1, duration_ms: 3, output_tokens: null });
  const opened = await readAgentWorkEvidence(
    fixtureReader([]),
    cut,
    { host: "host-a", sessionId: "session", at: 35, id: "compaction-compact", kind: "compaction" },
    signal
  );
  expect(opened).toEqual({
    detail: "Summary",
    result: null,
    before: { at: 33, text: "Read" },
    after: { at: 36, text: "Write" },
  });

  reads.length = 0;
  const next = await step.prepare({ ...cut, from: 15, previous: 200, observedAt: 250 }, signal, {
    allSessions,
    changedSessions: [["host-a", "child"]],
    previousGeneration: "first",
    previousTo: 100,
  });
  apply("next", next);
  expect(db.query("SELECT result FROM agent_work_events WHERE kind = 'subagent'").get()).toEqual({
    result: null,
  });
  const openedChild = await readAgentWorkEvidence(
    fixtureReader([]),
    { ...cut, observedAt: 250 },
    { host: "host-a", sessionId: "session", at: 40, id: "subagent-child", kind: "subagent" },
    signal
  );
  expect(openedChild).toEqual({
    detail: "Check the build.",
    result: "The build succeeded.",
    before: null,
    after: null,
  });
  expect(db.query("SELECT host FROM agent_work_events WHERE host = 'host-b'").all()).toEqual([]);
  expect(
    db.query("SELECT count(*) AS n FROM agent_work_buckets WHERE host='host-b'").get()
  ).toEqual({ n: 0 });
  expect(db.query("SELECT name FROM agent_work_events WHERE kind = 'model'").get()).toEqual({
    name: "model-example",
  });

  const pruned = await step.prepare({ ...cut, from: 15, previous: 250, observedAt: 300 }, signal, {
    allSessions: [allSessions[1]],
    changedSessions: [allSessions[0]],
    previousGeneration: "next",
    previousTo: 100,
  });
  apply("pruned", pruned);
  expect(db.query("SELECT host FROM agent_work_events").all()).toEqual([]);
  expect(db.query("SELECT id FROM agent_work_generation").get()).toEqual({ id: "pruned" });

  const rollbackCut = { ...cut, previous: 300, observedAt: 300, from: 15 };
  const rollbackKeys = {
    allSessions,
    changedSessions: [],
    previousGeneration: "pruned",
    previousTo: 100,
  };
  const rolledBack = await step.prepare(rollbackCut, signal, rollbackKeys);
  expect(() =>
    db.transaction(() => {
      rolledBack(db, "abandoned");
      throw new Error("Abandon publication.");
    })()
  ).toThrow("Abandon publication.");
  expect(db.query("SELECT id FROM agent_work_generation").get()).toEqual({ id: "pruned" });
  const retried = await step.prepare(rollbackCut, signal, rollbackKeys);
  apply("retried", retried);
  expect(db.query("SELECT name FROM agent_work_events WHERE kind = 'model'").get()).toEqual({
    name: "model-example",
  });

  await expect(
    step.prepare(cut, signal, { allSessions: [["", "session"]], changedSessions: [] })
  ).rejects.toThrow("Agent work requires nonempty host and session keys.");
  expect(db.query("SELECT id FROM agent_work_generation").get()).toEqual({ id: "retried" });
});

test("a registered writer publishes Agent work for the keys of its generation", async () => {
  const sources: Sources = {
    async *issues() {
      yield { key: "DEMO-1", project: "DEMO", title: null, status: null, ancestors: [] };
    },
    async *memberships() {
      yield {
        issueKey: "DEMO-1",
        host: "host-a",
        sessionId: "session",
        title: null,
        role: null,
        startedAt: 0,
        endedAt: 90,
        evidence: ["title"],
      };
    },
    async *transcriptSpans() {
      yield { host: "host-a", sessionId: "session", from: 0, to: 90 };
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
  const registry = registerSurfaces([agentWork, timeline], fixtureReader([]));
  const model = registry.openWriter(":memory:");
  try {
    const { id } = await model.refresh(sources, cut, signal);
    const handle = createHandler(registry.routes({ model, sources }));
    const response = await handle(
      new Request("http://localhost/api/agent-work?root=DEMO-1", {
        headers: { "Tailscale-User-Login": "fixture" },
      })
    );
    expect(response.status).toBe(200);
    expect(await response.json()).toMatchObject({
      receipt: { generation: id },
      totals: { commands: 1, modelRecords: 1, subagents: 1, messages: 3, compactions: 1 },
    });
  } finally {
    model.close();
  }
});

test("refresh refuses transcript text instead of storing it with compact facts", async () => {
  const store: StoreReader = async function* (sql, _params, decode) {
    if (!sql.includes("FROM transcripts.tool_calls")) return;
    yield decode({
      host: "host-a",
      sessionId: "session",
      at: 20,
      id: "command-1",
      kind: "command",
      name: "sleep",
      durationMs: null,
      outputTokens: null,
      peerSession: null,
      peerHost: null,
      channel: null,
      label: "bash",
      detail: "sleep 5",
      extra: null,
      metric: null,
    });
  };
  const [step] = refresh(store);
  await expect(step.prepare(cut, signal, { allSessions, changedSessions: [] })).rejects.toThrow(
    "invalid Agent work"
  );
});

const modelDirectory = temporaryDirectories("activity-agent-work");

test("a restarted writer resumes the stamped generation without a cold transcript fetch", async () => {
  const path = join(modelDirectory(), "model.sqlite");
  using db = new Database(path);
  for (const migration of migrations) db.exec(migration.sql);
  db.exec(`CREATE TABLE generation (id TEXT, start_at INTEGER, end_at INTEGER, observed_at INTEGER);
    CREATE TABLE memberships (host TEXT, session_id TEXT);
    CREATE TABLE experiment_memberships (host TEXT, session_id TEXT);
    INSERT INTO generation VALUES ('saved', 0, 100, 200);`);
  for (const pair of allSessions) db.run("INSERT INTO memberships VALUES (?, ?)", [...pair]);
  const [first] = refresh(fixtureReader([]), path);
  const full = await first.prepare(cut, signal, { allSessions, changedSessions: [] });
  db.transaction(() => full(db, "saved"))();
  const reads: Params[] = [];
  const [restarted] = refresh(fixtureReader(reads), path);
  const warm = await restarted.prepare({ ...cut, previous: 200, observedAt: 250 }, signal, {
    allSessions,
    changedSessions: [],
    previousGeneration: "saved",
    previousTo: 100,
  });
  expect(reads.length).toBe(1);
  expect(reads[0]?.sessions).toBeUndefined();
  db.transaction(() => {
    warm(db, "next");
    db.run("UPDATE generation SET id = 'next', observed_at = 250");
  })();
  expect(db.query("SELECT id,buckets_id FROM agent_work_generation").get()).toEqual({
    id: "next",
    buckets_id: "next",
  });
  expect(db.query("SELECT sum(count) AS n FROM agent_work_buckets").get()).toEqual({ n: 8 });
});

test("a compact batch can split before any row and never retries a partly consumed stream", async () => {
  let partial = false;
  const calls: number[] = [];
  const store: StoreReader = async function* (_sql, params, decode, _signal, seconds) {
    const hosts = params.hosts as readonly string[];
    const sessions = params.sessions as readonly string[];
    calls.push(hosts.length);
    expect(seconds).toBe(30);
    if (!partial && hosts.length > 1) throw new StoreResponseError(500, 241);
    yield decode({
      host: hosts[0],
      sessionId: sessions[0],
      at: 20,
      id: "command-1",
      kind: "command",
      name: "sleep",
      durationMs: null,
      outputTokens: null,
      peerSession: null,
      peerHost: null,
      channel: null,
    });
    if (partial) throw new StoreResponseError(500, 241);
  };
  expect(
    (await Array.fromAsync(readAgentWork(store, cut, allSessions.slice(0, 2), signal))).map(
      ({ host }) => host
    )
  ).toEqual(["host-a", "host-b"]);
  expect(calls).toEqual([2, 1, 1]);
  calls.length = 0;
  partial = true;
  await expect(
    Array.fromAsync(readAgentWork(store, cut, allSessions.slice(0, 2), signal))
  ).rejects.toThrow("ClickHouse 241");
  expect(calls).toEqual([2]);
});
