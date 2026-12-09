import type { ReactNode } from "react";
import {
  Autocomplete,
  Button,
  Dialog,
  DialogTrigger,
  Input,
  ListBox,
  ListBoxItem,
  Popover,
  SearchField,
  useFilter,
} from "react-aria-components";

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

/** The filter picker as React Aria composes a searchable list: a popover holding an
 *  autocomplete's search field over a list box of multiple selection. */
export function MultiSelectReactAria({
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
  const { contains } = useFilter({ sensitivity: "base" });
  return (
    <DialogTrigger isOpen={open} onOpenChange={onOpenChange}>
      <Button aria-label={triggerAriaLabel} className={PICKER_TRIGGER}>
        {children ?? `${label} · ${selected.length}`}
      </Button>
      <Popover className={`${POPUP_FRAME} w-64`} offset={4} placement="bottom start" ref={held}>
        <Dialog aria-label={label} className="outline-none">
          <Autocomplete filter={contains}>
            {/* biome-ignore lint/a11y/noAutofocus: the list's search box takes the focus as the list opens, as today's does. */}
            <SearchField aria-label={searchLabel} autoFocus>
              <Input className={SEARCH} />
            </SearchField>
            <ListBox
              aria-label={label}
              className="max-h-64 overflow-y-auto outline-none"
              onSelectionChange={(keys) =>
                onChange(keys === "all" ? [...options] : [...keys].map(String))
              }
              renderEmptyState={() => <p className={EMPTY}>{emptyMessage}</p>}
              selectedKeys={selected}
              selectionMode="multiple"
            >
              {options.map((value) => {
                const text = optionLabel?.(value) ?? value;
                const detail = optionDetail?.(value);
                const spoken = optionDetailLabel?.(value) ?? detail;
                return (
                  <ListBoxItem
                    aria-label={spoken === undefined ? text : `${text}, ${spoken}`}
                    className={`${ROW} ${ACTIVE.reactAria}`}
                    id={value}
                    key={value}
                    textValue={text}
                  >
                    {({ isSelected }) => (
                      <>
                        <Tick ticked={isSelected} />
                        {text}
                        {detail === undefined ? null : <span className={DETAIL}>{detail}</span>}
                      </>
                    )}
                  </ListBoxItem>
                );
              })}
            </ListBox>
          </Autocomplete>
        </Dialog>
      </Popover>
    </DialogTrigger>
  );
}
