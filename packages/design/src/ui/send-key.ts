import type { KeyboardEvent } from "react";

type BaseUIKeyboardEvent = KeyboardEvent & { preventBaseUIHandler: () => void };

export function isSendKey(event: Pick<KeyboardEvent, "ctrlKey" | "key" | "metaKey">): boolean {
  return event.key === "Enter" && (event.ctrlKey || event.metaKey);
}

export function passSendKey<Event extends BaseUIKeyboardEvent>(
  onKeyDown: ((event: Event) => void) | undefined
): (event: Event) => void {
  return (event) => {
    if (isSendKey(event)) {
      event.preventBaseUIHandler();
      cancelAfterPage(event);
    }
    onKeyDown?.(event);
  };
}

function cancelAfterPage({ nativeEvent }: KeyboardEvent): void {
  window.addEventListener(
    "keydown",
    (last) => {
      if (last === nativeEvent) last.preventDefault();
    },
    { once: true }
  );
}
