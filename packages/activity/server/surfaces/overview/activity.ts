import type { Database } from "bun:sqlite";
import { belongingPeriods } from "../../model/session-spans";
import { type Bindings, experimentScopeSql, type SelectionRead } from "../../selection";
import { issuesAtCut, type OverviewSources, tablesObserved } from "./claims";
import type { Claims } from "./figures";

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
 * The selection's issue count, from the issues at the cut, and its session count. The session
 * count runs only when its claim is not unknown, and is null otherwise.
 */
export function readActivitySummary(
  db: Database,
  read: SelectionRead,
  { sources, claims, observedAt }: { sources: OverviewSources; claims: Claims; observedAt: number }
) {
  const issues = db
    .query<{ count: number }, Bindings>(
      `${issuesAtCut(read, sources.overview.state !== "missing")} SELECT count(*) AS count FROM work`
    )
    .get({ ...read.bindings, observedAt: tablesObserved(sources, observedAt) });
  const members = selectionMembers(read);
  const sessions =
    claims.sessions.state === "unknown"
      ? null
      : (db
          .query<{ count: number }, Bindings>(
            `SELECT count(*) AS count FROM (SELECT DISTINCT host, session_id FROM (${members.sql}))`
          )
          .get(members.bindings)?.count ?? 0);
  return { issues: issues?.count ?? 0, linkedSessions: sessions };
}
