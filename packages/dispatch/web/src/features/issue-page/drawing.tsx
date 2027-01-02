import { type ReactNode, type RefObject, useEffect, useLayoutEffect, useRef } from "react";
import { abortOnReaderAct, claimUnacted } from "../../components/reader-acts";
import { nodeRowSelectorOf } from "./tree-focus";

function hasAddressedRow(control: HTMLElement): boolean {
  const outline = control.closest<HTMLElement>("[data-address-reveal]");
  const target = outline?.dataset.addressReveal;
  return (
    !control.matches("[data-node-row]") ||
    target === undefined ||
    outline?.querySelector(nodeRowSelectorOf(target)) !== null
  );
}

export function PageDrawings({
  children,
  drawerDeparture,
  navigationTrigger,
  page,
}: {
  children: ReactNode;
  drawerDeparture: RefObject<HTMLButtonElement | null>;
  navigationTrigger: RefObject<HTMLButtonElement | null>;
  page: RefObject<HTMLElement | null>;
}): ReactNode {
  const held = useRef<HTMLElement | null>(null);
  const beforeNavigation = useRef<HTMLElement | null>(null);
  const openerOnDeparture = useRef<HTMLButtonElement | null>(null);
  const drawnBefore = useRef(false);
  useEffect(() => {
    const main = page.current;
    if (main === null) return;
    const note = (event: FocusEvent): void => {
      const taken = event.target;
      if (!(taken instanceof HTMLElement) || taken === main) return;
      if (taken !== navigationTrigger.current) beforeNavigation.current = taken;
      held.current = taken;
    };
    main.addEventListener("focusin", note);
    return () => main.removeEventListener("focusin", note);
  }, [navigationTrigger, page]);
  useLayoutEffect(
    () => () => {
      if (drawerDeparture.current !== null) openerOnDeparture.current = drawerDeparture.current;
    },
    [drawerDeparture]
  );
  useLayoutEffect(() => {
    if (!drawnBefore.current) {
      drawnBefore.current = true;
      return;
    }
    const left = held.current;
    const departedThrough = openerOnDeparture.current;
    const before = left === departedThrough ? beforeNavigation.current : null;
    if (departedThrough !== null) {
      queueMicrotask(() => {
        if (openerOnDeparture.current === departedThrough) openerOnDeparture.current = null;
      });
    }
    const restoreHeld = left?.isConnected === true && hasAddressedRow(left);
    if (before === null && !restoreHeld) return;
    const acts = abortOnReaderAct();
    const stop = () => acts.abort();
    for (const type of ["focusin", "focusout"]) {
      window.addEventListener(type, stop, { capture: true, signal: acts.signal });
    }
    const frame = requestAnimationFrame(() => {
      if (!claimUnacted(acts)) return;
      if (before !== null && page.current?.contains(before) && hasAddressedRow(before)) {
        const active = document.activeElement;
        before.focus({ preventScroll: true });
        if (document.activeElement === before || document.activeElement !== active) return;
      }
      if (restoreHeld && left.isConnected) left.focus({ preventScroll: true });
    });
    return () => {
      cancelAnimationFrame(frame);
      acts.abort();
    };
  }, [page]);
  return children;
}
