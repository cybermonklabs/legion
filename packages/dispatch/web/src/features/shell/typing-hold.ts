import { armsListTabExit } from "@legion/proof-editor/list-tab-exit";

import { inputMethodKey } from "../../hooks/inputMethodKey";
import { appKeymap, MODIFIER_KEYS, takesText } from "./keymap";

export const DOCUMENT_PLACE = "data-document-place";

const EDITOR = ".ProseMirror";
const LINK_BOX = ".proof-link-box";
const CONTROL = "a, button, input, label, select, summary, textarea";
const TAKES_FOCUS = `${CONTROL}, [contenteditable], [tabindex]`;
const TAB_IS_TYPING = "li, td, th";
const LISTED_LINE = /^[ \t>]*(?:[-+*]|\d{1,9}[.)])(?:[ \t]|$)/;

const MOVES_OR_DELETES = /^(?:Arrow\w+|Backspace|Delete|Enter| )$/;
const THE_EDITORS_KEYS = /^(?:[abeikxyz/[\]]|Shift\+[bz])$/;

interface Page {
  readonly address: string;
  readonly entry: number | undefined;
}

type Phase = "typing" | "sent" | "Escape" | "Tab" | "lost" | "lost, Tab leaves";

interface Typing {
  readonly field: Element;
  readonly text: Element;
  readonly place: HTMLElement | undefined;
  phase: Phase;
  tabIsTyping: boolean;
}

let typing: Typing | undefined;
let lastPlace: HTMLElement | undefined;
let pressing = false;
const pages = new WeakMap<Element, Page>();

function pageNow(): Page {
  const { history, location } = window;
  return { address: location.pathname + location.search, entry: history.state?.idx ?? undefined };
}

function wentElsewhere(text: Element): boolean {
  const then = pages.get(text);
  const now = pageNow();
  return then !== undefined && now.address !== then.address && now.entry !== then.entry;
}

function tabIsTypingAt(field: Element): boolean {
  if (field instanceof HTMLTextAreaElement) {
    const { selectionStart: at, value } = field;
    const [before = ""] = value.slice(0, at).split("\n").slice(-1);
    const [after = ""] = value.slice(at).split("\n", 1);
    return LISTED_LINE.test(before + after);
  }
  const selection = document.getSelection();
  if (selection === null || !field.contains(selection.anchorNode)) return false;
  for (const node of [selection.anchorNode, selection.focusNode]) {
    const at = node instanceof Element ? node : node?.parentElement;
    const item = at?.closest(TAB_IS_TYPING);
    if (item != null && field.contains(item)) return true;
  }
  if (selection.isCollapsed) return false;
  const range = selection.getRangeAt(0);
  return Array.from(field.querySelectorAll("li")).some((item) => range.intersectsNode(item));
}

function typingAt(field: Element | null): Typing | undefined {
  if (field === null || !takesText(field)) return undefined;
  const box = field.closest(LINK_BOX);
  const text = box ?? field.closest(EDITOR);
  if (text === null) return undefined;
  const place =
    box === null ? (text.closest<HTMLElement>(`[${DOCUMENT_PLACE}]`) ?? undefined) : lastPlace;
  if (box === null && place === undefined) return undefined;
  lastPlace = place;
  if (!pages.has(text)) pages.set(text, pageNow());
  return {
    field,
    phase: "typing",
    place,
    tabIsTyping: tabIsTypingAt(field),
    text,
  };
}

function stands({ field }: Typing): boolean {
  return field.isConnected && takesText(field);
}

function holdsCursor(at: Typing): boolean {
  return document.activeElement === at.field && stands(at);
}

function isLost({ phase }: Typing): boolean {
  return phase === "lost" || phase === "lost, Tab leaves";
}

function leftByThePerson(at: Typing): boolean {
  return (
    at.phase === "Escape" ||
    (at.phase === "Tab" && stands(at)) ||
    at.phase === "sent" ||
    wentElsewhere(at.text)
  );
}

function held(): boolean {
  if (typing === undefined || holdsCursor(typing)) return false;
  if (leftByThePerson(typing)) {
    typing = undefined;
    return false;
  }
  if (!isLost(typing)) typing.phase = "lost";
  return true;
}

function readAfterTheAct(): void {
  setTimeout(() => {
    pressing = false;
    if (held()) return;
    if (typing === undefined || typing.phase === "Escape" || typing.phase === "Tab") {
      typing = typingAt(document.activeElement);
    }
  }, 0);
}

function theBrowsersOwn(event: KeyboardEvent): boolean {
  const { altKey, ctrlKey, key, metaKey, shiftKey } = event;
  if (/^F\d/.test(key)) return true;
  return (
    (ctrlKey || metaKey) &&
    !altKey &&
    !MOVES_OR_DELETES.test(key) &&
    !THE_EDITORS_KEYS.test(`${shiftKey ? "Shift+" : ""}${key.toLowerCase()}`) &&
    !armsListTabExit(event) &&
    appKeymap.effectOf(event) === undefined
  );
}

function readTheKey(event: KeyboardEvent, modified: boolean): void {
  const { key } = event;
  const leaves = !modified && (key === "Escape" || key === "Tab") ? key : undefined;
  const sent = typing?.phase === "sent" ? typing.field : undefined;
  typing = typingAt(document.activeElement);
  if (typing === undefined) return;
  if (!modified && leaves === undefined) pages.set(typing.text, pageNow());
  if (leaves !== undefined) {
    typing.phase = leaves;
    readAfterTheAct();
  } else if (
    typing.field === sent ||
    (typing.field !== typing.text && key === "Enter" && !inputMethodKey(event))
  ) {
    typing.phase = "sent";
  }
}

function onKey(event: KeyboardEvent): void {
  const { altKey, ctrlKey, key, metaKey, type } = event;
  if (MODIFIER_KEYS[key]) return;
  const down = type === "keydown";
  const modified = altKey || ctrlKey || metaKey;
  if (!held() || typing === undefined) {
    if (down) readTheKey(event, modified);
    return;
  }
  if (down && key === "Tab" && !modified) {
    if (!typing.tabIsTyping || typing.phase === "lost, Tab leaves") {
      typing = undefined;
      return;
    }
  }
  if (down) typing.phase = armsListTabExit(event) ? "lost, Tab leaves" : "lost";
  event.stopImmediatePropagation();
  if (!theBrowsersOwn(event)) event.preventDefault();
}

function onWritten({ target }: Event): void {
  if (typing?.phase === "sent" && target === typing.field) typing.phase = "typing";
}

function onInput(event: Event): void {
  if (!held()) return;
  event.stopImmediatePropagation();
  event.preventDefault();
  if (
    event.target instanceof HTMLElement &&
    (event.type === "compositionstart" || !event.defaultPrevented)
  ) {
    event.target.blur();
  }
}

function pressesTheLostText(
  place: HTMLElement,
  { clientX, clientY }: MouseEvent,
  target: Element
): boolean {
  const id = place.getAttribute(DOCUMENT_PLACE) ?? "";
  const now = place.isConnected
    ? place
    : document.querySelector(`[${DOCUMENT_PLACE}="${CSS.escape(id)}"]`);
  if (now === null) return false;
  const text = now.querySelector<HTMLElement>(EDITOR);
  if (now.contains(target)) {
    return text?.isContentEditable !== true && target.closest(CONTROL) === null;
  }
  const control = target.closest(TAKES_FOCUS);
  if (text !== null || (control !== null && !control.contains(now))) return false;
  const { left, right, top } = now.getBoundingClientRect();
  return clientX >= left && clientX <= right && clientY >= top;
}

function onPress(event: MouseEvent): void {
  pressing = true;
  const lost = held();
  if (!(event.target instanceof Element)) return;
  const text = event.target.closest(EDITOR);
  if (text !== null) pages.set(text, pageNow());
  if (typing === undefined) return;
  const { field, place } = typing;
  const stays = lost
    ? place !== undefined && pressesTheLostText(place, event, event.target)
    : field.contains(event.target);
  if (!stays) typing = undefined;
}

function onPressEnd(event: MouseEvent): void {
  if (event.type === "click" && event.isTrusted && !pressing) onPress(event);
  readAfterTheAct();
}

function onFocus({ target }: Event): void {
  if (!(target instanceof Element)) return;
  const next = typingAt(target);
  if (typing === undefined || next !== undefined || (!isLost(typing) && stands(typing))) {
    typing = next;
  } else {
    held();
  }
  if (next !== undefined) appKeymap.dropPending();
}

function onFocusLost({ relatedTarget }: FocusEvent): void {
  if (relatedTarget === null) queueMicrotask(held);
}

function onSelection(): void {
  if (typing !== undefined && holdsCursor(typing)) {
    typing.tabIsTyping = tabIsTypingAt(typing.field);
  }
}

export function holdKeysOfALostText(): () => void {
  const listening = new AbortController();
  const capture = { capture: true, signal: listening.signal };
  window.addEventListener("keydown", onKey, capture);
  window.addEventListener("keyup", onKey, capture);
  window.addEventListener("beforeinput", onInput, capture);
  window.addEventListener("compositionstart", onInput, capture);
  window.addEventListener("paste", onInput, capture);
  window.addEventListener("input", onWritten, capture);
  window.addEventListener("pointerdown", onPress, capture);
  window.addEventListener("pointerup", onPressEnd, capture);
  window.addEventListener("pointercancel", onPressEnd, capture);
  window.addEventListener("click", onPressEnd, capture);
  window.addEventListener("focusin", onFocus, capture);
  window.addEventListener("focusout", onFocusLost, capture);
  window.addEventListener("selectionchange", onSelection, capture);
  return () => {
    listening.abort();
    typing = undefined;
    lastPlace = undefined;
    pressing = false;
  };
}
