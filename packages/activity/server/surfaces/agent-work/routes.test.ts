import { expect, test } from "bun:test";
import { createHandler } from "../../http";
import { type Model, openModel } from "../../model";
import { withSelection } from "../../selection";
import type { StoreReader } from "../../sources/store";
import type { MembershipRecord, Sources } from "../../sources/types";
import * as timeline from "../timeline";
import type { WorkEvent, WorkSummary } from "./contract";
import * as agentWork from "./index";
import { AgentWorkRead } from "./read";
import { publishSummaries } from "./summary-snapshot";
import { quarterHourMs } from "./window";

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

    const launch = db.query("INSERT INTO agent_work_launches VALUES (?, ?, ?, ?, ?, ?)");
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
      count: 5,
      recipients: 2,
    });
    const claims = result.receipt.coverage.find(({ source }) => source === "issue claims");
    expect(claims).toMatchObject({ state: "partial" });
    expect(claims?.detail).toContain("commands");
    expect(claims?.detail).toContain("messages received");
    expect(claims?.detail).toContain("messages between issues");
    expect((await summary(get, { root: "DEMO-1", related: "DEMO-2" })).totals).toEqual(
      result.totals
    );
  });
});

test("keeps rolling bounds on the published quarters and labels an empty complete window", async () => {
  await fixture(async (get) => {
    const rolling = await summary(get, { hours: "24" });
    expect(rolling.receipt.window).toEqual({ from: stamp(q(1)), to: stamp(q(4)) });
    const empty = await summary(get, { from: stamp(from), to: stamp(from + 1) });
    expect(empty.totals.commands).toBe(0);
    expect(empty.receipt.coverage).toContainEqual(
      expect.objectContaining({ source: "agent work window", state: "unknown" })
    );
    expect((await summary(get, { project: "MISSING" })).totals).toEqual(empty.totals);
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

test("prepared and computed summaries agree for exact bounds and partial claims", async () => {
  await fixture(async (get, { db }, generation) => {
    const queries: Record<string, string>[] = [
      { hours: "24" },
      { scope: "all", hours: "168" },
      { project: "MISSING", hours: "24" },
    ];
    const expected = await Promise.all(queries.map((query) => summary(get, query)));
    db.transaction(() => publishSummaries(db, generation, from, to))();
    expect(await Promise.all(queries.map((query) => summary(get, query)))).toEqual(expected);
  });
});
