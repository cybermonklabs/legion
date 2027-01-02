import type { Database } from "bun:sqlite";
import { issueKeyPattern, issueKeyTokenSeparator } from "../../../../shared/contract";
import { type Bindings, iso, type SelectionRead, scopeFilter } from "../../../selection";
import { snapshotsAt } from "../../pulls/schema";
import type { PullTitleMentions } from "./mentions-contract";
import { creditAtMerge } from "./pulls";

type SavedMerge = {
  repo: string;
  number: number;
  title: string;
  merged: number;
};

/** Title mentions in the selected issue tree, using the title and credit visible at the read cut. */
export function readPullTitleMentions(
  db: Database,
  read: SelectionRead,
  { since, observedAt, reason }: { since: number; observedAt: number | null; reason: string | null }
): PullTitleMentions | null {
  if (read.receipt.scope.kind !== "roots") return null;
  if (observedAt === null) return { rows: [], reason };
  const { scoped, bindings } = read;
  const issues = new Set(
    db
      .query<{ issue_key: string }, Bindings>(`WITH ${scoped} SELECT issue_key FROM scoped`)
      .all(bindings)
      .map(({ issue_key }) => issue_key)
  );
  const candidates = db
    .query<SavedMerge, Bindings>(`WITH candidates AS MATERIALIZED (
        SELECT repo, number, github_merged_at AS merged FROM pulls_pull
        WHERE github_merged_at >= $since AND github_merged_at < $to
      ), ${snapshotsAt("candidates", "titles")}
      SELECT c.repo, c.number, t.title, c.merged FROM candidates c
      JOIN titles t USING (repo, number)
      WHERE t.state = 'merged' AND t.title IS NOT NULL
        AND EXISTS (SELECT 1 FROM pulls_snapshot m WHERE m.repo = c.repo AND m.number = c.number
          AND m.received <= $observed AND m.state = 'merged' AND m.merged_at = c.merged)
      ORDER BY c.merged DESC, c.repo, c.number`)
    .all({ since, to: read.to, observed: observedAt });
  const named = candidates.flatMap((row) => {
    const mentioned = new Set<string>();
    for (const token of row.title.split(issueKeyTokenSeparator)) {
      const key = token.toUpperCase();
      if (issueKeyPattern.test(key) && issues.has(key)) mentioned.add(key);
    }
    return mentioned.size === 0 ? [] : [{ ...row, mentioned, mergedAt: iso(row.merged) }];
  });
  const credited = creditAtMerge(db, read, named, observedAt);
  const { sql: visible } = scopeFilter({ kind: "all" }, { issue: "issue_key" }, db);
  const readable = db
    .query<{ issue_key: string }, [string]>(`SELECT issue_key FROM issues
      WHERE ${visible} AND issue_key IN (SELECT value FROM json_each(?))`)
    .all(JSON.stringify([...credited.values()].filter((credit) => credit !== null)));
  const authorized = new Set(readable.map(({ issue_key }) => issue_key));
  let creditMissing = false;
  const rows = named.flatMap(({ repo, number, title, mentioned, mergedAt }) => {
    const credit = credited.get(`${repo}#${number}`);
    if (credit == null || !authorized.has(credit)) {
      creditMissing = true;
      return [];
    }
    mentioned.delete(credit);
    if (mentioned.size === 0) return [];
    return [
      {
        repository: repo,
        number,
        title,
        mentionedIssueKeys: [...mentioned],
        creditedIssueKey: credit,
        mergedAt,
        href: `https://github.com/${repo}/pull/${number}`,
      },
    ];
  });
  return {
    rows,
    reason:
      [
        reason,
        creditMissing
          ? "Dispatch credit is missing for some pull requests whose titles name these issues."
          : null,
      ]
        .filter(Boolean)
        .join(" ") || null,
  };
}
