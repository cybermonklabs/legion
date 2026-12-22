/**
 * The narrowing the Inbox's two list writes carry - **Mark all read** (`mark-all.ts`) and
 * **Dismiss** (`useInboxDismiss.ts`) - and the page's own copy of the rule that says which thread
 * row one of them takes.
 *
 * Each write reads the same four fields, each absent list meaning every value, and acts on
 * exactly the threads `GET /api/v1/me/replies` answers under them. So the body's fields are built
 * here once and that rule is read here once: a value the list spells one way is written by that
 * same spelling, and the rows the page takes off the screen are the rows the request takes.
 *
 * The Type filter's half of that narrowing decides the route too. While the filter shows every
 * type the body names both kinds (`kind`) and goes to the routes by kind; once it narrows the
 * threads it names the types it shows (`type`), which only the routes by type take (`POST
 * /api/v1/me/inbox/read-by-type` and `/dismiss-by-type`): a server that serves neither answers 404,
 * and the write is refused, where a `type` member on the routes by kind would be dropped and every
 * thread of the kind written.
 *
 * Beside that sits the rule that says whether a narrowed list can hold a thread row at all
 * (`canListThreadRows`), which the page reads before the thread read has answered.
 */

import type { InboxThreadKind } from "@legion/contracts";
import { INBOX_THREAD_KINDS } from "@legion/contracts/dispatch-api-constants";

import type {
  InboxReadRequest,
  InboxThreadType,
  MarkInboxReadPriority,
  MyReplyRow,
} from "../../api/types";
import { INBOX_FILTER_FIELDS, type InboxFilterField } from "../refs/page-routes";
import {
  INBOX_PRIORITY_VALUES,
  INBOX_ROW_TYPES,
  INBOX_URGENCY_VALUES,
  NO_FILTER_VALUE,
} from "../refs/routes";
import { fieldNarrows, type InboxFilters, inFieldFilter } from "./grouping";
import { type InboxListRow, threadType } from "./list-row";
import { selectionKeepsThreads } from "./sections";

/** The three narrowing fields both forms of the body carry beside the Type filter's; the assignee
 *  filter is not among them, because a thread row is the reader's own and nobody else's, so a
 *  selection naming anyone else leaves the list with no thread row to write. */
type FieldScope = Pick<InboxReadRequest, "priority" | "project" | "urgency">;

/** The list's narrowing as a write carries it: by both kinds, for the routes by kind, or by the
 *  thread types the Type filter shows, for the routes by type. A write by kind always names both
 *  kinds, as its type says: the Inbox narrows its threads by type alone. */
export type InboxWriteScope =
  | (FieldScope & { readonly kind: [...typeof INBOX_THREAD_KINDS]; readonly type?: undefined })
  | (FieldScope & { readonly kind?: undefined; readonly type: InboxThreadType[] });

/** Every field of `InboxWriteScope`: its type names each one, so a field the type gains must be
 *  added here before the page builds, and `sameWriteScope` compares it too. */
const SCOPE_FIELDS: Record<keyof FieldScope | "kind" | "type", true> = {
  kind: true,
  priority: true,
  project: true,
  type: true,
  urgency: true,
};

/** Whether `a` and `b` narrow the list alike: each field the same values in the same order, and
 *  a field left out only where the other leaves it out. A press belongs to the list it was made
 *  over (`mark-all.ts`), and this says whether the list on screen is that one. */
export function sameWriteScope(a: InboxWriteScope, b: InboxWriteScope): boolean {
  return (Object.keys(SCOPE_FIELDS) as (keyof typeof SCOPE_FIELDS)[]).every(
    (field) => JSON.stringify(a[field]) === JSON.stringify(b[field])
  );
}

/** The viewer `inFieldFilter` takes for the assignee field, which is not one of the fields read
 *  below: a thread row is the reader's own, so no write ever narrows by holder. */
const NO_VIEWER = "";

/** The chosen values of one field that this route's vocabulary holds. The address is parsed
 *  against that same vocabulary (`parseInboxSearch`), so this drops nothing a reader can pick;
 *  it is how the body is typed without a cast. */
function chosen<T extends string>(
  values: readonly string[] | undefined,
  vocabulary: readonly T[]
): T[] | undefined {
  if (values === undefined || values.length === 0) return undefined;
  const kept = values.filter((value): value is T =>
    (vocabulary as readonly string[]).includes(value)
  );
  return kept.length === 0 ? [] : kept;
}

/** The thread types the Type filter shows, as the routes by type name them, or undefined while it
 *  shows every one of them: with nothing chosen, and with every type chosen. Every type the filter
 *  offers is a thread's too - an ask's thread takes its ask's type - so each value it names
 *  narrows the threads. Comment names the message threads too, which a server of the build before
 *  answers as messages: every message is a comment with its id (`threadType`). */
function scopeTypes(filters: InboxFilters): InboxThreadType[] | undefined {
  const types = chosen(filters.type, INBOX_ROW_TYPES);
  if (types === undefined) return undefined;
  if (INBOX_ROW_TYPES.every((type) => types.includes(type))) return undefined;
  return types.flatMap((type): InboxThreadType[] =>
    type === "comment" ? ["comment", "message"] : [type]
  );
}

/** What a thread row can carry in one filter field: the values named, or any value at all. */
type ThreadRowValues = readonly string[] | "any";

/** What a thread row of each kind can carry in each filter field, in the words `dimensionValue`
 *  reads it by (`canListThreadRows` says why). Its type names every filter field and every thread
 *  kind, so a field or a kind the types gain must be added here before the page builds. */
const THREAD_ROW_VALUES: Record<InboxFilterField, Record<InboxThreadKind, ThreadRowValues>> = {
  priority: { agent: [NO_FILTER_VALUE], reply: "any" },
  project: { agent: [NO_FILTER_VALUE], reply: "any" },
  type: { agent: ["agent"], reply: INBOX_ROW_TYPES.filter((type) => type !== "agent") },
  urgency: { agent: [NO_FILTER_VALUE], reply: [NO_FILTER_VALUE] },
};

/**
 * Whether a list narrowed by `filters` and the assignee `selection` can hold a thread row at all,
 * whatever the thread read answers: where the selection keeps the reader's threads, and a thread
 * row of some kind can carry, in every filter field, a value that field admits: a field that
 * narrows nothing (`fieldNarrows`) admits every value, and one that narrows admits those chosen.
 * A filter reads a value a row does not carry as `none` (`NO_FILTER_VALUE`, in `dimensionValue`),
 * so each of these rules every thread row out (`THREAD_ROW_VALUES`):
 *
 * - An Urgency filter leaving out `none`: no thread row carries an urgency (`rowUrgency`).
 * - A Priority or Project filter leaving out `none`, beside a Type filter naming `agent` alone:
 *   an Agent row carries no priority and no project (`rowPriority`, `rowProject`), while a Reply
 *   row can carry any of either, `none` included, so neither filter rules a Reply row out.
 * - An assignee selection that is not cleared and does not name the reader: a thread row is the
 *   reader's own and nobody else's (`selectionKeepsThreads`).
 *
 * A Type filter alone rules out no thread row: every type it offers is a thread's
 * (`threadType`), an ask's thread taking its ask's.
 *
 * The typed text (`q`) is not one of `filters`, and this does not read it: whether a thread row
 * matches it is known only from the rows the read answers, so a list narrowed by it can hold one.
 */
export function canListThreadRows(
  filters: InboxFilters,
  selection: readonly string[],
  viewer: string
): boolean {
  return (
    selectionKeepsThreads(selection, viewer) &&
    INBOX_THREAD_KINDS.some((kind) =>
      INBOX_FILTER_FIELDS.every((field) => {
        const picked = filters[field];
        const values = THREAD_ROW_VALUES[field][kind];
        return (
          !fieldNarrows(picked) ||
          values === "any" ||
          values.some((value) => picked.includes(value))
        );
      })
    )
  );
}

/** The list's own narrowing as a body carries it: both kinds while the Type filter shows every
 *  type, and the thread types it shows once it narrows them, with the priorities, urgencies and
 *  projects the other three show. A field the reader has not narrowed is left out, which the
 *  route reads as every value. */
export function inboxWriteScope(filters: InboxFilters): InboxWriteScope {
  const priority = chosen<MarkInboxReadPriority>(filters.priority, INBOX_PRIORITY_VALUES);
  const urgency = chosen(filters.urgency, INBOX_URGENCY_VALUES);
  const project = filters.project;
  const fields: FieldScope = {
    ...(priority === undefined ? {} : { priority }),
    ...(urgency === undefined ? {} : { urgency }),
    ...(project === undefined || project.length === 0 ? {} : { project: [...project] }),
  };
  const type = scopeTypes(filters);
  return type === undefined ? { kind: [...INBOX_THREAD_KINDS], ...fields } : { type, ...fields };
}

/**
 * Whether `scope` covers `thread`: the server's own rule (`inboxReadScope`), read here so the
 * page takes off exactly the rows the request takes. A write by type covers a thread of a type it
 * names (`threadType`); one by kind names both kinds, so it covers a thread of either. An Agent
 * row, which carries no issue, no project, no priority and no urgency, is covered only while each
 * of those filters admits a row that has none. Priority, urgency and project are read through the
 * Filter's own rule (`inFieldFilter`), so a value the list spells one way is written by that same
 * spelling.
 */
export function inWriteScope(thread: MyReplyRow, scope: InboxWriteScope): boolean {
  const row: InboxListRow = { kind: "thread", thread };
  if (scope.type !== undefined && !scope.type.includes(threadType(thread))) return false;
  return (
    inFieldFilter(row, "priority", scope.priority ?? undefined, NO_VIEWER) &&
    inFieldFilter(row, "urgency", scope.urgency ?? undefined, NO_VIEWER) &&
    inFieldFilter(row, "project", scope.project ?? undefined, NO_VIEWER)
  );
}
