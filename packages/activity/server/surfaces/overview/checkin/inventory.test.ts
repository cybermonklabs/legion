import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { createHandler } from "../../../http";
import { openModel, surfacePreparation } from "../../../model";
import { createReader, storeVisibilityMarginMs } from "../../../sources/store";
import {
  readyReplicaProjection,
  replicaStatusRows,
  storeAnswer,
} from "../../../sources/store.fixture";
import type { CheckinDispatchInventory, Sources } from "../../../sources/types";
import { deploysMigrations } from "../deploys";
import { workRoutes } from "../work";
import { workSchema } from "../work/contract";
import { workMigrations } from "../work/storage";
import { type Checkin, checkinSchema } from "./contract";
import { bounds, caller, cut, dispatch, failure, iso, noPulls, sourceReader } from "./fixture";
import { checkinRoutes } from "./index";
import { checkinHistorySql, checkinMigrations, checkinRefresh, checkinWindowSql } from "./storage";

const later = { ...cut, observedAt: cut.observedAt + 300 };
const replica = "fixture-replica";
const checkpoint = dispatch(
  "1",
  "comment.created",
  20,
  { id: "checkpoint", body: "Check-in checkpoint" },
  { actor: caller, actorKind: "user" }
);
const first = dispatch("2", "comment.created", 40, { id: "first", body: "First event" });
const delayed = dispatch(
  "3",
  "comment.created",
  80,
  { id: "delayed", body: "Delayed event" },
  { observed: 400 }
);
const ready = dispatch(
  "4",
  "comment.created",
  90,
  { id: "ready", body: "Ready event" },
  { observed: 401 }
);

function inventory(rows: readonly (typeof first)[]) {
  const hash = createHash("sha256");
  for (const row of rows.toSorted((a, b) => Number(a.id) - Number(b.id))) {
    const { id, issueKey, kind, at, observedAt, actor, actorKind, object, text } = row;
    const encoded = JSON.stringify([
      id,
      issueKey,
      kind,
      at,
      observedAt,
      actor,
      actorKind,
      object,
      text,
      null,
      null,
      null,
      null,
      null,
      null,
      null,
      0,
      null,
    ]);
    hash.update(encoded).update("\n");
  }
  return { count: rows.length, fingerprint: hash.digest("hex") };
}

function fixture() {
  const model = openModel(":memory:", [
    ...checkinMigrations,
    ...workMigrations,
    ...deploysMigrations,
  ]);
  const replicaRows = [checkpoint, first];
  const servedRows: typeof replicaRows = [];
  let omittedId: string | undefined;
  const committed = [checkpoint, first];
  const reads: string[] = [];
  let payloadReplica = replica;
  const upstream = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const form = await request.formData();
      const sql = String(form.get("query")).replaceAll("\r\n", "\n");
      const isLogOrQueue = sql.includes("FROM system.replicas");
      const isProjection = sql.includes("FROM events.activity_replica_status_v1");
      const headers = {
        "X-ClickHouse-Server-Display-Name": isLogOrQueue || isProjection ? replica : payloadReplica,
      };
      if (isLogOrQueue)
        return storeAnswer(
          replicaStatusRows(sql, () => ({ absolute_delay: 0 }))
            .map((row) => JSON.stringify(row))
            .join("\n"),
          { headers }
        );
      if (isProjection) return storeAnswer(JSON.stringify(readyReplicaProjection), { headers });
      if (sql !== checkinHistorySql && sql !== checkinWindowSql)
        return new Response(null, { status: 400 });
      const params = {
        lower: Number(form.get("param_lower")),
        observedAt: Number(form.get("param_observedAt")),
        sliceFrom: Number(form.get("param_sliceFrom")),
        sliceTo: Number(form.get("param_sliceTo")),
      };
      const rows = await Array.fromAsync(
        sourceReader(servedRows, reads)(sql, params, (raw) => raw, request.signal)
      );
      return storeAnswer(rows.map((row) => JSON.stringify(row)).join("\n"), { headers });
    },
  });
  const store = createReader({ TRANSCRIPT_STORE_URL: upstream.url.href });
  const sources = {
    proveReplica: store.proveReplica,
    async *issues() {
      yield {
        key: "MAPLE-3001",
        project: "MAPLE",
        title: "Fixture issue",
        status: "todo",
        ancestors: [],
      };
    },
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
  } satisfies Sources;
  const steps = checkinRefresh(store);
  const refresh = (range: typeof cut, input: Sources = sources) => {
    servedRows.splice(0, servedRows.length, ...replicaRows.filter(({ id }) => id !== omittedId));
    return model.refresh(input, range, AbortSignal.timeout(5_000), steps);
  };
  const publication = (range: typeof cut): CheckinDispatchInventory => {
    const expected = {
      ...range,
      publication: `checkin-${range.observedAt}`,
      inventory: inventory(committed.filter((row) => row.observedAt < range.observedAt)),
    };
    return {
      expected,
      serving: {
        ...expected,
        replica,
        inventory: inventory(replicaRows.filter((row) => row.observedAt < range.observedAt)),
      },
    };
  };
  const serve = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: createHandler([
      ...checkinRoutes({ model, pulls: noPulls, hours: () => null }),
      ...workRoutes({ model }),
    ]),
  });
  const get = (observedAt: string, route: "checkin" | "work" = "checkin") => {
    const params = new URLSearchParams({ ...bounds, root: "MAPLE-3001", observedAt });
    return fetch(new URL(`/api/overview/${route}?${params}`, serve.url), {
      headers: { "Tailscale-User-Login": caller },
    });
  };
  const read = async (observedAt: string) => {
    const response = await get(observedAt);
    expect(response.status).toBe(200);
    return checkinSchema.parse(await response.json());
  };
  const saved = () => ({
    publication: model.db
      .query("SELECT generation, observed, retained_from FROM checkin_publication")
      .get(),
    preparation: surfacePreparation(model.db, "overview"),
    rows: model.db.query("SELECT seq, observed FROM checkin_dispatch ORDER BY seq").all(),
  });
  return {
    model,
    replicaRows,
    committed,
    reads,
    sources,
    refresh,
    publication,
    get,
    read,
    saved,
    setPayloadReplica: (backend: string) => {
      payloadReplica = backend;
    },
    omitFromRead: (id: string) => {
      omittedId = id;
    },
    async close() {
      await serve.stop(true);
      await upstream.stop(true);
      model.close();
    },
  };
}

const changeIds = (checkin: Checkin) => checkin.changes.rows.map(({ id }) => id);

test("a delayed committed Check-in event holds the observation and is recovered once at the same cut", async () => {
  const f = fixture();
  const certified = {
    ...f.sources,
    checkinDispatchInventory: async (range: typeof cut) => f.publication(range),
  };
  try {
    const prior = await f.refresh(cut, certified);
    const before = f.saved();
    const old = await f.read(iso(300));
    expect(changeIds(old)).toEqual(["dispatch:2"]);
    expect(old.checkpoint).toMatchObject({
      kind: "comment",
      at: iso(20),
      comment: { id: "checkpoint" },
    });

    f.committed.push(delayed, ready);
    f.replicaRows.push(ready);
    const attempted = await Promise.allSettled([f.refresh(later, certified)]);
    const response = await f.get(iso(600));
    expect(response.status).toBe(409);
    expect(await failure(response)).toEqual({ status: 409, code: "observation_not_ready" });
    expect(attempted[0]?.status).toBe("rejected");
    expect(f.model.current()).toMatchObject({
      id: prior.id,
      observedAt: prior.observedAt,
      publishedAt: prior.publishedAt,
    });
    expect(f.saved()).toEqual(before);
    const held = await f.read(iso(300));
    expect(held.checkpoint).toEqual(old.checkpoint);
    expect(held.observedAt).toBe(iso(300));
    expect(held.claims.records.state).toBe("complete");
    expect(changeIds(held)).toEqual(["dispatch:2"]);

    f.replicaRows.push(delayed);
    const recovered = await f.refresh(later, certified);
    expect(recovered.id).not.toBe(prior.id);
    for (let attempt = 0; attempt < 2; attempt++) {
      const checkin = await f.read(iso(600));
      expect(checkin.observedAt).toBe(iso(600));
      expect(checkin.checkpoint).toEqual(old.checkpoint);
      expect(checkin.claims.records.state).toBe("complete");
      expect(changeIds(checkin)).toEqual(["dispatch:2", "dispatch:3", "dispatch:4"]);
      if (attempt === 0) await f.refresh(later, certified);
    }
    expect((await f.read(iso(300))).claims.records).toMatchObject({
      state: "partial",
      code: "no_coverage_record",
    });
    const workResponse = await f.get(iso(600), "work");
    expect(workResponse.status).toBe(200);
    expect(workSchema.parse(await workResponse.json()).claims.counts).toMatchObject({
      state: "partial",
      code: "no_coverage_record",
    });
  } finally {
    await f.close();
  }
});

test("ordinary Check-in reads publish available Dispatch rows with partial coverage", async () => {
  const f = fixture();
  try {
    const before = await f.refresh(cut);
    f.committed.push(delayed, ready);
    f.replicaRows.push(ready);
    const after = await f.refresh(later);
    expect(after.id).not.toBe(before.id);
    expect(f.saved().publication).toEqual({
      generation: after.id,
      observed: later.observedAt,
      retained_from: later.from,
    });
    const checkin = await f.read(iso(600));
    expect(checkin.observedAt).toBe(iso(600));
    expect(changeIds(checkin)).toEqual(["dispatch:2", "dispatch:4"]);
    expect(checkin.claims.records).toMatchObject({ state: "partial", code: "no_coverage_record" });
  } finally {
    await f.close();
  }
});

test("a callback-only replica claim cannot certify identical Check-in rows on another backend", async () => {
  const f = fixture();
  const certified = {
    ...f.sources,
    checkinDispatchInventory: async (range: typeof cut) => f.publication(range),
  };
  try {
    const prior = await f.refresh(cut, certified);
    const before = f.saved();
    expect((await f.read(iso(300))).claims.records.state).toBe("complete");

    f.committed.push(ready);
    f.replicaRows.push(ready);
    f.setPayloadReplica("another-replica");
    const { expected, serving } = f.publication(later);
    expect(serving.inventory).toEqual(expected.inventory);
    expect(serving.inventory.count).toBe(3);
    f.reads.length = 0;
    const attempted = await Promise.allSettled([
      f.refresh(later, {
        ...certified,
        async proveReplica(_signal: AbortSignal, onBackend?: (backend: string) => void) {
          onBackend?.(replica);
        },
      }),
    ]);
    const response = await f.get(iso(600));
    expect(response.status).toBe(409);
    expect(await failure(response)).toEqual({ status: 409, code: "observation_not_ready" });
    expect(attempted[0]?.status).toBe("rejected");
    expect(f.reads).toEqual([]);
    expect(f.model.current()).toMatchObject({
      id: prior.id,
      observedAt: prior.observedAt,
      publishedAt: prior.publishedAt,
    });
    expect(f.saved()).toEqual(before);
  } finally {
    await f.close();
  }
});

test("an inventory read back on another backend cannot certify identical Check-in rows", async () => {
  const f = fixture();
  const certified = {
    ...f.sources,
    checkinDispatchInventory: async (range: typeof cut) => f.publication(range),
  };
  try {
    const prior = await f.refresh(cut, certified);
    const before = f.saved();
    f.committed.push(ready);
    f.replicaRows.push(ready);
    const { expected, serving } = f.publication(later);
    expect(serving.inventory).toEqual(expected.inventory);
    f.reads.length = 0;
    const attempted = await Promise.allSettled([
      f.refresh(later, {
        ...certified,
        async checkinDispatchInventory(range: typeof cut) {
          const proof = f.publication(range);
          return { ...proof, serving: { ...proof.serving, replica: "another-replica" } };
        },
      }),
    ]);
    const response = await f.get(iso(600));
    expect(response.status).toBe(409);
    expect(await failure(response)).toEqual({ status: 409, code: "observation_not_ready" });
    expect(attempted[0]?.status).toBe("rejected");
    expect(f.reads).toEqual([]);
    expect(f.model.current()).toMatchObject({
      id: prior.id,
      observedAt: prior.observedAt,
      publishedAt: prior.publishedAt,
    });
    expect(f.saved()).toEqual(before);
  } finally {
    await f.close();
  }
});

test("the final Check-in replica check cannot reuse the initial transport proof", async () => {
  const f = fixture();
  const certified = {
    ...f.sources,
    checkinDispatchInventory: async (range: typeof cut) => f.publication(range),
  };
  try {
    const prior = await f.refresh(cut, certified);
    const before = f.saved();
    f.committed.push(ready);
    f.replicaRows.push(ready);
    f.reads.length = 0;
    let checks = 0;
    const attempted = await Promise.allSettled([
      f.refresh(later, {
        ...certified,
        async proveReplica(signal: AbortSignal, onBackend?: (backend: string) => void) {
          if (++checks === 1) await f.sources.proveReplica?.(signal);
          onBackend?.(replica);
        },
      }),
    ]);
    const response = await f.get(iso(600));
    expect(response.status).toBe(409);
    expect(await failure(response)).toEqual({ status: 409, code: "observation_not_ready" });
    expect(attempted[0]?.status).toBe("rejected");
    expect(f.reads).toContain("history");
    expect(f.model.current()).toMatchObject({ id: prior.id, observedAt: prior.observedAt });
    expect(f.saved()).toEqual(before);
  } finally {
    await f.close();
  }
});

const finalMismatches: [
  string,
  (proof: CheckinDispatchInventory) => CheckinDispatchInventory | null,
][] = [
  [
    "the publication changed",
    ({ expected, serving }) => ({
      expected: { ...expected, publication: "another-publication" },
      serving: { ...serving, publication: "another-publication" },
    }),
  ],
  [
    "the serving replica changed",
    ({ expected, serving }) => ({
      expected,
      serving: { ...serving, replica: "another-replica" },
    }),
  ],
  [
    "the inventory changed without changing the count",
    ({ expected, serving }) => {
      const changed = { ...expected.inventory, fingerprint: "a".repeat(64) };
      return {
        expected: { ...expected, inventory: changed },
        serving: { ...serving, inventory: changed },
      };
    },
  ],
  ["proof disappeared", () => null],
];

test.each(finalMismatches)(
  "the final Check-in check holds the whole refresh when %s",
  async (_name, change) => {
    const f = fixture();
    const certified = {
      ...f.sources,
      async checkinDispatchInventory(range: typeof cut) {
        const proof = f.publication(range);
        return range.observedAt === later.observedAt && f.reads.length > 0 ? change(proof) : proof;
      },
    };
    try {
      const prior = await f.refresh(cut, certified);
      const before = f.saved();
      f.committed.push(ready);
      f.replicaRows.push(ready);
      f.reads.length = 0;
      const attempted = await Promise.allSettled([f.refresh(later, certified)]);
      const response = await f.get(iso(600));
      expect(response.status).toBe(409);
      expect(await failure(response)).toEqual({ status: 409, code: "observation_not_ready" });
      expect(attempted[0]?.status).toBe("rejected");
      expect(f.reads).toContain("history");
      expect(f.model.current()).toMatchObject({
        id: prior.id,
        observedAt: prior.observedAt,
        publishedAt: prior.publishedAt,
      });
      expect(f.saved()).toEqual(before);
    } finally {
      await f.close();
    }
  }
);

test("agreeing Check-in receipts cannot certify a row that the writer did not publish", async () => {
  const f = fixture();
  const certified = {
    ...f.sources,
    checkinDispatchInventory: async (range: typeof cut) => f.publication(range),
  };
  try {
    const prior = await f.refresh(cut, certified);
    const before = f.saved();
    f.committed.push(ready);
    f.replicaRows.push(ready);
    f.omitFromRead(ready.id);
    const attempted = await Promise.allSettled([f.refresh(later, certified)]);
    const response = await f.get(iso(600));
    expect(response.status).toBe(409);
    expect(await failure(response)).toEqual({ status: 409, code: "observation_not_ready" });
    expect(attempted[0]?.status).toBe("rejected");
    expect(f.model.current()).toMatchObject({ id: prior.id, observedAt: prior.observedAt });
    expect(f.saved()).toEqual(before);
  } finally {
    await f.close();
  }
});

test("a certified Check-in replaces an unchecked checkpoint that skipped an earlier row", async () => {
  const f = fixture();
  const offset = 300 + 2 * storeVisibilityMarginMs;
  const unchecked = { ...cut, observedAt: Date.parse(iso(offset)) };
  try {
    f.committed.push(delayed, ready);
    f.replicaRows.push(ready);
    await f.refresh(unchecked);
    f.replicaRows.push(delayed);
    await f.refresh(unchecked);
    expect(changeIds(await f.read(iso(offset)))).toEqual(["dispatch:2", "dispatch:4"]);

    const certified = {
      ...f.sources,
      checkinDispatchInventory: async (range: typeof cut) => f.publication(range),
    };
    await f.refresh(unchecked, certified);
    const checkin = await f.read(iso(offset));
    expect(checkin.claims.records.state).toBe("complete");
    expect(changeIds(checkin)).toEqual(["dispatch:2", "dispatch:3", "dispatch:4"]);
  } finally {
    await f.close();
  }
});
