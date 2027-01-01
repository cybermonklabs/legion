import { type RefObject, useLayoutEffect, useRef } from "react";

export const SESSION_LINE = "min-h-8 items-center text-xs any-pointer-coarse:min-h-11";

export const FOLD_LINE = `grid grid-cols-1 ${SESSION_LINE}`;

export function useFoundOpens(
  open: boolean,
  opens: (open: true) => void
): RefObject<HTMLDivElement | null> {
  const folded = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const element = folded.current;
    if (element === null) return;
    if (open) element.removeAttribute("hidden");
    else element.setAttribute("hidden", "until-found");
    const found = () => opens(true);
    element.addEventListener("beforematch", found);
    return () => element.removeEventListener("beforematch", found);
  }, [open, opens]);
  return folded;
}
