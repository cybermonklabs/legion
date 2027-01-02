import type { DisplayTree } from "@legion/contracts";
import {
  directiveAttributeValue,
  encodeBlockId,
  parseBlockFragment,
  typedBlockOpening,
  typedFenceBrace,
} from "@legion/contracts/dispatch-block-ref";

import { escapeLineStart, escapeMarkdownText } from "../../lib/markdown-text";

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

const DIRECTIVE_FENCE = /^:{3,}\s*$/;

function openerTitle(line: string): string {
  const opening =
    typedBlockOpening(line) ?? typedBlockOpening(`${line}"}`) ?? typedBlockOpening(`${line}}`);
  const title = opening?.attributes.find(({ name }) => name === "title")?.quoted ?? "";
  return directiveAttributeValue(title).trim();
}

function opensBlock(line: string, cut: boolean): boolean {
  const brace = typedFenceBrace(line, 0);
  if (brace === -1) return false;
  if (typedBlockOpening(line.trimEnd()) !== undefined) return true;
  let quoted = false;
  for (const char of line.slice(brace + 1)) {
    if (char === '"') quoted = !quoted;
    else if (char === "}" && !quoted) return false;
  }
  return cut;
}

interface TypedParts {
  readonly type: string;
  readonly title: string;
  readonly shownTitle: string;
  readonly body: string;
}

function typedParts(text: string): TypedParts | undefined {
  const lines = text.trimEnd().split("\n");
  const opener = (lines.shift() ?? "").trimEnd();
  if (!opensBlock(opener, lines.length === 0)) return undefined;
  if (DIRECTIVE_FENCE.test(lines.at(-1) ?? "")) lines.pop();
  const title = openerTitle(opener);
  return {
    body: lines.join("\n").trim(),
    shownTitle: escapeLineStart(escapeMarkdownText(title)),
    title,
    type: opener.slice(opener.search(/[^:]/), typedFenceBrace(opener, 0)),
  };
}

function joined(title: string, body: string): string {
  return [title, body].filter((words) => words !== "").join("\n\n");
}

export function blockWords(name: string): string {
  const parts = typedParts(name);
  return parts === undefined ? name : joined(parts.title, parts.body);
}

function firstChild(node: DisplayTree | undefined): DisplayTree | undefined {
  const content = node?.content;
  return Array.isArray(content) ? (content[0] as DisplayTree | undefined) : undefined;
}

function drawsOpener(tree: DisplayTree): boolean {
  const first = firstChild(tree);
  const line = first?.type === "paragraph" ? firstChild(first)?.text : undefined;
  return typeof line === "string" && opensBlock(line.split("\n", 1)[0] ?? "", true);
}

function keepsTree(parts: TypedParts, tree: DisplayTree): boolean {
  return !drawsOpener(tree) && (parts.title === "" || firstChild(tree)?.type === parts.type);
}

export interface BlockExcerpt {
  readonly markdown: string;
  readonly tree: DisplayTree | undefined;
  readonly words: string;
}

type StoredText = { readonly text?: string; readonly text_tree?: DisplayTree | null } | undefined;

export function blockExcerpt(excerpt: StoredText): BlockExcerpt {
  const text = excerpt?.text ?? "";
  const tree = excerpt?.text_tree ?? undefined;
  const parts = typedParts(text);
  if (parts === undefined) return { markdown: text, tree, words: text };
  const words = joined(parts.title, parts.body);
  return tree !== undefined && keepsTree(parts, tree)
    ? { markdown: text, tree, words }
    : { markdown: joined(parts.shownTitle, parts.body), tree: undefined, words };
}

export function blockStatement(excerpt: StoredText): {
  readonly text: string;
  readonly text_tree: DisplayTree | undefined;
} {
  const text = excerpt?.text ?? "";
  const tree = excerpt?.text_tree ?? undefined;
  const parts = typedParts(text);
  if (parts === undefined) return { text, text_tree: tree };
  const first = firstChild(tree);
  return tree !== undefined &&
    first !== undefined &&
    first.type !== parts.type &&
    !drawsOpener(tree)
    ? { text: parts.body, text_tree: tree }
    : { text: parts.body || parts.shownTitle, text_tree: undefined };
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
