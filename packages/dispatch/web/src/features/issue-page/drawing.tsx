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
import { READER_ACTS } from "../../components/reader-acts";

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
/** Which placing a drawing belongs to. The page decides this from the address it is at and from
 *  what it draws, so the order in which effects run cannot change the answer. */
export type Placing = "address" | "foot" | "stage";

interface Drawing {
  /** Counts the drawings the page could not give a control back for, so a destination places. */
  readonly count: number;
  /** Takes this drawing's one placing for a caller whose placing it is, answering the signal that
   *  ends it when the reader acts; null where the placing is not the caller's. */
  readonly claim: (placing: Placing) => AbortSignal | null;
  /** An addressed destination says whether its item is still loading, drawn, or confirmed gone. */
  readonly report: (destination: symbol, state: AddressState | undefined) => void;
}

/** What an addressed destination knows of its item. */
export type AddressState = "pending" | "ready" | "missing";

const Drawings = createContext<Drawing>({ claim: () => null, count: 0, report: () => {} });

/** Whose placing a drawing is when no address owns it: a page that draws no row leaves it to a foot
 *  it renders; otherwise the stage owns it. */
function fallbackOf(page: HTMLElement | null): Placing {
  if (page === null) return "stage";
  const drawsRow = page.querySelector("[data-node-row]") !== null;
  const drawsFoot = page.querySelector("[data-decisions-foot] button") !== null;
  return !drawsRow && drawsFoot ? "foot" : "stage";
}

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
  const ends = useRef<AbortController | undefined>(undefined);
  const hiding = useRef(false);
  const abandoned = useRef(false);
  const askedFallback = useRef(false);
  const addresses = useRef(new Map<symbol, AddressState>());
  useEffect(() => {
    const main = page.current;
    if (main === null) return;
    const note = (event: FocusEvent): void => {
      const taken = event.target;
      if (!(taken instanceof HTMLElement) || taken === main) return;
      held.current = taken;
      abandoned.current = false;
    };
    // A blur the reader makes to nowhere, from a control the page still draws, is a choice to
    // hold no place: no later drawing may put them anywhere. The focus a hidden page sheds is not
    // that choice, and neither is a control the page takes away.
    const left = (event: FocusEvent): void => {
      if (hiding.current || event.relatedTarget !== null) return;
      if ((event.target as Node | null)?.isConnected !== true) return;
      held.current = null;
      abandoned.current = true;
    };
    main.addEventListener("focusin", note);
    main.addEventListener("focusout", left);
    return () => {
      main.removeEventListener("focusin", note);
      main.removeEventListener("focusout", left);
    };
  }, [page]);
  const take = useCallback((): AbortSignal | null => {
    if (spent.current) return null;
    spent.current = true;
    return ends.current?.signal ?? null;
  }, []);
  const claim = useCallback(
    (placing: Placing): AbortSignal | null => {
      if (spent.current) return null;
      const states = [...addresses.current.values()];
      if (placing === "address") return states.includes("ready") ? take() : null;
      // An address still loading, or drawn, owns this drawing; only a confirmed absence lets go.
      if (states.some((state) => state !== "missing")) return null;
      return fallbackOf(page.current) === placing ? take() : null;
    },
    [page, take]
  );
  const report = useCallback((destination: symbol, state: AddressState | undefined) => {
    if (state === undefined) addresses.current.delete(destination);
    else addresses.current.set(destination, state);
    // The fallback asked while the address was loading and was refused; once every address is
    // confirmed gone, it is asked again.
    const states = [...addresses.current.values()];
    if (askedFallback.current && !spent.current && states.every((each) => each === "missing")) {
      setCount((drawn) => drawn + 1);
    }
  }, []);
  useLayoutEffect(() => {
    // The layout effects go when the shell hides the page, so their cleanup marks the hide.
    const hidden = (): void => {
      hiding.current = true;
    };
    if (!drawnBefore.current) {
      drawnBefore.current = true;
      return hidden;
    }
    hiding.current = false;
    if (abandoned.current) return hidden;
    const left = held.current;
    spent.current = false;
    askedFallback.current = false;
    const watch = new AbortController();
    ends.current = watch;
    const end = (): void => {
      spent.current = true;
      watch.abort();
    };
    const acted = (event: Event): void => {
      // The focus the page gives back is not the reader acting, so it is let through.
      if (event.type === "focusin" && event.target === left) return;
      // An element the page took away sheds its focus: that is a removal, not a blur.
      if (event.type === "focusout" && (event.target as Node | null)?.isConnected !== true) return;
      // A reader who left the page's controls keeps no place in it for a later drawing.
      if (event.type === "focusout") held.current = null;
      end();
    };
    for (const act of ["focusin", "focusout", ...READER_ACTS]) {
      window.addEventListener(act, acted, { capture: true, signal: watch.signal });
    }
    const frame = requestAnimationFrame(() => {
      if (spent.current) return;
      if (left?.isConnected === true) left.focus({ preventScroll: true });
      if (left !== null && document.activeElement === left) {
        end();
        return;
      }
      // The watch stays armed through the placing it asks for, which carries its signal.
      askedFallback.current = true;
      setCount((drawn) => drawn + 1);
    });
    // A drawing after this one supersedes it: its frame and its watch go with it.
    return () => {
      cancelAnimationFrame(frame);
      watch.abort();
      spent.current = true;
      hiding.current = true;
    };
  }, []);
  const drawing = useMemo(() => ({ claim, count, report }), [claim, count, report]);
  return <Drawings.Provider value={drawing}>{children}</Drawings.Provider>;
}

/** Counts the drawings whose focus a destination must place itself. */
export function useDrawing(): number {
  return useContext(Drawings).count;
}

/** Takes the drawing's one placing for a destination whose placing it is, answering the signal
 *  that ends it, or null. Read as the placing runs: the reader may have acted since the drawing
 *  was counted. */
export function useDrawingClaim(): (placing: Placing) => AbortSignal | null {
  return useContext(Drawings).claim;
}

/** Reports an addressed destination's item to the page for as long as the caller is drawn. */
export function useAddressReport(state: AddressState | undefined): void {
  const { report } = useContext(Drawings);
  const destination = useRef(Symbol("address"));
  useLayoutEffect(() => {
    report(destination.current, state);
  }, [report, state]);
  useLayoutEffect(() => {
    const own = destination.current;
    return () => report(own, undefined);
  }, [report]);
}
