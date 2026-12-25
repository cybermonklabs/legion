import type { Database } from "bun:sqlite";
import { belongingPeriods, hasSessionSpans } from "../../model/session-spans";
import { type Bindings, experimentScopeSql, type SelectionRead } from "../../selection";

/**
 * The sessions that belong to the selection during its window, as rows of `(host, session_id)`:
 * the members of the selected experiments, or the sessions linked to the selected issues for the
 * periods they belong to them.
 */
export function selectionMembers(read: SelectionRead): { sql: string; bindings: Bindings } {
  const { scope } = read.receipt;
  if (scope.kind === "experiments") {
    const { members, bindings } = experimentScopeSql(scope, read.from, read.to);
    return {
      sql: `WITH ${members} SELECT host, session_id FROM scoped_experiment_members`,
      bindings: { ...read.bindings, ...bindings },
    };
  }
  return {
    sql: `WITH ${read.scoped} SELECT host, session_id FROM (${belongingPeriods(
      "SELECT * FROM memberships WHERE issue_key IN (SELECT issue_key FROM scoped)",
      "issue"
    )}) WHERE from_at < $to AND to_at > $from`,
    bindings: read.bindings,
  };
}

/**
 * The selection's issue count and session count. The session count is null when the read model's
 * session spans do not describe this generation, since a count from them would read as no work.
 */
export function readActivitySummary(db: Database, read: SelectionRead) {
  const issues = db
    .query<{ count: number }, Bindings>(`WITH ${read.scoped} SELECT count(*) AS count FROM scoped`)
    .get(read.bindings);
  const members = selectionMembers(read);
  const sessions = hasSessionSpans(db, read.receipt.generation)
    ? (db
        .query<{ count: number }, Bindings>(
          `SELECT count(*) AS count FROM (SELECT DISTINCT host, session_id FROM (${members.sql}))`
        )
        .get(members.bindings)?.count ?? 0)
    : null;
  return {
    summary: { issues: issues?.count ?? 0, linkedSessions: sessions },
    members,
  };
}
