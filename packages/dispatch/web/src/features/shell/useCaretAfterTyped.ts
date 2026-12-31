import { type RefObject, useLayoutEffect } from "react";

export function useCaretAfterTyped(field: RefObject<HTMLInputElement | null>): void {
  useLayoutEffect(() => {
    const typed = field.current?.value.length ?? 0;
    if (typed > 0) field.current?.setSelectionRange(typed, typed);
  }, [field]);
}
