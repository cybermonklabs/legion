import { type RefObject, useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";

import { hearPresses } from "../issue-page/focus-keeper";
import { refPreviewCardContains, refPreviewOpenedIn } from "../refs/ref-preview-card";

/**
 * Holds list data while a pointer is travelling across the list, until it settles or leaves.
 * A press made during that hold keeps it until its click or interruption, and so does a press
 * made with the pointer at rest while the list shows none of its data yet.
 */
export function useMotionHold<T>(data: T, root: RefObject<HTMLElement | null>, settleMs = 400): T {
  // What a hold keeps: the data the list drew when the hold began, or null while nothing holds.
  // The list draws `data` itself whenever nothing holds, so a refetch with the pointer at rest
  // draws the list once, with no state of the hold's own to catch up with it in a second render.
  const [held, setHeld] = useState<{ readonly data: T } | null>(null);
  const shown = held === null ? data : held.data;
  /** What the list drew at its last commit: what a hold that begins now keeps. */
  const drawn = useRef(shown);
  const movingNow = useRef(false);
  const pressed = useRef(false);
  const timer = useRef<number | undefined>(undefined);
  const attached = useRef<HTMLElement | null>(null);

  const stopMoving = useCallback(() => {
    window.clearTimeout(timer.current);
    timer.current = undefined;
    if (pressed.current) return;
    if (!movingNow.current) return;
    movingNow.current = false;
    setHeld(null);
  }, []);
  const move = useCallback(() => {
    window.clearTimeout(timer.current);
    if (pressed.current) return;
    if (!movingNow.current) {
      movingNow.current = true;
      setHeld({ data: drawn.current });
    }
    timer.current = window.setTimeout(stopMoving, settleMs);
  }, [settleMs, stopMoving]);
  const press = useCallback(() => {
    if (!movingNow.current && drawn.current !== undefined) return;
    pressed.current = true;
    window.clearTimeout(timer.current);
    if (movingNow.current) return;
    // A pointer at rest holds nothing, but a press made before the list's first answer holds
    // that answer through its click: drawn under the press, it can draw every row at once - the
    // Inbox then takes its first row by itself and opens the reading column - and the release
    // lands on what took the pressed row's place, so the click selects nothing.
    movingNow.current = true;
    setHeld({ data: drawn.current });
  }, []);
  const release = useCallback(() => {
    if (!pressed.current) return;
    pressed.current = false;
    // The press reader can finish in click capture, before the target's handler, and a mouse
    // pointerup precedes its click. Adopt in the next task so neither can move the pressed row
    // before its handlers run. An interruption uses the same deferred adoption.
    timer.current = window.setTimeout(stopMoving, 0);
  }, [stopMoving]);
  /**
   * The pointer crossed the list's edge. Moving onto the hover card the list's own content
   * opened is not leaving it: a reference in a row opens a card that is `fixed` over the page
   * and outside the list (`features/refs/RefPreview.tsx`), so a pointer at rest has the card
   * appear under it and its next move lands inside the card, which the list hears as
   * `pointerleave`. Dropping the hold there moves the row the reader is reading at the next
   * refetch, and the reader left nothing. Nothing more is heard from a pointer over the card -
   * the card is no child of this root - so the settle timer is what ends the hold then, exactly
   * as it does for a pointer that simply stopped; a pointer leaving for anywhere else still
   * ends it here and now.
   */
  const leave = useCallback(
    (event: PointerEvent) => {
      const node = event.currentTarget;
      if (
        node instanceof Element &&
        refPreviewCardContains(event.relatedTarget) &&
        refPreviewOpenedIn(node)
      ) {
        return;
      }
      stopMoving();
    },
    [stopMoving]
  );

  useEffect(() => {
    const node = root.current;
    const previous = attached.current;
    if (node === previous) return;
    previous?.removeEventListener("pointermove", move);
    previous?.removeEventListener("pointerleave", leave);
    previous?.removeEventListener("pointerdown", press);
    if (previous !== null) {
      pressed.current = false;
      stopMoving();
    }
    node?.addEventListener("pointermove", move);
    node?.addEventListener("pointerleave", leave);
    node?.addEventListener("pointerdown", press);
    attached.current = node;
  });

  useEffect(() => {
    const stopHearing = hearPresses(
      document,
      () => undefined,
      () => release()
    );
    // A mouse can end outside the list without a click. A touch still owes its compatibility
    // mousedown and click after pointerup, so the shared press reader ends that press.
    const pointerUp = (event: PointerEvent) => {
      if (event.pointerType !== "touch") release();
    };
    window.addEventListener("pointerup", pointerUp);
    return () => {
      window.clearTimeout(timer.current);
      stopHearing();
      window.removeEventListener("pointerup", pointerUp);
      attached.current?.removeEventListener("pointermove", move);
      attached.current?.removeEventListener("pointerleave", leave);
      attached.current?.removeEventListener("pointerdown", press);
      attached.current = null;
    };
  }, [leave, move, press, release]);

  useLayoutEffect(() => {
    drawn.current = shown;
  }, [shown]);
  return shown;
}
