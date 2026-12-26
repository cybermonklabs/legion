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
 * loads (`app.tsx`), and draws that same tree again where they come back before the code arrives.
 * Nothing placed once for a mount runs again there, and the browser has dropped the focus of what
 * the tree held.
 *
 * What the reader left is theirs, so the focus goes back to the control they were on, and the
 * page places its own only where that control can no longer take it. The wait of a frame is the
 * shell's landing on its main element, which it makes after this tree is drawn, and which is why
 * that element counts as nobody's focus.
 */
interface Drawing {
  readonly count: number;
  /** Whether the focus is nobody's: the document's, or the shell's landing on its main. */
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

/** Counts the drawings whose focus the page must place itself. */
export function useDrawing(): number {
  return useContext(Drawings).count;
}

/** Read as a placing runs, not as it is scheduled: the reader may have moved since. */
export function useFocusUnplaced(): () => boolean {
  return useContext(Drawings).unplaced;
}
