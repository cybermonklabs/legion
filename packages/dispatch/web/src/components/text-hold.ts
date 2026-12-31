import { inputMethodKey } from "../hooks/inputMethodKey";
import { focusNoScroll } from "./focus-place";

export const TEXT_BOX_COMING = "data-text-box-coming";

export const TEXT_BOX_COMING_SELECTOR = `[${TEXT_BOX_COMING}], [aria-busy="true"]`;

const HOLD = "data-text-hold";

const SHOWN_AFTER_MS = 1_000;

const HIDDEN = "fixed top-0 left-0 size-px resize-none overflow-hidden border-0 p-0 opacity-0";

const SHOWN =
  "fixed z-(--layer-popup) resize-none rounded-lg border border-line bg-surface p-2 text-sm text-ink-primary shadow-sm outline-none focus:border-focus";

export type HeldBox = "answer" | "reply";

const LABELS: Record<HeldBox, string> = { answer: "Your answer", reply: "Reply" };

type Keep = (words: string) => void;

const keepers = new Map<string, Keep>();

export function keepHeldWords(box: HeldBox, id: string, keep: Keep): () => void {
  const key = `${box} ${id}`;
  keepers.set(key, keep);
  return () => {
    if (keepers.get(key) === keep) keepers.delete(key);
  };
}

export function joinedDraft(draft: string, words: string): string {
  if (draft === "" || words === "") return draft + words;
  return /\s$/u.test(draft) || /^\s/u.test(words) ? draft + words : `${draft} ${words}`;
}

export interface TextWait {
  readonly box: HeldBox;
  readonly coming?: () => boolean;
  readonly find?: () => HTMLElement | null;
  readonly origin: Element | null;
  readonly place: HTMLElement | null;
}

interface Hold extends TextWait {
  composing: boolean;
  due: HTMLElement | undefined;
  readonly field: HTMLTextAreaElement;
  id: string | undefined;
  scope: Element | null;
  shown: boolean;
  readonly stop: AbortController;
}

let live: Hold | undefined;

export function holdingText(node?: Node | null): boolean {
  if (live === undefined) return false;
  return node === undefined || node === live.field;
}

export function textComing(place: ParentNode | null | undefined): boolean {
  return place?.querySelector(TEXT_BOX_COMING_SELECTOR) != null;
}

export function holdTextIn(box: HeldBox, selector: string, hand: () => HTMLElement | null): void {
  holdText({
    box,
    coming: () => textComing(hand()),
    find: () => hand()?.querySelector<HTMLElement>(selector) ?? null,
    origin: document.activeElement,
    place: hand(),
  });
}

export function holdText(wait: TextWait): void {
  if (live !== undefined) end(live, live.shown, false);
  const field = document.createElement("textarea");
  field.setAttribute(HOLD, "");
  field.setAttribute("aria-label", LABELS[wait.box]);
  field.className = HIDDEN;
  const hold: Hold = {
    ...wait,
    composing: false,
    due: undefined,
    field,
    id: undefined,
    scope: wait.place,
    shown: false,
    stop: new AbortController(),
  };
  live = hold;
  const { signal } = hold.stop;
  const on = { signal };
  field.addEventListener("keydown", heard, on);
  field.addEventListener("focusout", () => end(hold, hold.shown, false), on);
  field.addEventListener(
    "compositionstart",
    () => {
      hold.composing = true;
    },
    on
  );
  field.addEventListener(
    "compositionend",
    () => {
      hold.composing = false;
      if (hold.due !== undefined) arrive(hold, hold.due);
    },
    on
  );
  window.addEventListener("keydown", (event) => afterThePage(hold, event), on);
  const shows = window.setTimeout(() => show(hold), SHOWN_AFTER_MS);
  signal.addEventListener("abort", () => window.clearTimeout(shows));
  const watch = new MutationObserver(() => look(hold));
  watch.observe(document.body, {
    attributeFilter: [TEXT_BOX_COMING, "aria-busy", "data-ask-options-pending"],
    attributes: true,
    childList: true,
    subtree: true,
  });
  signal.addEventListener("abort", () => watch.disconnect());
  (wait.place ?? document.body).append(field);
  focusNoScroll(field);
  learn(hold);
}

export function waitTextIn(scope: Element): void {
  if (live === undefined || live.scope !== null) return;
  live.scope = scope;
  learn(live);
}

export function landText(box: HTMLElement): void {
  if (live === undefined) focusNoScroll(box);
  else arrive(live, box);
}

export function pressForText(control: HTMLElement): void {
  const hold = live;
  if (hold === undefined) {
    control.click();
    return;
  }
  hold.stop.abort();
  control.click();
  const box = document.activeElement;
  if (box instanceof HTMLTextAreaElement && box !== hold.field) arrive(hold, box);
  else end(hold, hold.shown, false);
}

export function settleText(): void {
  if (live !== undefined) end(live, true, true);
}

export function releaseText(): void {
  if (live !== undefined) end(live, live.shown, true);
}

function heard(event: KeyboardEvent): void {
  if (event.key !== "Enter" || !(event.ctrlKey || event.metaKey) || inputMethodKey(event)) return;
  event.preventDefault();
  event.stopPropagation();
}

function afterThePage(hold: Hold, event: KeyboardEvent): void {
  if (event.key !== "Escape" || event.defaultPrevented || inputMethodKey(event)) return;
  if (!hold.shown && document.activeElement === hold.field) end(hold, false, true);
}

function learn(hold: Hold): void {
  if (hold.id !== undefined || hold.scope === null) return;
  const marked =
    hold.scope.closest(`[${TEXT_BOX_COMING}]`) ?? hold.scope.querySelector(`[${TEXT_BOX_COMING}]`);
  hold.id = marked?.getAttribute(TEXT_BOX_COMING) ?? undefined;
}

function look(hold: Hold): void {
  if (live !== hold) return;
  if (!hold.field.isConnected) {
    end(hold, true, false);
    return;
  }
  learn(hold);
  const box = hold.find?.() ?? null;
  if (box !== null) arrive(hold, box);
  else if (hold.coming?.() === false) end(hold, true, true);
}

function arrive(hold: Hold, box: HTMLElement): void {
  if (live !== hold) return;
  const owner = box.closest("[data-inbox-thread], [data-ask-card]");
  const of = owner?.getAttribute("data-inbox-thread") ?? owner?.getAttribute("data-ask-card");
  if (hold.id !== undefined && of != null && of !== hold.id) {
    end(hold, hold.shown, true);
    return;
  }
  if (hold.composing) {
    hold.due = box;
    return;
  }
  const { field } = hold;
  const words = field.value;
  const start = field.selectionStart;
  const stop = field.selectionEnd;
  const direction = field.selectionDirection;
  finish(hold);
  focusNoScroll(box);
  if (
    words !== "" &&
    (box instanceof HTMLTextAreaElement || box instanceof HTMLInputElement) &&
    document.activeElement === box
  ) {
    const at = box.selectionStart ?? box.value.length;
    typeInto(box, words, at, box.selectionEnd ?? at);
    box.setSelectionRange(at + start, at + stop, direction);
  }
  field.remove();
}

function typeInto(
  box: HTMLInputElement | HTMLTextAreaElement,
  words: string,
  at: number,
  to: number
): void {
  if (typeof document.execCommand === "function" && document.execCommand("insertText", false, words)) {
    return;
  }
  const value = Object.getOwnPropertyDescriptor(Object.getPrototypeOf(box), "value");
  value?.set?.call(box, box.value.slice(0, at) + words + box.value.slice(to));
  box.dispatchEvent(new InputEvent("input", { bubbles: true, data: words, inputType: "insertText" }));
}

function end(hold: Hold, keeps: boolean, refocus: boolean): void {
  if (live !== hold) return;
  const { field } = hold;
  const words = field.value;
  const held = refocus && document.activeElement === field;
  finish(hold);
  if (keeps && words !== "" && hold.id !== undefined) {
    keepers.get(`${hold.box} ${hold.id}`)?.(words);
  }
  if (held) {
    if (hold.origin instanceof HTMLElement && hold.origin.isConnected) focusNoScroll(hold.origin);
    else field.blur();
  }
  field.remove();
}

function finish(hold: Hold): void {
  if (live === hold) live = undefined;
  hold.stop.abort();
}

function show(hold: Hold): void {
  if (live !== hold) return;
  const scope = hold.scope ?? hold.place;
  if (scope === null) return;
  const over = scope.querySelector<HTMLElement>(TEXT_BOX_COMING_SELECTOR) ?? scope;
  hold.shown = true;
  const { field } = hold;
  field.setAttribute(HOLD, "shown");
  field.className = SHOWN;
  const follow = () => {
    if (live !== hold) return;
    const at = (over.isConnected ? over : scope).getBoundingClientRect();
    field.style.setProperty("left", `${at.left}px`);
    field.style.setProperty("top", `${at.top}px`);
    field.style.setProperty("width", `${Math.max(at.width, 160)}px`);
    field.style.setProperty("height", `${Math.min(Math.max(at.height, 64), 144)}px`);
    window.requestAnimationFrame(follow);
  };
  follow();
}
