import { useLayoutEffect, useRef, useState } from "react";

/**
 * Which drawing of the page the caller is in, counted from 0 at its mount and one more for each
 * drawing after it.
 *
 * The shell draws one Suspense fallback while a route's code loads (`app.tsx`), which hides the
 * page the reader is leaving instead of taking it away, and draws it again where they come back
 * to it before that code arrives. The page is not mounted again there, and the browser has
 * dropped the focus of the row it had while it was hidden, so a landing that is placed once for
 * the mount places nothing for the reader who came back. Each landing of the page reads this
 * instead: a drawing of its own opens a landing of its own.
 *
 * React makes the layout effects of a tree again as it draws that tree again, and makes no
 * passive effect again, so a layout effect is what tells the page that it is drawn again.
 */
export function useDrawing(): number {
  const [drawing, setDrawing] = useState(0);
  const drawnBefore = useRef(false);
  useLayoutEffect(() => {
    if (!drawnBefore.current) {
      drawnBefore.current = true;
      return;
    }
    setDrawing((count) => count + 1);
  }, []);
  return drawing;
}
