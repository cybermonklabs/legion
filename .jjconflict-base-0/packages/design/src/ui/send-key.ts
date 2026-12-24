import type { KeyboardEvent } from "react";

type BaseUIKeyboardEvent = KeyboardEvent & { preventBaseUIHandler: () => void };

export function passSendKey<Event extends BaseUIKeyboardEvent>(
  onKeyDown: ((event: Event) => void) | undefined
): (event: Event) => void {
  return (event) => {
    if ((event.ctrlKey || event.metaKey) && event.key === "Enter") event.preventBaseUIHandler();
    onKeyDown?.(event);
  };
}
