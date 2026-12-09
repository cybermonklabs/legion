import { Popover } from "@base-ui/react/popover";
import type { ReactNode } from "react";

import type { PopoverProps } from "../popover";
import { POPUP_LAYER } from "../parts";

/** The popover on Base UI's popover. */
export function PopoverBaseUi({
  children,
  onOpenChange,
  open,
  panelClassName,
  panelLabel,
  trigger,
  triggerClassName,
}: PopoverProps): ReactNode {
  return (
    <Popover.Root onOpenChange={(next) => onOpenChange(next)} open={open}>
      <Popover.Trigger className={triggerClassName}>{trigger}</Popover.Trigger>
      <Popover.Portal>
        <Popover.Positioner
          align="start"
          className={POPUP_LAYER}
          collisionPadding={8}
          sideOffset={4}
        >
          <Popover.Popup aria-label={panelLabel} className={panelClassName}>
            {children}
          </Popover.Popup>
        </Popover.Positioner>
      </Popover.Portal>
    </Popover.Root>
  );
}
