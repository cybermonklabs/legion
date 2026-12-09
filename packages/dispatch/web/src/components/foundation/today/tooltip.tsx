import { cloneElement, type ReactElement, type ReactNode } from "react";

import type { TooltipProps } from "../tooltip";

/** Today's tooltip: the browser's own, the control's `title`. */
export function TooltipToday({ children, label }: TooltipProps): ReactNode {
  return label === undefined
    ? children
    : cloneElement(children as ReactElement<{ title?: string }>, { title: label });
}
