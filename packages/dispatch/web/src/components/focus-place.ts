import { type FocusEvent, type SyntheticEvent, useLayoutEffect, useRef } from "react";

import { REQUEST_DEADLINE_MS } from "../api/client";
import { moveTheBox, placeInView } from "../features/doc/readers-place";
import { PANEL_ATTRIBUTE } from "../features/shell/keymap";
import { focusOnDocument } from "../features/shell/roving";
import { SEND_DEADLINE_MS } from "../features/writes/keyed-write";
import { inputMethodKey } from "../hooks/inputMethodKey";
import { commitsOnBlur, takesText } from "../lib/text-entry";
import { afterComponents } from "./after-components";
import { CONTROL } from "./control-names";
import { ROW_SELECTOR } from "./row-marker";

const FORM_FIELDS = ["button", "textarea", "input", "select"];

const IN_TAB_ORDER = ':not([tabindex="-1"])';

const TAB_STOP = `[tabindex]${IN_TAB_ORDER}`;

const SUMMARY = "details > summary:first-of-type";

const FOCUSABLE = [
  `a[href]${IN_TAB_ORDER}`,
  `${SUMMARY}${IN_TAB_ORDER}`,
  ...FORM_FIELDS.map((tag) => `${tag}:not(:disabled)${IN_TAB_ORDER}`),
  TAB_STOP,
].join(", ");

export function focusableIn(container: Element): HTMLElement[] {
  return [...container.querySelectorAll<HTMLElement>(FOCUSABLE)].filter(
    (element) => element.closest("[hidden]") === null
  );
}

export function firstFocusableIn(
  container: Element,
  accept: (control: HTMLElement) => boolean
): HTMLElement | undefined {
  for (const element of container.querySelectorAll<HTMLElement>(FOCUSABLE)) {
    if (element.closest("[hidden]") === null && accept(element)) return element;
  }
  return undefined;
}

export function focusOnMount(element: HTMLElement | null): void {
  element?.focus();
}

function placesFrom(
  controls: readonly HTMLElement[],
  index: number,
  atPlace: (control: Element) => boolean
): HTMLElement[] {
  const before = controls.slice(0, Math.min(index, controls.length)).reverse();
  const at = controls[index];
  return at === undefined || !atPlace(at) ? before : [at, ...before];
}

function inRowWithin(element: Element, within: Element): boolean {
  const row = element.closest(ROW_SELECTOR);
  return row !== null && row !== within && within.contains(row);
}

function atPlaceOf(rows: readonly Element[], within: Element): (control: Element) => boolean {
  if (rows.length === 0) return (control) => !inRowWithin(control, within);
  const own = rows.filter((row) => row.isConnected && within.contains(row));
  return (control) => own.some((row) => row.contains(control));
}

function placeIn(container: Element, element: Element): { index: number; counted: boolean } {
  let index = 0;
  for (const control of container.querySelectorAll(FOCUSABLE)) {
    if (control.closest("[hidden]") !== null) continue;
    if (control === element) return { counted: true, index };
    if (!(control.compareDocumentPosition(element) & Node.DOCUMENT_POSITION_FOLLOWING)) break;
    index += 1;
  }
  return { counted: false, index };
}

interface Place {
  readonly around: RegionPlace | null;
  readonly container: Element;
  readonly element: Element;
  index: number;
  readonly portal: Element | null;
  spots: readonly Spot[];
}

interface RegionPlace {
  index: number;
  readonly region: HTMLElement;
  spots: readonly Spot[];
}

function regionPlaceOf(container: Element, element: Element): RegionPlace | null {
  const region = handOffRegionAround(container);
  if (region === null || !region.contains(element)) return null;
  return { index: placeIn(region, element).index, region, spots: spotsOf(element, region) };
}

function walkBackInRegion(element: Element, around: RegionPlace): void {
  const { region, spots } = around;
  if (!present(region)) return;
  const drawn = drawnIn(region);
  const back = walkBack(
    drawn,
    placeLeft({ ...around, element }, region, drawn),
    atPlaceOf(rowsIn(spots), region)
  );
  if (!landFirstInSight(back)) focusOwnStop(region);
}

export function useFocusPlace(
  containerOf: (element: Element) => Element | null,
  fallback: (container: Element, index: number) => HTMLElement | null,
  stopOf?: (container: Element) => HTMLElement | null
): (event: FocusEvent) => void {
  const place = useRef<Place | null>(null);
  useLayoutEffect(() => {
    const held = place.current;
    if (held === null) return;
    if (held.element === document.activeElement) {
      if (held.container.contains(held.element)) {
        const { counted, index } = placeIn(held.container, held.element);
        if (counted) held.index = index;
        held.spots = spotsOf(held.element, held.container);
        const { around } = held;
        if (around?.region.contains(held.element)) {
          around.index = placeIn(around.region, held.element).index;
          around.spots = spotsOf(held.element, around.region);
        }
      }
      return;
    }
    if (held.portal !== null && !held.element.isConnected && present(held.portal)) return;
    place.current = null;
    if (held.element.isConnected || !focusOnDocument() || outOfSight(held.element)) return;
    if (!causedByReader(held.element)) return;
    if (armed?.yieldsTo?.() === true) {
      place.current = held;
      return;
    }
    let walked: HTMLElement[] = [];
    if (held.container.isConnected) {
      const controls = focusableIn(held.container);
      walked = walkBack(
        controls,
        placeLeft(held, held.container, controls),
        atPlaceOf(rowsIn(held.spots), held.container)
      );
    }
    const fallbackControl = fallback(held.container, held.index);
    const candidates =
      fallbackControl === null || takesText(fallbackControl)
        ? walked
        : [...walked, fallbackControl];
    const named = stopOf?.(held.container) ?? null;
    const stop = named !== null && present(named) ? named : null;
    if (candidates.length === 0 && stop === null) {
      if (held.around !== null) walkBackInRegion(held.element, held.around);
      return;
    }
    if (landFirstInSight(candidates)) return;
    const region = stop ?? handOffRegionOf(held);
    if (region !== null) focusOwnStop(region);
  });
  return (event) => {
    const element = event.target;
    const container = containerOf(element);
    if (container === null || inRegionWithin(container, element)) {
      place.current = null;
      return;
    }
    const before = place.current;
    const carried = before?.container === container ? before : null;
    if (!container.contains(element)) {
      place.current =
        carried === null
          ? null
          : { ...carried, element, portal: portalRegionOf(container, element) };
      return;
    }
    const { counted, index } = placeIn(container, element);
    place.current = {
      around: regionPlaceOf(container, element),
      container,
      element,
      index: counted ? index : (carried?.index ?? -1),
      portal: null,
      spots: spotsOf(element, container),
    };
  };
}

const DIALOG = `[role="dialog"], [${PANEL_ATTRIBUTE}]`;

function rowsAround(element: Element): Element[] {
  const rows: Element[] = [];
  for (
    let row = element.closest(ROW_SELECTOR);
    row !== null;
    row = row.parentElement?.closest(ROW_SELECTOR) ?? null
  ) {
    rows.push(row);
  }
  return rows;
}

const MARK = 'input[type="checkbox"]';

function isRowMark(element: Element): boolean {
  return element.matches(MARK) && element.closest(ROW_SELECTOR) !== null;
}

const barSelections = new WeakMap<Element, () => readonly Element[]>();

export function registerBarSelection(bar: Element, marked: () => readonly Element[]): () => void {
  barSelections.set(bar, marked);
  return () => {
    if (barSelections.get(bar) === marked) barSelections.delete(bar);
  };
}

function markedListAround(bar: Element, marked: readonly Element[]): Element | null {
  for (let around = bar.parentElement; around !== null; around = around.parentElement) {
    for (const row of marked) {
      if (around.contains(row)) return around;
    }
  }
  return null;
}

const SELECTION_BAR = `[data-control="${CONTROL.selectionBar}"]`;

const PRESS_REGION = `${DIALOG}, ${SELECTION_BAR}`;

function rendered(element: Element): boolean {
  return element.closest("[hidden]") === null && element.getClientRects().length > 0;
}

function drawnIn(region: Element): HTMLElement[] {
  return focusableIn(region).filter(
    (control) => (control.closest(DIALOG) ?? region) === region && rendered(control)
  );
}

function present(region: Element): boolean {
  return region.isConnected && rendered(region);
}

function handOffRegionAround(container: Element): HTMLElement | null {
  const region =
    container.closest(DIALOG) ?? container.closest("main") ?? document.querySelector("main");
  return region instanceof HTMLElement ? region : null;
}

function handOffRegionOf({ around, container }: Place): HTMLElement | null {
  const region = container.isConnected ? handOffRegionAround(container) : (around?.region ?? null);
  return region !== null && present(region) ? region : null;
}

function inRegionWithin(container: Element, element: Element): boolean {
  const region = element.closest(PRESS_REGION);
  return region !== null && region !== container && container.contains(region);
}

function portalRegionOf(container: Element, element: Element): Element | null {
  const region = element.closest(DIALOG);
  return region !== null && !region.contains(container) ? region : null;
}

function countBefore(controls: readonly Element[], node: Node): number {
  let index = 0;
  for (const control of controls) {
    if (
      control === node ||
      !(control.compareDocumentPosition(node) & Node.DOCUMENT_POSITION_FOLLOWING)
    ) {
      break;
    }
    index += 1;
  }
  return index;
}

export function focusLost(): boolean {
  const focused = document.activeElement;
  return focused === null || focused === document.body || !focused.isConnected;
}

function land(element: HTMLElement, show: () => void): boolean {
  if (!focusNoScroll(element)) return false;
  show();
  queueMicrotask(() => {
    if (document.activeElement === element) show();
  });
  return true;
}

function showWhole(element: HTMLElement, clips: Map<Element, boolean>, onlyCut: boolean): void {
  const boxes = clippingBoxes(element, clips);
  const sight = sightOf(boxes);
  const drawn = boxOf(element);
  if (liesWithin(drawn, sight) || (onlyCut && !meets(drawn, sight))) return;
  placeInView(element, { block: "nearest" });
  for (const box of [...boxes, null]) {
    scrollAcross(box, boxOf(element), box === null ? viewport() : scrollportOf(box));
  }
}

export function landFirstInSight(candidates: readonly HTMLElement[]): boolean {
  const clips = new Map<Element, boolean>();
  return candidates.some(
    (candidate) =>
      inSightNow(candidate, clips) && land(candidate, () => showWhole(candidate, clips, true))
  );
}

export function landWhole(element: HTMLElement): boolean {
  const clips = new Map<Element, boolean>();
  return land(element, () => showWhole(element, clips, false));
}

const READING_COLUMN = "[data-inbox-pane-scroller]";

export function movePageFocus(element: HTMLElement, { pressed = false } = {}): void {
  if (element.closest(READING_COLUMN) === null) element.focus();
  else if (pressed) focusNoScroll(element);
  else landWhole(element);
}

export function scrollToNearest(
  element: Element,
  head: Element | null = null,
  origin?: { readonly box: HTMLElement; readonly top: number },
  over: Element | null = null,
  foot: Element | null = null
): void {
  const boxes = clippingBoxes(element);
  const headBox = head === null ? undefined : boxes.find((box) => box.contains(head));
  for (const box of boxes) {
    const drawn = boxOf(element);
    const sight = aboveFoot(
      belowHead(scrollportOf(box), box === headBox ? head : null),
      foot,
      drawn
    );
    const from = box === origin?.box ? origin.top - box.scrollTop : 0;
    scrollNearestIn(box, drawn, sight, from, roomIn(box, sight));
  }
  const drawn = boxOf(element);
  scrollNearestIn(
    null,
    drawn,
    aboveFoot(
      belowHead(belowHead(viewport(), headBox === undefined ? head : null), over),
      foot,
      drawn
    )
  );
}

export function landNearest(
  element: HTMLElement,
  head: Element | null = null,
  origin?: { readonly box: HTMLElement; readonly top: number },
  over: Element | null = null,
  foot: Element | null = null
): boolean {
  let firstOrigin = origin;
  return land(element, () => {
    scrollToNearest(element, head, firstOrigin, over, foot);
    firstOrigin = undefined;
  });
}

function scrollNearestIn(
  scroller: HTMLElement | null,
  drawn: Edges,
  sight: Edges,
  from = 0,
  room = sight
): void {
  const fits =
    Math.ceil(drawn.bottom - sight.bottom) <= from && from <= Math.floor(drawn.top - sight.top);
  const top = fits ? from : nearestDelta(drawn.top, drawn.bottom, room.top, room.bottom, from);
  moveTheBox(scroller, top, acrossBy(drawn, sight));
}

function scrollAcross(scroller: HTMLElement | null, drawn: Edges, sight: Edges): void {
  moveTheBox(scroller, 0, acrossBy(drawn, sight));
}

function acrossBy(drawn: Edges, sight: Edges): number {
  return nearestDelta(drawn.left, drawn.right, sight.left, sight.right);
}

function nearestDelta(start: number, end: number, low: number, high: number, from = 0): number {
  const min = Math.ceil(end - high);
  const max = Math.floor(start - low);
  if (min <= max) return Math.max(min, Math.min(from, max));
  if (start < low && end > high) return 0;
  return Math.abs(from - min) <= Math.abs(from - max) ? min : max;
}

interface Edges {
  readonly bottom: number;
  readonly left: number;
  readonly right: number;
  readonly top: number;
}

function boxOf(element: Element): Edges {
  const { bottom, left, right, top } = element.getBoundingClientRect();
  return { bottom, left, right, top };
}

function viewport(): Edges {
  return { bottom: window.innerHeight, left: 0, right: window.innerWidth, top: 0 };
}

function scrollportOf(box: Element): Edges {
  const drawn = boxOf(box);
  const top = drawn.top + box.clientTop;
  const left = drawn.left + box.clientLeft;
  return {
    bottom: box.clientHeight ? top + box.clientHeight : drawn.bottom,
    left,
    right: box.clientWidth ? left + box.clientWidth : drawn.right,
    top,
  };
}

function belowHead(edges: Edges, head: Element | null): Edges {
  return head === null
    ? edges
    : { ...edges, top: Math.max(edges.top, head.getBoundingClientRect().bottom) };
}

function aboveFoot(edges: Edges, foot: Element | null, drawn: Edges): Edges {
  if (foot === null) return edges;
  const cover = foot.getBoundingClientRect();
  const under =
    cover.height > 0 &&
    cover.left < drawn.right &&
    cover.right > drawn.left &&
    cover.top > edges.top &&
    cover.top < edges.bottom;
  return under ? { ...edges, bottom: cover.top } : edges;
}

function roomIn(box: Element, sight: Edges): Edges {
  const port = scrollportOf(box);
  const padding = (value: string): number => {
    const size = Number.parseFloat(value);
    if (!Number.isFinite(size)) return 0;
    return value.endsWith("%") ? (size * (port.bottom - port.top)) / 100 : size;
  };
  const { scrollPaddingBottom, scrollPaddingTop } = getComputedStyle(box);
  return {
    ...sight,
    bottom: Math.min(sight.bottom, port.bottom - padding(scrollPaddingBottom)),
    top: Math.max(sight.top, port.top + padding(scrollPaddingTop)),
  };
}

function sightOf(boxes: Iterable<Element>, edgesOf = boxOf): Edges {
  let { bottom, left, right, top } = viewport();
  for (const box of boxes) {
    const edges = edgesOf(box);
    top = Math.max(top, edges.top);
    left = Math.max(left, edges.left);
    bottom = Math.min(bottom, edges.bottom);
    right = Math.min(right, edges.right);
  }
  return { bottom, left, right, top };
}

export function visibleMarkPoint(
  mark: HTMLElement,
  clips: Map<Element, boolean>,
  head: Element | null,
  foot: Element | null = null
): { x: number; y: number } | null {
  const drawn = boxOf(mark);
  const sight = aboveFoot(
    belowHead(sightOf(clippingBoxes(mark, clips), scrollportOf), head),
    foot,
    drawn
  );
  const left = Math.max(drawn.left, sight.left);
  const right = Math.min(drawn.right, sight.right);
  const top = Math.max(drawn.top, sight.top);
  const bottom = Math.min(drawn.bottom, sight.bottom);
  if (left < right && top < bottom) return { x: (left + right) / 2, y: (top + bottom) / 2 };
  if (drawn.top === drawn.bottom && drawn.left === drawn.right && liesWithin(drawn, sight)) {
    return { x: drawn.left, y: drawn.top };
  }
  return null;
}

function meets(drawn: Edges, sight: Edges): boolean {
  return (
    drawn.bottom >= sight.top &&
    drawn.top <= sight.bottom &&
    drawn.right >= sight.left &&
    drawn.left <= sight.right
  );
}

function liesWithin(drawn: Edges, sight: Edges): boolean {
  return (
    drawn.top >= sight.top &&
    drawn.bottom <= sight.bottom &&
    drawn.left >= sight.left &&
    drawn.right <= sight.right
  );
}

function inSight(element: Element, boxes: Iterable<Element>): boolean {
  return meets(boxOf(element), sightOf(boxes));
}

export const CLIPPING_OVERFLOW: Record<string, true> = {
  auto: true,
  clip: true,
  hidden: true,
  scroll: true,
};

function clippingBoxes(element: Element, clips?: Map<Element, boolean>): HTMLElement[] {
  return clippingBoxesFrom(element.parentElement, clips);
}

function clippingBoxesFrom(
  nearest: HTMLElement | null,
  clips?: Map<Element, boolean>
): HTMLElement[] {
  const boxes: HTMLElement[] = [];
  for (
    let box = nearest;
    box !== null && box !== document.body && box !== document.documentElement;
    box = box.parentElement
  ) {
    let clipping = clips?.get(box);
    if (clipping === undefined) {
      const { overflowX, overflowY } = getComputedStyle(box);
      clipping = CLIPPING_OVERFLOW[overflowX] === true || CLIPPING_OVERFLOW[overflowY] === true;
      clips?.set(box, clipping);
    }
    if (clipping) boxes.push(box);
  }
  return boxes;
}

export function boxInSight(box: DOMRect, inside: Node): DOMRect | null {
  const nearest = inside instanceof HTMLElement ? inside : inside.parentElement;
  return meets(box, sightOf(clippingBoxesFrom(nearest))) ? box : null;
}

interface Sight {
  readonly boxes: readonly Element[];
  readonly element: HTMLElement;
  scrolls: number[] | null;
  seen: boolean;
}

function saveScrolls(watched: Sight): void {
  const scrolls: number[] = watched.scrolls ?? [];
  scrolls[0] = window.scrollX;
  // Not the reader's place: a snapshot the next read compares to tell that a scroll moved.
  scrolls[1] = window.scrollY;
  let at = 2;
  for (const box of watched.boxes) {
    scrolls[at] = box.scrollLeft;
    scrolls[at + 1] = box.scrollTop;
    at += 2;
  }
  watched.scrolls = scrolls;
}

function stillAt(scrolls: readonly number[], boxes: readonly Element[]): boolean {
  // Not the reader's place: the offsets `saveScrolls` kept, compared to tell that a scroll moved.
  if (window.scrollX !== scrolls[0] || window.scrollY !== scrolls[1]) return false;
  let at = 2;
  for (const box of boxes) {
    if (box.scrollLeft !== scrolls[at] || box.scrollTop !== scrolls[at + 1]) return false;
    at += 2;
  }
  return true;
}

function readSight(watched: Sight): void {
  if (inSight(watched.element, watched.boxes)) {
    saveScrolls(watched);
    watched.seen = true;
    return;
  }
  watched.seen = watched.scrolls === null || stillAt(watched.scrolls, watched.boxes);
}

export function outOfSight(element: Element): boolean {
  const watched = armed?.sight ?? null;
  return watched?.element === element && !watched.seen;
}

export function focusedOutOfSight(): boolean {
  const watched = armed?.sight ?? null;
  return watched !== null && !watched.seen;
}

const HELD = '[aria-disabled="true"], :disabled';

function isPress(event: Event): event is Event & { readonly target: Element } {
  const { target } = event;
  if (!(target instanceof Element)) return false;
  if (event.type === "change" || event.type === "input") return !commitsOnBlur(target);
  if (!(event instanceof KeyboardEvent)) return true;
  if (inputMethodKey(event)) return false;
  if (!takesText(target)) return true;
  const { key } = event;
  return (
    key === "Escape" ||
    key === "Tab" ||
    (key === "Enter" && target instanceof HTMLInputElement) ||
    ((event.ctrlKey || event.metaKey || event.altKey) && !typesCharacter(event))
  );
}

function typesCharacter(event: KeyboardEvent): boolean {
  return (
    event.getModifierState("AltGraph") ||
    (event.altKey && !event.ctrlKey && !event.metaKey && event.key.length === 1)
  );
}

function heldControl(element: Element): Element | null {
  return element.isConnected ? element.closest(HELD) : null;
}

function isHeld(element: Element): boolean {
  return heldControl(element) !== null;
}

const ACTION_BOUND_MS = SEND_DEADLINE_MS + REQUEST_DEADLINE_MS;

export const LONE_MODIFIERS: Readonly<Record<string, true>> = {
  Alt: true,
  Control: true,
  Meta: true,
  Shift: true,
};

interface ArmedPress {
  readonly addRoot: (root: Element, rows?: () => readonly Element[]) => void;
  readonly blankInBar: (pressed: Element) => boolean;
  readonly control: Element;
  readonly end: () => void;
  readonly hold: () => () => void;
  readonly holds: (pressed: Element) => boolean;
  note: { readonly element: Element; readonly region: Element | null } | null;
  readonly roots: ReadonlySet<Element>;
  sight: Sight | null;
  takenFrom: Element | null;
  readonly wrote: () => void;
  yieldsTo: (() => boolean) | null;
}

let armed: ArmedPress | null = null;

export function armHandOff(
  pressed: Element,
  root?: Element,
  rows?: () => readonly Element[]
): void {
  const control = pressed.closest(ROW_CONTROL) ?? pressed;
  const before = armed;
  if (
    before !== null &&
    (before.control === control || before.holds(pressed) || before.blankInBar(pressed))
  ) {
    if (root !== undefined) before.addRoot(root, rows);
    return;
  }
  before?.end();
  armed = armPress(control, root, rows);
}

export function armAtRowMarks(accepts: (mark: Element) => boolean): () => void {
  const armOnMark = (event: Event) => {
    const { target } = event;
    if (target instanceof Element && isRowMark(target) && accepts(target)) armHandOff(target);
  };
  document.addEventListener("click", armOnMark, true);
  document.addEventListener("change", armOnMark, true);
  return () => {
    document.removeEventListener("click", armOnMark, true);
    document.removeEventListener("change", armOnMark, true);
  };
}

export function armOnPress(event: SyntheticEvent, rows?: () => readonly Element[]): void {
  const pressed = event.nativeEvent;
  if (pressed instanceof KeyboardEvent) {
    const { key, target } = pressed;
    if (!(target instanceof Element) || inputMethodKey(pressed)) return;
    if (key === "Enter" || (key === " " && !takesText(target))) {
      armHandOff(target, event.currentTarget, rows);
    }
    return;
  }
  if (isPress(pressed)) armHandOff(pressed.target, event.currentTarget, rows);
}

export const ARM_ON_PRESS = {
  onChangeCapture: armOnPress,
  onClickCapture: armOnPress,
  onKeyDownCapture: armOnPress,
} as const;

const pressOfHandle = Symbol("press of a write");

interface PressHandle {
  readonly [pressOfHandle]: WeakRef<ArmedPress>;
}

const handleOfPress = new WeakMap<ArmedPress, PressHandle>();

export type WritePress = PressHandle | null;

function pressOf(handle: WritePress): ArmedPress | null {
  return handle?.[pressOfHandle].deref() ?? null;
}

export function pressOfWrite(): WritePress {
  if (armed === null) return null;
  let handle = handleOfPress.get(armed);
  if (handle === undefined) {
    handle = { [pressOfHandle]: new WeakRef(armed) };
    handleOfPress.set(armed, handle);
  }
  return handle;
}

export function holdHandOff(press?: WritePress): () => void {
  const held = press === undefined ? armed : pressOf(press);
  return held === null ? () => undefined : held.hold();
}

export function actionWriteBegins(press: WritePress): void {
  pressOf(press)?.wrote();
}

function sightOfFocused(element: HTMLElement): Sight {
  const sight: Sight = { boxes: clippingBoxes(element), element, scrolls: null, seen: true };
  readSight(sight);
  return sight;
}

function armPress(
  control: Element,
  root: Element | undefined,
  rows: (() => readonly Element[]) | undefined
): ArmedPress {
  const heldBefore = isHeld(control);
  const madeIn = control.closest(PRESS_REGION) ?? control.closest("main");
  const roots = new Set<Element>();
  const heldAtArm = new Set<Element>();
  let markedList: Element | null = null;
  let namedRows: readonly Element[] = [];
  let markedRows: () => readonly Element[] = () => [];
  const heldInList = new Set<Element>();
  const addRoot = (added: Element, rowsOfBar?: () => readonly Element[]) => {
    if (roots.has(added)) return;
    let covered = false;
    for (const each of roots) covered ||= each.contains(added);
    roots.add(added);
    if (!covered) for (const held of added.querySelectorAll(HELD)) heldAtArm.add(held);
    if (markedList !== null || !added.matches(SELECTION_BAR)) return;
    markedRows = barSelections.get(added) ?? markedRows;
    markedList = markedListAround(added, markedRows());
    namedRows = rowsOfBar?.() ?? [];
    for (const list of [markedList, ...namedRows]) {
      for (const held of list?.querySelectorAll(HELD) ?? []) heldInList.add(held);
    }
  };
  if (root !== undefined) addRoot(root, rows);
  const holds = (pressed: Element) => {
    if (!heldBefore && heldControl(control)?.contains(pressed) === true) return true;
    const held = heldControl(pressed);
    if (held === null) return false;
    if (!heldAtArm.has(held)) {
      for (const each of roots) {
        if (each.contains(held)) return true;
      }
    }
    if (heldInList.has(held)) return false;
    const marked = markedRows();
    return (
      (markedList?.contains(held) === true &&
        rowsAround(held).some((row) => marked.includes(row))) ||
      namedRows.some((row) => row.contains(held) && marked.includes(row))
    );
  };
  let ending: (() => void) | null = null;
  let late = false;
  let answerBegun = false;
  let pastBound = false;
  let tabbing = false;
  let pointed: Element | null = null;
  let frame = 0;
  let over = false;
  let watching = false;
  const answers = new Set<object>();
  let changed = () => read();
  const watcher = new MutationObserver(() => changed());
  const writeOut = () =>
    answers.size > 0 || (!late && !answerBegun && !heldBefore && isHeld(control));
  const read = () => {
    if (answers.size > 0) answerBegun = true;
    if (answerBegun || late || heldBefore) {
      watcher.disconnect();
      watching = false;
    } else if (!watching) {
      watching = true;
      watcher.observe(document.body, {
        attributeFilter: ["aria-disabled", "disabled"],
        childList: true,
        subtree: true,
      });
    }
    if (writeOut()) {
      ending?.();
      ending = null;
      return;
    }
    ending ??= afterComponents(end);
  };
  const look = () => {
    frame = 0;
    const watched = press.sight;
    if (over || watched === null || !watched.element.isConnected || !rendered(watched.element)) {
      return;
    }
    readSight(watched);
    frame = window.requestAnimationFrame(look);
  };
  const noteFocused = (element: Element) => {
    press.note = { element, region: element.closest(PRESS_REGION) };
    if (!(element instanceof HTMLElement) || press.sight?.element === element) return;
    press.sight = sightOfFocused(element);
    if (frame === 0) frame = window.requestAnimationFrame(look);
  };
  const settleTab = (landing: Element | null) => {
    if (!tabbing) return;
    tabbing = false;
    if (landing === null || madeIn?.contains(landing) !== true) end();
  };
  const takeFocusFrom = (from: EventTarget | null) => {
    if (press.takenFrom !== null || !(from instanceof Element)) return;
    if (from !== document.body && from.isConnected) press.takenFrom = from;
  };
  const blankInBar = (pressed: Element): boolean => {
    if (!writeOut() || pastBound) return false;
    for (const each of roots) {
      if (each.matches(SELECTION_BAR) && each.contains(pressed)) {
        const hit = pressed.closest(ROW_CONTROL);
        return hit === null || !each.contains(hit);
      }
    }
    return false;
  };
  const onPointer = ({ target }: PointerEvent) => {
    if (
      !(
        target instanceof Element &&
        (control.contains(target) || holds(target) || blankInBar(target))
      )
    ) {
      end();
    } else if (control.contains(target) || blankInBar(target)) {
      pointed = null;
    } else {
      pointed = target;
      takeFocusFrom(document.activeElement);
    }
  };
  const onKey = (event: KeyboardEvent) => {
    pointed = null;
    if (!isPress(event) || LONE_MODIFIERS[event.key] === true) return;
    const { key, target } = event;
    if (key === "Tab") {
      if (madeIn !== null && writeOut()) tabbing = true;
      else end();
    } else if (!control.contains(target) && !holds(target)) {
      end();
    }
  };
  const onKeyUp = (event: KeyboardEvent) => {
    if (event.key === "Tab") settleTab(document.activeElement);
  };
  const onFocus = (event: globalThis.FocusEvent) => {
    const { relatedTarget, target } = event;
    if (!(target instanceof Element)) return;
    settleTab(target);
    if (armed !== press) return;
    noteFocused(target);
    const pressed = pointed;
    pointed = null;
    if (pressed !== null && target.contains(pressed)) return;
    if (!control.contains(target) && holds(target)) takeFocusFrom(relatedTarget);
    else press.takenFrom = null;
  };
  const end = () => {
    if (over) return;
    over = true;
    changed = () => undefined;
    watcher.disconnect();
    window.clearTimeout(deadline);
    window.clearTimeout(bound);
    ending?.();
    window.cancelAnimationFrame(frame);
    document.removeEventListener("pointerdown", onPointer, true);
    document.removeEventListener("keydown", onKey, true);
    document.removeEventListener("keyup", onKeyUp, true);
    document.removeEventListener("focusin", onFocus, true);
    if (armed === press) armed = null;
  };
  const press: ArmedPress = {
    addRoot,
    blankInBar,
    control,
    end,
    hold: () => {
      if (over) return () => undefined;
      const hold = {};
      answers.add(hold);
      changed();
      return () => {
        if (answers.delete(hold)) changed();
      };
    },
    holds,
    note: null,
    roots,
    sight: null,
    takenFrom: null,
    wrote: () => {
      if (over || pastBound) return;
      window.clearTimeout(bound);
      bound = window.setTimeout(atBound, ACTION_BOUND_MS);
    },
    yieldsTo: null,
  };
  const deadline = window.setTimeout(() => {
    late = true;
    changed();
  }, SEND_DEADLINE_MS);
  const atBound = () => {
    if (over) return;
    pastBound = true;
    changed = () => undefined;
    watcher.disconnect();
    ending?.();
    ending = afterComponents(end);
  };
  let bound = window.setTimeout(atBound, ACTION_BOUND_MS);
  document.addEventListener("pointerdown", onPointer, true);
  document.addEventListener("keydown", onKey, true);
  document.addEventListener("keyup", onKeyUp, true);
  document.addEventListener("focusin", onFocus, true);
  const focused = document.activeElement;
  if (focused !== null && focused !== document.body) noteFocused(focused);
  read();
  return press;
}

function pressRegionOf(element: Element): Element | null {
  const note = armed?.note ?? null;
  if (!element.isConnected && note?.element === element) return note.region;
  return element.closest(PRESS_REGION);
}

function pressPlaces(element: Element): Element[] {
  const places: Element[] = [element, ...rowsAround(element)];
  const region = pressRegionOf(element);
  if (region !== null) places.push(region);
  return places;
}

export function causedByReader(element: Element): boolean {
  return armed !== null && pressPlaces(element).some((place) => pressMadeIn(place));
}

export function pressMadeIn(place: Element): boolean {
  const press = armed;
  if (press === null) return false;
  if (place.contains(press.control)) return true;
  for (const root of press.roots) {
    if (place.contains(root)) return true;
  }
  return false;
}

export function pressArmed(): boolean {
  return armed !== null;
}

export function repeatTookFocusFrom(place: Element): boolean {
  const from = armed?.takenFrom ?? null;
  return from !== null && place.contains(from);
}

export function pressIsArmedOwn(target: EventTarget | null): boolean {
  return (
    armed !== null &&
    target instanceof Element &&
    (armed.control.contains(target) || armed.holds(target))
  );
}

export function pressOnRowMark(): boolean {
  return armed?.control.isConnected === true && isRowMark(armed.control);
}

export function yieldMarkPressTo(landingOwed: () => boolean): void {
  if (armed !== null && pressOnRowMark()) armed.yieldsTo = landingOwed;
}

interface Spot {
  readonly next: Node | null;
  readonly node: Node;
  readonly parent: Node;
  readonly previous: Node | null;
}

function spotsOf(element: Element, within: Element): Spot[] {
  const spots: Spot[] = [];
  let node: Node = element;
  for (let parent = node.parentNode; parent !== null && node !== within; parent = node.parentNode) {
    spots.push({ next: node.nextSibling, node, parent, previous: node.previousSibling });
    node = parent;
  }
  return spots;
}

function rowsIn(spots: readonly Spot[]): Element[] {
  const rows: Element[] = [];
  for (const { node } of spots) {
    if (node instanceof Element && node.matches(ROW_SELECTOR)) rows.push(node);
  }
  return rows;
}

function goneFrom(spot: Spot, within: Element): boolean {
  return !spot.node.isConnected && spot.parent.isConnected && within.contains(spot.parent);
}

const ROW_CONTROL = [
  ...["a[href]", SUMMARY, ...FORM_FIELDS].map((tag) => `${tag}${IN_TAB_ORDER}`),
  TAB_STOP,
].join(", ");

function rowControls(row: Element): Element[] {
  const inside = [...row.querySelectorAll(ROW_CONTROL)];
  return row.matches(ROW_CONTROL) ? [row, ...inside] : inside;
}

function placeOfRemoval(controls: readonly Element[], spot: Spot): number {
  const next = spot.next?.isConnected ? spot.next : null;
  const through = spot.previous?.isConnected ? spot.previous : spot.parent;
  let index = 0;
  for (const control of controls) {
    const before =
      next === null
        ? through.contains(control) ||
          control.compareDocumentPosition(through) & Node.DOCUMENT_POSITION_FOLLOWING
        : control.compareDocumentPosition(next) & Node.DOCUMENT_POSITION_FOLLOWING;
    if (!before) break;
    index += 1;
  }
  return index;
}

export function controlsLikeRow(row: Element, control: Element, from: Element): HTMLElement[] {
  const controls = focusableIn(row).filter(rendered);
  const first = controls[0];
  if (first === undefined) return [];
  const same = rowControls(row)[rowControls(from).indexOf(control)];
  const alike =
    same instanceof HTMLElement &&
    same !== first &&
    controls.includes(same) &&
    same.tagName === control.tagName &&
    same.getAttribute("role") === control.getAttribute("role");
  return alike ? [same, first] : [first];
}

export function focusNoScroll(target: HTMLElement): boolean {
  target.focus({ preventScroll: true });
  return document.activeElement === target;
}

export function focusOwnStop(region: HTMLElement): void {
  if (!region.hasAttribute("tabindex")) region.tabIndex = -1;
  focusNoScroll(region);
}

function walkBack(
  controls: readonly HTMLElement[],
  index: number,
  atPlace: (control: Element) => boolean
): HTMLElement[] {
  return placesFrom(controls, index, atPlace).filter((control) => !takesText(control));
}

export function inSightNow(element: Element, clips: Map<Element, boolean>): boolean {
  return inSight(element, clippingBoxes(element, clips));
}

export function inSightWhole(element: Element, clips: Map<Element, boolean>): boolean {
  return liesWithin(boxOf(element), sightOf(clippingBoxes(element, clips)));
}

function placeLeft(
  lost: { readonly element: Element; readonly index: number; readonly spots: readonly Spot[] },
  within: Element,
  controls: readonly Element[]
): number {
  if (lost.element.isConnected) return countBefore(controls, lost.element);
  const spot = lost.spots.find((each) => goneFrom(each, within));
  return spot === undefined ? lost.index : placeOfRemoval(controls, spot);
}
