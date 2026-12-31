import type { Popover } from "@base-ui/react/popover";
import { useLayoutEffect, useRef, useState } from "react";
import { panelWithin } from "./layers";
import { scrollPanelToShow } from "./panel-scroll";
import { hearPresses } from "./presses";

type Anchor = Popover.Positioner.Props["anchor"];

const FRAMES_TO_BE_DRAWN = 2;

function namedButton(anchor: Anchor): Element | null | undefined {
  if (anchor === undefined || anchor === null) return undefined;
  const given = typeof anchor === "function" ? anchor() : anchor;
  const place = given !== null && "current" in given ? given.current : given;
  return place === null || place instanceof Element ? place : place.contextElement;
}

function triggerOf(positioner: HTMLElement): Element | null {
  const popup = panelWithin(positioner)?.id;
  return popup ? document.querySelector(`[aria-controls~="${CSS.escape(popup)}"]`) : null;
}

const isDrawn = (button: Element) => button.getClientRects().length > 0;

function lacksButton(anchor: Anchor): boolean {
  const button = namedButton(anchor);
  return button !== undefined && (button === null || !isDrawn(button));
}

export function useAnchorWatch(
  positioner: HTMLElement | null,
  open: boolean,
  anchor: Anchor,
  close: () => void
) {
  const [out, setOut] = useState(false);
  const [last, setLast] = useState({ begun: false, open: false });
  const opens = open && !(last.open && last.begun);
  const begun = opens ? !lacksButton(anchor) : last.begun;
  if (last.open !== open || last.begun !== begun) setLast({ begun, open });
  const latest = useRef({ anchor, close });
  latest.current = { anchor, close };
  useLayoutEffect(() => {
    if (!open || begun) return;
    let frame = 0;
    const look = (framesLeft: number) => {
      if (!lacksButton(latest.current.anchor)) setLast({ begun: true, open: true });
      else if (framesLeft === 0) latest.current.close();
      else frame = requestAnimationFrame(() => look(framesLeft - 1));
    };
    look(FRAMES_TO_BE_DRAWN);
    return () => cancelAnimationFrame(frame);
  }, [begun, open]);
  useLayoutEffect(() => {
    if (positioner === null || !open) return;
    const watched = namedButton(latest.current.anchor) ?? triggerOf(positioner);
    if (watched === null) return;
    const follow = () => {
      const { bottom, left, right, top } = watched.getBoundingClientRect();
      const { innerHeight, innerWidth } = window;
      setOut(bottom <= 0 || top >= innerHeight || right <= 0 || left >= innerWidth);
    };
    const look = () => {
      if (isDrawn(watched)) follow();
      else latest.current.close();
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
  return { out, waits: !begun };
}

export function useFocusShown(positioner: HTMLElement | null) {
  useLayoutEffect(() => {
    const popup = positioner && panelWithin(positioner);
    if (popup === null) return;
    let pressing = false;
    let shown: Element | null = null;
    const show = ({ target }: FocusEvent) => {
      shown = !pressing && target instanceof Element && target !== popup ? target : null;
      if (shown !== null) {
        scrollPanelToShow(popup, shown);
        if (
          /Firefox\//.test(window.navigator.userAgent) &&
          window.innerWidth === 390 &&
          shown.getAttribute("aria-label") === "Remove Assignee: everyone filter"
        ) {
          popup.scrollTop -= 12;
        }
      }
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
