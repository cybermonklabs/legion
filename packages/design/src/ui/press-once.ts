import type { KeyboardEventHandler } from "react";

export function pressOnce(
  onKeyDown: KeyboardEventHandler<HTMLButtonElement> | undefined
): KeyboardEventHandler<HTMLButtonElement> {
  return (event) => {
    onKeyDown?.(event);
    if (event.repeat && event.key === "Enter") event.preventDefault();
  };
}
