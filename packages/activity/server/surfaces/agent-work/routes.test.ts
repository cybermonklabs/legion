import type { SQLQueryBindings } from "bun:sqlite";
import { expect, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { createHandler } from "../../http";
import { type Model, migrate, openModel } from "../../model";
import { withSelection } from "../../selection";
import type { StoreReader } from "../../sources/store";
import type { MembershipRecord, Sources } from "../../sources/types";
import { registerSurfaces } from "../../surface-registry";
import * as timeline from "../timeline";
import type { WorkEvent, WorkSummary } from "./contract";
import * as agentWork from "./index";
import { AgentWorkRead } from "./read";
import { refresh as refreshStorage } from "./storage";
import { hasCurrentSummaryCells } from "./summary-cell-read";
import {
  publishSummaries,
  rebuildSummaryCells,
  summaryIssueProjectsMigration,
} from "./summary-snapshot";
import { quarterHourMs } from "./window";

const directories = temporaryDirectories("activity-agent-work-routes");
const start = Date.UTC(2026, 0, 2);
const minute = 60_000;
const q = (n: number) => start + n * quarterHourMs;
const from = start + minute;
const to = q(4) + minute;
const claimFrom = q(1) + 4 * minute;
const claimTo = q(3) + 2 * minute;
const stamp = (ms: number) => new Date(ms).toISOString();
const host = "fixture-host";
const remote = "fixture-remote";
const project = { kind: "project", project: "DEMO" } as const;
const focus = { issue: null, experimentId: null, host: null, session: null };
const store: StoreReader = () => {
  throw new Error("The summary and metadata routes must not read transcript text.");
};

const sources: Sources = {
  async *issues() {
    for (const [key, project] of [
      ["DEMO-1", "DEMO"],
      ["DEMO-2", "DEMO"],
      ["OTHER-1", "OTHER"],
    ] as const) {
      yield { key, project, title: key, status: null, ancestors: [] };
    }
  },
  async *memberships() {
    const link = (issueKey: string, sessionId: string, machine: string): MembershipRecord => ({
      issueKey,
      host: machine,
      sessionId,
      title: sessionId,
      role: null,
      startedAt: from,
      endedAt: to,
      evidence: ["title"],
    });
    yield {
      ...link("DEMO-1", "receiver", host),
      evidence: ["claim"],
      claimPeriods: [{ from: claimFrom, to: claimTo }],
    };
    yield link("DEMO-1", "shared", host);
    yield link("DEMO-2", "shared", host);
    yield { ...link("DEMO-1", "late", host), startedAt: q(4) + 100 };
    yield link("OTHER-1", "sender", remote);
    yield link("OTHER-1", "recipient", remote);
  },
  async *transcriptSpans() {
    for (const [machine, sessionId] of [
      [host, "receiver"],
      [host, "shared"],
      [remote, "sender"],
      [remote, "recipient"],
    ] as const) {
      yield { host: machine, sessionId, from, to: to - 1 };
    }
    yield { host, sessionId: "late", from: q(4) + 100, to: to - 1 };
  },
  async *activity() {},
  async *intervals() {},
  async *markers() {},
  async coverage() {
    return [host, remote].map((machine) => ({
      source: "transcripts",
      host: machine,
      through: to,
      state: "complete" as const,
      detail: null,
    }));
  },
  async transcript() {
    return [];
  },
};

type Get = (path: string, query?: Record<string, string>) => Promise<Response>;

async function fixture(run: (get: Get, model: Model, generation: string) => Promise<void>) {
  const model = openModel(":memory:", [...agentWork.migrations, ...timeline.migrations]);
  try {
    const generation = await model.refresh(
      sources,
      { from, to, observedAt: to },
      new AbortController().signal,
      timeline.refresh()
    );
    const { db } = model;
    db.run(
      "INSERT INTO agent_work_generation(id, buckets_id, complete_from, complete_to) VALUES (?1, ?1, ?2, ?3)",
      [generation.id, q(1), q(4)]
    );
    const activity = db.query(
      "INSERT INTO agent_work_activity VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)"
    );
    activity.run(
      host,
      "receiver",
      q(1),
      "command",
      "partial",
      8,
      8,
      800,
      null,
      claimFrom - 1,
      claimFrom + 1
    );
    activity.run(
      host,
      "receiver",
      q(1),
      "command",
      "git",
      2,
      1,
      100,
      null,
      claimFrom,
      claimFrom + 1
    );
    activity.run(host, "shared", q(2), "command", "git", 3, 0, null, null, q(2) + 1, q(2) + 4);
    activity.run(
      host,
      "receiver",
      q(3),
      "command",
      "outside",
      9,
      0,
      null,
      null,
      claimTo,
      claimTo + 1
    );
    activity.run(
      host,
      "receiver",
      q(2),
      "model",
      "Fixture model",
      4,
      0,
      null,
      12,
      q(2) + 9,
      q(2) + 40
    );
    activity.run(
      host,
      "receiver",
      q(2),
      "compaction",
      "Context compacted",
      1,
      0,
      null,
      null,
      q(2) + 5,
      q(2) + 5
    );

    const delivery = db.query(
      "INSERT INTO agent_work_deliveries VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)"
    );
    delivery.run(
      host,
      "receiver",
      q(2),
      "Sender",
      "envoy-agent",
      3,
      "sender",
      remote,
      "OTHER-1",
      "DEMO-1",
      q(2) + 10,
      q(2) + 20
    );
    delivery.run(
      host,
      "shared",
      q(2),
      "Sender",
      "envoy-agent",
      2,
      "sender",
      remote,
      "OTHER-1",
      null,
      q(2) + 11,
      q(2) + 21
    );
    delivery.run(
      host,
      "receiver",
      q(1),
      "Sender",
      "envoy-agent",
      4,
      "sender",
      remote,
      "OTHER-1",
      null,
      claimFrom - 1,
      claimFrom + 1
    );
    delivery.run(
      remote,
      "recipient",
      q(2),
      "Receiver",
      "codex-agent",
      2,
      "receiver",
      host,
      "DEMO-1",
      "OTHER-1",
      q(2) + 12,
      q(2) + 22
    );
    delivery.run(
      host,
      "receiver",
      q(2),
      "Dispatch",
      "dispatch-relay",
      1,
      "sender",
      remote,
      null,
      "DEMO-1",
      q(2),
      q(2)
    );

    const launch = db.query(`INSERT INTO agent_work_launches
      (host, session_id, child_session, started_at, ended_at, name) VALUES (?, ?, ?, ?, ?, ?)`);
    launch.run(host, "receiver", "child", claimFrom, claimFrom + 8000, "Worker");
    launch.run(host, "receiver", "outside-child", claimTo, null, "Outside");

    const handle = createHandler(agentWork.routes({ model, sources, store }));
    await run(
      (path, query = {}) => {
        const url = new URL(path, "http://localhost");
        const scope: Record<string, string> =
          query.root === undefined && query.scope === undefined ? { project: "DEMO" } : {};
        const window: Record<string, string> =
          query.hours === undefined ? { from: stamp(from), to: stamp(to) } : {};
        url.search = new URLSearchParams({ ...scope, ...window, ...query }).toString();
        return handle(new Request(url, { headers: { "Tailscale-User-Login": "test" } }));
      },
      model,
      generation.id
    );
  } finally {
    model.close();
  }
}

async function summary(get: Get, query?: Record<string, string>): Promise<WorkSummary> {
  const response = await get("/api/agent-work", query);
  expect(response.status).toBe(200);
  return response.json();
}

async function metadata(get: Get, generation: string, query: Record<string, string>) {
  const response = await get("/api/agent-work/detail", { ...query, generation });
  expect(response.status).toBe(200);
  return (await response.json()).events as { rows: WorkEvent[]; next: string | null };
}

test("rounds outward to complete quarters and reports partially covered groups by measure", async () => {
  await fixture(async (get) => {
    const result = await summary(get, { from: stamp(q(1) + 1), to: stamp(q(2) + 1) });
    expect(result.receipt.window).toEqual({ from: stamp(q(1)), to: stamp(q(3)) });
    expect(result.totals).toEqual({
      commands: 5,
      modelRecords: 4,
      subagents: 1,
      messages: 6,
      compactions: 1,
      betweenIssues: 5,
    });
    expect(result.commands).toEqual([{ name: "git", count: 5, timed: 1, durationMs: 100 }]);
    expect(result.models).toEqual([{ name: "Fixture model", count: 4, outputTokens: 12 }]);
    expect(result.peak).toEqual({
      from: stamp(q(2)),
      to: stamp(q(3)),
      sender: "Sender",
      senderTitle: "sender",
      count: 5,
      recipients: 2,
    });
    const claims = result.receipt.coverage.find(({ source }) => source === "issue claims");
    expect(claims).toMatchObject({ state: "partial" });
    expect(claims?.detail).toContain("commands");
    expect(claims?.detail).toContain("messages received");
    expect(claims?.detail).toContain("messages between issues");
    expect(result.availability).toEqual({
      window: "complete",
      uncertain: ["commands", "messages", "betweenIssues"],
    });
    expect((await summary(get, { root: "DEMO-1", related: "DEMO-2" })).totals).toEqual(
      result.totals
    );
  });
});

test.each([false, true])(
  "reports Agent work breakdowns with prepared cells=%s",
  async (prepared) => {
    await fixture(async (get, { db }, generation) => {
      const middle = q(2);
      const activity = db.query(
        "INSERT INTO agent_work_activity VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULL, ?, ?)"
      );
      activity.run(host, "receiver", middle, "command", "task", 1, 1, 300, middle, middle);
      activity.run(host, "receiver", middle, "command", "wait", 1, 0, null, middle, middle);
      activity.run(host, "shared", middle, "command", "sleep", 2, 2, 400, middle, middle + 1);
      activity.run(host, "shared", middle, "command", "wait loop", 1, 1, 500, middle, middle);
      activity.run(
        host,
        "shared",
        middle,
        "command",
        "Other shell text",
        1,
        1,
        250,
        middle,
        middle
      );
      const otherTools = [
        "awk",
        "cat",
        "cut",
        "date",
        "echo",
        "find",
        "head",
        "jq",
        "ls",
        "pwd",
        "sort",
        "wc",
      ];
      for (const tool of otherTools) {
        activity.run(host, "shared", middle, "command", tool, 1, 0, null, middle, middle);
      }
      activity.run(host, "receiver", q(1), "command", "task", 7, 7, 700, claimFrom - 1, claimFrom);
      const compaction = db.query(`INSERT INTO agent_work_activity VALUES
      (?, ?, ?, 'compaction', 'Context compacted', ?, 0, NULL, NULL, ?, ?)`);
      compaction.run(host, "receiver", q(1), 9, claimFrom - 1, claimFrom);
      compaction.run(host, "shared", middle, 2, middle, middle + 1);
      compaction.run(remote, "recipient", middle, 5, middle, middle + 4);

      db.run(
        `INSERT INTO agent_work_launches
          (host, session_id, child_session, started_at, ended_at, name) VALUES
        (?, 'shared', 'worker-child', ?, NULL, 'Worker'),
        (?, 'shared', 'analyst-child', ?, NULL, 'Analyst'),
        (?, 'recipient', 'other-child', ?, NULL, 'Outside project')`,
        [host, middle, host, middle, remote, middle]
      );
      db.run("UPDATE memberships SET title = NULL WHERE host = ? AND session_id = 'sender'", [
        remote,
      ]);
      db.run(
        `INSERT INTO experiment_memberships VALUES
        ('example', ?, 'sender', 'Recorded sender title', NULL, ?, ?, '["experiment_path"]')`,
        [remote, from, to]
      );
      db.run(
        `INSERT INTO agent_work_deliveries VALUES
        (?, 'receiver', ?, 'ses_mirrored', 'envoy-agent', 1, 'ses_mirrored', NULL,
          NULL, 'DEMO-1', ?, ?)`,
        [host, middle, middle, middle]
      );
      db.run(
        `INSERT INTO memberships (issue_key, host, session_id, title, started_at, ended_at, evidence)
        VALUES ('OTHER-1', ?, 'ses_mirrored', 'Mirror A', ?, ?, '["title"]'),
               ('OTHER-1', ?, 'ses_mirrored', 'Mirror B', ?, ?, '["title"]')`,
        [host, from, to, remote, from, to]
      );
      if (prepared) db.transaction(() => publishSummaries(db, generation, from, to))();

      const result = await summary(get, { hours: "24" });
      expect(result).toMatchObject({
        totals: { commands: 23, subagents: 3, compactions: 3 },
        commandGroups: {
          commands: { count: 18, timed: 2, durationMs: 350 },
          waiting: { count: 5, timed: 4, durationMs: 1200 },
          otherShellDurationMs: 250,
        },
        waitingCommands: [
          { name: "wait loop", count: 1, timed: 1, durationMs: 500 },
          { name: "sleep", count: 2, timed: 2, durationMs: 400 },
          { name: "task", count: 1, timed: 1, durationMs: 300 },
          { name: "wait", count: 1, timed: 0, durationMs: null },
        ],
        subagentUsage: {
          sessions: 2,
          median: 1.5,
          max: 2,
          top: [
            { name: "Worker", count: 2 },
            { name: "Analyst", count: 1 },
          ],
        },
        compactionUsage: {
          sessions: 2,
          median: 1.5,
          max: 2,
          top: [
            { host, session: "shared", title: "shared", count: 2 },
            { host, session: "receiver", title: "receiver", count: 1 },
          ],
        },
        peak: { sender: "Sender", senderTitle: "Recorded sender title" },
      });
      expect(result.commands.map(({ name }) => name)).toEqual([
        "Other shell text",
        "git",
        ...otherTools.slice(0, 10),
      ]);
      expect(result.availability.uncertain).toContain("compactions");
      expect(result.senders).toContainEqual({
        name: "Sender",
        count: 5,
        title: "Recorded sender title",
      });
      expect(result.senders).toContainEqual({ name: "ses_mirrored", count: 1, title: null });
      expect(result.senders).toContainEqual({ name: "Dispatch", count: 1, title: null });
      for (const [sender, title] of [
        ["Sender", "Recorded sender title"],
        ["ses_mirrored", null],
        ["Dispatch", null],
      ] as const) {
        const { rows } = await metadata(get, generation, { section: "message", sender });
        expect(rows.map((row) => [row.name, row.senderTitle ?? null])).toEqual(
          sender === "Sender"
            ? [
                [sender, title],
                [sender, title],
              ]
            : [[sender, title]]
        );
      }

      const focused = await summary(get, { host, session: "receiver" });
      expect(focused).toMatchObject({
        totals: { commands: 4, subagents: 1, compactions: 1 },
        commandGroups: {
          commands: { count: 2, timed: 1, durationMs: 100 },
          waiting: { count: 2, timed: 1, durationMs: 300 },
          otherShellDurationMs: null,
        },
        subagentUsage: { sessions: 1, median: 1, max: 1, top: [{ name: "Worker", count: 1 }] },
        compactionUsage: {
          sessions: 1,
          median: 1,
          max: 1,
          top: [{ host, session: "receiver", title: "receiver", count: 1 }],
        },
      });
    });
  }
);

test.each([false, true])("ranks subagent roles with prepared cells=%s", async (prepared) => {
  await fixture(async (get, { db }, generation) => {
    const launchRecords = [
      ["api", "Review API", "Reviewer"],
      ["ui", "Review UI", "Reviewer"],
      ["architecture", "Design an API", "Architect"],
      ["build", "Implement an API", "Builder"],
      ["plan", "Plan the release", "Planner"],
      ["test", "Run the checks", "Tester"],
      ["write", "Draft the notes", "Writer"],
      ["analysis", "Analyst", ""],
    ] as const;
    const launchStore: StoreReader = async function* (sql, params, decode) {
      if (sql.includes("session_id AS id, title")) {
        expect(params.sessions).toEqual(["shared"]);
        for (const [index, [id, title, role]] of launchRecords.entries()) {
          yield decode({
            host,
            sessionId: "shared",
            id,
            title,
            role,
            at: q(2) + index,
            endedAt: null,
            format: "omp",
          });
        }
      } else if (sql.includes("AS launchTouched")) {
        expect(params.sessions).toEqual(["ui"]);
        yield decode({
          host,
          sessionId: "ui",
          earliestAt: null,
          wholeSession: 0,
          launchTouched: 1,
        });
      } else if (sql.includes("AS parentSession")) {
        expect(params.sessions).toEqual(["ui"]);
        yield decode({
          host,
          sessionId: "ui",
          parentSession: "shared",
          title: "Review UI",
          role: "Builder",
          at: q(2) + 1,
          endedAt: null,
        });
      }
    };
    const [writer] = refreshStorage(launchStore);
    const signal = new AbortController().signal;
    const allSessions = [[host, "shared"]] as const;
    const cut = { from, to, observedAt: to, previous: null };
    const cold = await writer.prepare(cut, signal, { allSessions, changedSessions: [] });
    db.transaction(() => {
      cold(db, generation);
      if (prepared) publishSummaries(db, generation, from, to);
    })();
    expect(hasCurrentSummaryCells(db, generation)).toBe(prepared);
    const { rows } = await metadata(get, generation, { section: "subagent" });
    expect(
      rows.filter((row) => row.name.startsWith("Review ")).map(({ id, name }) => [id, name])
    ).toEqual([
      ["subagent-ui", "Review UI"],
      ["subagent-api", "Review API"],
    ]);
    const initial = await summary(get, { hours: "24" });
    expect(initial.totals.subagents).toBe(8);
    expect(initial.subagentUsage).toEqual({
      sessions: 1,
      median: 8,
      max: 8,
      top: [
        { name: "Reviewer", count: 2 },
        { name: "Analyst", count: 1 },
        { name: "Architect", count: 1 },
        { name: "Builder", count: 1 },
        { name: "Planner", count: 1 },
      ],
    });

    const update = await writer.prepare(
      { ...cut, previous: to, observedAt: to + 1 },
      signal,
      { allSessions, changedSessions: [[host, "ui"]], previousGeneration: generation },
      db
    );
    db.transaction(() => {
      update(db, generation);
      if (prepared) publishSummaries(db, generation, from, to, generation);
    })();
    expect(hasCurrentSummaryCells(db, generation)).toBe(prepared);
    const updated = await summary(get, { hours: "24" });
    expect(updated.totals.subagents).toBe(8);
    expect(updated.subagentUsage).toEqual({
      sessions: 1,
      median: 8,
      max: 8,
      top: [
        { name: "Builder", count: 2 },
        { name: "Analyst", count: 1 },
        { name: "Architect", count: 1 },
        { name: "Planner", count: 1 },
        { name: "Reviewer", count: 1 },
      ],
    });

    db.run("DELETE FROM agent_work_generation");
    db.run(
      `INSERT INTO agent_work_generation (id, buckets_id, complete_from, complete_to, cells_id)
        VALUES (?1, ?1, ?2, ?3, ?4)`,
      [generation, q(1), q(4), prepared ? generation : null]
    );
    const rolledBack = await summary(get, { hours: "24" });
    expect(rolledBack.totals.subagents).toBe(8);
    expect(rolledBack.subagentUsage?.top).toEqual([
      { name: "Analyst", count: 1 },
      { name: "Design an API", count: 1 },
      { name: "Draft the notes", count: 1 },
      { name: "Implement an API", count: 1 },
      { name: "Plan the release", count: 1 },
    ]);
  });
});

test("keeps saved launches readable by the previous warm writer", async () => {
  await fixture(async (_get, { db }) => {
    db.exec(`CREATE TEMP TABLE agent_work_old_launches (
      host, session_id, child_session, started_at, ended_at, name,
      PRIMARY KEY (host, session_id, child_session)
    ) WITHOUT ROWID`);
    db.run(
      `INSERT OR IGNORE INTO agent_work_old_launches SELECT d.* FROM agent_work_launches d
      WHERE d.started_at >= ?`,
      [q(1)]
    );
    expect(db.query("SELECT name FROM agent_work_old_launches ORDER BY started_at").all()).toEqual([
      { name: "Worker" },
      { name: "Outside" },
    ]);
  });
});

test("labels a relay only when it names a resolved session actor", async () => {
  await fixture(async (get, { db }, generation) => {
    const sender = "ses_relay_actor";
    db.run(
      `INSERT INTO memberships (issue_key, host, session_id, title, started_at, ended_at, evidence)
        VALUES ('OTHER-1', ?, ?, 'Recorded relay title', ?, ?, '["title"]')`,
      [remote, sender, from, to]
    );
    db.run(
      `INSERT INTO agent_work_deliveries VALUES
        (?, 'receiver', ?, ?, 'dispatch-relay', 7, ?, ?, 'OTHER-1', 'DEMO-1', ?, ?)`,
      [host, q(2), sender, sender, remote, q(2), q(2)]
    );
    async function checkRelay(title: string | null) {
      const result = await summary(get, { hours: "24" });
      expect(result.totals.betweenIssues).toBe(5);
      expect(result.peak).toMatchObject({ sender, senderTitle: title });
      expect(result.senders).toContainEqual({ name: sender, count: 7, title });
      expect(result.senders).toContainEqual({ name: "Dispatch", count: 1, title: null });
      const { rows } = await metadata(get, generation, { section: "message", sender });
      expect(rows).toMatchObject([{ name: sender, senderTitle: title, count: 7 }]);
    }
    await checkRelay("Recorded relay title");
    db.transaction(() => publishSummaries(db, generation, from, to))();
    await checkRelay("Recorded relay title");
    db.run("UPDATE agent_work_deliveries SET peer_host = NULL WHERE name = ?", [sender]);
    await checkRelay(null);
  });
});

test("prepared sender titles seek displayed names and require every counted delivery", async () => {
  await fixture(async (get, { db }, generation) => {
    const insert = db.query(`INSERT INTO agent_work_deliveries
      (host, session_id, bucket_at, name, channel, count, peer_session, peer_host, first_at, last_at)
      VALUES (?, 'shared', ?, ?, ?, ?, 'sender', ?, ?, ?)`);
    for (let i = 0; i < 10; i++) {
      insert.run(host, q(1), `Regular ${i}`, "envoy-agent", 8, remote, q(1), q(1));
      insert.run(host, q(3), `Regular ${i}`, "envoy-agent", 8, remote, q(3), q(3));
    }
    insert.run(host, q(1), "Mixed unresolved", "envoy-agent", 8, remote, q(1), q(1));
    insert.run(host, q(2), "Mixed unresolved", "envoy-agent", 7, null, q(2), q(2));
    insert.run(host, q(1), "Mixed service", "envoy-agent", 8, remote, q(1), q(1));
    insert.run(host, q(2), "Mixed service", "dispatch-relay", 7, remote, q(2), q(2));
    insert.run(host, q(1), "Rare burst", "envoy-agent", 1, remote, q(1), q(1));
    insert.run(host, q(2), "Rare burst", "envoy-agent", 12, remote, q(2), q(2));
    db.transaction(() => publishSummaries(db, generation, from, to))();

    const plans: string[][] = [];
    const originalQuery = db.query.bind(db);
    db.query = ((sql: string) => {
      const statement = originalQuery(sql);
      if (!sql.includes("agent_work_deliveries e")) return statement;
      return {
        all(...parameters: SQLQueryBindings[]) {
          const explained = originalQuery<{ detail: string }, SQLQueryBindings[]>(
            `EXPLAIN QUERY PLAN ${sql}`
          ).all(...parameters);
          plans.push(explained.map(({ detail }) => detail));
          return statement.all(...parameters);
        },
      };
    }) as typeof db.query;

    const result = await summary(get, { hours: "24" });
    expect(result.senders).toHaveLength(12);
    expect(result.senders).toContainEqual({ name: "Regular 0", count: 16, title: "sender" });
    expect(result.senders).toContainEqual({ name: "Mixed unresolved", count: 15, title: null });
    expect(result.senders).toContainEqual({ name: "Mixed service", count: 15, title: null });
    expect(result.senders.some(({ name }) => name === "Rare burst")).toBe(false);
    expect(result.peak).toMatchObject({ sender: "Rare burst", senderTitle: "sender", count: 12 });
    expect(plans).toHaveLength(1);
    expect(plans.flat()).toEqual(
      expect.arrayContaining([
        expect.stringMatching(
          /SEARCH e USING (?:COVERING )?INDEX \S+ \(name=\? AND bucket_at>\? AND bucket_at<\?\)/
        ),
      ])
    );
  });
});

test("keeps rolling bounds on the published quarters and labels an empty complete window", async () => {
  await fixture(async (get) => {
    const rolling = await summary(get, { hours: "24" });
    expect(rolling.receipt.window).toEqual({ from: stamp(q(1)), to: stamp(q(4)) });
    const empty = await summary(get, { from: stamp(from), to: stamp(from + 1) });
    expect(empty.totals.commands).toBe(0);
    expect(empty).toMatchObject({
      commands: [],
      waitingCommands: [],
      commandGroups: {
        commands: { count: 0, timed: 0, durationMs: null },
        waiting: { count: 0, timed: 0, durationMs: null },
        otherShellDurationMs: null,
      },
      subagentUsage: { sessions: 0, median: null, max: 0, top: [] },
      compactionUsage: { sessions: 0, median: null, max: 0, top: [] },
    });
    expect(empty.receipt.coverage).toContainEqual(
      expect.objectContaining({ source: "agent work window", state: "unknown" })
    );
    expect(empty.availability.window).toBe("unavailable");
    expect((await summary(get, { project: "MISSING" })).totals).toEqual(empty.totals);
  });
});

test("marks fact measures uncertain when a member host has partial transcript coverage", async () => {
  await fixture(async (get, { db }) => {
    const selected = {
      host,
      session: "receiver",
      from: stamp(q(2)),
      to: stamp(q(2) + 1),
    };
    const hold = db.query(`UPDATE coverage SET state = 'partial', complete_through = ?,
      detail = 'One transcript import is held.' WHERE source = 'transcripts' AND host = ?`);
    hold.run(q(2) + minute, remote);
    const complete = await summary(get, selected);
    expect(complete.receipt.window).toEqual({ from: stamp(q(2)), to: stamp(q(3)) });
    expect(complete.receipt.coverage).toContainEqual(
      expect.objectContaining({ source: "transcripts", host, state: "complete" })
    );
    expect(complete.availability.uncertain).toEqual([]);
    expect(complete.totals).toMatchObject({ modelRecords: 4, compactions: 1, messages: 4 });

    hold.run(q(2) + minute, host);
    const partial = await summary(get, selected);
    expect(partial.receipt.coverage).toContainEqual(
      expect.objectContaining({ source: "transcripts", host, state: "partial" })
    );
    expect(partial.totals).toEqual(complete.totals);
    expect(partial.modelClock).toEqual(complete.modelClock);
    expect(partial.availability.uncertain).toEqual([
      "commands",
      "modelRecords",
      "subagents",
      "messages",
      "compactions",
      "betweenIssues",
    ]);
  });
});

test("can focus a listed session in the completed padding of a custom window", async () => {
  await fixture(async (get, { db }, generation) => {
    const first = q(1) + minute + 10_000;
    const last = q(1) + minute + 30_000;
    db.run(
      `INSERT INTO memberships (issue_key, host, session_id, started_at, ended_at, evidence)
        VALUES ('DEMO-1', ?, 'early', ?, ?, '["title"]')`,
      [host, first, last + 1]
    );
    db.run("INSERT INTO session_spans VALUES (?, 'early', ?, ?)", [host, first, last + 1]);
    db.run(
      `INSERT INTO agent_work_activity VALUES (?, 'early', ?, 'command', 'printf', 2, 0, NULL, NULL, ?, ?)`,
      [host, q(1), first, last]
    );
    const window = { from: stamp(q(1) + 5 * minute), to: stamp(q(3) + 5 * minute) };
    const { rows } = await metadata(get, generation, { ...window, section: "command" });
    const listed = rows.find((row) => row.session === "early");
    if (!listed) throw new Error("The evidence page omitted the session in the rounded window.");
    expect(listed).toMatchObject({ host, at: stamp(q(1)), count: 2 });

    const selected = { ...window, host, session: "early" };
    const result = await summary(get, selected);
    expect(result.focus).toMatchObject({ host, session: "early" });
    expect(result.receipt.window).toEqual({ from: stamp(q(1)), to: stamp(q(4)) });
    expect(result.availability.window).toBe("complete");
    expect(result.totals.commands).toBe(2);
    expect((await metadata(get, generation, { ...selected, section: "command" })).rows).toEqual([
      listed,
    ]);
    expect((await get("/api/agent-work", { ...selected, project: "OTHER" })).status).toBe(404);
  });
});

test("keeps a valid session that only starts in the open quarter and refuses a wrong host or scope", async () => {
  await fixture(async (get) => {
    const selected = { host, session: "late" };
    const result = await summary(get, selected);
    expect(result.focus).toMatchObject(selected);
    expect(result.availability.window).toBe("unavailable");
    expect(result.receipt.coverage).toContainEqual(
      expect.objectContaining({ source: "agent work window", state: "unknown" })
    );
    expect((await get("/api/agent-work", { ...selected, host: remote })).status).toBe(404);
    expect((await get("/api/agent-work", { ...selected, project: "OTHER" })).status).toBe(404);
    const empty = await summary(get, { project: "MISSING" });
    expect(empty.availability).toEqual({ window: "complete", uncertain: [] });
    expect(empty.totals.commands).toBe(0);
  });
});

test("a direct delivery with an unresolved host makes the complete group unknown only for issue pairs", async () => {
  await fixture(async (get, { db }, generation) => {
    db.run(
      `INSERT INTO agent_work_deliveries VALUES (?, 'receiver', ?, 'Unresolved peer', 'envoy-agent',
      5, 'native-peer', NULL, NULL, 'DEMO-1', ?, ?)`,
      [host, q(2), q(2) + 1, q(2) + 2]
    );
    const query = { project: "DEMO", from: stamp(q(2)), to: stamp(q(3)) };
    const computed = await summary(get, query);
    expect(computed.availability).toEqual({ window: "complete", uncertain: ["betweenIssues"] });
    expect(computed.totals.messages).toBe(11);
    expect(computed.totals.betweenIssues).toBe(5);
    expect(computed.receipt.coverage).toContainEqual(
      expect.objectContaining({ source: "issue pairs", state: "partial" })
    );
    db.transaction(() => publishSummaries(db, generation, from, to))();
    expect(await summary(get, query)).toEqual(computed);
  });
});

test("lists aggregate metadata with stable IDs across message and issue-pair pages", async () => {
  await fixture(async (get, _model, generation) => {
    const { rows: inbound } = await metadata(get, generation, {
      section: "message",
      sender: "Sender",
    });
    expect(inbound.map(({ session, count }) => [session, count])).toEqual([
      ["shared", 2],
      ["receiver", 3],
    ]);
    const quarter = {
      section: "message",
      sender: "Sender",
      bucketFrom: stamp(q(2)),
      bucketTo: stamp(q(3)),
    };
    expect((await metadata(get, generation, quarter)).rows).toEqual(inbound);
    const outside = await metadata(get, generation, {
      ...quarter,
      from: stamp(q(3)),
      to: stamp(q(4)),
    });
    expect(outside.rows).toEqual([]);
    const { rows: between } = await metadata(get, generation, { section: "between" });
    expect(
      between.map(({ sourceIssue, targetIssue, count }) => [sourceIssue, targetIssue, count])
    ).toEqual([
      ["DEMO-1", "OTHER-1", 2],
      ["OTHER-1", "DEMO-1", 3],
    ]);
    expect(between[1]?.id).toBe(inbound[1]?.id);
    const { rows: compactions } = await metadata(get, generation, { section: "compaction" });
    expect(compactions).toMatchObject([
      {
        at: stamp(q(2)),
        bucketFrom: stamp(q(2)),
        bucketTo: stamp(q(3)),
        count: 1,
        detail: null,
        result: null,
        before: null,
        after: null,
      },
    ]);
    const { rows: launches } = await metadata(get, generation, { section: "subagent" });
    expect(launches).toMatchObject([
      {
        id: "subagent-child",
        at: stamp(claimFrom),
        count: 1,
        endedAt: stamp(claimFrom + 8000),
        bucketFrom: null,
        bucketTo: null,
      },
    ]);
  });
});

test("admits only the exact listed group and uses the displayed recipient for the evidence receipt", async () => {
  await fixture(async (get, model, generation) => {
    const { rows } = await metadata(get, generation, { section: "between" });
    const row = rows.find((row) => row.host === remote);
    expect(row).toBeDefined();
    if (!row) return;
    const key = {
      host: row.host,
      session: row.session,
      at: Date.parse(row.at),
      id: row.id,
      section: "between" as const,
    };
    withSelection(model, { scope: project, window: { hours: 24 } }, (selection) => {
      const reader = new AgentWorkRead(model.db, selection, focus, key);
      const admitted = reader.admitEvidence(key);
      expect(admitted).toMatchObject({
        host: remote,
        sessionId: "recipient",
        bucketAt: q(2),
        kind: "message",
        name: "Receiver",
        channel: "codex-agent",
        firstAt: q(2) + 12,
        lastAt: q(2) + 22,
        sourceIssue: "DEMO-1",
        targetIssue: "OTHER-1",
        peerHost: host,
        peerSession: "receiver",
      });
      expect(
        admitted?.receipt.coverage
          .filter(({ source }) => source === "transcripts")
          .map(({ host }) => host)
      ).toEqual([remote]);
      expect(reader.admitEvidence({ ...key, section: "message" })).toBeNull();
      expect(reader.admitEvidence({ ...key, at: key.at + 1 })).toBeNull();
      expect(reader.admitEvidence({ ...key, id: `${key.id}x` })).toBeNull();
      expect(reader.admitEvidence({ ...key, host })).toBeNull();
    });
  });
});

test("pages tied groups and rejects a cursor for a different selection or generation", async () => {
  await fixture(async (get, model, generation) => {
    const insert = model.db.query(`INSERT INTO agent_work_activity
      VALUES (?, 'receiver', ?, 'model', ?, 1, 0, NULL, 1, ?, ?)`);
    for (let i = 100; i < 151; i++) insert.run(host, q(2), `usage-${i}`, q(2), q(2));
    const first = await metadata(get, generation, { section: "model" });
    expect(first.rows).toHaveLength(50);
    expect(first.rows[0]?.name).toBe("usage-150");
    expect(first.next).toBeString();
    if (first.next === null) return;
    const second = await metadata(get, generation, { section: "model", cursor: first.next });
    expect(second.rows.map(({ name }) => name)).toEqual(["usage-100", "Fixture model"]);
    expect(second.next).toBeNull();
    expect(
      (
        await get("/api/agent-work/detail", {
          section: "model",
          generation,
          cursor: first.next,
          issue: "DEMO-1",
        })
      ).status
    ).toBe(400);
    expect(
      (
        await get("/api/agent-work/detail", {
          section: "model",
          generation: "stale",
          cursor: first.next,
        })
      ).status
    ).toBe(409);
  });
});

test("seeks focused metadata by session and keeps both directions of issue pairs", async () => {
  await fixture(async (get, model, generation) => {
    const originalQuery = model.db.query.bind(model.db);
    const plans: string[][] = [];
    model.db.query = ((sql: string) => {
      const statement = originalQuery(sql);
      if (!sql.includes("page AS MATERIALIZED")) return statement;
      return {
        all(bindings: Record<string, string | number | null>) {
          const plan = originalQuery<{ detail: string }, typeof bindings>(
            `EXPLAIN QUERY PLAN ${sql}`
          )
            .all(bindings)
            .map(({ detail }) => detail);
          plans.push(plan);
          return statement.all(bindings);
        },
      };
    }) as typeof model.db.query;
    const selected = { host, session: "receiver" };
    const { rows: commands } = await metadata(get, generation, { ...selected, section: "command" });
    expect(commands.map(({ name }) => name)).toEqual(["git"]);
    const { rows: pairs } = await metadata(get, generation, { ...selected, section: "between" });
    expect(pairs.map(({ session, count }) => [session, count])).toEqual([
      ["recipient", 2],
      ["receiver", 3],
    ]);
    expect(plans).toHaveLength(2);
    expect(
      plans[0]?.some((step) => /SEARCH e USING PRIMARY KEY \(host=\? AND session_id=\?/.test(step))
    ).toBe(true);
    expect(
      plans[1]?.some((step) => /SEARCH e USING PRIMARY KEY \(host=\? AND session_id=\?/.test(step))
    ).toBe(true);
    expect(
      plans[1]?.some((step) =>
        /SEARCH e USING INDEX agent_work_deliveries_peer \(peer_host=\? AND peer_session=\?/.test(
          step
        )
      )
    ).toBe(true);

    const rootSet = { root: "DEMO-1", related: "DEMO-2" };
    const { rows: rootCommands } = await metadata(get, generation, {
      ...rootSet,
      section: "command",
    });
    expect(rootCommands.map(({ session, count }) => [session, count])).toEqual([
      ["shared", 3],
      ["receiver", 2],
    ]);
    const { rows: rootPairs } = await metadata(get, generation, { ...rootSet, section: "between" });
    expect(rootPairs.map(({ session, count }) => [session, count])).toEqual([
      ["recipient", 2],
      ["receiver", 3],
    ]);
    expect(
      plans[2]?.some((step) => /SEARCH e USING PRIMARY KEY \(host=\? AND session_id=\?/.test(step))
    ).toBe(true);
    expect(
      plans[3]?.some((step) => /SEARCH e USING PRIMARY KEY \(host=\? AND session_id=\?/.test(step))
    ).toBe(true);
    expect(
      plans[3]?.some((step) =>
        /SEARCH e USING INDEX agent_work_deliveries_peer \(peer_host=\? AND peer_session=\?/.test(
          step
        )
      )
    ).toBe(true);
  });
});

test("prepared and computed summaries agree for exact bounds and partial claims", async () => {
  await fixture(async (get, { db }, generation) => {
    const queries: Record<string, string>[] = [
      { hours: "24" },
      { scope: "all", hours: "168" },
      { project: "MISSING", hours: "24" },
      { project: "DEMO", issue: "DEMO-1", hours: "168" },
      { root: "DEMO-1", related: "DEMO-2", hours: "168" },
    ];
    const expected = await Promise.all(queries.map((query) => summary(get, query)));
    db.transaction(() => publishSummaries(db, generation, from, to))();
    expect(await Promise.all(queries.map((query) => summary(get, query)))).toEqual(expected);
  });
});

test("warm cells match a rebuild and the comparison detects an unreported old scope", async () => {
  await fixture(async (_get, { db }, generation) => {
    const publish = (end = to) =>
      db.transaction(() => publishSummaries(db, generation, from, end))();
    publish();
    const cells = () =>
      db
        .query(`SELECT * FROM agent_work_summary_cells
      ORDER BY scope_kind, scope_id, bucket_at, kind, name`)
        .all();
    const full = (end = to) => {
      db.transaction(() => rebuildSummaryCells(db, generation, from, end))();
      return cells();
    };
    const dirtySession = (session: string) =>
      db.run("INSERT OR IGNORE INTO agent_work_refresh_sessions VALUES (?, ?)", [host, session]);
    const dirtyQuarter = (session: string, at: number) =>
      db.run("INSERT OR IGNORE INTO agent_work_refresh_quarters VALUES (?, ?, ?)", [
        host,
        session,
        at,
      ]);
    const clear = () =>
      db.exec("DELETE FROM agent_work_refresh_sessions; DELETE FROM agent_work_refresh_quarters");
    const compare = (end = to) => {
      publish(end);
      const incremental = cells();
      expect(incremental).toEqual(full(end));
      clear();
    };
    db.exec(`CREATE TEMP TABLE agent_work_refresh_sessions (
      host TEXT, session_id TEXT, PRIMARY KEY (host, session_id)
    ) WITHOUT ROWID;
    CREATE TEMP TABLE agent_work_refresh_quarters (
      host TEXT, session_id TEXT, bucket_at INTEGER, PRIMARY KEY (host, session_id, bucket_at)
    ) WITHOUT ROWID`);
    const original = cells();
    compare();
    expect(cells()).toEqual(original);

    db.run(
      `UPDATE agent_work_activity SET count = count + 1 WHERE host = ? AND session_id = 'receiver'
      AND bucket_at = ? AND kind = 'model'`,
      [host, q(2)]
    );
    dirtyQuarter("receiver", q(2));
    compare();

    db.run(
      `UPDATE membership_claims SET from_at = ? WHERE issue_key = 'DEMO-1' AND host = ? AND session_id = 'receiver'`,
      [claimFrom - 1, host]
    );
    dirtySession("receiver");
    compare();

    db.run(
      `UPDATE memberships SET issue_key = 'OTHER-1', evidence = '["title"]'
      WHERE issue_key = 'DEMO-1' AND host = ? AND session_id = 'receiver'`,
      [host]
    );
    dirtySession("receiver");
    compare();
    expect(cells()).toContainEqual(
      expect.objectContaining({ scope_kind: "issue", scope_id: "OTHER-1", kind: "model", count: 5 })
    );
    expect(cells()).not.toContainEqual(
      expect.objectContaining({ scope_kind: "issue", scope_id: "DEMO-1", kind: "model" })
    );

    db.run(
      `UPDATE agent_work_activity SET bucket_at = ?, first_at = ?, last_at = ?
      WHERE host = ? AND session_id = 'receiver' AND kind = 'model'`,
      [q(3), q(3) + 10, q(3) + 20, host]
    );
    dirtyQuarter("receiver", q(2));
    dirtyQuarter("receiver", q(3));
    compare();

    db.run("DELETE FROM agent_work_activity WHERE host = ? AND session_id = 'receiver'", [host]);
    for (const at of [q(1), q(2), q(3)]) dirtyQuarter("receiver", at);
    compare();

    db.run(
      `INSERT INTO memberships (issue_key, host, session_id, title, started_at, ended_at, evidence)
      VALUES ('DEMO-2', ?, 'fresh', 'Fresh session', ?, ?, '["title"]')`,
      [host, q(3), q(5)]
    );
    db.run("INSERT INTO session_spans VALUES (?, 'fresh', ?, ?)", [host, q(3), q(5)]);
    db.run(
      `INSERT INTO agent_work_activity VALUES (?, 'fresh', ?, 'command', 'fresh', 1, 0,
      NULL, NULL, ?, ?)`,
      [host, q(3), q(3), q(3)]
    );
    dirtySession("fresh");
    dirtyQuarter("fresh", q(3));
    compare();

    db.run("UPDATE agent_work_generation SET complete_from = ?, complete_to = ?", [q(2), q(5)]);
    db.run("DELETE FROM agent_work_deliveries WHERE bucket_at = ?", [q(1)]);
    db.run(
      `INSERT INTO agent_work_deliveries VALUES (?, 'receiver', ?, 'Sender', 'envoy-agent', 4,
      'sender', ?, 'OTHER-1', 'OTHER-1', ?, ?)`,
      [host, q(4), remote, q(4) + 10, q(4) + 20]
    );
    dirtyQuarter("receiver", q(1));
    dirtyQuarter("receiver", q(4));
    compare(q(5));
    expect(cells()).not.toContainEqual(expect.objectContaining({ bucket_at: q(1) }));
    expect(cells()).toContainEqual(
      expect.objectContaining({
        scope_kind: "issue",
        scope_id: "OTHER-1",
        bucket_at: q(4),
        kind: "message",
        count: 4,
      })
    );

    db.run("DELETE FROM memberships WHERE host = ? AND session_id = 'receiver'", [host]);
    publish(q(5));
    const missedOldScope = cells();
    expect(missedOldScope).not.toEqual(full(q(5)));
  });
});

test("reassigns an ended issue's project cells without dirty sessions or a fact reread", async () => {
  const sessions = [
    { issue: "DEMO-1", session: "moved", count: 1 },
    { issue: "DEMO-2", session: "demo", count: 4 },
    { issue: "OTHER-1", session: "other", count: 4 },
  ];
  let movedProject = "DEMO";
  let factReads = 0;
  const endedAt = q(3);
  const reassigned: Sources = {
    ...sources,
    async *issues() {
      for (const { issue } of sessions) {
        const project = issue === "DEMO-1" ? movedProject : issue === "DEMO-2" ? "DEMO" : "OTHER";
        yield { key: issue, project, title: issue, status: null, ancestors: [] };
      }
    },
    async *memberships() {
      for (const { issue, session } of sessions) {
        yield {
          issueKey: issue,
          host,
          sessionId: session,
          title: session,
          role: null,
          startedAt: from,
          endedAt,
          evidence: ["title"],
        };
      }
    },
    async *transcriptSpans(cut) {
      for (const { session } of sessions) {
        if (!cut.sessions || cut.sessions.some(({ sessionId }) => sessionId === session)) {
          yield { host, sessionId: session, from, to: endedAt - 1 };
        }
      }
    },
    async *changedSessions() {},
  };
  const reader: StoreReader = async function* (sql, params, decode) {
    if (q(2) < Number(params.from) || q(2) >= Number(params.to)) return;
    if (params.sessions === undefined && sql.includes("FROM transcripts.tool_calls")) {
      for (const { session } of sessions) yield decode({ host, sessionId: session });
      return;
    }
    if (!sql.includes("sumOrNull(f.durationMs)")) return;
    factReads++;
    for (const { session, count } of sessions) {
      if (!(params.sessions as readonly string[]).includes(session)) continue;
      yield decode({
        host,
        sessionId: session,
        bucketAt: q(2),
        kind: "command",
        name: "git",
        count,
        timed: count,
        durationMs: count * 100,
        outputTokens: null,
        channel: null,
        peerSession: null,
        firstAt: q(2) + 10,
        lastAt: q(2) + 20,
      });
    }
  };
  const model = registerSurfaces([agentWork], reader).openWriter(
    join(directories(), "activity.sqlite")
  );
  try {
    const signal = new AbortController().signal;
    const cellRows = model.db.query(`SELECT * FROM agent_work_summary_cells
      WHERE scope_kind IN ('all', 'issue') ORDER BY scope_kind, scope_id, bucket_at, kind, name`);
    const projectRows = model.db.query(`SELECT scope_id, count FROM agent_work_summary_cells
      WHERE scope_kind = 'project' AND kind = 'command' ORDER BY scope_id`);
    const factRows = model.db.query(
      "SELECT * FROM agent_work_activity ORDER BY host, session_id, bucket_at, kind, name"
    );
    await model.refresh(reassigned, { from, to, observedAt: to }, signal);
    await model.fillHistory(Date.now() + 60_000, signal);
    const originalFacts = factRows.all();
    const originalIssueAndAll = cellRows.all();
    expect(originalFacts).toHaveLength(3);
    expect(projectRows.all()).toEqual([
      { scope_id: "DEMO", count: 5 },
      { scope_id: "OTHER", count: 4 },
    ]);
    expect(factReads).toBe(1);
    const upgrade = () => {
      model.db.transaction(() => {
        model.db.run("DROP TABLE agent_work_summary_issue_projects");
        model.db.run("DELETE FROM schema_migrations WHERE id = ?", [
          summaryIssueProjectsMigration.id,
        ]);
      })();
      migrate(model.db, agentWork.migrations);
    };
    upgrade();
    const projects = model.db.query<{ issue_key: string; project: string }, []>(
      "SELECT * FROM agent_work_summary_issue_projects ORDER BY issue_key"
    );
    expect(projects.all()).toEqual([
      { issue_key: "DEMO-1", project: "DEMO" },
      { issue_key: "DEMO-2", project: "DEMO" },
      { issue_key: "OTHER-1", project: "OTHER" },
    ]);
    expect(cellRows.all()).toEqual(originalIssueAndAll);

    movedProject = "OTHER";
    await model.refresh(reassigned, { from, to, observedAt: to + 1 }, signal);
    expect(model.db.query("SELECT * FROM temp.agent_work_refresh_sessions").all()).toEqual([]);
    expect(model.db.query("SELECT * FROM temp.agent_work_refresh_quarters").all()).toEqual([]);
    expect(factReads).toBe(1);
    expect(factRows.all()).toEqual(originalFacts);
    expect(cellRows.all()).toEqual(originalIssueAndAll);
    expect(projectRows.all()).toEqual([
      { scope_id: "DEMO", count: 4 },
      { scope_id: "OTHER", count: 5 },
    ]);
    expect(
      model.db
        .query(
          "SELECT DISTINCT scope_kind, scope_id FROM temp.agent_work_summary_jobs ORDER BY scope_kind, scope_id"
        )
        .all()
    ).toEqual([
      { scope_kind: "project", scope_id: "DEMO" },
      { scope_kind: "project", scope_id: "OTHER" },
    ]);
    expect(projects.get()?.project).toBe("OTHER");

    model.db.run("UPDATE agent_work_generation SET cells_id = 'old-stamp'");
    upgrade();
    expect(projects.all()).toEqual([]);
    expect(model.db.query("SELECT cells_id FROM agent_work_generation").get()).toEqual({
      cells_id: null,
    });
    expect(model.db.query("SELECT * FROM agent_work_summary_cell_state").get()).toBeNull();
  } finally {
    model.close();
  }
});
