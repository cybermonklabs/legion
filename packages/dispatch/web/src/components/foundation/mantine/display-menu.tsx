import { Menu } from "@mantine/core";
import type { ReactNode } from "react";

import { CONTROL } from "../../control-names";
import type { DisplayMenuProps } from "../../DisplayMenu";
import { displayTrigger, useHeldInPanel } from "../parts";

/** The display menu on Mantine's menu, in Mantine's own look: a radio group for each section.
 *  A choice leaves the menu open unless the menu ends on a choice (`closeOnChoice`). */
export function DisplayMenuMantine(props: DisplayMenuProps): ReactNode {
  const { closeOnChoice = false, label, onOpenChange, open, role, sections } = props;
  const trigger = displayTrigger(props);
  const held = useHeldInPanel();
  return (
    <Menu
      closeOnItemClick={closeOnChoice}
      offset={4}
      onChange={onOpenChange}
      opened={open}
      position={role === undefined ? "bottom-start" : "bottom-end"}
      width={256}
      zIndex={310}
    >
      <Menu.Target>
        <button
          aria-label={trigger.name}
          className={trigger.className}
          data-control={CONTROL.displayMenu}
          role={role}
          type="button"
        >
          {trigger.face}
        </button>
      </Menu.Target>
      <Menu.Dropdown aria-label={label} data-anchored-panel="" ref={held}>
        {sections.map((section) => (
          <Menu.RadioGroup
            key={section.id}
            onChange={(picked) => {
              if (picked !== section.value) section.onChange(picked);
            }}
            value={section.value}
          >
            {section.label === undefined ? null : <Menu.Label>{section.label}</Menu.Label>}
            {section.options.map((option) => (
              <Menu.RadioItem
                key={option.value}
                onClick={() => {
                  if (option.value === section.value) section.onChosenPress?.(option.value);
                }}
                value={option.value}
              >
                {option.label}
                {option.detail === undefined ? null : <> {option.detail}</>}
              </Menu.RadioItem>
            ))}
          </Menu.RadioGroup>
        ))}
      </Menu.Dropdown>
    </Menu>
  );
}
