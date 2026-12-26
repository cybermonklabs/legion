import { sql } from "./psql";
import { sqlLiteral } from "./seed";

export const PULL_REQUEST_REPOSITORY = "acme/widgets";

export async function writePullRequestHead(row: {
  readonly event: string;
  readonly issue: string;
  readonly mergedAt?: string;
  readonly number: number;
  readonly state: "closed" | "merged" | "open";
  readonly url: string;
}): Promise<void> {
  const sha = String(row.number).padStart(40, "0");
  const mergedAt = row.mergedAt === undefined ? "NULL" : sqlLiteral(row.mergedAt);
  await sql(
    `INSERT INTO pull_request_heads (repo, number, head_sha, state, issue_key, attribution_source, title, url, event_at, checked_at, merged_at)
     VALUES ('${PULL_REQUEST_REPOSITORY}', ${row.number}, '${sha}', '${row.state}', '${row.issue}', 'title_body', '${row.issue} the header', '${row.url}', '${row.event}', now(), ${mergedAt})`
  );
}
