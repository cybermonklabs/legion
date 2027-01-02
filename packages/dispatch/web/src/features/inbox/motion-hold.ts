import { hearPresses } from "@legion/design/ui";
import { type RefObject, useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";

import { refPreviewCardContains, refPreviewOpenedIn } from "../../lib/ref-preview-card";

/** The read a list draws, held back while the pointer travels over it, so a row does not move
 *  under the pointer on the way to a press. `of` is what the hold is over: the view whose rows
 *  these are. A hold is over one subject, so a change of subject ends it at once - the reader
 *  asked for another list, and the one they were pointing at is gone. */
export function useMotionHold<T>(
  data: T,
  root: RefObject<HTMLElement | null>,
  { of, settleMs = 400 }: { of?: unknown; settleMs?: number } = {}
): T {
  const [held, setHeld] = useState<{ readonly data: T } | null>(null);
  const shown = held === null ? data : held.data;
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
    movingNow.current = true;
    setHeld({ data: drawn.current });
  }, []);
  const release = useCallback(() => {
    if (!pressed.current) return;
    pressed.current = false;
    timer.current = window.setTimeout(stopMoving, 0);
  }, [stopMoving]);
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

  // biome-ignore lint/correctness/useExhaustiveDependencies: `of` is the trigger: another subject drops the hold the last one left, and the reset reads only a ref and the setter
  useLayoutEffect(() => {
    movingNow.current = false;
    setHeld(null);
  }, [of]);

  useLayoutEffect(() => {
    drawn.current = shown;
  }, [shown]);
  return shown;
}
