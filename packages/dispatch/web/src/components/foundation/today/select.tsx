import type { ReactNode } from "react";

import { MultiSelect } from "../../MultiSelect";
import type { SelectProps } from "../select";

/** Today's single pick: the shared searchable list in its single mode, its trigger in the
 *  host's look with no chevron. */
export function SelectToday({
  ariaDisabled,
  children,
  emptyMessage,
  label,
  onOpenChange,
  onPick,
  open,
  optionLabel,
  options,
  searchLabel,
  triggerClassName,
  triggerDescribedBy,
  triggerMarks,
  value,
}: SelectProps): ReactNode {
  return (
    <MultiSelect
      ariaDisabled={ariaDisabled}
      chevron={false}
      emptyMessage={emptyMessage}
      label={label}
      marks={triggerMarks === undefined ? undefined : { trigger: triggerMarks }}
      mode="single"
      onOpenChange={onOpenChange}
      onPick={onPick}
      open={open}
      optionLabel={optionLabel}
      options={options}
      searchLabel={searchLabel}
      triggerClassName={triggerClassName}
      triggerDescribedBy={triggerDescribedBy}
      value={value}
    >
      {children}
    </MultiSelect>
  );
}
