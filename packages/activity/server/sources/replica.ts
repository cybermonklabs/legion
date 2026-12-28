import { AsyncLocalStorage } from "node:async_hooks";
import { z } from "zod";
import type { StoreReader } from "./store";

export const replicaCutTables = [
  ["transcripts", "loads"],
  ["transcripts", "sessions"],
  ["events", "session_batches"],
] as const;
const replicaTables = new Set<string>(replicaCutTables.map(([db, table]) => `${db}.${table}`));
const tableFilter = `FROM system.replicas WHERE (database, table) IN (${replicaCutTables.map(([db, table]) => `('${db}', '${table}')`).join(", ")})`;

export const replicaLogSql = `SELECT database, table, is_readonly, is_session_expired, log_pointer,
  log_max_index ${tableFilter}`;
export const replicaQueueSql = `SELECT database, table, is_readonly, is_session_expired,
  inserts_in_queue ${tableFilter}`;

const counter = z
  .union([z.number().int().nonnegative(), z.string().regex(/^\d+$/)])
  .transform(BigInt);
const status = z.object({
  database: z.string(),
  table: z.string(),
  is_readonly: counter,
  is_session_expired: counter,
});
const log = status.extend({ log_pointer: counter, log_max_index: counter });
const queue = status.extend({ inserts_in_queue: counter });

export const replicaRefreshFailure =
  "The transcript store did not prove a replica at the cut, so the activity data refresh failed.";

export class ReplicaCutError extends Error {
  constructor(
    readonly reason: string,
    options?: ErrorOptions
  ) {
    super(replicaRefreshFailure, options);
    this.name = "ReplicaCutError";
  }
}

type ReplicaScope = { checking?: true; backend?: string; failure?: ReplicaCutError };
const scope = new AsyncLocalStorage<ReplicaScope>();

/** Keeps the backend that passed the lag checks with this refresh, including surface reads. */
export function withReplicaScope<Args extends unknown[], Result>(
  refresh: (...args: Args) => Promise<Result>
) {
  return (...args: Args) => scope.run({}, () => refresh(...args));
}

/** Checks the identity even when ClickHouse sends no rows. */
export function checkReplicaResponse(response: Response) {
  const current = scope.getStore();
  if (current === undefined || (current.backend === undefined && !current.checking)) return;
  const backend = response.headers.get("X-ClickHouse-Server-Display-Name");
  if (!backend || (current.backend !== undefined && backend !== current.backend)) {
    current.failure ??= new ReplicaCutError(
      backend ? "the backend changed" : "missing backend identity"
    );
    throw current.failure;
  }
  current.backend = backend;
}

/** Ensures a consumer that caught a store error cannot publish after a backend change. */
export function requireReplicaScope() {
  const failure = scope.getStore()?.failure;
  if (failure) throw failure;
}

/** Checks replication before the backend supplies transcript data for the refresh. */
export async function proveReplica(read: StoreReader, signal: AbortSignal) {
  const current = scope.getStore();
  if (current === undefined) throw new ReplicaCutError("missing refresh scope");
  current.checking = true;
  const check = async <Row extends z.output<typeof status>>(
    sql: string,
    schema: z.ZodType<Row>,
    healthy: (row: Row) => boolean
  ) => {
    const missing = new Set(replicaTables);
    for await (const row of read(sql, {}, (raw) => schema.parse(raw), signal)) {
      const table = `${row.database}.${row.table}`;
      if (!missing.delete(table))
        throw new ReplicaCutError("unexpected table in replication status");
      if (row.is_readonly !== 0n) throw new ReplicaCutError(`${table} is read-only`);
      if (row.is_session_expired !== 0n)
        throw new ReplicaCutError(`${table} lost its Keeper session`);
      if (!healthy(row)) throw new ReplicaCutError(`replication is behind for ${table}`);
    }
    if (missing.size > 0)
      throw new ReplicaCutError(`no replication status for ${[...missing].join(", ")}`);
  };
  try {
    await check(replicaLogSql, log, (row) => row.log_pointer > row.log_max_index);
    await check(replicaQueueSql, queue, (row) => row.inserts_in_queue === 0n);
    if (current.backend === undefined) throw new ReplicaCutError("missing backend identity");
  } catch (cause) {
    signal.throwIfAborted();
    if (cause instanceof ReplicaCutError) throw cause;
    throw new ReplicaCutError("replication status is unreadable", { cause });
  }
}
