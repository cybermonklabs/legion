import type { IssuePriority } from "@legion/contracts";

interface PriorityFields {
  readonly priority?: number | null;
  readonly resolved_priority?: number | null;
  readonly priority_from?: string | null;
}

export interface PriorityView {
  readonly own: IssuePriority | null;
  readonly level: IssuePriority | null;
  readonly from: string | null;
}

function priorityLevel(value: number | null | undefined): IssuePriority | null {
  return value === 0 || value === 1 || value === 2 || value === 3 ? value : null;
}

export function issuePriority(issue: PriorityFields): PriorityView {
  const own = priorityLevel(issue.priority);
  if (own !== null) return { from: null, level: own, own };
  const level = priorityLevel(issue.resolved_priority);
  return { from: level === null ? null : (issue.priority_from ?? null), level, own };
}

export function issuePriorityOf(read: Readonly<Record<string, unknown>>): PriorityView {
  const { priority, priority_from, resolved_priority } = read;
  return issuePriority({
    priority: typeof priority === "number" ? priority : null,
    priority_from: typeof priority_from === "string" ? priority_from : null,
    resolved_priority: typeof resolved_priority === "number" ? resolved_priority : null,
  });
}

export function inheritedPriorityWords(
  level: IssuePriority,
  from: string,
  fromWord = "from"
): string {
  return `P${level}, ${fromWord} ${from}`;
}
