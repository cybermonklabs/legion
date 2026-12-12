import { useLayoutEffect, useRef } from "react";

/** The modal margin's cleanup-time veto, leaving the saved-opener algorithm in foundation Dialog.
 *  Explicit closes and reader navigation are the caller's facts. A viewport that actually
 *  crosses the modal breakpoint is the window's act, not a box resizing or a stored preference;
 *  see the module doc of `packages/design/src/components/focus-place.ts`. */
export function useMarginDialogReturn(
  open: boolean,
  query: string,
  readerClosed: () => boolean
): () => undefined | null {
  const viewport = useRef({ height: window.innerHeight, width: window.innerWidth });
  useLayoutEffect(() => {
    if (open) viewport.current = { height: window.innerHeight, width: window.innerWidth };
  });
  return () => {
    const resized =
      !window.matchMedia(query).matches &&
      (window.innerWidth !== viewport.current.width ||
        window.innerHeight !== viewport.current.height);
    return readerClosed() || resized ? undefined : null;
  };
}
