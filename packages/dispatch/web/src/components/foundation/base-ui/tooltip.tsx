import { Tooltip } from "@base-ui/react/tooltip";
import type { ReactNode } from "react";

import type { TooltipProps } from "../tooltip";
import { POPUP_LAYER, TIP } from "../parts";

/** The tooltip on Base UI's tooltip, its trigger the control itself (`render`). */
export function TooltipBaseUi({ children, label }: TooltipProps): ReactNode {
  if (label === undefined) return children;
  return (
    <Tooltip.Root>
      <Tooltip.Trigger render={children} />
      <Tooltip.Portal>
        <Tooltip.Positioner className={POPUP_LAYER} collisionPadding={8} sideOffset={4}>
          <Tooltip.Popup className={TIP}>{label}</Tooltip.Popup>
        </Tooltip.Positioner>
      </Tooltip.Portal>
    </Tooltip.Root>
  );
}
