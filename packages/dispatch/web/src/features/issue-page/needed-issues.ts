export function neededIssues(issue: {
  readonly blocked_by?: readonly string[] | null;
  readonly needs?: readonly string[] | null;
}): readonly string[] {
  return issue.needs ?? issue.blocked_by ?? [];
}
