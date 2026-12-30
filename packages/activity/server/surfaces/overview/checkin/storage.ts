import type { Database } from "bun:sqlite";
import { createHash } from "node:crypto";
import { z } from "zod";
import { issueKeySchema } from "../../../../shared/contract";
import type { Migration, RefreshStep } from "../../../model";
import { ReplicaCutError } from "../../../sources/replica";
import { type StoreReader, visibleSince } from "../../../sources/store";
import type { CheckinDispatchCut, CheckinDispatchProof } from "../../../sources/types";
import { keepsRecordedVisibility, recordVisibleProjects } from "../../../sources/visibility";

const low = "fromUnixTimestamp64Milli({lower:Int64}, 'UTC')";
const high = "fromUnixTimestamp64Milli({observedAt:Int64}, 'UTC')";
const creditKind = "issue.pull_request_attribution_changed";
const repository = z
  .string()
  .regex(/^[A-Za-z0-9][A-Za-z0-9-]*\/[A-Za-z0-9_.-]+$/)
  .refine((repo) => !repo.endsWith("/.") && !repo.endsWith("/.."));
const dispatchReceipt = z.object({
  id: z.string().regex(/^[1-9]\d*$/),
  issueKey: issueKeySchema,
  kind: z.string(),
  at: z.coerce.number().int(),
  observedAt: z.coerce.number().int(),
  actor: z.string(),
  actorKind: z.string(),
  object: z.string(),
  text: z.string(),
  version: z.coerce.number().int().nonnegative(),
  state: z.string(),
  repo: z.string(),
  number: z.coerce.number().int().nonnegative(),
  credit: z.string(),
  commit: z.string(),
  nativeAt: z.string(),
  askId: z.string(),
});

/** The longest span of comment and document issue times one store read covers. */
export const windowSliceMs = 86_400_000;
/**
 * The most rows one statement of the check-in's write inserts: a `checkin_dispatch` row binds 18
 * values, and SQLite's default limit is 32,766 bound values per statement.
 */
export const dispatchRowsPerStatement = Math.floor(32_766 / 18);
const historyKinds = `type IN ('issue.created','issue.updated','issue.closed','issue.claimed','issue.released',
  '${creditKind}','issue.deployed','deploy.recorded','ask.opened','ask.edited','ask.asked_of',
  'ask.answered','ask.handed_back','ask.resolved')`;
export const windowKinds = [
  "comment.created",
  "comment.edited",
  "comment.deleted",
  "artifact.created",
  "artifact.approved",
  "artifact.changes_requested",
] as const;
const dispatchColumns = `toString(event_id) AS id, issue_key AS issueKey, toString(type) AS kind,
  toUnixTimestamp64Milli(issued_at) AS at, toUnixTimestamp64Milli(written_at) AS observedAt,
  actor_id AS actor, toString(actor_kind) AS actorKind,
  multiIf(type = 'artifact.created', JSONExtractString(payload, 'artifact', 'slug'),
    startsWith(type, 'artifact.'), '',
    JSONExtractString(payload, 'id')) AS object,
  multiIf(startsWith(type, 'comment.'), JSONExtractString(payload, 'body'),
    startsWith(type, 'ask.'), JSONExtractString(payload, 'question'),
    type = 'artifact.created', JSONExtractString(payload, 'artifact', 'name'),
    startsWith(type, 'artifact.'), JSONExtractString(payload, 'name'),
    JSONExtractString(payload, 'title')) AS text,
  JSONExtractUInt(payload, 'version') AS version,
  multiIf(startsWith(type, 'ask.'), JSONExtractString(payload, 'state'),
    JSONExtractString(payload, 'status')) AS state,
  JSONExtractString(payload, 'repo') AS repo, JSONExtractUInt(payload, 'number') AS number,
  JSONExtractString(payload, 'to') AS credit, JSONExtractString(payload, 'commit') AS commit,
  if(JSONExtractString(payload, 'deployed_at') != '', JSONExtractString(payload, 'deployed_at'),
    JSONExtractString(payload, 'completed_at')) AS nativeAt,
  if(startsWith(type, 'comment.'), JSONExtractString(payload, 'ask_id'), '') AS askId`;
const received = `written_at >= ${low} AND written_at < ${high} AND issue_key != ''`;
export const checkinHistorySql = `SELECT ${dispatchColumns} FROM events.dispatch_events_public
  WHERE ${received} AND (${historyKinds})`;
export const checkinWindowSql = `SELECT ${dispatchColumns} FROM events.dispatch_events_public
  WHERE ${received} AND type IN (${windowKinds.map((kind) => `'${kind}'`).join(",")})
    AND issued_at >= fromUnixTimestamp64Milli({sliceFrom:Int64}, 'UTC')
    AND issued_at < fromUnixTimestamp64Milli({sliceTo:Int64}, 'UTC')`;

export const checkinMigrations: readonly Migration[] = [
  {
    id: "overview.checkin.001",
    sql: `
      CREATE TABLE checkin_dispatch (
        seq INTEGER PRIMARY KEY, issue_key TEXT NOT NULL, kind TEXT NOT NULL, at INTEGER NOT NULL,
        observed INTEGER NOT NULL, actor TEXT, actor_kind TEXT NOT NULL, object_id TEXT, text TEXT NOT NULL,
        state TEXT, repo TEXT, number INTEGER, credit TEXT, revision TEXT, native_at INTEGER,
        requests TEXT, summary INTEGER NOT NULL
      ) STRICT;
      CREATE INDEX checkin_dispatch_scope ON checkin_dispatch(issue_key, at, seq);
      CREATE INDEX checkin_dispatch_event_order ON checkin_dispatch(at, seq);
      CREATE INDEX checkin_dispatch_objects ON checkin_dispatch(issue_key, object_id, at DESC, seq DESC)
        WHERE object_id IS NOT NULL;
      CREATE INDEX checkin_dispatch_author ON checkin_dispatch(actor, at DESC, seq DESC)
        WHERE kind = 'comment.created' AND actor_kind = 'user';
      CREATE INDEX checkin_dispatch_status ON checkin_dispatch(issue_key, at DESC, seq DESC)
        WHERE state IS NOT NULL AND kind IN ('issue.created','issue.updated','issue.closed');
      CREATE INDEX checkin_dispatch_credits
        ON checkin_dispatch(repo COLLATE NOCASE, number, at DESC, seq DESC)
        WHERE kind = '${creditKind}';
      CREATE INDEX checkin_dispatch_summaries ON checkin_dispatch(issue_key, at DESC, seq DESC)
        WHERE summary = 1;
      CREATE INDEX checkin_dispatch_requests ON checkin_dispatch(issue_key, at, seq)
        WHERE requests IS NOT NULL;
      CREATE TABLE checkin_publication (
        generation TEXT PRIMARY KEY NOT NULL, observed INTEGER NOT NULL, retained_from INTEGER NOT NULL
      ) STRICT;
    `,
  },
  {
    id: "overview.checkin.002",
    sql: "ALTER TABLE checkin_dispatch ADD COLUMN ask_id TEXT;",
  },
  {
    id: "overview.checkin.003",
    sql: "ALTER TABLE checkin_publication ADD COLUMN visible TEXT;",
  },
  {
    id: "overview.checkin.004",
    sql: "ALTER TABLE checkin_publication ADD COLUMN dispatch_proof TEXT;",
  },
];

export function checkinDispatchCertified(
  db: Database,
  generation: string,
  { from, to, observedAt }: CheckinDispatchCut
): boolean {
  if (!db.query("SELECT 1 FROM schema_migrations WHERE id = 'overview.checkin.004'").get())
    return false;
  return (
    db
      .query(
        `SELECT 1 FROM checkin_publication
       WHERE generation = ? AND observed = ? AND retained_from <= ?
         AND json_extract(dispatch_proof, '$.observedAt') = observed
         AND json_extract(dispatch_proof, '$.from') = retained_from
         AND json_extract(dispatch_proof, '$.to') >= ?`
      )
      .get(generation, observedAt, from, to) !== null
  );
}

function verifyCheckinDispatchRows(db: Database, { inventory }: CheckinDispatchProof) {
  const hash = createHash("sha256");
  let count = 0;
  for (const { encoded } of db
    .query<{ encoded: string }, []>(
      `SELECT json_array(CAST(seq AS TEXT), issue_key, kind, at, observed, actor, actor_kind,
        object_id, text, state, repo, number, credit, revision, native_at, requests, summary, ask_id)
        AS encoded FROM checkin_dispatch ORDER BY seq`
    )
    .iterate()) {
    hash.update(encoded).update("\n");
    count++;
  }
  if (count !== inventory.count || hash.digest("hex") !== inventory.fingerprint)
    throw new ReplicaCutError(
      "the staged Check-in Dispatch records did not match the committed inventory"
    );
}

const summaryHeading = /^[\s#>*_]*status(?:\s+(?:at|as of)\b|\s+update\b|\s*[:—–-])/i;
const decisionHeading =
  /^(?:I need (?:\w+ )?decisions?|decisions? (?:requested|needed)|please decide)\b/i;
const choice = /^\s*(?:\d+[.)]|[-+*])\s+/;

function requestedDecisions(text: string): string[] {
  const requests: string[] = [];
  const lines = text.split(/\r?\n/);
  let fenced = false;
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i] ?? "";
    if (/^\s*(?:```|~~~)/.test(line)) fenced = !fenced;
    if (fenced || !decisionHeading.test(line.trim().replace(/^[#*\s]+/, ""))) continue;
    let next = i + 1;
    while (next < lines.length && lines[next]?.trim() === "") next++;
    const start = next;
    while (next < lines.length && choice.test(lines[next] ?? "")) {
      let end = next + 1;
      while (
        end < lines.length &&
        /^\s{2,}\S/.test(lines[end] ?? "") &&
        !choice.test(lines[end] ?? "")
      )
        end++;
      requests.push(lines.slice(next, end).join("\n"));
      next = end;
    }
    if (next !== start) i = next - 1;
    else if (line.includes(":")) {
      const inline = line
        .slice(line.indexOf(":") + 1)
        .replace(/^\*\*/, "")
        .trim();
      if (inline) requests.push(inline);
    } else if (line.trimEnd().endsWith("?")) requests.push(line);
  }
  return requests;
}

function sourceTime(value: string | undefined): number | null {
  const at = value ? Date.parse(value) : NaN;
  return Number.isSafeInteger(at) ? at : null;
}

function dispatchRow(raw: unknown) {
  const row = dispatchReceipt.parse(raw);
  const owned = /^(?:comment|ask|artifact)\./.test(row.kind);
  const commentBody = row.kind === "comment.created" || row.kind === "comment.edited";
  const text =
    row.kind.startsWith("artifact.") && row.version > 0 ? `${row.text} v${row.version}` : row.text;
  const requests =
    commentBody && /\b(?:I need|decisions? (?:requested|needed)|please decide)\b/i.test(text)
      ? requestedDecisions(text)
      : [];
  const key = issueKeySchema.safeParse(row.credit);
  const repo = repository.safeParse(row.repo);
  return [
    BigInt(row.id),
    row.issueKey,
    row.kind,
    row.at,
    row.observedAt,
    row.actor || null,
    row.actorKind,
    owned && row.object ? row.object : null,
    text,
    row.state || null,
    repo.success ? repo.data : null,
    row.number || null,
    key.success ? key.data : null,
    row.commit || null,
    sourceTime(row.nativeAt),
    requests.length ? JSON.stringify(requests) : null,
    Number(commentBody && summaryHeading.test(text)),
    row.askId || null,
  ] as const;
}

/**
 * Prepares the check-in's Dispatch records. Issue states, asks, credit and deployments are few, and
 * earlier states and asks decide what is open at the cut, so a refresh reads them for all recorded
 * time. It reads comments and documents only for the retained window, a day of issue times per
 * store read so that a full read stays inside the store's time limit. After a kept preparation
 * (`context.last`) whose retained window starts at or before this cut's, it reads only receipts
 * since that preparation was read, so a failed refresh loses nothing, unless the projects whose
 * Dispatch rows the store shows are not those it showed to that read (`keepsRecordedVisibility`): a
 * visibility change writes no row, so it reads all again. `checkin_publication` keeps
 * the retained window's start, which the check-in's early-checkpoint claims read.
 */
export function checkinRefresh(store: StoreReader): readonly RefreshStep[] {
  return [
    {
      surface: "overview",
      writesCheckinDispatch: true,
      async prepare(cut, signal, { db, last, generation: core }) {
        const observedAt = cut.observedAt ?? cut.to;
        const proof = core.checkinDispatchProof;
        const visible = core.visibleProjects?.() ?? null;
        const retained = db
          .query<
            {
              generation: string;
              observed: number;
              retained_from: number;
              visible: string | null;
              certified: 0 | 1;
            },
            []
          >(
            `SELECT generation, observed, retained_from, visible, dispatch_proof IS NOT NULL AS certified
             FROM checkin_publication`
          )
          .get();
        const since =
          last?.observedAt != null &&
          retained !== null &&
          retained.retained_from <= cut.from &&
          (proof === undefined ||
            (retained.certified === 1 &&
              retained.generation === last.generation &&
              retained.observed === last.observedAt)) &&
          keepsRecordedVisibility(retained.visible, visible)
            ? last.observedAt
            : null;
        const incremental = since !== null;
        const lower = since === null ? 0 : visibleSince(since);
        const dispatch: ReturnType<typeof dispatchRow>[] = [];
        for await (const row of store(
          checkinHistorySql,
          { lower, observedAt },
          dispatchRow,
          signal,
          30
        ))
          dispatch.push(row);
        const end = Math.max(cut.to, observedAt) + windowSliceMs;
        const slice = incremental ? end - cut.from : windowSliceMs;
        for (let sliceFrom = cut.from; sliceFrom < end; sliceFrom += slice) {
          const params = {
            lower,
            observedAt,
            sliceFrom,
            sliceTo: Math.min(sliceFrom + slice, end),
          };
          for await (const row of store(checkinWindowSql, params, dispatchRow, signal, 30))
            dispatch.push(row);
        }
        return (db, generation) => {
          if (!incremental) {
            db.run("DELETE FROM checkin_dispatch");
          } else {
            db.query(
              `DELETE FROM checkin_dispatch WHERE at < ? AND kind IN (${windowKinds.map(() => "?").join(",")})`
            ).run(cut.from, ...windowKinds);
          }
          const tuple = `(${Array(18).fill("?").join(",")})`;
          const insert = (count: number) =>
            `INSERT INTO checkin_dispatch (seq, issue_key, kind, at, observed, actor, actor_kind,
            object_id, text, state, repo, number, credit, revision, native_at, requests, summary, ask_id)
          VALUES ${Array(count).fill(tuple).join(",")}
          ON CONFLICT(seq) DO UPDATE SET observed=excluded.observed WHERE excluded.observed < checkin_dispatch.observed`;
          const bySeq = dispatch.toSorted(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0));
          const whole =
            bySeq.length >= dispatchRowsPerStatement
              ? db.query(insert(dispatchRowsPerStatement))
              : null;
          for (let start = 0; start < bySeq.length; start += dispatchRowsPerStatement) {
            const part = bySeq.slice(start, start + dispatchRowsPerStatement);
            if (whole && part.length === dispatchRowsPerStatement) whole.run(...part.flat());
            else {
              const rest = db.prepare(insert(part.length));
              rest.run(...part.flat());
              rest.finalize();
            }
          }
          if (proof) verifyCheckinDispatchRows(db, proof);
          db.run("DELETE FROM checkin_publication");
          db.run(
            `INSERT INTO checkin_publication (generation, observed, retained_from, visible, dispatch_proof)
             VALUES (?,?,?,?,?)`,
            [
              generation,
              observedAt,
              cut.from,
              recordVisibleProjects(visible),
              proof ? JSON.stringify(proof) : null,
            ]
          );
          return undefined;
        };
      },
    },
  ];
}
