import { expect, test } from "bun:test";
import { openModel, type RefreshStep } from "../model";
import { withSelection } from "../selection";
import { cutHostsSql } from "./cut-guard";
import { createSources } from "./index";
import { queries } from "./queries";
import { createReader } from "./store";
import { replicaStatusRows, storeAnswer } from "./store.fixture";
import type { Sources } from "./types";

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
    answer: "empty",
    lostPart: true,
  },
  {
    name: "a message part waiting for a check with no pending inserts",
    missing: "transcripts.messages",
    answer: "empty",
    partsToCheck: true,
  },
  {
    name: "a visible GitHub events replica is behind",
    missing: "events.github_deliveries",
    answer: "empty",
    rawEvents: true,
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
    const server = Bun.serve({
      port: 0,
      hostname: "127.0.0.1",
      async fetch(request) {
        const form = await request.formData();
        const sql = String(form.get("query")).replaceAll("\r\n", "\n");
        const lagging = phase === "lagging";
        let rows: readonly Record<string, unknown>[] = [];
        let replica = "fixture-replica-a";
        if (sql.includes("FROM system.replicas")) {
          if (lagging && "unreadable" in state) return new Response("", { status: 403 });
          rows = replicaStatusRows(
            sql,
            (name) => {
              const behind = lagging && name === state.missing;
              if (behind && noStatus) return null;
              const logOnly =
                !queued &&
                !(
                  "readOnly" in state ||
                  "expired" in state ||
                  "lostPart" in state ||
                  "partsToCheck" in state
                );
              return {
                is_readonly: behind && "readOnly" in state ? 1 : 0,
                is_session_expired: behind && "expired" in state ? 1 : 0,
                log_pointer: behind && logOnly ? "20" : "21",
                queue_size: behind && queued ? "1" : "0",
                parts_to_check: behind && "partsToCheck" in state ? "1" : "0",
                lost_part_count: behind && "lostPart" in state ? "1" : "0",
              };
            },
            "rawEvents" in state ? ["events.github_deliveries"] : []
          );
        } else if (sql === queries.changes) {
          if (lagging && changeRead) replica = "fixture-replica-b";
          const previous = Number(form.get("param_previous"));
          if (
            previous <= loadedAt &&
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
                endedAt: phase === "recovered" ? loadedAt : from + 2 * minute,
                title: phase === "recovered" ? "updated" : "original",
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
    const model = openModel(":memory:");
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
    try {
      const first = firstGeneration ? null : await model.refresh(sources, firstCut, signal);
      expect(members()).toEqual(existing ? [["original"]] : []);
      phase = "lagging";
      if ("upgrade" in state) {
        const { proveReplica: _unguarded, ...oldSources } = sources;
        await model.refresh(oldSources, laggedCut, signal);
        model.db.run("UPDATE generation SET replica_proof_generation_id = id");
        expect(members()).toEqual([]);
        phase = "recovered";
        await model.refresh(sources, recoveredCut, signal);
        expect(members()).toEqual([["updated"]]);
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
      const recovered = await model.refresh(sources, recoveredCut, signal);
      expect(model.current()?.observedAt).toBe(recoveredCut.observedAt);
      expect(recovered.id).not.toBe(first?.id);
      expect(members()).toEqual([["updated"]]);
    } finally {
      model.close();
      await server.stop(true);
    }
  });
}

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
