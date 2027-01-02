import type { ActivityIssueRow, StuckLine, StuckPull } from "./stuck-answer";

export interface StuckLineRow {
  readonly id: string;
  readonly issue: { readonly key: string; readonly title: string };
  readonly line: StuckLine;
  readonly pull: StuckPull | null;
}

export function stuckLines(items: readonly ActivityIssueRow[]): StuckLineRow[] {
  const lines: StuckLineRow[] = [];
  for (const item of items) {
    const row = item.stuck;
    if (row === null || row === undefined) continue;
    const issue = { key: item.key, title: item.title };
    if (row.line !== null) {
      lines.push({ id: item.key, issue, line: row.line, pull: null });
    }
    for (const pull of row.pulls) {
      lines.push({
        id: `${item.key}:${pull.repo}#${pull.number}`,
        issue,
        line: pull.line,
        pull,
      });
    }
  }
  return lines;
}

export function otherIssues(pull: StuckPull, issueKey: string): readonly string[] {
  return pull.issues.filter((key) => key !== issueKey);
}
