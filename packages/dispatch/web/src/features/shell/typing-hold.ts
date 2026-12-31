import type { CursorPlace } from "@legion/proof-editor";
import { armsListTabExit } from "@legion/proof-editor/list-tab-exit";

import { inputMethodKey } from "../../hooks/inputMethodKey";
import { FIRST_LOAD_CAP_MS, readsAreQuiet } from "../../lib/read-observation";
import { pageStorage, readEntry, removeEntry, type Shape, shape } from "../writes/tab-storage";
import { appKeymap, MODIFIER_KEYS, takesText } from "./keymap";

export const DOCUMENT_PLACE = "data-document-place";
export const HELD_KEYS_LINE = "data-held-keys";
export const QUESTION = "data-dispatch-ask-block";
const RELOAD_STORAGE_KEY = "dispatch.typing-hold";
const RELOAD_COMES_WITHIN_MS = 30_000;

const EDITOR = ".ProseMirror";
const LINK_BOX = ".proof-link-box";
const CONTROL = "a, button, input, label, select, summary, textarea";
const TAKES_FOCUS = `${CONTROL}, [contenteditable], [tabindex]`;
const NATIVE_MODAL = "dialog[open]";
const OWN_MODAL = '[aria-modal="true"]';
const PLACEHOLDER = '[aria-busy="true"]';
const LOOK_AGAIN_MS = 250;

const MOVES_OR_DELETES = /^(?:Arrow\w+|Backspace|Delete|Enter| )$/;
const THE_EDITORS_KEYS = /^(?:[abeikxyz/[\]]|Shift\+[bz])$/;

export interface AnswerPlace {
  readonly ask: string;
  readonly direction: "forward" | "backward" | "none";
  readonly end: number;
  readonly start: number;
}

export interface LeftCursor {
  readonly at: { readonly left: number; readonly top: number } | undefined;
  readonly inView: boolean;
  /** None where the field that had the cursor is neither the text nor an answer box. */
  readonly place: AnswerPlace | { readonly text: CursorPlace } | undefined;
}

export interface HeldKeys {
  readonly at: LeftCursor["at"];
  readonly document: string;
  /** The block of the question whose answer box had the cursor. */
  readonly question: string | undefined;
}

interface Page {
  readonly address: string;
  readonly entry: number | undefined;
}

type Phase = "typing" | "sent" | "Escape" | "Tab" | "lost" | "lost, Tab leaves";

interface Typing {
  readonly document: string;
  readonly field: Element;
  readonly question: string | undefined;
  readonly text: Element;
  readonly place: HTMLElement | undefined;
  cursor: LeftCursor | undefined;
  phase: Phase;
}

interface KeptHold {
  readonly address: string;
  readonly cursor: LeftCursor | undefined;
  readonly document: string;
  readonly question: string | undefined;
}

const YJS_ID = shape.record({ client: shape.number, clock: shape.number });
const YJS_POSITION = shape.record({
  assoc: shape.optional(shape.number),
  item: shape.optional(YJS_ID),
  tname: shape.optional(shape.string),
  type: shape.optional(YJS_ID),
});
const KEPT_HOLD: Shape<KeptHold> = shape.record({
  address: shape.string,
  cursor: shape.optional(
    shape.record({
      at: shape.optional(shape.record({ left: shape.number, top: shape.number })),
      inView: shape.boolean,
      place: shape.optional(
        shape.either(
          shape.record({
            ask: shape.string,
            direction: shape.oneOf("forward", "backward", "none"),
            end: shape.number,
            start: shape.number,
          }),
          shape.record({
            text: shape.record({
              anchor: YJS_POSITION,
              anchorBlock: shape.nullable(shape.string),
              head: YJS_POSITION,
              headBlock: shape.nullable(shape.string),
              type: shape.string,
            }),
          })
        )
      ),
    })
  ),
  document: shape.string,
  question: shape.optional(shape.string),
});

let typing: Typing | undefined;
let heldKeys: HeldKeys | undefined;
const listeners = new Set<() => void>();
const leavers = new Set<() => void>();
let ownReload: ReturnType<typeof setTimeout> | undefined;
let drawing: ReturnType<typeof setInterval> | undefined;
let lastPlace: HTMLElement | undefined;
let pressing = false;
const pages = new WeakMap<Element, Page>();

function tell(next: HeldKeys | undefined): void {
  heldKeys = next;
  for (const listener of [...listeners]) listener();
}

function countAsDrawn(): void {
  clearInterval(drawing);
  drawing = undefined;
}

function setTyping(next: Typing | undefined): void {
  const holdEnds = typing !== undefined && isLost(typing);
  typing = next;
  countAsDrawn();
  if (holdEnds) tell(undefined);
}

function showHeldKeys({ cursor, document, question }: Typing): void {
  if (heldKeys === undefined) tell({ at: cursor?.at, document, question });
}

function pageNow(): Page {
  const { history, location } = window;
  return { address: location.pathname + location.search, entry: history.state?.idx ?? undefined };
}

function wentElsewhere(text: Element): boolean {
  const then = pages.get(text);
  const now = pageNow();
  return then !== undefined && now.address !== then.address && now.entry !== then.entry;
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
    cursor: undefined,
    document: place?.getAttribute(DOCUMENT_PLACE) ?? "",
    field,
    phase: "typing",
    place,
    question: field.closest(`[${QUESTION}]`)?.getAttribute(QUESTION) ?? undefined,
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

/** Whether the next key is held, since the text that had the cursor takes none. */
export function held(): boolean {
  if (typing === undefined || holdsCursor(typing)) return false;
  if (leftByThePerson(typing)) {
    setTyping(undefined);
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
      setTyping(typingAt(document.activeElement));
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
  setTyping(typingAt(document.activeElement));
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

function modalOver(target: EventTarget | null): "native" | "own" | undefined {
  if (document.querySelector(NATIVE_MODAL) !== null) return "native";
  return target instanceof Element && target.closest(OWN_MODAL) !== null ? "own" : undefined;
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
  const modal = modalOver(event.target);
  if (modal !== undefined) {
    if (modal === "native") event.stopImmediatePropagation();
    return;
  }
  if (down && key === "Tab" && !modified && typing.phase === "lost, Tab leaves") {
    setTyping(undefined);
    return;
  }
  if (down) typing.phase = armsListTabExit(event) ? "lost, Tab leaves" : "lost";
  event.stopImmediatePropagation();
  if (theBrowsersOwn(event)) return;
  event.preventDefault();
  if (down) showHeldKeys(typing);
}

function forgetOwnReload(): void {
  clearTimeout(ownReload);
  ownReload = undefined;
}

function onWritten({ target }: Event): void {
  if (typing?.phase === "sent" && target === typing.field) typing.phase = "typing";
}

function onInput(event: Event): void {
  if (!held() || typing === undefined || modalOver(event.target) !== undefined) return;
  showHeldKeys(typing);
  event.stopImmediatePropagation();
  event.preventDefault();
  if (
    event.target instanceof HTMLElement &&
    (event.type === "compositionstart" || !event.defaultPrevented)
  ) {
    event.target.blur();
  }
}

/** The copy of a document that a person can see, since a page keeps others of it hidden. */
export function shownPlaceOf(artifactId: string): HTMLElement | undefined {
  const places = document.querySelectorAll<HTMLElement>(
    `[${DOCUMENT_PLACE}="${CSS.escape(artifactId)}"]`
  );
  return [...places].find((place) => place.checkVisibility?.() !== false);
}

/** Whether a page that has just loaded again may still draw the document that had the cursor. Once
 *  it counts as drawn it does so for this load, whatever it reads later, so that a click does what
 *  the line said. */
export function pageStillDraws(): boolean {
  return drawing !== undefined;
}

function pressesTheLostText(
  place: HTMLElement,
  { clientX, clientY }: MouseEvent,
  target: Element
): boolean {
  if (target.closest(`[${HELD_KEYS_LINE}]`) !== null) return true;
  const now = place.isConnected ? place : shownPlaceOf(place.getAttribute(DOCUMENT_PLACE) ?? "");
  if (now === undefined) return pageStillDraws() && target.closest(CONTROL) === null;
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
  if (typing === undefined || (lost && modalOver(event.target) === "native")) return;
  const { field, place } = typing;
  const stays = lost
    ? place !== undefined && pressesTheLostText(place, event, event.target)
    : field.contains(event.target);
  if (!stays) setTyping(undefined);
}

function onPressEnd(event: MouseEvent): void {
  const withNoPointer = event.type === "click" && event.isTrusted && !pressing;
  if (withNoPointer && modalOver(event.target) === undefined) onPress(event);
  readAfterTheAct();
}

function onFocus({ target }: Event): void {
  if (!(target instanceof Element)) return;
  const next = typingAt(target);
  if (typing === undefined || next !== undefined || (!isLost(typing) && stands(typing))) {
    setTyping(next);
  } else {
    held();
  }
  if (next !== undefined) appKeymap.dropPending();
}

function onScrolledByHand(): void {
  if (typing?.cursor?.inView && held()) typing.cursor = { ...typing.cursor, inView: false };
}

function onFocusLost({ relatedTarget }: FocusEvent): void {
  if (relatedTarget === null) queueMicrotask(held);
}

export function leaveCursor(text: Element, read: (field: Element) => LeftCursor): void {
  if (typing?.place?.contains(text) && typing.cursor === undefined && stands(typing)) {
    typing.cursor = read(typing.field);
  }
}

/** The cursor that waits for the text to take keys again, for the editor of the copy that it left. */
export function leftCursor(text: Element): LeftCursor | undefined {
  if (!held() || typing === undefined) return undefined;
  if (modalOver(document.activeElement) !== undefined) return undefined;
  const copy = typing.place?.isConnected ? typing.place : shownPlaceOf(typing.document);
  const shows = copy?.getAttribute(DOCUMENT_PLACE) === typing.document && copy.contains(text);
  return shows ? typing.cursor : undefined;
}

export function onHeldKeys(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export function heldKeysNow(): HeldKeys | undefined {
  return heldKeys;
}

/** Hears that the page goes away for a reload of its own, while the cursor can still be read. */
export function onLeaving(leave: () => void): () => void {
  leavers.add(leave);
  return () => {
    leavers.delete(leave);
  };
}

/** Says that the page reloads by itself now. The hold is kept as the page goes, not here: until the
 *  server answers, the person types on in the old page. */
export function keepHoldOverReload(): void {
  forgetOwnReload();
  ownReload = setTimeout(forgetOwnReload, RELOAD_COMES_WITHIN_MS);
}

function onPageHide(): void {
  if (ownReload === undefined) return;
  forgetOwnReload();
  for (const leave of leavers) leave();
  const keeps = held() || (typing !== undefined && holdsCursor(typing));
  if (!keeps || !typing?.document) return;
  const kept: KeptHold = {
    address: pageNow().address,
    cursor: typing.cursor,
    document: typing.document,
    question: typing.question,
  };
  try {
    pageStorage()?.setItem(RELOAD_STORAGE_KEY, JSON.stringify(kept));
  } catch {}
}

function waitForThePageToDraw(): void {
  const began = performance.now();
  drawing = setInterval(() => {
    const draws = !readsAreQuiet() || document.querySelector(PLACEHOLDER) !== null;
    if (draws && performance.now() - began < FIRST_LOAD_CAP_MS) return;
    countAsDrawn();
    tell(heldKeys);
  }, LOOK_AGAIN_MS);
}

function takeHoldOverReload(): void {
  const storage = pageStorage();
  if (storage === undefined) return;
  const kept = readEntry(storage, RELOAD_STORAGE_KEY);
  removeEntry(storage, RELOAD_STORAGE_KEY);
  if (!KEPT_HOLD(kept) || kept.address !== pageNow().address) return;
  const gone = document.createElement("div");
  gone.setAttribute(DOCUMENT_PLACE, kept.document);
  pages.set(gone, pageNow());
  setTyping({
    cursor: kept.cursor,
    document: kept.document,
    field: gone,
    phase: "lost",
    place: gone,
    question: kept.question,
    text: gone,
  });
  waitForThePageToDraw();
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
  window.addEventListener("invalid", onWritten, capture);
  window.addEventListener("pointerdown", onPress, capture);
  window.addEventListener("pointerup", onPressEnd, capture);
  window.addEventListener("pointercancel", onPressEnd, capture);
  window.addEventListener("click", onPressEnd, capture);
  window.addEventListener("focusin", onFocus, capture);
  window.addEventListener("focusout", onFocusLost, capture);
  window.addEventListener("pagehide", onPageHide, capture);
  window.addEventListener("wheel", onScrolledByHand, { ...capture, passive: true });
  window.addEventListener("touchmove", onScrolledByHand, { ...capture, passive: true });
  takeHoldOverReload();
  return () => {
    listening.abort();
    setTyping(undefined);
    forgetOwnReload();
    lastPlace = undefined;
    pressing = false;
  };
}
