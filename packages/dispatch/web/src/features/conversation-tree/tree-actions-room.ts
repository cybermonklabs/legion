import { type CSSProperties, createContext } from "react";

import { ASK_FORM_WORDS } from "../ask-body/ask-body-words";

/** The room between an open question's answer field and the buttons that hang beside it. */
export const ACTIONS_ROOM_GAP_PX = 8;

/** The CSS property the row's choices carry, which the answer field keeps as its right margin. */
export const ACTIONS_ROOM = "--tree-actions-room";

/** The attribute of an answer's words that keep the room their field kept (styles.css). */
export const KEPT_ROOM = "data-tree-kept-room";

/** The attribute of the hidden words a row lays in a button to read how wide a busy word is. */
export const BUSY_SIZER = "data-tree-busy-sizer";

/** The room each question's field kept in one view of the tree, by ask. */
export type KeptRooms = Map<string, number>;

/** The rooms of the tree view that draws the row; a row drawn outside a tree view keeps none. */
export const KeptRoomsOfView = createContext<KeptRooms | null>(null);

/** The busy words that take a button's place while its send runs (AskBody's outline actions). */
const BUSY_WORDS: readonly (readonly [selector: string, words: string])[] = [
  ["[data-ask-reply]", ASK_FORM_WORDS.sending],
  ["[data-ask-action]", ASK_FORM_WORDS.answering],
];

/** The marks of an answer's words: the room its field kept in this view of the tree for Reply
 *  and Answer, so the answer breaks its words where the field broke them and the rows under it
 *  stand still. An answer whose field this view never drew keeps none. */
export function keptRoomOf(
  rooms: ReadonlyMap<string, number> | null,
  askId: string
): { readonly [KEPT_ROOM]: ""; readonly style: CSSProperties } | undefined {
  const room = rooms?.get(askId);
  return room === undefined
    ? undefined
    : { [KEPT_ROOM]: "", style: { [ACTIONS_ROOM]: `${room}px` } as CSSProperties };
}

function wordsWidth(control: HTMLElement, words: string): number {
  const sizer = document.createElement("span");
  sizer.setAttribute(BUSY_SIZER, "");
  sizer.setAttribute("aria-hidden", "true");
  sizer.style.cssText = "position:absolute;visibility:hidden;white-space:pre;pointer-events:none";
  sizer.textContent = words;
  control.append(sizer);
  const { width } = sizer.getBoundingClientRect();
  sizer.remove();
  return width;
}

/** How much wider the buttons grow when the widest of their busy words takes its button's place. */
function busyGrowth(actions: Element): number {
  let growth = 0;
  for (const [selector, busy] of BUSY_WORDS) {
    const control = actions.querySelector<HTMLElement>(selector);
    if (control === null) continue;
    const own = control.textContent ?? "";
    growth = Math.max(growth, wordsWidth(control, busy) - wordsWidth(control, own));
  }
  return growth;
}

/** A wide tree hangs Reply and Answer from the label's column, on the field's last line, and
 *  they reach back over the field's column; the field keeps that much room on its right, so the
 *  buttons take every press and cover no words. A narrow tree draws them on the label's line,
 *  above the field, and the field keeps none. The room is read while the buttons show their own
 *  words, and holds them at the width of their widest busy word ("Sending…", "Answering…"), so
 *  a busy button covers no words and the field keeps its lines while a send runs. The room stays
 *  known for the ask in this view of the tree, so the answer that takes the field's place keeps
 *  it too; another view measures its own. */
export function keepActionsRoom(
  rooms: KeptRooms | null,
  askId: string,
  slot: HTMLElement,
  choices: HTMLElement
): () => void {
  let room: number | undefined;
  const measure = (): void => {
    const actions = slot.firstElementChild;
    if (actions?.querySelector("[data-busy]") != null) return;
    const wide = getComputedStyle(slot).gridColumnStart === "4";
    const next =
      actions === null || !wide
        ? 0
        : Math.max(
            0,
            Math.ceil(
              choices.getBoundingClientRect().right -
                actions.getBoundingClientRect().left +
                busyGrowth(actions) +
                ACTIONS_ROOM_GAP_PX
            )
          );
    if (actions !== null && rooms !== null) {
      if (next > 0) rooms.set(askId, next);
      else rooms.delete(askId);
    }
    if (next === room) return;
    room = next;
    choices.style.setProperty(ACTIONS_ROOM, `${next}px`);
  };
  const sizes = new ResizeObserver(measure);
  const watch = (): void => {
    sizes.disconnect();
    sizes.observe(choices);
    const actions = slot.firstElementChild;
    if (actions !== null) sizes.observe(actions);
    measure();
  };
  const children = new MutationObserver(watch);
  children.observe(slot, { childList: true });
  const words = new MutationObserver(measure);
  words.observe(slot, { attributes: true, characterData: true, subtree: true });
  watch();
  return () => {
    sizes.disconnect();
    children.disconnect();
    words.disconnect();
    choices.style.removeProperty(ACTIONS_ROOM);
  };
}
