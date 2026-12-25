import { expect, spyOn, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { createHandler } from "../../http";
import { type ReadModel, surfacePreparation } from "../../model";
import type { StoreReader } from "../../sources/store";
import type { Sources } from "../../sources/types";
import { registerSurfaces } from "../../surface-registry";
import * as timeline from "../timeline";
import { detailSchema, summarySchema } from "./contract";
import * as agentWork from "./index";

const older = Date.UTC(2026, 0, 2, 22);
const middle = Date.UTC(2026, 0, 2, 23);
const newest = Date.UTC(2026, 0, 3);
const to = Date.UTC(2026, 0, 3, 0, 15);
const cut = { from: older, to, observedAt: to };
const host = "fixture-host";
const sessionId = "fixture-session";
const resetSession = "reset-session";
const launchParent = "launch-parent";
const signal = new AbortController().signal;
const stamp = (at: number) => new Date(at).toISOString();
const directories = temporaryDirectories("activity-agent-work-fill");
type Command = readonly [at: number, count: number, session: string, name?: string];
const commandCounts: readonly Command[] = [
  [older, 3, sessionId],
  [middle, 5, resetSession],
  [newest, 7, sessionId],
];

const sources: Sources = {
  async *issues() {
    yield { key: "DEMO-1", project: "DEMO", title: null, status: null, ancestors: [] };
  },
  async *memberships() {
    for (const session of [sessionId, resetSession, launchParent]) {
      yield {
        issueKey: "DEMO-1",
        host,
        sessionId: session,
        title: null,
        role: null,
        startedAt: older,
        endedAt: to,
        evidence: ["title"],
      };
    }
  },
  async *transcriptSpans() {
    for (const session of [sessionId, resetSession, launchParent])
      yield { host, sessionId: session, from: older, to: to + 900_000 };
  },
  async *activity() {},
  async *intervalRevisions() {
    yield { host, sessionId: resetSession, revision: "1", certified: true };
  },
  async *intervals() {
    yield {
      host,
      sessionId: resetSession,
      classified: { from: middle, to: middle + 1200 },
      intervals: [
        { from: middle, to: middle + 1200, state: "model", classifier: "fixture", revision: "1" },
      ],
    };
  },
  async *markers() {},
  async coverage(readCut) {
    return [{ source: "transcripts", host, through: readCut.to, state: "complete", detail: null }];
  },
  async transcript() {
    return [];
  },
};

function commandStore({
  spend = () => {},
  commands = () => commandCounts,
  resetAt,
  reviseAt,
  withMessagesAndLaunch = false,
}: {
  spend?: (from: number, to: number) => void;
  commands?: () => readonly Command[];
  resetAt?: number;
  reviseAt?: number;
  withMessagesAndLaunch?: boolean;
} = {}): StoreReader {
  const replayTimes = [newest - 900_000, newest];
  const launchAt = newest + 100;
  return async function* (sql, params, decode) {
    const inRange = (at: number) => Number(params.from) <= at && at < Number(params.to);
    const duringObservation = (at: number | undefined) =>
      at !== undefined && Number(params.previous) <= at && at < Number(params.observedAt);
    const selected = (id: string) => (params.sessions as string[] | undefined)?.includes(id);
    const partAt = (at: number) => {
      const [, divisor, multiplier] =
        /intDiv\((?:changedAt|at), (\d+)\) \* (\d+\b) AS partAt/.exec(sql) ?? [];
      if (!divisor || !multiplier) throw new Error("The fixture needs the native part projection.");
      return Math.floor(at / Number(divisor)) * Number(multiplier);
    };
    if (sql.includes("sumOrNull(f.durationMs)")) {
      spend(Number(params.bucketFrom), Number(params.to));
      for (const [bucketAt, count, session, name = "git"] of commands()) {
        if (bucketAt < Number(params.bucketFrom) || !inRange(bucketAt) || !selected(session))
          continue;
        yield decode({
          host,
          sessionId: session,
          bucketAt,
          kind: "command",
          name,
          count,
          timed: 0,
          durationMs: null,
          outputTokens: null,
          channel: null,
          peerSession: null,
          firstAt: bucketAt + 1,
          lastAt: bucketAt + count,
        });
      }
      const firstDelivery =
        withMessagesAndLaunch && selected(sessionId) ? replayTimes.find(inRange) : undefined;
      if (firstDelivery !== undefined && firstDelivery >= Number(params.bucketFrom))
        yield decode({
          host,
          sessionId,
          bucketAt: firstDelivery,
          kind: "message",
          name: "Fixture sender",
          count: 1,
          timed: 0,
          durationMs: null,
          outputTokens: null,
          channel: "envoy",
          peerSession: null,
          firstAt: firstDelivery + 1,
          lastAt: firstDelivery + 1,
        });
    } else if (sql.includes("min(retained.at) AS earliestAt")) {
      const retained = replayTimes.find(inRange);
      if (
        withMessagesAndLaunch &&
        selected(sessionId) &&
        retained !== undefined &&
        replayTimes.some((at) => Number(params.archivedFrom) <= at && at < Number(params.from))
      )
        yield decode({ host, sessionId, earliestAt: retained + 1 });
    } else if (sql.includes("minOrNull(changedAt)") && sql.includes("AS partAt")) {
      if (duringObservation(reviseAt) && selected(resetSession))
        yield decode({
          host,
          sessionId: resetSession,
          partAt: partAt(middle + 1),
          earliestAt: middle + 1,
          wholeSession: 0,
          launchTouched: 0,
          replayTouched: 0,
          launchEvidenceTouched: 0,
        });
    } else if (sql.includes("FROM events.session_batches AS b")) {
      if (duringObservation(reviseAt)) yield decode({ host, sessionId: resetSession });
    } else if (
      sql.includes("SELECT DISTINCT host, sessionId FROM (") &&
      sql.includes("FROM transcripts.resets FINAL")
    ) {
      if (duringObservation(resetAt)) yield decode({ host, sessionId: resetSession });
    } else if (sql.includes("AS partAt") && selected(resetSession)) {
      const parts = new Set(
        commands().flatMap(([at, , session]) =>
          session === resetSession && inRange(at) ? [partAt(at)] : []
        )
      );
      for (const start of parts) yield decode({ host, sessionId: resetSession, partAt: start });
    } else if (sql.includes("session_id AS id, title") && selected(launchParent)) {
      if (withMessagesAndLaunch && inRange(launchAt))
        yield decode({
          host,
          sessionId: launchParent,
          at: launchAt,
          id: "fixture-child",
          title: null,
          role: "Worker",
          format: "omp",
          endedAt: launchAt + 1,
        });
    } else if (params.sessions === undefined) {
      if (sql.includes("FROM transcripts.tool_calls"))
        for (const [at, , session] of commands())
          if (inRange(at)) yield decode({ host, sessionId: session });
      if (
        withMessagesAndLaunch &&
        sql.includes("FROM transcripts.messages") &&
        replayTimes.some(inRange)
      )
        yield decode({ host, sessionId });
      if (withMessagesAndLaunch && sql.includes("FROM transcripts.sessions") && inRange(launchAt))
        yield decode({ host, sessionId: launchParent });
    }
  };
}

async function summary(model: ReadModel, from: number, end: number, project = "DEMO") {
  const store: StoreReader = () => {
    throw new Error("Summary requests must use published data.");
  };
  const handle = createHandler(agentWork.routes({ model, sources, store }));
  const query = new URLSearchParams({ project, from: stamp(from), to: stamp(end) });
  const response = await handle(
    new Request(`http://localhost/api/agent-work?${query}`, {
      headers: { "Tailscale-User-Login": "fixture" },
    })
  );
  expect(response.status).toBe(200);
  return summarySchema.parse(await response.json());
}

test("publishes the newest quarter first and invalidates its old checkpoint after history", async () => {
  const latest = newest + 900_000;
  const end = latest + 900_000;
  const captures: number[] = [];
  const fixture = commandStore({
    commands: () => [
      [newest, 7, sessionId],
      [latest, 11, sessionId],
    ],
    spend: (from) => captures.push(from),
  });
  let evidenceReads = 0;
  const store: StoreReader = async function* (sql, params, decode, readSignal, seconds) {
    if (sql.includes("SELECT at, id, piece")) evidenceReads++;
    yield* fixture(sql, params, decode, readSignal, seconds);
  };
  const registry = registerSurfaces([agentWork, timeline], store);
  const model = registry.openWriter(join(directories(), "activity.sqlite"));
  try {
    const generation = await model.refresh(
      sources,
      { from: newest, to: end, observedAt: end },
      signal
    );
    const first = await summary(model, newest, end);
    expect(first.totals.commands).toBe(11);
    expect(captures).toEqual([latest]);
    expect(first).toMatchObject({
      checkpoint: String(latest),
      availability: { window: "partial" },
    });

    const handle = createHandler(registry.routes({ model, sources }));
    const query = new URLSearchParams({
      project: "DEMO",
      from: stamp(newest),
      to: stamp(end),
      section: "command",
      generation: generation.id,
      checkpoint: String(latest),
    });
    const request = (path: string) =>
      handle(
        new Request(`http://localhost/api/agent-work/${path}?${query}`, {
          headers: { "Tailscale-User-Login": "fixture" },
        })
      );
    const detail = await request("detail");
    expect(detail.status).toBe(200);
    const page = detailSchema.parse(await detail.json());
    expect(page).toMatchObject({ checkpoint: String(latest) });
    const entry = page.events.rows[0];
    if (!entry) throw new Error("Expected evidence for the newest quarter.");

    await model.fillHistory(Date.now() + 60_000, signal);
    expect(model.current()?.id).toBe(generation.id);
    const finished = await summary(model, newest, end);
    expect(finished).toMatchObject({
      checkpoint: "complete",
      availability: { window: "complete", uncertain: [] },
      totals: { commands: 18 },
    });
    const native = model.db.query<{ commands: number }, [string, string, number, number]>(`
      SELECT sum(count) AS commands FROM agent_work_activity
      WHERE host = ? AND session_id = ? AND kind = 'command' AND bucket_at >= ? AND bucket_at < ?
    `);
    expect(native.get(host, sessionId, newest, end)?.commands).toBe(finished.totals.commands);
    expect(native.get(host, sessionId, latest, end)?.commands).not.toBe(finished.totals.commands);
    expect(captures).toEqual([latest, newest]);
    expect((await request("detail")).status).toBe(409);

    query.set("entryHost", entry.host);
    query.set("entrySession", entry.session);
    query.set("entryAt", entry.at);
    query.set("entryId", entry.id);
    const stale = await request("evidence");
    expect(stale.status).toBe(409);
    expect(await stale.json()).toMatchObject({ error: { code: "stale_generation" } });
    expect(evidenceReads).toBe(0);
  } finally {
    model.close();
  }
});

test("rejects a continuation cursor from a previous same-generation checkpoint", async () => {
  const latest = newest + 900_000;
  const end = latest + 900_000;
  const commands: Command[] = [[newest, 1, sessionId]];
  for (let i = 0; i < 51; i++) commands.push([latest, 1, sessionId, `command-${i}`]);
  const registry = registerSurfaces(
    [agentWork, timeline],
    commandStore({ commands: () => commands })
  );
  const model = registry.openWriter(join(directories(), "activity.sqlite"));
  try {
    const { id } = await model.refresh(sources, { from: newest, to: end }, signal);
    const handle = createHandler(registry.routes({ model, sources }));
    const query = new URLSearchParams({
      project: "DEMO",
      from: stamp(newest),
      to: stamp(end),
      section: "command",
      generation: id,
    });
    const request = () =>
      handle(
        new Request(`http://localhost/api/agent-work/detail?${query}`, {
          headers: { "Tailscale-User-Login": "fixture" },
        })
      );
    const initial = await request();
    expect(initial.status).toBe(200);
    const { checkpoint, events } = detailSchema.parse(await initial.json());
    expect(checkpoint).toBe(String(latest));
    if (!events.next) throw new Error("Expected a continuation cursor.");
    query.set("cursor", events.next);
    const continuation = await request();
    expect(continuation.status).toBe(200);
    expect(detailSchema.parse(await continuation.json()).events.rows).toHaveLength(1);

    await model.fillHistory(Date.now() + 60_000, signal);
    expect(model.current()?.id).toBe(id);
    const stale = await request();
    expect(stale.status).toBe(409);
    expect(await stale.json()).toMatchObject({ error: { code: "stale_generation" } });
  } finally {
    model.close();
  }
});

test("foreground rereads only the dirty session and leaves its later hour available", async () => {
  let revised = false;
  const fixture = commandStore({
    reviseAt: to,
    commands: () => [
      ...commandCounts.filter(([at]) => at !== middle),
      [middle, revised ? 9 : 5, resetSession],
      [middle, 4, sessionId],
      [newest, 2, resetSession],
    ],
  });
  const reads: { sessions: unknown; from: unknown; to: unknown; bucketFrom: unknown }[] = [];
  const store: StoreReader = async function* (sql, params, decode, readSignal, seconds) {
    if (sql.includes("sumOrNull(f.durationMs)"))
      reads.push({
        sessions: params.sessions,
        from: params.from,
        to: params.to,
        bucketFrom: params.bucketFrom,
      });
    yield* fixture(sql, params, decode, readSignal, seconds);
  };
  const model = registerSurfaces([agentWork, timeline], store).openWriter(
    join(directories(), "activity.sqlite")
  );
  try {
    await model.refresh(sources, cut, signal);
    await model.fillHistory(Date.now() + 60_000, signal);
    expect((await summary(model, older, to)).totals.commands).toBe(21);
    reads.length = 0;
    revised = true;
    await model.refresh(sources, { ...cut, observedAt: to + 1 }, signal);
    expect(reads).toEqual([{ sessions: [resetSession], from: older, to, bucketFrom: older }]);
    expect(await summary(model, middle, newest)).toMatchObject({
      checkpoint: "complete",
      totals: { commands: 13 },
      availability: { window: "complete" },
    });
    expect((await summary(model, newest, to)).totals.commands).toBe(9);
  } finally {
    model.close();
  }
});

test("foreground does not queue revisions confined to the newest or open quarter", async () => {
  const nextSession = "newest-quarter-session";
  const edge = to + 900_000;
  let changedAt: number | null = null;
  let now = Date.now();
  const clock = spyOn(Date, "now").mockImplementation(() => now);
  const cutsWithNewSession: Sources = {
    ...sources,
    async *memberships(readCut, readSignal) {
      yield* sources.memberships(readCut, readSignal);
      if (changedAt === null) return;
      yield {
        issueKey: "DEMO-1",
        host,
        sessionId: nextSession,
        title: null,
        role: null,
        startedAt: to,
        endedAt: edge + 10,
        evidence: ["title"],
      };
    },
    async *transcriptSpans(readCut, readSignal) {
      yield* sources.transcriptSpans?.(readCut, readSignal) ?? [];
      if (changedAt !== null) yield { host, sessionId: nextSession, from: to, to: edge + 10 };
    },
  };
  const fixture = commandStore({
    commands: () =>
      changedAt === null ? commandCounts : [...commandCounts, [to, 11, nextSession]],
  });
  const captures: number[] = [];
  const previouslyPublishedEnds: number[] = [];
  const store: StoreReader = async function* (sql, params, decode, readSignal, seconds) {
    if (changedAt !== null) {
      if (sql.includes("FROM events.session_batches AS b")) {
        yield decode({ host, sessionId: nextSession });
        return;
      }
      if (sql.includes("minOrNull(changedAt)") && sql.includes("AS partAt")) {
        previouslyPublishedEnds.push(Number(params.to));
        const at = changedAt < Number(params.to) ? changedAt : null;
        yield decode({
          host,
          sessionId: nextSession,
          partAt: at === null ? null : Math.floor(at / 900_000) * 900_000,
          earliestAt: at,
          wholeSession: 1,
          launchTouched: 0,
          replayTouched: 0,
          launchEvidenceTouched: 0,
        });
        return;
      }
      if (sql.includes("GROUP BY host, sessionId, partAt")) {
        if (Number(params.from) <= to && to < Number(params.to))
          yield decode({ host, sessionId: nextSession, partAt: to });
        return;
      }
      if (sql.includes("sumOrNull(f.durationMs)")) {
        const from = Number(params.bucketFrom);
        captures.push(from);
        if (from < to) now += 53_000;
      }
    }
    yield* fixture(sql, params, decode, readSignal, seconds);
  };
  const model = registerSurfaces([agentWork, timeline], store).openWriter(
    join(directories(), "activity.sqlite")
  );
  try {
    await model.refresh(cutsWithNewSession, cut, signal);
    await model.fillHistory(Date.now() + 60_000, signal);
    expect((await summary(model, older, to)).totals.commands).toBe(15);

    changedAt = to + 1;
    await model.refresh(cutsWithNewSession, { ...cut, to: edge, observedAt: edge }, signal);
    const closed = await summary(model, older, edge);
    expect(closed.pendingRepairSessions).toBeUndefined();
    expect(closed.totals.commands).toBe(26);
    expect(captures).toEqual([to]);

    changedAt = edge + 1;
    const open = { ...cut, to: edge + 10, observedAt: edge + 10 };
    await model.refresh(cutsWithNewSession, open, signal);
    expect((await summary(model, older, edge)).pendingRepairSessions).toBeUndefined();
    expect(captures).toEqual([to]);
    expect(previouslyPublishedEnds).toEqual([to, edge]);
  } finally {
    model.close();
    clock.mockRestore();
  }
});

test("deferred native repairs keep old cells across foreground refreshes and replace them in idle", async () => {
  let now = Date.now();
  const clock = spyOn(Date, "now").mockImplementation(() => now);
  const edge = to + 900_000;
  let revised = false;
  let deferRepair = false;
  const fixture = commandStore({
    reviseAt: to,
    commands: () => [
      [older, 3, sessionId],
      [middle, revised ? 9 : 5, resetSession],
      [newest, 7, resetSession],
      [to, 11, sessionId],
    ],
  });
  const repairReads: { from: unknown; to: unknown; sessions: unknown }[] = [];
  const store: StoreReader = async function* (sql, params, decode, readSignal, seconds) {
    if (
      revised &&
      sql.includes("sumOrNull(f.durationMs)") &&
      (params.sessions as string[] | undefined)?.includes(resetSession)
    ) {
      repairReads.push({ from: params.from, to: params.to, sessions: params.sessions });
      if (deferRepair) now += 53_000;
    }
    yield* fixture(sql, params, decode, readSignal, seconds);
  };
  const registry = registerSurfaces([agentWork, timeline], store);
  const path = join(directories(), "activity.sqlite");
  let model = registry.openWriter(path);
  const reference = registerSurfaces([agentWork, timeline], fixture).openWriter(
    join(directories(), "reference.sqlite")
  );
  const cellSql = `SELECT * FROM agent_work_summary_cells WHERE bucket_at < ?
    ORDER BY scope_kind, scope_id, bucket_at, kind, name`;
  try {
    let cells = model.db.query(cellSql);
    const first = await model.refresh(sources, cut, signal);
    await model.fillHistory(Date.now() + 60_000, signal);
    expect((await summary(model, older, to)).totals.commands).toBe(15);
    const earlierCells = cells.all(to);

    revised = true;
    deferRepair = true;
    const second = await model.refresh(sources, { ...cut, observedAt: to + 1 }, signal);
    expect(second.id).not.toBe(first.id);
    expect(await summary(model, older, to)).toMatchObject({
      receipt: { generation: second.id },
      totals: { commands: 15 },
      pendingRepairSessions: 1,
      availability: { window: "complete" },
    });
    expect(surfacePreparation(model.db, "agent-work")?.completeFrom).toBeNull();
    expect(cells.all(to)).toEqual(earlierCells);
    const pending = model.db.query("SELECT host, session_id FROM agent_work_pending_sessions");
    expect(pending.all()).toEqual([{ host, session_id: resetSession }]);

    const thirdCut = { ...cut, to: edge, observedAt: edge };
    const third = await model.refresh(sources, thirdCut, signal);
    expect(third.id).not.toBe(second.id);
    expect(await summary(model, older, edge)).toMatchObject({
      receipt: { generation: third.id },
      totals: { commands: 26 },
      pendingRepairSessions: 1,
      availability: { window: "complete" },
    });
    expect(surfacePreparation(model.db, "agent-work")?.completeFrom).toBeNull();
    expect(cells.all(to)).toEqual(earlierCells);
    expect(pending.all()).toEqual([{ host, session_id: resetSession }]);
    const beforeRepair = cells.all(edge);

    deferRepair = false;
    model.close();
    model = registry.openWriter(path);
    cells = model.db.query(cellSql);
    expect((await summary(model, older, edge)).pendingRepairSessions).toBe(1);
    model.db.run(`CREATE TRIGGER reject_idle_repair BEFORE UPDATE ON agent_work_repair_state
      WHEN new.version > old.version BEGIN SELECT raise(ABORT, 'repair test rollback'); END`);
    await model.fillHistory(Date.now() + 60_000, signal);
    expect(cells.all(edge)).toEqual(beforeRepair);
    expect(await summary(model, older, edge)).toMatchObject({
      checkpoint: "complete",
      pendingRepairSessions: 1,
      totals: { commands: 26 },
    });
    model.db.run("DROP TRIGGER reject_idle_repair");
    repairReads.length = 0;
    await model.fillHistory(Date.now() + 60_000, signal);
    expect(model.current()?.id).toBe(third.id);
    expect(surfacePreparation(model.db, "agent-work")?.completeFrom).toBeNull();
    expect(model.db.query("SELECT 1 FROM agent_work_pending_sessions").get()).toBeNull();
    expect(repairReads).toEqual([{ from: older, to: edge, sessions: [resetSession] }]);
    const repaired = await summary(model, older, edge);
    expect(repaired).toMatchObject({ checkpoint: "complete@1", totals: { commands: 30 } });
    expect(repaired.pendingRepairSessions).toBeUndefined();

    await reference.refresh(sources, thirdCut, signal);
    await reference.fillHistory(Date.now() + 60_000, signal);
    const rebuilt = reference.db.query(cellSql).all(edge);
    expect(beforeRepair).not.toEqual(rebuilt);
    expect(cells.all(edge)).toEqual(rebuilt);
  } finally {
    reference.close();
    model.close();
    clock.mockRestore();
  }
});

test("foreground keeps hour coverage when a small roster change and reset are repaired", async () => {
  const joined = "joined-session";
  let updated = false;
  const changingSources: Sources = {
    ...sources,
    async *memberships(readCut, readSignal) {
      for await (const link of sources.memberships(readCut, readSignal)) {
        if (!updated || link.sessionId !== launchParent) yield link;
        if (updated && link.sessionId === launchParent) yield { ...link, sessionId: joined };
      }
    },
    async *transcriptSpans(readCut, readSignal) {
      for await (const span of sources.transcriptSpans?.(readCut, readSignal) ?? []) {
        if (!updated || span.sessionId !== launchParent) yield span;
        if (updated && span.sessionId === launchParent) yield { ...span, sessionId: joined };
      }
    },
  };
  const facts = (): Command[] => [
    [older, 3, sessionId],
    [middle, updated ? 9 : 5, resetSession],
    [middle + 900_000, 4, sessionId],
    [middle + 1_800_000, updated ? 6 : 8, updated ? joined : launchParent],
    [newest, 7, sessionId],
  ];
  const fixture = commandStore({ resetAt: to, commands: facts });
  const repaired = new Set<string>();
  const store: StoreReader = async function* (sql, params, decode, readSignal, seconds) {
    const keys = params.sessions as string[] | undefined;
    if (updated && sql.includes("sumOrNull(f.durationMs)"))
      for (const key of keys ?? []) repaired.add(key);
    if (updated && sql.includes("GROUP BY host, sessionId, partAt") && !sql.includes("changedAt")) {
      for (const [, , key] of facts())
        if (keys?.includes(key) && (key === joined || key === resetSession))
          yield decode({ host, sessionId: key, partAt: middle });
      return;
    }
    yield* fixture(sql, params, decode, readSignal, seconds);
  };
  const model = registerSurfaces([agentWork, timeline], store).openWriter(
    join(directories(), "activity.sqlite")
  );
  try {
    await model.refresh(changingSources, cut, signal);
    await model.fillHistory(Date.now() + 60_000, signal);
    expect((await summary(model, older, to)).totals.commands).toBe(27);
    updated = true;
    await model.refresh(changingSources, { ...cut, observedAt: to + 1 }, signal);
    expect(await summary(model, older, to)).toMatchObject({
      checkpoint: "complete",
      totals: { commands: 29 },
      availability: { window: "complete", uncertain: [] },
    });
    expect(repaired).toEqual(new Set([joined, resetSession]));
    expect(
      model.db.query("SELECT 1 FROM agent_work_activity WHERE session_id = ?").get(launchParent)
    ).toBeNull();
  } finally {
    model.close();
  }
});

test("late parent task receipts and argument revisions update an unchanged earlier launch", async () => {
  const job = "fixture-job";
  let kind: string | null = null;
  const reads: { hosts: unknown; sessions: unknown; jobs: unknown }[] = [];
  const fixture = commandStore();
  const store: StoreReader = async function* (sql, params, decode, readSignal, seconds) {
    const selected = (params.sessions as string[] | undefined)?.includes(launchParent);
    const within = Number(params.from) <= middle && middle < Number(params.to);
    if (sql.includes("agent_work_selected_jobs")) {
      reads.push({ hosts: params.hosts, sessions: params.sessions, jobs: params.jobs });
      if (kind) yield decode({ host, sessionId: launchParent, job, fromAt: middle, kind });
    } else if (sql.includes("session_id AS id, title") && selected && within) {
      yield decode({
        host,
        sessionId: launchParent,
        at: middle + 100,
        id: "unchanged-child",
        job,
        title: "Recorded title",
        role: "Worker",
        format: "omp",
        endedAt: middle + 200,
      });
    } else if (
      sql.includes("FROM transcripts.sessions") &&
      params.sessions === undefined &&
      within
    ) {
      yield decode({ host, sessionId: launchParent });
    } else if (sql.includes("FROM events.session_batches AS b") && kind) {
      yield decode({ host, sessionId: launchParent });
    } else if (sql.includes("AS launchEvidenceTouched") && selected && kind) {
      yield decode({
        host,
        sessionId: launchParent,
        partAt: null,
        earliestAt: null,
        wholeSession: 0,
        launchTouched: 0,
        replayTouched: 0,
        launchEvidenceTouched: 1,
      });
    } else {
      yield* fixture(sql, params, decode, readSignal, seconds);
    }
  };
  const model = registerSurfaces([agentWork, timeline], store).openWriter(
    join(directories(), "activity.sqlite")
  );
  try {
    await model.refresh(sources, cut, signal);
    await model.fillHistory(Date.now() + 60_000, signal);
    const first = await summary(model, older, to);
    expect(first.totals.subagents).toBe(1);
    expect(first.subagentKinds).toBeUndefined();
    reads.length = 0;
    kind = "scout";
    await model.refresh(sources, { ...cut, observedAt: to + 1 }, signal);
    expect(await summary(model, older, to)).toMatchObject({
      checkpoint: "complete",
      subagentKinds: { knownLaunches: 1, top: [{ kind: "scout", launches: 1 }] },
    });
    kind = "tester";
    await model.refresh(sources, { ...cut, observedAt: to + 2 }, signal);
    expect(await summary(model, older, to)).toMatchObject({
      checkpoint: "complete",
      subagentKinds: { knownLaunches: 1, top: [{ kind: "tester", launches: 1 }] },
    });
    expect(reads).toEqual(
      Array.from({ length: 2 }, () => ({
        hosts: [host],
        sessions: [launchParent],
        jobs: [job],
      }))
    );
  } finally {
    model.close();
  }
});

test("a deferred reset of the latest and older quarters keeps both ready for reads", async () => {
  let now = Date.now();
  const clock = spyOn(Date, "now").mockImplementation(() => now);
  let reset = false;
  let slow = false;
  const store = commandStore({
    resetAt: to,
    commands: () => [
      [middle, reset ? 8 : 5, resetSession],
      [newest, reset ? 11 : 7, resetSession],
      [newest, 4, sessionId],
    ],
    spend(from) {
      if (slow && from < newest) now += 53_000;
    },
  });
  const model = registerSurfaces([agentWork, timeline], store).openWriter(
    join(directories(), "activity.sqlite")
  );
  try {
    await model.refresh(sources, cut, signal);
    await model.fillHistory(Date.now() + 60_000, signal);
    reset = true;
    slow = true;
    await model.refresh(sources, { ...cut, observedAt: to + 1 }, signal);
    expect(await summary(model, newest, to)).toMatchObject({
      pendingRepairSessions: 1,
      totals: { commands: 11 },
      availability: { window: "complete", uncertain: [] },
    });
    expect(await summary(model, middle, newest)).toMatchObject({
      totals: { commands: 5 },
      availability: { window: "complete", uncertain: [] },
    });
    expect(surfacePreparation(model.db, "agent-work")?.completeFrom).toBeNull();
    slow = false;
    await model.fillHistory(Date.now() + 60_000, signal);
    expect(await summary(model, middle, to)).toMatchObject({
      checkpoint: "complete@1",
      totals: { commands: 23 },
      availability: { window: "complete", uncertain: [] },
    });
  } finally {
    model.close();
    clock.mockRestore();
  }
});

test("idle coalesces six missing hours and keeps the hourly coverage ledger", async () => {
  const from = newest - 6 * 3_600_000;
  const captures: [number, number][] = [];
  const store = commandStore({ spend: (start, end) => captures.push([start, end]) });
  const model = registerSurfaces([agentWork, timeline], store).openWriter(
    join(directories(), "activity.sqlite")
  );
  try {
    const { id } = await model.refresh(sources, { ...cut, from }, signal);
    expect(captures).toEqual([[newest, to]]);
    captures.length = 0;
    await model.fillHistory(Date.now() + 280_000, signal);
    expect(model.current()?.id).toBe(id);
    expect(captures).toEqual([[from, newest]]);
    expect(
      model.db
        .query("SELECT count(*) AS parts, max(to_at - from_at) AS width FROM agent_work_fill_parts")
        .get()
    ).toEqual({ parts: 7, width: 3_600_000 });
    expect(await summary(model, from, to)).toMatchObject({
      checkpoint: "complete",
      totals: { commands: 15 },
      availability: { window: "complete", uncertain: [] },
    });
  } finally {
    model.close();
  }
});

test("idle completes the preserved checkpoint when the rounded retained window has no gaps", async () => {
  let reads = 0;
  const fixture = commandStore();
  const store: StoreReader = async function* (sql, params, decode, readSignal, seconds) {
    reads++;
    yield* fixture(sql, params, decode, readSignal, seconds);
  };
  const model = registerSurfaces([agentWork, timeline], store).openWriter(
    join(directories(), "activity.sqlite")
  );
  try {
    const from = newest - 1_000;
    const { id } = await model.refresh(sources, { ...cut, from }, signal);
    model.db.run("UPDATE surface_preparations SET complete_from = ? WHERE surface = 'agent-work'", [
      newest,
    ]);
    expect(await summary(model, from, to)).toMatchObject({
      checkpoint: String(newest),
      totals: { commands: 7 },
    });

    const before = reads;
    await model.fillHistory(Date.now() + 60_000, signal);
    expect(model.current()?.id).toBe(id);
    expect(await summary(model, from, to)).toMatchObject({
      checkpoint: "complete",
      totals: { commands: 7 },
    });
    expect(reads).toBe(before);
  } finally {
    model.close();
  }
});

test("keeps the newest UTC hour within budget and resumes older hours after restart", async () => {
  const path = join(directories(), "activity.sqlite");
  let now = Date.now();
  const clock = spyOn(Date, "now").mockImplementation(() => now);
  const reads: number[] = [];
  const store = commandStore({
    withMessagesAndLaunch: true,
    spend(from) {
      reads.push(from);
      now += 41_000;
    },
  });
  const open = () => registerSurfaces([agentWork, timeline], store).openWriter(path);
  let model = open();
  try {
    model.db.run(
      `INSERT INTO agent_work_activity VALUES (?, ?, ?, 'command', 'git', 3, 0,
      NULL, NULL, ?, ?)`,
      [host, sessionId, older, older + 1, older + 3]
    );
    const first = await model.refresh(sources, cut, signal);
    expect(surfacePreparation(model.db, "agent-work")).toMatchObject({
      generation: first.id,
      completeFrom: newest,
      failedAt: null,
    });
    expect(reads).toEqual([newest]);
    expect(await summary(model, older, to)).toMatchObject({
      receipt: { surfaceData: { completeFrom: stamp(newest), reason: null } },
      availability: { window: "partial", uncertain: expect.arrayContaining(["commands"]) },
      totals: { commands: 7, messages: 0, subagents: 1 },
    });
    expect(await summary(model, older, newest)).toMatchObject({
      availability: { window: "unavailable", uncertain: expect.arrayContaining(["commands"]) },
      totals: { commands: 0 },
      modelClock: { durationMs: 1200 },
    });
    const available = await summary(model, newest, to);
    expect(available.availability.uncertain).not.toContain("commands");
    expect(available.modelClock?.durationMs).toBeNull();

    model.close();
    model = open();
    await model.fillHistory(Date.now() + 60_000, signal);
    expect(surfacePreparation(model.db, "agent-work")?.completeFrom).toBe(middle);
    expect(await summary(model, older, to)).toMatchObject({
      receipt: { surfaceData: { completeFrom: stamp(middle), reason: null } },
      totals: { commands: 12, messages: 1 },
    });

    await model.fillHistory(Date.now() + 60_000, signal);
    expect(surfacePreparation(model.db, "agent-work")?.completeFrom).toBeNull();
    expect((await summary(model, older, to)).totals.commands).toBe(15);
    expect((await summary(model, older, middle)).totals.commands).toBe(3);
    expect((await summary(model, middle, newest)).totals.commands).toBe(5);
    expect((await summary(model, older, to)).totals).toMatchObject({ messages: 1, subagents: 1 });
  } finally {
    model.close();
    clock.mockRestore();
  }
});

test.each([false, true])(
  "reclassifies a retained replay when its original expires (covered=%s)",
  async (covered) => {
    let now = Date.now();
    const clock = spyOn(Date, "now").mockImplementation(() => now);
    const probes: { from: unknown; to: unknown; observedAt: unknown }[] = [];
    const fixture = commandStore({
      withMessagesAndLaunch: true,
      spend() {
        if (!covered) now += 41_000;
      },
    });
    const store: StoreReader = async function* (sql, params, decode, readSignal, seconds) {
      if (sql.includes("SELECT DISTINCT host, session_id AS sessionId FROM transcripts.messages"))
        probes.push({ from: params.from, to: params.to, observedAt: params.observedAt });
      yield* fixture(sql, params, decode, readSignal, seconds);
    };
    const model = registerSurfaces([agentWork, timeline], store).openWriter(
      join(directories(), "activity.sqlite")
    );
    try {
      await model.refresh(sources, cut, signal);
      if (covered) await model.fillHistory(Date.now() + 60_000, signal);
      expect(surfacePreparation(model.db, "agent-work")?.completeFrom).toBe(
        covered ? null : newest
      );
      expect(model.db.query("SELECT count(*) AS n FROM agent_work_deliveries").get()).toEqual({
        n: covered ? 1 : 0,
      });
      expect((await summary(model, newest, to)).totals.messages).toBe(0);

      probes.length = 0;
      await model.refresh(sources, { ...cut, from: newest }, signal);
      expect(await summary(model, newest, to)).toMatchObject({
        totals: { messages: 1 },
        availability: { window: "complete", uncertain: [] },
      });
      expect(probes.filter(({ from }) => Number(from) < newest)).toEqual(
        covered ? [] : [{ from: older, to: newest, observedAt: to }]
      );
    } finally {
      model.close();
      clock.mockRestore();
    }
  }
);

test("withholds a wider saved checkpoint until its hours are read again", async () => {
  const registry = registerSurfaces([agentWork, timeline], commandStore());
  const model = registry.openWriter(join(directories(), "activity.sqlite"));
  try {
    await model.refresh(sources, cut, signal);
    await model.fillHistory(Date.now() + 60_000, signal);
    expect((await summary(model, older, to)).totals.commands).toBe(15);
    model.db.transaction(() => {
      model.db.run("DELETE FROM agent_work_fill_parts WHERE part_at < ?", [newest]);
      model.db.run("INSERT INTO agent_work_fill_parts VALUES (?, ?, ?)", [
        Date.UTC(2026, 0, 2, 18),
        older,
        newest,
      ]);
    })();
    expect(await summary(model, older, to)).toMatchObject({
      totals: { commands: 7 },
      availability: { window: "partial", uncertain: expect.arrayContaining(["commands"]) },
    });
    await model.refresh(sources, cut, signal);
    await model.fillHistory(Date.now() + 60_000, signal);
    expect(await summary(model, older, to)).toMatchObject({
      totals: { commands: 15 },
      availability: { window: "complete", uncertain: [] },
    });
  } finally {
    model.close();
  }
});

test("defers an older reset while newer quarters and unaffected rows stay readable", async () => {
  let now = Date.now();
  const clock = spyOn(Date, "now").mockImplementation(() => now);
  const reads: number[] = [];
  let afterReset = false;
  const edge = to + 900_000;
  const store = commandStore({
    commands: () =>
      afterReset
        ? [
            [older, 3, sessionId],
            [middle, 2, resetSession],
            [newest, 7, sessionId],
            [to, 13, sessionId],
          ]
        : commandCounts,
    resetAt: to,
    spend(from) {
      reads.push(from);
      if (afterReset) now += 41_000;
    },
  });
  const registry = registerSurfaces([agentWork, timeline], store);
  const model = registry.openWriter(join(directories(), "activity.sqlite"));
  try {
    const first = await model.refresh(sources, cut, signal);
    await model.fillHistory(Date.now() + 60_000, signal);
    expect(surfacePreparation(model.db, "agent-work")?.completeFrom).toBeNull();
    const firstSummary = await summary(model, middle, newest);
    expect(firstSummary.totals.commands).toBe(5);
    const handler = createHandler(registry.routes({ model, sources }));
    const endpoint = (path: string, generation: string, fields = {}) => {
      const query = new URLSearchParams({
        project: "DEMO",
        from: stamp(middle),
        to: stamp(newest),
        section: "command",
        generation,
        ...fields,
      });
      return handler(
        new Request(`http://localhost/api/agent-work/${path}?${query}`, {
          headers: { "Tailscale-User-Login": "fixture" },
        })
      );
    };
    const list = await endpoint("detail", first.id);
    expect(list.status).toBe(200);
    const {
      events: {
        rows: [entry],
      },
    } = await list.json();
    expect(entry.count).toBe(5);

    reads.length = 0;
    afterReset = true;
    const nextCut = { ...cut, to: edge, observedAt: edge };
    const next = await model.refresh(sources, nextCut, signal);
    expect(reads).toEqual([to, older]);
    expect(surfacePreparation(model.db, "agent-work")).toMatchObject({
      generation: next.id,
      completeFrom: null,
      failedAt: null,
    });
    expect(await summary(model, older, edge)).toMatchObject({
      totals: { commands: 28 },
      pendingRepairSessions: 1,
      availability: { window: "complete", uncertain: [] },
    });
    expect(await summary(model, older, middle)).toMatchObject({
      totals: { commands: 3 },
      availability: { window: "complete", uncertain: [] },
    });
    expect(await summary(model, middle, newest)).toMatchObject({
      totals: { commands: 5 },
      modelClock: { durationMs: 1200 },
      availability: { window: "complete", uncertain: [] },
    });
    const pendingDetail = await endpoint("detail", next.id);
    expect(pendingDetail.status).toBe(200);
    expect(await pendingDetail.json()).toMatchObject({ events: { rows: [{ count: 5 }] } });

    reads.length = 0;
    await model.fillHistory(Date.now() + 60_000, signal);
    expect(reads).toEqual([older]);
    expect(surfacePreparation(model.db, "agent-work")?.completeFrom).toBeNull();
    expect(await summary(model, older, edge)).toMatchObject({
      totals: { commands: 25 },
      checkpoint: "complete@1",
      availability: { window: "complete", uncertain: [] },
    });
  } finally {
    model.close();
    clock.mockRestore();
  }
});

test("an observation timeout keeps the last good Agent work checkpoint", async () => {
  const edge = to + 900_000;
  let stallDiscovery = false;
  const fixture = commandStore({ commands: () => [...commandCounts, [to, 11, sessionId]] });
  const shortDiscovery = {
    ...agentWork,
    refresh(reader: StoreReader) {
      const [step] = agentWork.refresh(reader);
      return [
        {
          ...step,
          prepare(...[cut, readSignal, context]: Parameters<typeof step.prepare>) {
            return step.prepare(
              cut,
              readSignal,
              stallDiscovery ? { ...context, budgetEndsAt: Date.now() + 20_100 } : context
            );
          },
        },
      ] as const;
    },
  };
  const store: StoreReader = async function* (sql, params, decode, readSignal, seconds) {
    if (stallDiscovery && sql.includes("FROM events.session_batches AS b")) {
      readSignal.throwIfAborted();
      const { promise, reject } = Promise.withResolvers<never>();
      readSignal.addEventListener("abort", () => reject(readSignal.reason), { once: true });
      await promise;
    }
    yield* fixture(sql, params, decode, readSignal, seconds);
  };
  const model = registerSurfaces([shortDiscovery, timeline], store).openWriter(
    join(directories(), "activity.sqlite")
  );
  try {
    const first = await model.refresh(sources, cut, signal);
    await model.fillHistory(Date.now() + 60_000, signal);
    expect((await summary(model, older, to)).totals.commands).toBe(15);
    const parts = model.db.query("SELECT * FROM agent_work_fill_parts ORDER BY part_at");
    const keptParts = parts.all();

    stallDiscovery = true;
    const failed = await model.refresh(sources, { ...cut, observedAt: to + 1 }, signal);
    expect(failed.id).not.toBe(first.id);
    expect(surfacePreparation(model.db, "agent-work")).toMatchObject({
      generation: first.id,
      observedAt: to,
      completeFrom: null,
      failedAt: to + 1,
    });
    expect(parts.all()).toEqual(keptParts);
    expect(model.db.query("SELECT sum(count) AS n FROM agent_work_activity").get()).toEqual({
      n: 15,
    });
    expect(await summary(model, older, to)).toMatchObject({
      receipt: {
        generation: failed.id,
        surfaceData: { dataFrom: stamp(to), reason: expect.any(String) },
      },
      availability: { window: "unavailable" },
      totals: { commands: 0 },
    });

    stallDiscovery = false;
    const next = await model.refresh(sources, { ...cut, to: edge, observedAt: edge + 1 }, signal);
    expect(surfacePreparation(model.db, "agent-work")).toMatchObject({
      generation: next.id,
      completeFrom: null,
      failedAt: null,
    });
    expect(await summary(model, older, edge)).toMatchObject({
      totals: { commands: 26 },
      availability: { window: "complete", uncertain: [] },
    });
  } finally {
    model.close();
  }
});

test("idle completes the newest-quarter gap after the foreground read times out", async () => {
  let now = Date.now();
  const clock = spyOn(Date, "now").mockImplementation(() => now);
  const edge = to + 900_000;
  const order: string[] = [];
  let late = false;
  const fixture = commandStore({
    commands: () => [...commandCounts, [to, 11, sessionId]],
    spend(from) {
      if (late && from === to) {
        order.push("newest");
        now += 53_000;
      }
    },
  });
  const store: StoreReader = async function* (sql, params, decode, readSignal, seconds) {
    if (late && sql.includes("FROM events.session_batches AS b")) order.push("discovery");
    yield* fixture(sql, params, decode, readSignal, seconds);
  };
  const model = registerSurfaces([agentWork, timeline], store).openWriter(
    join(directories(), "activity.sqlite")
  );
  try {
    const first = await model.refresh(sources, cut, signal);
    await model.fillHistory(Date.now() + 60_000, signal);
    expect((await summary(model, older, to)).totals.commands).toBe(15);

    late = true;
    const foreground = await model.refresh(sources, { ...cut, to: edge, observedAt: edge }, signal);
    expect(foreground.id).not.toBe(first.id);
    const foregroundSummary = await summary(model, older, edge);
    expect(foregroundSummary).toMatchObject({
      receipt: { generation: foreground.id },
      checkpoint: "complete",
      availability: { window: "partial" },
      totals: { commands: 15 },
    });
    expect(foregroundSummary.receipt.surfaceData).toBeUndefined();
    expect(foregroundSummary.availability.uncertain).toContain("commands");
    expect(order).toEqual(["discovery", "newest"]);
    expect(surfacePreparation(model.db, "agent-work")).toMatchObject({
      generation: foreground.id,
      observedAt: edge,
      completeFrom: null,
      failedAt: null,
    });
    expect(
      model.db.query("SELECT 1 FROM agent_work_activity WHERE bucket_at >= ?").get(to)
    ).toBeNull();

    late = false;
    await model.fillHistory(Date.now() + 60_000, signal);
    expect(model.current()?.id).toBe(foreground.id);
    expect(await summary(model, older, edge)).toMatchObject({
      receipt: { generation: foreground.id },
      checkpoint: "complete@1",
      totals: { commands: 26 },
      availability: { window: "complete", uncertain: [] },
    });
  } finally {
    model.close();
    clock.mockRestore();
  }
});

test("a rejected surface write leaves its own observation available for recovery", async () => {
  let revised = false;
  let moved = false;
  const store = commandStore({
    reviseAt: to,
    commands: () =>
      revised
        ? [
            [older, 3, sessionId],
            [middle, 9, resetSession],
            [newest, 7, sessionId],
          ]
        : commandCounts,
  });
  const model = registerSurfaces([agentWork, timeline], store).openWriter(
    join(directories(), "activity.sqlite")
  );
  const moving: Sources = {
    ...sources,
    async *issues() {
      yield {
        key: "DEMO-1",
        project: moved ? "OTHER" : "DEMO",
        title: null,
        status: null,
        ancestors: [],
      };
    },
    async *changedSessions() {},
  };
  try {
    const first = await model.refresh(moving, cut, signal);
    await model.fillHistory(Date.now() + 60_000, signal);
    expect((await summary(model, older, to)).totals.commands).toBe(15);
    model.db.exec(`CREATE TRIGGER reject_agent_work_checkpoint BEFORE UPDATE ON agent_work_fill_state
      BEGIN SELECT RAISE(ABORT, 'fixture rejected Agent work publication'); END`);
    revised = true;
    moved = true;
    const failed = await model.refresh(moving, { ...cut, observedAt: to + 1 }, signal);
    expect(failed.id).not.toBe(first.id);
    expect(surfacePreparation(model.db, "agent-work")).toMatchObject({
      generation: first.id,
      observedAt: to,
      failedAt: to + 1,
    });
    expect(model.db.query("SELECT sum(count) AS n FROM agent_work_activity").get()).toEqual({
      n: 15,
    });
    expect(model.db.query("SELECT generation_id FROM agent_work_summary_cell_state").get()).toEqual(
      { generation_id: first.id }
    );
    expect(await summary(model, older, to)).toMatchObject({
      receipt: {
        generation: failed.id,
        surfaceData: { dataFrom: stamp(to), reason: expect.any(String) },
      },
      availability: { window: "unavailable", uncertain: expect.arrayContaining(["commands"]) },
      totals: { commands: 0 },
    });

    model.db.exec("DROP TRIGGER reject_agent_work_checkpoint");
    const next = await model.refresh(moving, { ...cut, observedAt: to + 2 }, signal);
    expect(surfacePreparation(model.db, "agent-work")).toMatchObject({
      generation: next.id,
      observedAt: to + 2,
      failedAt: null,
    });
    const oldProject = await summary(model, older, to);
    expect(oldProject.totals.commands).toBe(0);
    expect((await summary(model, older, to, "OTHER")).totals.commands).toBe(19);
  } finally {
    model.close();
  }
});
