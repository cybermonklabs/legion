import { decodeBlockId } from "@legion/contracts/dispatch-block-ref";
import { itemFromSearch } from "@legion/contracts/dispatch-href";

import type { IssueRoute } from "../refs/page-routes";
import type { Preset } from "./page-words";

const ROUTE_PRESETS: Readonly<Record<string, Preset>> = {
  conversation: "conversation",
  dashboard: "dashboard",
  decisions: "decisions",
  plan: "plan",
  spec: "spec",
  steps: "plan",
  threads: "threads",
  verification: "verification",
};

export function addressBlock(route: IssueRoute, hash: string): string | undefined {
  const itemRoute = route.kind === "ask" || route.kind === "comment" || route.kind === "message";
  return hash.startsWith("#b-") && !itemRoute ? decodeBlockId(hash.slice(3)) : undefined;
}

export function addressPreset(route: IssueRoute, search: string, hash: string): Preset {
  const named = ROUTE_PRESETS[route.kind];
  if (named !== undefined) return named;
  const plain =
    route.kind === "issue" &&
    addressBlock(route, hash) === undefined &&
    (itemFromSearch(search) ?? undefined) === undefined &&
    (new URLSearchParams(search).get("q") ?? "") === "";
  return plain ? "dashboard" : "conversation";
}
