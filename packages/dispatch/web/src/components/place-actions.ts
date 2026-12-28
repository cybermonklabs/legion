import type { ActionValue } from "@legion/design/compositions";
import type { ReactNode } from "react";

export function hasActions(value: ReactNode | readonly ActionValue[]): value is readonly ActionValue[] {
  return Array.isArray(value) && value.every(
    action => action !== null && typeof action === "object" &&
      (action.kind === "button" || action.kind === "copy" || action.kind === "menu")
  );
}
