import { type Ref, useCallback, useLayoutEffect, useRef } from "react";

/** A write can remove controls without releasing the room the reader's other controls occupy. */
export function useActionReservation(forwardedRef?: Ref<HTMLDivElement>, reserveInline = false) {
  const action = useRef<HTMLDivElement>(null);
  const attach = useCallback(
    (node: HTMLDivElement | null) => {
      action.current = node;
      if (typeof forwardedRef === "function") return forwardedRef(node);
      if (forwardedRef) forwardedRef.current = node;
    },
    [forwardedRef]
  );
  useLayoutEffect(() => {
    const element = action.current;
    const owner = element?.parentElement;
    if (!element || !owner) return;
    let width = owner.offsetWidth;
    let block = 0;
    let inline = 0;
    let frame = 0;
    const reserve = (inlineSize: number, blockSize: number) => {
      if (blockSize > block) {
        block = blockSize;
        element.style.setProperty("--action-block-min", `${blockSize}px`);
      }
      if (reserveInline && inlineSize > inline) {
        inline = inlineSize;
        element.style.setProperty("--action-inline-min", `${inlineSize}px`);
      }
    };
    const measure = () => reserve(element.offsetWidth, element.offsetHeight);
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver((entries) => {
      const ownerEntry = entries.find((entry) => entry.target === owner);
      const nextWidth = ownerEntry?.borderBoxSize?.[0]?.inlineSize ?? owner.offsetWidth;
      if (ownerEntry && nextWidth !== width) {
        width = nextWidth;
        // Resetting the inline reservation can resize the owner during observer delivery.
        cancelAnimationFrame(frame);
        frame = requestAnimationFrame(() => {
          frame = 0;
          block = 0;
          inline = 0;
          element.style.removeProperty("--action-block-min");
          element.style.removeProperty("--action-inline-min");
          measure();
        });
        return;
      }
      if (frame !== 0) return;
      const ownEntry = entries.find((entry) => entry.target === element);
      if (ownEntry) {
        reserve(
          ownEntry.borderBoxSize?.[0]?.inlineSize ?? element.offsetWidth,
          ownEntry.borderBoxSize?.[0]?.blockSize ?? element.offsetHeight
        );
      }
    });
    observer.observe(owner);
    observer.observe(element);
    return () => {
      observer.disconnect();
      cancelAnimationFrame(frame);
    };
  }, [reserveInline]);
  return attach;
}
