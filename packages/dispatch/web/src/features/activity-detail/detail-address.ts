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

export function detailWindow(from: string, to: string, readAt: number) {
  const start = Date.parse(from);
  const end = Date.parse(to);
  if (Number.isNaN(start) || Number.isNaN(end) || start >= end) {
    return {
      from: new Date(readAt - MAX_WINDOW_MS).toISOString(),
      to: new Date(readAt).toISOString(),
    };
  }
  return {
    from: new Date(Math.max(start, end - MAX_WINDOW_MS)).toISOString(),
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
  return useMemo(
    () => ({
      cut,
      pinned: cut !== "" || to !== "",
      project: project || fallbackProject,
      ...detailWindow(from, to, readAt),
    }),
    [cut, fallbackProject, from, project, readAt, to]
  );
}

function withScope(pathname: string, scope: DetailScope, issue: string): string {
  return addressPath(
    pathname,
    withAddressFields(copyAddress(), DETAIL_FIELDS, { ...scope, issue })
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
