import { expect, test } from "bun:test";
import { mkdtempSync } from "node:fs";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { eventReplicaStatusSources, replicaStatusUnavailable } from "../../../shared/contract";
import { type RefreshStep, surfacePreparation } from "../../model/surface-steps";
import { withSelection } from "../../selection";
import { createReader } from "../../sources/store";
import {
  readyReplicaProjection,
  replicaStatusRows,
  storeAnswer,
} from "../../sources/store.fixture";
import type { Sources } from "../../sources/types";
import { registerSurfaces } from "../../surface-registry";
import { migrations } from "./index";
import { recordRefresh, recordSurface } from "./record";
import { fakeReader } from "./record.fixture";

// A busy shared disk must not set the time of a row that writes SQLite files.
// Each row makes its folders in one folder of the file, which is removed once after the last
// row: each removal starts a process, and one after each row took seconds of the file's time.
const directoriesRoot = temporaryDirectory("activity-record-replica", {
  root: memoryRoot({ need: 4 * 1024 * 1024 }),
});
const directories = (suffix?: string) => mkdtempSync(join(directoriesRoot, `${suffix ?? "row"}-`));
const hour = 3_600_000;
/** The cut of the `n`th refresh, counted from 0: each is read 1 ms after the one before. */
const cut = (n: number) => ({ from: 0, to: 3 * hour, observedAt: 4 * hour + n });

/**
 * A writer whose surfaces are the record and any `others`, over a store that reports
 * `github_ci` as `state.ci` and every other source as ready. The record's reader factory throws
 * while `state.mlflowFails`.
 */
function recordWriter(others: readonly RefreshStep[] = []) {
  const state: { ci: "unknown" | "ready"; mlflowFails: boolean } = {
    ci: "unknown",
    mlflowFails: false,
  };
  const headers = { "X-ClickHouse-Server-Display-Name": "record-replica-fixture" };
  const upstream = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const sql = String((await request.formData()).get("query")).replaceAll("\r\n", "\n");
      const rows = sql.includes("FROM events.activity_replica_status_v1")
        ? [{ ...readyReplicaProjection, github_ci: state.ci }]
        : sql.includes("FROM system.replicas")
          ? replicaStatusRows(
              sql,
              undefined,
              eventReplicaStatusSources.filter((table) => table !== "events.session_invalidations")
            )
          : [];
      return storeAnswer(rows.map((row) => JSON.stringify(row)).join("\n"), { headers });
    },
  });
  const store = createReader({ ACTIVITY_TRANSCRIPT_STORE_URL: upstream.url.href });
  const step = recordRefresh(() => {
    if (state.mlflowFails) throw new Error("MLflow refused the credential");
    return fakeReader({}).reader;
  });
  const writer = registerSurfaces(
    [{ migrations, refresh: () => [step, ...others], routes: () => [] }],
    store
  ).openWriter(join(directories(), "record-replica.sqlite"));
  const empty: Sources = {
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
  };
  const input = { ...empty, proveReplica: store.proveReplica };
  const signal = new AbortController().signal;
  const pending = writer.db.query("SELECT source FROM replica_pending_reads WHERE surface = ?");
  let refreshes = 0;
  return {
    state,
    db: writer.db,
    refresh: () => writer.refresh(input, cut(refreshes++), signal),
    /** The generation the replica proof was stamped in, or null. */
    proof: () =>
      writer.db
        .query<{ stamp: string | null }, []>(
          "SELECT replica_proof_generation_id AS stamp FROM generation"
        )
        .get()?.stamp ?? null,
    /** The sources a receipt names as not verified on the replica. */
    unverified: () =>
      withSelection(writer, { scope: { kind: "all" }, window: { hours: 24 } }, ({ receipt }) =>
        receipt.coverage
          .filter(({ detail }) => detail === replicaStatusUnavailable)
          .map(({ source }) => source)
      ),
    /** The store sources the record keeps as pending. */
    held: () => pending.values(recordSurface),
    async close() {
      writer.close();
      await upstream.stop(true);
    },
  };
}

// Fails if a surface that needs no store replica keeps the store's unavailable sources: then its
// failed refresh leaves a recovered source unverified on every receipt and withholds the proof.
test("the record needs no store replica, so its failure keeps no recovered store source unverified", async () => {
  const writer = recordWriter();
  try {
    const first = await writer.refresh();
    expect(surfacePreparation(writer.db, recordSurface)?.generation).toBe(first.id);
    // The unknown source reached the writer, so the clean receipts below are not clean by default.
    expect(writer.unverified()).not.toEqual([]);
    expect(writer.proof()).toBeNull();

    writer.state.ci = "ready";
    writer.state.mlflowFails = true;
    const recovered = await writer.refresh();
    expect(surfacePreparation(writer.db, recordSurface)).toMatchObject({
      generation: first.id,
      failedAt: cut(1).observedAt,
    });
    expect(writer.unverified()).toEqual([]);
    expect(writer.proof()).toContain(recovered.id);
    expect(writer.held()).toEqual([]);

    // A writer that kept the store's sources for every surface left one for the record and no
    // verified read; the next publication with a replica check clears both, though it fails again.
    writer.db.run("INSERT INTO replica_pending_reads VALUES (?, 'events.ci_jobs')", [
      recordSurface,
    ]);
    writer.db.run("DELETE FROM surface_replica_reads WHERE surface = ?", [recordSurface]);
    const cleared = await writer.refresh();
    expect(writer.unverified()).toEqual([]);
    expect(writer.proof()).toContain(cleared.id);
    expect(writer.held()).toEqual([]);
  } finally {
    await writer.close();
  }
});

// Fails if a failed first preparation, which has no generation, is taken as a verified read: the
// publication then fails, and goes on failing until the record keeps a write.
test("a record whose first refresh fails during a replica check still lets the refresh publish", async () => {
  const writer = recordWriter();
  try {
    writer.state.mlflowFails = true;
    await writer.refresh();
    expect(surfacePreparation(writer.db, recordSurface)).toMatchObject({
      generation: null,
      failedAt: cut(0).observedAt,
    });
    // The unknown source reached the writer, so this publication checked the replica.
    expect(writer.unverified()).not.toEqual([]);

    writer.state.ci = "ready";
    writer.state.mlflowFails = false;
    const kept = await writer.refresh();
    expect(surfacePreparation(writer.db, recordSurface)?.generation).toBe(kept.id);
    expect(writer.unverified()).toEqual([]);
    expect(writer.proof()).toContain(kept.id);
  } finally {
    await writer.close();
  }
});

// Fails if a surface that needs no store replica counts its stored read as verified while its
// history is marked unverified. The record has no history step; it stands in for such a surface.
// A second such surface, whose history is verified, fails in the second refresh and has lost its
// verified read: only the pass at the end of that publication can verify its stored read again,
// so it also fails if that pass lets another surface's unverified history decide.
test("a record whose history is marked unverified keeps no verified read at a publication with a replica check", async () => {
  let otherFails = false;
  const other: RefreshStep = {
    surface: "fixture-other",
    needsStoreReplica: false,
    async prepare() {
      if (otherFails) throw new Error("the other surface could not read");
      return () => undefined;
    },
  };
  const writer = recordWriter([other]);
  const verified = writer.db.query(
    "SELECT generation_id FROM surface_replica_reads WHERE surface = ?"
  );
  try {
    const first = await writer.refresh();
    // That publication checked the replica and verified both surfaces' reads.
    expect(verified.values(recordSurface)).toEqual([[first.id]]);
    expect(verified.values(other.surface)).toEqual([[first.id]]);

    writer.db.run("INSERT INTO surface_history_unverified VALUES (?)", [recordSurface]);
    writer.db.run("DELETE FROM surface_replica_reads WHERE surface = ?", [other.surface]);
    otherFails = true;
    await writer.refresh();
    expect(surfacePreparation(writer.db, other.surface)).toMatchObject({
      generation: first.id,
      failedAt: cut(1).observedAt,
    });
    expect(verified.values(recordSurface)).toEqual([]);
    expect(verified.values(other.surface)).toEqual([[first.id]]);
  } finally {
    await writer.close();
  }
});
