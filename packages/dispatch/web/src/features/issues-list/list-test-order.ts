import { issueProject } from "../../lib/issue-key";
import type { ListAddress } from "./list-declaration";
import { compareListBytes, type ListIssue } from "./list-order";

/**
 * Made-up rows as a page of `address`'s list holds them, from position `from` of that list on,
 * so that the list's check of the order it shows (`list-pages.ts`) holds over test data. The
 * project group, which a row's key decides, orders the rows themselves. Each other field the
 * order reads is rewritten to fall in the rows' order: the first row's status or priority for
 * every row, ranks rising and times and last event ids falling with position. No field the
 * order does not read changes, so a fact keyed by an issue's key stays as it was.
 */
export function inListOrder(
  rows: readonly ListIssue[],
  address: Pick<ListAddress, "group" | "sort">,
  from = 0
): ListIssue[] {
  const ordered =
    address.group === "project"
      ? [...rows].sort((left, right) =>
          compareListBytes(issueProject(left.key), issueProject(right.key))
        )
      : [...rows];
  return ordered.map((row, at) => {
    const position = from + at;
    const time = `2026-09-10T00:00:00.${String(999_999 - position).padStart(6, "0")}Z`;
    return {
      ...row,
      ...(address.group === "status" ? { status: ordered[0]!.status } : {}),
      ...(address.group === "priority" || address.sort === "priority"
        ? { resolved_priority: ordered[0]!.resolved_priority }
        : {}),
      ...(address.sort === "rank" || address.sort === "priority"
        ? { rank: `r${String(position).padStart(6, "0")}` }
        : {}),
      ...(address.sort === "-created" ? { created_at: time } : {}),
      ...(address.sort === "-updated" ? { last_event_id: 999_999 - position } : {}),
    };
  });
}
