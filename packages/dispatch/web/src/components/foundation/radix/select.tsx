import * as Select from "@radix-ui/react-select";
import type { ReactNode } from "react";

import type { SelectProps } from "../select";
import { ACTIVE, keyValue, POPUP_FRAME, ROW, valueKey } from "../parts";

/** The single pick on Radix's select, its list placed under the trigger (`popper`), as
 *  shadcn/ui places it. */
export function SelectRadix({
  ariaDisabled,
  children,
  label,
  onOpenChange,
  onPick,
  open,
  optionLabel,
  options,
  triggerClassName,
  triggerDescribedBy,
  triggerMarks,
  value,
}: SelectProps): ReactNode {
  return (
    <Select.Root
      onOpenChange={onOpenChange}
      onValueChange={(picked) => onPick(keyValue(picked))}
      open={open}
      value={valueKey(value)}
    >
      <Select.Trigger
        aria-describedby={triggerDescribedBy}
        aria-disabled={ariaDisabled === true ? true : undefined}
        aria-label={label}
        className={triggerClassName}
        {...triggerMarks}
      >
        {children}
      </Select.Trigger>
      <Select.Portal>
        <Select.Content
          className={`${POPUP_FRAME} min-w-32`}
          collisionPadding={8}
          position="popper"
          sideOffset={4}
        >
          <Select.Viewport>
            {options.map((option) => (
              <Select.Item className={`${ROW} ${ACTIVE.radix}`} key={option} value={valueKey(option)}>
                <Select.ItemText>{optionLabel(option)}</Select.ItemText>
                <Select.ItemIndicator className="ml-auto">✓</Select.ItemIndicator>
              </Select.Item>
            ))}
          </Select.Viewport>
        </Select.Content>
      </Select.Portal>
    </Select.Root>
  );
}
