import { MAX_BLOCK_ID_BYTES } from "@legion/contracts/dispatch-block-ref";
import { referenceTargetFits, utf8Bytes } from "@legion/contracts/dispatch-text-rules";
import type { QueryKey } from "@tanstack/react-query";

import { blockFragment, itemOfBlock } from "./block-reference";
import { isPlainIssueRoute } from "./page-routes";
import { partyReference } from "./party-mention";
import type { DispatchReferenceRoute } from "./routes";

export function buildDispatchReference(route: DispatchReferenceRoute): string {
  switch (route.kind) {
    case "requirement":
    case "check":
      return `dispatch://${route.kind}/${route.id}`;
    case "agent-artifact":
      return `dispatch://agent/${route.session}/artifact/${encodeURIComponent(route.slug)}${
        route.version === undefined ? "" : `@v${route.version}`
      }`;
    case "agent-session":
    case "role":
    case "person":
      return partyReference(route);
    case "component":
      return `dispatch://${route.project}/component/${route.id}`;
  }
  const target = "block" in route ? route.block : undefined;
  const block =
    target === undefined
      ? ""
      : `${blockFragment(target.id)}${target.pin === undefined ? "" : `@v${target.pin}`}`;
  if ("project" in route) {
    return `dispatch://${route.project}/artifact/${encodeURIComponent(route.slug)}${
      route.version === undefined ? "" : `@v${route.version}`
    }${route.item === undefined ? "" : `/${route.item.kind}/${encodeURIComponent(route.item.id)}`}${block}`;
  }
  const issue = `dispatch://${route.key}`;
  if (route.kind === "issue") {
    return issue;
  }
  if (route.kind === "spec") {
    return `${issue}/spec${block}`;
  }
  if (isPlainIssueRoute(route) || route.kind === "conversation") {
    return issue;
  }
  if (route.kind === "handoff") {
    return issue;
  }
  if (route.kind === "dashboard") {
    return issue;
  }
  if (route.kind === "threads") {
    return issue;
  }
  if (route.kind === "artifact") {
    return `${issue}/artifact/${encodeURIComponent(route.slug)}${
      route.version === undefined ? "" : `@v${route.version}`
    }${block}`;
  }
  return `${issue}/${route.kind}/${encodeURIComponent(route.id)}${block}`;
}

export type ReferenceTargetKind =
  | "issue"
  | "document"
  | "block"
  | "ask"
  | "comment"
  | "message"
  | "component"
  | "requirement"
  | "check"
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
  switch (route.kind) {
    case "ask":
    case "comment":
    case "message":
    case "component":
    case "requirement":
    case "check":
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

export const agentArtifactReadKey = (session: string | undefined, slug: string | undefined) =>
  ["agent-artifacts", session, slug] as const;

export const referenceNodeReadKey = (reference: string | undefined) =>
  ["references", "to", reference, "node"] as const;

export function referenceReadKeys(route: DispatchReferenceRoute | undefined): QueryKey[] {
  const keys = referenceOwnerReadKeys(route);
  if (route !== undefined && "block" in route && route.block !== undefined) {
    keys.push(referenceNodeReadKey(buildDispatchReference(route)));
  }
  return keys;
}

export function referenceOwnerReadKeys(route: DispatchReferenceRoute | undefined): QueryKey[] {
  if (route === undefined) return [];
  const keys: QueryKey[] = "key" in route ? [["issue", route.key]] : [];
  switch (route.kind) {
    case "artifact":
      keys.push(["artifacts", route.key, route.slug]);
      break;
    case "document":
      keys.push(["doc-summary", route.project, route.slug]);
      if (route.item !== undefined) keys.push([route.item.kind, route.item.id]);
      break;
    case "agent-artifact":
      keys.push(agentArtifactReadKey(route.session, route.slug));
      break;
    case "ask":
    case "comment":
      keys.push([route.kind, route.id]);
      break;
    case "message":
      keys.push(
        ["issue-message", route.key, route.id],
        ["issue-message", route.key, "thread", route.id]
      );
      break;
    case "component":
      keys.push(["architecture", route.project]);
      break;
  }
  return keys;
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
    case "document":
      return route.item?.id ?? `${route.project}/${route.slug}${block}`;
    case "spec":
      return `${route.key}/spec${block}`;
    case "artifact":
      return `${route.key}/${route.slug}${block}`;
    case "ask":
    case "comment":
    case "message":
    case "requirement":
    case "check":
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
