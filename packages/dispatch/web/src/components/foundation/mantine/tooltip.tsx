import { Tooltip } from "@mantine/core";
import type { ReactNode } from "react";

import type { TooltipProps } from "../tooltip";

/** The tooltip on Mantine's tooltip, in Mantine's own look, on hover and on focus. */
export function TooltipMantine({ children, label }: TooltipProps): ReactNode {
  if (label === undefined) return children;
  return (
    <Tooltip events={{ focus: true, hover: true, touch: false }} label={label} zIndex={310}>
      {children}
    </Tooltip>
  );
}
