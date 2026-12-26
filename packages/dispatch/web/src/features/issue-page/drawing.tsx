import {
  createContext,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

/**
 * The shell hides the page the reader leaves under its one Suspense fallback while a route's code
 * loads (`app.tsx`), and draws the same tree again where they come back before that code arrives.
 * The tree is not mounted again, so nothing placed once for the mount runs again, and the browser
 * has dropped the focus of what the tree held.
 *
 * What the reader left is theirs, so the focus goes back to the control they were on. The page
 * places its own focus only where that control can no longer take it, and only while nobody has
 * placed one since: the shell's landing on its main element is the one focus that is nobody's.
 * The wait of a frame is that landing's: the shell makes it after this tree is drawn.
 */
interface Drawing {
  readonly count: number;
  /** Whether the focus is still nobody's: on the document, or on the shell's own landing. */
  readonly unplaced: () => boolean;
}

const Drawings = createContext<Drawing>({ count: 0, unplaced: () => true });

export function PageDrawings({
  children,
  page,
}: {
  children: ReactNode;
  page: RefObject<HTMLElement | null>;
}): ReactNode {
  const [count, setCount] = useState(0);
  const held = useRef<HTMLElement | null>(null);
  const drawnBefore = useRef(false);
  const alive = useRef(true);
  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
    };
  }, []);
  const unplaced = useCallback(() => {
    const active = document.activeElement;
    return active === null || active === document.body || active === page.current;
  }, [page]);
  useEffect(() => {
    const main = page.current;
    if (main === null) return;
    const note = (event: FocusEvent): void => {
      const taken = event.target;
      if (taken instanceof HTMLElement && taken !== main) held.current = taken;
    };
    // The listener is the page's own, not the window's: a focus the reader moves to a control of
    // the shell is kept by the `unplaced` guard, which places nothing while the focus is not the
    // page's, so the page need remember only the controls it draws.
    main.addEventListener("focusin", note);
    return () => main.removeEventListener("focusin", note);
  }, [page]);
  useLayoutEffect(() => {
    if (!drawnBefore.current) {
      drawnBefore.current = true;
      return;
    }
    const left = held.current;
    const frame = requestAnimationFrame(() => {
      if (!unplaced()) return;
      if (left?.isConnected === true) left.focus({ preventScroll: true });
      if (left !== null && document.activeElement === left) return;
      if (alive.current) setCount((drawn) => drawn + 1);
    });
    // A hiding before the frame comes cancels it, so only the latest drawing places a focus.
    return () => cancelAnimationFrame(frame);
  }, [unplaced]);
  const drawing = useMemo(() => ({ count, unplaced }), [count, unplaced]);
  return <Drawings.Provider value={drawing}>{children}</Drawings.Provider>;
}

/** The drawings whose focus the page places itself: 0 at the mount, one more for each
 *  (`PageDrawings`). */
export function useDrawing(): number {
  return useContext(Drawings).count;
}

/** Whether a focus the page places now would take nobody's: a placing that waits for a drawing
 *  reads this as it runs, since the reader may have moved since that drawing. */
export function useFocusUnplaced(): () => boolean {
  return useContext(Drawings).unplaced;
}
