import { isPopupStop } from "@legion/design/ui";
import { ROW_SELECTOR } from "../components/row-marker";
import { FOCUSABLE, focusableIn, focusOwnStop, ownStopOf, present, rendered } from "./focusable";
import { landFirstInSight } from "./land-in-sight";
import { DIALOG, PRESS_REGION, SELECTION_BAR, SIDE_LANDMARK } from "./press-regions";
import { takesText } from "./takes-text";

export interface Spot {
  readonly next: Node | null;
  readonly node: Node;
  readonly parent: Node;
  readonly previous: Node | null;
}

export interface RegionPlace {
  index: number;
  readonly region: HTMLElement;
  spots: readonly Spot[];
}

export function placeIn(container: Element, element: Element): { index: number; counted: boolean } {
  let index = 0;
  for (const control of container.querySelectorAll(FOCUSABLE)) {
    if (control.closest("[hidden]") !== null) continue;
    if (control === element) return { counted: true, index };
    if (!(control.compareDocumentPosition(element) & Node.DOCUMENT_POSITION_FOLLOWING)) break;
    index += 1;
  }
  return { counted: false, index };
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

function besideNode(node: Node, side: "nextSibling" | "previousSibling"): Node | null {
  let beside = node[side];
  while (beside instanceof Element && isPopupStop(beside)) beside = beside[side];
  return beside;
}

export function spotsOf(element: Element, within: Element): Spot[] {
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

export function placeLeft(
  lost: { readonly element: Element; readonly index: number; readonly spots: readonly Spot[] },
  within: Element,
  controls: readonly Element[]
): number {
  if (lost.element.isConnected) return countBefore(controls, lost.element);
  const spot = lost.spots.find((each) => goneFrom(each, within));
  return spot === undefined ? lost.index : placeOfRemoval(controls, spot);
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

export function walkBack(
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

function drawnIn(region: Element): HTMLElement[] {
  const boundary = region.matches(SELECTION_BAR) ? PRESS_REGION : DIALOG;
  return focusableIn(region).filter(
    (control) => (control.closest(boundary) ?? region) === region && rendered(control)
  );
}

export function regionPlaceOf(region: HTMLElement | null, element: Element): RegionPlace | null {
  if (region === null || region.matches("html, body") || !region.contains(element)) return null;
  return { index: placeIn(region, element).index, region, spots: spotsOf(element, region) };
}

export function walkBackInRegion(element: Element, around: RegionPlace): HTMLElement | null {
  const { region, spots } = around;
  if (!present(region)) return null;
  const drawn = drawnIn(region);
  const back = walkBack(drawn, placeLeft({ ...around, element }, region, drawn), spots, region);
  const landed = landFirstInSight(back);
  if (landed !== null) return landed;
  focusOwnStop(region);
  return document.activeElement === region ? region : null;
}

export function returnFromPlaceOf(opener: HTMLElement): (within?: Element | null) => boolean {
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
  return (within = null) => {
    const place = places.find(
      ({ region }) => present(region) && (within === null || within.contains(region))
    );
    return place !== undefined && walkBackInRegion(opener, place) !== null;
  };
}
