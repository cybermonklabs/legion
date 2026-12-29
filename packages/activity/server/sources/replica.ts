import { AsyncLocalStorage } from "node:async_hooks";
import { z } from "zod";
import {
  type Coverage,
  eventReplicaStatusSources,
  replicaStatusUnavailable,
} from "../../shared/contract";
import type { StoreReader } from "./store";

const experimentHistoryTables = [
  "transcripts.load_starts",
  "transcripts.loads",
  "transcripts.resets",
  "transcripts.usage",
];
const activityTables = [
  ...experimentHistoryTables,
  "transcripts.sessions",
  "transcripts.messages",
  "transcripts.tool_calls",
  "events.issue_sessions",
  "events.session_batches",
  "events.session_intervals_cuts",
  "events.session_intervals_epochs",
  "events.session_state_sets",
];
const sessionTranscriptTables = [
  "transcripts.loads",
  "transcripts.resets",
  "transcripts.messages",
  "transcripts.tool_calls",
];
const sessionInvalidationStatus = ["events.session_invalidations"];

const proofTables = {
  activity: {
    required: activityTables,
    extra: [...eventReplicaStatusSources, "events.graded_runs"],
  },
  experimentHistory: { required: experimentHistoryTables, extra: ["events.tool_call_days"] },
  pullsHistory: {
    required: [],
    extra: [
      "events.github_deliveries",
      "events.ci_runs",
      "events.ci_jobs",
      "events.issue_timeline_rows",
      "events.project_visibility",
      "events.project_visibility_ranked",
    ],
  },
  skillReads: { required: sessionTranscriptTables, extra: sessionInvalidationStatus },
  skillOffers: {
    required: sessionTranscriptTables,
    extra: [...sessionInvalidationStatus, "transcripts.system_prompts"],
  },
  timelineTranscript: {
    required: ["transcripts.load_starts", ...sessionTranscriptTables],
    extra: sessionInvalidationStatus,
  },
};
type ReplicaProof = keyof typeof proofTables;

/** Distinguishes a generation checked for value parts from one checked only for identity rows. */
export const replicaProofStampPrefix = "value-parts-v1:";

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
const queue = status.extend({
  queue_size: counter,
  parts_to_check: counter,
  lost_part_count: counter,
});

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

type ReplicaScope = {
  proof: ReplicaProof;
  checking?: true;
  backend?: string;
  failure?: ReplicaCutError;
  unavailable?: readonly string[];
};
const scope = new AsyncLocalStorage<ReplicaScope>();

/** Keeps the backend that passed the lag checks with this refresh, including surface reads. */
export function withReplicaScope<Args extends unknown[], Result>(
  refresh: (...args: Args) => Promise<Result>,
  proof: ReplicaProof = "activity"
) {
  return (...args: Args) => scope.run({ proof }, () => refresh(...args));
}

/** Lists the sources whose replica status could not be read in both preflight statements. */
export function unavailableReplicaStatus() {
  return scope.getStore()?.unavailable ?? [];
}

/** Coverage notices for a read whose replica status could not be verified. */
export function replicaStatusCoverage(): Coverage[] {
  return unavailableReplicaStatus().map((source) => ({
    source,
    host: null,
    through: null,
    state: "unknown",
    detail: replicaStatusUnavailable,
  }));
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
  const { required, extra } = proofTables[current.proof];
  const tables = [...required, ...extra];
  const requiredTables = new Set<string>(required);
  const tableFilter = `FROM system.replicas WHERE (database, table) IN (${tables
    .map((name) => {
      const [database, table] = name.split(".");
      return `('${database}', '${table}')`;
    })
    .join(", ")})`;
  const logSql = `SELECT database, table, is_readonly, is_session_expired, log_pointer,
    log_max_index ${tableFilter}`;
  const queueSql = `SELECT database, table, is_readonly, is_session_expired,
    queue_size, parts_to_check, lost_part_count ${tableFilter}`;
  const unavailable = new Set(current.unavailable);
  const missingRequired = new Set<string>();
  const check = async <Row extends z.output<typeof status>>(
    sql: string,
    schema: z.ZodType<Row>,
    verdict: (row: Row) => "ready" | "unknown" | "lagging"
  ) => {
    const missing = new Set(tables);
    for await (const row of read(sql, {}, (raw) => schema.parse(raw), signal)) {
      const table = `${row.database}.${row.table}`;
      if (!missing.delete(table))
        throw new ReplicaCutError("unexpected table in replication status");
      if (row.is_readonly !== 0n) throw new ReplicaCutError(`${table} is read-only`);
      if (row.is_session_expired !== 0n)
        throw new ReplicaCutError(`${table} lost its Keeper session`);
      const state = verdict(row);
      if (state === "lagging") throw new ReplicaCutError(`replication is behind for ${table}`);
      if (state === "unknown") unavailable.add(table);
    }
    for (const table of missing) {
      if (requiredTables.has(table)) missingRequired.add(table);
      else unavailable.add(table);
    }
  };
  try {
    await check(logSql, log, (row) => {
      if (row.log_pointer > row.log_max_index) return "ready";
      return row.log_pointer === 0n && row.log_max_index === 0n ? "unknown" : "lagging";
    });
    await check(queueSql, queue, (row) =>
      row.queue_size === 0n && row.parts_to_check === 0n && row.lost_part_count === 0n
        ? "ready"
        : "lagging"
    );
    if (missingRequired.size > 0)
      throw new ReplicaCutError(`no replication status for ${[...missingRequired].join(", ")}`);
    if (current.backend === undefined) throw new ReplicaCutError("missing backend identity");
    current.unavailable = [...unavailable];
  } catch (cause) {
    signal.throwIfAborted();
    if (cause instanceof ReplicaCutError) throw cause;
    throw new ReplicaCutError("replication status is unreadable", { cause });
  }
}
