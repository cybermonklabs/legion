import { useLayoutEffect, useRef } from "react";

export function useMarginDialogReturn(
  open: boolean,
  query: string,
  readerClosed: () => boolean
): () => undefined | null {
  const viewport = useRef({ height: window.innerHeight, width: window.innerWidth });
  useLayoutEffect(() => {
    if (open) viewport.current = { height: window.innerHeight, width: window.innerWidth };
  });
  return () => {
    const resized =
      !window.matchMedia(query).matches &&
      (window.innerWidth !== viewport.current.width ||
        window.innerHeight !== viewport.current.height);
    return readerClosed() || resized ? undefined : null;
  };
}
