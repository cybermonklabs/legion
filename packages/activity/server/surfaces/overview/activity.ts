import type { Database } from "bun:sqlite";
import { belongingPeriods } from "../../model/session-spans";
import { type Bindings, experimentScopeSql, type SelectionRead } from "../../selection";
import { issueCountClaim, issuesAtCut, type OverviewSources, tablesObserved } from "./claims";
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
 * The selection's issue count and its recorded session count, each with its claim, when the
 * claim allows it. Both count records of the selection's issues, so a 0 no receipt proves is
 * unknown.
 */
export function readActivitySummary(
  db: Database,
  read: SelectionRead,
  { sources, claims, observedAt }: { sources: OverviewSources; claims: Claims; observedAt: number }
) {
  const recordedIssues =
    db
      .query<{ count: number }, Bindings>(
        `${issuesAtCut(read, sources.overview.state !== "missing")} SELECT count(*) AS count FROM work`
      )
      .get({ ...read.bindings, observedAt: tablesObserved(sources, observedAt) })?.count ?? 0;
  const issuesClaim = issueCountClaim(claims.issues, sources.issueGap, recordedIssues);
  const recordedSessions = sources.sessionCount?.recorded ?? null;
  const sessionsClaim = issueCountClaim(claims.sessions, sources.issueGap, recordedSessions ?? 0);
  return {
    activity: {
      issues: issuesClaim.state === "unknown" ? null : recordedIssues,
      linkedSessions: sessionsClaim.state === "unknown" ? null : recordedSessions,
    },
    issuesClaim,
    sessionsClaim,
  };
}
