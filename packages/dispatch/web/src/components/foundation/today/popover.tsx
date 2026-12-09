import type { ReactNode } from "react";

import { PanelTrigger } from "../../PanelTrigger";
import type { PopoverProps } from "../popover";

/** Today's popover: `PanelTrigger` in the host's look, over `AnchoredPanel`. */
export function PopoverToday({
  children,
  onOpenChange,
  open,
  panelClassName,
  panelLabel,
  trigger,
  triggerClassName,
}: PopoverProps): ReactNode {
  return (
    <PanelTrigger
      appearance={{ className: triggerClassName, kind: "class" }}
      label={trigger}
      onOpenChange={onOpenChange}
      open={open}
      panelClassName={panelClassName}
      panelLabel={panelLabel}
    >
      {() => children}
    </PanelTrigger>
  );
}
