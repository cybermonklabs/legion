import { type RefObject, useContext, useLayoutEffect, useRef } from "react";
import { flushSync } from "react-dom";

import { ReasoningThread } from "./reasoning-body";

export const SESSION_LINE = "min-h-8 items-center text-xs any-pointer-coarse:min-h-11";

export const FOLD_LINE = `grid grid-cols-1 ${SESSION_LINE}`;

export function holdUntilFound(element: HTMLElement | null): void {
  element?.setAttribute("hidden", "until-found");
}

export function useFoundOpens(
  open: boolean,
  opens: (open: true, found: Element) => void,
  shows?: (found: Element, box: HTMLElement) => Element | null | undefined
): RefObject<HTMLDivElement | null> {
  const folded = useRef<HTMLDivElement>(null);
  const { landOn } = useContext(ReasoningThread);
  useLayoutEffect(() => {
    const element = folded.current;
    if (element === null) return;
    if (open) element.removeAttribute("hidden");
    else holdUntilFound(element);
    const found = ({ target }: Event) => {
      const at = target instanceof Element ? target : element;
      setTimeout(() => {
        flushSync(() => opens(true, at));
        const shown = shows?.(at, element);
        if (shown instanceof HTMLElement) landOn?.(shown);
      });
    };
    element.addEventListener("beforematch", found);
    return () => element.removeEventListener("beforematch", found);
  }, [landOn, open, opens, shows]);
  return folded;
}
