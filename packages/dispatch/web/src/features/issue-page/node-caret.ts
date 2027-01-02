import type { DisplayTree } from "@legion/contracts";
import type { EditorView, holdEditsToBlock as holdEditsInEditor } from "@legion/proof-editor";
import { isListTabExit } from "@legion/proof-editor/list-tab-exit";
import { changeTheBoxRange } from "../../lib/readers-place";
import { BLOCK_ID_ATTRIBUTE } from "../doc/block-id";
import { refocusWhenSettled } from "../doc/refocus-when-settled";
import { scrollElementToTop } from "../doc/scroll-block";
import { importWhenOnline } from "../shell/DeploymentResilience";
import { canHoldFocus } from "./focus-keeper";
import { bringOnScreen, FOOT_HEIGHT_PROPERTY, IDENTITY_HEIGHT_PROPERTY } from "./identity-block";

export const EDITOR_BOX_ATTRIBUTE = "data-editor-box";

export function caretInBlock(host: HTMLElement, blockId: string | undefined): boolean {
  const drawn = drawnBlock(host, blockId);
  if (drawn === null) return false;
  drawn.editable.focus({ preventScroll: true });
  selectInEditor(firstPlace(drawn.block));
  return true;
}

export function drawsBlock(host: HTMLElement, blockId: string | undefined): boolean {
  return drawnBlock(host, blockId) !== null;
}

function selectInEditor(anchor: Point, focus: Point = anchor): void {
  window.getSelection()?.setBaseAndExtent(anchor[0], anchor[1], focus[0], focus[1]);
  document.dispatchEvent(new Event("selectionchange"));
}

export function caretOutOfBlock(host: HTMLElement, blockId: string | undefined): boolean {
  const drawn = drawnBlock(host, blockId);
  if (drawn === null || !drawn.editable.contains(document.activeElement)) return false;
  const anchor = window.getSelection()?.anchorNode;
  return anchor === null || anchor === undefined || !drawn.block.contains(anchor);
}

const PASSING_KEYS: Readonly<Record<string, true>> = {
  Alt: true,
  AltGraph: true,
  CapsLock: true,
  Control: true,
  Escape: true,
  Meta: true,
  Shift: true,
};

const EDITING_CHORDS: Readonly<Record<string, true>> = {
  "[": true,
  "]": true,
  a: true,
  b: true,
  backspace: true,
  d: true,
  delete: true,
  e: true,
  enter: true,
  h: true,
  i: true,
  u: true,
  v: true,
  x: true,
  y: true,
  z: true,
};

export const MAC_PLATFORM = /Mac|iP(hone|[oa]d)/;

type Point = readonly [node: Node, offset: number];

export function confineKey(
  host: HTMLElement,
  blockId: string | undefined,
  event: KeyboardEvent
): void {
  if (event.defaultPrevented || PASSING_KEYS[event.key] === true) return;
  const editable = editableHolding(host, event.target);
  if (editable === null || controlInText(editable, event.target)) return;
  const block = blockIn(editable, blockId);
  const selected = block === null ? null : selectionIn(block);
  if (block === null || selected === null) {
    if (event.key === "Tab" && (event.target !== editable || isListTabExit(event))) {
      event.stopPropagation();
    } else if (couldEdit(event)) {
      event.preventDefault();
    }
    return;
  }
  const taken = keyAtBlock(event, block, ...selected);
  if (taken === undefined) {
    return;
  }
  event.preventDefault();
  if (taken !== null) selectInEditor(...taken);
}

const TAB_STOPS = [
  "a[href]",
  "area[href]",
  "button",
  "iframe",
  'input:not([type="hidden"])',
  "select",
  "summary",
  "textarea",
  '[contenteditable="true"]',
  '[contenteditable=""]',
  "[tabindex]",
].join(", ");

const ACTION_BAR = ".dispatch-action-bar";

const BLOCK_REFERENCES_ATTRIBUTE = "data-block-references";

export function tabStopsFrom(
  row: HTMLElement,
  blockId: string | undefined,
  from: Element,
  back: boolean
): HTMLElement[] | null {
  const box = row.querySelector<HTMLElement>(`[${EDITOR_BOX_ATTRIBUTE}]`);
  const drawn = box === null ? null : drawnBlock(box, blockId);
  if (box === null || drawn === null || !box.contains(from)) return null;
  const { editable, block } = drawn;
  const bar = box.querySelector<HTMLElement>(ACTION_BAR);
  const shownBar = bar !== null && bar.style.display !== "none" ? bar : null;
  const side = back ? Node.DOCUMENT_POSITION_PRECEDING : Node.DOCUMENT_POSITION_FOLLOWING;
  const stops = Array.from(document.querySelectorAll<HTMLElement>(TAB_STOPS)).filter((stop) => {
    if ((from.compareDocumentPosition(stop) & side) === 0 || !isTabStop(stop)) return false;
    if (
      !box.contains(stop) ||
      stop === editable ||
      block.contains(stop) ||
      shownBar?.contains(stop) === true ||
      (!editable.contains(stop) && stop.closest('[role="alert"]') !== null)
    ) {
      return true;
    }
    const named = stop.getAttribute(BLOCK_REFERENCES_ATTRIBUTE) ?? undefined;
    return named !== undefined && (named === blockId || blockIn(block, named) !== null);
  });
  return back ? [...stops.filter((stop) => box.contains(stop)).reverse(), row] : stops;
}

function isTabStop(element: HTMLElement): boolean {
  return (
    (!element.hasAttribute("tabindex") || element.tabIndex >= 0) &&
    !(element.isContentEditable && element.parentElement?.isContentEditable === true) &&
    canHoldFocus(element)
  );
}

function couldEdit(event: KeyboardEvent): boolean {
  if (/^F\d+$/.test(event.key)) return false;
  if (!event.ctrlKey && !event.metaKey) return true;
  return event.altKey || EDITING_CHORDS[event.key.toLowerCase()] === true;
}

export type EditsHold = typeof holdEditsInEditor;
let loadingEditsHold: Promise<EditsHold> | undefined;

export function loadEditsHold(): Promise<EditsHold> {
  loadingEditsHold ??= importWhenOnline(() => import("@legion/proof-editor"))
    .then((editor) => editor.holdEditsToBlock)
    .catch((error: unknown) => {
      loadingEditsHold = undefined;
      throw error;
    });
  return loadingEditsHold;
}

export function holdEditsToBlock(
  view: EditorView,
  heldBlock: () => string | undefined,
  hold: Promise<EditsHold>,
  onHeld: () => void,
  onOwnEdit?: (block: DisplayTree) => void
): () => void {
  let letGo = false;
  let release: (() => void) | undefined;
  void hold.then(
    (loaded) => {
      if (letGo || view.isDestroyed) return;
      release = loaded(view, heldBlock, onOwnEdit);
      onHeld();
    },
    () => undefined
  );
  return () => {
    letGo = true;
    release?.();
  };
}

export function selectionIntoBlock(host: HTMLElement, blockId: string | undefined): void {
  const drawn = drawnBlock(host, blockId);
  const selection = window.getSelection();
  const anchor = selection?.anchorNode ?? null;
  const focus = selection?.focusNode ?? null;
  if (
    drawn === null ||
    selection === null ||
    anchor === null ||
    focus === null ||
    !drawn.editable.contains(document.activeElement) ||
    (drawn.block.contains(anchor) && drawn.block.contains(focus))
  ) {
    return;
  }
  const { block } = drawn;
  const start = firstPlace(block);
  const end = lastPlace(block);
  const inside = (point: Point): Point => {
    if (block.contains(point[0])) return point;
    return compare(point, start) < 0 ? start : end;
  };
  selectInEditor(inside([anchor, selection.anchorOffset]), inside([focus, selection.focusOffset]));
}

function keyAtBlock(
  event: KeyboardEvent,
  block: HTMLElement,
  anchor: Point,
  focus: Point
): readonly [Point, Point] | null | undefined {
  const jump = event.ctrlKey || event.metaKey;
  const order = compare(anchor, focus);
  const collapsed = order === 0;
  const extendTo = (edge: Point): readonly [Point, Point] => [event.shiftKey ? anchor : edge, edge];
  const earlier = order <= 0 ? anchor : focus;
  const later = earlier === anchor ? focus : anchor;
  switch (event.key) {
    case "Home":
      return jump ? extendTo(firstPlace(block)) : undefined;
    case "End":
      return jump ? extendTo(lastPlace(block)) : undefined;
    case "a":
    case "A":
      return (event.metaKey || (event.ctrlKey && !MAC_PLATFORM.test(navigator.platform))) &&
        !event.altKey &&
        !event.shiftKey
        ? [firstPlace(block), lastPlace(block)]
        : undefined;
    case "ArrowUp": {
      const start = firstPlace(block);
      if (event.metaKey) return extendTo(start);
      if (!sameLine(event.shiftKey ? focus : earlier, start)) return undefined;
      return event.shiftKey ? extendTo(start) : null;
    }
    case "ArrowDown": {
      const end = lastPlace(block);
      if (event.metaKey) return extendTo(end);
      if (!sameLine(event.shiftKey ? focus : later, end)) return undefined;
      return event.shiftKey ? extendTo(end) : null;
    }
    case "ArrowLeft":
      return (collapsed || event.shiftKey) && compare(focus, firstPlace(block)) <= 0
        ? null
        : undefined;
    case "ArrowRight":
      return (collapsed || event.shiftKey) && compare(focus, lastPlace(block)) >= 0
        ? null
        : undefined;
    case "PageUp":
    case "PageDown":
      return null;
    default:
      return undefined;
  }
}

export function holdEditorAtBlock(host: HTMLElement, blockId: string | undefined): () => void {
  const box = host.querySelector<HTMLElement>(`[${EDITOR_BOX_ATTRIBUTE}]`);
  if (box === null) return () => {};
  const editable = box.querySelector<HTMLElement>('[contenteditable="true"]');
  const least = LEAST_BOX_LINES * lineHeightOf(editable ?? box);
  const place = () => {
    holdBoxInRow(host, box, least);
    const block = blockIn(box, blockId);
    if (block !== null) scrollElementToTop(block, box);
  };
  place();
  return refocusWhenSettled(place, editable ?? undefined);
}

const LEAST_BOX_LINES = 3;

const NORMAL_LINE_HEIGHT = 1.2;

function holdBoxInRow(row: HTMLElement, box: HTMLElement, least: number): void {
  const published = getComputedStyle(document.documentElement);
  const height = (property: string) => {
    const value = Number.parseFloat(published.getPropertyValue(property));
    return Number.isFinite(value) ? value : 0;
  };
  const floor = window.innerHeight - height(FOOT_HEIGHT_PROPERTY);
  const room = floor - height(IDENTITY_HEIGHT_PROPERTY);
  const rowRect = row.getBoundingClientRect();
  const boxRect = box.getBoundingClientRect();
  const below = rowRect.bottom - boxRect.bottom;
  const fits = room - (boxRect.top - rowRect.top) - below;
  const under = floor - boxRect.top - below;
  const cap = Math.max(least, Math.min(fits, Math.max(under, fits / 2)));
  changeTheBoxRange(box, () => {
    box.style.maxHeight = `${Math.floor(cap)}px`;
  });
  bringOnScreen(cap > fits ? box : row);
}

function lineHeightOf(element: Element): number {
  const style = getComputedStyle(element);
  const line = Number.parseFloat(style.lineHeight);
  return Number.isFinite(line) ? line : NORMAL_LINE_HEIGHT * Number.parseFloat(style.fontSize);
}

function blockIn(root: HTMLElement, blockId: string | undefined): HTMLElement | null {
  return blockId === undefined
    ? null
    : root.querySelector<HTMLElement>(`[${BLOCK_ID_ATTRIBUTE}="${CSS.escape(blockId)}"]`);
}

function drawnBlock(
  host: HTMLElement,
  blockId: string | undefined
): { readonly editable: HTMLElement; readonly block: HTMLElement } | null {
  const editable = host.querySelector<HTMLElement>('[contenteditable="true"]');
  const block = editable === null ? null : blockIn(editable, blockId);
  return editable === null || block === null ? null : { editable, block };
}

function controlInText(editable: HTMLElement, target: EventTarget | null): boolean {
  return target instanceof HTMLElement && target !== editable && !target.isContentEditable;
}

function editableHolding(host: HTMLElement, target: EventTarget | null): HTMLElement | null {
  const editable = host.querySelector<HTMLElement>('[contenteditable="true"]');
  return editable !== null && target instanceof Node && editable.contains(target) ? editable : null;
}

function selectionIn(block: HTMLElement): readonly [Point, Point] | null {
  const selection = window.getSelection();
  const anchor = selection?.anchorNode ?? null;
  const focus = selection?.focusNode ?? null;
  if (selection === null || anchor === null || focus === null) return null;
  if (!block.contains(anchor) || !block.contains(focus)) return null;
  return [
    [anchor, selection.anchorOffset],
    [focus, selection.focusOffset],
  ];
}

function firstPlace(block: HTMLElement): Point {
  const walker = document.createTreeWalker(block, NodeFilter.SHOW_TEXT);
  for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
    if (node.parentElement?.isContentEditable === true) return [node, 0];
  }
  return [block, 0];
}

function lastPlace(block: HTMLElement): Point {
  const walker = document.createTreeWalker(block, NodeFilter.SHOW_TEXT);
  let last: Node | null = null;
  for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
    if (node.parentElement?.isContentEditable === true) last = node;
  }
  return last === null ? [block, 0] : [last, last.textContent?.length ?? 0];
}

function compare(point: Point, edge: Point): number {
  const range = document.createRange();
  range.setStart(edge[0], edge[1]);
  return range.comparePoint(point[0], point[1]);
}

function sameLine(point: Point, edge: Point): boolean {
  const caret = caretBox(point);
  const line = caretBox(edge);
  if (caret === null || line === null) return true;
  const middle = (caret.top + caret.bottom) / 2;
  return middle >= line.top && middle <= line.bottom;
}

function caretBox([node, offset]: Point): DOMRect | null {
  const range = document.createRange();
  range.setStart(node, offset);
  const own: DOMRect | undefined = range.getClientRects()[0];
  if (own !== undefined) return own;
  return (node instanceof Element ? node : node.parentElement)?.getBoundingClientRect() ?? null;
}
