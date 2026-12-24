import { type RefObject, useEffect, useRef } from "react";

import type { MentionFieldHandle } from "./MentionField";

export function useComposerFocus(
  autoFocus: boolean,
  takeAutoFocus: (() => boolean) | undefined,
  field: RefObject<MentionFieldHandle | null>,
  optionCount: number,
  optionLabelFields: RefObject<Array<MentionFieldHandle | null>>,
  focusAddedOptionRef: RefObject<boolean>
): void {
  const autoFocused = useRef(false);
  useEffect(() => {
    if (!autoFocus || autoFocused.current) return;
    if (takeAutoFocus !== undefined && !takeAutoFocus()) return;
    autoFocused.current = true;
    field.current?.textarea()?.focus();
  }, [autoFocus, field, takeAutoFocus]);
  useEffect(() => {
    if (focusAddedOptionRef.current) {
      optionLabelFields.current[optionCount - 1]?.textarea()?.focus();
      focusAddedOptionRef.current = false;
    }
  }, [focusAddedOptionRef, optionCount, optionLabelFields]);
}
