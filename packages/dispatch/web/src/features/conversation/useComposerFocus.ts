import { type RefObject, useEffect, useRef } from "react";

import { movePageFocus } from "../../components/focus-place";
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
    const box = field.current?.textarea();
    if (box) movePageFocus(box);
  }, [autoFocus, field, takeAutoFocus]);
  useEffect(() => {
    if (focusAddedOptionRef.current) {
      const label = optionLabelFields.current[optionCount - 1]?.textarea();
      if (label) movePageFocus(label);
      focusAddedOptionRef.current = false;
    }
  }, [focusAddedOptionRef, optionCount, optionLabelFields]);
}
