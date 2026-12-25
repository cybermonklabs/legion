import { expect, spyOn, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { createHandler } from "../../http";
import { type ReadModel, surfacePreparation } from "../../model";
import type { StoreReader } from "../../sources/store";
import type { Sources } from "../../sources/types";
import { registerSurfaces } from "../../surface-registry";
import * as timeline from "../timeline";
import { summarySchema } from "./contract";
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
type Command = readonly [at: number, count: number, session: string];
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
      for (const [bucketAt, count, session] of commands()) {
        if (bucketAt < Number(params.bucketFrom) || !inRange(bucketAt) || !selected(session))
          continue;
        yield decode({
          host,
          sessionId: session,
          bucketAt,
          kind: "command",
          name: "git",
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
    await model.refresh(sources, cut, signal);
    expect(surfacePreparation(model.db, "agent-work")?.completeFrom).toBe(middle);
    expect(await summary(model, older, to)).toMatchObject({
      receipt: { surfaceData: { completeFrom: stamp(middle), reason: null } },
      totals: { commands: 12, messages: 1 },
    });

    await model.refresh(sources, cut, signal);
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
    const model = registerSurfaces([agentWork, timeline], store).openWriter(":memory:");
    try {
      await model.refresh(sources, cut, signal);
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
  const model = registry.openWriter(":memory:");
  try {
    await model.refresh(sources, cut, signal);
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
    expect(await summary(model, older, to)).toMatchObject({
      totals: { commands: 15 },
      availability: { window: "complete", uncertain: [] },
    });
  } finally {
    model.close();
  }
});

test("masks a reset part while newer quarters and unaffected older parts stay readable", async () => {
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
  const model = registry.openWriter(":memory:");
  try {
    const first = await model.refresh(sources, cut, signal);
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
    expect(reads).toEqual([to]);
    expect(surfacePreparation(model.db, "agent-work")).toMatchObject({
      generation: next.id,
      completeFrom: newest,
      failedAt: null,
    });
    expect(await summary(model, older, edge)).toMatchObject({
      totals: { commands: 23 },
      availability: { window: "partial", uncertain: expect.arrayContaining(["commands"]) },
    });
    expect(await summary(model, older, middle)).toMatchObject({
      totals: { commands: 3 },
      availability: { window: "complete", uncertain: [] },
    });
    expect(await summary(model, middle, newest)).toMatchObject({
      totals: { commands: 0 },
      modelClock: { durationMs: 1200 },
      availability: { window: "unavailable", uncertain: expect.arrayContaining(["commands"]) },
    });
    const withheld = await endpoint("detail", next.id);
    expect(withheld.status).toBe(200);
    expect(await withheld.json()).toMatchObject({ events: { rows: [] } });
    const evidence = await endpoint("evidence", next.id, {
      entryHost: entry.host,
      entrySession: entry.session,
      entryAt: entry.at,
      entryId: entry.id,
    });
    expect(evidence.status).toBe(404);

    reads.length = 0;
    await model.refresh(sources, nextCut, signal);
    expect(reads).toEqual([middle]);
    expect(surfacePreparation(model.db, "agent-work")?.completeFrom).toBeNull();
    expect(await summary(model, older, edge)).toMatchObject({
      totals: { commands: 25 },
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
  const model = registerSurfaces([agentWork, timeline], store).openWriter(":memory:");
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
