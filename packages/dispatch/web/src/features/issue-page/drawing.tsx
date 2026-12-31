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
import { abortOnReaderAct, claimUnacted } from "../../components/reader-acts";
import { focusOnDocument, isPageMainFocus, watchPageMainLandings } from "../shell/roving";
import { useFollowing } from "./slots/following";
import { nodeRowSelectorOf } from "./tree-focus";

type Placing = "address" | "outline";

interface RedrawSurface {
  readonly ref: RefObject<HTMLElement | null>;
  readonly refuse: () => void;
  readonly landsSavedRow: (left: HTMLElement) => boolean;
}

interface Redraw {
  readonly acts: AbortController;
  readonly surfaces: readonly RedrawSurface[];
  claimed?: RedrawSurface;
  saved?: { readonly surface: RedrawSurface; readonly row: HTMLElement };
}

const Drawings = createContext<{
  readonly count: number;
  readonly claim: (
    surface: RedrawSurface,
    placing: Placing
  ) => { readonly until: AbortSignal; readonly row: HTMLElement | undefined } | undefined;
  readonly watch: (surface: RedrawSurface) => (() => void) | undefined;
}>({ count: 0, claim: () => undefined, watch: () => undefined });

function isShown(surface: Element | null): boolean {
  return surface !== null && surface.closest("[hidden]") === null;
}

function addressedSurface(surfaces: readonly RedrawSurface[]): HTMLElement | undefined {
  return (
    surfaces.find((surface) => surface.ref.current?.hasAttribute("data-address-reveal"))?.ref
      .current ?? undefined
  );
}

function rowNeedsReveal(left: HTMLElement): boolean {
  if (!left.matches("[data-node-row]")) return false;
  const outline = left.closest<HTMLElement>("[data-address-reveal]");
  const target = outline?.dataset.addressReveal;
  return target !== undefined && outline?.querySelector(nodeRowSelectorOf(target)) === null;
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
  const drawnBefore = useRef(false);
  const pending = useRef<Redraw | undefined>(undefined);
  const watching = useRef(new Set<RedrawSurface>());
  const watch = useCallback((surface: RedrawSurface) => {
    const registered = watching.current;
    registered.add(surface);
    return () => {
      registered.delete(surface);
      const draw = pending.current;
      if (draw?.claimed === surface) draw.acts.abort();
    };
  }, []);
  const claim = useCallback((surface: RedrawSurface, placing: Placing) => {
    const draw = pending.current;
    if (draw === undefined || draw.claimed !== undefined || draw.acts.signal.aborted) return;
    const active = draw.surfaces.filter(
      (item) => watching.current.has(item) && isShown(item.ref.current)
    );
    if (!active.includes(surface)) return;
    const addressed = addressedSurface(active);
    if (placing === "address" ? addressed !== surface.ref.current : addressed !== undefined) return;
    draw.claimed = surface;
    return {
      until: draw.acts.signal,
      row: draw.saved?.surface === surface ? draw.saved.row : undefined,
    };
  }, []);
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
  useLayoutEffect(() => {
    if (!drawnBefore.current) {
      drawnBefore.current = true;
      return;
    }
    const left = held.current;
    const registered = watching.current;
    const surfaces = [...registered].filter((surface) => isShown(surface.ref.current));
    const shared = surfaces.length > 0;
    if (!shared && (left?.isConnected !== true || rowNeedsReveal(left))) return;

    const acts = abortOnReaderAct(shared ? () => reportRefusal() : undefined);
    const draw: Redraw = { acts, surfaces };
    function reportRefusal(): void {
      if (draw.claimed !== undefined) return;
      for (const surface of surfaces) {
        if (registered.has(surface) && isShown(surface.ref.current)) surface.refuse();
      }
    }
    const refuse = (): void => {
      acts.abort();
      if (shared) reportRefusal();
    };
    let shellLanded = false;
    let restoring = false;
    if (shared) {
      watchPageMainLandings((main) => {
        if (main !== page.current) return;
        shellLanded = document.activeElement === main;
        if (!shellLanded && !focusOnDocument()) refuse();
      }, acts.signal);
    }
    const stop = (event: FocusEvent): void => {
      if (shared) {
        const into = event.type === "focusout" ? event.relatedTarget : event.target;
        if (into instanceof Node && isPageMainFocus(into)) return;
        if (into === left && (event.type === "focusin" || restoring)) return;
        if (event.type === "focusout" && into === null && document.activeElement === event.target) {
          return;
        }
      }
      refuse();
    };
    for (const type of ["focusin", "focusout"] as const) {
      window.addEventListener(type, stop, { capture: true, signal: acts.signal });
    }
    const frame = requestAnimationFrame(() => {
      if (shared ? acts.signal.aborted : !claimUnacted(acts)) return;
      const main = page.current;
      if (shared && !focusOnDocument()) {
        if (document.activeElement !== main) {
          refuse();
          return;
        }
        if (!shellLanded) {
          acts.abort();
          return;
        }
      }
      const active = surfaces.filter(
        (surface) => registered.has(surface) && isShown(surface.ref.current)
      );
      if (shared && active.length === 0) {
        acts.abort();
        return;
      }
      if (left?.isConnected === true) {
        const addressed = addressedSurface(active);
        const saved =
          addressed === undefined
            ? active.find(
                (surface) => surface.ref.current?.contains(left) && surface.landsSavedRow(left)
              )
            : undefined;
        if (saved !== undefined) {
          draw.saved = { surface: saved, row: left };
        } else if (
          addressed === undefined ||
          (addressed.contains(left) && !left.matches("[data-node-row]"))
        ) {
          restoring = true;
          try {
            left.focus({ preventScroll: true });
          } finally {
            restoring = false;
          }
          if (document.activeElement === left) acts.abort();
        }
      }
      if (!shared || acts.signal.aborted) return;
      pending.current = draw;
      setCount((drawn) => drawn + 1);
    });
    return () => {
      cancelAnimationFrame(frame);
      acts.abort();
    };
  }, [page]);
  const drawing = useMemo(() => ({ claim, count, watch }), [claim, count, watch]);
  return <Drawings.Provider value={drawing}>{children}</Drawings.Provider>;
}

export function useRedrawLanding(
  surface: RefObject<HTMLElement | null>,
  placing: Placing | undefined,
  land: (until: AbortSignal, savedRow: HTMLElement | undefined) => void,
  refuse: (() => void) | undefined,
  landsSavedRow?: (left: HTMLElement) => boolean
): void {
  const { claim, count, watch } = useContext(Drawings);
  const following = useFollowing();
  const registration = useRef<RedrawSurface | undefined>(undefined);
  const callbacks = useRef({ refuse, landsSavedRow });
  useLayoutEffect(() => {
    callbacks.current = { refuse, landsSavedRow };
  }, [refuse, landsSavedRow]);
  const enabled = refuse !== undefined;
  // biome-ignore lint/correctness/useExhaustiveDependencies: a new visit replaces the registration and aborts its claim
  useLayoutEffect(() => {
    if (!enabled) return;
    const owner = {
      ref: surface,
      refuse: () => callbacks.current.refuse?.(),
      landsSavedRow: (left: HTMLElement) => callbacks.current.landsSavedRow?.(left) === true,
    };
    registration.current = owner;
    const unwatch = watch(owner);
    return () => {
      registration.current = undefined;
      unwatch?.();
    };
  }, [enabled, following, surface, watch]);
  const last = useRef(count);
  useEffect(() => {
    const owner = registration.current;
    if (last.current === count || placing === undefined || owner === undefined) return;
    const landing = claim(owner, placing);
    if (landing === undefined) return;
    last.current = count;
    land(landing.until, landing.row);
  }, [claim, count, land, placing]);
}
