import { ISSUE_STATUSES } from "@legion/contracts/dispatch-tools-constants";
import { goTrimSpace } from "@legion/contracts/go-blank";
import type { ListIssuesV2Page } from "../../api/client";
import { issueProject } from "../../lib/issue-key";
import { compareTimestamps } from "../../lib/timestamps";
import {
  type ListAddress,
  type ListGrouping,
  listParameters,
  listParameterValues,
} from "./list-declaration";

export type ListIssue = NonNullable<ListIssuesV2Page["items"]>[number];
export type ListMembership = Readonly<
  Pick<ListIssue, "key" | "status" | "assignee" | "resolved_priority">
> & {
  readonly labels: readonly string[] | null;
  readonly parent?: string | null;
  readonly ancestors?: readonly string[];
};
export type ListPosition = Pick<
  ListIssue,
  "key" | "status" | "rank" | "resolved_priority" | "created_at" | "last_event_id"
>;

/** The value the server's last-update order sorts a row by (`issueLastEventOrder`): the id of
 *  the issue's newest event, and 0 for an issue with none, whose `last_event_id` is null or, in a
 *  row an event built in part, absent, so `-updated` lists it last. Event ids are integers far
 *  below 2^53. */
export function listLastEventID(row: { readonly last_event_id?: number | null }): number {
  return row.last_event_id ?? 0;
}

/** UTF-8 byte order is Unicode scalar order, not locale order or UTF-16 code-unit order. The
 *  rank and project alphabets are ASCII, but this also keeps non-BMP values in byte order. */
export function compareListBytes(left: string, right: string): number {
  let a = 0;
  let b = 0;
  while (a < left.length && b < right.length) {
    const x = left.codePointAt(a)!;
    const y = right.codePointAt(b)!;
    if (x !== y) return x < y ? -1 : 1;
    a += x > 0xffff ? 2 : 1;
    b += y > 0xffff ? 2 : 1;
  }
  return Number(a < left.length) - Number(b < right.length);
}

const statusOrder: ReadonlyMap<string, number> = new Map(
  ISSUE_STATUSES.map((status, index) => [status, index])
);
/** The resolved priority order, P0–P3 then known-no-priority. Unknown event priorities must
 *  be considered as alternatives before calling this comparator, never passed as null. */
export function compareListPriorities(left: number | null, right: number | null): number {
  return (left ?? 4) - (right ?? 4);
}

export function listGroupValue(issue: ListMembership, group: ListGrouping): string | number | null {
  switch (group) {
    case "none":
      return null;
    case "project":
      return issueProject(issue.key);
    case "status":
      return issue.status;
    case "priority":
      return issue.resolved_priority;
  }
}

/** The prefix known even when a secondary event supplies no rank or creation timestamp. */
export function compareListGroups(
  left: Pick<ListPosition, "key" | "status" | "resolved_priority">,
  right: Pick<ListPosition, "key" | "status" | "resolved_priority">,
  group: ListGrouping
): number {
  switch (group) {
    case "none":
      return 0;
    case "project":
      return compareListBytes(issueProject(left.key), issueProject(right.key));
    case "status":
      return (
        (statusOrder.get(left.status) ?? ISSUE_STATUSES.length) -
        (statusOrder.get(right.status) ?? ISSUE_STATUSES.length)
      );
    case "priority":
      return compareListPriorities(left.resolved_priority, right.resolved_priority);
  }
}

/** The server groups first, then applies the selected total order. This is for event placement
 *  and for the check of a refreshed chain of pages (`list-pages.ts`): the page never sorts the
 *  rows the server answered. */
export function compareListIssues(
  left: ListPosition,
  right: ListPosition,
  address: Pick<ListAddress, "group" | "sort">
): number {
  const group = compareListGroups(left, right, address.group);
  if (group !== 0) return group;
  switch (address.sort) {
    case "-updated":
      return (
        listLastEventID(right) - listLastEventID(left) || compareListBytes(right.key, left.key)
      );
    case "-created":
      return (
        compareTimestamps(right.created_at, left.created_at) ||
        compareListBytes(right.key, left.key)
      );
    case "priority": {
      const priority = compareListPriorities(left.resolved_priority, right.resolved_priority);
      if (priority !== 0) return priority;
    }
  }
  return (
    compareListBytes(left.rank, right.rank) ||
    compareTimestamps(left.created_at, right.created_at) ||
    compareListBytes(left.key, right.key)
  );
}

/** A row's complete position in the list's order, as `GET /api/v2/issues` reads its `after`:
 *  the group's value, then the sort's fields, the key last, joined by commas with no escaping,
 *  in the server's field order (`issueListOrdering.sql`). A descending sort names the same
 *  fields. The project is the key's (`issueProject`, the one rule `compareListGroups` reads it
 *  by), a priority is `0` to `3` or `none`, a last event id is decimal and `0` where it is null
 *  (`listLastEventID`), and each time is the answer's own text, never passed through a `Date`,
 *  which would drop its microseconds. */
export function listPosition(row: ListPosition, address: Pick<ListAddress, "group" | "sort">) {
  const priority = row.resolved_priority === null ? "none" : String(row.resolved_priority);
  const fields: string[] = [];
  switch (address.group) {
    case "project":
      fields.push(issueProject(row.key));
      break;
    case "status":
      fields.push(row.status);
      break;
    case "priority":
      fields.push(priority);
      break;
  }
  switch (address.sort) {
    case "rank":
      fields.push(row.rank, row.created_at, row.key);
      break;
    case "priority":
      fields.push(priority, row.rank, row.created_at, row.key);
      break;
    case "-updated":
      fields.push(String(listLastEventID(row)), row.key);
      break;
    case "-created":
      fields.push(row.created_at, row.key);
      break;
  }
  return fields.join(",");
}

/** `model.CanonicalLogin`: trim as Go's `strings.TrimSpace` does (`goTrimSpace`, not `trim`:
 *  `GO_TRIM_SPLIT`), then lower ASCII alone. Unicode lowercasing would make the Kelvin sign in
 *  one person's login equal another person's k. */
export function listLogin(login: string): string {
  return goTrimSpace(login).replace(/[A-Z]/g, (letter) => letter.toLowerCase());
}

/** ECMAScript's Unicode ignore-case matching uses SimpleFold, as the server's EqualFold does.
 *  No normalization or full fold: dotted I stays distinct, and ß does not become two s's. */
function labelPattern(label: string): RegExp {
  const trimmed = goTrimSpace(label);
  return new RegExp(`^(?:${trimmed.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")})(?![\\s\\S])`, "iu");
}

/** The project filter's values as the server applies them: each trimmed, any one matching, and
 *  none named keeps every project. A caller that knows an event's project and not its issue
 *  (a pin) reads it without the rest of the predicate. */
export function listProjectFilter(values: readonly string[]): (project: string) => boolean {
  const projects = values.map(goTrimSpace);
  return (project) => projects.length === 0 || projects.includes(project);
}

interface ListReader {
  readonly visibleProjects: readonly string[] | null;
  readonly signedInLogin?: string;
  readonly pinnedKeys: ReadonlySet<string>;
}

/** Reader-cut membership has three states. Missing fields are unknown, never a root or an
 *  empty chain. The refresh rule considers that possibility without inventing ancestry. */
export function listHierarchyMembership(
  address: ListAddress,
  issue: Pick<ListMembership, "key" | "parent" | "ancestors">
): boolean | undefined {
  if (address.roots) return issue.parent === undefined ? undefined : issue.parent === null;
  if (address.parent) {
    return issue.parent === undefined ? undefined : issue.parent === address.parent;
  }
  if (address.ancestor) {
    if (issue.key === address.ancestor) return false;
    return issue.ancestors?.includes(address.ancestor);
  }
  return true;
}

/** The same AND of filters the declaration sends. Visibility comes only from the page's
 *  visible_projects, never from a project registry. Pins belong to this reader's cached state. */
export function listIssuePredicate(
  address: ListAddress,
  reader: ListReader
): (issue: ListMembership) => boolean {
  const parameters = listParameters(address);
  const values = (name: string) => listParameterValues(parameters, name);
  const included = values("label").map(labelPattern);
  const excluded = values("without_label").map(labelPattern);
  const selectedAssignee = goTrimSpace(values("assignee")[0] ?? "");
  const assignee = selectedAssignee === "me" ? reader.signedInLogin : selectedAssignee;
  const login = assignee === undefined ? undefined : listLogin(assignee);
  const inProjects = listProjectFilter(values("project"));
  const statuses = values("status");
  const priorities = values("priority");
  return (issue) => {
    const project = issueProject(issue.key);
    if (reader.visibleProjects !== null && !reader.visibleProjects.includes(project)) return false;
    if (!inProjects(project)) return false;
    if (listHierarchyMembership(address, issue) === false) return false;
    if (statuses.length !== 0 && !statuses.includes(issue.status)) return false;
    const priority = issue.resolved_priority === null ? "none" : String(issue.resolved_priority);
    if (priorities.length !== 0 && !priorities.includes(priority)) return false;
    if (address.view === "pinned" && !reader.pinnedKeys.has(issue.key)) return false;
    if (selectedAssignee !== "") {
      if (login === undefined) return false;
      if (selectedAssignee === "none") {
        if (issue.assignee !== null) return false;
      } else if (issue.assignee === null || listLogin(issue.assignee) !== login) {
        return false;
      }
    }
    const labels = issue.labels ?? [];
    return (
      included.every((pattern) => labels.some((label) => pattern.test(label))) &&
      excluded.every((pattern) => !labels.some((label) => pattern.test(label)))
    );
  };
}
