import { type Selection, selectionParams } from "../../../../shared/contract";

const focusKeys = ["issue", "experimentId", "host", "session"] as const;

export const focusParameters = focusKeys.map((name) => ({
  name,
  resetOnScopeChange: true as const,
}));

export function readFocus(params: URLSearchParams): Record<string, string> {
  const focus: Record<string, string> = {};
  for (const key of focusKeys) {
    const values = params.getAll(key);
    if (values.length > 1) throw new Error(`Use one ${key} value.`);
    if (values[0] !== undefined) focus[key] = values[0];
  }
  return focus;
}

export function timelineHref(selection: Selection, issue: string | null) {
  const scope = issue ? { kind: "roots" as const, roots: [issue] } : selection.scope;
  return `/timeline?${selectionParams({ ...selection, scope })}`;
}
