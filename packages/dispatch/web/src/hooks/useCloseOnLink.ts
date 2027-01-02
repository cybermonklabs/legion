import { type RefObject, useEffect, useRef } from "react";

export const KEEPS_DETAILS_ATTRIBUTE = "data-keeps-details";

export function useCloseOnLink(
  box: RefObject<HTMLElement | null>,
  active: boolean,
  close: () => void
): void {
  const closeNow = useRef(close);
  closeNow.current = close;
  useEffect(() => {
    const root = box.current;
    if (root === null || !active) return;
    const closeOnLink = (event: MouseEvent) => {
      if (!(event.target instanceof Element)) return;
      const link = event.target.closest("a[href]");
      if (
        link !== null &&
        !link.hasAttribute("download") &&
        link.getAttribute("target") === null &&
        link.closest(`[${KEEPS_DETAILS_ATTRIBUTE}]`) === null
      ) {
        closeNow.current();
      }
    };
    root.addEventListener("click", closeOnLink, true);
    return () => root.removeEventListener("click", closeOnLink, true);
  }, [active, box]);
}
