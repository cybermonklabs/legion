import { Popover } from "@mantine/core";
import type { ReactNode } from "react";

import type { PopoverProps } from "../popover";

/** The popover on Mantine's popover: its target toggles it, and a press outside or Escape
 *  closes it. */
export function PopoverMantine({
  children,
  onOpenChange,
  open,
  panelClassName,
  panelLabel,
  trigger,
  triggerClassName,
}: PopoverProps): ReactNode {
  return (
    <Popover
      offset={4}
      onChange={onOpenChange}
      opened={open}
      position="bottom-start"
      trapFocus
      zIndex={310}
    >
      <Popover.Target>
        <button className={triggerClassName} onClick={() => onOpenChange(!open)} type="button">
          {trigger}
        </button>
      </Popover.Target>
      <Popover.Dropdown aria-label={panelLabel} className={panelClassName}>
        {children}
      </Popover.Dropdown>
    </Popover>
  );
}
