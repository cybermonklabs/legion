import { READER_ACTS } from "../../components/reader-acts";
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
 * One drawing carries one placing. The page gives back the control the reader was on, whatever
 * drew it, and a destination places its own only where that control can no longer take the focus.
 * The reader's own act ends the placing: a press, a move to another control, or a blur they made
 * themselves. A remount that is not a drawing - the margin changing its host, say - places
 * nothing, because no drawing was counted for it.
 */
interface Drawing {
  /** Counts the drawings the page could not give a control back for, so a destination places. */
  readonly count: number;
  /** Takes this drawing's one placing, or answers false where it is spent or the reader acted. */
  readonly claim: () => boolean;
}

const Drawings = createContext<Drawing>({ count: 0, claim: () => false });

export function PageDrawings({
  children,
  page,
}: {
  children: ReactNode;
  page: RefObject<HTMLElement | null>;
}): ReactNode {
  const [count, setCount] = useState(0);
  const held = useRef<HTMLElement | null>(null);
  const spent = useRef(true);
  const drawnBefore = useRef(false);
  useEffect(() => {
    const main = page.current;
    if (main === null) return;
    const note = (event: FocusEvent): void => {
      const taken = event.target;
      if (taken instanceof HTMLElement && taken !== main) held.current = taken;
    };
    main.addEventListener("focusin", note);
    return () => main.removeEventListener("focusin", note);
  }, [page]);
  const claim = useCallback(() => {
    if (spent.current) return false;
    spent.current = true;
    return true;
  }, []);
  useLayoutEffect(() => {
    if (!drawnBefore.current) {
      drawnBefore.current = true;
      return;
    }
    const left = held.current;
    spent.current = false;
    const ends = new AbortController();
    const end = (): void => {
      spent.current = true;
      ends.abort();
    };
    const acted = (event: Event): void => {
      // A move the reader made to another control, or a blur of their own, ends this drawing's
      // placing. The focus the page gives back is not the reader acting, so it is let through.
      if (event.type === "focusin" && event.target === left) return;
      end();
    };
    for (const act of ["focusin", "focusout", ...READER_ACTS]) {
      window.addEventListener(act, acted, { capture: true, signal: ends.signal });
    }
    const frame = requestAnimationFrame(() => {
      if (spent.current) return;
      if (left?.isConnected === true) left.focus({ preventScroll: true });
      if (left !== null && document.activeElement === left) {
        end();
        return;
      }
      // The watch stays armed: a reader who acts between this frame and the placing it asks for
      // still ends that placing, through the claim.
      setCount((drawn) => drawn + 1);
    });
    // A drawing after this one supersedes it: its frame and its watch go with it.
    return () => {
      cancelAnimationFrame(frame);
      ends.abort();
      spent.current = true;
    };
  }, []);
  const drawing = useMemo(() => ({ claim, count }), [claim, count]);
  return <Drawings.Provider value={drawing}>{children}</Drawings.Provider>;
}

/** Counts the drawings whose focus a destination must place itself. */
export function useDrawing(): number {
  return useContext(Drawings).count;
}

/** Answers true once for the drawing a destination is placing for: it is read as the placing
 *  runs, since the reader may have acted since the drawing was counted. */
export function useDrawingClaim(): () => boolean {
  return useContext(Drawings).claim;
}
