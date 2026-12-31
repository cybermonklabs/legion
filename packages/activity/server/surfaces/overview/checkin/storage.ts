import { z } from "zod";
import { issueKeySchema } from "../../../../shared/contract";
import type { Migration, RefreshStep } from "../../../model";
import { type StoreReader, visibleSince } from "../../../sources/store";
import { keepsRecordedVisibility, recordVisibleProjects } from "../../../sources/visibility";

const low = "fromUnixTimestamp64Milli({lower:Int64}, 'UTC')";
const high = "fromUnixTimestamp64Milli({observedAt:Int64}, 'UTC')";
const issueEvidenceLow = "fromUnixTimestamp64Milli({issueEvidenceLower:Int64}, 'UTC')";
export const issueEventKinds = "'issue.created','issue.updated','issue.closed','issue.reopened'";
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
  changed: z.string().optional(),
  resolvedPriority: z.string().optional(),
  transaction_id: z.string().nullish(),
  withheld: z.array(z.string()).nullish(),
});
export type DispatchReceipt = z.output<typeof dispatchReceipt>;

/** The longest span of comment and document issue times one store read covers. */
export const windowSliceMs = 86_400_000;
const dispatchColumnsPerRow = 23;
export const dispatchRowsPerStatement = Math.floor(32_766 / dispatchColumnsPerRow);
const issueEvent = `type IN (${issueEventKinds})`;
const historyKinds = `type IN (${issueEventKinds},'issue.claimed','issue.released',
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
  if(startsWith(type, 'comment.'), JSONExtractString(payload, 'ask_id'), '') AS askId,
  if(${issueEvent}, JSONExtractRaw(payload, 'changed'), '') AS changed,
  if(${issueEvent}, JSONExtractRaw(payload, 'resolved_priority'), '') AS resolvedPriority`;
const optionalDispatchColumns = "COLUMNS('^(withheld|transaction_id)$')";
const received = `written_at >= ${low} AND written_at < ${high} AND issue_key != ''`;
export const checkinHistorySql = `SELECT ${dispatchColumns}, ${optionalDispatchColumns}
  FROM events.dispatch_events_public
  WHERE written_at >= ${issueEvidenceLow} AND written_at < ${high} AND issue_key != ''
    AND (${historyKinds}) AND (written_at >= ${low} OR ${issueEvent})`;
export const checkinWindowSql = `SELECT ${dispatchColumns}, ${optionalDispatchColumns} FROM events.dispatch_events_public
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
    sql: `
      ALTER TABLE checkin_dispatch ADD COLUMN changed_fields TEXT;
      ALTER TABLE checkin_dispatch ADD COLUMN status_intent INTEGER;
      ALTER TABLE checkin_dispatch ADD COLUMN transaction_id TEXT;
      ALTER TABLE checkin_dispatch ADD COLUMN resolved_priority INTEGER;
      ALTER TABLE checkin_dispatch ADD COLUMN issue_evidence_at INTEGER;
      ALTER TABLE checkin_publication ADD COLUMN issue_evidence INTEGER NOT NULL DEFAULT 0;
      CREATE INDEX checkin_dispatch_issue_events ON checkin_dispatch(issue_key, at, seq)
        WHERE kind IN (${issueEventKinds});
      CREATE INDEX checkin_dispatch_issue_events_at ON checkin_dispatch(at, seq)
        WHERE kind IN (${issueEventKinds});
    `,
  },
];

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

function changedFields(raw: string | undefined): string[] | null {
  if (!raw) return null;
  const fields = z.array(z.string().min(1)).safeParse(JSON.parse(raw));
  return fields.success ? [...new Set(fields.data)].sort() : null;
}

function sourcePriority(raw: string | undefined): number | null {
  if (!raw || raw === "null") return null;
  const value = Number(raw);
  return Number.isSafeInteger(value) && value >= 0 ? value : null;
}

function dispatchRow(raw: unknown) {
  const row = dispatchReceipt.parse(raw);
  const owned = /^(?:comment|ask|artifact)\./.test(row.kind);
  const issue = /^issue\.(?:created|updated|closed|reopened)$/.test(row.kind);
  const mask = new Set(row.withheld);
  const fields = issue && !mask.has("payload.changed") ? changedFields(row.changed) : null;
  const statusIntent =
    !issue || mask.has("payload.changed")
      ? null
      : fields !== null
        ? Number(fields.includes("status"))
        : row.kind === "issue.closed" || row.kind === "issue.reopened"
          ? 1
          : null;
  const actor = mask.has("actor") || !row.actorKind ? null : row.actor || null;
  const state = mask.has(issue ? "payload.status" : "payload.state") ? null : row.state || null;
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
    actor,
    row.actorKind,
    owned && row.object ? row.object : null,
    text,
    state,
    repo.success ? repo.data : null,
    row.number || null,
    key.success ? key.data : null,
    row.commit || null,
    sourceTime(row.nativeAt),
    requests.length ? JSON.stringify(requests) : null,
    Number(commentBody && summaryHeading.test(text)),
    row.askId || null,
    fields === null ? null : JSON.stringify(fields),
    statusIntent,
    issue && row.transaction_id ? row.transaction_id : null,
    issue && !mask.has("payload.resolved_priority") ? sourcePriority(row.resolvedPriority) : null,
    issue ? row.observedAt : null,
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
      async prepare(cut, signal, { db, last, generation: core }) {
        const observedAt = cut.observedAt ?? cut.to;
        const visible = core.visibleProjects?.() ?? null;
        const retained = db
          .query<{ retained_from: number; visible: string | null; issue_evidence: number }, []>(
            "SELECT retained_from, visible, issue_evidence FROM checkin_publication"
          )
          .get();
        const since =
          last?.observedAt != null &&
          retained !== null &&
          retained.retained_from <= cut.from &&
          keepsRecordedVisibility(retained.visible, visible)
            ? last.observedAt
            : null;
        const incremental = since !== null;
        const lower = since === null ? 0 : visibleSince(since);
        const issueEvidenceLower = retained?.issue_evidence === 1 ? lower : 0;
        const dispatch: ReturnType<typeof dispatchRow>[] = [];
        for await (const row of store(
          checkinHistorySql,
          { lower, observedAt, issueEvidenceLower },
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
          const tuple = `(${Array(dispatchColumnsPerRow).fill("?").join(",")})`;
          const evidence = [
            "actor",
            "actor_kind",
            "state",
            "changed_fields",
            "status_intent",
            "transaction_id",
            "resolved_priority",
          ];
          const replaceEvidence = `excluded.issue_evidence_at IS NOT NULL AND
            (checkin_dispatch.issue_evidence_at IS NULL OR
              (excluded.issue_evidence_at >= checkin_dispatch.issue_evidence_at AND
                (${evidence.map((field) => `excluded.${field} IS NOT checkin_dispatch.${field}`).join(" OR ")})))`;
          const updateEvidence = [...evidence, "issue_evidence_at"]
            .map(
              (field) => `${field} = CASE WHEN ${replaceEvidence}
              THEN excluded.${field} ELSE checkin_dispatch.${field} END`
            )
            .join(", ");
          const insert = (count: number) =>
            `INSERT INTO checkin_dispatch (seq, issue_key, kind, at, observed, actor, actor_kind,
            object_id, text, state, repo, number, credit, revision, native_at, requests, summary, ask_id,
            changed_fields, status_intent, transaction_id, resolved_priority, issue_evidence_at)
          VALUES ${Array(count).fill(tuple).join(",")}
          ON CONFLICT(seq) DO UPDATE SET observed = min(excluded.observed, checkin_dispatch.observed),
            ${updateEvidence}
          WHERE excluded.observed < checkin_dispatch.observed OR (${replaceEvidence})`;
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
          db.run("DELETE FROM checkin_publication");
          db.run(
            "INSERT INTO checkin_publication (generation, observed, retained_from, visible, issue_evidence) VALUES (?,?,?,?,1)",
            [generation, observedAt, cut.from, recordVisibleProjects(visible)]
          );
          return undefined;
        };
      },
    },
  ];
}
