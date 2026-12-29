import { Component, type ReactNode, type RefObject } from "react";

import { CONTROL, controlIn } from "../../components/control-names";
import { pressArmed, pressMadeIn, scrollToNearest } from "../../components/focus-place";
import { moveTheBox, scrollportHeight, whereTheReaderIs } from "../doc/readers-place";
import { refPreviewCardContains, refPreviewOpenedIn } from "../refs/ref-preview-card";
import { PANEL_ATTRIBUTE } from "./keymap";
import { AnchoringHold } from "./native-anchoring";

export interface AnchorRow {
  id: string;
  via: "center" | "focus" | "kept" | "pointer" | "view";
}

interface Beside {
  by: number;
  element: Element;
}

interface Leaving {
  by: number;
  id: string;
  lead: Beside | null;
  trail: Beside | null;
}

interface ListBefore {
  elements: ReadonlySet<Element>;
  list: Element;
}

interface Place {
  group: string | null;
  id: string;
  leaving: readonly Leaving[];
  top: number;
}

interface Snapshot extends AnchorRow, Place {
  listBefore: ListBefore | null;
  selfLeaving: boolean;
  standIn: Place | null;
  windowTop: number | null;
}

interface PressedRow {
  mark?: Element;
  row: Element;
  top: number;
}

interface View {
  bottom: number;
  top: number;
}

interface FocusSight {
  focused: Element;
  meets: boolean;
  whole: boolean;
}

function spaceTaken(element: Element): number {
  const box = element.getBoundingClientRect();
  const after = element.nextElementSibling;
  return (after === null ? box.bottom : after.getBoundingClientRect().top) - box.top;
}

function beside(element: Element | null, selector: string): Beside | null {
  return element === null || element.matches(selector)
    ? null
    : { by: spaceTaken(element), element };
}

function freedBy(side: Beside | null): number {
  return side !== null && !side.element.isConnected ? side.by : 0;
}

interface HeldPlace {
  box: HTMLElement | null;
  group: string | null;
  hostRow: HTMLElement | null;
  id: string;
  inner: { element: Element; top: number } | null;
  offset: number;
  top: number;
}

interface NamedPlace {
  host: boolean;
  inner: Element | null;
  row: HTMLElement;
  via: AnchorRow["via"];
}

export interface ViewportAnchorProps {
  arriving?: (id: string) => boolean;
  as?: "div" | "section";
  children: ReactNode;
  className?: string;
  enabled?: () => boolean;
  group?: string;
  item: string;
  leaving?: (id: string) => boolean;
  label?: string;
  ownsScrollAnchoring?: boolean | "document";
  pointerMark?: string;
  rootRef?: RefObject<HTMLElement | null>;
  scroller?: RefObject<HTMLElement | null>;
}

const probeSteps = 5;
const probeStepPx = 8;

const READER_SCROLL_MS = 500;

const READER_SCROLL_ACTS = ["keydown", "pointercancel", "pointerdown", "pointerup", "wheel"];

function rowAtCenter(
  root: HTMLElement,
  selector: string,
  scroller: HTMLElement | null
): HTMLElement | null {
  const rect = root.getBoundingClientRect();
  const box = scroller === null ? null : scroller.getBoundingClientRect();
  const visibleLeft = Math.max(rect.left, box?.left ?? 0);
  const visibleRight = Math.min(rect.right, box?.right ?? window.innerWidth);
  const x = (visibleLeft + visibleRight) / 2;
  const visibleTop = Math.max(rect.top, box === null ? 0 : box.top);
  const visibleBottom = Math.min(rect.bottom, box === null ? window.innerHeight : box.bottom);
  const y = (visibleTop + visibleBottom) / 2;
  const hit = (offset: number): HTMLElement | null =>
    document.elementFromPoint(x, y + offset)?.closest<HTMLElement>(selector) ?? null;

  let found = hit(0);
  for (let step = 1; found === null && step <= probeSteps; step += 1) {
    found = hit(step * probeStepPx);
  }
  for (let step = 1; found === null && step <= probeSteps; step += 1) {
    found = hit(-step * probeStepPx);
  }
  return found !== null && root.contains(found) ? found : null;
}

function rowWithin(root: HTMLElement, selector: string, node: Element | null): HTMLElement | null {
  const row = node?.closest<HTMLElement>(selector) ?? null;
  return row !== null && root.contains(row) ? row : null;
}

function focusedControl(): Element | null {
  const active = document.activeElement;
  const panel = active?.closest(`[${PANEL_ATTRIBUTE}]`);
  if (panel == null || panel.id === "") return active;
  return document.querySelector(`[aria-controls~="${CSS.escape(panel.id)}"]`) ?? active;
}

export function overlaps(rect: Pick<DOMRect, "bottom" | "top">, box: View): boolean {
  return rect.bottom > box.top && rect.top < box.bottom;
}

function keptIn(element: Element, row: HTMLElement, host: boolean): boolean {
  return element !== row && (host || element === document.activeElement) && row.contains(element);
}

export interface OwnScrollMark {
  end(): void;
  move(before: number, at: number): void;
  take(at: number): boolean;
}

export function ownScrollMark(): OwnScrollMark {
  let mark: { at: number; frame: number } | null = null;
  const end = (): void => {
    if (mark !== null) window.cancelAnimationFrame(mark.frame);
    mark = null;
  };
  return {
    end,
    move(before, at) {
      if (at === before) return;
      end();
      const frame = window.requestAnimationFrame(() => {
        mark = null;
      });
      mark = { at, frame };
    },
    take(at) {
      const own = mark;
      end();
      return own !== null && own.at === at;
    },
  };
}

export function watchedIn(from: Element, box: Element): Set<Element> {
  const watched = new Set<Element>();
  if (!box.contains(from)) return watched;
  for (let node: Element = from; node !== box; ) {
    const parent: HTMLElement | null = node.parentElement;
    if (parent === null) break;
    for (const beside of parent.children) if (beside !== node) watched.add(beside);
    if (parent !== box) watched.add(parent);
    node = parent;
  }
  return watched;
}

export function rewatch(
  observer: ResizeObserver | null,
  watched: ReadonlySet<Element>,
  now: ReadonlySet<Element>
): void {
  for (const element of watched) if (!now.has(element)) observer?.unobserve(element);
  for (const element of now) if (!watched.has(element)) observer?.observe(element);
}

interface BoxClaim {
  end: () => void;
}

const claimedBoxes = new Map<Element, BoxClaim>();

const claimHearers = new Set<(box: Element) => void>();

export function claimBox(box: Element, end: () => void): () => void {
  const claim: BoxClaim = { end };
  claimedBoxes.set(box, claim);
  for (const hear of [...claimHearers]) hear(box);
  return () => {
    if (claimedBoxes.get(box) === claim) claimedBoxes.delete(box);
  };
}

export class ViewportAnchor extends Component<
  ViewportAnchorProps,
  object,
  Snapshot | PressedRow | null
> {
  private root: HTMLElement | null = null;
  private hovered: HTMLElement | null = null;
  private onOwnCard = false;
  private held: HeldPlace | null = null;
  private ownedBox: {
    anchoring: AnchoringHold;
    element: HTMLElement;
    watched: Set<Element>;
  } | null = null;
  private readerActedAt: number | null = null;
  private actedSinceClaim = false;
  private readerPressing = false;
  private contentSize: ResizeObserver | null = null;
  private readonly ownScroll = ownScrollMark();

  private pointerAt: { x: number; y: number } | null = null;
  private readonly nativeAnchoring = new AnchoringHold();

  private pressedOn: Node | null = null;
  private markedPress: { pointerId: number; mark: Element } | null = null;

  private pressEnds: number | undefined;

  private readonly owns: "box" | "document" | null;

  constructor(props: ViewportAnchorProps) {
    super(props);
    const { ownsScrollAnchoring } = props;
    this.owns =
      ownsScrollAnchoring === "document" ? "document" : ownsScrollAnchoring === true ? "box" : null;
  }

  private scrollerNow: HTMLElement | null | undefined = undefined;

  private scrollerElement(): HTMLElement | null {
    if (this.scrollerNow !== undefined) return this.scrollerNow;
    return this.props.scroller?.current ?? null;
  }

  private keptBox(): HTMLElement | null {
    return this.scrollerElement() ?? (this.owns === "document" ? document.documentElement : null);
  }

  private anchoringBoxes(): HTMLElement[] {
    const scroller = this.scrollerElement();
    return scroller === null ? [document.documentElement, document.body] : [scroller];
  }

  private view(): View {
    const box = this.scrollerElement()?.getBoundingClientRect();
    return {
      bottom: Math.min(window.innerHeight, box?.bottom ?? window.innerHeight),
      top: Math.max(0, box?.top ?? 0),
    };
  }

  private holdNativeAnchoring(): void {
    this.nativeAnchoring.hold(...this.anchoringBoxes());
  }

  private boxClaimed(): boolean {
    const box = this.keptBox();
    return box !== null && claimedBoxes.has(box);
  }

  private placesOff(): boolean {
    return this.owns === "document" && this.props.enabled?.() === false;
  }

  private readonly claimHeard = (box: Element): void => {
    if (box !== this.keptBox()) return;
    this.actedSinceClaim = false;
    this.keepPlace(null);
  };

  private takeBox(): void {
    if (this.owns === null) return;
    const box = this.keptBox();
    if (box === null) return;
    const claim = claimedBoxes.get(box);
    if (claim === undefined || this.placesOff()) return;
    claimedBoxes.delete(box);
    claim.end();
  }

  private groupOf(row: Element): string | null {
    const { group } = this.props;
    return group === undefined ? null : row.getAttribute(group);
  }

  private rowById(id: string): HTMLElement | null {
    return (
      this.root?.querySelector<HTMLElement>(`[${this.props.item}="${CSS.escape(id)}"]`) ?? null
    );
  }

  private heldRow(held: HeldPlace): HTMLElement | null {
    const host = held.hostRow;
    if (host === null) return this.rowById(held.id);
    return this.root?.contains(host) === true ? host : null;
  }

  private keptInner(held: HeldPlace, row: HTMLElement): HeldPlace["inner"] {
    const inner = held.inner;
    return inner !== null && keptIn(inner.element, row, held.hostRow !== null) ? inner : null;
  }

  private keepPlace(named: NamedPlace | null): void {
    const place =
      named === null || this.placesOff() || this.boxClaimed() ? null : this.placeToKeep(named);
    this.held = place;
    this.anchorIn(place);
  }

  private anchorIn(place: HeldPlace | null): void {
    const box = place === null || this.owns === null ? null : this.keptBox();
    if (place === null || box === null) {
      this.releaseBox();
      return;
    }
    if (this.ownedBox?.element !== box) {
      this.releaseBox();
      const anchoring = new AnchoringHold();
      anchoring.hold(...this.anchoringBoxes());
      this.ownedBox = { anchoring, element: box, watched: new Set() };
    }
    const row = this.heldRow(place);
    if (row !== null) this.watchOwnedBox(this.keptInner(place, row)?.element ?? row);
  }

  private carryToBox(held: HeldPlace): boolean {
    const scroller = this.scrollerElement();
    if (held.box === scroller) return true;
    if (scroller === null && this.owns !== "document") {
      this.keepPlace(null);
      return false;
    }
    held.box = scroller;
    held.offset = whereTheReaderIs(scroller);
    this.anchorIn(held);
    return true;
  }

  private releaseBox(): void {
    const owned = this.ownedBox;
    if (owned === null) return;
    this.ownedBox = null;
    owned.anchoring.release();
    for (const element of owned.watched) this.contentSize?.unobserve(element);
  }

  private watchOwnedBox(from: Element): void {
    const owned = this.ownedBox;
    if (owned === null) return;
    const now = watchedIn(from, owned.element);
    if (this.root !== null) now.delete(this.root);
    rewatch(this.contentSize, owned.watched, now);
    owned.watched = now;
  }

  private placeToKeep({ host, inner: within, row: named, via }: NamedPlace): HeldPlace | null {
    const scroller = this.scrollerElement();
    if (scroller === null && this.owns !== "document") return null;
    const box = scroller?.getBoundingClientRect() ?? this.view();
    const row = this.keptOnlyInView(via) ? this.rowToKeep(named, box) : named;
    if (row === null) return null;
    let inner: HeldPlace["inner"] = null;
    if (within !== null && keptIn(within, row, host)) {
      const at = within.getBoundingClientRect();
      if (overlaps(at, box)) inner = { element: within, top: at.top };
    }
    return {
      box: scroller,
      group: this.groupOf(row),
      hostRow: host ? row : null,
      id: this.idOf(row),
      inner,
      offset: whereTheReaderIs(scroller),
      top: row.getBoundingClientRect().top,
    };
  }

  private rowToKeep(place: HTMLElement, box: View): HTMLElement | null {
    if (overlaps(place.getBoundingClientRect(), box)) return place;
    const root = this.root;
    if (root === null) return null;
    const selector = `[${this.props.item}]`;
    const rows = root.querySelectorAll<HTMLElement>(selector);
    let low = 0;
    let high = rows.length;
    while (low < high) {
      const middle = (low + high) >> 1;
      if (rows[middle].getBoundingClientRect().top < box.top) low = middle + 1;
      else high = middle;
    }
    let inPart: HTMLElement | null = null;
    if (low > 0) {
      let outer = rows[low - 1];
      for (
        let up = rowWithin(root, selector, outer.parentElement);
        up !== null;
        up = rowWithin(root, selector, up.parentElement)
      ) {
        outer = up;
      }
      if (overlaps(outer.getBoundingClientRect(), box)) inPart = outer;
    }
    for (let index = low; index < rows.length; index += 1) {
      const row = rows[index];
      const rect = row.getBoundingClientRect();
      if (rect.top >= box.top && rect.bottom <= box.bottom) return row;
      if (rect.top >= box.bottom) break;
      if (inPart === null && overlaps(rect, box)) inPart = row;
    }
    return inPart;
  }

  private keptOnlyInView(via: AnchorRow["via"]): boolean {
    return this.owns !== null || via === "focus";
  }

  private readonly rememberHeld = (): void => {
    const current = this.interacted() ?? this.listReadAt();
    if (current !== null) this.takeBox();
    const control = current?.via === "focus" ? document.activeElement : null;
    this.keepPlace(
      current === null ? null : { host: false, inner: control, row: current.row, via: current.via }
    );
  };

  private rebaseHeld(): void {
    const held = this.held;
    if (held === null) return;
    const row = this.heldRow(held);
    this.keepPlace(
      row === null
        ? null
        : { host: held.hostRow !== null, inner: held.inner?.element ?? null, row, via: "kept" }
    );
  }

  private heldTop(id: string, group: string | null): number | null {
    const held = this.held;
    if (held === null || !this.carryToBox(held)) return null;
    const unmoved =
      held.offset === whereTheReaderIs(held.box) || this.pulledBack(held.offset, held.box);
    const holds = held.id === id && held.group === group && unmoved;
    return holds ? held.top : null;
  }

  private pulledBack(savedAt: number, scroller: HTMLElement | null): boolean {
    const scrollTop = whereTheReaderIs(scroller);
    const scrollHeight = (scroller ?? document.documentElement).scrollHeight;
    return scrollTop < savedAt && scrollTop >= scrollHeight - scrollportHeight(scroller) - 1;
  }

  private restampHeld(id: string, from: number, to: number): void {
    const held = this.held;
    if (held === null || held.id !== id || held.top !== from || !this.carryToBox(held)) return;
    held.offset = whereTheReaderIs(held.box);
    held.top = to;
    if (held.inner !== null) held.inner.top += to - from;
  }

  private handMoved(event: PointerEvent): boolean {
    const at = this.pointerAt;
    if (this.owns !== null) {
      return at !== null && (at.x !== event.clientX || at.y !== event.clientY);
    }
    this.pointerAt = { x: event.clientX, y: event.clientY };
    return at === null || at.x !== event.clientX || at.y !== event.clientY;
  }

  private readonly pointerMoved = (event: PointerEvent): void => {
    const first = this.pointerAt === null;
    this.pointerAt = { x: event.clientX, y: event.clientY };
    const root = this.root;
    const inRoot = root !== null && event.target instanceof Node && root.contains(event.target);
    if (!first || !inRoot) return;
    this.contentResized();
    this.hoverAtPointer();
    this.rememberHeld();
  };

  private readonly readerActed = (event: Event): void => {
    if (event.type === "pointerdown") this.readerPressing = true;
    else if (event.type === "pointerup" || event.type === "pointercancel") {
      this.readerPressing = false;
    }
    this.readerActedAt = performance.now();
    this.actedSinceClaim = true;
  };

  private readerScrolls(): boolean {
    const at = this.readerActedAt;
    const now = performance.now();
    const reader = this.readerPressing || (at !== null && now - at <= READER_SCROLL_MS);
    if (reader) this.readerActedAt = now;
    return reader;
  }

  private hoverAtPointer(): void {
    const at = this.pointerAt;
    const root = this.root;
    if (at === null || root === null) return;
    if (this.onOwnCard && this.hovered !== null && refPreviewOpenedIn(this.hovered)) return;
    this.hovered = rowWithin(root, `[${this.props.item}]`, document.elementFromPoint(at.x, at.y));
    this.onOwnCard = false;
  }

  private moveBy(delta: number): void {
    const scroller = this.scrollerElement();
    const before = whereTheReaderIs(scroller);
    moveTheBox(scroller, delta);
    this.ownScroll.move(before, whereTheReaderIs(scroller));
  }

  scrollBox(delta: number): void {
    if (this.scrollerElement() !== null) this.moveBy(delta);
  }

  private readonly viewScrolled = (event: Event): void => {
    const scroller = this.props.scroller?.current ?? null;
    const mine = scroller === null ? event.target === document : event.target === scroller;
    if (!mine) return;
    this.scrollerNow = scroller;
    try {
      if (this.ownScroll.take(whereTheReaderIs(scroller))) return;
      if (scroller === null ? this.owns === "document" : this.owns !== null) {
        this.ownedScrolled(scroller);
        return;
      }
      const held = this.held;
      if (held !== null && scroller !== null && this.pulledBack(held.offset, scroller)) {
        this.contentResized();
        const hostRow = this.held?.hostRow ?? null;
        if (hostRow !== null) {
          this.keepRow(hostRow, this.held?.inner?.element);
          return;
        }
      }
      this.rememberHeld();
    } finally {
      this.scrollerNow = undefined;
    }
  };

  private ownedScrolled(scroller: HTMLElement | null): void {
    const reader = this.readerScrolls() && (this.actedSinceClaim || !this.boxClaimed());
    this.contentResized();
    const held = this.held;
    if (held !== null && held.offset === whereTheReaderIs(scroller)) return;
    if (!reader || (held !== null && this.pulledBack(held.offset, scroller))) {
      this.rebaseHeld();
      return;
    }
    if (this.focusHoldsList()) this.takeBox();
    this.hoverAtPointer();
    this.rememberHeld();
  }

  private readonly contentResized = (): void => {
    const held = this.held;
    if (held === null || this.root === null) return;
    if (this.placesOff() || this.boxClaimed()) {
      this.keepPlace(null);
      return;
    }
    if (!this.carryToBox(held)) return;
    const element = this.heldRow(held);
    if (element === null) {
      this.keepPlace(null);
      return;
    }
    const inner = this.keptInner(held, element);
    this.watchOwnedBox(inner?.element ?? element);
    const scroller = held.box;
    if (this.groupOf(element) !== held.group) return;
    const offset = whereTheReaderIs(scroller);
    const holds = held.offset === offset || this.pulledBack(held.offset, scroller);
    if (!holds && this.owns === null) return;
    const at = element.getBoundingClientRect();
    const own = inner === null ? at : inner.element.getBoundingClientRect();
    const keptAt = inner === null ? held.top : inner.top;
    let drift = own.top - keptAt;
    if (!holds) {
      const scrolled = offset - held.offset;
      if (drift !== 0) {
        const left = keptAt - scrolled;
        const box = scroller?.getBoundingClientRect() ?? this.view();
        if (drift === -scrolled || !overlaps({ bottom: left + own.height, top: left }, box)) return;
        drift += scrolled;
        if (inner !== null) inner.top -= scrolled;
      }
      held.offset = offset;
    }
    held.top = at.top - drift;
    if (drift === 0) return;
    this.moveBy(drift);
    this.restampHeld(held.id, held.top, held.top);
    const short = drift - (whereTheReaderIs(scroller) - offset);
    if (short === 0 || this.owns === null) return;
    held.top += short;
    if (inner !== null) inner.top += short;
    if (
      !overlaps(element.getBoundingClientRect(), scroller?.getBoundingClientRect() ?? this.view())
    ) {
      this.rebaseHeld();
    }
  };

  componentDidMount(): void {
    window.addEventListener("scroll", this.viewScrolled, true);
    claimHearers.add(this.claimHeard);
    window.addEventListener("pointerup", this.pressEnded, true);
    window.addEventListener("pointercancel", this.pressEnded, true);
    window.addEventListener("blur", this.clearMarkedPress);
    if (this.owns !== null) {
      window.addEventListener("pointermove", this.pointerMoved, { capture: true, passive: true });
      for (const type of READER_SCROLL_ACTS) {
        window.addEventListener(type, this.readerActed, { capture: true, passive: true });
      }
    }
  }

  componentWillUnmount(): void {
    window.removeEventListener("scroll", this.viewScrolled, true);
    window.removeEventListener("pointerup", this.pressEnded, true);
    window.removeEventListener("pointercancel", this.pressEnded, true);
    window.removeEventListener("blur", this.clearMarkedPress);
    this.clearMarkedPress();
    claimHearers.delete(this.claimHeard);
    if (this.owns !== null) {
      window.removeEventListener("pointermove", this.pointerMoved, true);
      for (const type of READER_SCROLL_ACTS) {
        window.removeEventListener(type, this.readerActed, true);
      }
    }
    this.ownScroll.end();
    window.clearTimeout(this.pressEnds);
    this.releaseBox();
    this.contentSize?.disconnect();
    this.contentSize = null;
    this.nativeAnchoring.release();
  }

  private readonly pointerOver = (event: PointerEvent): void => {
    const root = this.root;
    if (root === null || !(event.target instanceof Element)) {
      return;
    }
    const moved = this.handMoved(event);
    if (this.owns !== null) {
      this.contentResized();
      if (!moved) {
        this.hoverAtPointer();
        return;
      }
    }
    this.hovered = rowWithin(root, `[${this.props.item}]`, event.target);
    this.onOwnCard = false;
    if (moved) this.rememberHeld();
  };

  private readonly pointerOut = (event: PointerEvent): void => {
    if (this.owns !== null) this.contentResized();
    const row = this.hovered;
    if (
      row === null ||
      (event.relatedTarget instanceof Node && row.contains(event.relatedTarget))
    ) {
      return;
    }
    if (refPreviewCardContains(event.relatedTarget) && refPreviewOpenedIn(row)) {
      this.onOwnCard = true;
      return;
    }
    const moved = this.handMoved(event);
    if (this.owns !== null && !moved) {
      this.hoverAtPointer();
      return;
    }
    this.hovered = null;
    this.onOwnCard = false;
    if (moved) this.rememberHeld();
  };

  private readonly focusMoved = (event: FocusEvent): void => {
    if (this.owns !== null) this.contentResized();
    const pressed = this.pressedOn;
    this.pressedOn = null;
    this.rememberHeld();
    if (pressed !== null && event.target instanceof Node && event.target.contains(pressed)) {
      this.readerPressed();
    }
  };

  private readonly readerPressed = (): void => {
    if (this.held !== null) this.held.inner = null;
  };

  private readonly pointerPressed = (event: PointerEvent): void => {
    this.readerPressed();
    window.clearTimeout(this.pressEnds);
    this.pressEnds = undefined;
    this.pressedOn = event.target instanceof Node ? event.target : null;
    const { pointerMark } = this.props;
    if (pointerMark === undefined || !event.isPrimary || event.button !== 0) return;
    this.clearMarkedPress();
    const mark = event.target instanceof Element ? event.target.closest(pointerMark) : null;
    if (mark === null) return;
    this.markedPress = { pointerId: event.pointerId, mark };
    if (event.pointerType === "mouse") {
      // Pointerup waits for the last button. Mouseup also fires when the first button lifts.
      window.addEventListener("mouseup", this.mouseReleased, true);
    }
  };

  private readonly mouseReleased = (event: MouseEvent): void => {
    if (event.button === 0) this.clearMarkedPress();
  };

  private readonly clearMarkedPress = (): void => {
    if (this.markedPress === null) return;
    window.removeEventListener("mouseup", this.mouseReleased, true);
    this.markedPress = null;
  };

  private readonly pressEnded = (event: PointerEvent): void => {
    if (this.markedPress?.pointerId === event.pointerId) this.clearMarkedPress();
    if (this.pressedOn === null) return;
    window.clearTimeout(this.pressEnds);
    this.pressEnds = window.setTimeout(() => {
      this.pressEnds = undefined;
      this.pressedOn = null;
    }, 0);
  };

  private readonly setRoot = (node: HTMLElement | null): void => {
    if (this.root !== null) {
      this.clearMarkedPress();
      this.root.removeEventListener("pointerover", this.pointerOver);
      this.root.removeEventListener("pointerout", this.pointerOut);
      this.root.removeEventListener("focusin", this.focusMoved);
      this.root.removeEventListener("keydown", this.readerPressed, true);
      this.root.removeEventListener("pointerdown", this.pointerPressed, true);
    }
    this.keepPlace(null);
    this.contentSize?.disconnect();
    this.contentSize = null;
    this.root = node;
    if (node !== null) {
      node.addEventListener("pointerover", this.pointerOver);
      node.addEventListener("pointerout", this.pointerOut);
      node.addEventListener("focusin", this.focusMoved);
      node.addEventListener("keydown", this.readerPressed, true);
      node.addEventListener("pointerdown", this.pointerPressed, true);
      if (typeof ResizeObserver !== "undefined") {
        this.contentSize = new ResizeObserver(this.contentResized);
        this.contentSize.observe(node);
      }
    }
    const { rootRef } = this.props;
    if (rootRef !== undefined) rootRef.current = node;
  };

  interacted(): (AnchorRow & { row: HTMLElement }) | null {
    const root = this.root;
    if (root === null) return null;
    const selector = `[${this.props.item}]`;
    const focused = rowWithin(root, selector, focusedControl());
    const resting =
      this.hovered !== null && (!this.onOwnCard || refPreviewOpenedIn(this.hovered))
        ? this.hovered
        : null;
    const hovered = resting !== null && root.contains(resting) ? resting : null;
    const chosen =
      focused !== null
        ? { row: focused, via: "focus" as const }
        : hovered !== null
          ? { row: hovered, via: "pointer" as const }
          : null;
    return chosen === null ? null : { ...chosen, id: this.idOf(chosen.row) };
  }

  current(): (AnchorRow & { row: HTMLElement }) | null {
    const named = this.named();
    const box = this.scrollerElement();
    if (
      named === null ||
      (box === null && this.owns !== "document") ||
      !this.keptOnlyInView(named.via)
    ) {
      return named;
    }
    const row = this.rowToKeep(named.row, box?.getBoundingClientRect() ?? this.view());
    if (row === named.row) return named;
    return row === null ? null : { id: this.idOf(row), row, via: "view" };
  }

  private listReadAt(): (AnchorRow & { row: HTMLElement }) | null {
    return this.owns !== null && this.focusHoldsList() ? this.centerRow() : null;
  }

  private focusHoldsList(): boolean {
    const active = document.activeElement;
    const box = this.keptBox();
    const root = this.root;
    return (
      active !== null &&
      box !== null &&
      root !== null &&
      box.contains(active) &&
      active.contains(root)
    );
  }

  private named(): (AnchorRow & { row: HTMLElement }) | null {
    const interacted = this.interacted();
    if (interacted !== null) return interacted;
    const kept = this.hostKept() ?? this.readerKept();
    if (kept !== null) return { id: this.idOf(kept), row: kept, via: "kept" };
    return this.centerRow();
  }

  private centerRow(): (AnchorRow & { row: HTMLElement }) | null {
    const root = this.root;
    if (root === null) return null;
    const scroller = this.scrollerElement();
    if (whereTheReaderIs(scroller) <= 0) return null;
    const row = rowAtCenter(root, `[${this.props.item}]`, scroller);
    return row === null ? null : { id: this.idOf(row), row, via: "center" };
  }

  private readerKept(): HTMLElement | null {
    const held = this.held;
    if (this.owns === null || held === null || held.hostRow !== null) {
      return null;
    }
    return this.keptBox() === null ? null : this.rowById(held.id);
  }

  keepRow(row: HTMLElement | null, element?: Element): void {
    const root = this.root;
    const scroller = this.scrollerElement();
    if (
      row === null ||
      root === null ||
      (scroller === null && this.owns !== "document") ||
      rowWithin(root, `[${this.props.item}]`, row) !== row
    ) {
      if (this.held !== null && this.held.hostRow !== null) this.keepPlace(null);
      return;
    }
    const hand = this.interacted();
    const view = scroller?.getBoundingClientRect() ?? this.view();
    if (hand !== null && overlaps(hand.row.getBoundingClientRect(), view)) return;
    this.keepPlace({ host: true, inner: element ?? null, row, via: "kept" });
  }

  private hostKept(): HTMLElement | null {
    const held = this.held;
    return held === null || held.hostRow === null ? null : this.heldRow(held);
  }

  private idOf(row: HTMLElement): string {
    const id = row.getAttribute(this.props.item);
    if (id === null) {
      throw new Error(`viewport anchor row is missing its ${this.props.item} value`);
    }
    return id;
  }

  private leavingAbove(row: HTMLElement, previous: Readonly<ViewportAnchorProps>): Leaving[] {
    const root = this.root;
    if (root === null || (previous.leaving === undefined && this.props.leaving === undefined)) {
      return [];
    }
    const selector = `[${this.props.item}]`;
    const found: Leaving[] = [];
    for (const each of root.querySelectorAll<HTMLElement>(selector)) {
      if (each === row) break;
      const id = this.idOf(each);
      if (!this.namedLeaving(id, previous)) continue;
      const lead = each.previousElementSibling;
      found.push({
        by: spaceTaken(each),
        id,
        lead: found.at(-1)?.trail?.element === lead ? null : beside(lead, selector),
        trail: beside(each.nextElementSibling, selector),
      });
    }
    return found;
  }

  private namedLeaving(id: string, previous: Readonly<ViewportAnchorProps>): boolean {
    return previous.leaving?.(id) === true || this.props.leaving?.(id) === true;
  }

  private standInFor(row: HTMLElement, previous: Readonly<ViewportAnchorProps>): Place | null {
    const root = this.root;
    if (root === null) return null;
    let before: HTMLElement | null = null;
    let after: HTMLElement | null = null;
    let passed = false;
    for (const each of root.querySelectorAll<HTMLElement>(`[${this.props.item}]`)) {
      if (each === row) {
        passed = true;
      } else if (!row.contains(each) && !this.namedLeaving(this.idOf(each), previous)) {
        if (passed) {
          after = each;
          break;
        }
        before = each;
      }
    }
    const stands = after ?? before;
    if (stands === null) return null;
    return {
      group: this.groupOf(stands),
      id: this.idOf(stands),
      leaving: this.leavingAbove(stands, previous),
      top: stands.getBoundingClientRect().top,
    };
  }

  private freedAbove(row: HTMLElement, leaving: readonly Leaving[]): number {
    let freed = 0;
    for (const { by, id, lead, trail } of leaving) {
      const now = this.rowById(id);
      const above =
        now !== null && (row.compareDocumentPosition(now) & Node.DOCUMENT_POSITION_PRECEDING) !== 0;
      if (above) {
        freed += by - spaceTaken(now);
        continue;
      }
      freed += by;
      freed += freedBy(lead);
      freed += freedBy(trail);
    }
    return freed;
  }

  private broughtAbove(root: HTMLElement, row: HTMLElement, before: ListBefore | null): number {
    const { arriving, item } = this.props;
    if (arriving === undefined) return 0;
    const selector = `[${item}]`;
    let brought = 0;
    for (const each of root.querySelectorAll<HTMLElement>(selector)) {
      if (each === row) break;
      if (!arriving(this.idOf(each))) continue;
      brought += spaceTaken(each);
      const trail = each.nextElementSibling;
      if (
        trail !== null &&
        before !== null &&
        trail.parentElement === before.list &&
        !trail.matches(selector) &&
        !before.elements.has(trail)
      ) {
        brought += spaceTaken(trail);
      }
    }
    return brought;
  }

  private focusSight(row: HTMLElement): FocusSight | null {
    const focused = document.activeElement;
    if (focused === null || !row.contains(focused)) return null;
    const { bottom, top } = this.view();
    const box = focused.getBoundingClientRect();
    return {
      focused,
      meets: box.bottom >= top && box.top <= bottom,
      whole: box.top >= top && box.bottom <= bottom,
    };
  }

  private showFocused(row: HTMLElement): void {
    const sight = this.focusSight(row);
    if (sight?.meets && !sight.whole) scrollToNearest(sight.focused);
  }

  getSnapshotBeforeUpdate(
    previousProps: Readonly<ViewportAnchorProps>
  ): Snapshot | PressedRow | null {
    const snapshot = this.measure(previousProps);
    if (
      snapshot === null ||
      "row" in snapshot ||
      (snapshot.leaving.length === 0 && !snapshot.selfLeaving)
    ) {
      this.nativeAnchoring.release();
    }
    return snapshot;
  }

  private pressedRow(): PressedRow | null {
    const root = this.root;
    if (root === null || !pressArmed()) return null;
    const row = controlIn(this.scrollerElement() ?? document, CONTROL.controlRow);
    if (row === null || root.contains(row) || !pressMadeIn(row)) return null;
    return { row, top: row.getBoundingClientRect().top };
  }

  private measure(previousProps: Readonly<ViewportAnchorProps>): Snapshot | PressedRow | null {
    const { enabled } = this.props;
    if (enabled !== undefined && !enabled()) {
      if (this.owns === "document") this.keepPlace(null);
      return null;
    }
    if (this.boxClaimed()) return null;
    if (this.props.pointerMark !== undefined) {
      const root = this.root;
      const mark = this.markedPress?.mark;
      if (root === null || mark === undefined) return null;
      const row = rowWithin(root, `[${this.props.item}]`, mark);
      if (row === null || mark.getClientRects().length === 0) {
        this.clearMarkedPress();
        return null;
      }
      return { mark, row, top: row.getBoundingClientRect().top };
    }
    const pressed = this.pressedRow();
    if (pressed !== null) return pressed;
    const current = this.current();
    if (current === null) return null;
    const at = this.groupOf(current.row);
    const held = this.heldTop(current.id, at);
    const leaving = this.leavingAbove(current.row, previousProps);
    const selfLeaving = this.namedLeaving(current.id, previousProps);
    const top = held ?? current.row.getBoundingClientRect().top;
    const standIn = selfLeaving ? this.standInFor(current.row, previousProps) : null;
    const holding = leaving.length > 0 || selfLeaving;
    if (holding) this.holdNativeAnchoring();
    const windowTop = holding && this.scrollerElement() === null ? whereTheReaderIs(null) : null;
    const list = current.row.parentElement;
    const listBefore =
      this.props.arriving === undefined || list === null
        ? null
        : { elements: new Set(list.children), list };
    return {
      group: at,
      id: current.id,
      leaving,
      listBefore,
      selfLeaving,
      standIn,
      top,
      via: current.via,
      windowTop,
    };
  }

  componentDidUpdate(
    _previousProps: Readonly<ViewportAnchorProps>,
    _previousState: Readonly<object>,
    snapshot: Snapshot | PressedRow | null
  ): void {
    try {
      if (this.held !== null && this.held.hostRow !== null && this.hostKept() === null) {
        this.keepPlace(null);
      }
      this.putPlaceBack(snapshot);
    } finally {
      this.nativeAnchoring.releaseAfterRendering();
    }
  }

  private putPlaceBack(snapshot: Snapshot | PressedRow | null): void {
    const root = this.root;
    if (snapshot === null || root === null) return;
    if ("row" in snapshot) {
      this.keepPressedRow(snapshot);
      return;
    }
    const { windowTop } = snapshot;
    if (windowTop !== null && Math.abs(whereTheReaderIs(null) - windowTop) > 0.5) {
      this.moveBy(windowTop - whereTheReaderIs(null));
    }
    const current = this.rowById(snapshot.id);
    const place = current === null ? snapshot.standIn : snapshot;
    const element = current ?? (place === null ? null : this.rowById(place.id));
    if (place === null || element === null) return;
    const { group } = this.props;
    if (group !== undefined && element.getAttribute(group) !== place.group) return;
    const freed = this.freedAbove(element, place.leaving);
    const brought = this.broughtAbove(root, element, snapshot.listBefore);
    const top = place.top - freed + brought;
    const delta = element.getBoundingClientRect().top - top;
    const pressMoved = freed > 0 || brought > 0;
    if (delta === 0 && !pressMoved) return;
    const wholeBefore = delta !== 0 && this.focusSight(element)?.whole === true;
    if (delta !== 0) this.moveBy(delta);
    this.restampHeld(place.id, place.top, top);
    if (pressMoved && this.held?.id !== place.id) this.keepPlace(null);
    if ((pressMoved && snapshot.via === "focus") || wholeBefore) this.showFocused(element);
  }

  private keepPressedRow({ mark, row, top }: PressedRow): void {
    this.keepPlace(null);
    if (mark !== undefined && (!row.contains(mark) || mark.getClientRects().length === 0)) {
      this.clearMarkedPress();
      return;
    }
    if (!row.isConnected) return;
    const delta = row.getBoundingClientRect().top - top;
    if (delta !== 0) this.moveBy(delta);
  }

  render(): ReactNode {
    const { as: Tag = "div", children, className, label } = this.props;
    return (
      <Tag aria-label={label} className={className} ref={this.setRoot}>
        {children}
      </Tag>
    );
  }
}
