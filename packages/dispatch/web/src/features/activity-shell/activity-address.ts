import { useMemo } from "react";

import { type AddressValues, textParam, useAddressFields } from "../../lib/page-address";

export const ACTIVITY_WINDOW_MS = 7 * 24 * 60 * 60 * 1_000;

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
  readonly window: ActivityWindow | null;
}

function instantOf(value: string): number | undefined {
  const at = Date.parse(value);
  return value === "" || Number.isNaN(at) ? undefined : at;
}

export function recentWindow(readAt: number): ActivityWindow {
  return {
    from: new Date(readAt - ACTIVITY_WINDOW_MS).toISOString(),
    to: new Date(readAt).toISOString(),
  };
}

export function windowReadAt(window: ActivityWindow | null, readAt: number): ActivityWindow {
  return window !== null && Date.parse(window.from) <= readAt ? window : recentWindow(readAt);
}

export function activityWindowOf(from: string, to: string): ActivityWindow | null {
  const start = instantOf(from);
  const end = instantOf(to);
  if (start === undefined || end === undefined || start >= end) return null;
  return {
    from: new Date(Math.max(start, end - ACTIVITY_WINDOW_MS)).toISOString(),
    to: new Date(end).toISOString(),
  };
}

export type SetActivityScope = (next: Partial<ActivityFields>) => void;

export function useActivityScope(): readonly [ActivityScope, SetActivityScope] {
  const [fields, setFields] = useAddressFields(ACTIVITY_FIELDS);
  const { from, project, root, to } = fields;
  const scope = useMemo(
    () => ({ project, root, window: activityWindowOf(from, to) }),
    [from, project, root, to]
  );
  return [scope, setFields] as const;
}
