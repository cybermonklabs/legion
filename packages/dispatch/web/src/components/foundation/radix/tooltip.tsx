import * as Tooltip from "@radix-ui/react-tooltip";
import type { ReactNode } from "react";

import type { TooltipProps } from "../tooltip";
import { TIP } from "../parts";

/** The tooltip on Radix's tooltip, under the app's provider (`radix/root.tsx`). */
export function TooltipRadix({ children, label }: TooltipProps): ReactNode {
  if (label === undefined) return children;
  return (
    <Tooltip.Root>
      <Tooltip.Trigger asChild>{children}</Tooltip.Trigger>
      <Tooltip.Portal>
        <Tooltip.Content className={TIP} collisionPadding={8} sideOffset={4}>
          {label}
        </Tooltip.Content>
      </Tooltip.Portal>
    </Tooltip.Root>
  );
}
