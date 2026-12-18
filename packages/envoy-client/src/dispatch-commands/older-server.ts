// packages/envoy-client/src/dispatch-commands/older-server.ts
//
// The checks issue commands make of a Dispatch server older than a field the call names: a read
// or a write's answer without the field says the server predates it, and the call refuses rather
// than pass a write the server did not make as a success.

import type { IssueDetails } from "@legion/contracts/dispatch-api";
import type { IssueNeedsMember } from "../dispatch-http";
import type { IssueNeedsAnswer } from "../dispatch-write-rows";

/** A Dispatch server from before the repository fields that takes a write naming `repo` answers
 *  without the field: it did not save the repository, and that must not pass as a success. The
 *  error says what the server did do, so the agent does not repeat the rest of the write. */
export function refuseUnsavedRepository(
  verb: "created" | "updated" | "already holds",
  issue: { readonly key: string; readonly repo?: string | null },
  repo: string | undefined
): void {
  if (repo === undefined || issue.repo !== undefined) return;
  const lost = repo === "" ? "the repository was not cleared" : `${repo} was not saved`;
  throw new Error(
    `Dispatch ${verb} ${issue.key} without its repository: this Dispatch server predates repository fields, so ${lost}; upgrade the server`
  );
}

/** A Dispatch server from before due dates that takes a write naming the due date answers without
 *  `due_date`: it did not save the day, or did not clear it, and that must not pass as a success.
 *  An update meets one while a release rolls, when its read reached a build that knows due dates
 *  and its PATCH one that does not: a day says it was not saved, and a clear (null, or an empty
 *  `--due-date`) that the due date was not cleared. A create that names no day,
 *  `--clear-due-date` included, stores what such a server stores, none, so it asks nothing of the
 *  answer. */
export function refuseUnsavedDueDate(
  verb: "created" | "updated" | "already holds",
  issue: { readonly key: string; readonly due_date?: string | null },
  dueDate: string | null | undefined
): void {
  if (dueDate === undefined || issue.due_date !== undefined) return;
  const clears = dueDate === null || dueDate === "";
  if (clears && verb !== "updated") return;
  const lost = clears ? "the due date was not cleared" : `${dueDate} was not saved`;
  throw new Error(
    `Dispatch ${verb} ${issue.key} without its due date: this Dispatch server predates due dates, so ${lost}; upgrade the server`
  );
}

/** A Dispatch server from before priorities answers a read without `advances_revision` and
 *  refuses a write naming `advances`, so a call that names `advances` says so and sends nothing,
 *  the closing reason included. */
export function refuseServerWithoutAdvances(issue: IssueDetails): void {
  if (issue.advances_revision !== undefined) return;
  throw new Error(
    `Dispatch read ${issue.key} without its advances: this Dispatch server predates priorities, so nothing was sent; upgrade the server`
  );
}

/** A Dispatch server from before due dates answers a read without `due_date` and ignores one in a
 *  PATCH, so a call that names the due date says so and sends nothing, the closing reason
 *  included. */
export function refuseServerWithoutDueDate(issue: IssueDetails): void {
  if (issue.due_date !== undefined) return;
  throw new Error(
    `Dispatch read ${issue.key} without its due date: this Dispatch server predates due dates, so nothing was sent; upgrade the server`
  );
}

/** The `needs_change` of the answer to `dispatch <command>`'s write of `member`. A Dispatch server
 *  from before `needs_add` and `needs_remove` ignores the member, as it ignores every member it
 *  does not know, and answers the issue unchanged and without `needs_change`: its list can still
 *  show the asked change, where the issue held it already, so only `needs_change` says the server
 *  took the member, and its absence must not pass as the change. */
export function needsChangeFrom(
  command: string,
  issue: { readonly key: string } & IssueNeedsAnswer,
  member: IssueNeedsMember
): NonNullable<IssueNeedsAnswer["needs_change"]> {
  if (issue.needs_change !== undefined) return issue.needs_change;
  throw new Error(
    `Dispatch answered ${issue.key} without needs_change: this Dispatch server is older than dispatch ${command} and did not take ${member}, so the links of ${issue.key} did not change; upgrade the server`
  );
}
