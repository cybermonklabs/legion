import {
  createContext,
  type ReactNode,
  type RefObject,
  useContext,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { focusIsLoose } from "../shell/roving";

/**
 * The shell draws one Suspense fallback while a route's code loads (`app.tsx`), which hides the
 * page the reader is leaving instead of taking it away, and draws the same tree again where they
 * come back to it before that code arrives. React makes the layout effects of that tree again and
 * makes no passive effect again, so the tree keeps everything it held, and the browser has dropped
 * the focus of what it held.
 *
 * What the reader left is theirs: a page drawn again gives the focus back to the control they
 * were on - a control of the page, or one of the shell they had gone on to - where it is still
 * drawn and nothing else holds it. The page places its own focus again
 * only where that control has gone, and `useDrawing` counts those drawings: each is an opening of
 * its own for every landing of the page.
 *
 * The focus is given back a frame after the drawing because the shell lands the reader on the
 * page's main element at each page change (`app.tsx`), which is the frame's starting point and
 * which `focusIsLoose` reads as nobody's.
 */
const Drawings = createContext(0);

export function PageDrawings({
  children,
  page,
}: {
  children: ReactNode;
  /** The element the page is drawn in. The focus it takes at each page change is the shell's
   *  landing and nobody's place, so it is the one element this keeps nothing for. */
  page: RefObject<HTMLElement | null>;
}): ReactNode {
  const [drawing, setDrawing] = useState(0);
  const held = useRef<HTMLElement | null>(null);
  const drawnBefore = useRef(false);
  const asked = useRef<number | undefined>(undefined);
  useEffect(() => {
    const note = (event: FocusEvent): void => {
      const taken = event.target;
      if (taken instanceof HTMLElement && taken !== page.current) held.current = taken;
    };
    window.addEventListener("focusin", note, true);
    return () => {
      window.removeEventListener("focusin", note, true);
      if (asked.current !== undefined) cancelAnimationFrame(asked.current);
    };
  }, [page]);
  useLayoutEffect(() => {
    if (!drawnBefore.current) {
      drawnBefore.current = true;
      return;
    }
    const left = held.current;
    asked.current = requestAnimationFrame(() => {
      asked.current = undefined;
      if (left !== null && left.isConnected && focusIsLoose(left)) {
        left.focus();
        return;
      }
      setDrawing((count) => count + 1);
    });
  }, []);
  return <Drawings.Provider value={drawing}>{children}</Drawings.Provider>;
}

/** Which drawing of the page the caller is in: 0 until a drawing whose focus the page must place
 *  itself, and one more for each after it (`PageDrawings`). */
export function useDrawing(): number {
  return useContext(Drawings);
}
