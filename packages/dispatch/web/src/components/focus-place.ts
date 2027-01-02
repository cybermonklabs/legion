import { type FocusEvent, useLayoutEffect, useRef } from "react";

import {
  placeIn,
  placeLeft,
  type RegionPlace,
  regionPlaceOf,
  type Spot,
  spotsOf,
  walkBack,
  walkBackInRegion,
} from "../lib/control-place";
import { focusableIn, focusOwnStop, present } from "../lib/focusable";
import { landFirstInSight } from "../lib/land-in-sight";
import { DIALOG, PRESS_REGION } from "../lib/press-regions";
import { armed, causedByReader, lostInSight } from "../lib/reader-press";
import { takesText } from "../lib/takes-text";

interface Place {
  readonly around: RegionPlace | null;
  readonly container: Element;
  readonly element: Element;
  index: number;
  readonly portal: Element | null;
  spots: readonly Spot[];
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
    if (!lostInSight(held.element) || releases?.(held.container) === true) {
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
    let target =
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
    if (target !== null && armed === press) press.keepRedraw(target);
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
