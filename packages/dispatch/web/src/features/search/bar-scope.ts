import { parseCanonicalBlockReference } from "@legion/contracts/dispatch-block-ref";
import { cutText } from "@legion/contracts/text-cut";

import { BLOCK_ID_ATTRIBUTE, BLOCK_ID_SELECTOR, DOCUMENT_REF_ATTRIBUTE } from "../doc/block-id";
import { blockFragment, withBlock } from "../refs/block-reference";
import {
  documentRouteOf,
  parseIssuePath,
  parseProjectPath,
  routeProjectOf,
} from "../refs/page-routes";
import { buildDispatchReference } from "../refs/routes";

const BLOCK_TEXT_MAX = 60;

const NAMED_SELECTION_MAX = 3;

export const SELECTED_BLOCKS_MAX = 20;

export const SELECTION_MAX = 4000;

const BLOCK_REFERENCE_MAX = 2000;

let selectedIssues: readonly string[] = [];

export function setSelectedIssues(keys: readonly string[]): void {
  selectedIssues = keys;
}

export function readSelectedIssues(): readonly string[] {
  return selectedIssues;
}

export interface BarScopeName {
  readonly lead: string;
  readonly name: string;
}

export function scopeWords(scope: BarScopeName): string {
  return `${scope.lead}${scope.name}`;
}

function joinKeys(keys: readonly string[]): string {
  const named = keys.slice(0, NAMED_SELECTION_MAX);
  const rest = keys.length - named.length;
  const last = rest === 0 ? named.pop() : `${rest} more`;
  return named.length === 0 ? (last ?? "") : `${named.join(", ")} and ${last}`;
}

function blockText(text: string): string {
  const collapsed = text.replace(/\s+/gu, " ").trim();
  if (collapsed.length <= BLOCK_TEXT_MAX) {
    return collapsed;
  }
  const cut = cutText(collapsed, BLOCK_TEXT_MAX);
  const lastSpace = cut.lastIndexOf(" ");
  return `${(lastSpace === -1 ? cut : cut.slice(0, lastSpace)).trimEnd()}…`;
}

export interface SelectedBlock {
  readonly document: string;
  readonly id: string;
}

export interface CursorScope {
  readonly blocks: readonly SelectedBlock[];
  readonly name: BarScopeName;
  readonly text: string;
}

function blockIdOf(block: Element): string {
  return block.getAttribute(BLOCK_ID_ATTRIBUTE) ?? "";
}

function selectedBlockOf(block: Element): SelectedBlock {
  const holder = block.closest(`[${DOCUMENT_REF_ATTRIBUTE}]`);
  return { document: holder?.getAttribute(DOCUMENT_REF_ATTRIBUTE) ?? "", id: blockIdOf(block) };
}

function textWithin(range: Range, node: Node): string {
  const part = document.createRange();
  part.selectNodeContents(node);
  if (range.compareBoundaryPoints(Range.START_TO_START, part) > 0) {
    part.setStart(range.startContainer, range.startOffset);
  }
  if (range.compareBoundaryPoints(Range.END_TO_END, part) < 0) {
    part.setEnd(range.endContainer, range.endOffset);
  }
  return part.toString();
}

function touchedBlocks(range: Range): HTMLElement[] {
  const common = range.commonAncestorContainer;
  const root = common instanceof Element ? common : common.parentElement;
  if (root === null) return [];
  const around = root.closest<HTMLElement>(BLOCK_ID_SELECTOR);
  const touched = [
    ...(around === null ? [] : [around]),
    ...root.querySelectorAll<HTMLElement>(BLOCK_ID_SELECTOR),
  ].filter(
    (block) =>
      blockIdOf(block) !== "" &&
      range.intersectsNode(block) &&
      textWithin(range, block).trim() !== ""
  );
  return touched.filter(
    (block) => !touched.some((inner) => inner !== block && block.contains(inner))
  );
}

function caretBlock(editor: HTMLElement, selection: Selection | null): HTMLElement | null {
  const anchor = selection?.anchorNode ?? null;
  const from = anchor instanceof Element ? anchor : anchor?.parentElement;
  return (from != null && editor.contains(from) ? from : editor).closest<HTMLElement>(
    BLOCK_ID_SELECTOR
  );
}

function caretNamed(block: HTMLElement, selection: Selection | null): HTMLElement {
  const anchor = selection?.anchorNode ?? null;
  const from = anchor instanceof Element ? anchor : anchor?.parentElement;
  const source = from?.closest("pre");
  return source != null && block.contains(source) ? source : block;
}

function selectedText(selection: Selection, range: Range, blocks: readonly HTMLElement[]): string {
  const last = blocks[SELECTED_BLOCKS_MAX - 1];
  let text = selection.toString();
  if (blocks.length > SELECTED_BLOCKS_MAX && last !== undefined) {
    const kept = range.cloneRange();
    kept.setEndAfter(last);
    text = kept.toString();
  }
  return cutText(text.trim(), SELECTION_MAX).trim();
}

function scopeName(first: HTMLElement, blocks: number, text: string): BarScopeName | undefined {
  const whole = blockText(first.textContent ?? "");
  if (text !== "" && (blocks > 1 || blockText(text) !== whole)) {
    return { lead: "the selection ", name: `“${blockText(text)}”` };
  }
  return whole === "" ? undefined : { lead: "the block ", name: `“${whole}”` };
}

export function scopeAtCursor(): CursorScope | undefined {
  const focused = document.activeElement;
  const editor = focused instanceof HTMLElement && focused.isContentEditable ? focused : null;
  const selection = window.getSelection();
  if (selection !== null && !selection.isCollapsed && selection.rangeCount > 0) {
    const range = selection.getRangeAt(0);
    const blocks = touchedBlocks(range);
    const first = blocks[0];
    if (first !== undefined) {
      const text = selectedText(selection, range, blocks);
      const name = scopeName(first, blocks.length, text);
      const selected = blocks.slice(0, SELECTED_BLOCKS_MAX).map(selectedBlockOf);
      return name === undefined ? undefined : { blocks: selected, name, text };
    }
  }
  const block = editor === null ? null : caretBlock(editor, selection);
  const name = block === null ? undefined : scopeName(caretNamed(block, selection), 1, "");
  return block === null || name === undefined
    ? undefined
    : { blocks: [selectedBlockOf(block)], name, text: "" };
}

export function blockReferenceOf(pathname: string, search: string, id: string): string {
  const asked = new URLSearchParams(search);
  if (id === "" || asked.get("v") !== null || asked.get("version") !== null) return "";
  const route = parseIssuePath(pathname, search) ?? documentRouteOf(pathname, search);
  const target = route === undefined ? undefined : withBlock(route, id);
  const reference = target === undefined ? "" : buildDispatchReference(target);
  return parseCanonicalBlockReference(reference) === undefined ? "" : reference;
}

export interface SelectionContext {
  readonly block: string;
  readonly blocks: readonly string[];
  readonly selection: string;
}

function selectedReference(block: SelectedBlock, pathname: string, search: string): string {
  if (block.document === "") return blockReferenceOf(pathname, search, block.id);
  const reference = block.id === "" ? "" : `${block.document}${blockFragment(block.id)}`;
  return parseCanonicalBlockReference(reference) === undefined ? "" : reference;
}

export function selectionContext(
  cursor: CursorScope | undefined,
  pathname: string,
  search: string
): SelectionContext {
  const selected = cursor?.blocks ?? [];
  const blocks = selected
    .map((block) => selectedReference(block, pathname, search))
    .filter((reference) => reference !== "" && reference.length <= BLOCK_REFERENCE_MAX);
  return {
    block: blocks[0] ?? "",
    blocks,
    selection: blocks.length > 0 && blocks.length === selected.length ? (cursor?.text ?? "") : "",
  };
}

export interface HeldSelection {
  readonly at: string;
  readonly scope: CursorScope;
}

let heldSelection: HeldSelection | undefined;

const heldListeners = new Set<() => void>();

function holdSelection(next: HeldSelection | undefined): void {
  if (JSON.stringify(next) === JSON.stringify(heldSelection)) return;
  heldSelection = next;
  for (const listener of heldListeners) listener();
}

function keepsHeldSelection(focused: Element | null): boolean {
  return (
    focused instanceof HTMLTextAreaElement ||
    focused instanceof HTMLInputElement ||
    focused?.closest("aside, [role='dialog']") != null
  );
}

export function notePageSelection(at: string): void {
  const scope = scopeAtCursor();
  if (scope === undefined && keepsHeldSelection(document.activeElement)) return;
  holdSelection(scope === undefined ? undefined : { at, scope });
}

export function leavePageSelection(at: string): void {
  if (heldSelection !== undefined && heldSelection.at !== at) holdSelection(undefined);
}

export function forgetHeldSelection(): void {
  holdSelection(undefined);
}

export function readHeldSelection(): HeldSelection | undefined {
  return heldSelection;
}

export function watchHeldSelection(listener: () => void): () => void {
  heldListeners.add(listener);
  return () => {
    heldListeners.delete(listener);
  };
}

export function projectOfPage(pathname: string, unknownToShell: boolean): string | undefined {
  return unknownToShell ? undefined : routeProjectOf(pathname);
}

export function scopeOfProject(
  pathname: string,
  unknownToShell: boolean
): BarScopeName | undefined {
  const project = projectOfPage(pathname, unknownToShell);
  return project === undefined ? undefined : { lead: "the project ", name: project };
}

export function scopeOfPage(
  pathname: string,
  search: string,
  documentName: string | undefined,
  selected: readonly string[],
  unknownToShell: boolean
): BarScopeName | undefined {
  if (unknownToShell) return undefined;
  const issue = parseIssuePath(pathname, search);
  if (issue !== undefined) {
    return { lead: "", name: issue.key };
  }
  const project = parseProjectPath(pathname, search);
  if (project === undefined) {
    return undefined;
  }
  if (project.kind === "document") {
    return { lead: "", name: documentName ?? project.slug };
  }
  return selected.length === 0
    ? scopeOfProject(pathname, false)
    : { lead: "", name: joinKeys(selected) };
}

export function issueOfPage(
  pathname: string,
  search: string,
  unknownToShell: boolean
): string | undefined {
  return unknownToShell ? undefined : parseIssuePath(pathname, search)?.key;
}

export type BarScopeLevel = "block" | "page" | "project";

export interface BarTargets {
  readonly block: string | undefined;
  readonly issue: string | undefined;
  readonly project: string | undefined;
}

export function barTargets(level: BarScopeLevel, page: BarTargets): BarTargets {
  return {
    block: level === "block" ? page.block : undefined,
    issue: level === "project" ? undefined : page.issue,
    project: page.project,
  };
}
