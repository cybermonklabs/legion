import { MAX_BLOCK_ID_BYTES } from "@legion/contracts/dispatch-block-ref";
import { referenceTargetFits, utf8Bytes } from "@legion/contracts/dispatch-text-rules";

import { itemOfBlock } from "./block-reference";
import type { DispatchReferenceRoute } from "./routes";

export type ReferenceTargetKind =
  | "issue"
  | "document"
  | "block"
  | "ask"
  | "comment"
  | "message"
  | "component"
  | "session"
  | "role"
  | "person";

export function referenceTargetKind(route: DispatchReferenceRoute): ReferenceTargetKind {
  if ("block" in route && route.block !== undefined) {
    return "block";
  }
  if (route.kind === "document") {
    return route.item?.kind ?? "document";
  }
  if (route.kind === "agent-item" || route.kind === "role-item") {
    return route.item.kind;
  }
  switch (route.kind) {
    case "ask":
    case "comment":
    case "message":
    case "component":
    case "role":
    case "person":
      return route.kind;
    case "agent-session":
      return "session";
    case "artifact":
    case "agent-artifact":
      return "document";
    default:
      return "issue";
  }
}

function routeTarget(route: DispatchReferenceRoute): string {
  const block = "block" in route && route.block !== undefined ? `#${route.block.id}` : "";
  const item = itemOfBlock(route);
  if (item !== undefined) {
    return `${item.kind}/${item.id}${block}`;
  }
  switch (route.kind) {
    case "agent-artifact":
      return `agent/${route.session}/${route.slug}`;
    case "agent-item":
    case "role-item":
      return route.item.id;
    case "document":
      return route.item?.id ?? `${route.project}/${route.slug}${block}`;
    case "spec":
      return `${route.key}/spec${block}`;
    case "artifact":
      return `${route.key}/${route.slug}${block}`;
    case "ask":
    case "comment":
    case "message":
      return route.id;
    case "component":
      return `${route.project}/${route.id}`;
    case "agent-session":
      return route.session;
    case "role":
      return route.role;
    case "person":
      return route.login;
    default:
      return route.key;
  }
}

export function routeInBound(route: DispatchReferenceRoute): boolean {
  return (
    (!("block" in route) ||
      route.block === undefined ||
      utf8Bytes(route.block.id) <= MAX_BLOCK_ID_BYTES) &&
    referenceTargetFits(routeTarget(route))
  );
}

export function pageInBound(
  page: DispatchReferenceRoute,
  block: DispatchReferenceRoute | undefined
): DispatchReferenceRoute | undefined {
  if (block !== undefined && routeInBound(block)) {
    return block;
  }
  return routeInBound(page) ? page : undefined;
}
