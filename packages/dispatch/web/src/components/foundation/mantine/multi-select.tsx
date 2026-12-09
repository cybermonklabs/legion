import { Combobox, useCombobox } from "@mantine/core";
import { type ReactNode, useState } from "react";

import type { FilterPickerProps } from "../multi-select";
import { DETAIL, PICKER_TRIGGER, Tick, useHeldInPanel } from "../parts";

/** The filter picker on Mantine's combobox with a button for its target and its search in the
 *  dropdown, as Mantine's "search in dropdown" example draws one: a row ticks or unticks its
 *  value and leaves the list open. */
export function MultiSelectMantine({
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
  const [search, setSearch] = useState("");
  const combobox = useCombobox({
    onDropdownClose: () => {
      combobox.resetSelectedOption();
      setSearch("");
    },
    onDropdownOpen: () => combobox.focusSearchInput(),
    onOpenedChange: onOpenChange,
    opened: open,
  });
  const query = search.trim().toLocaleLowerCase();
  const shown = options.filter((value) =>
    (optionLabel?.(value) ?? value).toLocaleLowerCase().includes(query)
  );
  return (
    <Combobox
      offset={4}
      onOptionSubmit={(value) =>
        onChange(
          selected.includes(value) ? selected.filter((one) => one !== value) : [...selected, value]
        )
      }
      position="bottom-start"
      store={combobox}
      width={256}
      zIndex={310}
    >
      <Combobox.Target targetType="button" withAriaAttributes={false}>
        <button
          aria-label={triggerAriaLabel}
          className={PICKER_TRIGGER}
          onClick={() => combobox.toggleDropdown()}
          type="button"
        >
          {children ?? `${label} · ${selected.length}`}
        </button>
      </Combobox.Target>
      <Combobox.Dropdown aria-label={label} ref={held}>
        <Combobox.Search
          aria-label={searchLabel}
          onChange={(event) => setSearch(event.currentTarget.value)}
          value={search}
        />
        <Combobox.Options aria-multiselectable mah={256} style={{ overflowY: "auto" }}>
          {shown.length === 0 ? (
            <Combobox.Empty>{emptyMessage}</Combobox.Empty>
          ) : (
            shown.map((value) => {
              const text = optionLabel?.(value) ?? value;
              const detail = optionDetail?.(value);
              const spoken = optionDetailLabel?.(value) ?? detail;
              const ticked = selected.includes(value);
              return (
                <Combobox.Option
                  active={ticked}
                  aria-label={spoken === undefined ? text : `${text}, ${spoken}`}
                  className="flex items-center gap-2"
                  key={value}
                  value={value}
                >
                  <Tick ticked={ticked} />
                  {text}
                  {detail === undefined ? null : <span className={DETAIL}>{detail}</span>}
                </Combobox.Option>
              );
            })
          )}
        </Combobox.Options>
      </Combobox.Dropdown>
    </Combobox>
  );
}
