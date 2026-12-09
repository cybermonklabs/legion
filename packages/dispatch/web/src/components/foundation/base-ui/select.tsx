import { Select } from "@base-ui/react/select";
import type { ReactNode } from "react";

import type { SelectProps } from "../select";
import { ACTIVE, keyValue, POPUP_BOX, POPUP_LAYER, ROW, valueKey } from "../parts";

/** The single pick on Base UI's select, placed as Base UI places it by default. */
export function SelectBaseUi({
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
      onOpenChange={(next) => onOpenChange(next)}
      onValueChange={(picked) => onPick(keyValue(picked as string))}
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
        <Select.Positioner className={POPUP_LAYER} collisionPadding={8} sideOffset={4}>
          <Select.Popup className={`${POPUP_BOX} min-w-32`}>
            <Select.List>
              {options.map((option) => (
                <Select.Item className={`${ROW} ${ACTIVE.baseUi}`} key={option} value={valueKey(option)}>
                  <Select.ItemText>{optionLabel(option)}</Select.ItemText>
                  <Select.ItemIndicator className="ml-auto">✓</Select.ItemIndicator>
                </Select.Item>
              ))}
            </Select.List>
          </Select.Popup>
        </Select.Positioner>
      </Select.Portal>
    </Select.Root>
  );
}
