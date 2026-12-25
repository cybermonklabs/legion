import { expect, test } from "bun:test";
import { createHandler } from "../../http";
import { openModel } from "../../model";
import type { StoreReader } from "../../sources/store";
import type { MembershipRecord, Sources } from "../../sources/types";
import { loadSurfaceModules } from "../../surface-modules";
import { registerSurfaces } from "../../surface-registry";
import * as timeline from "../timeline";
import * as agentWork from "./index";

const start = Date.UTC(2026, 0, 2);
const minute = 60_000;
const end = start + 60 * minute;
const at = (n: number) => start + n * minute;
const stamp = (n: number) => new Date(at(n)).toISOString();
const keys = ["DEMO-1", "DEMO-2", "OTHER-1"];
const host = "fixture-host";
const senderSession = "ses_sender";
const sources: Sources = {
  async *issues() {
    for (const key of keys) {
      yield { key, project: key.split("-")[0] ?? "", title: key, status: null, ancestors: [] };
    }
  },
  async *memberships() {
    const link = (
      issueKey: string,
      sessionId: string,
      evidence: MembershipRecord["evidence"],
      machine = host
    ): MembershipRecord => ({
      issueKey,
      host: machine,
      sessionId,
      title: sessionId,
      role: null,
      startedAt: start,
      endedAt: end,
      evidence,
      ...(evidence.includes("claim") ? { claimPeriods: [{ from: at(20), to: at(40) }] } : {}),
    });
    yield link("DEMO-1", "receiver", ["claim"]);
    yield link("DEMO-2", "shared", ["title"]);
    yield link("DEMO-1", "shared", ["parent"]);
    yield link("OTHER-1", senderSession, ["title"]);
    yield link("OTHER-1", "receiver", ["title"], "other-host");
  },
  async *activity() {},
  async *intervals() {},
  async *markers() {},
  async *transcriptSpans() {
    for await (const row of sources.memberships(
      { from: start, to: end, previous: null },
      new AbortController().signal
    )) {
      if (row.issueKey === "DEMO-1" && row.sessionId === "shared") continue;
      yield { host: row.host, sessionId: row.sessionId, from: start, to: end - 1 };
    }
  },
  async coverage() {
    return [host, "other-host"].map((machine) => ({
      source: "transcripts",
      host: machine,
      through: end,
      state: "complete" as const,
      detail: null,
    }));
  },
  async transcript() {
    return [];
  },
};

const store: StoreReader = async function* () {};

async function fixture(
  run: (
    get: (path: string, query?: Record<string, string>) => Promise<Response>,
    generation: string
  ) => Promise<void>
) {
  const registry = registerSurfaces(await loadSurfaceModules(), store);
  const model = registry.openWriter(":memory:");
  try {
    const generation = await model.refresh(
      sources,
      { from: start, to: end, observedAt: end },
      new AbortController().signal
    );
    const routes = registry.routes({ model, sources });
    if (routes.some(({ path }) => path === "/api/agent-work")) {
      model.db.run("INSERT OR IGNORE INTO agent_work_generation VALUES (?)", [generation.id]);
      const put = model.db.query(`INSERT INTO agent_work_events
        (host, session_id, at, id, kind, name, duration_ms, peer_host, peer_session, channel)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`);
      put.run(host, "receiver", at(19), "outside", "command", "git", 800, null, null, null);
      put.run(host, "receiver", at(20), "edge", "command", "git", 100, null, null, null);
      put.run(host, "receiver", at(40), "end", "command", "git", 800, null, null, null);
      put.run(host, "shared", at(21), "shared", "command", "git", null, null, null, null);
      put.run("other-host", "receiver", at(25), "peer", "command", "git", 900, null, null, null);
      put.run(
        host,
        "receiver",
        at(22),
        "first",
        "message",
        "Sender",
        null,
        host,
        senderSession,
        "envoy-agent"
      );
      put.run(
        host,
        "receiver",
        at(25),
        "second",
        "message",
        "Sender",
        null,
        host,
        senderSession,
        "codex-agent"
      );
      put.run(
        host,
        "shared",
        at(26),
        "third",
        "message",
        "Sender",
        null,
        host,
        senderSession,
        "envoy-agent"
      );
      put.run(
        host,
        senderSession,
        at(27),
        "outgoing",
        "message",
        "Receiver",
        null,
        host,
        "receiver",
        "envoy-agent"
      );
      put.run(
        host,
        "receiver",
        at(28),
        "relayed",
        "message",
        "Dispatch",
        null,
        host,
        senderSession,
        "dispatch-relay"
      );
      put.run(
        host,
        "receiver",
        at(23),
        "mark",
        "compaction",
        "Context compacted",
        null,
        null,
        null,
        null
      );
      model.db.run(
        `UPDATE agent_work_events SET before_at = ?, before_text = 'Read the plan',
        after_at = ?, after_text = 'Run the tests' WHERE id = 'mark'`,
        [at(21), at(24)]
      );
      for (let index = 0; index < 51; index++) {
        put.run(
          host,
          "receiver",
          at(30),
          `usage-${100 + index}`,
          "model",
          "Fixture model",
          null,
          null,
          null,
          null
        );
      }
      model.db.run("DELETE FROM agent_work_summaries");
    }
    const handler = createHandler(routes);
    await run((path, query = {}) => {
      const url = new URL(path, "http://localhost");
      url.search = new URLSearchParams({
        project: "DEMO",
        from: stamp(0),
        to: stamp(60),
        ...query,
      }).toString();
      return handler(new Request(url, { headers: { "Tailscale-User-Login": "test" } }));
    }, generation.id);
  } finally {
    model.close();
  }
}

test("counts only events inside claim periods and counts a shared session once", async () => {
  await fixture(async (get) => {
    const response = await get("/api/agent-work");
    expect(response.status).toBe(200);
    expect(await response.json()).toMatchObject({
      totals: { commands: 2, messages: 4, compactions: 1, betweenIssues: 3 },
      commands: [{ name: "git", count: 2, timed: 1, durationMs: 100 }],
      peak: { sender: "Sender", count: 3, recipients: 2 },
    });
    const wrongHost = await get("/api/agent-work", { host: "other-host", session: "receiver" });
    expect(wrongHost.status).toBe(404);
  });
});

test("places verified Envoy and Codex deliveries between issues with one tie at each endpoint", async () => {
  await fixture(async (get, generation) => {
    const response = await get("/api/agent-work/detail", { section: "between", generation });
    expect(response.status).toBe(200);
    const { events } = await response.json();
    expect(
      events.rows.map((row: { id: string; sourceIssue: string; targetIssue: string }) => [
        row.id,
        row.sourceIssue,
        row.targetIssue,
      ])
    ).toEqual([
      ["outgoing", "DEMO-1", "OTHER-1"],
      ["second", "OTHER-1", "DEMO-1"],
      ["first", "OTHER-1", "DEMO-1"],
    ]);
  });
});

test("filters project evidence by sender and command name inside the selection", async () => {
  await fixture(async (get, generation) => {
    const sender = await get("/api/agent-work/detail", {
      section: "message",
      generation,
      sender: "Sender",
      bucketFrom: stamp(23),
      bucketTo: stamp(26),
    });
    expect(sender.status).toBe(200);
    expect((await sender.json()).events.rows.map((row: { id: string }) => row.id)).toEqual([
      "second",
    ]);

    const command = await get("/api/agent-work/detail", {
      section: "command",
      generation,
      name: "git",
    });
    expect(command.status).toBe(200);
    expect((await command.json()).events.rows.map((row: { id: string }) => row.id)).toEqual([
      "shared",
      "edge",
    ]);

    const wrongProject = await get("/api/agent-work/detail", {
      section: "command",
      generation,
      name: "git",
      project: "MISSING",
    });
    expect(wrongProject.status).toBe(200);
    expect((await wrongProject.json()).events.rows).toEqual([]);
  });
});

test("returns both actions beside a compaction in the focused session", async () => {
  await fixture(async (get, generation) => {
    const response = await get("/api/agent-work/detail", {
      section: "compaction",
      generation,
      issue: "DEMO-1",
      host,
      session: "receiver",
    });
    expect(response.status).toBe(200);
    expect(await response.json()).toMatchObject({
      events: {
        rows: [
          {
            at: stamp(23),
            before: { at: stamp(21), text: "Read the plan" },
            after: { at: stamp(24), text: "Run the tests" },
          },
        ],
      },
    });
  });
});

test("continues past equal timestamps and refuses a cursor used for another focus or generation", async () => {
  await fixture(async (get, generation) => {
    const query = { section: "model", generation };
    const first = await get("/api/agent-work/detail", query);
    expect(first.status).toBe(200);
    const {
      events: { rows, next },
    } = await first.json();
    expect(rows).toHaveLength(50);
    expect(rows[0].id).toBe("usage-150");
    expect(typeof next).toBe("string");
    const second = await get("/api/agent-work/detail", { ...query, cursor: next });
    expect(await second.json()).toMatchObject({
      events: { rows: [{ id: "usage-100" }], next: null },
    });
    const wrongFocus = await get("/api/agent-work/detail", {
      ...query,
      cursor: next,
      host,
      session: "receiver",
    });
    expect(wrongFocus.status).toBe(400);
    const wrongGeneration = await get("/api/agent-work/detail", { ...query, generation: "older" });
    expect(wrongGeneration.status).toBe(409);
  });
});

test("publishes exact day and week summaries before Timeline and agrees with the fallback", async () => {
  const weekStart = end - 168 * 60 * minute;
  const dayStart = end - 24 * 60 * minute;
  const source: Sources = {
    ...sources,
    async *transcriptSpans(cut, signal) {
      for await (const span of sources.transcriptSpans?.(cut, signal) ?? []) {
        yield span.sessionId === "shared" ? { ...span, from: weekStart } : span;
      }
    },
  };
  const reader: StoreReader = async function* (sql, params, decode) {
    if (!sql.includes("entryId AS id")) return;
    const sessions = params.sessions as readonly string[];
    if (sessions.includes("shared")) {
      for (const [id, time] of [
        ["week-left", weekStart],
        ["day-left", dayStart],
        ["last", end - 1],
      ] as const) {
        yield decode({
          host,
          sessionId: "shared",
          at: time,
          id,
          kind: "command",
          label: "bash",
          detail: "git status",
          metric: "100",
          extra: null,
        });
      }
    }
    if (sessions.includes("receiver")) {
      yield decode({
        host,
        sessionId: "receiver",
        at: at(22),
        id: "delivery",
        kind: "message",
        label: "inter_agent",
        detail: `${senderSession} -> receiver\nMessage Type: MESSAGE\nTask name: receiver\nSender: ${senderSession}\nPayload:\nFixture message.`,
        metric: null,
        extra: null,
      });
    }
  };
  const model = openModel(":memory:", [...agentWork.migrations, ...timeline.migrations]);
  try {
    const [step] = agentWork.refresh(reader);
    const signal = new AbortController().signal;
    const generation = await model.refresh(
      source,
      { from: weekStart, to: end, observedAt: end },
      signal,
      [
        {
          prepare: (cut, signal) =>
            step.prepare(cut, signal, {
              allSessions: [
                [host, "shared"],
                [host, "receiver"],
                [host, senderSession],
              ],
              changedSessions: [],
            }),
        },
        ...timeline.refresh(),
      ]
    );
    const handle = createHandler(agentWork.routes({ model, sources: source, store: reader }));
    const get = async (params: Record<string, string>) => {
      const response = await handle(
        new Request(`http://localhost/api/agent-work?${new URLSearchParams(params)}`, {
          headers: { "Tailscale-User-Login": "test" },
        })
      );
      expect(response.status).toBe(200);
      return response.json();
    };
    expect(
      model.db.query("SELECT name FROM sqlite_schema WHERE name = 'agent_work_summaries'").get()
    ).toEqual({ name: "agent_work_summaries" });
    const queries: Record<string, string>[] = [
      { project: "DEMO", hours: "168" },
      { project: "DEMO", hours: "24" },
      { hours: "168" },
      { project: "OTHER", hours: "168" },
      { project: "MISSING", hours: "168" },
      { root: "DEMO-1", related: "DEMO-2", hours: "168" },
      { project: "DEMO", from: new Date(weekStart + 1).toISOString(), to: stamp(60) },
    ];
    const readAll = () => Promise.all(queries.map((params) => get(params)));
    const prepared = await readAll();
    expect(prepared.map((result) => result.totals.commands)).toEqual([3, 2, 3, 0, 0, 3, 2]);
    expect(prepared.map((result) => result.totals.betweenIssues)).toEqual([1, 1, 1, 1, 0, 1, 1]);
    expect(
      model.db
        .query("SELECT count(*) AS n FROM agent_work_summaries WHERE generation_id = ?")
        .get(generation.id)
    ).toEqual({ n: 6 });

    model.db.run("CREATE TEMP TABLE saved_summaries AS SELECT * FROM agent_work_summaries");
    model.db.run("DELETE FROM agent_work_summaries");
    expect(await readAll()).toEqual(prepared);

    model.db.run("INSERT INTO agent_work_summaries SELECT * FROM saved_summaries");
    model.db.run("DELETE FROM agent_work_events WHERE at = ?", [weekStart]);
    const exactWeek = { project: "DEMO", hours: "168" };
    expect(await get(exactWeek)).toEqual(prepared[0]);
    model.db.run("UPDATE agent_work_summaries SET generation_id = 'stale'");
    expect((await get(exactWeek)).totals.commands).toBe(2);
  } finally {
    model.close();
  }
});

test("reads filtered evidence before the next writer migration", async () => {
  const model = openModel(":memory:", [
    ...agentWork.migrations.filter(({ id }) => id !== "agent-work.002"),
    ...timeline.migrations,
  ]);
  try {
    const generation = await model.refresh(
      sources,
      { from: start, to: end, observedAt: end },
      new AbortController().signal,
      timeline.refresh()
    );
    model.db.run("INSERT INTO agent_work_generation VALUES (?)", [generation.id]);
    model.db.run(
      `INSERT INTO agent_work_events (host, session_id, at, id, kind, name)
      VALUES (?, 'receiver', ?, 'in-claim', 'command', 'git')`,
      [host, at(22)]
    );
    const handle = createHandler(agentWork.routes({ model, sources, store }));
    const url = `http://localhost/api/agent-work/detail?${new URLSearchParams({
      project: "DEMO",
      hours: "24",
      section: "command",
      name: "git",
      generation: generation.id,
    })}`;
    const response = await handle(
      new Request(url, { headers: { "Tailscale-User-Login": "test" } })
    );
    expect(response.status).toBe(200);
    expect((await response.json()).events.rows.map((row: { id: string }) => row.id)).toEqual([
      "in-claim",
    ]);
  } finally {
    model.close();
  }
});
