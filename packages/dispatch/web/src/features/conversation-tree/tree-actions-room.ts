import type { CSSProperties } from "react";

/** The room between an open question's answer field and the buttons that hang beside it. */
export const ACTIONS_ROOM_GAP_PX = 8;

/** The CSS property the row's choices carry, which the answer field keeps as its right margin. */
export const ACTIONS_ROOM = "--tree-actions-room";

/** The attribute of an answer's words that keep the room their field kept (styles.css). */
export const KEPT_ROOM = "data-tree-kept-room";

const keptRooms = new Map<string, number>();

/** The marks of an answer's words: the room its field kept on this page for Reply and Answer,
 *  so the answer breaks its words where the field broke them and the rows under it stand still.
 *  An answer whose field this page never drew keeps none. */
export function keptRoomOf(
  askId: string
): { readonly [KEPT_ROOM]: ""; readonly style: CSSProperties } | undefined {
  const room = keptRooms.get(askId);
  return room === undefined
    ? undefined
    : { [KEPT_ROOM]: "", style: { [ACTIONS_ROOM]: `${room}px` } as CSSProperties };
}

/** A wide tree hangs Reply and Answer from the label's column, on the field's last line, and
 *  they reach back over the field's column; the field keeps that much room on its right, so the
 *  buttons take every press and cover no words. A narrow tree draws them on the label's line,
 *  above the field, and the field keeps none. The room is read while the buttons show their own
 *  words: a busy word ("Sending…") is wider, and the field keeps its lines while a send runs.
 *  The room stays known for the ask, so the answer that takes the field's place keeps it too. */
export function keepActionsRoom(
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
                ACTIONS_ROOM_GAP_PX
            )
          );
    if (actions !== null) {
      if (next > 0) keptRooms.set(askId, next);
      else keptRooms.delete(askId);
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
