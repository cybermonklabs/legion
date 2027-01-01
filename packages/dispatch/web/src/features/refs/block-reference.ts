import type { DisplayTree } from "@legion/contracts";
import {
  directiveAttributeValue,
  encodeBlockId,
  parseBlockFragment,
  typedBlockOpening,
} from "@legion/contracts/dispatch-block-ref";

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

const DIRECTIVE_OPENER = /^:{3,}([a-z_][\w-]*)/;
const DIRECTIVE_FENCE = /^:{3,}\s*$/;

function openerTitle(line: string): string {
  const opening =
    typedBlockOpening(line) ?? typedBlockOpening(`${line}"}`) ?? typedBlockOpening(`${line}}`);
  const title = opening?.attributes.find(({ name }) => name === "title")?.quoted ?? "";
  return directiveAttributeValue(title).trim();
}

export function blockWords(name: string): string {
  const lines = name.trimEnd().split("\n");
  const opener = lines[0] ?? "";
  if (!DIRECTIVE_OPENER.test(opener)) return name;
  lines.shift();
  if (DIRECTIVE_FENCE.test(lines.at(-1) ?? "")) lines.pop();
  return [openerTitle(opener), lines.join("\n").trim()]
    .filter((words) => words !== "")
    .join("\n\n");
}

function firstChild(node: DisplayTree | undefined): DisplayTree | undefined {
  const content = node?.content;
  return Array.isArray(content) ? (content[0] as DisplayTree | undefined) : undefined;
}

function drawsOpener(tree: DisplayTree): boolean {
  const first = firstChild(tree);
  const line = first?.type === "paragraph" ? firstChild(first)?.text : undefined;
  return typeof line === "string" && DIRECTIVE_OPENER.test(line);
}

function keepsTree(text: string, tree: DisplayTree): boolean {
  const opener = text.split("\n", 1)[0] ?? "";
  const directive = DIRECTIVE_OPENER.exec(opener)?.[1];
  if (drawsOpener(tree)) return false;
  return (
    directive === undefined || openerTitle(opener) === "" || firstChild(tree)?.type === directive
  );
}

export interface BlockExcerpt {
  readonly markdown: string;
  readonly tree: DisplayTree | undefined;
  readonly words: string;
}

export function blockExcerpt(
  excerpt: { readonly text?: string; readonly text_tree?: DisplayTree | null } | undefined
): BlockExcerpt {
  const text = excerpt?.text ?? "";
  const tree = excerpt?.text_tree ?? undefined;
  const words = blockWords(text);
  return tree === undefined || !keepsTree(text, tree)
    ? { markdown: words, tree: undefined, words }
    : { markdown: text, tree, words };
}

export function blockHeadline(
  route: DispatchReferenceRoute | undefined,
  tree: DisplayTree | undefined,
  markdown: string | undefined
): { readonly markdown: string | undefined; readonly tree: DisplayTree | undefined } {
  const id = route !== undefined && "block" in route ? route.block?.id : undefined;
  if (id === undefined) return { markdown, tree };
  const shown = blockExcerpt({ text: markdown, text_tree: tree });
  return { markdown: markdown && (shown.markdown || id), tree: shown.tree };
}
