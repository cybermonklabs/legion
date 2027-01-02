import { focusLost } from "./focus-loss";
import { PRESS_REGION, rowMarkAt, rowsAround } from "./press-regions";
import type { Sight } from "./watched-sight";

export interface Keepers {
  readonly answers: Set<object>;
  readonly writes: Set<object>;
  changed: () => void;
  wrote: () => void;
}

export type HeldControlLoss = "unhandled" | "handled" | "pending" | "yielded";

export interface ArmedPress {
  readonly addRoot: (root: Element, rows?: () => readonly Element[]) => void;
  readonly blankInBar: (pressed: Element) => boolean;
  readonly control: Element;
  readonly end: () => void;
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
  readonly wrote: () => void;
  readonly watchControl: () => void;
  yieldsTo: (() => boolean) | null;
}

export let armed: ArmedPress | null = null;

export function setArmed(press: ArmedPress | null): void {
  armed = press;
}

export function pressArmed(): boolean {
  return armed !== null;
}

export function endPressOnLeaving(): void {
  armed?.end();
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

export function ownsElement(press: ArmedPress, element: Element): boolean {
  return (
    press.redraw === element ||
    press.followed === element ||
    pressPlaces(element).some((place) => madeInPlace(press, place))
  );
}

export function leftPress(press: ArmedPress): boolean {
  return press.left !== null && !ownsElement(press, press.left);
}

export function causedByReader(element: Element): boolean {
  const press = armed;
  return press !== null && !leftPress(press) && ownsElement(press, element);
}

export function pressMadeIn(place: Element): boolean {
  const press = armed;
  return press !== null && !leftPress(press) && madeInPlace(press, place);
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
  return armed?.control.isConnected === true && rowMarkAt(armed.control) !== null;
}

export function yieldMarkPressTo(landingOwed: () => boolean): void {
  if (armed !== null && pressOnRowMark()) armed.yieldsTo = landingOwed;
}

export function outOfSight(element: Element): boolean {
  const watched = armed?.sight ?? null;
  return watched?.element === element && !watched.seen;
}

export function lostInSight(element: Element): boolean {
  return !element.isConnected && focusLost() && !outOfSight(element);
}

export function focusedOutOfSight(): boolean {
  const watched = armed?.sight ?? null;
  return watched !== null && !watched.seen;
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

export function resolveHeldControlLoss(control: Element): HeldControlLoss {
  return armed?.resolveHeldLoss(control) ?? "unhandled";
}
