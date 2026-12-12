import { DIALOG_RETURN_ATTRIBUTE } from "@legion/design/components/dialog-stack";
import { useLayoutEffect, useRef } from "react";

/** Saves this opening's actual return target before its host can move or remove it. Base UI alone
 *  performs the return, and may not borrow an older dialog's opener when this opening had none.
 *  Explicit closes and reader navigation are the caller's facts. A viewport crossing the modal
 *  breakpoint is the window's act, not a stored preference or an ordinary box resize. */
export function useMarginDialogReturn(
  open: boolean,
  query: string,
  readerClosed: () => boolean
): () => HTMLElement | false {
  const viewport = useRef({ height: window.innerHeight, width: window.innerWidth });
  const previousOpen = useRef(false);
  const target = useRef<HTMLElement | null>(null);
  const successor = useRef<HTMLElement | null>(null);
  if (open && !previousOpen.current) {
    const active = document.activeElement;
    target.current = active instanceof HTMLElement && active !== document.body ? active : null;
    successor.current =
      target.current?.closest<HTMLElement>(`[${DIALOG_RETURN_ATTRIBUTE}]`) ?? null;
  }
  previousOpen.current = open;
  useLayoutEffect(() => {
    if (open) viewport.current = { height: window.innerHeight, width: window.innerWidth };
  });
  return () => {
    const resized =
      !window.matchMedia(query).matches &&
      (window.innerWidth !== viewport.current.width ||
        window.innerHeight !== viewport.current.height);
    if (!readerClosed() && !resized) return false;
    if (target.current?.isConnected) return target.current;
    return successor.current?.isConnected === true ? successor.current : false;
  };
}
