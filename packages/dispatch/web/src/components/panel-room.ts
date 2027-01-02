import { stuckSide, uncoveredSpan } from "@legion/design/ui";
import { type RefObject, useLayoutEffect, useRef } from "react";

import { moveTheBox, placeInView, whereTheReaderIs } from "../features/doc/readers-place";
import { firstFocusableIn } from "./focus-place";

const EDGE = 8;
const GAP = 4;

export function leastHeight(panel: HTMLElement): number {
  const { paddingBottom, paddingTop } = getComputedStyle(panel);
  let least =
    panel.offsetHeight -
    panel.clientHeight +
    (Number.parseFloat(paddingTop) || 0) +
    (Number.parseFloat(paddingBottom) || 0);
  const stuck: Element[] = [];
  for (const child of panel.children) {
    if (stuckSide(child) === null) continue;
    stuck.push(child);
    least += child.getBoundingClientRect().height;
  }
  const row = firstFocusableIn(panel, (control) => !stuck.some((child) => child.contains(control)));
  return least + (row?.getBoundingClientRect().height ?? 0);
}

export function moveAnchor(anchor: HTMLElement, by: number): void {
  let left = by;
  for (let box: HTMLElement | null = anchor; box !== null && left !== 0; box = box.parentElement) {
    const { overflowY, position } = getComputedStyle(box);
    const page = box === document.documentElement;
    if (box !== anchor && (page || overflowY === "auto" || overflowY === "scroll")) {
      const scroller = page ? null : box;
      const shown = page ? { bottom: window.innerHeight, top: 0 } : uncoveredSpan(box, anchor);
      const at = anchor.getBoundingClientRect();
      const scrolled = whereTheReaderIs(scroller);
      const step =
        left > 0
          ? Math.min(left, box.scrollHeight - box.clientHeight - scrolled, at.top - shown.top)
          : Math.max(left, -scrolled, at.bottom - shown.bottom);
      if (Math.sign(step) === Math.sign(left)) {
        moveTheBox(scroller, step);
        left -= at.top - anchor.getBoundingClientRect().top;
      }
    }
    if (position === "fixed" || position === "sticky") return;
  }
}

export function bringAnchorIntoSight(anchor: HTMLElement | null): void {
  if (anchor !== null) placeInView(anchor, { block: "nearest" });
}

export function useRoomToOpen(
  popup: HTMLElement | null,
  anchorRef: RefObject<HTMLElement | null>,
  putAt?: RefObject<DOMRect | null>
): void {
  const room = useRef<() => void>(undefined);
  useLayoutEffect(() => {
    if (popup === null) return;
    let scrolled = false;
    let stoodAt = anchorRef.current?.getBoundingClientRect().top;
    const makeRoom = () => {
      const anchor = anchorRef.current;
      if (anchor === null || scrolled) return;
      const at = putAt?.current ?? anchor.getBoundingClientRect();
      const end = window.innerHeight - EDGE;
      const below = end - Math.max(EDGE, at.bottom + GAP);
      const above = Math.min(at.top - GAP, end) - EDGE;
      const height = popup.scrollHeight + popup.offsetHeight - popup.clientHeight;
      const short = Math.min(leastHeight(popup), height) - Math.max(below, above, 0);
      if (short <= 0) return;
      moveAnchor(anchor, below >= above ? short : -short);
      stoodAt = anchor.getBoundingClientRect().top;
      if (putAt?.current) putAt.current = anchor.getBoundingClientRect();
    };
    const leaveItThere = ({ target }: Event) => {
      if (target instanceof Node && popup.contains(target)) return;
      if (anchorRef.current?.getBoundingClientRect().top !== stoodAt) scrolled = true;
    };
    room.current = makeRoom;
    const contents = new ResizeObserver(makeRoom);
    contents.observe(popup);
    window.addEventListener("scroll", leaveItThere, true);
    return () => {
      room.current = undefined;
      contents.disconnect();
      window.removeEventListener("scroll", leaveItThere, true);
    };
  }, [anchorRef, popup, putAt]);
  useLayoutEffect(() => room.current?.());
}
