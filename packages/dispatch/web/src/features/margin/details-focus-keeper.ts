import { type RefObject, useEffect } from "react";

import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { pressStillReaders } from "../writes/write-store";

const CONTROLS = "a[href], button, input, select, textarea, [tabindex]";

const CLIPPING: Readonly<Record<string, true>> = {
  auto: true,
  clip: true,
  hidden: true,
  scroll: true,
};

const SCROLLING: Readonly<Record<string, true>> = {
  auto: true,
  scroll: true,
};

const PINNED: Readonly<Record<string, true>> = {
  fixed: true,
  sticky: true,
};

const WATCHED: MutationObserverInit = {
  attributeFilter: ["disabled", "hidden"],
  attributes: true,
  childList: true,
  subtree: true,
};

const PRESSES = ["click", "keydown"] as const;

const BUSY: MutationObserverInit = {
  attributeFilter: ["aria-busy", "aria-disabled", "disabled"],
};

export const HISTORY_ENTRY_ATTRIBUTE = "data-history-entry";

type ControlIdentity = string;

const ITEM_ATTRIBUTES = [
  HISTORY_ENTRY_ATTRIBUTE,
  "data-details-property",
  "data-details-row",
  "data-margin-item",
  "data-pin",
] as const;
const ITEM_SELECTOR = ITEM_ATTRIBUTES.map((attribute) => `[${attribute}]`).join(", ");

interface Span {
  readonly bottom: number;
  readonly top: number;
}

interface Bounds extends Span {
  readonly left: number;
  readonly right: number;
}

interface Frame {
  readonly clip: Bounds | null;
  readonly pinned: boolean;
}

type Loss = "disabled" | "hidden" | "removed";

export function useDetailsFocusKeeper(box: RefObject<HTMLElement | null>, active: boolean): void {
  useEffect(() => {
    const root = box.current;
    if (!active || root === null) return;
    return keepFocusIn(root);
  }, [active, box]);
}

export interface PressWatch<C extends Element = Element> {
  readonly control: C;
  hear(event: Event): void;
  stands(): boolean;
  follow(control: C): void;
  stop(): void;
}

/**
 * Watches the reader's presses on `control`, the control that holds the focus, by the one rule
 * every hand-on of Details follows. A loss of the focus the reader caused - a loss of the control
 * while a press of theirs on it stands - is handed on inside its region. A loss they did not
 * cause leaves the focus on the page's body, and nothing scrolls.
 *
 * Only an act on the control is a press: a click, which is a pointer's click, or Enter or Space
 * on a button, or Enter on a link, which the browser turns into a click; or a key the control
 * handles as its act. A handler takes such a key, so its default is prevented once the page's
 * handlers have run. React runs them at the app's root, so the watch reads that only once the
 * key's dispatch is over. A key that acts on nothing - ArrowDown, PageDown and every other key the
 * reader reads by, which scroll Details - is no press. Nor is a pointer going down by itself: a
 * click follows one that acts.
 *
 * A press stands until it is answered while the control still stands, on the page and not hidden.
 * Where the control was busy as it was pressed, or turned busy since - `aria-busy` while a read it
 * sent is out, `aria-disabled` or `disabled` while a write is - the press is answered as soon as
 * the control is neither busy nor disabled again, unless the press its write began is still the
 * reader's (`pressStillReaders`): a write that ended leaving open whether it was made is theirs
 * through the read that would draw it, up to that press's bound, and the press is answered once
 * the press says no more. Where the act made it busy in none of those ways, the press is answered
 * once the commit that answers the act has drawn, two frames after the press. So a loss while the
 * act is out - in the commit the press made, while the control is busy, or as the act lands - is
 * the reader's, and a loss after the press was answered is not: a Retry whose read failed again
 * stands answered, and a read that answers on its own later and takes it away leaves the focus on
 * the page's body. A press belongs to the control it was made on, and the holder of the watch
 * stops it, forgetting the press, once the focus moves to another control.
 */
export function watchPresses<C extends Element>(control: C): PressWatch<C> {
  let watched = control;
  let acted = false;
  let key: Event | null = null;
  let tookBusy = false;
  // The press the act's write began under (`pressOfWrite`), read as the control turned busy for
  // it, and whether the control stands idle again while that press is still the reader's.
  let written: WritePress = null;
  let idleWhileReaders = false;
  let frame: number | null = null;
  const observer = new MutationObserver(() => {
    if (stands() && (tookBusy || busy(watched))) answerIfIdle();
  });
  observer.observe(control, BUSY);

  function stands(): boolean {
    if (idleWhileReaders && !pressStillReaders(written)) answer();
    return acted || key?.defaultPrevented === true;
  }

  function settleKey(): void {
    if (key?.defaultPrevented === true) acted = true;
    key = null;
  }

  function answer(): void {
    acted = false;
    key = null;
    tookBusy = false;
    written = null;
    idleWhileReaders = false;
    if (frame !== null) window.cancelAnimationFrame(frame);
    frame = null;
  }

  // Answers the press where the control stands idle where the reader pressed it, on the page and
  // not hidden, and the press its write began is no longer the reader's; a control still busy is
  // noted, and its going idle answers the press (`observer`).
  function answerIfIdle(): void {
    if (busy(watched)) {
      if (!tookBusy) written = pressOfWrite();
      tookBusy = true;
    } else if (watched.isConnected && watched.closest("[hidden]") === null) {
      idleWhileReaders = pressStillReaders(written);
      if (!idleWhileReaders) answer();
    }
  }

  function framesDrawn(): void {
    frame = null;
    settleKey();
    if (acted) answerIfIdle();
  }

  return {
    get control() {
      return watched;
    },
    follow(next) {
      watched = next;
      observer.disconnect();
      observer.observe(watched, BUSY);
    },
    hear(event) {
      const { target, type } = event;
      if (
        document.activeElement !== watched ||
        !(target instanceof Node) ||
        !watched.contains(target)
      ) {
        return;
      }
      settleKey();
      if (!acted) tookBusy = false;
      if (type === "click") acted = true;
      else key = event;
      if (busy(watched)) tookBusy = true;
      if (frame !== null) window.cancelAnimationFrame(frame);
      frame = window.requestAnimationFrame(() => {
        frame = window.requestAnimationFrame(framesDrawn);
      });
    },
    stands,
    stop() {
      answer();
      observer.disconnect();
    },
  };
}

function busy(control: Element): boolean {
  return (
    control.getAttribute("aria-busy") === "true" ||
    control.getAttribute("aria-disabled") === "true" ||
    control.matches(":disabled")
  );
}

function keepFocusIn(root: HTMLElement): () => void {
  let held: { readonly item: string | null; readonly press: PressWatch<HTMLElement> } | null = null;
  let pending: { readonly records: MutationRecord[]; readonly timer: number } | null = null;
  const observer = new MutationObserver((records) => keep(records, false));
  const listening = new AbortController();

  function note(target: EventTarget | null): void {
    if (!(target instanceof HTMLElement) || target === root) {
      forget();
      return;
    }
    cancel();
    if (held?.press.control !== target) {
      held?.press.stop();
      held = { item: itemOf(target), press: watchPresses(target) };
    }
    observer.observe(root, WATCHED);
  }

  function hear(event: Event): void {
    held?.press.hear(event);
  }

  function forget(): void {
    cancel();
    held?.press.stop();
    held = null;
    observer.disconnect();
  }

  function cancel(): void {
    if (pending === null) return;
    window.clearTimeout(pending.timer);
    pending = null;
  }

  function keep(records: readonly MutationRecord[], measure: boolean): void {
    const focus = document.activeElement;
    const onPage = focus === null || focus === document.body;
    if (!onPage && !root.contains(focus)) {
      forget();
      return;
    }
    if (held === null) return;
    const { control } = held.press;
    const loss = lossOf(
      control,
      root,
      records,
      measure ||
        records.some(
          (record) => record.attributeName === "hidden" && record.target.contains(control)
        )
    );
    if (loss === null) {
      if (onPage) forget();
      return;
    }
    if (!onPage && (focus !== control || loss === "removed")) return;
    if (pending === null) {
      pending = { records: [...records], timer: window.setTimeout(move, 0) };
    } else {
      pending.records.push(...records);
    }
  }

  function move(): void {
    if (pending === null || held === null) return;
    const { records } = pending;
    pending = null;
    const { item, press } = held;
    const { control } = press;
    const focus = document.activeElement;
    if (
      focus !== null &&
      focus !== document.body &&
      (focus !== control || lossOf(control, root, [], true) === null)
    ) {
      return;
    }
    if (!drawn(root)) return;
    const removal = removalOf(control, records);
    const stood = placeOf(control, root, removal);
    const replacement = replacementOf(identityOf(control, item), root, records, stood);
    const target =
      replacement ??
      (press.stands()
        ? (nearestTo(stood, root, scrollerOf(removal?.target ?? control.parentElement, root)) ??
          headingOf(root))
        : null);
    if (target === null) {
      forget();
      return;
    }
    if (target === replacement) {
      press.follow(replacement);
    }
    target.focus({ preventScroll: true });
  }

  for (const type of PRESSES) {
    root.addEventListener(type, hear, { capture: true, signal: listening.signal });
  }

  root.addEventListener("focusin", (event) => note(event.target), { signal: listening.signal });
  root.addEventListener(
    "focusout",
    (event) => {
      const next = event.relatedTarget;
      if (next instanceof Node && root.contains(next)) return;
      if (next !== null) {
        forget();
        return;
      }
      queueMicrotask(() => {
        if (held !== null) keep(observer.takeRecords(), true);
      });
    },
    { signal: listening.signal }
  );
  if (root.contains(document.activeElement)) note(document.activeElement);
  return () => {
    listening.abort();
    forget();
  };
}

function lossOf(
  control: HTMLElement,
  root: HTMLElement,
  records: readonly MutationRecord[],
  measure: boolean
): Loss | null {
  if (!root.contains(control)) return "removed";
  if (control.matches(":disabled")) return "disabled";
  if (measure && !drawn(control)) return "hidden";
  return removalOf(control, records) === undefined ? null : "removed";
}

function drawn(element: Element): boolean {
  return element.getClientRects().length > 0;
}

function removalOf(control: Node, records: readonly MutationRecord[]): MutationRecord | undefined {
  let removal: MutationRecord | undefined;
  for (const record of records) {
    for (const removed of record.removedNodes) {
      if (removed.contains(control)) {
        removal = record;
        break;
      }
    }
  }
  return removal;
}

function identityOf(control: HTMLElement, item: string | null): ControlIdentity {
  return JSON.stringify([
    item,
    control.id,
    control.tagName,
    control.getAttribute("role"),
    control.getAttribute("aria-label") ?? (control.textContent ?? "").trim(),
  ]);
}

function itemOf(control: Element): string | null {
  const item = control.closest(ITEM_SELECTOR);
  return item === null
    ? null
    : JSON.stringify(ITEM_ATTRIBUTES.map((attribute) => item.getAttribute(attribute)));
}

function placeOf(
  control: HTMLElement,
  root: HTMLElement,
  removal: MutationRecord | undefined
): Span | null {
  if (removal !== undefined) {
    return between(removal.previousSibling, removal.nextSibling, removal.target, root);
  }
  if (!root.contains(control)) return null;
  if (drawn(control)) return control.getBoundingClientRect();
  let outer: Element = control;
  while (
    outer.parentElement !== null &&
    outer.parentElement !== root &&
    !drawn(outer.parentElement)
  ) {
    outer = outer.parentElement;
  }
  return between(outer.previousSibling, outer.nextSibling, outer.parentNode ?? root, root);
}

function between(
  before: Node | null,
  after: Node | null,
  parent: Node,
  root: HTMLElement
): Span | null {
  const above = drawnSibling(before, "previousSibling")?.getBoundingClientRect().bottom;
  const below = drawnSibling(after, "nextSibling")?.getBoundingClientRect().top;
  if (above !== undefined && below !== undefined) {
    return { bottom: Math.max(above, below), top: Math.min(above, below) };
  }
  const edge = above ?? below ?? drawnAround(parent, root)?.getBoundingClientRect().top;
  return edge === undefined ? null : { bottom: edge, top: edge };
}

function drawnSibling(start: Node | null, step: "nextSibling" | "previousSibling"): Element | null {
  for (let node = start; node !== null; node = node[step]) {
    if (node instanceof Element && node.isConnected && drawn(node)) return node;
  }
  return null;
}

function drawnAround(start: Node, root: HTMLElement): Element | null {
  for (
    let node: Node | null = start;
    node !== null;
    node = node === root ? null : node.parentNode
  ) {
    if (node instanceof Element && node.isConnected && drawn(node)) return node;
  }
  return null;
}

function distance(rect: Span, stood: Span): number {
  return Math.max(0, stood.top - rect.bottom, rect.top - stood.bottom);
}

function replacementOf(
  identity: ControlIdentity,
  root: HTMLElement,
  records: readonly MutationRecord[],
  stood: Span | null
): HTMLElement | null {
  let replacement: HTMLElement | null = null;
  let nearest = Number.POSITIVE_INFINITY;
  for (const record of records) {
    for (const added of record.addedNodes) {
      if (!(added instanceof Element) || !root.contains(added)) continue;
      for (const control of [added, ...added.querySelectorAll(CONTROLS)]) {
        if (
          !(control instanceof HTMLElement) ||
          !control.matches(CONTROLS) ||
          control.matches(":disabled") ||
          !drawn(control) ||
          identityOf(control, itemOf(control)) !== identity
        ) {
          continue;
        }
        const away = stood === null ? 0 : distance(control.getBoundingClientRect(), stood);
        if (away < nearest) {
          nearest = away;
          replacement = control;
        }
      }
    }
  }
  return replacement;
}

function nearestTo(
  stood: Span | null,
  root: HTMLElement,
  scroller: Element | null
): HTMLElement | null {
  if (stood === null) return null;
  const sight = sightOf(root);
  const frames = new Map<Element, Frame>();
  const nearestIn = (scope: Element, searched: Element | null): HTMLElement | null => {
    let nearest: HTMLElement | null = null;
    let best = Number.POSITIVE_INFINITY;
    for (const control of scope.querySelectorAll(CONTROLS)) {
      if (
        !(control instanceof HTMLElement) ||
        control.tabIndex < 0 ||
        control.matches(":disabled") ||
        !drawn(control) ||
        searched?.contains(control) === true
      ) {
        continue;
      }
      const rect = control.getBoundingClientRect();
      const away = distance(rect, stood);
      if (away < best && inSightUnpinned(control, rect, root, sight, frames)) {
        best = away;
        nearest = control;
      }
    }
    return nearest;
  };
  return (scroller === null ? null : nearestIn(scroller, null)) ?? nearestIn(root, scroller);
}

function scrollerOf(start: Node | null, root: HTMLElement): Element | null {
  if (start === null || !root.contains(start)) return null;
  for (
    let node = start instanceof Element ? start : start.parentElement;
    node !== null && node !== root;
    node = node.parentElement
  ) {
    const style = getComputedStyle(node);
    if (SCROLLING[style.overflowY] === true || SCROLLING[style.overflowX] === true) return node;
  }
  return null;
}

function sightOf(root: HTMLElement): Bounds {
  const rect = root.getBoundingClientRect();
  return {
    bottom: Math.min(rect.bottom, window.innerHeight),
    left: Math.max(rect.left, 0),
    right: Math.min(rect.right, window.innerWidth),
    top: Math.max(rect.top, 0),
  };
}

function inSightUnpinned(
  control: HTMLElement,
  rect: Bounds,
  root: HTMLElement,
  sight: Bounds,
  frames: Map<Element, Frame>
): boolean {
  if (PINNED[getComputedStyle(control).position] === true) return false;
  let { bottom, left, right, top } = sight;
  for (
    let ancestor = control.parentElement;
    ancestor !== null && ancestor !== root;
    ancestor = ancestor.parentElement
  ) {
    let frame = frames.get(ancestor);
    if (frame === undefined) {
      const style = getComputedStyle(ancestor);
      frame = {
        clip:
          CLIPPING[style.overflowX] === true || CLIPPING[style.overflowY] === true
            ? ancestor.getBoundingClientRect()
            : null,
        pinned: PINNED[style.position] === true,
      };
      frames.set(ancestor, frame);
    }
    if (frame.pinned) return false;
    const { clip } = frame;
    if (clip !== null) {
      bottom = Math.min(bottom, clip.bottom);
      left = Math.max(left, clip.left);
      right = Math.min(right, clip.right);
      top = Math.max(top, clip.top);
    }
  }
  return rect.bottom > top && rect.top < bottom && rect.right > left && rect.left < right;
}

function headingOf(root: HTMLElement): HTMLElement | null {
  const heading = root.querySelector("h2");
  if (heading === null) return null;
  if (!heading.hasAttribute("tabindex")) heading.setAttribute("tabindex", "-1");
  return heading;
}
