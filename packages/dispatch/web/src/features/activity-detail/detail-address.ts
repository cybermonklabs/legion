import { useMemo, useState } from "react";

import {
  type AddressValues,
  addressPath,
  copyAddress,
  textParam,
  useAddressFields,
  withAddressFields,
} from "../../lib/page-address";

export const ACTIVITY_ISSUE_PATH = "/activity/issues/:key";

export const ACTIVITY_SESSION_PATH = "/activity/sessions/:id";

const DAY_MS = 24 * 60 * 60 * 1_000;

const MAX_WINDOW_MS = 7 * DAY_MS;

export const DETAIL_FIELDS = {
  cut: textParam(),
  from: textParam(),
  issue: textParam(),
  project: textParam(),
  to: textParam(),
} as const;

export type DetailFields = AddressValues<typeof DETAIL_FIELDS>;

export interface DetailScope {
  readonly cut: string;
  readonly from: string;
  readonly pinned: boolean;
  readonly project: string;
  readonly to: string;
}

function timeIn(value: string): number | null {
  const at = Date.parse(value);
  return Number.isNaN(at) ? null : at;
}

export function detailWindow(from: string, to: string, cut: string, readAt: number) {
  const end = timeIn(to) ?? timeIn(cut) ?? readAt;
  const start = timeIn(from);
  return {
    from: new Date(
      start === null || start >= end ? end - MAX_WINDOW_MS : Math.max(start, end - MAX_WINDOW_MS)
    ).toISOString(),
    to: new Date(end).toISOString(),
  };
}

export function useDetailIssue(): string {
  const [fields] = useAddressFields(DETAIL_FIELDS);
  return fields.issue;
}

export function useDetailScope(fallbackProject: string): DetailScope {
  const [fields] = useAddressFields(DETAIL_FIELDS);
  const [readAt] = useState(() => Date.now());
  const { cut, from, project, to } = fields;
  return useMemo(() => {
    const at = timeIn(cut) === null ? "" : cut;
    return {
      cut: at,
      pinned: at !== "" || timeIn(to) !== null,
      project: project || fallbackProject,
      ...detailWindow(from, to, at, readAt),
    };
  }, [cut, fallbackProject, from, project, readAt, to]);
}

function withScope(pathname: string, scope: DetailScope, issue: string): string {
  const { cut, project } = scope;
  const window = scope.pinned ? { from: scope.from, to: scope.to } : { from: "", to: "" };
  return addressPath(
    pathname,
    withAddressFields(copyAddress(), DETAIL_FIELDS, { cut, issue, project, ...window })
  );
}

export function activityIssueAddress(key: string, scope: DetailScope): string {
  return withScope(`/activity/issues/${encodeURIComponent(key)}`, scope, "");
}

export function activitySessionAddress(id: string, scope: DetailScope, issue = ""): string {
  return withScope(`/activity/sessions/${encodeURIComponent(id)}`, scope, issue);
}

export function projectOfKey(key: string): string {
  const dash = key.lastIndexOf("-");
  return dash > 0 ? key.slice(0, dash) : "";
}
