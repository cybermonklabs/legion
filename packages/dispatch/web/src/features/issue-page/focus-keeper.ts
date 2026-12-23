import { type RefObject, useEffect, useLayoutEffect, useRef } from "react";

import { useFocusLossOwner } from "../../components/focus-place";
import { focusOnDocument } from "../shell/roving";
import { DETAILS_ATTRIBUTE } from "./margin-slot";

export interface FocusLoss {
  readonly root: HTMLElement;
  readonly lost: HTMLElement;
  readonly added: readonly HTMLElement[];
  readonly place: HTMLElement | null;
}

export type FocusFallback = (loss: FocusLoss) => HTMLElement | null | undefined;

const OUT_OF_REACH = "[hidden], [inert]";

function outOfReach(element: Element, within: Element | null | undefined): boolean {
  const shut = element.closest(OUT_OF_REACH);
  if (shut === null) return false;
  return within?.contains(element) !== true || !shut.contains(within);
}

export function canHoldFocus(
  element: Element | null | undefined,
  within?: Element | null
): element is HTMLElement {
  return (
    element instanceof HTMLElement &&
    element.isConnected &&
    !element.matches(":disabled") &&
    !outOfReach(element, within)
  );
}

export const FOCUS_ATTRIBUTES = ["disabled", "hidden", "inert"] as const;

const LOSSES: MutationObserverInit = {
  attributeFilter: [...FOCUS_ATTRIBUTES],
  attributes: true,
  childList: true,
  subtree: true,
};

const LAYER = `[role="dialog"], aside[${DETAILS_ATTRIBUTE}]`;

function outermostLayer(element: Element): Element | null {
  let outermost: Element | null = null;
  let layer = element.closest(LAYER);
  while (layer !== null) {
    outermost = layer;
    layer = layer.parentElement?.closest(LAYER) ?? null;
  }
  return outermost;
}

const LAYER_CLOSINGS: MutationObserverInit = {
  attributeFilter: ["hidden", "inert"],
  attributes: true,
  childList: true,
};

function addedBy(records: readonly MutationRecord[]): HTMLElement[] {
  const added: HTMLElement[] = [];
  for (const record of records) {
    for (const node of record.addedNodes) {
      if (node instanceof HTMLElement) added.push(node);
    }
  }
  return added;
}

function placeOf(lost: HTMLElement, records: readonly MutationRecord[]): HTMLElement | null {
  if (lost.isConnected) return lost.parentElement;
  let place: HTMLElement | null = null;
  for (const record of records) {
    const { target } = record;
    if (!(target instanceof HTMLElement) || !target.isConnected) continue;
    for (const removed of record.removedNodes) {
      if (removed.contains(lost)) place = target;
    }
  }
  return place;
}

function firstHolder(fallbacks: readonly FocusFallback[], loss: FocusLoss): HTMLElement | null {
  for (const fallback of fallbacks) {
    const next = fallback(loss);
    if (canHoldFocus(next)) return next;
  }
  return null;
}

export function hearPresses<T>(
  page: Document,
  begin: (event: PointerEvent) => T,
  done: (from: Element | null, start: T) => void
): () => void {
  let press: {
    readonly from: Element | null;
    readonly primary: boolean;
    readonly start: T;
  } | null = null;
  const notePress = (event: PointerEvent) => {
    press = { from: page.activeElement, primary: event.button === 0, start: begin(event) };
  };
  const endPress = () => {
    if (press === null) return;
    const { from, start } = press;
    press = null;
    done(from, start);
  };
  const notePointerUp = () => {
    if (press !== null && (!press.primary || page.activeElement !== press.from)) endPress();
  };
  const view = page.defaultView;
  page.addEventListener("pointerdown", notePress, true);
  page.addEventListener("pointerup", notePointerUp, true);
  page.addEventListener("pointercancel", endPress, true);
  page.addEventListener("dragend", endPress, true);
  page.addEventListener("contextmenu", endPress, true);
  page.addEventListener("click", endPress, true);
  view?.addEventListener("blur", endPress);
  return () => {
    page.removeEventListener("pointerdown", notePress, true);
    page.removeEventListener("pointerup", notePointerUp, true);
    page.removeEventListener("pointercancel", endPress, true);
    page.removeEventListener("dragend", endPress, true);
    page.removeEventListener("contextmenu", endPress, true);
    page.removeEventListener("click", endPress, true);
    view?.removeEventListener("blur", endPress);
  };
}

function watchLayer(
  region: HTMLElement,
  opener: HTMLElement,
  layer: Element,
  fallbacks: RefObject<readonly FocusFallback[]>
): () => void {
  const page = region.ownerDocument;
  const around: HTMLElement[] = [];
  for (let element = opener.parentElement; element !== null; element = element.parentElement) {
    around.push(element);
    if (element === region) break;
  }
  const app = region.closest("body > *");
  let pressedOntoPage = false;
  let read: number | undefined;

  const readPress = (from: Element | null, outside: boolean) => {
    if (page.activeElement === from) return;
    pressedOntoPage = outside && focusOnDocument() && from?.isConnected === true;
  };
  const noteFocus = (event: FocusEvent) => {
    const { target } = event;
    if (
      target instanceof Element &&
      app?.contains(target) === true &&
      outermostLayer(target) === null
    ) {
      stop();
      return;
    }
    pressedOntoPage = false;
  };
  const observer = new MutationObserver(() => {
    read ??= window.setTimeout(readLayer, 0);
  });
  const stop = () => {
    window.clearTimeout(read);
    read = undefined;
    observer.disconnect();
    page.removeEventListener("focusin", noteFocus, true);
    stopPresses();
  };
  const readLayer = () => {
    read = undefined;
    if (layer.isConnected && layer.closest(OUT_OF_REACH) === null) return;
    stop();
    const active = page.activeElement;
    const dropped = focusOnDocument() || layer.contains(active);
    if (!dropped || pressedOntoPage || canHoldFocus(opener)) return;
    const place = around.find((element) => element.isConnected) ?? null;
    const loss: FocusLoss = { added: [], lost: opener, place, root: region };
    firstHolder(fallbacks.current, loss)?.focus();
  };

  for (let node: Node | null = layer; node !== null; node = node.parentNode) {
    observer.observe(node, LAYER_CLOSINGS);
  }
  page.addEventListener("focusin", noteFocus, true);
  const stopPresses = hearPresses(
    page,
    (event) => !(event.target instanceof Node && layer.contains(event.target)),
    readPress
  );
  return stop;
}

/**
 * Keeps a reader's place in a region when a change takes away the control that holds the focus
 * (decision 216). It remembers which element inside `root` holds the focus. When that element is
 * removed, disabled, hidden or made inert while it holds the focus, the browser drops the focus to
 * the page's body; the keeper then asks `fallbacks` in order and focuses the first answer that
 * can hold the focus, so a keyboard reader goes on from where they were rather than from the top
 * of the page. A fallback reads the loss: the lost element, where it stood and what the same
 * change added, so it can find the control drawn in the lost one's place.
 *
 * The keeper waits one task before it moves the focus, and moves it only if the focus is still on
 * the body or on the lost element then: a site that hands the focus on itself, even from a passive
 * effect that runs after the change, keeps its own choice.
 *
 * The keeper is also the focus-loss owner of `root` (`useFocusLossOwner`), which the shared
 * hand-off of a held control (`components/focus-place.ts`) asks before it walks the page. Where
 * the element the keeper holds has left the page with the focus and a fallback can hold the
 * focus, the keeper takes that loss, and its own move places the focus: a press still live as
 * its write lands would otherwise have the shared walk land on whatever control of the page's
 * main content took the lost one's place, outside the region. Where no fallback can hold it, the
 * shared hand-off answers the loss.
 *
 * When the keeper moved the focus off a control because that control was disabled, and the
 * control is enabled again while the focus still rests where the keeper put it, the keeper gives
 * the focus back to it: a Retry that is disabled while its read runs again and enabled when that
 * read fails keeps the reader on the Retry. Any act of the reader in between ends that claim - a
 * key or a pointer press anywhere on the page, or a focus on any other element - and so do the
 * focus leaving the region and the control being removed.
 *
 * Apart from that give-back, it never moves the focus when nothing was lost. A focus the reader
 * moved elsewhere, a focus the reader put on the body (a press on the page, a `blur()`), and a
 * focus a handler already handed to another control all stay where they are. When no fallback can
 * hold the focus it stays on the body. A region nobody has focused costs nothing: the keeper
 * watches the region only while the focus is inside it.
 *
 * When the focus leaves the region for a layer outside it - the outermost dialog or Details'
 * drawer (`aside[data-details]`) around the element that took the focus, so a dialog inside
 * Details does not narrow the watch to that dialog - the keeper stops watching the region as
 * above, and watches that layer for the control the focus left (`watchLayer`): a write may take
 * that control away while the layer is open, and the layer then has nothing to give the focus
 * back to as it closes. That watch ends in four ways: when the focus comes back into the region,
 * whose own watch keeps the focus from there, even where it comes back into a dialog the region
 * draws, which is a layer of its own; when it goes on to an element of the page that stands in no
 * layer, from which a later fall to the body is no loss of the control's; once the layer has
 * closed, whether the keeper placed the focus, the layer's own code gave it back to the control,
 * or the reader moved it; and on unmount. A focus in another layer - a dialog the app draws in its
 * root, or a popover the layer opened on the page's body - keeps it going, since that layer gives
 * the focus back as it closes.
 *
 * `fallbacks` may be a new array on every render; the keeper always asks the latest one.
 */
export function useFocusKeeper(
  root: RefObject<HTMLElement | null>,
  fallbacks: readonly FocusFallback[]
): void {
  const latestFallbacks = useRef(fallbacks);
  useLayoutEffect(() => {
    latestFallbacks.current = fallbacks;
  });
  /** Whether the keeper takes the loss the shared hand-off asks the owners around a lost control
   *  about: the watch's own reading while it runs, else none. */
  const ownsLoss = useRef<() => boolean>(() => false);
  useFocusLossOwner(root, () => ownsLoss.current());

  useEffect(() => {
    const region = root.current;
    if (region === null) return;
    const page = region.ownerDocument;
    let held: HTMLElement | null = null;
    let heard: MutationRecord[] = [];
    let pointerMoved = false;
    let stopPresses: (() => void) | undefined;
    let waiting: number | undefined;
    let given: { readonly from: HTMLElement; readonly to: HTMLElement } | null = null;
    let stopLayerWatch: (() => void) | undefined;

    const notePress = (event: PointerEvent) => {
      given = null;
      const onHeld = held !== null && event.target instanceof Node && held.contains(event.target);
      pointerMoved = !onHeld;
    };
    const readPress = (from: Element | null) => {
      if (page.activeElement === from) pointerMoved = false;
    };
    const noteKey = () => {
      given = null;
      pointerMoved = false;
    };
    const hear = (records: readonly MutationRecord[]) => {
      for (const record of records) heard.push(record);
    };
    const observer = new MutationObserver((records) => {
      hear(records);
      check();
    });
    const hold = (element: HTMLElement) => {
      if (held === null) {
        observer.observe(region, LOSSES);
        stopPresses = hearPresses(page, notePress, readPress);
        page.addEventListener("keydown", noteKey, true);
      }
      held = element;
      pointerMoved = false;
    };
    const forget = () => {
      held = null;
      heard = [];
      pointerMoved = false;
      window.clearTimeout(waiting);
      waiting = undefined;
      given = null;
      observer.disconnect();
      stopPresses?.();
      stopPresses = undefined;
      page.removeEventListener("keydown", noteKey, true);
    };
    const leftRegion = (lost: HTMLElement): boolean => {
      const active = page.activeElement;
      if (focusOnDocument() || active === null || active === lost || region.contains(active)) {
        return false;
      }
      forget();
      const layer = outermostLayer(active);
      if (layer !== null && !layer.contains(region)) {
        stopLayerWatch = watchLayer(region, lost, layer, latestFallbacks);
      }
      return true;
    };
    const isLost = (lost: HTMLElement): boolean => {
      const onBody = focusOnDocument();
      if (!onBody && page.activeElement !== lost) {
        return false;
      }
      if (onBody && pointerMoved) {
        forget();
        return false;
      }
      if (canHoldFocus(lost) && region.contains(lost)) {
        if (onBody) forget();
        return false;
      }
      return true;
    };
    const giveBack = () => {
      if (given === null) return;
      const { from, to } = given;
      if (!region.contains(from)) {
        given = null;
        return;
      }
      if (!canHoldFocus(from) || page.activeElement !== to) return;
      given = null;
      from.focus();
    };
    const check = () => {
      if (held === null) return;
      hear(observer.takeRecords());
      giveBack();
      const lost = held;
      if (leftRegion(lost)) return;
      if (!isLost(lost)) {
        heard = [];
        return;
      }
      waiting ??= window.setTimeout(move, 0);
    };
    const move = () => {
      waiting = undefined;
      const lost = held;
      if (lost === null || leftRegion(lost)) return;
      hear(observer.takeRecords());
      const change = heard;
      heard = [];
      if (!isLost(lost)) return;
      const loss: FocusLoss = {
        added: addedBy(change),
        lost,
        place: placeOf(lost, change),
        root: region,
      };
      const disabled =
        lost.isConnected && lost.matches(":disabled") && lost.closest(OUT_OF_REACH) === null;
      const next = firstHolder(latestFallbacks.current, loss);
      if (next === null) {
        forget();
        return;
      }
      given = disabled ? { from: lost, to: next } : null;
      next.focus();
      if (!region.contains(page.activeElement)) forget();
    };
    const noteFocus = (event: FocusEvent) => {
      if (!(event.target instanceof HTMLElement)) return;
      stopLayerWatch?.();
      stopLayerWatch = undefined;
      if (given !== null && event.target !== given.to) given = null;
      hold(event.target);
    };
    const noteLeave = (event: FocusEvent) => {
      const next = event.relatedTarget;
      if (next instanceof Node && region.contains(next)) return;
      queueMicrotask(check);
    };
    ownsLoss.current = () => {
      const lost = held;
      if (lost === null || lost.isConnected) return false;
      // The shared hand-off can ask before the keeper's own observer has heard the change.
      check();
      if (waiting === undefined || held !== lost) return false;
      const loss: FocusLoss = {
        added: addedBy(heard),
        lost,
        place: placeOf(lost, heard),
        root: region,
      };
      return firstHolder(latestFallbacks.current, loss) !== null;
    };

    const active = page.activeElement;
    if (active instanceof HTMLElement && region.contains(active)) hold(active);
    region.addEventListener("focusin", noteFocus);
    region.addEventListener("focusout", noteLeave);
    return () => {
      region.removeEventListener("focusin", noteFocus);
      region.removeEventListener("focusout", noteLeave);
      forget();
      ownsLoss.current = () => false;
      stopLayerWatch?.();
    };
  }, [root]);
}
