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

type FieldScope = Pick<InboxReadRequest, "priority" | "project" | "urgency">;

export type InboxWriteScope =
  | (FieldScope & { readonly kind: [...typeof INBOX_THREAD_KINDS]; readonly type?: undefined })
  | (FieldScope & { readonly kind?: undefined; readonly type: InboxThreadType[] });

const SCOPE_FIELDS: Record<keyof FieldScope | "kind" | "type", true> = {
  kind: true,
  priority: true,
  project: true,
  type: true,
  urgency: true,
};

export function sameWriteScope(a: InboxWriteScope, b: InboxWriteScope): boolean {
  return (Object.keys(SCOPE_FIELDS) as (keyof typeof SCOPE_FIELDS)[]).every(
    (field) => JSON.stringify(a[field]) === JSON.stringify(b[field])
  );
}

const NO_VIEWER = "";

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

function scopeTypes(filters: InboxFilters): InboxThreadType[] | undefined {
  const types = chosen(filters.type, INBOX_ROW_TYPES);
  if (types === undefined) return undefined;
  if (INBOX_ROW_TYPES.every((type) => types.includes(type))) return undefined;
  return types.flatMap((type): InboxThreadType[] =>
    type === "comment" ? ["comment", "message"] : [type]
  );
}

type ThreadRowValues = readonly string[] | "any";

const THREAD_ROW_VALUES: Record<InboxFilterField, Record<InboxThreadKind, ThreadRowValues>> = {
  priority: { agent: [NO_FILTER_VALUE], reply: "any" },
  project: { agent: [NO_FILTER_VALUE], reply: "any" },
  type: { agent: ["agent"], reply: INBOX_ROW_TYPES.filter((type) => type !== "agent") },
  urgency: { agent: [NO_FILTER_VALUE], reply: [NO_FILTER_VALUE] },
};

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

export function inWriteScope(thread: MyReplyRow, scope: InboxWriteScope): boolean {
  const row: InboxListRow = { kind: "thread", thread };
  if (scope.type !== undefined && !scope.type.includes(threadType(thread))) return false;
  return (
    inFieldFilter(row, "priority", scope.priority ?? undefined, NO_VIEWER) &&
    inFieldFilter(row, "urgency", scope.urgency ?? undefined, NO_VIEWER) &&
    inFieldFilter(row, "project", scope.project ?? undefined, NO_VIEWER)
  );
}
