import type { KeyboardEvent } from "react";

export function pressOnce<Event extends KeyboardEvent>(
  onKeyDown: ((event: Event) => void) | undefined
): (event: Event) => void {
  return (event) => {
    onKeyDown?.(event);
    if (event.repeat && event.key === "Enter") event.preventDefault();
  };
}
