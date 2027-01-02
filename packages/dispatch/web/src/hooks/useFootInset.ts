import { innermostModal, watchModals } from "@legion/design/ui";
import { type RefObject, useLayoutEffect } from "react";

import { putTheBoxAt } from "../lib/readers-place";
import { remPixels } from "../lib/rem-pixels";

const FOOT_LAYERS = [
  { name: "page", overDialogs: false, room: true },
  { name: "banner", overDialogs: true, room: true },
  { name: "read", overDialogs: true, room: true },
  { name: "failure", overDialogs: true, room: true },
  { name: "status", overDialogs: false, room: true },
  { name: "top", overDialogs: false, room: true },
  { name: "chord", overDialogs: false, room: false },
] as const;

export type FootLayer = (typeof FOOT_LAYERS)[number]["name"];

interface Band {
  readonly hi: number;
  readonly lo: number;
}

interface PageBand extends Band {
  readonly fixed: boolean;
}

interface Float {
  readonly floor: number;
  readonly height: number;
  readonly left: number;
  readonly right: number;
}

interface PlacedFloat {
  readonly band: Band;
  readonly element: Element;
  readonly left: number;
  readonly overDialogs: boolean;
  readonly right: number;
  readonly room: boolean;
}

type Mark =
  | { readonly way: "after"; readonly room: number }
  | { readonly way: "padding"; readonly own: number; readonly room: number };

const pageBands = new Map<Element, PageBand>();

const topWriters = new Map<string, Set<Element>>();

const layerFloats = new Map<FootLayer, Map<HTMLElement, Float>>();

let placedFloats: readonly PlacedFloat[] = [];

const marks = new Map<HTMLElement, Mark>();

export const MARK_ATTRIBUTE = "data-foot-clearance";

export const CLEARANCE_PROPERTY = "--foot-clearance";

export const DIALOG_FOOT_PROPERTY = "--dialog-foot";

export const DIALOG_FOOT_ATTRIBUTE = "data-dialog-foot";

export const FOOT_TOP_EVENT = "foot-top-change";

export const DOCUMENT_SCROLL_ATTRIBUTE = "data-document-scroll";

export const FOOT_COMPOSER_FRAME_BOUND = "max-h-[calc(100dvh-6rem)] overflow-y-auto";

/** How far a composer with a frame of its own reaches up from the foot of the screen; unset while
 *  none is drawn. */
export const FOOT_COMPOSER_ROOM = "--foot-composer-room";

const SPACER_BOXES: Readonly<Record<string, "block" | "flexbox">> = {
  block: "block",
  "flow-root": "block",
  "inline-block": "block",
  "list-item": "block",
  flex: "flexbox",
  "inline-flex": "flexbox",
};

const SELF_DRAWN_SCROLLERS: Readonly<Record<string, true>> = {
  INPUT: true,
  SELECT: true,
  TEXTAREA: true,
};

let clearFrame = 0;

let resized = false;

let mutations: MutationObserver | undefined;

let listening = false;

let unwatchModals: (() => void) | undefined;

let scrollFrame = 0;

export const SCROLL_SETTLE_MS = 200;

let settleTimer: ReturnType<typeof setTimeout> | undefined;

let layoutSizes: ResizeObserver | undefined;

const watchedWidths = new Map<Element, number>();

let layoutTimer: ReturnType<typeof setTimeout> | undefined;

export const TYPING_SETTLE_MS = 500;

let typedAt = Number.NEGATIVE_INFINITY;

let typingTimer: ReturnType<typeof setTimeout> | undefined;

function floatsOf(layer: FootLayer): Map<HTMLElement, Float> {
  const floats = layerFloats.get(layer) ?? new Map<HTMLElement, Float>();
  layerFloats.set(layer, floats);
  return floats;
}

function footOffset(bottom: number, screen: number): number {
  return screen - Math.min(bottom, screen);
}

function floorOf(element: Element): number {
  const floor = /^(\d*\.?\d+)(px|rem)$/.exec(
    getComputedStyle(element).getPropertyValue("--foot-floor").trim()
  );
  if (floor === null) return 0;
  const size = Number(floor[1]);
  return floor[2] === "px" ? size : size * remPixels();
}

export const LAYER_INSET = "--foot-layer-inset";

function measureFloat(floats: Map<HTMLElement, Float>, element: HTMLElement): boolean {
  const { height, left, right } = element.getBoundingClientRect();
  if (height <= 0) {
    if (!floats.delete(element)) return false;
    element.style.removeProperty(LAYER_INSET);
    return true;
  }
  const floor = floorOf(element);
  const held = floats.get(element);
  if (
    held?.height === height &&
    held.floor === floor &&
    held.left === left &&
    held.right === right
  ) {
    return false;
  }
  floats.set(element, { floor, height, left, right });
  return true;
}

function floatBand({ floor, height }: Float, inset: number, gap: number): Band {
  const lo = Math.max(floor, inset + gap);
  return { hi: lo + height, lo };
}

function freeInset(
  floats: readonly Float[],
  obstacles: readonly Band[],
  gap: number,
  screen: number
): number {
  if (floats.length === 0) return 0;
  let onScreen = 0;
  for (const inset of [0, ...obstacles.map(({ hi }) => hi).sort((a, b) => a - b)]) {
    const bands = floats.map((float) => floatBand(float, inset, gap));
    if (bands.some(({ hi }) => hi > screen)) break;
    const free = bands.every(
      (band) =>
        !obstacles.some((obstacle) => band.lo < obstacle.hi + gap && band.hi > obstacle.lo - gap)
    );
    if (free) return inset;
    onScreen = inset;
  }
  return onScreen;
}

function footCeiling(lo: number, held: readonly PageBand[]): number {
  let ceiling = Number.POSITIVE_INFINITY;
  for (const band of held) if (!band.fixed && band.lo >= lo) ceiling = Math.min(ceiling, band.lo);
  return ceiling;
}

function footClearance(lo: number, ceiling: number, floats: readonly Band[], gap: number): number {
  let clearance = 0;
  for (const band of floats) {
    if (band.hi > lo && band.hi <= ceiling) clearance = Math.max(clearance, band.hi - lo + gap);
  }
  return clearance;
}

function footHeldAbove(scroller: HTMLElement): PageBand | undefined {
  const { display, flexDirection } = getComputedStyle(scroller);
  if (SPACER_BOXES[display] !== "flexbox" || flexDirection !== "column") return undefined;
  for (const [element, band] of pageBands) {
    if (element.parentElement !== scroller) continue;
    const { bottom, order, position } = getComputedStyle(element);
    if (position === "sticky" && bottom !== "auto" && Number(order) > 0) return band;
  }
  return undefined;
}

function writePixels(style: CSSStyleDeclaration, property: string, pixels: number): boolean {
  const value = pixels === 0 ? "" : `${pixels}px`;
  if (style.getPropertyValue(property) === value) return false;
  style.setProperty(property, value);
  return true;
}

function writeTop(property: string): void {
  let pixels = 0;
  for (const writer of topWriters.get(property) ?? []) {
    pixels = Math.max(pixels, pageBands.get(writer)?.hi ?? 0);
  }
  const root = document.documentElement;
  if (writePixels(root.style, property, pixels)) root.dispatchEvent(new Event(FOOT_TOP_EVENT));
}

interface FoundScroller {
  readonly byDocument: boolean;
  readonly lo: number;
  readonly scroller: HTMLElement;
}

interface FoundUnder extends FoundScroller {
  readonly floats: PlacedFloat[];
}

let lastFound: ReadonlyMap<HTMLElement, FoundUnder> = new Map();

let lastHits: ReadonlySet<Element> = new Set();

let lastChecked: ReadonlySet<Element> = new Set();

const askedChecks = new Set<Element>();

const scrolledBoxes = new Set<Element>();

let scrollAskedPass = false;

const NO_BOXES: ReadonlySet<Element> = new Set();

function contentFoot(parent: Element, lowest: number): number | undefined {
  let foot = lowest;
  for (const node of parent.childNodes) {
    if (node instanceof Text) {
      if (node.data.trim() !== "") return undefined;
    } else if (node instanceof Element) {
      const { display, marginBottom } = getComputedStyle(node);
      if (display === "contents") {
        const inner = contentFoot(node, foot);
        if (inner === undefined) return undefined;
        foot = inner;
      } else if (display.startsWith("inline") || display.startsWith("ruby")) {
        return undefined;
      } else if (display !== "none") {
        const { bottom } = node.getBoundingClientRect();
        foot = Math.max(foot, bottom + (Number.parseFloat(marginBottom) || 0));
      }
    }
  }
  return foot;
}

function scrollsOnBlockAxis(box: HTMLElement, computed: CSSStyleDeclaration, top: number): boolean {
  const held = marks.get(box);
  if (box.scrollHeight - (held?.room ?? 0) > box.clientHeight + 1) return true;
  const origin = top + box.clientTop - box.scrollTop;
  const foot = contentFoot(box, origin + (Number.parseFloat(computed.paddingTop) || 0));
  if (foot === undefined) return false;
  const own = held?.way === "padding" ? held.own : Number.parseFloat(computed.paddingBottom) || 0;
  return box.clientHeight > foot - origin + own + 1;
}

function scrollerUnder(
  hit: Element,
  hi: number,
  screen: number,
  blockScrolls: Map<HTMLElement, boolean>,
  checked: Set<Element>
): FoundScroller | undefined {
  for (
    let element: Element | null = hit;
    element !== null && element !== document.body && element !== document.documentElement;
    element = element.parentElement
  ) {
    if (!(element instanceof HTMLElement)) continue;
    const computed = getComputedStyle(element);
    const { overflowY, position } = computed;
    const scrollsItself = overflowY === "auto" || overflowY === "scroll";
    if (scrollsItself) checked.add(element);
    if (scrollsItself && SELF_DRAWN_SCROLLERS[element.tagName] !== true) {
      const { bottom, top } = element.getBoundingClientRect();
      const lo = footOffset(bottom, screen);
      if (lo < hi) {
        let scrolls = blockScrolls.get(element);
        if (scrolls === undefined) {
          scrolls = scrollsOnBlockAxis(element, computed, top);
          blockScrolls.set(element, scrolls);
        }
        if (scrolls) return { byDocument: false, lo, scroller: element };
      }
    }
    if (
      position === "fixed" ||
      (position === "sticky" && (computed.top !== "auto" || computed.bottom !== "auto"))
    ) {
      return undefined;
    }
    if (element.hasAttribute(DOCUMENT_SCROLL_ATTRIBUTE)) {
      return { byDocument: true, lo: 0, scroller: element };
    }
  }
  return undefined;
}

function unmark(scroller: HTMLElement): void {
  const held = marks.get(scroller);
  marks.delete(scroller);
  scroller.removeAttribute(MARK_ATTRIBUTE);
  scroller.style.removeProperty(CLEARANCE_PROPERTY);
  if (held?.way === "padding") scroller.style.removeProperty("padding-bottom");
}

function markFor(scroller: HTMLElement, clearance: number, byDocument: boolean): Mark {
  let held = marks.get(scroller);
  if (held === undefined) {
    const computed = getComputedStyle(scroller);
    const after = getComputedStyle(scroller, "::after").content;
    const box = SPACER_BOXES[computed.display];
    const spacer =
      !byDocument &&
      (after === "none" || after === "normal") &&
      (box === "block" || (box === "flexbox" && computed.flexDirection === "column"));
    held = spacer
      ? { room: 0, way: "after" }
      : { own: Number.parseFloat(computed.paddingBottom) || 0, room: 0, way: "padding" };
  }
  if (held.way === "after") {
    const own = Number.parseFloat(getComputedStyle(scroller).paddingBottom) || 0;
    return { room: Math.max(0, Math.ceil(clearance - own)), way: "after" };
  }
  return {
    own: held.own,
    room: Math.max(held.own, Math.ceil(clearance)) - held.own,
    way: "padding",
  };
}

function mark(scroller: HTMLElement, next: Mark): void {
  if (next.way === "after" && marks.get(scroller)?.way === "padding") {
    scroller.style.removeProperty("padding-bottom");
  }
  if (next.way === "after") writePixels(scroller.style, CLEARANCE_PROPERTY, next.room);
  else writePixels(scroller.style, "padding-bottom", next.own + next.room);
  marks.set(scroller, next);
  if (scroller.getAttribute(MARK_ATTRIBUTE) !== next.way) {
    scroller.setAttribute(MARK_ATTRIBUTE, next.way);
  }
}

function clampsABoxItHolds(scroller: HTMLElement, room: number): boolean {
  for (const box of scroller.querySelectorAll<HTMLElement>("*")) {
    if (box.scrollTop <= 0 || box.scrollHeight - box.scrollTop - box.clientHeight >= room) {
      continue;
    }
    const { overflowY } = getComputedStyle(box);
    if (overflowY === "auto" || overflowY === "scroll") return true;
  }
  return false;
}

function standsInRoom(scroller: HTMLElement, room: number): boolean {
  if (!scroller.isConnected) return false;
  const byDocument = scroller.hasAttribute(DOCUMENT_SCROLL_ATTRIBUTE);
  const scroll = byDocument ? document.documentElement : scroller;
  if (scroll.scrollTop > 0 && scroll.scrollHeight - scroll.scrollTop - scroll.clientHeight < room) {
    return true;
  }
  return byDocument && clampsABoxItHolds(scroller, room);
}

function measureHeldFloats(): boolean {
  let changed = false;
  for (const floats of layerFloats.values()) {
    for (const element of floats.keys()) {
      if (measureFloat(floats, element)) changed = true;
    }
  }
  if (changed) placedFloats = publishFloats();
  return changed;
}

interface FloatPoint {
  readonly stands: "covered" | "on" | "through";
  readonly under: Element | undefined;
}

function floatPoint(stack: readonly Element[], float: Element): FloatPoint {
  let stands: FloatPoint["stands"] = "through";
  let under: Element | undefined;
  for (const element of stack) {
    if (float.contains(element)) {
      if (stands === "through") stands = under === undefined ? "on" : "covered";
    } else if (
      under === undefined &&
      !placedFloats.some((placed) => placed.element.contains(element))
    ) {
      under = element;
    }
    if (stands !== "through" && under !== undefined) break;
  }
  return { stands, under };
}

function findScrollers(screen: number): Map<HTMLElement, FoundUnder> {
  const found = new Map<HTMLElement, FoundUnder>();
  const hits = new Set<Element>();
  const checked = new Set<Element>(askedChecks);
  askedChecks.clear();
  const blockScrolls = new Map<HTMLElement, boolean>();
  for (const float of placedFloats) {
    if (!float.room) continue;
    const { band, element, left, right } = float;
    const points: FloatPoint[] = [];
    for (const offset of [band.hi - 2, (band.hi + band.lo) / 2, band.lo + 2]) {
      for (const x of [left + 8, (left + right) / 2, right - 8]) {
        points.push(floatPoint(document.elementsFromPoint(x, screen - offset), element));
      }
    }
    const hidden =
      points.some(({ stands }) => stands === "covered") &&
      !points.some(({ stands }) => stands === "on");
    const walked = new Set<Element>();
    for (const { stands, under: hit } of points) {
      if (hidden || stands === "covered" || hit === undefined || walked.has(hit)) continue;
      walked.add(hit);
      hits.add(hit);
      const under = scrollerUnder(hit, band.hi, screen, blockScrolls, checked);
      if (under === undefined) continue;
      const over = found.get(under.scroller) ?? { ...under, floats: [] };
      found.set(under.scroller, over);
      if (!over.floats.includes(float)) over.floats.push(float);
    }
  }
  lastFound = found;
  lastHits = hits;
  lastChecked = checked;
  return found;
}

function refindScrollers(screen: number): Map<HTMLElement, FoundUnder> {
  const found = new Map<HTMLElement, FoundUnder>();
  for (const [scroller, { byDocument, floats }] of lastFound) {
    if (!scroller.isConnected) continue;
    const now = placedFloats.filter((placed) =>
      floats.some((float) => float.element === placed.element)
    );
    if (now.length === 0) continue;
    const lo = byDocument ? 0 : footOffset(scroller.getBoundingClientRect().bottom, screen);
    found.set(scroller, { byDocument, floats: now, lo, scroller });
  }
  return found;
}

function giveRoom(
  found: ReadonlyMap<HTMLElement, FoundUnder>,
  scrolled: ReadonlySet<Element>
): void {
  const gap = remPixels();
  const next = new Map<HTMLElement, Mark>();
  for (const [scroller, { byDocument, floats, lo }] of found) {
    const bands = floats.map(({ band }) => band);
    const held: PageBand[] = [];
    for (const [element, band] of pageBands) if (scroller.contains(element)) held.push(band);
    const above = byDocument ? footHeldAbove(scroller) : undefined;
    if (above !== undefined) {
      const room = Math.ceil(footClearance(above.hi, footCeiling(above.hi, held), bands, gap));
      if (room > 0) next.set(scroller, { room, way: "after" });
      continue;
    }
    const clearance = footClearance(lo, footCeiling(lo, held), bands, gap);
    if (clearance > 0) next.set(scroller, markFor(scroller, clearance, byDocument));
  }
  const kept = new Set<HTMLElement>();
  for (const [scroller, held] of marks) {
    const room = next.get(scroller)?.room ?? 0;
    if (room < held.room && standsInRoom(scroller, held.room - room)) kept.add(scroller);
  }
  const toEnd: HTMLElement[] = [];
  for (const [scroller, taken] of next) {
    if (!scrolled.has(scroller) || found.get(scroller)?.byDocument) continue;
    if (taken.room <= (marks.get(scroller)?.room ?? 0) || scroller.scrollTop <= 0) continue;
    const left = scroller.scrollHeight - scroller.scrollTop - scroller.clientHeight;
    if (left <= 1) toEnd.push(scroller);
  }
  for (const scroller of marks.keys()) {
    if (!next.has(scroller) && !kept.has(scroller)) unmark(scroller);
  }
  for (const [scroller, taken] of next) if (!kept.has(scroller)) mark(scroller, taken);
  for (const scroller of toEnd) {
    putTheBoxAt(scroller, scroller.scrollHeight - scroller.clientHeight);
  }
}

function clearScrollers(): void {
  clearFrame = 0;
  if (scrollFrame !== 0) cancelAnimationFrame(scrollFrame);
  scrollFrame = 0;
  clearTimeout(settleTimer);
  settleTimer = undefined;
  clearTimeout(layoutTimer);
  layoutTimer = undefined;
  clearTimeout(typingTimer);
  typingTimer = undefined;
  const forScroll = scrollAskedPass;
  scrollAskedPass = false;
  measureHeldFloats();
  const found = findScrollers(window.innerHeight);
  watchLayout();
  if (resized) for (const scroller of marks.keys()) unmark(scroller);
  resized = false;
  giveRoom(found, forScroll ? scrolledBoxes : NO_BOXES);
  scrolledBoxes.clear();
  listenWhileNeeded();
  for (const waiting of afterPass.splice(0)) waiting();
}

function passNow(): void {
  if (clearFrame !== 0) cancelAnimationFrame(clearFrame);
  clearScrollers();
}

function followScroll(): void {
  scrollFrame = 0;
  if (measureHeldFloats()) {
    passNow();
    return;
  }
  giveRoom(refindScrollers(window.innerHeight), scrolledBoxes);
  listenWhileNeeded();
}

const afterPass: (() => void)[] = [];

export function afterFootPass(settled: () => void): void {
  if (clearFrame === 0) {
    settled();
    return;
  }
  afterPass.push(settled);
}

export function footPassNow(): boolean {
  const before = new Map(marks);
  passNow();
  if (marks.size !== before.size) return true;
  for (const [scroller, now] of marks) {
    const prev = before.get(scroller);
    if (
      prev === undefined ||
      prev.way !== now.way ||
      prev.room !== now.room ||
      (prev.way === "padding" && now.way === "padding" && prev.own !== now.own)
    ) {
      return true;
    }
  }
  return false;
}

function clearNextFrame(): void {
  if (clearFrame === 0) clearFrame = requestAnimationFrame(clearScrollers);
}

function followScrollNextFrame(): void {
  if (scrollFrame === 0) scrollFrame = requestAnimationFrame(followScroll);
}

function passWhenScrollSettles(): void {
  settleTimer = undefined;
  scrollAskedPass = true;
  passUnlessTyping();
}

function passWhenLayoutSettles(): void {
  layoutTimer = undefined;
  clearNextFrame();
}

function passWhenTypingPauses(): void {
  typingTimer = undefined;
  clearNextFrame();
}

function holdForTyping(): void {
  clearTimeout(typingTimer);
  typingTimer = setTimeout(passWhenTypingPauses, TYPING_SETTLE_MS);
}

function passUnlessTyping(): void {
  if (performance.now() - typedAt < TYPING_SETTLE_MS) holdForTyping();
  else clearNextFrame();
}

function noteTyping(event: Event): void {
  if (!(event instanceof InputEvent)) return;
  typedAt = performance.now();
  if (typingTimer !== undefined) holdForTyping();
}

function followLayoutResize(entries: readonly ResizeObserverEntry[]): void {
  let changed = false;
  for (const { target } of entries) {
    const held = watchedWidths.get(target);
    if (held === undefined) continue;
    const { width } = target.getBoundingClientRect();
    if (width === held) continue;
    watchedWidths.set(target, width);
    changed = true;
  }
  if (!changed) return;
  clearTimeout(layoutTimer);
  layoutTimer = setTimeout(passWhenLayoutSettles, SCROLL_SETTLE_MS);
}

function watchLayout(): void {
  if (placedFloats.length === 0 && layoutSizes === undefined) return;
  layoutSizes ??= new ResizeObserver(followLayoutResize);
  const watched = new Set<Element>(lastChecked);
  for (const scroller of lastFound.keys()) watched.add(scroller);
  for (const box of watchedWidths.keys()) {
    if (watched.has(box)) continue;
    layoutSizes.unobserve(box);
    watchedWidths.delete(box);
  }
  for (const box of watched) {
    if (!watchedWidths.has(box)) layoutSizes.observe(box);
    watchedWidths.set(box, box.getBoundingClientRect().width);
  }
}

function scrollMovesUnderAFloat(target: EventTarget | null): boolean {
  if (placedFloats.length === 0) return false;
  if (!(target instanceof Element)) return true;
  for (const hit of lastHits) if (target.contains(hit)) return true;
  const { bottom, left, right, top } = target.getBoundingClientRect();
  const screen = window.innerHeight;
  return placedFloats.some(
    (float) =>
      left < float.right &&
      right > float.left &&
      top < screen - float.band.lo &&
      bottom > screen - float.band.hi
  );
}

function followScrollEvent(event: Event): void {
  const { target } = event;
  if (target instanceof Node) {
    for (const box of scrolledBoxes)
      if (box !== target && target.contains(box)) scrolledBoxes.delete(box);
  }
  if (target instanceof Element) scrolledBoxes.add(target);
  followScrollNextFrame();
  if (!scrollMovesUnderAFloat(target)) return;
  if (target instanceof Element && !lastChecked.has(target) && !askedChecks.has(target)) {
    askedChecks.add(target);
    scrollAskedPass = true;
    passUnlessTyping();
  }
  clearTimeout(settleTimer);
  settleTimer = setTimeout(passWhenScrollSettles, SCROLL_SETTLE_MS);
}

function clearAfterResize(): void {
  resized = true;
  clearNextFrame();
}

function addsOrRemovesAnElement({ addedNodes, removedNodes }: MutationRecord): boolean {
  for (const node of addedNodes) if (node.nodeType === Node.ELEMENT_NODE) return true;
  for (const node of removedNodes) if (node.nodeType === Node.ELEMENT_NODE) return true;
  return false;
}

function clearAfterElementsJoinOrLeave(records: readonly MutationRecord[]): void {
  if (records.some(addsOrRemovesAnElement)) passUnlessTyping();
}

function listenWhileNeeded(): void {
  const wanted = placedFloats.length > 0 || marks.size > 0;
  if (wanted === listening) return;
  listening = wanted;
  if (wanted) {
    window.addEventListener("scroll", followScrollEvent, { capture: true, passive: true });
    window.addEventListener("input", noteTyping, { capture: true, passive: true });
    window.addEventListener("resize", clearAfterResize);
    unwatchModals = watchModals(() => publish());
    mutations ??= new MutationObserver(clearAfterElementsJoinOrLeave);
    mutations.observe(document.body, { childList: true, subtree: true });
    return;
  }
  window.removeEventListener("scroll", followScrollEvent, { capture: true });
  window.removeEventListener("input", noteTyping, { capture: true });
  window.removeEventListener("resize", clearAfterResize);
  unwatchModals?.();
  mutations?.disconnect();
  if (scrollFrame !== 0) cancelAnimationFrame(scrollFrame);
  scrollFrame = 0;
  clearTimeout(settleTimer);
  settleTimer = undefined;
  layoutSizes?.disconnect();
  layoutSizes = undefined;
  watchedWidths.clear();
  clearTimeout(layoutTimer);
  layoutTimer = undefined;
  clearTimeout(typingTimer);
  typingTimer = undefined;
  scrolledBoxes.clear();
  askedChecks.clear();
}

function samePlaces(held: readonly PlacedFloat[], placed: readonly PlacedFloat[]): boolean {
  return (
    held.length === placed.length &&
    held.every((float, index) => {
      const other = placed[index];
      return (
        float.element === other.element &&
        float.band.hi === other.band.hi &&
        float.band.lo === other.band.lo &&
        float.left === other.left &&
        float.right === other.right
      );
    })
  );
}

function followFloats(placed: readonly PlacedFloat[], moved: boolean): void {
  const hadFloats = placedFloats.length > 0;
  const unmoved = moved && samePlaces(placedFloats, placed);
  placedFloats = placed;
  if (placed.length > 0) {
    listenWhileNeeded();
    if (unmoved) followScrollNextFrame();
    else clearNextFrame();
    return;
  }
  if (!hadFloats) return;
  passNow();
}

function bandsBesideTheFloats(modal: HTMLElement | null): Band[] {
  const bands: Band[] = [];
  for (const [element, band] of pageBands) {
    if (modal === null || modal.contains(element)) bands.push(band);
  }
  return bands;
}

function footOverDialog(
  modal: HTMLElement | null,
  placed: readonly PlacedFloat[],
  gap: number
): number {
  if (modal === null) return 0;
  const { left, right } = modal.getBoundingClientRect();
  let foot = 0;
  for (const float of placed) {
    if (float.overDialogs && float.left < right && float.right > left) {
      foot = Math.max(foot, float.band.hi + gap);
    }
  }
  return foot;
}

function publishFloats(): PlacedFloat[] {
  const gap = remPixels();
  const screen = window.innerHeight;
  const modal = innermostModal();
  const obstacles = bandsBesideTheFloats(modal);
  const placed: PlacedFloat[] = [];
  for (const { name, overDialogs, room } of FOOT_LAYERS) {
    if (name === "page") continue;
    const floats = floatsOf(name);
    const inset = freeInset([...floats.values()], obstacles, gap, screen);
    for (const [element, float] of floats) {
      writePixels(element.style, LAYER_INSET, inset);
      const band = floatBand(float, inset, gap);
      obstacles.push(band);
      placed.push({ band, element, left: float.left, overDialogs, right: float.right, room });
    }
  }
  const foot = footOverDialog(modal, placed, gap);
  const root = document.documentElement;
  writePixels(root.style, DIALOG_FOOT_PROPERTY, foot);
  root.toggleAttribute(DIALOG_FOOT_ATTRIBUTE, foot > 0);
  return placed;
}

function publish(moved = false): void {
  followFloats(publishFloats(), moved);
}

export function useFootInset(
  ref: RefObject<HTMLElement | null>,
  active: boolean,
  layer: FootLayer,
  topProperty?: string
): void {
  useLayoutEffect(() => {
    const element = ref.current;
    if (!active || element === null) return;
    const sizes = new ResizeObserver(() => onResize());
    let frame = 0;
    const measureNextFrame = () => {
      if (frame !== 0) return;
      frame = requestAnimationFrame(() => {
        frame = 0;
        placePage();
        publish(true);
      });
    };
    const measureOnScroll = (event: Event) => {
      if (event.target instanceof Node && event.target.contains(element)) measureNextFrame();
    };
    let following = false;
    let parent: Element | null = null;
    const followMoves = (moves: boolean) => {
      if (moves !== following) {
        following = moves;
        if (moves) {
          window.addEventListener("scroll", measureOnScroll, { capture: true, passive: true });
        } else {
          window.removeEventListener("scroll", measureOnScroll, { capture: true });
        }
      }
      let boxed = moves ? element.parentElement : null;
      while (boxed !== null && getComputedStyle(boxed).display === "contents") {
        boxed = boxed.parentElement;
      }
      if (boxed === parent) return;
      if (parent !== null) sizes.unobserve(parent);
      if (boxed !== null) sizes.observe(boxed);
      parent = boxed;
    };
    const floats = floatsOf(layer);
    const placePage = () => {
      const box = element.getBoundingClientRect();
      const { position, top } = getComputedStyle(element);
      const placed = box.height > 0 && !(position === "sticky" && top !== "auto");
      const fixed = position === "fixed";
      followMoves(placed && !fixed);
      const screen = window.innerHeight;
      if (placed && box.top < screen && box.bottom > 0) {
        pageBands.set(element, {
          fixed,
          hi: screen - Math.max(box.top, 0),
          lo: footOffset(box.bottom, screen),
        });
      } else {
        pageBands.delete(element);
      }
      if (topProperty !== undefined) writeTop(topProperty);
    };
    const measurePage = () => {
      placePage();
      publish();
    };
    const measureLayerFloat = () => {
      measureFloat(floats, element);
      publish();
    };
    const measure = layer === "page" ? measurePage : measureLayerFloat;
    const onResize =
      layer === "page"
        ? measurePage
        : () => {
            if (measureFloat(floats, element)) publish();
          };
    sizes.observe(element);
    window.addEventListener("resize", measure);
    if (topProperty !== undefined) {
      const writers = topWriters.get(topProperty) ?? new Set<Element>();
      writers.add(element);
      topWriters.set(topProperty, writers);
    }
    measure();
    return () => {
      followMoves(false);
      sizes.disconnect();
      window.removeEventListener("resize", measure);
      cancelAnimationFrame(frame);
      pageBands.delete(element);
      if (floats.delete(element)) element.style.removeProperty(LAYER_INSET);
      if (topProperty !== undefined) {
        const writers = topWriters.get(topProperty);
        writers?.delete(element);
        if (writers?.size === 0) topWriters.delete(topProperty);
        writeTop(topProperty);
      }
      publish();
    };
  }, [active, layer, ref, topProperty]);
}
