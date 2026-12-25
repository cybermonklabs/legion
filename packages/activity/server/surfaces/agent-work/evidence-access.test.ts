import { expect, test } from "bun:test";
import { createHandler } from "../../http";
import type { Params, StoreReader } from "../../sources/store";
import type { Sources } from "../../sources/types";
import { registerSurfaces } from "../../surface-registry";
import * as timeline from "../timeline";
import { detailSchema, summarySchema } from "./contract";
import * as agentWork from "./index";
import { quarterHourMs } from "./window";

const from = Date.UTC(2026, 0, 2);
const at = from + 10;
const to = from + quarterHourMs;
const sources: Sources = {
  async *issues() {
    yield { key: "DEMO-1", project: "DEMO", title: null, status: null, ancestors: [] };
    yield { key: "OTHER-1", project: "OTHER", title: null, status: null, ancestors: [] };
  },
  async *memberships() {
    for (const [issueKey, sessionId] of [
      ["DEMO-1", "selected"],
      ["OTHER-1", "foreign"],
    ] as const) {
      yield {
        issueKey,
        sessionId,
        host: "fixture-host",
        title: null,
        role: null,
        startedAt: from,
        endedAt: to,
        evidence: ["title"],
      };
    }
  },
  async *transcriptSpans() {
    yield { host: "fixture-host", sessionId: "selected", from, to: to - 1 };
    yield { host: "fixture-host", sessionId: "foreign", from, to: to - 1 };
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

test("only a focused evidence request for an event in scope reads session text", async () => {
  const reads: Params[] = [];
  const store: StoreReader = async function* (_sql, params) {
    reads.push(params);
    yield* [];
  };
  const registry = registerSurfaces([agentWork, timeline], store);
  const model = registry.openWriter(":memory:");
  const signal = new AbortController().signal;
  try {
    const { id } = await model.refresh(sources, { from, to }, signal);
    reads.length = 0;
    const bucket = model.db.query(`INSERT INTO agent_work_activity
      (host, session_id, bucket_at, kind, name, count, timed, duration_ms, first_at, last_at)
      VALUES ('fixture-host', ?, ?, 'command', 'git', 2, 2, 500, ?, ?)`);
    bucket.run("selected", from, at, at + 10);
    bucket.run("foreign", from, at, at + 10);
    const handle = createHandler(registry.routes({ model, sources }));
    const request = (path: string, extra: Record<string, string>, authorized = true) => {
      const params = new URLSearchParams({
        root: "DEMO-1",
        generation: id,
        section: "command",
        ...extra,
      });
      return handle(
        new Request(`http://localhost/api/agent-work/${path}?${params}`, {
          headers: authorized ? { "Tailscale-User-Login": "fixture" } : {},
        })
      );
    };
    const list = await request("detail", {});
    expect(list.status).toBe(200);
    const [selectedBucket] = detailSchema.parse(await list.json()).events.rows;
    expect(selectedBucket).toMatchObject({ session: "selected", detail: null, count: 2 });
    if (!selectedBucket) throw new Error("The selected command bucket is missing.");
    const foreignList = await request("detail", { root: "OTHER-1" });
    const [foreignBucket] = detailSchema.parse(await foreignList.json()).events.rows;
    expect(foreignBucket).toMatchObject({ session: "foreign", detail: null, count: 2 });
    if (!foreignBucket) throw new Error("The foreign command bucket is missing.");
    expect(reads).toHaveLength(0);
    const selected = {
      entryHost: "fixture-host",
      entrySession: "selected",
      entryAt: selectedBucket.at,
      entryId: selectedBucket.id,
    };
    const denied = await request("evidence", selected, false);
    expect(denied.status).toBe(401);
    expect(reads).toHaveLength(0);
    const outside = await request("evidence", {
      ...selected,
      entrySession: "foreign",
      entryId: foreignBucket.id,
      entryAt: foreignBucket.at,
    });
    expect(outside.status).toBe(404);
    expect(await outside.json()).toMatchObject({ error: { code: "evidence_not_in_scope" } });
    expect(reads).toHaveLength(0);
    const stale = await request("evidence", { ...selected, generation: "another-generation" });
    expect(stale.status).toBe(409);
    expect(reads).toHaveLength(0);
    const allowed = await request("evidence", selected);
    expect(allowed.status).toBe(200);
    expect(await allowed.json()).toMatchObject({
      receipt: { generation: id },
      events: { rows: [], next: null },
    });
    expect(reads.length).toBeGreaterThan(0);
    for (const params of reads) {
      const value = JSON.stringify(params);
      expect(value).toContain("fixture-host");
      expect(value).toContain("selected");
      expect(value).not.toContain("foreign");
    }
  } finally {
    model.close();
  }
});

test("a core refresh transfers a session's existing summary cells to its new issue", async () => {
  let destination = "DEMO-1";
  const moving: Sources = {
    ...sources,
    async *memberships() {
      yield {
        issueKey: destination,
        host: "fixture-host",
        sessionId: "selected",
        title: null,
        role: null,
        startedAt: from,
        endedAt: to,
        evidence: ["title"],
      };
    },
    async *changedSessions() {
      yield { host: "fixture-host", sessionId: "selected" };
    },
    async *transcriptSpans() {
      yield { host: "fixture-host", sessionId: "selected", from, to: to - 1 };
    },
  };
  let captured = 0;
  const store: StoreReader = async function* (sql, params, decode) {
    if (params.sessions === undefined && sql.includes("FROM transcripts.tool_calls")) {
      yield decode({ host: "fixture-host", sessionId: "selected" });
      return;
    }
    if (!sql.includes("sumOrNull(f.durationMs)")) return;
    captured++;
    yield decode({
      host: "fixture-host",
      sessionId: "selected",
      bucketAt: from,
      kind: "command",
      name: "git",
      count: 2,
      timed: 2,
      durationMs: 500,
      outputTokens: null,
      channel: null,
      peerSession: null,
      firstAt: at,
      lastAt: at + 10,
    });
  };
  const registry = registerSurfaces([agentWork], store);
  const model = registry.openWriter(":memory:");
  const signal = new AbortController().signal;
  try {
    const handler = createHandler(registry.routes({ model, sources: moving }));
    const summary = async (root: string) => {
      const response = await handler(
        new Request(`http://localhost/api/agent-work?root=${root}`, {
          headers: { "Tailscale-User-Login": "fixture" },
        })
      );
      expect(response.status).toBe(200);
      return summarySchema.parse(await response.json());
    };
    await model.refresh(moving, { from, to, observedAt: to }, signal);
    expect((await summary("DEMO-1")).totals.commands).toBe(2);
    expect((await summary("OTHER-1")).totals.commands).toBe(0);
    expect(captured).toBe(1);

    destination = "OTHER-1";
    const next = await model.refresh(moving, { from, to, observedAt: to + 1 }, signal);
    const previousIssue = await summary("DEMO-1");
    const nextIssue = await summary("OTHER-1");
    expect(previousIssue.receipt.generation).toBe(next.id);
    expect(nextIssue.receipt.generation).toBe(next.id);
    expect(previousIssue.totals.commands).toBe(0);
    expect(nextIssue.totals.commands).toBe(2);
    expect(
      model.db.query(`SELECT cells_id FROM agent_work_generation WHERE id = ?`).get(next.id)
    ).toEqual({ cells_id: next.id });
    expect(
      model.db
        .query(`SELECT scope_id, count FROM agent_work_summary_cells
        WHERE scope_kind = 'issue' AND kind = 'command'`)
        .all()
    ).toEqual([{ scope_id: "OTHER-1", count: 2 }]);
    expect(
      model.db
        .query(`SELECT scope_id FROM temp.agent_work_summary_jobs
        WHERE scope_kind = 'issue' ORDER BY scope_id`)
        .all()
    ).toEqual([{ scope_id: "DEMO-1" }, { scope_id: "OTHER-1" }]);
    expect(captured).toBe(1);
  } finally {
    model.close();
  }
});
