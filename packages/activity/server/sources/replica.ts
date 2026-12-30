import { AsyncLocalStorage } from "node:async_hooks";
import { z } from "zod";
import {
  type Coverage,
  eventReplicaStatusSources,
  replicaStatusUnavailable,
  sessionReplicaProofTables,
} from "../../shared/contract";
import type { StoreReader } from "./store";
import { StoreResponseError, storeVisibilityMarginMs } from "./store-contract";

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
const proofTables = {
  activity: {
    required: activityTables,
    extra: [...eventReplicaStatusSources, "events.graded_runs"],
  },
  experimentHistory: { required: experimentHistoryTables, extra: [] },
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
  ...sessionReplicaProofTables,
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
  absolute_delay: counter.optional(),
});
const visibility = ["events.project_visibility", "events.project_visibility_ranked"];
const projectionSources = {
  dispatch: ["events.dispatch_events", "events.issue_facts", ...visibility],
  github_ci: [
    "events.github_deliveries",
    "events.ci_runs",
    "events.ci_jobs",
    "events.ci_markers",
    ...visibility,
  ],
  issue_timeline: ["events.issue_timeline_rows", ...visibility],
  experiment_tool_days: ["events.tool_call_days"],
  session_changes: ["events.session_invalidations"],
};
const projectionFields = Object.keys(projectionSources) as (keyof typeof projectionSources)[];
const pullsProjectionFields = ["github_ci", "issue_timeline"] as const;
const projectedTables = new Set(Object.values(projectionSources).flat());
const toolCutField = "experiment_tool_days_at_cut";
const projection = z.record(z.string(), z.unknown());
const verdict = z.enum(["ready", "lagging", "unknown"]);

export const replicaRefreshFailure =
  "The transcript store did not prove a replica at the cut, so the activity data refresh failed.";

export class ReplicaCutError extends Error {
  readonly retryable: boolean;

  constructor(
    readonly reason: string,
    options?: ErrorOptions & { retryable?: boolean }
  ) {
    super(replicaRefreshFailure, options);
    this.name = "ReplicaCutError";
    this.retryable = options?.retryable === true;
  }
}

type ReplicaScope = {
  proof: ReplicaProof;
  checking?: true;
  backend?: string;
  completedChecks?: number;
  failure?: ReplicaCutError;
  unavailable?: readonly string[];
  proved?: ReadonlySet<string>;
};
const scope = new AsyncLocalStorage<ReplicaScope>();

/** Keeps the backend that passed the lag checks with this refresh, including surface reads. */
export function withReplicaScope<Args extends unknown[], Result>(
  refresh: (...args: Args) => Promise<Result>,
  proof: ReplicaProof = "activity"
) {
  return (...args: Args) => scope.run({ proof }, () => refresh(...args));
}

export async function proveCheckinReplica(
  prove: StoreReader["proveReplica"],
  signal: AbortSignal
): Promise<string> {
  const current = scope.getStore();
  if (current === undefined || prove === undefined)
    throw new ReplicaCutError("missing backend proof for Check-in Dispatch");
  const completed = current.completedChecks;
  await prove(signal);
  requireReplicaScope();
  if (current.completedChecks === completed || current.backend === undefined)
    throw new ReplicaCutError("missing backend proof for Check-in Dispatch");
  return current.backend;
}

export async function checkPinnedPullsReplica(
  prove: NonNullable<StoreReader["proveReplica"]>,
  signal: AbortSignal
): Promise<ReadonlySet<string>> {
  const backend = scope.getStore()?.backend;
  if (backend === undefined) return new Set();
  const check: ReplicaScope = { proof: "pullsHistory", backend };
  await scope.run(check, () => prove(signal));
  return check.proved ?? new Set();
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
  bindReplicaBackend(current, response.headers.get("X-ClickHouse-Server-Display-Name"));
}

function bindReplicaBackend(current: ReplicaScope, backend: string | null | undefined) {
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

async function projectedStatus(read: StoreReader, signal: AbortSignal, includeToolCut: boolean) {
  const current = scope.getStore();
  if (current === undefined) throw new ReplicaCutError("missing refresh scope");
  current.checking = true;
  const fields = includeToolCut ? [...projectionFields, toolCutField] : projectionFields;
  try {
    const rows = await Array.fromAsync(
      read(
        `SELECT ${fields.join(", ")} FROM events.activity_replica_status_v1`,
        {},
        (row) => row,
        signal
      )
    );
    const row = rows.length === 1 ? projection.safeParse(rows[0]).data : undefined;
    if (row === undefined && current.proof === "pullsHistory")
      throw new ReplicaCutError("replica status is unavailable for Pulls history");
    return row;
  } catch (cause) {
    signal.throwIfAborted();
    if (cause instanceof ReplicaCutError) throw cause;
    const missingView =
      cause instanceof Error && "clickHouseCode" in cause && cause.clickHouseCode === 60;
    if (current.proof === "pullsHistory") {
      if (!missingView)
        throw new ReplicaCutError("replica status is unavailable for Pulls history", { cause });
      if (current.backend === undefined) throw new ReplicaCutError("missing backend identity");
      const backend = "replicaBackend" in cause ? cause.replicaBackend : undefined;
      bindReplicaBackend(current, typeof backend === "string" ? backend : undefined);
    }
  }
  return undefined;
}

export async function proveExperimentToolReplica(
  read: StoreReader,
  signal: AbortSignal,
  savedCut = false
) {
  const row = await projectedStatus(read, signal, true);
  const tools = verdict.safeParse(row?.[toolCutField]).data;
  if (tools === "lagging" && !savedCut)
    throw new ReplicaCutError(`replication is behind for ${toolCutField}`);
  if (tools === undefined || tools === "unknown" || (savedCut && row?.session_changes !== "ready"))
    throw new ReplicaCutError("replica status is unavailable for the Experiment tool observation");
  const current = scope.getStore();
  if (current?.proof === "experimentHistory" && row?.experiment_tool_days !== "ready")
    current.unavailable = [...new Set([...(current.unavailable ?? []), "events.tool_call_days"])];
}

/** Checks replication before the backend supplies transcript data for the refresh. */
export async function proveReplica(read: StoreReader, signal: AbortSignal) {
  const current = scope.getStore();
  if (current === undefined) throw new ReplicaCutError("missing refresh scope");
  current.checking = true;
  const { required, extra } = proofTables[current.proof];
  const directExtra =
    current.proof === "activity" ? extra.filter((name) => !projectedTables.has(name)) : extra;
  const tables = [...required, ...directExtra];
  const requiredTables = new Set<string>(required);
  const tableFilter = `FROM system.replicas WHERE (database, table) IN (${tables
    .map((name) => {
      const [database, table] = name.split(".");
      return `('${database}', '${table}')`;
    })
    .join(", ")})`;
  const logSql = `SELECT database, table, is_readonly, is_session_expired, log_pointer,
    log_max_index ${tableFilter}`;
  const queueColumns = `database, table, is_readonly, is_session_expired,
    queue_size, parts_to_check, lost_part_count`;
  const unavailable = new Set(current.unavailable);
  const checked = current.proof === "pullsHistory" ? new Set(tables) : undefined;
  const missingRequired = new Set<string>();
  let laggingTable: string | undefined;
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
      if (state === "lagging") laggingTable ??= table;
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
    const checkQueue = (columns: string) =>
      check(`SELECT ${columns} ${tableFilter}`, queue, (row) => {
        if (row.lost_part_count !== 0n)
          throw new ReplicaCutError(`${row.database}.${row.table} has reported lost parts`);
        return row.queue_size === 0n &&
          row.parts_to_check === 0n &&
          (row.absolute_delay === undefined ||
            row.absolute_delay * 1000n <= BigInt(storeVisibilityMarginMs))
          ? "ready"
          : "lagging";
      });
    try {
      await checkQueue(`${queueColumns}, absolute_delay`);
    } catch (cause) {
      if (
        !(cause instanceof StoreResponseError) ||
        (cause.status !== 403 && cause.clickHouseCode !== 47 && cause.clickHouseCode !== 497)
      )
        throw cause;
      bindReplicaBackend(current, cause.replicaBackend);
      await checkQueue(queueColumns);
    }
    if (missingRequired.size > 0)
      throw new ReplicaCutError(`no replication status for ${[...missingRequired].join(", ")}`);
    if (current.proof === "pullsHistory" || current.proof === "activity") {
      const row = await projectedStatus(read, signal, false);
      const fields = current.proof === "pullsHistory" ? pullsProjectionFields : projectionFields;
      for (const field of fields) {
        if (row === undefined && current.proof === "pullsHistory") break;
        const state = verdict.safeParse(row?.[field]).data;
        if (state === "lagging") throw new ReplicaCutError(`replication is behind for ${field}`);
        for (const source of projectionSources[field]) {
          if (state === "ready") checked?.add(source);
          else unavailable.add(source);
        }
      }
    }
    if (current.backend === undefined) throw new ReplicaCutError("missing backend identity");
    // Check the queue even if a log is behind: it can report persistent part loss.
    if (laggingTable !== undefined)
      throw new ReplicaCutError(`replication is behind for ${laggingTable}`, { retryable: true });
    current.unavailable = [...unavailable];
    if (checked)
      current.proved = new Set([...checked].filter((source) => !unavailable.has(source)));
    current.completedChecks = (current.completedChecks ?? 0) + 1;
  } catch (cause) {
    signal.throwIfAborted();
    if (cause instanceof ReplicaCutError) throw cause;
    throw new ReplicaCutError("replication status is unreadable", { cause });
  }
}
