import { encodeBlockId, parseBlockFragment } from "@legion/contracts/dispatch-block-ref";

import type { DispatchReferenceRoute, ItemReferenceRoute } from "./routes";

export interface BlockTarget {
  block?: { id: string; pin?: string };
}

export const BLOCK_ITEM_KINDS = ["ask", "comment", "message"] as const;

export type BlockItemKind = (typeof BLOCK_ITEM_KINDS)[number];

export function isBlockItemKind(kind: string | undefined): kind is BlockItemKind {
  return BLOCK_ITEM_KINDS.some((item) => item === kind);
}

export function itemOfBlock(
  route: DispatchReferenceRoute
): { kind: BlockItemKind; id: string } | undefined {
  if (!("block" in route) || route.block === undefined) {
    return undefined;
  }
  return routeItem(route);
}

export function isDocumentBlock(route: DispatchReferenceRoute | undefined): boolean {
  return (
    route !== undefined &&
    "block" in route &&
    route.block !== undefined &&
    itemOfBlock(route) === undefined
  );
}

export function routeItem(
  route: DispatchReferenceRoute
): { kind: BlockItemKind; id: string } | undefined {
  return route.kind === "document"
    ? route.item
    : "id" in route && isBlockItemKind(route.kind)
      ? { id: route.id, kind: route.kind }
      : undefined;
}

export function withBlock(
  route: ItemReferenceRoute | undefined,
  id: string,
  pin?: string
): ItemReferenceRoute | undefined;
export function withBlock(
  route: DispatchReferenceRoute | undefined,
  id: string,
  pin?: string
): DispatchReferenceRoute | undefined;
export function withBlock(
  route: DispatchReferenceRoute | undefined,
  id: string,
  pin?: string
): DispatchReferenceRoute | undefined {
  const block = pin === undefined ? { id } : { id, pin };
  switch (route?.kind) {
    case "spec":
    case "ask":
    case "comment":
      return { ...route, block };
    case "message":
      return pin === undefined ? { ...route, block } : undefined;
    case "artifact":
      return route.version === undefined ? { ...route, block } : undefined;
    case "document":
      if (route.item === undefined) {
        return route.version === undefined ? { ...route, block } : undefined;
      }
      return {
        block,
        item: route.item,
        kind: "document",
        project: route.project,
        slug: route.slug,
      };
    default:
      return undefined;
  }
}

export function parseBlockReference(
  document: string,
  fragment: string
): { block: string; pin?: string } | undefined {
  if (!fragment.startsWith("b-") || document.includes("@")) {
    return undefined;
  }
  return parseBlockFragment(fragment.slice(2));
}

export function blockFragment(blockId: string): string {
  return `#b-${encodeBlockId(blockId)}`;
}
