import type { KeyboardEventHandler } from "react";
import { heldEnter } from "./held-enter";

export function pressOnce<Pressed extends Element>(
  onKeyDown?: KeyboardEventHandler<Pressed>
): KeyboardEventHandler<Pressed> {
  return (event) => {
    onKeyDown?.(event);
    if (heldEnter(event)) event.preventDefault();
  };
}
