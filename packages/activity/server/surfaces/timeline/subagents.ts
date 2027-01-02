import type { Database } from "bun:sqlite";
import { z } from "zod";
import type { Subagents } from "../../../shared/timeline";
import type { RouteContext } from "../../http";
import { identifier, param } from "../../pages";
import { iso, staleGeneration, withSelection } from "../../selection";
import { ReplicaCutError, replicaStatusCoverage, withReplicaScope } from "../../sources/replica";
import {
  isRecoveryReadFailure,
  operatorCause,
  type StoreReader,
  StoreResponseError,
} from "../../sources/store";
import type { SurfaceDependencies } from "../../surface-modules";
import { TimelineRead } from "./read";
import { transcriptChildEvidence, transcriptChildrenLoading } from "./skills";

const onHost = "host = {host:String}";

export const subagentBucketsQuery = `WITH ${transcriptChildEvidence(["parent_session", "started_at", "ended_at"])},
  child_spans AS (
    SELECT toUnixTimestamp64Milli(started_at) AS starts, toUnixTimestamp64Milli(ended_at) AS ends
    FROM child_evidence
    WHERE verified AND parent_session = {session:String} AND session_id != {session:String}
  ),
  window_spans AS (
    SELECT starts, ends FROM child_spans
    WHERE starts < {to:Int64} AND ends > {from:Int64} AND ends > starts
  )
SELECT toUInt32((SELECT count() FROM window_spans)) AS childCount,
  arrayMap(n -> toUInt32(n), (
    SELECT sumForEach(arrayMap(
      i -> toUInt32(starts < {from:Int64} + (i + 1) * {bucketMs:Int64}
        AND ends > {from:Int64} + i * {bucketMs:Int64}),
      range({buckets:UInt32})
    ))
    FROM window_spans
  )) AS bucketCounts,
  toUInt8((SELECT count() FROM child_spans
    WHERE (isNull(starts) OR isNull(ends))
      AND ifNull(starts < {to:Int64}, 1) AND ifNull(ends > {from:Int64}, 1)) > 0) AS undated,
  toUInt8((SELECT count() FROM child_evidence
    WHERE replaced AND session_id != {session:String}) > 0) AS replaced,
  toUInt8(${transcriptChildrenLoading}) AS loading,
  toUInt8((SELECT count() FROM transcripts.load_starts
    WHERE ${onHost} AND (host, batch) NOT IN (
      SELECT host, batch FROM transcripts.loads WHERE ${onHost}
    )) > 0) AS openLoad`;

const count = z.int().nonnegative();
const flag = z.union([z.literal(0), z.literal(1)]);
const bucketRow = z.object({
  childCount: count,
  bucketCounts: z.array(count),
  undated: flag,
  replaced: flag,
  loading: flag,
  openLoad: flag,
});

const storeSeconds = 3;
const couldNotCount = "Activity could not count this session's subagents.";
const rowDetails = {
  replaced: "Later records may have replaced committed child links.",
  loading: "Some child transcript batches did not commit before this generation.",
  openLoad: "Host load in progress.",
  undated:
    "A child session has no recorded start or end time, so its time in the window is unknown.",
} as const;

function hostDetail(db: Database, host: string, to: number): string | null {
  const row = db
    .query<{ complete_through: number | null; detail: string | null }, [string]>(
      "SELECT complete_through, detail FROM coverage WHERE source = 'transcripts' AND host = ?"
    )
    .get(host);
  const completeThrough = row?.complete_through ?? null;
  if (completeThrough === null)
    return row?.detail?.trim() || "The store has no complete transcript coverage for this host.";
  return completeThrough < to
    ? `Transcripts from ${host} are complete through ${iso(completeThrough)}. Later child links may still be loading.`
    : null;
}

function storeFailure(error: unknown, signal: AbortSignal): string | undefined {
  if (signal.aborted) return undefined;
  if (error instanceof ReplicaCutError) return `The replica check reported ${error.reason}.`;
  if (!(error instanceof StoreResponseError) && !isRecoveryReadFailure(error)) return undefined;
  console.error("Activity subagents store read failed", operatorCause(error));
  return error instanceof StoreResponseError && error.clickHouseCode === 159
    ? "The transcript store timed out reading them. Try again or narrow the time window."
    : "The transcript store could not finish reading them. Try again.";
}

export async function readSubagents(
  model: SurfaceDependencies["model"],
  store: StoreReader,
  context: RouteContext,
  { issue, host, session }: { issue: string; host: string; session: string }
): Promise<Subagents> {
  const { receipt, from, to, observedAt, bucketMs, unread } = withSelection(
    model,
    context.selection,
    (selection) => {
      const read = new TimelineRead(model, selection);
      read.checkIssue(issue);
      read.checkSession(issue, host, session);
      return {
        receipt: read.coverage({ issue, host, sessionId: session }),
        from: selection.from,
        to: selection.to,
        observedAt: selection.observedAt,
        bucketMs: read.bucketMs,
        unread: hostDetail(model.db, host, selection.to),
      };
    },
    param(context.url, "generation", identifier, true)
  );
  const unknown = (detail: string): Subagents => ({
    receipt,
    buckets: null,
    sessions: null,
    reason: `${couldNotCount} ${detail}`,
  });
  if (unread) return unknown(unread);
  const buckets = Math.ceil((to - from) / bucketMs);
  const { signal } = context;
  let result: { row: z.infer<typeof bucketRow> | undefined; coverage: typeof receipt.coverage };
  try {
    result = await withReplicaScope(async () => {
      await store.proveReplica?.(signal);
      const [row] = await Array.fromAsync(
        store(
          subagentBucketsQuery,
          { host, session, child: "", from, to, observedAt, bucketMs, buckets },
          bucketRow.parse,
          signal,
          storeSeconds
        )
      );
      await store.proveReplica?.(signal);
      return { row, coverage: replicaStatusCoverage() };
    }, "skillReads")();
  } catch (error) {
    const detail = storeFailure(error, signal);
    if (detail === undefined) throw error;
    if (model.current()?.id !== receipt.generation) throw staleGeneration();
    return unknown(detail);
  }
  if (model.current()?.id !== receipt.generation) throw staleGeneration();
  const { row, coverage } = result;
  if (!row) throw new Error("Missing subagent buckets");
  receipt.coverage.push(...coverage);
  const details = (["replaced", "loading", "openLoad", "undated"] as const).flatMap((key) =>
    row[key] === 1 ? [rowDetails[key]] : []
  );
  if (details.length) return unknown(details.join(" "));
  if (row.bucketCounts.length !== 0 && row.bucketCounts.length !== buckets)
    throw new Error("Unexpected subagent bucket count");
  return {
    receipt,
    buckets: row.bucketCounts.length ? row.bucketCounts : Array<number>(buckets).fill(0),
    sessions: row.childCount,
  };
}
