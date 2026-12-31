import { type ReactNode, type RefObject, useEffect, useLayoutEffect, useRef } from "react";
import { abortOnReaderAct, claimUnacted } from "../../components/reader-acts";
import { nodeRowSelectorOf } from "./tree-focus";

export function PageDrawings({
  children,
  navigationTrigger,
  page,
}: {
  children: ReactNode;
  navigationTrigger?: RefObject<HTMLButtonElement | null>;
  page: RefObject<HTMLElement | null>;
}): ReactNode {
  const held = useRef<HTMLElement | null>(null);
  const drawnBefore = useRef(false);
  useEffect(() => {
    const main = page.current;
    if (main === null) return;
    const note = (event: FocusEvent): void => {
      const taken = event.target;
      // The navigation drawer gives focus back to its own button.
      if (taken instanceof HTMLElement && taken !== main && taken !== navigationTrigger?.current) {
        held.current = taken;
      }
    };
    main.addEventListener("focusin", note);
    return () => main.removeEventListener("focusin", note);
  }, [navigationTrigger, page]);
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
      outline?.querySelector(nodeRowSelectorOf(target)) === null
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
