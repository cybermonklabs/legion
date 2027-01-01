import { type ReactNode, useCallback, useLayoutEffect, useRef } from "react";

import { clampMarginWidth, useMarginWidth } from "../margin/margin-width";
import { useMarginDrawer } from "./margin-slot";

export const DOCK_TOP_PROPERTY = "--issue-dock-top";

export const DOCKED_DRAWER_HEIGHT = `max(0px, calc(100dvh - max(var(--issue-identity-height, 0px), var(${DOCK_TOP_PROPERTY}, 0px))))`;

export function DrawerDock({ onDock }: { onDock: (dock: HTMLElement | null) => void }): ReactNode {
  const box = useRef<HTMLDivElement | null>(null);
  const hold = useCallback(
    (element: HTMLDivElement | null) => {
      box.current = element;
      onDock(element);
    },
    [onDock]
  );
  useDockTop(box);
  const open = useMarginDrawer()?.open === true;
  const [width] = useMarginWidth();
  // The drawer that fills the dock is loaded after the page, so the dock takes its width first.
  return (
    <div
      className="hidden shrink-0 self-stretch min-[1280px]:block"
      data-details-dock=""
      ref={hold}
      style={open ? { width: `${clampMarginWidth(width)}px` } : undefined}
    />
  );
}

function useDockTop(box: { readonly current: HTMLElement | null }): void {
  useLayoutEffect(() => {
    const dock = box.current;
    const row = dock?.parentElement;
    if (dock == null || row == null) return;
    let lastTop: number | undefined;
    const measure = () => {
      const top = Math.max(0, row.getBoundingClientRect().top);
      if (top === lastTop) return;
      lastTop = top;
      dock.style.setProperty(DOCK_TOP_PROPERTY, `${top}px`);
    };
    const sizes = new ResizeObserver(measure);
    const issuePage = row.closest("[data-issue-page]");
    if (issuePage !== null) sizes.observe(issuePage);
    window.addEventListener("scroll", measure, { passive: true });
    window.addEventListener("resize", measure);
    measure();
    return () => {
      sizes.disconnect();
      window.removeEventListener("scroll", measure);
      window.removeEventListener("resize", measure);
      dock.style.removeProperty(DOCK_TOP_PROPERTY);
    };
  }, [box]);
}
