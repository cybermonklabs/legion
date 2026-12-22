import type { KeyboardEvent } from "react";

/** Base UI's keyboard event, whose own handler a caller's handler can keep from running. */
type BaseUIKeyboardEvent = KeyboardEvent & { preventBaseUIHandler: () => void };

/** The key handler of a checkbox, radio or switch: Ctrl/Cmd+Enter sends the form or the card the
 *  control sits in (`submitOnModifiedEnter` in Dispatch), so Base UI's own Enter handling, which
 *  cancels the key, does not run for it. The caller's handler runs for every key. */
export function passSendKey<Event extends BaseUIKeyboardEvent>(
  onKeyDown: ((event: Event) => void) | undefined
): (event: Event) => void {
  return (event) => {
    if ((event.ctrlKey || event.metaKey) && event.key === "Enter") event.preventBaseUIHandler();
    onKeyDown?.(event);
  };
}
