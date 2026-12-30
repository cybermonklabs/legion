import type { KeyboardEvent } from "react";

export function heldEnter(event: KeyboardEvent): boolean {
  return event.repeat && event.key === "Enter";
}
