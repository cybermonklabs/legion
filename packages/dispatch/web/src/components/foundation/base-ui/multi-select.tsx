import { Combobox } from "@base-ui/react/combobox";
import type { ReactNode } from "react";

import type { FilterPickerProps } from "../multi-select";
import {
  ACTIVE,
  DETAIL,
  EMPTY,
  PICKER_TRIGGER,
  POPUP_BOX,
  POPUP_LAYER,
  ROW,
  SEARCH,
  Tick,
  useHeldInPanel,
} from "../parts";

/** The filter picker on Base UI's combobox in its multiple mode, its search box inside the
 *  popup, as Base UI's "Input inside popup" example draws it. */
export function MultiSelectBaseUi({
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
  return (
    <Combobox.Root
      itemToStringLabel={(value: string) => optionLabel?.(value) ?? value}
      items={options as string[]}
      multiple
      onOpenChange={(next) => onOpenChange(next)}
      onValueChange={(next) => onChange(next as string[])}
      open={open}
      value={selected as string[]}
    >
      <Combobox.Trigger aria-label={triggerAriaLabel} className={PICKER_TRIGGER}>
        {children ?? `${label} · ${selected.length}`}
      </Combobox.Trigger>
      <Combobox.Portal>
        <Combobox.Positioner align="start" className={POPUP_LAYER} collisionPadding={8} sideOffset={4}>
          <Combobox.Popup aria-label={label} className={`${POPUP_BOX} w-64`} ref={held}>
            <Combobox.Input aria-label={searchLabel} className={SEARCH} />
            <Combobox.Empty>
              <p className={EMPTY}>{emptyMessage}</p>
            </Combobox.Empty>
            <Combobox.List className="max-h-64 overflow-y-auto">
              {(value: string) => {
                const text = optionLabel?.(value) ?? value;
                const detail = optionDetail?.(value);
                const spoken = optionDetailLabel?.(value) ?? detail;
                return (
                  <Combobox.Item
                    aria-label={spoken === undefined ? text : `${text}, ${spoken}`}
                    className={`${ROW} ${ACTIVE.baseUi}`}
                    key={value}
                    value={value}
                  >
                    <Tick ticked={selected.includes(value)} />
                    {text}
                    {detail === undefined ? null : <span className={DETAIL}>{detail}</span>}
                  </Combobox.Item>
                );
              }}
            </Combobox.List>
          </Combobox.Popup>
        </Combobox.Positioner>
      </Combobox.Portal>
    </Combobox.Root>
  );
}
