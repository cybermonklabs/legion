import { type ReactNode, type RefObject, useEffect, useLayoutEffect, useRef } from "react";
import { abortOnReaderAct, claimUnacted } from "../../components/reader-acts";
import { nodeRowSelectorOf } from "./tree-focus";

export function PageDrawings({
  children,
  page,
}: {
  children: ReactNode;
  page: RefObject<HTMLElement | null>;
}): ReactNode {
  const held = useRef<HTMLElement | null>(null);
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
  useLayoutEffect(() => {
    if (!drawnBefore.current) {
      drawnBefore.current = true;
      return;
    }
    const left = held.current;
    if (left?.isConnected !== true) return;
    const outline = left.closest<HTMLElement>("[data-address-reveal]");
    const target = outline?.dataset.addressReveal;
    if (
      left.matches("[data-node-row]") &&
      target !== undefined &&
      outline?.closest("[hidden]") === null &&
      outline.querySelector(nodeRowSelectorOf(target)) === null
    ) {
      return;
    }
    const acts = abortOnReaderAct();
    const stop = () => acts.abort();
    for (const type of ["focusin", "focusout"]) {
      window.addEventListener(type, stop, { capture: true, signal: acts.signal });
    }
    const frame = requestAnimationFrame(() => {
      if (claimUnacted(acts) && left.isConnected) left.focus({ preventScroll: true });
    });
    return () => {
      cancelAnimationFrame(frame);
      acts.abort();
    };
  }, []);
  return children;
}
