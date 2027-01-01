import { takesText } from "../../features/shell/keymap";
import type { ViewportAnchor } from "../../features/shell/ViewportAnchor";
import { pressMadeIn } from "../focus-place";
import { focusWithin } from "./useListFocus";

/** Where the reader's hand is on the page as the list renders: the row under their focus or
 *  pointer unless a hidden part of the page holds it (`ViewportAnchor`'s `interacted`), whether
 *  the focus is in the reading pane, whether it is there in a box that takes text, and whether a
 *  press or key of theirs made in the pane is still armed (`pressMadeIn`). */
export interface PaneHand {
  readonly handId: string | undefined;
  readonly focusInPane: boolean;
  readonly typingInPane: boolean;
  readonly pressInPane: boolean;
}

const NO_HAND: PaneHand = {
  focusInPane: false,
  handId: undefined,
  pressInPane: false,
  typingInPane: false,
};

/** The events after which the hand can stand elsewhere. The store listens where they bubble to
 *  the document, after the list's anchor has taken them on its own root. */
const HAND_EVENTS = ["pointerover", "pointerout", "pointermove", "focusin", "focusout"] as const;

/** The reader's hand over one list, read from the page through React's store hook
 *  (`useSyncExternalStore`): the list's anchor and its reading pane are handed to it by their ref
 *  callbacks as React attaches them, so no render reads a ref, and a move of the pointer or the
 *  focus that changes the hand draws the list again. */
export class PaneHands {
  #anchor: ViewportAnchor | null = null;
  #pane: HTMLElement | null = null;
  #read: PaneHand = NO_HAND;

  /** The list anchor's ref callback. */
  readonly anchorAt = (anchor: ViewportAnchor | null): void => {
    this.#anchor = anchor;
  };

  /** The reading pane's ref callback. */
  readonly paneAt = (pane: HTMLElement | null): void => {
    this.#pane = pane;
  };

  readonly subscribe = (listener: () => void): (() => void) => {
    for (const type of HAND_EVENTS) document.addEventListener(type, listener);
    return () => {
      for (const type of HAND_EVENTS) document.removeEventListener(type, listener);
    };
  };

  readonly read = (): PaneHand => {
    const anchor = this.#anchor?.interacted() ?? null;
    const handId =
      anchor === null || anchor.row.closest("[hidden]") !== null ? undefined : anchor.id;
    const pane = this.#pane;
    const active = document.activeElement;
    const focusInPane = focusWithin(pane);
    const typingInPane = focusInPane && active !== null && takesText(active);
    const pressInPane = pane !== null && pressMadeIn(pane);
    const read = this.#read;
    if (
      read.handId === handId &&
      read.focusInPane === focusInPane &&
      read.typingInPane === typingInPane &&
      read.pressInPane === pressInPane
    ) {
      return read;
    }
    this.#read = { focusInPane, handId, pressInPane, typingInPane };
    return this.#read;
  };
}
