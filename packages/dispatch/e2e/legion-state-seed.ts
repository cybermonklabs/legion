import { sql } from "./psql";
import { sqlLiteral } from "./seed";

const NOTHING_ANSWERS = "http://127.0.0.1:9";

const READ_AHEAD = "interval '1 hour'";

export interface LegionAdmissionSeed {
  readonly waiting?: readonly string[];
  readonly blocked?: readonly { readonly issue: string; readonly blockedBy: readonly string[] }[];
}

export interface LegionStateSeed {
  readonly configured?: boolean;
  readonly phase: string | null;
  readonly slot?: number | null;
  readonly waitingOn?: Readonly<Record<string, unknown>> | null;
  readonly claims?: Readonly<Record<string, string>>;
  readonly inTurn?: Readonly<Record<string, boolean>>;
  readonly admission?: LegionAdmissionSeed | null;
  readonly read?: { readonly ok: true } | { readonly ok: false; readonly error: string };
}

export async function seedLegionState(key: string, legion: LegionStateSeed): Promise<void> {
  const project = key.slice(0, key.indexOf("-"));
  if (legion.configured !== false) {
    await sql(
      `INSERT INTO legion_settings (project, state_url, created_by, updated_at)
         VALUES (${sqlLiteral(project)}, ${sqlLiteral(NOTHING_ANSWERS)}, '{"kind":"user","id":"alice"}', now())
         ON CONFLICT (project) DO NOTHING`
    );
  }
  const issueFields: (readonly [string, unknown])[] = [
    ["phase", legion.phase],
    ["slot", legion.slot ?? null],
    ["waiting_on", legion.waitingOn ?? null],
    ...Object.entries(legion.claims ?? {}).map(
      ([role, state]) => [`claim.${role}`, state] as const
    ),
    ...Object.entries(legion.inTurn ?? {}).map(
      ([role, inTurn]) => [`in_turn.${role}`, inTurn] as const
    ),
  ];
  const found = [
    ...issueFields.map(([field, value]) => [key, field, value] as const),
    ["", "admission", legion.admission ?? null] as const,
  ]
    .map(
      ([issue, field, value]) =>
        `(${sqlLiteral(issue)}, ${sqlLiteral(field)}, ${sqlLiteral(JSON.stringify(value))}::jsonb)`
    )
    .join(", ");
  const read = legion.read ?? { ok: true };
  const projectLiteral = sqlLiteral(project);
  await sql(
    `WITH found (issue_key, field, value) AS (VALUES ${found}),
     newest AS (
       SELECT issue_key, field, value FROM legion_current
        WHERE project = ${projectLiteral}
          AND (issue_key = ${sqlLiteral(key)} OR (issue_key = '' AND field = 'admission'))
     ), written AS (
       INSERT INTO legion_observations (project, issue_key, field, value, observed_at)
       SELECT ${projectLiteral}, coalesce(found.issue_key, newest.issue_key),
              coalesce(found.field, newest.field), coalesce(found.value, 'null'::jsonb), now()
         FROM found
         FULL JOIN newest ON newest.issue_key = found.issue_key AND newest.field = found.field
        WHERE coalesce(newest.value, 'null'::jsonb) IS DISTINCT FROM coalesce(found.value, 'null'::jsonb)
       RETURNING project, issue_key, field, value, observed_at
     ), projected AS (
       INSERT INTO legion_current AS kept (project, issue_key, field, value, observed_at, changed_at)
       SELECT project, issue_key, field, value, observed_at, observed_at FROM written
       ON CONFLICT (project, issue_key, field) DO UPDATE
         SET value = excluded.value, observed_at = excluded.observed_at, changed_at = excluded.changed_at
       WHERE excluded.observed_at > kept.observed_at
     ), recorded AS (
       INSERT INTO legion_reads (project, read_at, ok, error, bytes)
       VALUES (${projectLiteral}, now() + ${READ_AHEAD}, ${read.ok}, ${
         read.ok ? "NULL" : sqlLiteral(read.error)
       }, ${Buffer.byteLength(JSON.stringify(legion))})
       RETURNING id
     )
     SELECT pg_notify('dispatch_legion_state', id::text) FROM recorded`
  );
}
