import { type FocusEvent, type RefObject, useCallback, useMemo, useRef } from "react";

export interface FocusOrigin {
  readonly from: RefObject<HTMLElement | null>;
  readonly onFocus: (event: FocusEvent<HTMLElement>) => void;
}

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
