import { armsListTabExit } from "@legion/proof-editor/list-tab-exit";

import { appKeymap, MODIFIER_KEYS, takesText } from "./keymap";

export const DOCUMENT_PLACE = "data-document-place";

const EDITOR = ".ProseMirror";
const LINK_BOX = ".proof-link-box";
const CONTROL = "a, button, input, label, select, summary, textarea, [contenteditable], [tabindex]";
const TAB_IS_TYPING = "li, td, th";
const LISTED_LINE = /^[\s>]*(?:[-*+]|\d+[.)])\s/;

const MOVES_OR_DELETES = /^(?:Arrow\w+|Backspace|Delete|Enter| )$/;
const THE_EDITORS_KEYS = /^[beikyz/[\]]$/i;

interface Typing {
  readonly place: HTMLElement;
  readonly text: HTMLElement;
  readonly field: Element;
  readonly editable: boolean;
  tabIsTyping: boolean;
  acting: boolean;
  lost: boolean;
}

let typing: Typing | undefined;
let tabLeaves = false;
let address = "";

const here = () => window.location.pathname + window.location.search;

function tabIsTypingAt(field: Element): boolean {
  if (field instanceof HTMLTextAreaElement) {
    return LISTED_LINE.test(field.value.slice(0, field.selectionStart).split("\n").at(-1) ?? "");
  }
  const node = document.getSelection()?.anchorNode;
  const at = node instanceof Element ? node : node?.parentElement;
  return at?.closest(TAB_IS_TYPING) != null && field.contains(at);
}

function typingAt(field: Element | null): Typing | undefined {
  if (field === null) return undefined;
  const box = field.closest<HTMLElement>(LINK_BOX);
  const text = box ?? field.closest<HTMLElement>(EDITOR);
  const place = box === null ? text?.closest<HTMLElement>(`[${DOCUMENT_PLACE}]`) : typing?.place;
  if (text === null || place == null) return undefined;
  const editable = text.isContentEditable;
  if (!editable && !takesText(field)) return undefined;
  return {
    acting: false,
    editable,
    field,
    lost: false,
    place,
    tabIsTyping: tabIsTypingAt(field),
    text,
  };
}

function holdsCursor({ editable, text }: Typing): boolean {
  const active = document.activeElement;
  return (
    text.isConnected &&
    text.contains(active) &&
    (active !== text || !editable || text.isContentEditable)
  );
}

function takesKeys({ editable, text }: Typing): boolean {
  return text.isConnected && (!editable || text.isContentEditable);
}

function held(): boolean {
  if (typing === undefined || holdsCursor(typing)) return false;
  const { acting, field, lost, text } = typing;
  if (!lost && (acting || (field !== text && takesKeys(typing)))) {
    typing = undefined;
    return false;
  }
  typing.lost = true;
  return true;
}

function readAfterTheAct(): void {
  if (held()) return;
  const from = here();
  if (typing !== undefined) typing.acting = true;
  setTimeout(() => {
    typing = here() === from ? typingAt(document.activeElement) : undefined;
  }, 0);
}

function theBrowsersOwn(event: KeyboardEvent): boolean {
  const { altKey, ctrlKey, key, metaKey } = event;
  if (/^F\d/.test(key)) return true;
  return (
    (ctrlKey || metaKey) &&
    !altKey &&
    !MOVES_OR_DELETES.test(key) &&
    !THE_EDITORS_KEYS.test(key) &&
    !armsListTabExit(event) &&
    appKeymap.effectOf(event) === undefined
  );
}

function onKey(event: KeyboardEvent): void {
  const { altKey, ctrlKey, key, metaKey, type } = event;
  if (MODIFIER_KEYS[key]) return;
  const down = type === "keydown";
  if (!held() || typing === undefined) {
    if (!down) return;
    address = here();
    if (key === "Escape" || key === "Tab" || altKey || ctrlKey || metaKey) readAfterTheAct();
    else typing = typingAt(document.activeElement);
    return;
  }
  if (key === "Tab" && (!typing.tabIsTyping || tabLeaves)) {
    typing = undefined;
    return;
  }
  if (down) tabLeaves = armsListTabExit(event);
  event.stopImmediatePropagation();
  if (!theBrowsersOwn(event)) event.preventDefault();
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

function pressesTheLostText(place: HTMLElement, { clientX, clientY, target }: MouseEvent): boolean {
  const id = place.getAttribute(DOCUMENT_PLACE) ?? "";
  const now = place.isConnected
    ? place
    : document.querySelector(`[${DOCUMENT_PLACE}="${CSS.escape(id)}"]`);
  if (now === null || !(target instanceof Element)) return false;
  const text = now.querySelector<HTMLElement>(EDITOR);
  if (now.contains(target)) return text?.isContentEditable !== true;
  const control = target.closest(CONTROL);
  if (text !== null || (control !== null && !control.contains(now))) return false;
  const { left, right, top } = now.getBoundingClientRect();
  return clientX >= left && clientX <= right && clientY >= top;
}

function onPress(event: MouseEvent): void {
  if (typing === undefined) return;
  const { target } = event;
  if (held()) {
    if (!pressesTheLostText(typing.place, event)) typing = undefined;
  } else if (target instanceof Node && typing.text.contains(target)) {
    typing.acting = true;
  } else {
    typing = undefined;
  }
}

function onPressEnd(event: MouseEvent): void {
  if (event.type === "click" && event.isTrusted) onPress(event);
  readAfterTheAct();
}

function onFocus({ target }: Event): void {
  if (!(target instanceof Element)) return;
  const next = typingAt(target);
  if (typing === undefined || (!typing.lost && (typing.acting || takesKeys(typing)))) typing = next;
  else if (next !== undefined && (target === next.text || takesText(target))) typing = next;
  else typing.lost = true;
  if (typing === undefined || typing.lost) return;
  address = here();
  tabLeaves = false;
  appKeymap.dropPending();
}

function onFocusLost({ relatedTarget }: FocusEvent): void {
  if (relatedTarget === null) queueMicrotask(held);
}

function onSelection(): void {
  if (typing !== undefined && holdsCursor(typing)) {
    typing.tabIsTyping = tabIsTypingAt(document.activeElement ?? typing.field);
  }
}

function onBack(): void {
  if (address !== here() && !held()) typing = undefined;
}

export function holdKeysOfALostText(): () => void {
  const listening = new AbortController();
  const capture = { capture: true, signal: listening.signal };
  window.addEventListener("keydown", onKey, capture);
  window.addEventListener("keyup", onKey, capture);
  window.addEventListener("beforeinput", onInput, capture);
  window.addEventListener("compositionstart", onInput, capture);
  window.addEventListener("paste", onInput, capture);
  window.addEventListener("pointerdown", onPress, capture);
  window.addEventListener("pointerup", onPressEnd, capture);
  window.addEventListener("pointercancel", onPressEnd, capture);
  window.addEventListener("click", onPressEnd, capture);
  window.addEventListener("focusin", onFocus, capture);
  window.addEventListener("focusout", onFocusLost, capture);
  window.addEventListener("selectionchange", onSelection, capture);
  window.addEventListener("popstate", onBack, capture);
  return () => {
    listening.abort();
    typing = undefined;
  };
}
