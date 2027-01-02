import { inputMethodKey } from "../hooks/inputMethodKey";
import { ROW_CONTROL } from "./focusable";
import { commitsOnBlur, takesText } from "./takes-text";

const NATIVE_INTERACTIVE = [
  "a[href]",
  "audio[controls]",
  "button",
  "details",
  "embed",
  "iframe",
  "img[usemap]",
  'input:not([type="hidden"])',
  "label",
  "select",
  "textarea",
  "video[controls]",
].join(", ");

export function nativePressTarget(target: Element): Element {
  const nearest = target.closest(NATIVE_INTERACTIVE);
  return nearest instanceof HTMLLabelElement ? (nearest.control ?? target) : target;
}

export function pressedControl(target: Element): Element {
  return target.matches(ROW_CONTROL) ? target : (target.closest(ROW_CONTROL) ?? target);
}

export function isPress(event: Event): event is Event & { readonly target: Element } {
  const { target } = event;
  if (!(target instanceof Element)) return false;
  if (target.matches('input[type="checkbox"][aria-hidden="true"]')) return false;
  if (event.type === "change" || event.type === "input") return !commitsOnBlur(target);
  if (!(event instanceof KeyboardEvent)) return true;
  if (inputMethodKey(event)) return false;
  if (!takesText(target)) return true;
  const { key } = event;
  return (
    key === "Escape" ||
    key === "Tab" ||
    (key === "Enter" && target instanceof HTMLInputElement) ||
    ((event.ctrlKey || event.metaKey || event.altKey) && !typesCharacter(event))
  );
}

function typesCharacter(event: KeyboardEvent): boolean {
  return (
    event.getModifierState("AltGraph") ||
    (event.altKey && !event.ctrlKey && !event.metaKey && event.key.length === 1)
  );
}
