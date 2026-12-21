import { type FocusEvent, type RefObject, useCallback, useMemo, useRef } from "react";

/** Where the focus came into a box from (`useFocusOrigin`). */
export interface FocusOrigin {
  /** The element noted, until its caller clears it. */
  readonly from: RefObject<HTMLElement | null>;
  /** The box's `onFocus`, which notes the element the focus left for it. */
  readonly onFocus: (event: FocusEvent<HTMLElement>) => void;
}

/**
 * Where the focus came into a box from: the element outside the box that held the focus before.
 * A move inside the box is no arrival, and nor is one from nowhere - the window taking the focus
 * back, or the page's body - which keeps the element noted before. `keep` says which arrival is
 * noted: each one (`"latest"`), or the first since the caller last cleared `from` (`"first"`).
 * The same object in every render.
 */
export function useFocusOrigin(keep: "first" | "latest"): FocusOrigin {
  const from = useRef<HTMLElement | null>(null);
  const onFocus = useCallback(
    (event: FocusEvent<HTMLElement>) => {
      const came = event.relatedTarget;
      if (
        !(came instanceof HTMLElement) ||
        came === document.body ||
        event.currentTarget.contains(came)
      ) {
        return;
      }
      if (keep === "latest" || from.current === null) from.current = came;
    },
    [keep]
  );
  return useMemo(() => ({ from, onFocus }), [onFocus]);
}
