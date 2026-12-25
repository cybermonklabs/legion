import { expect, test } from "bun:test";
import { createHandler } from "../../http";
import { type Model, openModel } from "../../model";
import { withSelection } from "../../selection";
import type { StoreReader } from "../../sources/store";
import type { MembershipRecord, Sources } from "../../sources/types";
import { loadSurfaceModules } from "../../surface-modules";
import { registerSurfaces } from "../../surface-registry";
import * as timeline from "../timeline";
import * as agentWork from "./index";
import { AgentWorkRead, type EventPoint } from "./read";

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
    generation: string,
    model: Model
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
      model.db.run("INSERT OR IGNORE INTO agent_work_generation(id) VALUES (?)", [generation.id]);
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
        `UPDATE agent_work_events SET detail = 'Fixture detail', result = 'Fixture result',
        before_at = ?, before_text = 'Read the plan',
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
      model.db.run("UPDATE agent_work_generation SET buckets_id = NULL");
    }
    const handler = createHandler(routes);
    await run(
      (path, query = {}) => {
        const url = new URL(path, "http://localhost");
        url.search = new URLSearchParams({
          ...(query.root === undefined ? { project: "DEMO" } : {}),
          from: stamp(0),
          to: stamp(60),
          ...query,
        }).toString();
        return handler(new Request(url, { headers: { "Tailscale-User-Login": "test" } }));
      },
      generation.id,
      model
    );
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

test("preserves the compaction mark and withholds stored transcript text from evidence pages", async () => {
  await fixture(async (get, generation) => {
    const response = await get("/api/agent-work/detail", { section: "compaction", generation });
    expect(response.status).toBe(200);
    expect(await response.json()).toMatchObject({
      events: {
        rows: [
          { id: "mark", at: stamp(23), detail: null, result: null, before: null, after: null },
        ],
      },
    });
  });
});

test("verifies an exact event key before a text read, including either side of a direct delivery", async () => {
  await fixture(async (_get, _generation, model) => {
    const focus = { host: null, session: null, issue: null, experimentId: null };
    const scope = { kind: "project", project: "DEMO" } as const;
    withSelection(model, { scope, window: { from: stamp(20), to: stamp(40) } }, (read) => {
      const reader = new AgentWorkRead(model.db, read, focus);
      expect(typeof reader.eventInScope).toBe("function");
      const command: EventPoint = {
        host,
        session: "receiver",
        at: at(20),
        id: "edge",
        section: "command",
      };
      const inbound: EventPoint = {
        host,
        session: "receiver",
        at: at(25),
        id: "second",
        section: "between",
      };
      const outbound: EventPoint = {
        host,
        session: senderSession,
        at: at(27),
        id: "outgoing",
        section: "between",
      };
      expect(reader.eventInScope(command)).toBe(true);
      expect(reader.eventInScope(inbound)).toBe(true);
      expect(reader.eventInScope(outbound)).toBe(true);
      expect(reader.eventInScope({ ...outbound, section: "message" })).toBe(false);
      expect(reader.eventInScope({ ...inbound, at: at(28), id: "relayed" })).toBe(false);
      expect(reader.eventInScope({ ...inbound, session: "shared", at: at(26), id: "third" })).toBe(
        false
      );
      expect(reader.eventInScope({ ...command, host: "other-host", at: at(25), id: "peer" })).toBe(
        false
      );
      expect(reader.eventInScope({ ...command, at: at(40), id: "end" })).toBe(false);
      expect(reader.eventInScope({ ...command, at: at(20) + 1 })).toBe(false);
      expect(reader.eventInScope({ ...command, id: "absent" })).toBe(false);
    });
    withSelection(
      model,
      {
        scope: { kind: "roots", roots: ["DEMO-1", "DEMO-2"] },
        window: { from: stamp(0), to: stamp(60) },
      },
      (read) => {
        const reader = new AgentWorkRead(model.db, read, focus);
        expect(
          reader.eventInScope({
            host,
            session: senderSession,
            at: at(27),
            id: "outgoing",
            section: "between",
          })
        ).toBe(true);
        expect(
          reader.eventInScope({
            host,
            session: "receiver",
            at: at(40),
            id: "end",
            section: "command",
          })
        ).toBe(false);
      }
    );
  });
});

test("reports the displayed recipient's coverage without widening delivery eligibility", async () => {
  await fixture(async (_get, _generation, model) => {
    model.db.run(
      `INSERT INTO agent_work_events
      (host, session_id, at, id, kind, name, peer_host, peer_session, channel)
      VALUES ('other-host', 'receiver', ?, 'outside-recipient', 'message', 'Sender', ?, 'receiver', 'envoy-agent')`,
      [at(25), host]
    );
    const focus = { host: null, session: null, issue: null, experimentId: null };
    const scope = { kind: "project", project: "DEMO" } as const;
    withSelection(model, { scope, window: { from: stamp(20), to: stamp(40) } }, (read) => {
      const recipient = { host: "other-host", session: "receiver" };
      const reader = new AgentWorkRead(model.db, read, focus, recipient);
      const transcripts = reader.receipt.coverage.filter(({ source }) => source === "transcripts");
      expect(transcripts.map(({ host }) => host)).toEqual(["other-host"]);
      const point = { ...recipient, at: at(25), id: "outside-recipient" };
      expect(reader.eventInScope({ ...point, section: "between" })).toBe(true);
      expect(reader.eventInScope({ ...point, section: "message" })).toBe(false);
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
    const metadata = {
      durationMs: null,
      outputTokens: null,
      peerSession: null,
      peerHost: null,
      channel: null,
    };
    if (sessions.includes("shared")) {
      for (const [id, time] of [
        ["week-left", weekStart],
        ["day-left", dayStart],
        ["last", end - 1],
      ] as const) {
        yield decode({
          ...metadata,
          host,
          sessionId: "shared",
          at: time,
          id: `command-${id}`,
          kind: "command",
          name: "git",
          durationMs: "100",
        });
      }
    }
    if (sessions.includes("receiver")) {
      yield decode({
        ...metadata,
        host,
        sessionId: "receiver",
        at: at(22),
        id: "message-delivery",
        kind: "message",
        name: senderSession,
        peerSession: senderSession,
        channel: "codex-agent",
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
    model.db.run("UPDATE agent_work_generation SET buckets_id = NULL");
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

test("counts complete minutes and exact fragments at request and claim boundaries", async () => {
  await fixture(async (get, generation, model) => {
    const { db } = model;
    db.run(
      `UPDATE membership_claims SET from_at = ?, to_at = ?
      WHERE issue_key = 'DEMO-1' AND host = ? AND session_id = 'receiver'`,
      [at(20) + 10, at(23) + 35, host]
    );
    const insert = db.query(`INSERT INTO agent_work_events
      (host, session_id, at, id, kind, name, duration_ms, output_tokens)
      VALUES (?, 'receiver', ?, ?, ?, ?, ?, ?)`);
    for (const [when, duration] of [
      [at(20) + 9, 999],
      [at(20) + 10, 10],
      [at(20) + 12, null],
      [at(21) + 13, 20],
      [at(23) + 24, 30],
      [at(23) + 25, 40],
      [at(23) + 35, 999],
    ] as const) {
      insert.run(host, when, `slice-${when}`, "command", "slice", duration, null);
    }
    for (const [when, tokens] of [
      [at(20) + 10, 12],
      [at(21) + 13, null],
      [at(23) + 24, 0],
      [at(23) + 25, 50],
    ] as const) {
      insert.run(host, when, `model-${when}`, "model", "slice-model", null, tokens);
    }
    const params = [
      {
        root: "DEMO-1",
        from: new Date(at(20) + 5).toISOString(),
        to: new Date(at(23) + 25).toISOString(),
      },
      {
        root: "DEMO-1",
        from: new Date(at(20) + 11).toISOString(),
        to: new Date(at(20) + 18).toISOString(),
      },
      { root: "DEMO-1", from: new Date(at(20) + 5).toISOString(), to: stamp(24) },
      { root: "MISSING-1", from: stamp(20), to: stamp(24) },
    ];
    const summaries = async () =>
      Promise.all(
        params.map(async (query) => {
          const response = await get("/api/agent-work", query);
          expect(response.status).toBe(200);
          return response.json();
        })
      );
    const raw = await summaries();
    expect(raw[0].commands).toContainEqual({ name: "slice", count: 4, timed: 3, durationMs: 60 });
    expect(raw[0].models).toEqual([{ name: "slice-model", count: 3, outputTokens: 12 }]);
    expect(raw[1].commands).toEqual([{ name: "slice", count: 1, timed: 0, durationMs: null }]);
    expect(raw[2].commands).toContainEqual({ name: "slice", count: 5, timed: 4, durationMs: 100 });
    expect(raw[3].totals.commands).toBe(0);

    db.run("DELETE FROM agent_work_buckets");
    db.run(`INSERT INTO agent_work_buckets
      SELECT host, session_id, at / 60000 * 60000, kind, name, count(*), count(duration_ms),
        sum(duration_ms), sum(output_tokens)
      FROM agent_work_events GROUP BY host, session_id, 3, kind, name`);
    db.run("UPDATE agent_work_generation SET buckets_id = ?", [generation]);
    expect(await summaries()).toEqual(raw);

    db.run("DELETE FROM agent_work_events WHERE id = ?", [`slice-${at(21) + 13}`]);
    expect(await summaries()).toEqual(raw);
    db.run("UPDATE agent_work_generation SET buckets_id = 'stale'");
    const changed = await summaries();
    expect(changed[0].commands).toContainEqual({
      name: "slice",
      count: 3,
      timed: 2,
      durationMs: 40,
    });
  });
});

test("counts the strongest UTC quarter and clips its recipients to the selection", async () => {
  await fixture(async (get, _generation, { db }) => {
    const add = db.query(`INSERT INTO agent_work_events (host, session_id, at, id, kind, name)
      VALUES (?, ?, ?, ?, 'message', 'Burst')`);
    add.run(host, "shared", at(30) - 1, "previous-quarter");
    add.run(host, "receiver", at(30), "new-quarter");
    add.run(host, "receiver", at(30) + 1, "same-recipient");
    add.run(host, "shared", at(30) + 2, "other-recipient");
    add.run(host, "shared", at(30) + 3, "excluded-end");

    const response = await get("/api/agent-work", {
      from: new Date(at(30) - 1).toISOString(),
      to: new Date(at(30) + 3).toISOString(),
    });
    expect(response.status).toBe(200);
    expect(await response.json()).toMatchObject({
      totals: { messages: 4 },
      senders: [{ name: "Burst", count: 4 }],
      peak: {
        from: stamp(30),
        to: new Date(at(30) + 3).toISOString(),
        sender: "Burst",
        count: 3,
        recipients: 2,
      },
    });
  });
});

test("recomputes the UTC-quarter peak on a persisted pre-bucket model", async () => {
  await fixture(async (get, generation, { db }) => {
    const path = "/api/agent-work";
    const current = await (await get(path)).json();
    const { receipt: _receipt, focus: _focus, modelClock: _clock, ...legacy } = current;
    legacy.peak = { ...legacy.peak, from: stamp(11), to: stamp(26) };
    db.run("ALTER TABLE agent_work_generation DROP COLUMN buckets_id");
    db.run("INSERT INTO agent_work_summaries VALUES (?, 'DEMO', ?, ?, ?)", [
      generation,
      start,
      end,
      JSON.stringify(legacy),
    ]);
    const response = await get(path);
    expect(response.status).toBe(200);
    expect((await response.json()).peak).toEqual(current.peak);
  });
});

test("reads filtered evidence before the next writer migration", async () => {
  const model = openModel(":memory:", [
    ...agentWork.migrations.filter(({ id }) => id === "agent-work.001"),
    ...timeline.migrations,
  ]);
  try {
    const generation = await model.refresh(
      sources,
      { from: start, to: end, observedAt: end },
      new AbortController().signal,
      timeline.refresh()
    );
    model.db.run("INSERT INTO agent_work_generation(id) VALUES (?)", [generation.id]);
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
