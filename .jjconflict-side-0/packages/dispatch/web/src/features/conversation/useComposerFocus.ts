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
    // A host whose `autoFocus` answers an act's one landing hands it here (`takeAutoFocus`); with
    // none to take, a later landing it grants hands a new function and runs this again. The
    // module doc of `components/focus-place.ts` states the rule.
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
