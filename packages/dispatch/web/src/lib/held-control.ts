import { afterComponents } from "../components/after-components";
import { type RegionPlace, regionPlaceOf, walkBackInRegion } from "./control-place";
import { type FocusLossReader, focusLossOwnerOf } from "./focus-loss";
import { isHeld } from "./focusable";
import { PRESS_REGION, SELECTION_BAR, SIDE_LANDMARK } from "./press-regions";
import { armed, causedByReader, type HeldControlLoss, outOfSight } from "./reader-press";
import { focusOnDocument } from "./roving";
import { readSight, type Sight } from "./watched-sight";
import { handleOfPress } from "./write-press";

function handOffHeldControl(control: Element, place: RegionPlace): boolean {
  if (!control.isConnected && place.region.matches(SELECTION_BAR)) return false;
  const press = armed;
  if (
    press !== null &&
    focusOnDocument() &&
    causedByReader(control) &&
    !outOfSight(control) &&
    press.yieldsTo?.() !== true
  ) {
    const handle = handleOfPress.get(press);
    if (handle !== undefined) handle.placingIn = place.region;
    let landing: HTMLElement | null;
    try {
      landing = walkBackInRegion(control, place);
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

export function watchHeldControl(pressed: Element) {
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
    } else if (outOfSight(control)) {
      resolved.result = "yielded";
    } else {
      resolved.result = handOffHeldControl(control, lostPlace) ? "handled" : "unhandled";
    }
    return resolved.result;
  };

  const read = () => {
    if (!active) return false;
    if (document.activeElement === control && control.isConnected) {
      if (control.matches(":disabled")) return place !== null || loss?.result === "pending";
      const region =
        control.closest<HTMLElement>(PRESS_REGION) ??
        control.closest("main") ??
        control.closest<HTMLElement>(SIDE_LANDMARK);
      place = regionPlaceOf(region, control);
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
