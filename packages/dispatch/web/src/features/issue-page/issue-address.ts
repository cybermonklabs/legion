import { decodeBlockId } from "@legion/contracts/dispatch-block-ref";
import { type DispatchHrefItem, itemFromSearch } from "@legion/contracts/dispatch-href";

import type { Ask, Comment, MessageRead } from "../../api/types";
import { buildIssuePath, type IssueRoute } from "../refs/page-routes";
import { historyIds } from "./agents-only";
import type { TreeNode } from "./issue-tree";
import type { Preset } from "./page-words";
import { blockNodeId } from "./statement-rules";

export type AddressTarget =
  | { readonly kind: "block"; readonly id: string; readonly document?: string }
  | { readonly kind: "item"; readonly id: string }
  | { readonly kind: "children"; readonly id: string };

export interface IssueAddress {
  readonly document: string | undefined;
  readonly documentItem:
    | { readonly kind: "ask" | "comment"; readonly id: string }
    | { readonly kind: "mark"; readonly id: string }
    | undefined;
  readonly filter: string;
  readonly preset: Preset;
  readonly record: string | undefined;
  readonly target: AddressTarget | undefined;
  readonly task?: string | undefined;
  readonly version: number | undefined;
}

const ROUTE_PRESETS: Readonly<Record<string, Preset>> = {
  artifacts: "artifacts",
  conversation: "conversation",
  dashboard: "dashboard",
  decisions: "decisions",
  plan: "plan",
  spec: "spec",
  threads: "threads",
  verification: "verification",
};

export function presetPath(key: string, preset: Preset): string {
  return buildIssuePath({ key, kind: preset });
}

function pinnedVersion(search: string): number | undefined {
  const value = new URLSearchParams(search).get("v") ?? "";
  return /^[1-9]\d*$/.test(value) ? Number(value) : undefined;
}

function routeDocument(route: IssueRoute, specSlug: string | undefined): string | undefined {
  if (route.kind === "artifact") return route.slug;
  return route.kind === "spec" ? specSlug : undefined;
}

function routeTarget(route: IssueRoute, specSlug: string | undefined): AddressTarget | undefined {
  if (route.kind === "ask" || route.kind === "comment" || route.kind === "message") {
    return { id: route.id, kind: "item" };
  }
  if (route.kind === "children") return { id: route.key, kind: "children" };
  if (route.kind === "artifact" || route.kind === "spec") {
    const block = "block" in route ? route.block : undefined;
    if (block !== undefined) {
      return { document: routeDocument(route, specSlug), id: block.id, kind: "block" };
    }
  }
  return undefined;
}

function documentItemOf(
  addressed: string | undefined,
  item: DispatchHrefItem | null | undefined,
  marked: string
): IssueAddress["documentItem"] {
  if (addressed === undefined) return undefined;
  if (item !== null && item !== undefined) return item;
  return marked === "" ? undefined : { id: marked, kind: "mark" };
}

function routePreset(
  route: IssueRoute,
  specSlug: string | undefined,
  target: AddressTarget | undefined,
  filter: string
): Preset {
  if (route.kind === "artifact") return route.slug === specSlug ? "spec" : "artifacts";
  return (
    ROUTE_PRESETS[route.kind] ??
    (route.kind === "issue" && target === undefined && filter === "" ? "dashboard" : "conversation")
  );
}

export function issueAddress(
  route: IssueRoute,
  search: string,
  hash: string,
  specSlug: string | undefined
): IssueAddress {
  const query = new URLSearchParams(search);
  const item = itemFromSearch(search);
  const itemRoute = route.kind === "ask" || route.kind === "comment" || route.kind === "message";
  const block = hash.startsWith("#b-") && !itemRoute ? decodeBlockId(hash.slice(3)) : undefined;
  const named: AddressTarget | undefined =
    block === undefined
      ? routeTarget(route, specSlug)
      : { document: routeDocument(route, specSlug), id: block, kind: "block" };
  const version = pinnedVersion(search) ?? (route.kind === "artifact" ? route.version : undefined);
  const addressed = routeDocument(route, specSlug);
  const marked = query.get("mark") ?? "";
  const documentItem = documentItemOf(addressed, item, marked);
  const outlineItem = documentItem === undefined && item !== null && item !== undefined;
  const namesSpecBlock = route.kind === "spec" && named?.kind === "block";
  const filter = query.get("q") ?? "";
  const task = route.kind === "plan" ? query.get("task") || undefined : undefined;
  const target: AddressTarget | undefined =
    documentItem === undefined
      ? outlineItem
        ? { id: item.id, kind: "item" }
        : named
      : { id: documentItem.id, kind: "item" };
  return {
    document:
      documentItem !== undefined || route.kind === "artifact" || namesSpecBlock
        ? addressed
        : undefined,
    documentItem,
    filter,
    preset: routePreset(route, specSlug, target, filter),
    record: route.kind === "threads" ? route.record : undefined,
    target: task === undefined ? target : undefined,
    ...(task === undefined ? {} : { task }),
    version,
  };
}

export function historyItem(
  target: AddressTarget | undefined,
  comments:
    | readonly Pick<Comment, "anchor" | "ask_id" | "author" | "id" | "reply_to">[]
    | undefined,
  messages: readonly MessageRead[] | undefined,
  asks: readonly Pick<Ask, "id" | "kind">[] | undefined
): string | undefined {
  if (target?.kind !== "item") return undefined;
  return historyIds(comments, messages, asks).has(target.id) ? target.id : undefined;
}

function pathToNode(
  root: TreeNode,
  wanted: (node: TreeNode) => boolean,
  canonicalOnly = false
): readonly TreeNode[] | undefined {
  if (canonicalOnly && root.transcluded) return undefined;
  if (wanted(root)) return [root];
  for (const child of root.children) {
    const below = pathToNode(child, wanted, canonicalOnly);
    if (below !== undefined) return [root, ...below];
  }
  return undefined;
}

export function pathToTarget(
  root: TreeNode,
  target: AddressTarget | undefined,
  canonicalOnly = false
): readonly TreeNode[] | undefined {
  if (target === undefined) return undefined;
  if (target.kind === "children") {
    return pathToNode(root, (node) => node.type === "child_issue", canonicalOnly);
  }
  if (target.kind === "block") {
    if (target.document !== undefined) {
      const id = blockNodeId(target.document, target.id);
      return pathToNode(root, (node) => node.id === id, canonicalOnly);
    }
    const suffix = `#b-${target.id}`;
    return pathToNode(root, (node) => node.id.endsWith(suffix), canonicalOnly);
  }
  const byId = pathToNode(root, (node) => node.id === target.id, canonicalOnly);
  if (byId !== undefined) return byId;
  const address = `/${target.id}`;
  return pathToNode(root, (node) => node.reference?.endsWith(address) === true, canonicalOnly);
}
