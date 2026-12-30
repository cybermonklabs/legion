import type { Popover } from "@base-ui/react/popover";
import { useLayoutEffect, useRef, useState } from "react";
import { panelWithin } from "./layers";
import { scrollPanelToShow } from "./panel-scroll";
import { hearPresses } from "./presses";

type Anchor = Popover.Positioner.Props["anchor"];

function anchorElement(positioner: HTMLElement, anchor: Anchor): Element | null {
  if (anchor === undefined || anchor === null) {
    const popup = panelWithin(positioner)?.id;
    return popup ? document.querySelector(`[aria-controls~="${CSS.escape(popup)}"]`) : null;
  }
  const given = typeof anchor === "function" ? anchor() : anchor;
  const place = given !== null && "current" in given ? given.current : given;
  return place instanceof Element ? place : (place?.contextElement ?? null);
}

export function useAnchorWatch(
  positioner: HTMLElement | null,
  open: boolean,
  anchor: Anchor,
  close: () => void
) {
  const [out, setOut] = useState(false);
  const latest = useRef({ anchor, close });
  latest.current = { anchor, close };
  useLayoutEffect(() => {
    if (positioner === null || !open) return;
    const watched = anchorElement(positioner, latest.current.anchor);
    if (watched === null) return;
    const follow = () => {
      const { bottom, left, right, top } = watched.getBoundingClientRect();
      const { innerHeight, innerWidth } = window;
      setOut(bottom <= 0 || top >= innerHeight || right <= 0 || left >= innerWidth);
    };
    const look = () => {
      if (watched.getClientRects().length === 0) latest.current.close();
      else follow();
    };
    const place = new IntersectionObserver(look);
    const size = new ResizeObserver(look);
    place.observe(watched);
    size.observe(watched);
    window.addEventListener("scroll", follow, true);
    return () => {
      place.disconnect();
      size.disconnect();
      window.removeEventListener("scroll", follow, true);
    };
  }, [positioner, open]);
  return out;
}

export function useFocusShown(positioner: HTMLElement | null) {
  useLayoutEffect(() => {
    const popup = positioner && panelWithin(positioner);
    if (popup === null) return;
    let pressing = false;
    let shown: Element | null = null;
    const show = ({ target }: FocusEvent) => {
      shown = !pressing && target instanceof Element && target !== popup ? target : null;
      if (shown !== null) scrollPanelToShow(popup, shown);
    };
    const letGo = () => {
      shown = null;
    };
    const stopPresses = hearPresses(
      document,
      ({ target }) => {
        pressing = target instanceof Node && popup.contains(target);
        if (pressing) letGo();
      },
      () => {
        pressing = false;
      }
    );
    const size = new ResizeObserver(() => {
      if (shown !== null && shown === document.activeElement) scrollPanelToShow(popup, shown);
    });
    popup.addEventListener("focusin", show);
    popup.addEventListener("wheel", letGo, { passive: true });
    size.observe(popup);
    return () => {
      stopPresses();
      popup.removeEventListener("focusin", show);
      popup.removeEventListener("wheel", letGo);
      size.disconnect();
    };
  }, [positioner]);
}
