import { REQUEST_DEADLINE_MS } from "../api/client";
import { afterComponents } from "../components/after-components";
import { dialogOpenersOf } from "./dialog-openers";
import { HELD, heldControl, isHeld, ROW_CONTROL, rendered } from "./focusable";
import { watchHeldControl } from "./held-control";
import { MODIFIER_KEYS } from "./modifier-keys";
import {
  barSelections,
  markedListAround,
  PRESS_REGION,
  rowsAround,
  SELECTION_BAR,
} from "./press-regions";
import { isPress, nativePressTarget } from "./press-target";
import {
  type ArmedPress,
  armed,
  type Keepers,
  leftPress,
  ownsElement,
  setArmed,
} from "./reader-press";
import { watchPageScroll } from "./readers-place";
import { SEND_DEADLINE_MS } from "./send-deadline";
import { readSight, sightOfFocused } from "./watched-sight";

export const ACTION_BOUND_MS = SEND_DEADLINE_MS + REQUEST_DEADLINE_MS;

export let pressedPath = "";

function keepThroughRedraw(onSettled: () => void) {
  let target: HTMLElement | null = null;
  let settleRedraw: (() => void) | null = null;
  const stop = () => {
    settleRedraw?.();
    settleRedraw = null;
    target = null;
  };
  return {
    get target() {
      return target;
    },
    keep(landing: HTMLElement) {
      stop();
      target = landing;
    },
    stop,
    read(writeOut: boolean) {
      if (target === null) return;
      if (writeOut && heldControl(target) !== null) {
        settleRedraw?.();
        settleRedraw = null;
      } else {
        settleRedraw ??= afterComponents(() => {
          stop();
          onSettled();
        });
      }
    },
    focusMoved(to: Element) {
      if (target === null || target === to) return false;
      stop();
      return true;
    },
  };
}

export function armPress(
  control: Element,
  {
    keepers: handedOver,
    root,
    rows,
  }: {
    keepers?: Keepers;
    root?: Element;
    rows?: () => readonly Element[];
  }
): ArmedPress {
  const heldBefore = handedOver === undefined && isHeld(control);
  const madeIn = control.closest(PRESS_REGION) ?? control.closest("main");
  const placesAtArm = new WeakSet<Element>();
  for (const from of [control, ...dialogOpenersOf(control)]) {
    for (let place = from.parentElement; place !== null; place = place.parentElement) {
      placesAtArm.add(place);
    }
  }
  const roots = new Map<Element, (() => readonly Element[]) | undefined>();
  const heldAtArm = new Set<Element>();
  let markedList: Element | null = null;
  let namedRows: readonly Element[] = [];
  let markedRows: () => readonly Element[] = () => [];
  const heldInList = new Set<Element>();
  const addRoot = (added: Element, rowsOfBar?: () => readonly Element[]) => {
    if (roots.has(added)) return;
    let covered = false;
    for (const each of roots.keys()) covered ||= each.contains(added);
    roots.set(added, rowsOfBar);
    if (!covered) for (const held of added.querySelectorAll(HELD)) heldAtArm.add(held);
    if (markedList !== null || !added.matches(SELECTION_BAR)) return;
    markedRows = barSelections.get(added) ?? markedRows;
    markedList = markedListAround(added, markedRows());
    namedRows = rowsOfBar?.() ?? [];
    for (const list of [markedList, ...namedRows]) {
      for (const held of list?.querySelectorAll(HELD) ?? []) heldInList.add(held);
    }
  };
  if (root !== undefined) addRoot(root, rows);
  const holds = (pressed: Element) => {
    if (!heldBefore && heldControl(control)?.contains(pressed) === true) return true;
    const held = heldControl(pressed);
    if (held === null) return false;
    if (!heldAtArm.has(held)) {
      for (const each of roots.keys()) {
        if (each.contains(held)) return true;
      }
    }
    if (heldInList.has(held)) return false;
    const marked = markedRows();
    return (
      (markedList?.contains(held) === true &&
        rowsAround(held).some((row) => marked.includes(row))) ||
      namedRows.some((row) => row.contains(held) && marked.includes(row))
    );
  };
  let ending: (() => void) | null = null;
  let late = false;
  let answerBegun = false;
  let pastBound = false;
  let tabbing = false;
  let pointed: Element | null = null;
  let frame = 0;
  let over = false;
  let watching = false;
  const keepers: Keepers = handedOver ?? {
    answers: new Set(),
    changed: () => undefined,
    writes: new Set(),
    wrote: () => undefined,
  };
  const held = watchHeldControl(control);
  const redraw = keepThroughRedraw(() => {
    if (writeOut()) changed();
    else end();
  });
  let changed = () => read();
  const watcher = new MutationObserver(() => {
    held.read();
    changed();
  });
  const writeOut = () =>
    keepers.writes.size > 0 ||
    keepers.answers.size > 0 ||
    (!late && !answerBegun && !heldBefore && isHeld(control));
  const read = () => {
    if (keepers.answers.size > 0) answerBegun = true;
    const writing = writeOut();
    redraw.read(writing);
    if (!held.active && (answerBegun || late || heldBefore)) {
      watcher.disconnect();
      watching = false;
    } else if (!watching) {
      watching = true;
      watcher.observe(document.body, {
        attributeFilter: ["aria-disabled", "disabled"],
        childList: true,
        subtree: true,
      });
    }
    if (writing || redraw.target !== null) {
      ending?.();
      ending = null;
      return;
    }
    ending ??= afterComponents(() => {
      ending = held.finish(end);
    });
  };
  const look = () => {
    frame = 0;
    const watched = press.sight;
    if (over || watched === null || !watched.element.isConnected || !rendered(watched.element)) {
      return;
    }
    held.readSight(watched);
    frame = window.requestAnimationFrame(look);
  };
  const noteFocused = (element: Element) => {
    press.note = { element, region: element.closest(PRESS_REGION) };
    if (!(element instanceof HTMLElement) || press.sight?.element === element) return;
    press.sight = sightOfFocused(element);
    if (frame === 0) frame = window.requestAnimationFrame(look);
  };
  const settleTab = (landing: Element | null) => {
    if (!tabbing) return;
    tabbing = false;
    if (landing === null || madeIn?.contains(landing) !== true) end();
  };
  const takeFocusFrom = (from: EventTarget | null) => {
    if (press.takenFrom !== null || !(from instanceof Element)) return;
    if (from !== document.body && from.isConnected) press.takenFrom = from;
  };
  const blankInBar = (pressed: Element): boolean => {
    if (!writeOut() || pastBound) return false;
    for (const each of roots.keys()) {
      if (each.matches(SELECTION_BAR) && each.contains(pressed)) {
        const hit = pressed.closest(ROW_CONTROL);
        return hit === null || !each.contains(hit);
      }
    }
    return false;
  };
  const onPointer = (event: PointerEvent) => {
    const target = event.target instanceof Element ? nativePressTarget(event.target) : null;
    if (target === null || !(control.contains(target) || holds(target) || blankInBar(target))) {
      end();
    } else if (control.contains(target) || blankInBar(target)) {
      pointed = null;
    } else {
      pointed = target;
      takeFocusFrom(document.activeElement);
    }
  };
  const onKey = (event: KeyboardEvent) => {
    pointed = null;
    if (!isPress(event) || MODIFIER_KEYS[event.key] === true) return;
    const { key, target } = event;
    if (key === "Tab") {
      if (madeIn !== null && writeOut()) tabbing = true;
      else end();
    } else if (!control.contains(target) && !holds(target)) {
      end();
    }
  };
  const onKeyUp = (event: KeyboardEvent) => {
    if (event.key === "Tab") settleTab(document.activeElement);
  };
  const onFocus = (event: globalThis.FocusEvent) => {
    const { relatedTarget, target } = event;
    if (!(target instanceof Element)) return;
    settleTab(target);
    if (armed !== press) return;
    if (redraw.focusMoved(target)) changed();
    noteFocused(target);
    held.read();
    const pressed = pointed;
    pointed = null;
    if (pressed !== null && target.contains(pressed)) return;
    if (
      relatedTarget instanceof Element &&
      relatedTarget.isConnected &&
      !relatedTarget.matches(":disabled") &&
      !leftPress(press) &&
      ownsElement(press, relatedTarget) &&
      !ownsElement(press, target) &&
      !holds(target)
    ) {
      press.left = target;
    }
    if (!control.contains(target) && holds(target)) takeFocusFrom(relatedTarget);
    else press.takenFrom = null;
  };
  const end = () => {
    if (over) return;
    over = true;
    redraw.stop();
    changed = () => undefined;
    watcher.disconnect();
    window.clearTimeout(deadline);
    window.clearTimeout(bound);
    ending?.();
    window.cancelAnimationFrame(frame);
    stopReadingPageScroll();
    document.removeEventListener("pointerdown", onPointer, true);
    document.removeEventListener("keydown", onKey, true);
    document.removeEventListener("keyup", onKeyUp, true);
    document.removeEventListener("focusin", onFocus, true);
    held.stop();
    if (armed === press) setArmed(null);
  };
  let followed: Element | null = null;
  const press: ArmedPress = {
    addRoot,
    blankInBar,
    control,
    end,
    follow: (landing) => {
      if (over) return;
      followed = landing;
      held.follow(landing);
    },
    get followed() {
      return followed;
    },
    hold: () => {
      if (over) return () => undefined;
      const hold = {};
      keepers.answers.add(hold);
      changed();
      return () => {
        if (keepers.answers.delete(hold)) keepers.changed();
      };
    },
    beginWrite: () => {
      if (over || pastBound) return () => undefined;
      const write = {};
      keepers.writes.add(write);
      changed();
      return () => {
        if (!keepers.writes.delete(write)) return;
        keepers.wrote();
        keepers.changed();
      };
    },
    keepers,
    keepRedraw: (target) => {
      if ((late && keepers.writes.size === 0) || pastBound) return;
      redraw.keep(target);
      changed();
    },
    get redraw() {
      return redraw.target;
    },
    renewEnd: () => {
      if (over || pastBound || ending === null) return;
      ending();
      ending = null;
      changed();
    },
    resolveHeldLoss: held.resolve,
    holds,
    left: null,
    note: null,
    placesAtArm,
    regionAtArm: madeIn,
    roots,
    sight: null,
    takenFrom: null,
    watchControl: () => {
      if (held.active || pastBound) return;
      held.start();
      changed();
    },
    wrote: () => {
      if (over || pastBound) return;
      window.clearTimeout(bound);
      bound = window.setTimeout(atBound, ACTION_BOUND_MS);
    },
    yieldsTo: null,
  };
  keepers.changed = () => changed();
  keepers.wrote = press.wrote;
  const deadline = window.setTimeout(() => {
    late = true;
    if (keepers.writes.size === 0) redraw.stop();
    changed();
  }, SEND_DEADLINE_MS);
  const atBound = () => {
    if (over) return;
    if (keepers.writes.size > 0) return;
    pastBound = true;
    changed = () => undefined;
    watcher.disconnect();
    ending?.();
    ending = afterComponents(end);
  };
  let bound = window.setTimeout(atBound, ACTION_BOUND_MS);
  const stopReadingPageScroll = watchPageScroll((scroller) => {
    const watched = press.sight;
    if (
      over ||
      watched === null ||
      (scroller !== null && !watched.boxes.includes(scroller)) ||
      !watched.element.isConnected ||
      !rendered(watched.element) ||
      watched.element.matches(":disabled")
    ) {
      return;
    }
    readSight(watched);
  });
  document.addEventListener("pointerdown", onPointer, true);
  document.addEventListener("keydown", onKey, true);
  document.addEventListener("keyup", onKeyUp, true);
  document.addEventListener("focusin", onFocus, true);
  pressedPath = window.location.pathname;
  const focused = document.activeElement;
  if (focused !== null && focused !== document.body) noteFocused(focused);
  read();
  return press;
}
