import type { ReactNode } from "react";
import { Focusable, Tooltip, TooltipTrigger } from "react-aria-components";

import type { TooltipProps } from "../tooltip";
import { TIP } from "../parts";

/** The tooltip on React Aria's tooltip, its trigger the control itself (`Focusable`). */
export function TooltipReactAria({ children, label }: TooltipProps): ReactNode {
  if (label === undefined) return children;
  return (
    <TooltipTrigger>
      <Focusable>{children}</Focusable>
      <Tooltip className={TIP} offset={4}>
        {label}
      </Tooltip>
    </TooltipTrigger>
  );
}
