import { Database } from "bun:sqlite";
import { expect, test } from "bun:test";
import { createHandler } from "../../http";
import type { WriteGeneration } from "../../model";
import type { Params, StoreReader } from "../../sources/store";
import type { Sources } from "../../sources/types";
import { registerSurfaces } from "../../surface-registry";
import * as timeline from "../timeline";
import * as agentWork from "./index";
import { migrations, refresh } from "./storage";

const signal = new AbortController().signal;
const allSessions = [
  ["host-a", "session"],
  ["host-b", "session"],
  ["host-b", "ses_sender"],
] as const;
const cut = { from: 0, to: 100, observedAt: 200, previous: null };

function fixtureReader(reads: Params[]): StoreReader {
  const commands = [
    {
      host: "host-a",
      at: 20,
      id: "command-1",
      kind: "command",
      label: "bash",
      detail: "sleep 5",
      metric: null,
    },
    {
      host: "host-b",
      at: 10,
      id: "command-2",
      kind: "command",
      label: "bash",
      detail: "git status",
      metric: "3",
    },
  ];
  const usage = {
    host: "host-a",
    at: 25,
    id: "model-1",
    kind: "model",
    label: "model-example",
    detail: null,
    metric: "31",
  };
  return async function* (sql, params, decode, readSignal) {
    expect(readSignal).toBe(signal);
    reads.push(params);
    const hosts = params.hosts as readonly string[];
    const sessions = params.sessions as readonly string[];
    const visible = (row: { host: string; at: number }) =>
      hosts.includes(row.host) && row.at >= Number(params.from) && row.at < Number(params.to);
    if (sql.includes("entryId AS id")) {
      const rows = [
        ...commands,
        usage,
        usage,
        {
          host: "host-a",
          at: 30,
          id: "delivery",
          kind: "message",
          label: "developer:harness",
          detail: [
            "Harness delivery",
            "envoy:",
            "  from: agent",
            "  id: evt-one",
            "  message: A reference to ses_unrelated.",
            "envoy:",
            "  from: ses_sender (Example)",
            "  id: evt-two",
            "  message: A recorded sender.",
          ].join("\n"),
          metric: null,
        },
        {
          host: "host-a",
          at: 31,
          id: "brief",
          kind: "message",
          label: "user:agent",
          detail: "Task brief",
          metric: null,
        },
        {
          host: "host-a",
          at: 32,
          id: "alias",
          kind: "message",
          label: "custom:irc:incoming",
          detail: "<irc>\nIncoming IRC message from agent `Reviewer`:\n\nEvidence.\n</irc>",
          metric: null,
        },
        {
          host: "host-a",
          at: 35,
          id: "compact",
          kind: "compaction",
          label: "compaction",
          detail: "Summary",
          metric: null,
        },
      ];
      for (const row of rows) {
        if (visible(row) && sessions.includes("session"))
          yield decode({ ...row, sessionId: "session", extra: null });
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
    } else if (sql.includes("FROM children c")) {
      const row = {
        host: "host-a",
        sessionId: "session",
        at: 40,
        id: "child",
        title: null,
        role: "Worker",
        format: "omp",
        brief: "Check the build.",
      };
      if (visible(row)) yield decode(row);
    } else if (sql.includes("AS origin")) {
      const row = {
        host: "host-a",
        sessionId: "session",
        at: 85,
        id: "task-return",
        origin: "custom:async-result",
        text: '<task-result id="Worker" status="completed"><output>The build succeeded.</output></task-result>',
      };
      if (visible(row) && Number(params.observedAt) >= 250) yield decode(row);
    } else if (
      sql.includes("AS parentSession") &&
      hosts.includes("host-a") &&
      sessions.includes("child")
    ) {
      yield decode({ host: "host-a", sessionId: "child", parentSession: "session" });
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
  ).toEqual({ before_at: 33, after_at: 36 });

  reads.length = 0;
  const next = await step.prepare({ ...cut, from: 15, previous: 200, observedAt: 250 }, signal, {
    allSessions,
    changedSessions: [["host-a", "child"]],
    previousGeneration: "first",
    previousTo: 100,
  });
  apply("next", next);
  expect(db.query("SELECT result FROM agent_work_events WHERE kind = 'subagent'").get()).toEqual({
    result: "The build succeeded.",
  });
  expect(db.query("SELECT host FROM agent_work_events WHERE host = 'host-b'").all()).toEqual([]);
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
