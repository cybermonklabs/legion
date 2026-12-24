import type { KeyboardEvent } from "react";

import { inputMethodKey } from "./inputMethodKey";

export function submitOnModifiedEnter(
  event: KeyboardEvent<HTMLElement>,
  { disabled = false, onFormlessSubmit }: { disabled?: boolean; onFormlessSubmit?: () => void } = {}
): boolean {
  if (event.key !== "Enter" || inputMethodKey(event) || (!event.ctrlKey && !event.metaKey)) {
    return false;
  }
  event.preventDefault();
  if (disabled) {
    return false;
  }
  const form = event.currentTarget instanceof HTMLTextAreaElement ? event.currentTarget.form : null;
  if (form === null) {
    onFormlessSubmit?.();
  } else {
    form.requestSubmit();
  }
  return true;
}
