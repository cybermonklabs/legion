import type { ReactNode } from "react";
import { Button, ListBox, ListBoxItem, Popover, Select } from "react-aria-components";

import type { SelectProps } from "../select";
import { ACTIVE, keyValue, POPUP_FRAME, ROW, valueKey } from "../parts";

/** The single pick on React Aria's select. */
export function SelectReactAria({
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
    <Select
      aria-label={label}
      isOpen={open}
      onChange={(picked) => {
        if (picked !== null) onPick(keyValue(String(picked)));
      }}
      onOpenChange={onOpenChange}
      value={valueKey(value)}
    >
      <Button
        aria-describedby={triggerDescribedBy}
        aria-disabled={ariaDisabled === true ? true : undefined}
        className={triggerClassName}
        {...triggerMarks}
      >
        {children}
      </Button>
      <Popover className={`${POPUP_FRAME} min-w-32`} offset={4}>
        <ListBox className="outline-none">
          {options.map((option) => (
            <ListBoxItem
              className={`${ROW} ${ACTIVE.reactAria}`}
              id={valueKey(option)}
              key={option}
              textValue={optionLabel(option)}
            >
              {({ isSelected }) => (
                <>
                  {optionLabel(option)}
                  {isSelected ? <span className="ml-auto">✓</span> : null}
                </>
              )}
            </ListBoxItem>
          ))}
        </ListBox>
      </Popover>
    </Select>
  );
}
