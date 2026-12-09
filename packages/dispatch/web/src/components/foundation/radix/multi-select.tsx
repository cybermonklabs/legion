import * as Popover from "@radix-ui/react-popover";
import { Command } from "cmdk";
import type { ReactNode } from "react";

import type { FilterPickerProps } from "../multi-select";
import {
  ACTIVE,
  DETAIL,
  EMPTY,
  PICKER_TRIGGER,
  POPUP_FRAME,
  ROW,
  SEARCH,
  Tick,
  useHeldInPanel,
} from "../parts";

/** The filter picker as shadcn/ui's classic Combobox builds one: Radix's popover over cmdk's
 *  command list, whose search narrows the rows, a row ticking or unticking its value. */
export function MultiSelectRadix({
  children,
  emptyMessage,
  label,
  onChange,
  onOpenChange,
  open,
  optionDetail,
  optionDetailLabel,
  optionLabel,
  options,
  searchLabel,
  selected,
  triggerAriaLabel,
}: FilterPickerProps): ReactNode {
  const held = useHeldInPanel();
  const toggle = (value: string) =>
    onChange(
      selected.includes(value) ? selected.filter((one) => one !== value) : [...selected, value]
    );
  return (
    <Popover.Root onOpenChange={onOpenChange} open={open}>
      <Popover.Trigger aria-label={triggerAriaLabel} className={PICKER_TRIGGER}>
        {children ?? `${label} · ${selected.length}`}
      </Popover.Trigger>
      <Popover.Portal>
        <Popover.Content
          align="start"
          className={`${POPUP_FRAME} w-64`}
          collisionPadding={8}
          ref={held}
          sideOffset={4}
        >
          <Command label={label}>
            <Command.Input aria-label={searchLabel} className={SEARCH} />
            <Command.List className="max-h-64 overflow-y-auto">
              <Command.Empty className={EMPTY}>{emptyMessage}</Command.Empty>
              {options.map((value) => {
                const text = optionLabel?.(value) ?? value;
                const detail = optionDetail?.(value);
                const spoken = optionDetailLabel?.(value) ?? detail;
                const ticked = selected.includes(value);
                return (
                  <Command.Item
                    aria-checked={ticked}
                    aria-label={spoken === undefined ? text : `${text}, ${spoken}`}
                    className={`${ROW} ${ACTIVE.cmdk}`}
                    key={value}
                    keywords={[text]}
                    onSelect={() => toggle(value)}
                    value={value}
                  >
                    <Tick ticked={ticked} />
                    {text}
                    {detail === undefined ? null : <span className={DETAIL}>{detail}</span>}
                  </Command.Item>
                );
              })}
            </Command.List>
          </Command>
        </Popover.Content>
      </Popover.Portal>
    </Popover.Root>
  );
}
