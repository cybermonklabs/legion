import { useMemo, useState } from "react";

import {
  type AddressValues,
  addressPath,
  copyAddress,
  textParam,
  useAddressFields,
  withAddressFields,
} from "../../lib/page-address";

export const ACTIVITY_MAX_WINDOW_MS = 7 * 24 * 60 * 60 * 1_000;

export const ACTIVITY_WINDOW_MS = ACTIVITY_MAX_WINDOW_MS;

export const ACTIVITY_FIELDS = {
  from: textParam(),
  project: textParam(),
  root: textParam(),
  to: textParam(),
} as const;

export type ActivityFields = AddressValues<typeof ACTIVITY_FIELDS>;

export interface ActivityWindow {
  readonly from: string;
  readonly to: string;
}

export interface ActivityScope {
  readonly project: string;
  readonly root: string;
  readonly window: ActivityWindow;
}

function instantOf(value: string): number | undefined {
  const at = Date.parse(value);
  return value === "" || Number.isNaN(at) ? undefined : at;
}

export function activityWindowOf(from: string, to: string, readAt: number): ActivityWindow {
  const start = instantOf(from);
  const end = instantOf(to);
  if (start === undefined || end === undefined || start >= end) {
    return {
      from: new Date(readAt - ACTIVITY_WINDOW_MS).toISOString(),
      to: new Date(readAt).toISOString(),
    };
  }
  return {
    from: new Date(Math.max(start, end - ACTIVITY_MAX_WINDOW_MS)).toISOString(),
    to: new Date(end).toISOString(),
  };
}

export function activityAddress(pathname: string, scope: ActivityScope): string {
  return addressPath(
    pathname,
    withAddressFields(copyAddress(), ACTIVITY_FIELDS, {
      from: scope.window.from,
      project: scope.project,
      root: scope.root,
      to: scope.window.to,
    })
  );
}

export const ACTIVITY_SESSION_PATH = "/activity/sessions/:host/:id";

export function activitySessionAddress(
  session: { readonly host: string; readonly id: string },
  scope: ActivityScope
): string {
  const path = ACTIVITY_SESSION_PATH.replace(":host", () =>
    encodeURIComponent(session.host)
  ).replace(":id", () => encodeURIComponent(session.id));
  return activityAddress(path, scope);
}

export function activitySessionOf(
  params: Readonly<Record<string, string | undefined>>
): { readonly host: string; readonly id: string } | undefined {
  const { host = "", id = "" } = params;
  return host === "" || id === "" ? undefined : { host, id };
}

export type SetActivityScope = (next: Partial<ActivityFields>) => void;

export function useActivityScope(): readonly [ActivityScope, SetActivityScope] {
  const [fields, setFields] = useAddressFields(ACTIVITY_FIELDS);
  const [readAt] = useState(() => Date.now());
  const { from, project, root, to } = fields;
  const scope = useMemo(
    () => ({ project, root, window: activityWindowOf(from, to, readAt) }),
    [from, project, readAt, root, to]
  );
  return [scope, setFields] as const;
}
