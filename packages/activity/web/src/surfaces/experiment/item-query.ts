import { queryOptions, skipToken } from "@tanstack/react-query";
import type { z } from "zod";
import type { Scope, Selection } from "../../../../shared/contract";
import { experimentItemSchema } from "../../../../shared/experiment-api";
import { readActivityResponse, untilWarm } from "../../api";

export type ExperimentItem = z.output<typeof experimentItemSchema>;
export type ExperimentScope = Extract<Scope, { kind: "experiments" | "label" }>;

export const v2 = "/api/v2";
const hourMs = 3_600_000;

export function isExperimentScope(scope: Scope): scope is ExperimentScope {
  return scope.kind === "experiments" || scope.kind === "label";
}

/** The item route of a scope, or null when no `/api/v2` route reads it. */
export function itemPath(scope: Scope): string | null {
  if (scope.kind === "label")
    return `${v2}/projects/${encodeURIComponent(scope.project)}/activity/experiments/${encodeURIComponent(scope.label)}`;
  const [id] = scope.kind === "experiments" && scope.ids.length === 1 ? scope.ids : [];
  return id === undefined ? null : `${v2}/activity/experiments/${encodeURIComponent(id)}`;
}

/**
 * The window a `/api/v2` route reads. Those routes take exact bounds and no `hours` (plan decision
 * 7), so a rolling window is the hours up to `now`, and the answer's `window` is the part the
 * server admitted.
 */
export function windowQuery(window: Selection["window"], now: number): URLSearchParams {
  if (!("hours" in window)) return new URLSearchParams(window);
  return new URLSearchParams({
    from: new Date(now - window.hours * hourMs).toISOString(),
    to: new Date(now).toISOString(),
  });
}

export function experimentItemQuery(selection: Selection, enabled = true) {
  const path = itemPath(selection.scope);
  return queryOptions({
    queryKey: ["experiment", selection],
    queryFn:
      path === null || !enabled
        ? skipToken
        : async ({ signal }) =>
            readActivityResponse(
              await untilWarm(`${path}?${windowQuery(selection.window, Date.now())}`, { signal }),
              experimentItemSchema,
              "The server returned an invalid experiment.",
              signal
            ),
    retry: false,
  });
}
