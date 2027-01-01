import { hearPresses } from "@legion/design/ui";
import { type RefObject, useEffect, useLayoutEffect, useRef } from "react";

import { removalOf, useFocusLossOwner } from "../../components/focus-place";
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
  const place = removalOf(lost, records)?.target;
  return place instanceof HTMLElement && place.isConnected ? place : null;
}

function firstHolder(fallbacks: readonly FocusFallback[], loss: FocusLoss): HTMLElement | null {
  for (const fallback of fallbacks) {
    const next = fallback(loss);
    if (canHoldFocus(next)) return next;
  }
  return null;
}

interface LayerWatch {
  readonly ownsLoss: () => boolean;
  readonly stop: () => void;
}

function watchLayer(
  region: HTMLElement,
  opener: HTMLElement,
  layer: Element,
  fallbacks: RefObject<readonly FocusFallback[]>
): LayerWatch {
  const page = region.ownerDocument;
  const around: HTMLElement[] = [];
  for (let element = opener.parentElement; element !== null; element = element.parentElement) {
    around.push(element);
    if (element === region) break;
  }
  const app = region.closest("body > *");
  let pressedOntoPage = false;
  let read: number | undefined;
  let watching = true;

  const holderAfterOpener = () => {
    if (pressedOntoPage || canHoldFocus(opener)) return null;
    const place = around.find((element) => element.isConnected) ?? null;
    return firstHolder(fallbacks.current, { added: [], lost: opener, place, root: region });
  };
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
    watching = false;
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
    if (focusOnDocument() || layer.contains(active)) holderAfterOpener()?.focus();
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
  return { ownsLoss: () => watching && holderAfterOpener() !== null, stop };
}

/** `handsOnItsOwn` selects a box in the region that hands on the focus of its own presses: what
 *  another session takes away there leaves the focus on the page's body. */
export function useFocusKeeper(
  root: RefObject<HTMLElement | null>,
  fallbacks: readonly FocusFallback[],
  handsOnItsOwn?: string
): void {
  const latestFallbacks = useRef(fallbacks);
  useLayoutEffect(() => {
    latestFallbacks.current = fallbacks;
  });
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
    let layerWatch: LayerWatch | undefined;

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
        layerWatch = watchLayer(region, lost, layer, latestFallbacks);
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
    const lossOf = (lost: HTMLElement, change: readonly MutationRecord[]): FocusLoss => ({
      added: addedBy(change),
      lost,
      place: placeOf(lost, change),
      root: region,
    });
    const holderAfter = (loss: FocusLoss) =>
      handsOnItsOwn !== undefined && loss.place?.closest(handsOnItsOwn)
        ? null
        : firstHolder(latestFallbacks.current, loss);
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
      const loss = lossOf(lost, change);
      const disabled =
        lost.isConnected && lost.matches(":disabled") && lost.closest(OUT_OF_REACH) === null;
      const next = holderAfter(loss);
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
      layerWatch?.stop();
      layerWatch = undefined;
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
      if (lost === null) return layerWatch?.ownsLoss() === true;
      if (lost.isConnected) return false;
      check();
      if (waiting === undefined || held !== lost) return false;
      return holderAfter(lossOf(lost, heard)) !== null;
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
      layerWatch?.stop();
    };
  }, [handsOnItsOwn, root]);
}
