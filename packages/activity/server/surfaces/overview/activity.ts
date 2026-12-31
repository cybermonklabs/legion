import type { Database } from "bun:sqlite";
import { type Withheld, withheldReason } from "../../../shared/contract";
import { withheldSessionSql } from "../../model/issue-timeline";
import { belongingPeriods } from "../../model/session-spans";
import { type Bindings, experimentScopeSql, type SelectionRead } from "../../selection";
import { issuesAtCut, type OverviewSources, tablesObserved } from "./claims";
import type { Claims } from "./figures";

/**
 * The sessions that belong to the selection during its window, as rows of `(host, session_id)`:
 * the members of the selected experiments, or the sessions linked to the selected issues for the
 * periods they belong to them. Throws `StaleSessionSpansError` when the session spans do not
 * describe the selection's generation.
 */
export function selectionMembers(
  db: Database,
  read: SelectionRead
): { sql: string; bindings: Bindings } {
  const { scope, generation } = read.receipt;
  if (scope.kind === "experiments") {
    const { members, bindings } = experimentScopeSql(db, generation, scope, read.from, read.to);
    return {
      sql: `WITH ${members} SELECT host, session_id FROM scoped_experiment_members`,
      bindings: { ...read.bindings, ...bindings },
    };
  }
  return {
    sql: `WITH ${read.scoped} SELECT host, session_id FROM (${belongingPeriods(
      db,
      generation,
      "SELECT * FROM memberships WHERE issue_key IN (SELECT issue_key FROM scoped)",
      "issue"
    )}) WHERE from_at < $to AND to_at > $from`,
    bindings: read.bindings,
  };
}

/**
 * The selection's issue count, from the issues at the cut, and its session count, with how many
 * of those sessions a recorded hold withholds. The session count runs only when its claim is not
 * unknown, and is null otherwise.
 */
export function readActivitySummary(
  db: Database,
  read: SelectionRead,
  { sources, claims, observedAt }: { sources: OverviewSources; claims: Claims; observedAt: number }
): { issues: number; linkedSessions: number | null; withheldSessions?: Withheld } {
  const issues = db
    .query<{ count: number }, Bindings>(
      `${issuesAtCut(read, sources.overview.state !== "missing")} SELECT count(*) AS count FROM work`
    )
    .get({ ...read.bindings, observedAt: tablesObserved(sources, observedAt) });
  const sessions = (() => {
    if (claims.sessions.state === "unknown") return null;
    const members = selectionMembers(db, read);
    const withheld = withheldSessionSql(db, "m.host", "m.session_id");
    return (
      db
        .query<{ count: number; withheld: number }, Bindings>(
          `SELECT count(*) AS count, count(*) FILTER (WHERE ${withheld}) AS withheld
           FROM (SELECT DISTINCT host, session_id FROM (${members.sql})) m`
        )
        .get(members.bindings) ?? { count: 0, withheld: 0 }
    );
  })();
  return {
    issues: issues?.count ?? 0,
    linkedSessions: sessions?.count ?? null,
    ...(sessions && sessions.withheld > 0
      ? { withheldSessions: { count: sessions.withheld, reason: withheldReason } }
      : {}),
  };
}
