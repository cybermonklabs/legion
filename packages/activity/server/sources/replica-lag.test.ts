import { expect, spyOn, test } from "bun:test";
import { mkdtempSync, rmSync } from "node:fs";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { replicaStatusUnavailable } from "../../shared/contract";
import { openModel, type RefreshStep, surfacePreparation } from "../model";
import { withSelection } from "../selection";
import { cutHostsSql } from "./cut-guard";
import { createSources } from "./index";
import { queries } from "./queries";
import {
  proveExperimentToolReplica,
  ReplicaCutError,
  unavailableReplicaStatus,
  withReplicaScope,
} from "./replica";
import { createReader } from "./store";
import { readyReplicaProjection, replicaStatusRows, storeAnswer } from "./store.fixture";
import type { Sources } from "./types";

test("a five-field backend still proves Pulls and cannot prove exact Experiment tools", async () => {
  const pullsTables = [
    "events.github_deliveries",
    "events.ci_runs",
    "events.ci_jobs",
    "events.issue_timeline_rows",
    "events.project_visibility",
    "events.project_visibility_ranked",
  ];
  let toolCutAvailable = false;
  let toolVerdict = "ready";
  let behind = false;
  const upstream = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const sql = String((await request.formData()).get("query"));
      const headers = { "X-ClickHouse-Server-Display-Name": "old-fixture" };
      if (sql.includes("FROM events.activity_replica_status_v1")) {
        if (sql.includes("experiment_tool_days_at_cut")) {
          if (!toolCutAvailable)
            return new Response("", {
              status: 404,
              headers: { ...headers, "X-ClickHouse-Exception-Code": "47" },
            });
          return storeAnswer(
            JSON.stringify({ ...readyReplicaProjection, experiment_tool_days_at_cut: toolVerdict }),
            { headers }
          );
        }
        const { experiment_tool_days_at_cut: _toolCut, ...original } = readyReplicaProjection;
        return storeAnswer(
          JSON.stringify({ ...original, github_ci: behind ? "lagging" : "ready" }),
          { headers }
        );
      }
      if (sql.includes("FROM system.replicas")) {
        const rows = replicaStatusRows(sql, () => ({}), pullsTables);
        return storeAnswer(rows.map((row) => JSON.stringify(row)).join("\n"), { headers });
      }
      return storeAnswer('{"id":7}', { headers });
    },
  });
  const store = createReader({ TRANSCRIPT_STORE_URL: upstream.url.href });
  const signal = AbortSignal.timeout(5000);
  const pulls = withReplicaScope(async () => {
    await store.proveReplica?.(signal);
    const result = await Array.fromAsync(store("SELECT 7 AS id", {}, (row) => row, signal));
    return { result, unavailable: unavailableReplicaStatus() };
  }, "pullsHistory");
  const exact = withReplicaScope((savedCut: boolean = false) =>
    proveExperimentToolReplica(store, signal, savedCut)
  );
  try {
    expect(await pulls()).toEqual({ result: [{ id: 7 }], unavailable: [] });
    await expect(exact()).rejects.toMatchObject({
      reason: "replica status is unavailable for the Experiment tool observation",
    });
    toolCutAvailable = true;
    await expect(exact()).resolves.toBeUndefined();
    toolVerdict = "lagging";
    await expect(exact()).rejects.toMatchObject({
      reason: "replication is behind for experiment_tool_days_at_cut",
    });
    await expect(exact(true)).resolves.toBeUndefined();
    behind = true;
    await expect(pulls()).rejects.toBeInstanceOf(ReplicaCutError);
  } finally {
    await upstream.stop(true);
  }
});

const backendHeader = "X-ClickHouse-Server-Display-Name";
const queueReplica = "fixture-queue-replica";

function replicaQueueFixture(absoluteDelay: number, delayRefusal?: ResponseInit) {
  const queueReads: ("with delay" | "without delay")[] = [];
  const upstream = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const sql = String((await request.formData()).get("query"));
      const headers = { [backendHeader]: queueReplica };
      if (sql.includes("FROM events.activity_replica_status_v1"))
        return storeAnswer(JSON.stringify(readyReplicaProjection), { headers });
      if (!sql.includes("FROM system.replicas")) return new Response(null, { status: 400 });
      const withDelay = sql.includes("absolute_delay");
      if (sql.includes("queue_size")) queueReads.push(withDelay ? "with delay" : "without delay");
      if (withDelay && delayRefusal) return new Response("", delayRefusal);
      const rows = replicaStatusRows(
        sql,
        (): Record<string, number> => (withDelay ? { absolute_delay: absoluteDelay } : {})
      );
      return storeAnswer(rows.map((row) => JSON.stringify(row)).join("\n"), { headers });
    },
  });
  const reader = createReader({ TRANSCRIPT_STORE_URL: upstream.url.href });
  return {
    queueReads,
    prove: withReplicaScope(async () => reader.proveReplica?.(AbortSignal.timeout(5_000))),
    close: () => upstream.stop(true),
  };
}

test.each([
  ["without backend identity", {}, "missing backend identity"],
  ["from another backend", { [backendHeader]: "other-queue-replica" }, "the backend changed"],
] as const)(
  "the queue fallback refuses a delay probe rejection %s",
  async (_name, headers, reason) => {
    const fixture = replicaQueueFixture(0, {
      status: 403,
      headers: { "X-ClickHouse-Exception-Code": "497", ...headers },
    });
    try {
      await expect(fixture.prove()).rejects.toMatchObject({ reason });
      expect(fixture.queueReads).toEqual(["with delay"]);
    } finally {
      await fixture.close();
    }
  }
);

test.each([
  ["privilege", 403, "497"],
  ["unknown column", 404, "47"],
] as const)(
  "the queue fallback accepts a same-backend %s rejection of the delay probe",
  async (_name, status, code) => {
    const fixture = replicaQueueFixture(0, {
      status,
      headers: { [backendHeader]: queueReplica, "X-ClickHouse-Exception-Code": code },
    });
    try {
      await expect(fixture.prove()).resolves.toBeUndefined();
      expect(fixture.queueReads).toEqual(["with delay", "without delay"]);
    } finally {
      await fixture.close();
    }
  }
);

test("the replica proof accepts 900 seconds of delay with a clear queue at the overlap", async () => {
  const fixture = replicaQueueFixture(900);
  try {
    await expect(fixture.prove()).resolves.toBeUndefined();
    expect(fixture.queueReads).toEqual(["with delay"]);
  } finally {
    await fixture.close();
  }
});

const minute = 60_000;
const from = 1_900_000_020_000;
const firstCut = { from, to: from + 30 * minute, observedAt: from + 30 * minute };
const laggedCut = { from, to: from + 60 * minute, observedAt: from + 60 * minute };
const recoveredCut = { from, to: from + 90 * minute, observedAt: from + 90 * minute };
const loadedAt = from + 43 * minute;
const host = "fixture-host";
const sessionId = "fixture-session";
const signal = new AbortController().signal;
const surfaceSql = "SELECT 1 AS fixture";

test.each([
  ["without cancellation", false],
  ["cancelled in body cleanup", true],
] as const)("the final replica proof %s", async (_scenario, abort) => {
  const model = openModel(":memory:");
  const reader = createReader({ TRANSCRIPT_STORE_URL: "http://fixture.invalid" });
  const stop = new AbortController();
  const reason = new Error("fixture cancelled the final replica proof during body cleanup");
  let projections = 0;
  let finalCleanups = 0;
  const answer = async (_url: Parameters<typeof fetch>[0], init?: Parameters<typeof fetch>[1]) => {
    if (!(init?.body instanceof FormData)) throw new Error("Missing replica proof form.");
    const sql = String(init.body.get("query"));
    const projected = sql.includes("FROM events.activity_replica_status_v1");
    const rows = projected ? [readyReplicaProjection] : replicaStatusRows(sql);
    if (rows.length === 0) throw new Error(`Unexpected query in the replica proof fixture: ${sql}`);
    const response = storeAnswer(rows.map((row) => JSON.stringify(row)).join("\n"), {
      headers: { "X-ClickHouse-Server-Display-Name": "fixture-replica" },
    });
    if (!projected || ++projections !== 2) return response;
    const body = response.body;
    if (!body) throw new Error("Missing projected replica proof body.");
    const stream = body.getReader();
    const cancel = stream.cancel.bind(stream);
    stream.cancel = async () => {
      finalCleanups++;
      if (abort) stop.abort(reason);
      await cancel();
    };
    Object.defineProperty(body, "getReader", { value: () => stream });
    return response;
  };
  const fetchProof = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(answer, { preconnect: fetch.preconnect })
  );
  const input: Sources = {
    async *issues() {},
    async *memberships() {},
    async *activity() {},
    async *intervals() {},
    async *markers() {},
    async coverage() {
      return [];
    },
    async transcript() {
      return [];
    },
    proveReplica: reader.proveReplica,
  };
  try {
    const [refresh] = await Promise.allSettled([model.refresh(input, firstCut, stop.signal)]);
    expect(projections).toBe(2);
    expect(finalCleanups).toBe(1);
    expect(stop.signal.aborted).toBe(abort);
    const generation = model.current();
    if (abort) {
      expect({ status: refresh.status, generation }).toEqual({
        status: "rejected",
        generation: null,
      });
      expect(refresh.status === "rejected" && refresh.reason).toBe(reason);
    } else {
      expect(generation).toMatchObject(firstCut);
      if (refresh.status === "rejected") throw refresh.reason;
      expect(generation).toEqual(refresh.value);
    }
  } finally {
    fetchProof.mockRestore();
    model.close();
  }
});

const lagStates = [
  {
    name: "committed load and touch without the new session row",
    missing: "transcripts.sessions",
    answer: "rowless",
  },
  {
    name: "committed update with only the existing session row",
    missing: "transcripts.sessions",
    answer: "old",
    existing: true,
    queued: true,
  },
  {
    name: "committed load without session batch names",
    missing: "events.session_batches",
    answer: "empty",
  },
  { name: "session row visible before its load", missing: "transcripts.loads", answer: "empty" },
  {
    name: "a different replica answers the membership read",
    missing: null,
    answer: "empty",
    switchReplica: true,
  },
  {
    name: "a surface catches a response from a different replica",
    missing: null,
    answer: "empty",
    surfaceRead: true,
  },
  {
    name: "the observation starts on a lagging replica",
    missing: "transcripts.loads",
    answer: "empty",
    firstGeneration: true,
  },
  {
    name: "a lagging change read would age a committed batch out of the next window",
    missing: null,
    answer: "empty",
    switchReplica: true,
    changeRead: true,
  },
  {
    name: "a response without the proven replica identity",
    missing: null,
    answer: "empty",
    noIdentity: true,
    changeRead: true,
  },
  {
    name: "a replica proof with a missing table",
    missing: "events.session_batches",
    answer: "empty",
    noStatus: true,
  },
  {
    name: "a first refresh without message replica status",
    missing: "transcripts.messages",
    answer: "empty",
    noStatus: true,
    firstGeneration: true,
  },
  {
    name: "a reported missing messages part with no pending inserts",
    missing: "transcripts.messages",
    answer: "old",
    existing: true,
    lostPart: true,
  },
  {
    name: "a message part waiting for a check with no pending inserts",
    missing: "transcripts.messages",
    answer: "empty",
    partsToCheck: true,
  },
  {
    name: "the reported replica delay exceeds the overlap despite an empty queue",
    missing: "transcripts.messages",
    answer: "empty",
    absoluteDelay: 901,
  },
  {
    name: "a visible GitHub events replica is behind",
    missing: "events.github_deliveries",
    answer: "empty",
    rawEvents: true,
  },
  {
    name: "the Experiment grade table is behind",
    missing: "events.graded_runs",
    answer: "old",
    existing: true,
  },
  {
    name: "a messages part becomes queued after the change read",
    missing: "transcripts.messages",
    answer: "empty",
    queued: true,
    onlyAfterRead: true,
  },
  { name: "a read-only replica", missing: "transcripts.loads", answer: "empty", readOnly: true },
  {
    name: "an expired Keeper session",
    missing: "transcripts.loads",
    answer: "empty",
    expired: true,
  },
  {
    name: "an unreadable replication status",
    missing: "transcripts.loads",
    answer: "empty",
    unreadable: true,
  },
  {
    name: "core resumes reading changes after a replica status denial while a surface write fails",
    missing: "events.session_invalidations",
    answer: "empty",
    projectionDenied: true,
  },
  {
    name: "an upgrade from a checkpoint with only the identity-table proof",
    missing: null,
    answer: "empty",
    upgrade: true,
    changeRead: true,
  },
] as const;

for (const state of lagStates) {
  test(`replica lag: ${state.name}`, async () => {
    let phase: "first" | "lagging" | "recovered" = "first";
    const existing = "existing" in state;
    const firstGeneration = "firstGeneration" in state;
    const changeRead = "changeRead" in state;
    const switchReplica = "switchReplica" in state;
    const queued = "queued" in state;
    const noStatus = "noStatus" in state;
    const projectionDenied = "projectionDenied" in state;
    let projectionRefusals = 0;
    let recoveredProjections = 0;
    const changes: number[] = [];
    let latestSessionWrite = loadedAt;
    let latestTitle = "updated";
    const server = Bun.serve({
      port: 0,
      hostname: "127.0.0.1",
      async fetch(request) {
        const form = await request.formData();
        const sql = String(form.get("query")).replaceAll("\r\n", "\n");
        const lagging = phase === "lagging";
        let rows: readonly Record<string, unknown>[] = [];
        let replica = "fixture-replica-a";
        if (sql.includes("FROM events.activity_replica_status_v1")) {
          if (lagging && projectionDenied) {
            projectionRefusals++;
            return new Response("Code: 497. ACCESS_DENIED", {
              status: 403,
              headers: {
                "X-ClickHouse-Exception-Code": "497",
                "X-ClickHouse-Server-Display-Name": replica,
              },
            });
          }
          if (phase === "recovered") recoveredProjections++;
          rows = [
            {
              ...readyReplicaProjection,
              github_ci: lagging && "rawEvents" in state ? "lagging" : "ready",
            },
          ];
        } else if (sql.includes("FROM system.replicas")) {
          if (lagging && "unreadable" in state) return new Response("", { status: 403 });
          rows = replicaStatusRows(
            sql,
            (name) => {
              const behind =
                lagging &&
                !projectionDenied &&
                name === state.missing &&
                (!("onlyAfterRead" in state) || changes.length > 0);
              if (behind && noStatus) return null;
              const logOnly =
                !queued &&
                !(
                  "readOnly" in state ||
                  "expired" in state ||
                  "lostPart" in state ||
                  "partsToCheck" in state ||
                  "absoluteDelay" in state
                );
              return {
                is_readonly: behind && "readOnly" in state ? 1 : 0,
                is_session_expired: behind && "expired" in state ? 1 : 0,
                log_pointer: behind && logOnly ? "20" : "21",
                queue_size: behind && queued ? "1" : "0",
                ...(sql.includes("absolute_delay") && {
                  absolute_delay: behind && "absoluteDelay" in state ? state.absoluteDelay : 0,
                }),
                parts_to_check: behind && "partsToCheck" in state ? "1" : "0",
                lost_part_count:
                  phase !== "first" && name === state.missing && "lostPart" in state ? "1" : "0",
              };
            },
            "rawEvents" in state ? ["events.github_deliveries"] : []
          );
        } else if (sql === queries.changes) {
          if (lagging && changeRead) replica = "fixture-replica-b";
          const previous = Number(form.get("param_previous"));
          changes.push(previous);
          if (
            previous <= latestSessionWrite &&
            (phase === "recovered" ||
              (lagging && (state.answer !== "empty" || (switchReplica && !changeRead))))
          )
            rows = [{ host, sessionId }];
        } else if (sql.includes("WITH candidates AS (") && sql.includes("experiment_id")) {
          if (lagging && switchReplica && !changeRead) replica = "fixture-replica-b";
          if (lagging && state.answer === "rowless") {
            rows = [{ host, sessionId, experimentId: "", state: "rowless" }];
          } else if (phase === "recovered" || (existing && state.answer === "old")) {
            rows = [
              {
                host,
                sessionId,
                experimentId: "fixture-experiment",
                state: "exact",
                startedAt: from + minute,
                endedAt: phase === "recovered" ? latestSessionWrite : from + 2 * minute,
                title: phase === "recovered" ? latestTitle : "original",
                role: null,
                evidence: "trial_folder",
              },
            ];
          }
        } else if (lagging && "surfaceRead" in state && sql === surfaceSql) {
          replica = "fixture-replica-b";
        } else if (sql === queries.visibleSessions && (existing || phase === "recovered")) {
          rows = [{ host, sessionId, state: "exact" }];
        }
        return storeAnswer(rows.map((row) => JSON.stringify(row)).join("\n"), {
          headers:
            lagging && "noIdentity" in state && sql === queries.changes
              ? {}
              : { "X-ClickHouse-Server-Display-Name": replica },
        });
      },
    });
    const directory = projectionDenied
      ? mkdtempSync(join(memoryRoot({ need: 4 * 1024 * 1024 }), "activity-replica-lag-"))
      : null;
    const path = directory === null ? ":memory:" : join(directory, "activity.sqlite");
    let model = openModel(path);
    const env = {
      ACTIVITY_TRANSCRIPT_STORE_URL: server.url.href,
      ACTIVITY_LEGACY_EXPERIMENT_HOST: host,
      ACTIVITY_LEGACY_EXPERIMENT_ROOT: "/fixture/trials",
    };
    const read = createReader(env);
    const original = createSources(env, read);
    const sources: Sources = {
      ...original,
      async *memberships() {},
      async *markers() {},
      async *activity() {},
      async *intervals() {},
      async coverage() {
        return [];
      },
    };
    const steps: RefreshStep[] =
      "surfaceRead" in state
        ? [
            {
              surface: "fixture",
              async prepare(_cut, surfaceSignal) {
                await Array.fromAsync(read(surfaceSql, {}, (row) => row, surfaceSignal));
                return () => {};
              },
            },
          ]
        : [];
    const members = () =>
      model.db.query("SELECT title FROM experiment_memberships ORDER BY title").values();
    const errors = projectionDenied
      ? spyOn(console, "error").mockImplementation(() => undefined)
      : null;
    try {
      const first = firstGeneration ? null : await model.refresh(sources, firstCut, signal);
      expect(members()).toEqual(existing ? [["original"]] : []);
      phase = "lagging";
      if (projectionDenied) {
        model.db.run("CREATE TABLE fixture_surface (observed_at INTEGER NOT NULL)");
        const surfaceRows = () =>
          model.db.query("SELECT observed_at FROM fixture_surface").values();
        const proof = () =>
          model.db
            .query<{ stamp: string | null }, []>(
              "SELECT replica_proof_generation_id AS stamp FROM generation"
            )
            .get();
        const lastObserved: (number | null)[] = [];
        const healthyLastObserved: (number | null)[] = [];
        const attemptedWrites: number[] = [];
        let refuseWrite = false;
        const surface: RefreshStep = {
          surface: "fixture",
          async prepare(cut, surfaceSignal, { last }) {
            lastObserved.push(last?.observedAt ?? null);
            if (last?.observedAt != null) return () => undefined;
            await Array.fromAsync(read(surfaceSql, {}, (row) => row, surfaceSignal));
            return (db) => {
              const observedAt = cut.observedAt ?? cut.to;
              attemptedWrites.push(observedAt);
              db.run("DELETE FROM fixture_surface");
              db.run("INSERT INTO fixture_surface VALUES (?)", [observedAt]);
              if (refuseWrite) throw new Error("fixture surface write failed");
            };
          },
        };
        const healthy: RefreshStep = {
          surface: "fixture-healthy",
          async prepare(_cut, _signal, { last }) {
            healthyLastObserved.push(last?.observedAt ?? null);
            return () => undefined;
          },
        };
        const recoverySteps = [surface, healthy];
        const notice = () =>
          model.db
            .query(
              `SELECT state, detail, through, complete_through AS completeThrough
               FROM coverage WHERE source = ?`
            )
            .get("events.session_invalidations");
        expect(notice()).toBeNull();
        const unchecked = await model.refresh(sources, laggedCut, signal, recoverySteps);
        expect(projectionRefusals).toBeGreaterThan(0);
        expect(unchecked.observedAt).toBe(laggedCut.observedAt);
        expect(notice()).toEqual({
          state: "unknown",
          detail: "Replica status unavailable. Results may be incomplete.",
          through: null,
          completeThrough: null,
        });
        expect(surfaceRows()).toEqual([[laggedCut.observedAt]]);
        expect(proof()).toEqual({ stamp: null });
        expect(changes).toEqual([firstCut.to - 15 * minute]);
        phase = "recovered";
        refuseWrite = true;
        await model.refresh(sources, recoveredCut, signal, recoverySteps);
        expect(members()).toEqual([["updated"]]);
        expect(changes).toEqual([firstCut.to - 15 * minute]);
        expect(lastObserved).toEqual([null, null]);
        expect(surfaceRows()).toEqual([[laggedCut.observedAt]]);
        expect(notice()).toMatchObject({ state: "unknown" });
        expect(proof()).toEqual({ stamp: null });
        expect(surfacePreparation(model.db, surface.surface)).toMatchObject({
          generation: unchecked.id,
          observedAt: laggedCut.observedAt,
          failedAt: recoveredCut.observedAt,
        });

        model.close();
        model = openModel(path);
        let previousTo = recoveredCut.to;
        const expectedChanges = [firstCut.to - 15 * minute];
        for (const offset of [1, 2]) {
          const cut = {
            from: recoveredCut.from + offset * minute,
            to: recoveredCut.to + offset * minute,
            observedAt: recoveredCut.observedAt + offset * minute,
          };
          latestSessionWrite = cut.to - minute;
          latestTitle = `rolling ${offset}`;
          await model.refresh(sources, cut, signal, recoverySteps);
          expectedChanges.push(previousTo - 15 * minute);
          expect(changes).toEqual(expectedChanges);
          expect(members()).toEqual([[latestTitle]]);
          expect(lastObserved.at(-1)).toBeNull();
          expect(healthyLastObserved.at(-1)).toBe(previousTo);
          expect(attemptedWrites.at(-1)).toBe(cut.observedAt);
          expect(surfaceRows()).toEqual([[laggedCut.observedAt]]);
          expect(surfacePreparation(model.db, surface.surface)).toMatchObject({
            generation: unchecked.id,
            observedAt: laggedCut.observedAt,
            failedAt: recoveredCut.observedAt,
          });
          expect(notice()).toMatchObject({ state: "unknown" });
          expect(proof()).toEqual({ stamp: null });
          previousTo = cut.to;
        }

        refuseWrite = false;
        const nextCut = {
          from: recoveredCut.from + 3 * minute,
          to: recoveredCut.to + 3 * minute,
          observedAt: recoveredCut.observedAt + 3 * minute,
        };
        latestSessionWrite = nextCut.to - minute;
        latestTitle = "replaced";
        const recovered = await model.refresh(sources, nextCut, signal, recoverySteps);
        expect(recovered.observedAt).toBe(nextCut.observedAt);
        expect(recovered.id).not.toBe(unchecked.id);
        expect(recoveredProjections).toBeGreaterThan(0);
        expect(changes).toEqual([...expectedChanges, previousTo - 15 * minute]);
        expect(members()).toEqual([["replaced"]]);
        expect(lastObserved).toEqual([null, null, null, null, null]);
        expect(healthyLastObserved.at(-1)).toBe(previousTo);
        expect(attemptedWrites).toEqual([
          laggedCut.observedAt,
          recoveredCut.observedAt,
          recoveredCut.observedAt + minute,
          recoveredCut.observedAt + 2 * minute,
          nextCut.observedAt,
        ]);
        expect(surfaceRows()).toEqual([[nextCut.observedAt]]);
        expect(surfacePreparation(model.db, surface.surface)).toMatchObject({
          generation: recovered.id,
          observedAt: nextCut.observedAt,
          failedAt: null,
        });
        expect(notice()).toBeNull();
        expect(proof()).toEqual({ stamp: expect.stringContaining(recovered.id) });
        return;
      }
      if ("upgrade" in state) {
        const { proveReplica: _unguarded, ...oldSources } = sources;
        const surfaceCheckpoints: (number | null)[] = [];
        const surface: RefreshStep = {
          surface: "fixture",
          async prepare(_cut, _signal, { last }) {
            surfaceCheckpoints.push(last?.observedAt ?? null);
            return () => undefined;
          },
        };
        await model.refresh(oldSources, laggedCut, signal, [surface]);
        model.db.run("UPDATE generation SET replica_proof_generation_id = id");
        expect(members()).toEqual([]);
        phase = "recovered";
        await model.refresh(sources, recoveredCut, signal, [surface]);
        expect(members()).toEqual([["updated"]]);
        await model.refresh(sources, recoveredCut, signal, [surface]);
        expect(surfaceCheckpoints).toEqual([null, null, recoveredCut.observedAt]);
        return;
      }
      const error = await model
        .refresh(sources, laggedCut, signal, steps)
        .catch((cause: unknown) => cause);
      expect({ error, current: model.current()?.id ?? null, members: members() }).toEqual({
        error: expect.objectContaining({ message: expect.stringMatching(/replica/i) }),
        current: first?.id ?? null,
        members: existing ? [["original"]] : [],
      });
      if (first) {
        expect(model.current()?.refreshError).toMatch(/replica/i);
        expect(model.current()?.observedAt).toBe(firstCut.observedAt);
      } else {
        expect(model.failure()).toMatch(/replica/i);
      }
      phase = "recovered";
      if ("lostPart" in state) {
        const probe = read.proveReplica;
        if (!probe) throw new Error("The store reader has no replica probe.");
        const prove = withReplicaScope(() => probe(signal));
        const refusal = await prove().catch((cause: unknown) => cause);
        expect(refusal).toBeInstanceOf(ReplicaCutError);
        expect(refusal).toMatchObject({
          reason: expect.stringContaining(state.missing),
          retryable: false,
        });
        await expect(model.refresh(sources, recoveredCut, signal)).rejects.toThrow(state.missing);
        expect(model.current()?.id).toBe(first?.id);
        expect(model.current()?.observedAt).toBe(firstCut.observedAt);
        expect(members()).toEqual([["original"]]);
        return;
      }
      const recovered = await model.refresh(sources, recoveredCut, signal);
      expect(model.current()?.observedAt).toBe(recoveredCut.observedAt);
      expect(recovered.id).not.toBe(first?.id);
      expect(members()).toEqual([["updated"]]);
    } finally {
      model.close();
      errors?.mockRestore();
      if (directory !== null) rmSync(directory, { recursive: true, force: true });
      await server.stop(true);
    }
  });
}

test.each([
  ["hidden tool-day status", "events.tool_call_days", null],
  ["unknown session-change status", "events.session_invalidations", null],
  [
    "an ambiguous first log entry on required messages",
    "transcripts.messages",
    { log_pointer: 0, log_max_index: 0 },
  ],
  [
    "an ambiguous first log entry on required resets",
    "transcripts.resets",
    { log_pointer: 0, log_max_index: 0 },
  ],
  [
    "an ambiguous first log entry on required session batches",
    "events.session_batches",
    { log_pointer: 0, log_max_index: 0 },
  ],
] as const)(
  "publishes provisionally with %s and keeps reading changes",
  async (_name, missing, status) => {
    let degraded = false;
    let queuedMessage = false;
    const changes: number[] = [];
    const server = Bun.serve({
      port: 0,
      hostname: "127.0.0.1",
      async fetch(request) {
        const form = await request.formData();
        const sql = String(form.get("query")).replaceAll("\r\n", "\n");
        if (sql === queries.changes) changes.push(Number(form.get("param_previous")));
        const rows = sql.includes("FROM events.activity_replica_status_v1")
          ? [
              {
                ...readyReplicaProjection,
                experiment_tool_days:
                  degraded && missing === "events.tool_call_days" ? "unknown" : "ready",
                session_changes:
                  degraded && missing === "events.session_invalidations" ? "unknown" : "ready",
              },
            ]
          : sql.includes("FROM system.replicas")
            ? replicaStatusRows(sql, (table) => ({
                ...(degraded && table === missing ? status : {}),
                queue_size: queuedMessage && table === "transcripts.messages" ? 1 : 0,
              }))
            : [];
        return storeAnswer(rows.map((row) => JSON.stringify(row)).join("\n"), {
          headers: { "X-ClickHouse-Server-Display-Name": "fixture-a" },
        });
      },
    });
    const model = openModel(":memory:");
    const sources = createSources({ ACTIVITY_TRANSCRIPT_STORE_URL: server.url.href });
    const proof = () =>
      model.db
        .query<{ stamp: string | null }, []>(
          "SELECT replica_proof_generation_id AS stamp FROM generation"
        )
        .get()?.stamp;
    const notice = "Replica status unavailable. Results may be incomplete.";
    const unknown = () =>
      withSelection(model, { scope: { kind: "all" }, window: { hours: 24 } }, ({ receipt }) =>
        receipt.coverage.filter(({ detail }) => detail === notice)
      );
    const expected = [
      { source: missing, host: null, through: null, state: "unknown" as const, detail: notice },
    ];
    try {
      const healthy = await model.refresh(sources, firstCut, signal);
      expect(unknown()).toEqual([]);
      expect(proof()).toEqual(expect.stringContaining(healthy.id));

      degraded = true;
      const provisional = await model.refresh(sources, laggedCut, signal);
      expect(provisional.observedAt).toBe(laggedCut.observedAt);
      expect(unknown()).toEqual(expected);
      expect(proof()).toBeNull();

      queuedMessage = true;
      await expect(model.refresh(sources, recoveredCut, signal)).rejects.toThrow(
        "replication is behind for transcripts.messages"
      );
      expect(model.current()?.id).toBe(provisional.id);
      expect(model.current()?.observedAt).toBe(laggedCut.observedAt);
      queuedMessage = false;
      await model.refresh(sources, recoveredCut, signal);
      expect(unknown()).toEqual(expected);
      expect(proof()).toBeNull();
      expect(changes).toEqual([firstCut.to - 15 * minute, laggedCut.to - 15 * minute]);

      degraded = false;
      const rebuilt = await model.refresh(
        sources,
        {
          from: recoveredCut.from + minute,
          to: recoveredCut.to + minute,
          observedAt: recoveredCut.observedAt + minute,
        },
        signal
      );
      expect(unknown()).toEqual([]);
      expect(proof()).toEqual(expect.stringContaining(rebuilt.id));
      expect(changes).toHaveLength(2);
    } finally {
      model.close();
      await server.stop(true);
    }
  }
);

test("replica recovery clears only sources that stay available through the replacement", async () => {
  const messageTable = "transcripts.messages";
  const resetTable = "transcripts.resets";
  const both = [messageTable, resetTable];
  const unavailableNotice = "Replica status unavailable. Results may be incomplete.";
  const attempts = [
    { before: both, after: both, remaining: both, delta: false },
    { before: [resetTable], after: both, remaining: both, delta: false },
    { before: [resetTable], after: [resetTable], remaining: [resetTable], delta: false },
    { before: [resetTable], after: [resetTable], remaining: [resetTable], delta: true },
    { before: [], after: [], remaining: [], delta: false },
    { before: [], after: [], remaining: [], delta: true },
  ];
  const changes: number[] = [];
  const lasts: (number | null)[] = [];
  let unavailable: readonly string[] = [];
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    async fetch(request) {
      const form = await request.formData();
      const sql = String(form.get("query")).replaceAll("\r\n", "\n");
      if (sql === queries.changes) changes.push(Number(form.get("param_previous")));
      const rows = sql.includes("FROM events.activity_replica_status_v1")
        ? [readyReplicaProjection]
        : sql.includes("FROM system.replicas")
          ? replicaStatusRows(
              sql,
              (table): Readonly<Record<string, string | number>> =>
                unavailable.includes(table) ? { log_pointer: 0, log_max_index: 0 } : {}
            )
          : [];
      return storeAnswer(rows.map((row) => JSON.stringify(row)).join("\n"), {
        headers: { "X-ClickHouse-Server-Display-Name": "recovery-fixture" },
      });
    },
  });
  const model = openModel(":memory:");
  const sources = createSources({ ACTIVITY_TRANSCRIPT_STORE_URL: server.url.href });
  const notices = model.db.query("SELECT source FROM coverage WHERE detail = ? ORDER BY source");
  const proof = model.db.query<{ stamp: string | null }, []>(
    "SELECT replica_proof_generation_id AS stamp FROM generation"
  );
  const expectedChanges: number[] = [];
  let previousTo: number | null = null;
  try {
    for (const [offset, { before, after, remaining, delta }] of attempts.entries()) {
      const cut = {
        from: firstCut.from + offset * minute,
        to: firstCut.to + offset * minute,
        observedAt: firstCut.observedAt + offset * minute,
      };
      unavailable = before;
      const result = await model.refresh(sources, cut, signal, [
        {
          surface: "fixture",
          async prepare(_cut, _signal, { last }) {
            lasts.push(last?.observedAt ?? null);
            unavailable = after;
            return () => undefined;
          },
        },
      ]);
      if (delta && previousTo !== null) expectedChanges.push(previousTo - 15 * minute);
      expect(changes).toEqual(expectedChanges);
      expect(lasts.at(-1)).toBe(delta ? previousTo : null);
      expect(notices.values(unavailableNotice)).toEqual(remaining.map((source) => [source]));
      expect(proof.get()).toEqual({
        stamp: remaining.length === 0 ? expect.stringContaining(result.id) : null,
      });
      previousTo = cut.to;
    }
  } finally {
    model.close();
    await server.stop(true);
  }
});

test.each(["coverage only", "legacy empty-surface notice"] as const)(
  "re-upgrade repairs a rollback publication with %s",
  async (legacy) => {
    const directory = mkdtempSync(
      join(memoryRoot({ need: 4 * 1024 * 1024 }), "activity-rollback-")
    );
    const path = join(directory, "activity.sqlite");
    const missing = "events.session_invalidations";
    const member = { host, sessionId };
    const receipt = { source: missing, state: "unknown", detail: replicaStatusUnavailable };
    const issueKey = "FIXTURE-1";
    const earlyActivity = from + 4 * minute;
    const lateActivity = from + 11 * minute;
    const lateWrite = from + 12 * minute;
    const changeBounds: number[] = [];
    const surfaceBases: (number | null)[] = [];
    let rollingBack = false;
    let lateVisible = false;
    let receiptOnly = false;
    let model = openModel(path);
    const oldSources: Sources = {
      experimentDefinition: "rollback-fixture",
      async *experiments() {},
      async *issues() {
        yield {
          key: issueKey,
          project: "FIXTURE",
          title: "Rollback",
          status: "Started",
          ancestors: [],
        };
      },
      async *memberships(cut) {
        if (!cut.sessions || cut.sessions.some((key) => key.sessionId === sessionId))
          yield {
            ...member,
            issueKey,
            title: "Fixture",
            role: null,
            startedAt: from + 2 * minute,
            endedAt: null,
            evidence: ["claim"],
          };
      },
      async *activity(cut) {
        if (cut.sessions && !cut.sessions.some((key) => key.sessionId === sessionId)) return;
        yield { ...member, at: earlyActivity, count: 1 };
        if (lateVisible) yield { ...member, at: lateActivity, count: 7 };
      },
      async *changedSessions(cut) {
        if (cut.previous === null) throw new Error("The change read needs a previous bound.");
        const since = cut.previous - 15 * minute;
        changeBounds.push(since);
        if (since <= lateWrite && lateWrite < (cut.observedAt ?? cut.to)) yield member;
      },
      async *intervals() {},
      async *markers() {},
      async coverage() {
        return rollingBack ? [{ ...receipt, state: "unknown", host: null, through: null }] : [];
      },
      async transcript() {
        return [];
      },
    };
    const checkedSources = { ...oldSources, async proveReplica() {} };
    const surface: RefreshStep = {
      surface: "rollback-fixture",
      async prepare(cut, _signal, { last }) {
        surfaceBases.push(last?.observedAt ?? null);
        if (receiptOnly) return { write: () => undefined, completeFrom: null, receiptOnly: true };
        return (db) => {
          if (last !== null && !rollingBack) return undefined;
          db.run("DELETE FROM rollback_fixture");
          db.run("INSERT INTO rollback_fixture VALUES (?)", [cut.observedAt ?? cut.to]);
          return undefined;
        };
      },
    };
    const activity = () => model.db.query("SELECT at, count FROM activity ORDER BY at").values();
    const surfaceRows = () => model.db.query("SELECT observed_at FROM rollback_fixture").values();
    const proof = () =>
      model.db
        .query<{ stamp: string | null }, []>(
          "SELECT replica_proof_generation_id AS stamp FROM generation"
        )
        .get();
    const warnings = () =>
      withSelection(model, { scope: { kind: "all" }, window: { hours: 24 } }, ({ receipt }) =>
        receipt.coverage.filter(({ detail }) => detail === replicaStatusUnavailable)
      );
    try {
      model.db.run("CREATE TABLE rollback_fixture (observed_at INTEGER NOT NULL)");
      const seed = await model.refresh(checkedSources, firstCut, signal, [surface]);
      expect(proof()).toEqual({ stamp: expect.stringContaining(seed.id) });
      expect(
        model.db.query("SELECT id FROM schema_migrations WHERE id = 'core.037'").get()
      ).not.toBeNull();

      model.close();
      model = openModel(path);
      rollingBack = true;
      const provisional = await model.refresh(oldSources, laggedCut, signal, [surface]);
      model.db.run("UPDATE generation SET replica_read_generation_id = id");
      if (legacy === "legacy empty-surface notice") {
        model.db.run("INSERT INTO replica_coverage_notices VALUES ('', ?)", [missing]);
        model.db.run("UPDATE surface_replica_reads SET generation_id = ?", [provisional.id]);
      }
      expect(activity()).toEqual([[earlyActivity, 1]]);
      expect(surfaceRows()).toEqual([[laggedCut.observedAt]]);
      expect(warnings()).toEqual([expect.objectContaining(receipt)]);
      expect(proof()).toEqual({ stamp: null });

      model.close();
      model = openModel(path);
      expect(model.sameExperimentSource(oldSources)).toBe(true);
      expect(model.sameExperimentSource(checkedSources)).toBe(false);
      rollingBack = false;
      lateVisible = true;
      receiptOnly = true;
      changeBounds.length = 0;
      const repairedCore = await model.refresh(checkedSources, recoveredCut, signal, [surface]);
      expect(activity()).toEqual([
        [earlyActivity, 1],
        [lateActivity, 7],
      ]);
      expect(changeBounds).toEqual([]);
      expect(surfaceBases.at(-1)).toBeNull();
      expect(surfaceRows()).toEqual([[laggedCut.observedAt]]);
      expect(surfacePreparation(model.db, surface.surface)?.generation).toBe(provisional.id);
      expect(warnings()).toEqual([expect.objectContaining(receipt)]);
      expect(proof()).toEqual({ stamp: null });
      expect(model.sameExperimentSource(checkedSources)).toBe(true);

      model.close();
      model = openModel(path);
      receiptOnly = false;
      const settledCut = {
        ...recoveredCut,
        to: recoveredCut.to + minute,
        observedAt: recoveredCut.observedAt + minute,
      };
      const settled = await model.refresh(checkedSources, settledCut, signal, [surface]);
      expect(changeBounds).toEqual([repairedCore.to - 15 * minute]);
      expect(surfaceBases.at(-1)).toBeNull();
      expect(activity()).toEqual([
        [earlyActivity, 1],
        [lateActivity, 7],
      ]);
      expect(surfaceRows()).toEqual([[settledCut.observedAt]]);
      expect(surfacePreparation(model.db, surface.surface)?.generation).toBe(settled.id);
      expect(warnings()).toEqual([]);
      expect(proof()).toEqual({ stamp: expect.stringContaining(settled.id) });
    } finally {
      model.close();
      rmSync(directory, { recursive: true, force: true });
    }
  }
);

test("holds published Activity points while a committed message part is queued", async () => {
  const nextFrom = from + 10 * minute;
  const parts = [
    { batch: 1, times: [from + minute, from + 20 * minute] },
    { batch: 2, times: [from + 40 * minute, from + 41 * minute] },
  ];
  let phase: "first" | "queued" | "recovered" = "first";
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    async fetch(request) {
      const form = await request.formData();
      const sql = String(form.get("query")).replaceAll("\r\n", "\n");
      const loaded = phase === "first" ? 1 : 2;
      let rows: unknown[];
      if (sql.includes("FROM system.replicas")) {
        rows = replicaStatusRows(sql, (name) => ({
          queue_size: name === "transcripts.messages" && phase === "queued" ? 1 : 0,
        }));
      } else if (sql === queries.changes) {
        rows = [{ host, sessionId }];
      } else if (sql.includes("WITH candidates AS (") && sql.includes("experiment_id")) {
        rows = [
          {
            host,
            sessionId,
            experimentId: "fixture-experiment",
            state: "exact",
            startedAt: from + minute,
            endedAt: phase === "first" ? from + 25 * minute : loadedAt,
            title: "fixture session",
            role: null,
            evidence: "trial_folder",
          },
        ];
      } else if (sql === queries.visibleSessions) {
        rows = [{ host, sessionId, state: "exact" }];
      } else if (sql === cutHostsSql) {
        rows = [
          {
            host,
            state: "committed",
            loads: loaded,
            batch: loaded,
            block: loaded,
            at: loaded === 1 ? from + 25 * minute : loadedAt,
            hash: String(loaded),
          },
        ];
      } else if (sql === queries.activity) {
        const lower = Number(form.get("param_from"));
        const upper = Number(form.get("param_to"));
        rows = parts
          .filter(({ batch }) => batch <= loaded && (phase !== "queued" || batch !== 2))
          .flatMap(({ times }) =>
            times
              .filter((at) => at >= lower && at < upper)
              .map((at) => ({ host, sessionId, at, count: 1 }))
          );
      } else {
        rows = [];
      }
      return storeAnswer(rows.map((row) => JSON.stringify(row)).join("\n"), {
        headers: { "X-ClickHouse-Server-Display-Name": "fixture-replica-a" },
      });
    },
  });
  const model = openModel(":memory:");
  const sources: Sources = {
    ...createSources({
      ACTIVITY_TRANSCRIPT_STORE_URL: server.url.href,
      ACTIVITY_LEGACY_EXPERIMENT_HOST: host,
      ACTIVITY_LEGACY_EXPERIMENT_ROOT: "/fixture/trials",
    }),
    async *memberships() {},
    async *markers() {},
    async *intervals() {},
    async coverage() {
      return [];
    },
  };
  const snapshot = () => ({
    generation: model.current(),
    points: model.db.query("SELECT at, count FROM activity ORDER BY at").values(),
  });
  const receipt = () =>
    withSelection(
      model,
      {
        scope: { kind: "all" },
        window: { from: new Date(nextFrom).toISOString(), to: new Date(firstCut.to).toISOString() },
      },
      (selection) => selection.receipt
    );
  try {
    const first = await model.refresh(sources, firstCut, signal);
    const points = [
      [from + minute, 1],
      [from + 20 * minute, 1],
    ];
    expect(snapshot()).toEqual({ generation: first, points });
    expect(receipt().coverage).toContainEqual(
      expect.objectContaining({
        source: "events.dispatch_events",
        host: null,
        through: null,
        state: "unknown",
        detail: "Replica status unavailable. Results may be incomplete.",
      })
    );
    phase = "queued";
    const error = await model
      .refresh(sources, { ...laggedCut, from: nextFrom }, signal)
      .catch((cause: unknown) => cause);
    expect({ error, ...snapshot() }).toEqual({
      error: expect.objectContaining({ message: expect.stringMatching(/replica/i) }),
      generation: { ...first, refreshError: expect.stringMatching(/replica/i) },
      points,
    });
    expect(receipt()).toMatchObject({
      generation: first.id,
      publishedAt: new Date(first.publishedAt).toISOString(),
      dataThrough: new Date(first.to).toISOString(),
      refreshError: expect.stringMatching(/replica/i),
    });
    phase = "recovered";
    const recovered = await model.refresh(sources, { ...recoveredCut, from: nextFrom }, signal);
    expect(recovered.id).not.toBe(first.id);
    expect(snapshot()).toEqual({
      generation: recovered,
      points: [
        [from + 20 * minute, 1],
        [from + 40 * minute, 1],
        [from + 41 * minute, 1],
      ],
    });
  } finally {
    model.close();
    await server.stop(true);
  }
});
