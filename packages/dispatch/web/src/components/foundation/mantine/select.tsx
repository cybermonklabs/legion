import { Combobox, useCombobox } from "@mantine/core";
import type { ReactNode } from "react";

import type { SelectProps } from "../select";
import { keyValue, valueKey } from "../parts";

/** The single pick on Mantine's combobox with a button for its target, as Mantine's "button
 *  select" draws one: a pick closes the list and gives the focus back to the button. */
export function SelectMantine({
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
  const combobox = useCombobox({ onOpenedChange: onOpenChange, opened: open });
  return (
    <Combobox
      offset={4}
      onOptionSubmit={(picked) => {
        onPick(keyValue(picked));
        combobox.closeDropdown();
      }}
      position="bottom-start"
      store={combobox}
      width={160}
      zIndex={310}
    >
      <Combobox.Target targetType="button">
        <button
          aria-describedby={triggerDescribedBy}
          aria-disabled={ariaDisabled === true ? true : undefined}
          aria-label={label}
          className={triggerClassName}
          onClick={() => combobox.toggleDropdown()}
          type="button"
          {...triggerMarks}
        >
          {children}
        </button>
      </Combobox.Target>
      <Combobox.Dropdown>
        <Combobox.Options>
          {options.map((option) => (
            <Combobox.Option active={option === value} key={option} value={valueKey(option)}>
              {optionLabel(option)}
            </Combobox.Option>
          ))}
        </Combobox.Options>
      </Combobox.Dropdown>
    </Combobox>
  );
}
