import { flushSync } from "react-dom";

import { moveTheScroll } from "../../lib/readers-place";

const CUT_LINES = 6;

const CUT_WORDS = 20;

const CUT_SLACK = 12;

export const NEAR_BAND = "100% 0px";

const SLICE_MS = 50;

const ROW = "[data-node-row]";

export interface Clamp {
  readonly height: number;
  readonly hidden: number;
  readonly pictures: boolean;
}

type Report = (clamp: Clamp | undefined) => void;

interface Measured {
  readonly clamp: Clamp | undefined;
  readonly element: HTMLElement;
  readonly top: number;
}

interface Anchor {
  readonly element: HTMLElement;
  readonly top: number;
}

interface Watched {
  readonly boxes: readonly Element[];
  clamp: Clamp | undefined;
  face: number | undefined;
  near: boolean;
  readonly report: Report;
  width: number | undefined;
}

class ClampMeasurer {
  readonly #rows = new Map<Element, Watched>();
  readonly #due = new Set<HTMLElement>();
  readonly #held = new Set<HTMLElement>();
  readonly #mounted: HTMLElement[] = [];
  readonly #owners = new Map<Element, HTMLElement>();
  readonly #fonts: FontFaceSet | undefined = document.fonts;
  #faces = 0;
  readonly #near: IntersectionObserver | undefined;
  readonly #sizes: ResizeObserver | undefined;
  #frame: number | undefined;

  constructor() {
    this.#near =
      typeof IntersectionObserver === "undefined"
        ? undefined
        : new IntersectionObserver(
            (entries) => {
              for (const entry of entries) {
                const watched = this.#rows.get(entry.target);
                if (watched === undefined || !(entry.target instanceof HTMLElement)) continue;
                watched.near = entry.isIntersecting;
                this.#queue(entry.target);
              }
            },
            { rootMargin: NEAR_BAND }
          );
    this.#sizes =
      typeof ResizeObserver === "undefined"
        ? undefined
        : new ResizeObserver((entries) => {
            for (const entry of entries) {
              const element = this.#owners.get(entry.target);
              const watched = element === undefined ? undefined : this.#rows.get(element);
              if (element === undefined || watched === undefined) continue;
              if (entry.target === element) {
                const { width } = entry.contentRect;
                const widened = width !== watched.width;
                watched.width = width;
                if (!widened && watched.clamp !== undefined) continue;
              }
              this.#queue(element);
            }
          });
    this.#fonts?.addEventListener("loadingdone", this.#faceArrived);
    document.addEventListener("scroll", this.#viewMoved, { capture: true, passive: true });
  }

  watch(element: HTMLElement, report: Report): () => void {
    const boxes = [element, ...element.children];
    this.#rows.set(element, {
      boxes,
      clamp: undefined,
      face: undefined,
      near: this.#near === undefined,
      report,
      width: undefined,
    });
    this.#near?.observe(element);
    for (const box of boxes) {
      this.#owners.set(box, element);
      this.#sizes?.observe(box);
    }
    this.#measureAsMounted(element);
    this.#queue(element);
    return () => this.#unwatch(element);
  }

  redrawn(element: HTMLElement): void {
    if (this.#rows.get(element)?.face === undefined) return;
    this.#measureAsMounted(element);
  }

  get idle(): boolean {
    return this.#rows.size === 0;
  }

  stop(): void {
    this.#near?.disconnect();
    this.#sizes?.disconnect();
    this.#fonts?.removeEventListener("loadingdone", this.#faceArrived);
    document.removeEventListener("scroll", this.#viewMoved, { capture: true });
    if (this.#frame !== undefined) window.cancelAnimationFrame(this.#frame);
    this.#frame = undefined;
  }

  #unwatch(element: HTMLElement): void {
    const watched = this.#rows.get(element);
    if (watched === undefined) return;
    this.#rows.delete(element);
    this.#due.delete(element);
    this.#held.delete(element);
    this.#near?.unobserve(element);
    for (const box of watched.boxes) {
      this.#owners.delete(box);
      this.#sizes?.unobserve(box);
    }
  }

  #measureAsMounted(element: HTMLElement): void {
    this.#mounted.push(element);
    if (this.#mounted.length === 1) queueMicrotask(this.#measureMounted);
  }

  #queue(element: HTMLElement): void {
    if (this.#rows.get(element)?.near !== true) return;
    this.#due.add(element);
    this.#frame ??= window.requestAnimationFrame(this.#measure);
  }

  readonly #faceArrived = (): void => {
    this.#faces += 1;
    for (const [element, watched] of this.#rows) {
      if (watched.face !== undefined && element instanceof HTMLElement) this.#due.add(element);
    }
    if (this.#due.size > 0) this.#frame ??= window.requestAnimationFrame(this.#measure);
  };

  readonly #measureMounted = (): void => {
    const screen = window.innerHeight;
    const read: Measured[] = [];
    for (const element of this.#mounted.splice(0)) {
      if (!this.#rows.has(element)) continue;
      const box = element.getBoundingClientRect();
      if ((box.width === 0 && box.height === 0) || !inView(element, box, screen)) continue;
      read.push({ clamp: measureClamp(element, box.top), element, top: box.top });
      this.#held.delete(element);
    }
    if (read.length > 0) flushSync(() => this.#write(read));
  };

  readonly #viewMoved = (): void => {
    if (this.#held.size === 0) return;
    for (const element of this.#held) this.#due.add(element);
    this.#frame ??= window.requestAnimationFrame(this.#measure);
  };

  readonly #measure = (): void => {
    this.#frame = undefined;
    const until = performance.now() + SLICE_MS;
    const screen = window.innerHeight;
    const read: Measured[] = [];
    let taken = 0;
    for (const element of this.#due) {
      if (taken > 0 && performance.now() >= until) break;
      taken += 1;
      this.#due.delete(element);
      this.#held.delete(element);
      const box = element.getBoundingClientRect();
      const face = this.#rows.get(element)?.face;
      const stale = face !== undefined && face < this.#faces;
      const laidOut = box.width > 0 || box.height > 0;
      if (this.#near !== undefined && !(stale ? laidOut : withinBand(box))) continue;
      if (inView(element, box, screen)) {
        this.#held.add(element);
        continue;
      }
      read.push({ clamp: measureClamp(element, box.top), element, top: box.top });
    }
    const anchor = this.#anchorOf(read, screen);
    if (anchor === undefined) this.#write(read);
    else {
      flushSync(() => this.#write(read));
      if (anchor.element.isConnected) {
        const moved = anchor.element.getBoundingClientRect().top - anchor.top;
        if (moved !== 0) moveTheScroll(anchor.element, moved);
      }
    }
    if (this.#due.size > 0) this.#frame = window.requestAnimationFrame(this.#measure);
  };

  #write(read: readonly Measured[]): void {
    for (const { clamp, element } of read) {
      const watched = this.#rows.get(element);
      if (watched === undefined) continue;
      watched.clamp = clamp;
      watched.face = this.#faces;
      watched.report(clamp);
    }
  }

  #anchorOf(read: readonly Measured[], screen: number): Anchor | undefined {
    const changed = read.find(
      ({ clamp, element, top }) => top < screen && !sameClamp(this.#rows.get(element)?.clamp, clamp)
    );
    return changed === undefined ? undefined : anchorRow(changed.element, screen);
  }
}

let measurer: ClampMeasurer | undefined;

export function watchClamp(element: HTMLElement, report: Report): () => void {
  const held = measurer ?? new ClampMeasurer();
  measurer = held;
  const unwatch = held.watch(element, report);
  return () => {
    unwatch();
    if (!held.idle) return;
    held.stop();
    if (measurer === held) measurer = undefined;
  };
}

export function clampRedrawn(element: HTMLElement): void {
  measurer?.redrawn(element);
}

function withinBand(box: DOMRect): boolean {
  if (box.width === 0 && box.height === 0) return false;
  const screen = window.innerHeight;
  return box.bottom >= -screen && box.top <= 2 * screen;
}

function inView(element: HTMLElement, box: DOMRect, screen: number): boolean {
  const row = element.closest(ROW);
  const span = row === null ? box : row.getBoundingClientRect();
  return span.bottom > 0 && span.top < screen;
}

function anchorRow(element: HTMLElement, screen: number): Anchor | undefined {
  const rows = element.closest(ROW)?.parentElement?.children;
  if (rows === undefined) return undefined;
  let low = 0;
  let high = rows.length;
  while (low < high) {
    const middle = (low + high) >>> 1;
    if ((rows[middle]?.getBoundingClientRect().bottom ?? 0) > 0) high = middle;
    else low = middle + 1;
  }
  let spanning: Anchor | undefined;
  for (let at = low; at < rows.length; at += 1) {
    const row = rows[at];
    if (!(row instanceof HTMLElement) || !row.matches(ROW)) continue;
    const box = row.getBoundingClientRect();
    if (box.height === 0) continue;
    if (box.top >= screen) break;
    if (box.top >= 0 && box.bottom <= screen) return { element: row, top: box.top };
    if (box.top > 0) break;
    spanning ??= { element: row, top: box.top };
  }
  return spanning;
}

export function sameClamp(one: Clamp | undefined, other: Clamp | undefined): boolean {
  return (
    one?.height === other?.height &&
    one?.hidden === other?.hidden &&
    one?.pictures === other?.pictures
  );
}

function measureClamp(element: HTMLElement, top: number): Clamp | undefined {
  const pitch = Number.parseFloat(getComputedStyle(element).lineHeight);
  const limit = CUT_LINES * (Number.isFinite(pitch) ? pitch : 24);
  if (element.scrollHeight <= limit + CUT_SLACK) return undefined;
  let hidden = 0;
  for (const block of blocksOf(element)) {
    const box = block.getBoundingClientRect();
    const from = box.top - top;
    const to = box.bottom - top;
    const count = (block.textContent ?? "").split(/\s+/u).filter(Boolean).length;
    if (from >= limit) hidden += count;
    else if (to > limit && box.height > 0) hidden += count * ((to - limit) / box.height);
  }
  const held = Math.round(hidden);
  if (held <= CUT_WORDS) return undefined;
  let height = limit;
  let pictures = false;
  for (const picture of element.querySelectorAll("img")) {
    const box = picture.getBoundingClientRect();
    if (box.top - top < limit && box.bottom - top > limit) {
      height = Math.max(height, box.bottom - top + 6);
      pictures = true;
    }
  }
  return { height, hidden: held, pictures };
}

function blocksOf(element: HTMLElement): Element[] {
  const drawn = element.querySelector(".dispatch-markdown");
  if (drawn !== null && drawn.children.length > 0) return [...drawn.children];
  const first = element.firstElementChild;
  return first === null ? [] : [first];
}
