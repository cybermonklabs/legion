import { createContext } from "react";

import type { DispatchReferenceRoute } from "./routes";

/** Compact references are unchanged. Threads opts into whole issue titles and named targets,
 * with only the status, key and separator held together (content U9). Portals inherit this
 * context, so one card option reaches its question, settled record, replies and quotes. */
export type ReferenceStyle = "compact" | "full";
export const ReferenceStyleContext = createContext<ReferenceStyle>("compact");

/** The unbroken prefix and wrapping name of a full issue-owned reference. */
export function fullReferenceParts(
  route: DispatchReferenceRoute,
  title: string | undefined
):
  | {
      readonly key: string;
      readonly join: string;
      readonly name: string;
    }
  | undefined {
  if (!("key" in route)) return undefined;
  const document = route.kind === "spec" || route.kind === "artifact";
  const item = route.kind === "ask" || route.kind === "comment" || route.kind === "message";
  if (title === undefined && route.kind !== "spec") return undefined;
  const prefix = `${route.key} · `;
  const name =
    route.kind === "spec" && !("block" in route)
      ? "spec"
      : title?.startsWith(prefix)
        ? title.slice(prefix.length)
        : (title ?? "spec");
  return { join: document || item ? " · " : " ", key: route.key, name };
}
