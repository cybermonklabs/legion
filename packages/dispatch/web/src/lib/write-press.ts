import { type ArmedPress, armed, leftPress } from "./reader-press";

export const pressOfHandle = Symbol("press of a write");

interface PressHandle {
  [pressOfHandle]: WeakRef<ArmedPress>;
  landing?: { region: WeakRef<HTMLElement>; target: WeakRef<HTMLElement> };
  placingIn?: HTMLElement;
}

export const handleOfPress = new WeakMap<ArmedPress, PressHandle>();

export type WritePress = PressHandle | null;

function pressOf(handle: WritePress): ArmedPress | null {
  return handle?.[pressOfHandle].deref() ?? null;
}

export function focusOnHeldControlLanding(press: WritePress, surface: Element): boolean {
  const focused = document.activeElement;
  if (focused === null || focused === document.body || !focused.isConnected) return false;
  if (press?.placingIn?.contains(surface) === true) return true;
  const landing = press?.landing;
  return landing?.target.deref() === focused && landing?.region.deref()?.contains(surface) === true;
}

export function pressOfWrite(): WritePress {
  if (armed === null) return null;
  let handle = handleOfPress.get(armed);
  if (handle === undefined) {
    handle = { [pressOfHandle]: new WeakRef(armed) };
    handleOfPress.set(armed, handle);
  }
  return handle;
}

export function holdHandOff(press?: WritePress): () => void {
  const held = press === undefined ? armed : pressOf(press);
  return held === null ? () => undefined : held.hold();
}

export function actionWriteBegins(press: WritePress): void {
  pressOf(press)?.wrote();
}

export function pressWriteOut(press: WritePress): () => void {
  return pressOf(press)?.beginWrite() ?? (() => undefined);
}

export function pressLive(press: WritePress): boolean {
  const held = pressOf(press);
  return held !== null && held === armed && !leftPress(held);
}

export function keepFocusThroughRedraw(press: WritePress, target: HTMLElement): void {
  if (armed !== null && pressOf(press) === armed) armed.keepRedraw(target);
}
