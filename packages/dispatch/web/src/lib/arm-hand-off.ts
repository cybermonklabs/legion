import type { SyntheticEvent } from "react";
import { inputMethodKey } from "../hooks/inputMethodKey";
import { armPress, pressedPath } from "./arm-press";
import { rowMarkAt } from "./press-regions";
import { isPress, nativePressTarget, pressedControl } from "./press-target";
import { armed, leftPress, pressMadeIn, setArmed } from "./reader-press";
import { takesText } from "./takes-text";
import { handleOfPress, pressOfHandle } from "./write-press";

export function armHandOff(
  pressed: Element,
  root?: Element,
  rows?: () => readonly Element[]
): void {
  const target = nativePressTarget(pressed);
  const control = pressedControl(target);
  const before = armed;
  if (
    before !== null &&
    (before.control === control || before.holds(target) || before.blankInBar(target))
  ) {
    if (root !== undefined) before.addRoot(root, rows);
    if (before.control === control) before.renewEnd();
    return;
  }
  before?.end();
  setArmed(armPress(control, { root, rows }));
}

export function armHeldControl(control: Element, fromDialog?: HTMLElement): void {
  if (fromDialog === undefined) {
    armHandOff(control);
  } else {
    const from = armed;
    if (from === null || !(from.regionAtArm === fromDialog || pressMadeIn(fromDialog))) return;
    from.end();
    const press = armPress(control, { keepers: from.keepers });
    setArmed(press);
    const handle = handleOfPress.get(from);
    if (handle !== undefined) {
      handle[pressOfHandle] = new WeakRef(press);
      handleOfPress.set(press, handle);
    }
  }
  if (armed?.control === control) armed.watchControl();
}

export function armAcceptedHandOff(
  control: Element,
  root?: Element,
  rows?: () => readonly Element[]
): void {
  const left = armed;
  if (
    left !== null &&
    left.control === pressedControl(nativePressTarget(control)) &&
    leftPress(left)
  ) {
    left.end();
    const press = armPress(left.control, {});
    setArmed(press);
    for (const [surrounding, rowsOf] of left.roots) {
      if (surrounding.contains(left.control)) press.addRoot(surrounding, rowsOf);
    }
  }
  armHandOff(control, root, rows);
}

export function armAcceptedPress(control: Element): void {
  armAcceptedHandOff(control);
  if (armed?.control === control) armed.watchControl();
}

export function armPickFrom(trigger: Element): void {
  if (armed === null) armHeldControl(trigger);
  else armed.addRoot(trigger);
}

export function armAtRowMarks(accepts: (mark: Element) => boolean): () => void {
  const armOnMark = (event: Event) => {
    const mark = event.target instanceof Element ? rowMarkAt(event.target) : null;
    if (mark !== null && accepts(mark)) armHandOff(mark);
  };
  document.addEventListener("click", armOnMark, true);
  document.addEventListener("change", armOnMark, true);
  return () => {
    document.removeEventListener("click", armOnMark, true);
    document.removeEventListener("change", armOnMark, true);
  };
}

export function armOnPress(event: SyntheticEvent, rows?: () => readonly Element[]): void {
  const pressed = event.nativeEvent;
  if (pressed instanceof KeyboardEvent) {
    const { key, target } = pressed;
    if (!(target instanceof Element) || inputMethodKey(pressed)) return;
    if (key === "Enter" || (key === " " && !takesText(target))) {
      armHandOff(target, event.currentTarget, rows);
    }
    return;
  }
  if (isPress(pressed)) armHandOff(pressed.target, event.currentTarget, rows);
}

export const ARM_ON_PRESS = {
  onChangeCapture: armOnPress,
  onClickCapture: armOnPress,
  onKeyDownCapture: armOnPress,
} as const;

const HOLDING_KEYS: readonly string[] = ["Enter", " "];
const pressedOn = new Map<string, EventTarget | null>();

const placeOf = ({ code, key }: KeyboardEvent): string => code || key;

export function keepRepeatsAway(event: KeyboardEvent): void {
  pressedOn.set(placeOf(event), event.target);
}

if (typeof window !== "undefined") {
  window.addEventListener("popstate", () => {
    if (window.location.pathname !== pressedPath) armed?.end();
  });
  window.addEventListener(
    "keydown",
    (event) => {
      const { target } = event;
      const place = placeOf(event);
      const holds = HOLDING_KEYS.includes(event.key);
      if (!event.repeat) {
        if (holds) pressedOn.set(place, target);
        else pressedOn.delete(place);
      } else if (
        (holds || pressedOn.has(place)) &&
        pressedOn.get(place) !== target &&
        !inputMethodKey(event)
      ) {
        event.preventDefault();
        event.stopPropagation();
      }
    },
    true
  );
  window.addEventListener("keyup", (event) => pressedOn.delete(placeOf(event)), true);
}
