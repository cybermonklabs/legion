import { isPopupStop } from "@legion/design/ui";
import {
  type FocusEvent,
  type RefObject,
  type SyntheticEvent,
  useLayoutEffect,
  useRef,
} from "react";

import { REQUEST_DEADLINE_MS } from "../api/client";
import { SEND_DEADLINE_MS } from "../features/writes/keyed-write";
import { inputMethodKey } from "../hooks/inputMethodKey";
import { commitsOnBlur, takesText } from "../hooks/keymap";
import { MODIFIER_KEYS } from "../lib/modifier-keys";
import {
  moveTheBox,
  placeInView,
  thePageLeftItThereSince,
  thePagesOwnScrollCount,
  watchPageScroll,
} from "../lib/readers-place";
import { focusOnDocument } from "../lib/roving";
import { afterComponents } from "./after-components";
import { CONTROL } from "./control-names";
import { PANEL_ATTRIBUTE } from "./panel-attribute";
import { ROW_SELECTOR } from "./row-marker";

const FORM_FIELDS = ["button", "textarea", "input", "select"];

const IN_TAB_ORDER = ':not([tabindex="-1"])';

const TAB_STOP = `[tabindex]:not(:disabled)${IN_TAB_ORDER}`;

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

export function removalOf(
  element: Node,
  records: readonly MutationRecord[]
): MutationRecord | undefined {
  let left = element;
  let removal: MutationRecord | undefined;
  for (const record of records) {
    for (const removed of record.removedNodes) {
      if (!removed.contains(element) && !removed.contains(left)) continue;
      left = record.target;
      removal = record;
      break;
    }
  }
  return removal;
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

function regionPlaceOf(region: HTMLElement | null, element: Element): RegionPlace | null {
  if (region === null || region.matches("html, body") || !region.contains(element)) return null;
  return { index: placeIn(region, element).index, region, spots: spotsOf(element, region) };
}

const PART = "section, form, article, ul, ol, table, [role='tabpanel']";

function partOf(spots: readonly Spot[], region: HTMLElement): HTMLElement {
  const parent = spots.find((spot) => goneFrom(spot, region))?.parent;
  const part = parent instanceof Element ? parent.closest<HTMLElement>(PART) : null;
  return part !== null && region.contains(part) ? part : region;
}

const ACTS_AT_ONCE = [
  "[data-acts-at-once]",
  "[type='submit']",
  "form button:not([type])",
  "select",
  "input[type='checkbox']",
  "input[type='radio']",
  "[role='switch']",
  "[role='checkbox']",
  "[role='radio']",
].join(", ");

export function actsAtOnce(control: HTMLElement): boolean {
  return control.matches(ACTS_AT_ONCE);
}

export function isIdle(control: HTMLElement): boolean {
  return !takesText(control) && !actsAtOnce(control);
}

const FOCUS_STOP = "data-focus-stop";

function stopAt(part: HTMLElement): void {
  if (part.hasAttribute("tabindex")) {
    handTo(part);
    return;
  }
  part.tabIndex = -1;
  part.setAttribute(FOCUS_STOP, "");
  const left = () => {
    if (document.activeElement === part) return;
    part.removeEventListener("blur", left);
    part.removeAttribute("tabindex");
    part.removeAttribute(FOCUS_STOP);
  };
  part.addEventListener("blur", left);
  if (!handTo(part)) left();
}

function walkBackInRegion(
  element: Element,
  around: RegionPlace,
  way = wayBackOfError.get(element),
  accept: (control: HTMLElement) => boolean = () => true
): HTMLElement | null {
  const { region, spots } = around;
  if (way instanceof HTMLElement) return landAtError(way, region);
  if (!present(region)) return null;
  const drawn = drawnIn(region);
  const index = placeLeft({ ...around, element }, region, drawn);
  const back = walkBack(drawn, index, spots, region);
  const part = way === undefined ? region : partOf(spots, region);
  let landed: HTMLElement | null = null;
  if (way === undefined) landed = landFirstInSight(back.filter(accept));
  else if (way === "search") {
    const inPart = [...back, ...drawn.slice(index)].filter((control) => part.contains(control));
    landed = landFirstInSight(inPart.filter(isIdle)) ?? landFirstInSight(back.filter(isIdle));
  }
  return landed ?? stopOn(part, region);
}

function stopOn(part: HTMLElement, region: HTMLElement): HTMLElement | null {
  if (part === region) focusOwnStop(region);
  else stopAt(part);
  return document.activeElement === part ? part : null;
}

const ERROR_LINK = "[data-error-link]";

function landAtError(line: HTMLElement, region: HTMLElement): HTMLElement | null {
  if (!present(region) || !rendered(line)) return null;
  const own = line.closest<HTMLElement>(PART);
  const part = own !== null && region.contains(own) ? own : region;
  const link = part.querySelector<HTMLElement>(ERROR_LINK);
  if (link !== null && handTo(link)) return link;
  const drawn = drawnIn(region);
  const before = drawn.slice(0, countBefore(drawn, line)).reverse();
  const clips = new Map<Element, boolean>();
  const landing =
    before.find(
      (control) =>
        part.contains(control) && isIdle(control) && inSightNow(control, clips) && handTo(control)
    ) ?? stopOn(part, region);
  if (landing !== null) {
    standsForError.set(landing, line);
    if (landing !== region) errorGoes(landing);
  }
  return landing;
}

function regionAround(element: Element): HTMLElement | null {
  return (
    element.closest<HTMLElement>(PRESS_REGION) ??
    element.closest("main") ??
    element.closest<HTMLElement>(SIDE_LANDMARK)
  );
}

export function returnFromPlaceOf(
  opener: HTMLElement,
  { partOnly = false }: { partOnly?: boolean } = {}
): (within?: Element | null, accept?: (control: HTMLElement) => boolean) => boolean {
  const places: RegionPlace[] = [];
  for (
    let element: HTMLElement | null = opener.parentElement;
    element !== null;
    element = element.parentElement
  ) {
    if (!element.matches(`${PRESS_REGION}, main, ${SIDE_LANDMARK}`)) continue;
    const place = regionPlaceOf(element, opener);
    if (place !== null) places.push(place);
  }
  return (within = null, accept) => {
    const place = places.find(
      ({ region }) => present(region) && (within === null || within.contains(region))
    );
    const way = partOnly ? "part" : wayBackOfError.get(opener);
    return place !== undefined && walkBackInRegion(opener, place, way, accept) !== null;
  };
}

type FocusLossReader = () => boolean;
const focusLossOwners = new WeakMap<Element, FocusLossReader>();

export function useFocusLossOwner(
  container: { readonly current: Element | null },
  read: FocusLossReader
): void {
  const registered = useRef<Element | null>(null);
  useLayoutEffect(() => {
    const element = container.current;
    if (registered.current !== null && registered.current !== element) {
      focusLossOwners.delete(registered.current);
    }
    registered.current = element;
    if (element !== null) focusLossOwners.set(element, read);
  });
  useLayoutEffect(
    () => () => {
      if (registered.current !== null) focusLossOwners.delete(registered.current);
      registered.current = null;
    },
    []
  );
}

export function focusLossOwnerOf(control: Element): FocusLossReader | null {
  let owners: Element[] | null = null;
  for (let element: Element | null = control; element !== null; element = element.parentElement) {
    if (!focusLossOwners.has(element)) continue;
    owners ??= [];
    owners.push(element);
  }
  if (owners === null) return null;
  return () =>
    !control.isConnected && owners.some((owner) => focusLossOwners.get(owner)?.() === true);
}

export function useFocusPlace(
  containerOf: (element: Element) => Element | null,
  fallback: (container: Element, index: number) => HTMLElement | null,
  stopOf?: (container: Element) => HTMLElement | null,
  releases?: (container: Element) => boolean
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
    const scrolledAway = !held.element.isConnected && focusLost() && outOfSight(held.element);
    if (!(scrolledAway || lostInSight(held.element)) || releases?.(held.container) === true) {
      place.current = null;
      return;
    }
    const press = armed;
    if (press === null || !causedByReader(held.element)) {
      place.current = null;
      return;
    }
    if (press.yieldsTo?.() === true) return;
    place.current = null;
    if (scrolledAway) {
      if (held.around !== null) walkBackInRegion(held.element, held.around, "part");
      return;
    }
    let walked: HTMLElement[] = [];
    if (held.container.isConnected) {
      const controls = focusableIn(held.container);
      walked = walkBack(
        controls,
        placeLeft(held, held.container, controls),
        held.spots,
        held.container
      );
    }
    const fallbackControl = fallback(held.container, held.index);
    const candidates =
      fallbackControl === null || takesText(fallbackControl)
        ? walked
        : [...walked, fallbackControl];
    const named = stopOf?.(held.container) ?? null;
    const stop = named !== null && present(named) ? named : null;
    let target: HTMLElement | null;
    walking = true;
    try {
      target =
        candidates.length === 0 && stop === null
          ? held.around === null
            ? null
            : walkBackInRegion(held.element, held.around)
          : landFirstInSight(candidates);
      if (target === null && (candidates.length > 0 || stop !== null)) {
        const region = stop ?? handOffRegionOf(held);
        if (region !== null) {
          focusOwnStop(region);
          if (document.activeElement === region) target = region;
        }
      }
    } finally {
      walking = false;
    }
    if (target === null || armed !== press) return;
    press.keepRedraw(target);
    if (held.element === press.control) press.follow(target);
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
      around: regionPlaceOf(handOffRegionAround(container), element),
      container,
      element,
      index: counted ? index : (carried?.index ?? -1),
      portal: null,
      spots: spotsOf(element, container),
    };
  };
}

function handOffHeldControl(control: Element, place: RegionPlace, partOnly = false): boolean {
  if (!control.isConnected && place.region.matches(SELECTION_BAR)) return false;
  const press = armed;
  if (
    press !== null &&
    focusOnDocument() &&
    causedByReader(control) &&
    (partOnly || !outOfSight(control)) &&
    press.yieldsTo?.() !== true
  ) {
    const handle = handleOfPress.get(press);
    if (handle !== undefined) handle.placingIn = place.region;
    let landing: HTMLElement | null;
    try {
      landing = walkBackInRegion(control, place, partOnly ? "part" : wayBackOfError.get(control));
    } finally {
      if (handle !== undefined) handle.placingIn = undefined;
    }
    if (landing !== null && armed === press && isHeld(landing)) press.keepRedraw(landing);
    if (landing !== null && armed === press) press.follow(landing);
    if (landing !== null && handle !== undefined) {
      const mark = { region: new WeakRef(place.region), target: new WeakRef(landing) };
      handle.landing = mark;
      landing.addEventListener(
        "focusout",
        () => {
          if (handle.landing === mark) handle.landing = undefined;
        },
        { once: true }
      );
    }
    return landing !== null;
  }
  return false;
}

export const DIALOG = `[role="dialog"], [${PANEL_ATTRIBUTE}]`;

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

const MARK = 'input[type="checkbox"]:not([aria-hidden="true"]), [role="checkbox"]';

function rowMarkAt(element: Element): Element | null {
  const mark = element.closest(MARK);
  return mark !== null && mark.closest(ROW_SELECTOR) !== null ? mark : null;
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

const dialogOpeners = new WeakMap<Element, () => Element | null>();

export function registerDialogOpener(dialog: Element, read: () => Element | null): void {
  dialogOpeners.set(dialog, read);
}

export function forgetDialogOpener(dialog: Element): void {
  dialogOpeners.delete(dialog);
}

function dialogOpenerAround(element: Element): Element | null {
  for (let around: Element | null = element; around !== null; around = around.parentElement) {
    const read = dialogOpeners.get(around);
    if (read !== undefined) return read();
  }
  return null;
}

function panelTriggerOf(control: Element | null): Element | null {
  const panel = control?.closest(`[${PANEL_ATTRIBUTE}]`);
  if (panel == null || panel.id === "") return control;
  return document.querySelector(`[aria-controls~="${CSS.escape(panel.id)}"]`) ?? control;
}

function dialogOpenersOf(element: Element): Element[] {
  const openers: Element[] = [];
  let opener = panelTriggerOf(dialogOpenerAround(element));
  while (opener !== null && !openers.includes(opener)) {
    openers.push(opener);
    opener = panelTriggerOf(dialogOpenerAround(opener));
  }
  return openers;
}

export function controlBehind(root: Element | null, element: Element | null): Element | null {
  if (root === null || element === null || root.contains(element)) return element;
  return dialogOpenersOf(element).find((opener) => root.contains(opener)) ?? element;
}

export function focusedControlFor(root: Element): Element | null {
  return controlBehind(root, panelTriggerOf(document.activeElement));
}

const SELECTION_BAR = `[data-control="${CONTROL.selectionBar}"]`;

const PRESS_REGION = `${DIALOG}, ${SELECTION_BAR}`;

const SIDE_LANDMARK = "aside, nav";

function rendered(element: Element): boolean {
  return element.closest("[hidden]") === null && element.getClientRects().length > 0;
}

function drawnIn(region: Element): HTMLElement[] {
  const boundary = region.matches(SELECTION_BAR) ? PRESS_REGION : DIALOG;
  return focusableIn(region).filter(
    (control) => (control.closest(boundary) ?? region) === region && rendered(control)
  );
}

export function present(region: Element): boolean {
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

let handedTo: Element | null = null;

function handTo(element: HTMLElement): boolean {
  handedTo = element;
  return focusNoScroll(element);
}

export function isHandedFocus(element: Node | null): boolean {
  return element !== null && element === handedTo;
}

function land(element: HTMLElement, show: () => void): boolean {
  if (!handTo(element)) return false;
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

export function landFirstInSight(candidates: readonly HTMLElement[]): HTMLElement | null {
  const clips = new Map<Element, boolean>();
  return (
    candidates.find(
      (candidate) =>
        inSightNow(candidate, clips) && land(candidate, () => showWhole(candidate, clips, true))
    ) ?? null
  );
}

export function landWhole(element: HTMLElement): boolean {
  const clips = new Map<Element, boolean>();
  return land(element, () => showWhole(element, clips, false));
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

export function keepFocusThroughRedraw(press: WritePress, target: HTMLElement): void {
  if (armed === null || pressOf(press) !== armed) return;
  armed.keepRedraw(target);
  armed.follow(target);
}

export function stopFollowing(press: WritePress): void {
  pressOf(press)?.unfollow();
}

export function focusPanelOnPress(panel: HTMLElement | null, target: EventTarget): void {
  if (panel === null || panel.contains(document.activeElement)) return;
  if (target instanceof Node && panel.contains(target)) focusNoScroll(panel);
}

export function focusOnPressLandingFrom(dialog: HTMLElement): boolean {
  const press = armed;
  const landing = press?.redraw;
  return (
    landing != null &&
    landing === document.activeElement &&
    landing.isConnected &&
    !dialog.contains(landing) &&
    (press?.regionAtArm === dialog || pressMadeIn(dialog))
  );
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

const CLIPPING_OVERFLOW: Record<string, true> = {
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

export function roomOver(element: Element): number {
  return boxOf(element).bottom - sightOf(clippingBoxes(element)).top;
}

export function boxInSight(box: DOMRect, inside: Node): DOMRect | null {
  const nearest = inside instanceof HTMLElement ? inside : inside.parentElement;
  return meets(box, sightOf(clippingBoxesFrom(nearest))) ? box : null;
}

interface Sight {
  readonly boxes: readonly Element[];
  readonly element: HTMLElement;
  scrolls: number[] | null;
  pageScrolls: number;
  stood: { readonly left: number; readonly top: number };
  length: number;
  seen: boolean;
}

function lengthOf(boxes: readonly Element[]): number {
  let length = 0;
  for (const { scrollHeight, scrollWidth } of [document.documentElement, ...boxes]) {
    length += scrollHeight + scrollWidth;
  }
  return length;
}

function carriedByScroll(scrolls: readonly number[], watched: Sight): boolean {
  const { boxes, element, stood } = watched;
  if (lengthOf(boxes) !== watched.length) return false;
  let across = window.scrollX - (scrolls[0] ?? 0);
  // Not the reader's place: the offsets `saveScrolls` kept, compared to tell which way a scroll moved.
  let down = window.scrollY - (scrolls[1] ?? 0);
  let at = 2;
  for (const box of boxes) {
    across += box.scrollLeft - (scrolls[at] ?? 0);
    down += box.scrollTop - (scrolls[at + 1] ?? 0);
    at += 2;
  }
  const { left, top } = element.getBoundingClientRect();
  return across * (left - stood.left) < 0 || down * (top - stood.top) < 0;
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
  const { left, top } = watched.element.getBoundingClientRect();
  watched.scrolls = scrolls;
  watched.stood = { left, top };
  watched.length = lengthOf(watched.boxes);
  watched.pageScrolls = thePagesOwnScrollCount();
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

function movedByThePage(scrolls: readonly number[], watched: Sight): boolean {
  const mark = watched.pageScrolls;
  // Not the reader's place: the offsets `saveScrolls` kept, compared to tell that a scroll moved.
  const windowMoved = window.scrollX !== scrolls[0] || window.scrollY !== scrolls[1];
  if (windowMoved && !thePageLeftItThereSince(null, mark)) return false;
  let at = 2;
  for (const box of watched.boxes) {
    const moved = box.scrollLeft !== scrolls[at] || box.scrollTop !== scrolls[at + 1];
    if (moved && !(box instanceof HTMLElement && thePageLeftItThereSince(box, mark))) return false;
    at += 2;
  }
  return true;
}

function readSight(watched: Sight): void {
  const { scrolls } = watched;
  if (
    inSight(watched.element, watched.boxes) ||
    (scrolls !== null && stillAt(scrolls, watched.boxes))
  ) {
    saveScrolls(watched);
    watched.seen = true;
    return;
  }
  if (scrolls === null) {
    watched.seen = true;
    return;
  }
  const pageScrolled = thePagesOwnScrollCount() !== watched.pageScrolls;
  if (
    watched.seen &&
    (pageScrolled ? movedByThePage(scrolls, watched) : !carriedByScroll(scrolls, watched))
  ) {
    saveScrolls(watched);
    return;
  }
  watched.seen = false;
}

export function outOfSight(element: Element): boolean {
  const watched = armed?.sight ?? null;
  return watched?.element === element && !watched.seen;
}

export function lostInSight(element: Element): boolean {
  return (
    !element.isConnected &&
    focusLost() &&
    !outOfSight(element) &&
    wayBackOfError.get(element) !== "part"
  );
}

export function focusedOutOfSight(): boolean {
  const watched = armed?.sight ?? null;
  return watched !== null && !watched.seen;
}

export const HELD = '[aria-disabled="true"], :disabled';

const NATIVE_INTERACTIVE = [
  "a[href]",
  "audio[controls]",
  "button",
  "details",
  "embed",
  "iframe",
  "img[usemap]",
  'input:not([type="hidden"])',
  "label",
  "select",
  "textarea",
  "video[controls]",
].join(", ");

function nativePressTarget(target: Element): Element {
  const nearest = target.closest(NATIVE_INTERACTIVE);
  return nearest instanceof HTMLLabelElement ? (nearest.control ?? target) : target;
}

function isPress(event: Event): event is Event & { readonly target: Element } {
  const { target } = event;
  if (!(target instanceof Element)) return false;
  if (target.matches('input[type="checkbox"][aria-hidden="true"]')) return false;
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

export const ACTION_BOUND_MS = SEND_DEADLINE_MS + REQUEST_DEADLINE_MS;

interface ArmedPress {
  readonly addRoot: (root: Element, rows?: () => readonly Element[]) => void;
  readonly blankInBar: (pressed: Element) => boolean;
  readonly control: Element;
  readonly end: () => void;
  readonly endedAt: () => number | null;
  readonly follow: (landing: Element) => void;
  readonly followed: Element | null;
  readonly hold: () => () => void;
  readonly beginWrite: () => () => void;
  readonly keepers: Keepers;
  readonly keepRedraw: (target: HTMLElement) => void;
  readonly redraw: HTMLElement | null;
  readonly renewEnd: () => void;
  readonly resolveHeldLoss: (control: Element) => HeldControlLoss;
  readonly holds: (pressed: Element) => boolean;
  left: Element | null;
  note: { readonly element: Element; readonly region: Element | null } | null;
  readonly placesAtArm: WeakSet<Element>;
  readonly regionAtArm: Element | null;
  readonly roots: ReadonlyMap<Element, (() => readonly Element[]) | undefined>;
  sight: Sight | null;
  takenFrom: Element | null;
  readonly unfollow: () => void;
  readonly wrote: () => void;
  readonly watchControl: () => void;
  yieldsTo: (() => boolean) | null;
}

interface Keepers {
  readonly answers: Set<object>;
  readonly writes: Set<object>;
  changed: () => void;
  wrote: () => void;
}

let armed: ArmedPress | null = null;
let walking = false;

interface FocusGiven {
  readonly back: () => boolean;
  readonly control: HTMLElement;
  readonly error: { readonly line: HTMLElement; stands: boolean } | null;
  readonly path: string;
  readonly sight: Sight;
  readonly until: () => number;
  readonly watching: AbortController;
}

let focusGiven: FocusGiven | null = null;
const wayBackOfError = new WeakMap<Element, "part" | "search" | HTMLElement>();

const standsForError = new WeakMap<Element, HTMLElement>();

export function errorGoes(control: Element, line: HTMLElement | null = null): void {
  if (line !== null) wayBackOfError.set(control, line);
  else if (!wayBackOfError.has(control)) wayBackOfError.set(control, "search");
}

function dropFocusGiven(): void {
  focusGiven?.watching.abort();
  focusGiven = null;
}

function noteFocusGiven(control: HTMLElement, until: () => number): void {
  dropFocusGiven();
  const watching = new AbortController();
  const moved = ({ target }: Event) => {
    if (!(target instanceof Node && control.contains(target))) dropFocusGiven();
  };
  for (const move of ["pointerdown", "focusin"]) {
    document.addEventListener(move, moved, { capture: true, signal: watching.signal });
  }
  const sight = sightOfFocused(control);
  const scrolled = () => {
    if (Date.now() > until()) dropFocusGiven();
    else readSight(sight);
  };
  document.addEventListener("scroll", scrolled, {
    capture: true,
    passive: true,
    signal: watching.signal,
  });
  const line = standsForError.get(control);
  focusGiven = {
    back: returnFromPlaceOf(control),
    control,
    error: line?.isConnected ? { line, stands: false } : null,
    path: window.location.pathname,
    sight,
    until,
    watching,
  };
  if (focusGiven.error !== null) passOnWhenGone(focusGiven);
}

function boundAfter(press: ArmedPress): () => number {
  return () => (press.endedAt() ?? Date.now()) + ACTION_BOUND_MS;
}

export const FOCUS_ENDS_WITH_PRESS = { "data-focus-ends-with-press": "" } as const;

function endsWithPress(element: Element): boolean {
  return element.closest("[data-focus-ends-with-press]") !== null;
}

interface FocusedControl {
  readonly control: Element;
  readonly endsWithPress: boolean;
}

interface SavesOfPage {
  endedAt: number;
  lost: FocusedControl | null;
  out: number;
  waiting: (() => void)[];
}

const noSaves = (): SavesOfPage => ({
  endedAt: Number.NEGATIVE_INFINITY,
  lost: null,
  out: 0,
  waiting: [],
});

let lastFocused: FocusedControl | null = null;
let savesOfPage = noSaves();
let typedSinceSave = new WeakSet<Element>();
let enteredSinceTyping = false;
let readerActs = false;
let readerActCount = 0;

export function endSavesOfPage(): void {
  savesOfPage = noSaves();
  if (focusLost()) lastFocused = null;
}

export function afterSavesOfPage(then: () => void): void {
  if (savesOfPage.out === 0) afterComponents(then);
  else savesOfPage.waiting.push(then);
}

function savesHoldUntil({ endedAt, out }: SavesOfPage): number {
  return (out > 0 ? Date.now() : endedAt) + ACTION_BOUND_MS;
}

function lastFocusedStands(): boolean {
  if (lastFocused === null) return false;
  const { control } = lastFocused;
  return control.isConnected && !control.matches(":disabled") && rendered(control);
}

export function controlOfPress(event: Event): HTMLElement | null {
  if (!isPress(event)) return null;
  if (event instanceof KeyboardEvent && MODIFIER_KEYS[event.key] === true) return null;
  const { activeElement } = document;
  return activeElement instanceof HTMLElement && lastFocused?.control === activeElement
    ? activeElement
    : null;
}

export function focusWentWith(control?: Element): boolean {
  if (lastFocused === null || lastFocusedStands()) return false;
  return focusLost() && (control === undefined || lastFocused.control === control);
}

export function focusEndsWithPress(): boolean {
  return lastFocused?.endsWithPress === true;
}

export function focusGoesWithPlace(): boolean {
  const focused = document.activeElement;
  if (focused !== null && !focusLost()) return !endsWithPress(focused);
  if (lastFocused === null || lastFocused.endsWithPress || lastFocusedStands()) return false;
  return savesOfPage.out > 0 || savesOfPage.lost === lastFocused;
}

function isLocked(box: Element): boolean {
  return "readOnly" in box && box.readOnly === true;
}

export interface FocusOfReplaced {
  readonly goes: boolean;
  readonly outOfSight?: boolean;
}

function focusLeftBehind(): boolean {
  const focused = document.activeElement;
  return focused !== null && !focusLost() && !inSightNow(focused, new Map());
}

export function useFocusOfReplaced(failed = false): RefObject<FocusOfReplaced> {
  const replaced = useRef<FocusOfReplaced>({ goes: false });
  replaced.current = {
    goes: focusGoesWithPlace(),
    outOfSight: failed && focusLeftBehind(),
  };
  return replaced;
}

let owedFocus: { readonly acts: number; readonly from: FocusedControl } | null = null;

export function oweFocusOfReplaced({ goes }: FocusOfReplaced): void {
  if (goes && lastFocused !== null && focusLost()) {
    owedFocus = { acts: readerActCount, from: lastFocused };
  }
}

function focusOwed(): boolean {
  return owedFocus?.from === lastFocused && owedFocus?.acts === readerActCount;
}

function pressedControl(target: Element): Element {
  return target.matches(ROW_CONTROL) ? target : (target.closest(ROW_CONTROL) ?? target);
}

export function armHandOff(
  pressed: Element,
  root?: Element,
  rows?: () => readonly Element[]
): void {
  const target = nativePressTarget(pressed);
  const control = pressedControl(target);
  const before = armed;
  if (
    before !== null &&
    (before.control === control || before.holds(target) || before.blankInBar(target))
  ) {
    if (root !== undefined) before.addRoot(root, rows);
    if (before.control === control) before.renewEnd();
    return;
  }
  before?.end();
  armed = armPress(control, { root, rows });
}

export function armHeldControl(control: Element, fromDialog?: HTMLElement): void {
  if (fromDialog === undefined) {
    armHandOff(control);
  } else {
    const from = armed;
    if (from === null || !(from.regionAtArm === fromDialog || pressMadeIn(fromDialog))) return;
    from.end();
    armed = armPress(control, { keepers: from.keepers });
    const handle = handleOfPress.get(from);
    if (handle !== undefined) {
      handle[pressOfHandle] = new WeakRef(armed);
      handleOfPress.set(armed, handle);
    }
  }
  if (armed?.control === control) armed.watchControl();
}

export function armAcceptedHandOff(
  control: Element,
  root?: Element,
  rows?: () => readonly Element[]
): void {
  const left = armed;
  if (
    left !== null &&
    left.control === pressedControl(nativePressTarget(control)) &&
    leftPress(left)
  ) {
    left.end();
    armed = armPress(left.control, {});
    for (const [surrounding, rowsOf] of left.roots) {
      if (surrounding.contains(left.control)) armed.addRoot(surrounding, rowsOf);
    }
  }
  armHandOff(control, root, rows);
}

export function armAcceptedPress(control: Element): void {
  if (!readerActs) typedSinceSave.delete(control);
  armAcceptedHandOff(control);
  if (armed?.control === control) armed.watchControl();
}

export function armPickFrom(trigger: Element): void {
  if (armed === null) armHeldControl(trigger);
  else armed.addRoot(trigger);
}

export function armAtRowMarks(accepts: (mark: Element) => boolean): () => void {
  const armOnMark = (event: Event) => {
    const mark = event.target instanceof Element ? rowMarkAt(event.target) : null;
    if (mark !== null && accepts(mark)) armHandOff(mark);
  };
  document.addEventListener("click", armOnMark, true);
  document.addEventListener("change", armOnMark, true);
  return () => {
    document.removeEventListener("click", armOnMark, true);
    document.removeEventListener("change", armOnMark, true);
  };
}

export function isClickOfArmedField(control: Element, detail: number): boolean {
  const focused = document.activeElement;
  return (
    detail === 0 &&
    focused !== control &&
    control.closest("form")?.contains(focused) === true &&
    pressIsArmedOwn(focused)
  );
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
  if (!isPress(pressed)) return;
  if (pressed instanceof MouseEvent && isClickOfArmedField(pressed.target, pressed.detail)) return;
  armHandOff(pressed.target, event.currentTarget, rows);
}

export const ARM_ON_PRESS = {
  onChangeCapture: armOnPress,
  onClickCapture: armOnPress,
  onKeyDownCapture: armOnPress,
} as const;

const pressOfHandle = Symbol("press of a write");

interface PressHandle {
  [pressOfHandle]: WeakRef<ArmedPress> | null;
  readonly saves: SavesOfPage;
  landing?: { region: WeakRef<HTMLElement>; target: WeakRef<HTMLElement> };
  placingIn?: HTMLElement;
}

const handleOfPress = new WeakMap<ArmedPress, PressHandle>();

export type WritePress = PressHandle | null;

function pressOf(handle: WritePress): ArmedPress | null {
  return handle?.[pressOfHandle]?.deref() ?? null;
}

export function focusOnHeldControlLanding(press: WritePress, surface: Element): boolean {
  const focused = document.activeElement;
  if (focused === null || focused === document.body || !focused.isConnected) return false;
  if (press?.placingIn?.contains(surface) === true) return true;
  const landing = press?.landing;
  return landing?.target.deref() === focused && landing?.region.deref()?.contains(surface) === true;
}

export function pressOfWrite(): WritePress {
  if (armed === null) return null;
  let handle = handleOfPress.get(armed);
  if (handle === undefined) {
    handle = { [pressOfHandle]: new WeakRef(armed), saves: savesOfPage };
    handleOfPress.set(armed, handle);
  }
  return handle;
}

export function pressOfSave(): WritePress {
  if (armed !== null) return pressOfWrite();
  return byThePage ? null : { [pressOfHandle]: null, saves: savesOfPage };
}

let byThePage = false;

export function writtenByThePage<T>(write: () => T): T {
  const outer = byThePage;
  byThePage = true;
  try {
    return write();
  } finally {
    byThePage = outer;
  }
}

export function holdHandOff(press?: WritePress): () => void {
  const held = press === undefined ? armed : pressOf(press);
  return held === null ? () => undefined : held.hold();
}

export function actionWriteBegins(press: WritePress): void {
  pressOf(press)?.wrote();
}

export function pressWriteOut(press: WritePress): () => void {
  return pressOf(press)?.beginWrite() ?? (() => undefined);
}

export function pressSaveStarts(press: WritePress): (landed: boolean) => void {
  if (press !== null && (enteredSinceTyping || readerActs)) typedSinceSave = new WeakSet();
  return pressSaveOut(press);
}

export function pressSaveOut(press: WritePress): (landed: boolean) => void {
  const written = pressWriteOut(press);
  if (press === null) return written;
  const { saves } = press;
  const lossHolds = saves.lost === lastFocused && Date.now() <= savesHoldUntil(saves);
  if (saves.out === 0 && armed === null && !lossHolds && focusLost()) lastFocused = null;
  let out = true;
  saves.out += 1;
  return (landed) => {
    written();
    if (!out) return;
    out = false;
    saves.out -= 1;
    if (landed) saves.endedAt = Date.now();
    if (saves.out > 0) return;
    saves.lost = focusLost() && !lastFocusedStands() ? lastFocused : null;
    const waiting = saves.waiting.splice(0);
    if (saves === savesOfPage) for (const then of waiting) afterComponents(then);
  };
}

export function pressLive(press: WritePress): boolean {
  const held = pressOf(press);
  return held !== null && held === armed && !leftPress(held);
}

type HeldControlLoss = "unhandled" | "handled" | "pending" | "yielded";

export function resolveHeldControlLoss(control: Element): HeldControlLoss {
  return armed?.resolveHeldLoss(control) ?? "unhandled";
}

function sightOfFocused(element: HTMLElement): Sight {
  const sight: Sight = {
    boxes: clippingBoxes(element),
    element,
    pageScrolls: 0,
    scrolls: null,
    length: 0,
    seen: true,
    stood: { left: 0, top: 0 },
  };
  readSight(sight);
  return sight;
}

function watchHeldControl(pressed: Element) {
  let control = pressed;
  let active = false;
  let place: RegionPlace | null = null;
  let readOwner: FocusLossReader | null = null;
  let loss: { result: HeldControlLoss } | null = null;

  const resolve = (lost: Element): HeldControlLoss => {
    if (!active || lost !== control) return "unhandled";
    if (loss !== null) return loss.result;
    const lostPlace = place;
    if (lostPlace === null || (control.isConnected && !control.matches(":disabled"))) {
      return "unhandled";
    }
    if (document.activeElement === control && control.isConnected) return "unhandled";
    const owner = readOwner;
    const resolved: { result: HeldControlLoss } = { result: "pending" };
    loss = resolved;
    place = null;
    readOwner = null;
    if (!focusOnDocument() || !causedByReader(control)) {
      resolved.result = "unhandled";
    } else if (owner?.() === true) {
      resolved.result = focusOnDocument() ? "pending" : "handled";
    } else if (wayBackOfError.get(control) === "part") {
      resolved.result = "unhandled";
    } else if (outOfSight(control)) {
      resolved.result = handOffHeldControl(control, lostPlace, true) ? "handled" : "yielded";
    } else {
      resolved.result = handOffHeldControl(control, lostPlace) ? "handled" : "unhandled";
    }
    return resolved.result;
  };

  const read = () => {
    if (!active) return false;
    if (document.activeElement === control && control.isConnected) {
      if (control.matches(":disabled")) return place !== null || loss?.result === "pending";
      place = regionPlaceOf(regionAround(control), control);
      readOwner = focusLossOwnerOf(control);
      loss = null;
      return false;
    }
    if (!control.isConnected || control.matches(":disabled")) {
      return resolve(control) === "pending";
    }
    place = null;
    readOwner = null;
    loss = null;
    return false;
  };
  const onFocusOut = (event: globalThis.FocusEvent) => {
    if (place !== null && event.target === control) queueMicrotask(read);
  };
  return {
    get active() {
      return active;
    },
    start() {
      active = true;
      read();
      document.addEventListener("focusout", onFocusOut, true);
    },
    stop() {
      active = false;
      place = null;
      readOwner = null;
      loss = null;
      document.removeEventListener("focusout", onFocusOut, true);
    },
    read,
    resolve,
    follow(landing: Element) {
      control = landing;
      place = null;
      readOwner = null;
      loss = null;
      read();
    },
    readSight(watched: Sight) {
      if (place !== null && watched.element === control && control.matches(":disabled")) read();
      else readSight(watched);
    },
    finish(end: () => void) {
      if (read()) {
        return afterComponents(() => {
          read();
          end();
        });
      }
      end();
      return null;
    },
  };
}

function keepThroughRedraw(onSettled: () => void) {
  let target: HTMLElement | null = null;
  let settleRedraw: (() => void) | null = null;
  const stop = () => {
    settleRedraw?.();
    settleRedraw = null;
    target = null;
  };
  return {
    get target() {
      return target;
    },
    keep(landing: HTMLElement) {
      stop();
      target = landing;
    },
    stop,
    read(writeOut: boolean) {
      if (target === null) return;
      if (writeOut && heldControl(target) !== null) {
        settleRedraw?.();
        settleRedraw = null;
      } else {
        settleRedraw ??= afterComponents(() => {
          stop();
          onSettled();
        });
      }
    },
    focusMoved(to: Element) {
      if (target === null || target === to) return false;
      stop();
      return true;
    },
  };
}

let frameLeft: HTMLElement | null = null;
let newActs = 0;
const framesYielding = new WeakMap<HTMLElement, object>();
const landingsAhead = new Set<object>();

export function landingAhead(): () => void {
  const landing = {};
  landingsAhead.add(landing);
  return () => {
    if (landingsAhead.delete(landing) && frameLeft !== null) frameTakesWhatIsLeft();
  };
}

function frameTakesWhatIsLeft(): void {
  afterComponents(() => {
    const frame = frameLeft;
    if (frame === null || armed !== null || landingsAhead.size > 0) return;
    frameLeft = null;
    if (frame.isConnected && focusLost()) focusNoScroll(frame);
  });
}

function frameYieldsToLandings(frame: HTMLElement): void {
  const turn = {};
  const acts = newActs;
  framesYielding.set(frame, turn);
  frame.focus = (options) => {
    if (options !== undefined || newActs !== acts) {
      HTMLElement.prototype.focus.call(frame, options);
      return;
    }
    if (frameLeft === null || !frame.contains(frameLeft)) frameLeft = frame;
    frameTakesWhatIsLeft();
  };
  window.requestAnimationFrame(() => {
    window.requestAnimationFrame(() => {
      if (framesYielding.get(frame) !== turn) return;
      framesYielding.delete(frame);
      Reflect.deleteProperty(frame, "focus");
    });
  });
}

export function endPressOnLeaving(): void {
  armed?.end();
  dropFocusGiven();
}

let pressedPath = "";
const HOLDING_KEYS: readonly string[] = ["Enter", " "];
const pressedOn = new Map<string, EventTarget | null>();

const placeOf = ({ code, key }: KeyboardEvent): string => code || key;

export function keepRepeatsAway(event: KeyboardEvent): void {
  pressedOn.set(placeOf(event), event.target);
}

if (typeof window !== "undefined") {
  window.addEventListener("popstate", () => {
    const path = window.location.pathname;
    if (path !== pressedPath) armed?.end();
  });
  const listen = { capture: true };
  document.addEventListener(
    "focusin",
    ({ target }) => {
      if (target instanceof Element) {
        lastFocused = { control: target, endsWithPress: endsWithPress(target) };
      }
    },
    listen
  );
  document.addEventListener(
    "input",
    ({ target }) => {
      if (!(target instanceof Element && takesText(target))) return;
      typedSinceSave.add(target);
      enteredSinceTyping = false;
      readerActs = false;
    },
    listen
  );
  document.addEventListener(
    "keydown",
    ({ altKey, ctrlKey, key, metaKey, target }) => {
      if (!(target instanceof Element && takesText(target))) return;
      if (key === "Enter") {
        enteredSinceTyping = true;
      } else if (key.length === 1 && !(altKey || ctrlKey || metaKey || isLocked(target))) {
        typedSinceSave.add(target);
        enteredSinceTyping = false;
      }
    },
    listen
  );
  for (const act of ["keydown", "click", "focusout"]) {
    document.addEventListener(
      act,
      ({ type }) => {
        readerActs = true;
        if (type !== "focusout") readerActCount += 1;
        window.setTimeout(() => {
          readerActs = false;
        });
      },
      listen
    );
  }
  document.addEventListener(
    "focusout",
    ({ relatedTarget, target }) => {
      if (relatedTarget === null && target instanceof Element) {
        for (
          let frame = target.closest<HTMLElement>(DIALOG);
          frame !== null;
          frame = frame.parentElement?.closest<HTMLElement>(DIALOG) ?? null
        ) {
          frameYieldsToLandings(frame);
        }
      }
      queueMicrotask(() => {
        if (focusLost() && lastFocusedStands()) lastFocused = null;
      });
    },
    listen
  );
  document.addEventListener(
    "pointerdown",
    () => {
      newActs += 1;
      if (focusLost()) lastFocused = null;
    },
    listen
  );
  window.addEventListener(
    "keydown",
    (event) => {
      const { target } = event;
      const place = placeOf(event);
      const holds = HOLDING_KEYS.includes(event.key);
      if (!event.repeat) {
        newActs += 1;
        if (holds) pressedOn.set(place, target);
        else pressedOn.delete(place);
      } else if (
        (holds || pressedOn.has(place)) &&
        pressedOn.get(place) !== target &&
        !inputMethodKey(event)
      ) {
        event.preventDefault();
        event.stopPropagation();
      }
    },
    true
  );
  window.addEventListener("keyup", (event) => pressedOn.delete(placeOf(event)), true);
}

function armPress(
  control: Element,
  {
    keepers: handedOver,
    root,
    rows,
  }: {
    keepers?: Keepers;
    root?: Element;
    rows?: () => readonly Element[];
  }
): ArmedPress {
  const heldBefore = handedOver === undefined && isHeld(control);
  const madeIn = control.closest(PRESS_REGION) ?? control.closest("main");
  const placesAtArm = new WeakSet<Element>();
  for (const from of [control, ...dialogOpenersOf(control)]) {
    for (let place = from.parentElement; place !== null; place = place.parentElement) {
      placesAtArm.add(place);
    }
  }
  const roots = new Map<Element, (() => readonly Element[]) | undefined>();
  const heldAtArm = new Set<Element>();
  let markedList: Element | null = null;
  let namedRows: readonly Element[] = [];
  let markedRows: () => readonly Element[] = () => [];
  const heldInList = new Set<Element>();
  const addRoot = (added: Element, rowsOfBar?: () => readonly Element[]) => {
    if (roots.has(added)) return;
    let covered = false;
    for (const each of roots.keys()) covered ||= each.contains(added);
    roots.set(added, rowsOfBar);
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
    if (followed !== null && held.contains(followed)) return true;
    if (!heldAtArm.has(held)) {
      for (const each of roots.keys()) {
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
  const keepers: Keepers = handedOver ?? {
    answers: new Set(),
    changed: () => undefined,
    writes: new Set(),
    wrote: () => undefined,
  };
  const held = watchHeldControl(control);
  const redraw = keepThroughRedraw(() => {
    if (writeOut()) changed();
    else end();
  });
  let changed = () => read();
  const watcher = new MutationObserver(() => {
    held.read();
    changed();
  });
  const writeOut = () =>
    keepers.writes.size > 0 ||
    keepers.answers.size > 0 ||
    (!late && !answerBegun && !heldBefore && isHeld(control));
  const read = () => {
    if (keepers.answers.size > 0) answerBegun = true;
    const writing = writeOut();
    redraw.read(writing);
    if (!held.active && (answerBegun || late || heldBefore)) {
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
    if (writing || redraw.target !== null) {
      ending?.();
      ending = null;
      return;
    }
    ending ??= afterComponents(() => {
      ending = held.finish(end);
    });
  };
  const look = () => {
    frame = 0;
    const watched = press.sight;
    if (over || watched === null || !watched.element.isConnected || !rendered(watched.element)) {
      return;
    }
    held.readSight(watched);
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
    for (const each of roots.keys()) {
      if (each.matches(SELECTION_BAR) && each.contains(pressed)) {
        const hit = pressed.closest(ROW_CONTROL);
        return hit === null || !each.contains(hit);
      }
    }
    return false;
  };
  const onPointer = (event: PointerEvent) => {
    const target = event.target instanceof Element ? nativePressTarget(event.target) : null;
    if (target === null || !(control.contains(target) || holds(target) || blankInBar(target))) {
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
    if (!isPress(event) || MODIFIER_KEYS[event.key] === true) return;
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
    const tabbed = tabbing;
    settleTab(target);
    if (armed !== press) return;
    if (redraw.focusMoved(target)) changed();
    const lost = press.note?.element;
    if (
      pointed === null &&
      !tabbed &&
      !walking &&
      lost?.isConnected === false &&
      causedByReader(lost)
    ) {
      press.follow(target);
    }
    noteFocused(target);
    held.read();
    const pressed = pointed;
    pointed = null;
    if (pressed !== null && target.contains(pressed)) return;
    if (
      relatedTarget instanceof Element &&
      relatedTarget.isConnected &&
      !relatedTarget.matches(":disabled") &&
      !leftPress(press) &&
      ownsElement(press, relatedTarget) &&
      !ownsElement(press, target) &&
      !holds(target)
    ) {
      press.left = target;
    }
    if (!control.contains(target) && holds(target)) takeFocusFrom(relatedTarget);
    else press.takenFrom = null;
  };
  const end = () => {
    if (over) return;
    over = true;
    endedAt = Date.now();
    redraw.stop();
    changed = () => undefined;
    watcher.disconnect();
    window.clearTimeout(deadline);
    window.clearTimeout(bound);
    ending?.();
    window.cancelAnimationFrame(frame);
    stopReadingPageScroll();
    document.removeEventListener("pointerdown", onPointer, true);
    document.removeEventListener("keydown", onKey, true);
    document.removeEventListener("keyup", onKeyUp, true);
    document.removeEventListener("focusin", onFocus, true);
    held.stop();
    if (armed === press) armed = null;
    if (frameLeft !== null) frameTakesWhatIsLeft();
  };
  let endedAt: number | null = null;
  let followed: Element | null = null;
  const press: ArmedPress = {
    addRoot,
    blankInBar,
    control,
    end,
    endedAt: () => endedAt,
    follow: (landing) => {
      if (over) return;
      followed = landing;
      held.follow(landing);
      if (landing instanceof HTMLElement) noteFocusGiven(landing, boundAfter(press));
    },
    get followed() {
      return followed;
    },
    hold: () => {
      if (over) return () => undefined;
      const hold = {};
      keepers.answers.add(hold);
      changed();
      return () => {
        if (keepers.answers.delete(hold)) keepers.changed();
      };
    },
    beginWrite: () => {
      if (over || pastBound) return () => undefined;
      const write = {};
      keepers.writes.add(write);
      changed();
      return () => {
        if (!keepers.writes.delete(write)) return;
        keepers.wrote();
        keepers.changed();
      };
    },
    keepers,
    keepRedraw: (target) => {
      if ((late && keepers.writes.size === 0) || pastBound) return;
      redraw.keep(target);
      changed();
    },
    get redraw() {
      return redraw.target;
    },
    renewEnd: () => {
      if (over || pastBound || ending === null) return;
      ending();
      ending = null;
      changed();
    },
    resolveHeldLoss: held.resolve,
    holds,
    left: null,
    note: null,
    placesAtArm,
    regionAtArm: madeIn,
    roots,
    sight: null,
    takenFrom: null,
    unfollow: () => {
      followed = null;
      redraw.stop();
      changed();
    },
    watchControl: () => {
      if (held.active || pastBound) return;
      held.start();
      changed();
    },
    wrote: () => {
      if (over || pastBound) return;
      window.clearTimeout(bound);
      bound = window.setTimeout(atBound, ACTION_BOUND_MS);
    },
    yieldsTo: null,
  };
  keepers.changed = () => changed();
  keepers.wrote = press.wrote;
  const deadline = window.setTimeout(() => {
    late = true;
    if (keepers.writes.size === 0) redraw.stop();
    changed();
  }, SEND_DEADLINE_MS);
  const atBound = () => {
    if (over) return;
    if (keepers.writes.size > 0) return;
    pastBound = true;
    changed = () => undefined;
    watcher.disconnect();
    ending?.();
    ending = afterComponents(end);
  };
  let bound = window.setTimeout(atBound, ACTION_BOUND_MS);
  const stopReadingPageScroll = watchPageScroll((scroller) => {
    const watched = press.sight;
    if (
      over ||
      watched === null ||
      (scroller !== null && !watched.boxes.includes(scroller)) ||
      !watched.element.isConnected ||
      !rendered(watched.element) ||
      watched.element.matches(":disabled")
    ) {
      return;
    }
    readSight(watched);
  });
  document.addEventListener("pointerdown", onPointer, true);
  document.addEventListener("keydown", onKey, true);
  document.addEventListener("keyup", onKeyUp, true);
  document.addEventListener("focusin", onFocus, true);
  pressedPath = window.location.pathname;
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

function madeInPlace(press: ArmedPress, place: Element): boolean {
  if (place.contains(press.control) || press.placesAtArm.has(place)) return true;
  for (const root of press.roots.keys()) {
    if (place.contains(root)) return true;
  }
  return false;
}

function ownsElement(press: ArmedPress, element: Element): boolean {
  return (
    press.redraw === element ||
    press.followed === element ||
    pressPlaces(element).some((place) => madeInPlace(press, place))
  );
}

function leftPress(press: ArmedPress): boolean {
  return press.left !== null && !ownsElement(press, press.left);
}

export function causedByReader(element: Element): boolean {
  const press = armed;
  return press !== null && !leftPress(press) && ownsElement(press, element);
}

function pressOfLostFocus(): ArmedPress | null {
  const lost = armed?.note?.element;
  if (lastFocused === null || lost === undefined || lost.isConnected || !focusLost()) return null;
  return causedByReader(lost) ? armed : null;
}

function landOnError(control: HTMLElement, outOfSight = false): HTMLElement | null {
  if (!control.matches(FOCUSABLE)) {
    const region = regionAround(control);
    return region === null ? null : landAtError(control, region);
  }
  return (outOfSight ? focusNoScroll : landWhole)(control) ? control : null;
}

export function takeFocusOfReplaced(
  control: HTMLElement,
  replaced: FocusOfReplaced,
  land: () => HTMLElement | null = () => landOnError(control, replaced.outOfSight)
): void {
  if (lastFocused !== null && typedSinceSave.has(lastFocused.control)) {
    if (focusLost()) armed?.end();
    return;
  }
  const press = pressOfLostFocus();
  if (press !== null) {
    const landing = land();
    if (landing !== null) press.follow(landing);
    return;
  }
  const saves = savesOfPage;
  if (!(replaced.goes || focusOwed()) || !focusLost() || Date.now() > savesHoldUntil(saves)) return;
  const landing = land();
  if (landing !== null) noteFocusGiven(landing, () => savesHoldUntil(saves));
}

export function passFocusGiven(from: HTMLElement, to: HTMLElement): void {
  const given = focusGiven;
  if (given?.control !== from || document.activeElement !== from) return;
  if (Date.now() <= given.until() && focusNoScroll(to)) noteFocusGiven(to, given.until);
}

export function handFocusOn(
  control: HTMLElement,
  press: WritePress,
  to: () => HTMLElement | null | undefined
): void {
  if (document.activeElement !== control || !pressLive(press)) return;
  queueMicrotask(() => {
    if (control.isConnected || !focusLost()) return;
    const landing = to();
    if (landing != null && landWhole(landing)) pressOf(press)?.follow(landing);
  });
}

function giveFocusOn({ back, control, path, until }: FocusGiven, otherwise?: () => void): void {
  if (control.isConnected || !focusLost()) return;
  if (resolveHeldControlLoss(control) !== "unhandled") return;
  if (path !== window.location.pathname) return;
  if (!back()) otherwise?.();
  const { activeElement } = document;
  if (activeElement instanceof HTMLElement && !focusLost()) noteFocusGiven(activeElement, until);
}

export function giveFocusOnWhenGone(
  press: WritePress,
  control: HTMLElement,
  otherwise: () => void
): void {
  pressOf(press)?.follow(control);
  if (focusGiven?.control === control) passOnWhenGone(focusGiven, otherwise);
}

function passOnWhenGone(from: FocusGiven, otherwise?: () => void): void {
  const watcher = new MutationObserver(() => {
    if (from.control.isConnected) return;
    dropFocusGiven();
    if (from.error?.stands || from.error?.line.isConnected) return;
    if (Date.now() <= from.until()) giveFocusOn(from, otherwise);
  });
  from.watching.signal.addEventListener("abort", () => watcher.disconnect(), { once: true });
  watcher.observe(document.body, { childList: true, subtree: true });
}

export function giveFocusBack(control: HTMLElement, answered: () => boolean): void {
  const from = focusGiven;
  if (from?.error?.line.contains(control)) {
    from.error.stands = !answered();
    return;
  }
  if (from?.control !== control) return;
  dropFocusGiven();
  if (document.activeElement !== control) return;
  const keepsLine = wayBackOfError.get(control) instanceof HTMLElement;
  if (Date.now() > from.until() || !(keepsLine || answered())) return;
  readSight(from.sight);
  const unseen = from.sight.scrolls === null || !from.sight.seen;
  if (unseen && wayBackOfError.has(control)) wayBackOfError.set(control, "part");
  queueMicrotask(() => giveFocusOn(from));
}

export function pressMadeIn(place: Element): boolean {
  const press = armed;
  return press !== null && !leftPress(press) && madeInPlace(press, place);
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

export function waitsForOwnPress(control: Element): boolean {
  return (
    control.matches(HELD) ||
    (armed !== null && armed.keepers.writes.size > 0 && pressIsArmedOwn(control))
  );
}

export function pressOnRowMark(): boolean {
  return armed?.control.isConnected === true && rowMarkAt(armed.control) !== null;
}

export function yieldMarkPressTo(landingOwed: () => boolean): void {
  if (armed !== null && pressOnRowMark()) armed.yieldsTo = landingOwed;
}

export function yieldPressTo(landingOwed: () => boolean): void {
  if (armed !== null) armed.yieldsTo ??= landingOwed;
}

export function pressYields(): boolean {
  return armed?.yieldsTo?.() === true;
}

interface Spot {
  readonly next: Node | null;
  readonly node: Node;
  readonly parent: Node;
  readonly previous: Node | null;
}

function besideNode(node: Node, side: "nextSibling" | "previousSibling"): Node | null {
  let beside = node[side];
  while (beside instanceof Element && isPopupStop(beside)) beside = beside[side];
  return beside;
}

function spotsOf(element: Element, within: Element): Spot[] {
  const spots: Spot[] = [];
  let node: Node = element;
  for (let parent = node.parentNode; parent !== null && node !== within; parent = node.parentNode) {
    const next = besideNode(node, "nextSibling");
    spots.push({ next, node, parent, previous: besideNode(node, "previousSibling") });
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

export function ownStopOf(region: HTMLElement): HTMLElement {
  if (!region.hasAttribute("tabindex")) region.tabIndex = -1;
  return region;
}

export function focusOwnStop(region: HTMLElement): void {
  handTo(ownStopOf(region));
}

const FOCUS_PLACE = "[data-focus-place]";

function placeBefore(spots: readonly Spot[], within: Element): Element | null {
  const previous = spots.find((each) => goneFrom(each, within))?.previous;
  if (!(previous instanceof Element)) return null;
  return previous.matches(FOCUS_PLACE) ? previous : previous.querySelector(FOCUS_PLACE);
}

function placeStopOf(
  spots: readonly Spot[],
  next: Element | undefined,
  within: Element
): HTMLElement | null {
  if (next === undefined) return null;
  const place =
    spots.find(({ node }) => node instanceof HTMLElement && node.matches(FOCUS_PLACE))?.node ??
    placeBefore(spots, within);
  if (!(place instanceof HTMLElement) || !present(place) || place.contains(next)) return null;
  return ownStopOf(place);
}

function walkBack(
  controls: readonly HTMLElement[],
  index: number,
  spots: readonly Spot[],
  within: Element
): HTMLElement[] {
  const stop = placeStopOf(spots, controls[index], within);
  if (stop !== null) return [stop];
  return placesFrom(controls, index, atPlaceOf(rowsIn(spots), within)).filter(
    (control) => !takesText(control)
  );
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
