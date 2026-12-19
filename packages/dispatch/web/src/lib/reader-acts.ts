/** A key, press, wheel or touch: the reader's own act, which ends the page's own placing of the
 *  focus (see the module doc of `components/focus-place.ts`) and the Inbox's hold of its reading
 *  column at a section (`features/inbox/pane-placement.ts`). */
export const READER_ACTS = ["keydown", "pointerdown", "wheel", "touchstart"] as const;
