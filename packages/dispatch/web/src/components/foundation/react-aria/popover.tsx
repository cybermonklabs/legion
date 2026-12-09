import type { ReactNode } from "react";
import { Button, Dialog, DialogTrigger, Popover } from "react-aria-components";

import type { PopoverProps } from "../popover";
import { POPUP_LAYER } from "../parts";

/** The popover on React Aria's popover, its content a dialog, as React Aria composes one. */
export function PopoverReactAria({
  children,
  onOpenChange,
  open,
  panelClassName,
  panelLabel,
  trigger,
  triggerClassName,
}: PopoverProps): ReactNode {
  return (
    <DialogTrigger isOpen={open} onOpenChange={onOpenChange}>
      <Button className={triggerClassName}>{trigger}</Button>
      <Popover className={POPUP_LAYER} offset={4} placement="bottom start">
        <Dialog aria-label={panelLabel} className={panelClassName}>
          {children}
        </Dialog>
      </Popover>
    </DialogTrigger>
  );
}
