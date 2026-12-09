import * as Popover from "@radix-ui/react-popover";
import type { ReactNode } from "react";

import type { PopoverProps } from "../popover";
import { POPUP_LAYER } from "../parts";

/** The popover on Radix's popover. */
export function PopoverRadix({
  children,
  onOpenChange,
  open,
  panelClassName,
  panelLabel,
  trigger,
  triggerClassName,
}: PopoverProps): ReactNode {
  return (
    <Popover.Root onOpenChange={onOpenChange} open={open}>
      <Popover.Trigger className={triggerClassName}>{trigger}</Popover.Trigger>
      <Popover.Portal>
        <Popover.Content
          align="start"
          aria-label={panelLabel}
          className={`${POPUP_LAYER} ${panelClassName}`}
          collisionPadding={8}
          sideOffset={4}
        >
          {children}
        </Popover.Content>
      </Popover.Portal>
    </Popover.Root>
  );
}
