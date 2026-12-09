import * as DropdownMenu from "@radix-ui/react-dropdown-menu";
import type { ReactNode } from "react";

import { CONTROL } from "../../control-names";
import type { DisplayMenuProps } from "../../DisplayMenu";
import { ACTIVE, CHOSEN, displayTrigger, GROUP_LABEL, POPUP_FRAME, ROW, useHeldInPanel } from "../parts";

/** The display menu on Radix's dropdown menu: a radio group for each section. A choice leaves
 *  the menu open unless the menu ends on a choice (`closeOnChoice`). */
export function DisplayMenuRadix(props: DisplayMenuProps): ReactNode {
  const { closeOnChoice = false, label, onOpenChange, open, role, sections } = props;
  const trigger = displayTrigger(props);
  const held = useHeldInPanel();
  return (
    <DropdownMenu.Root onOpenChange={onOpenChange} open={open}>
      <DropdownMenu.Trigger
        aria-label={trigger.name}
        className={trigger.className}
        data-control={CONTROL.displayMenu}
        role={role}
      >
        {trigger.face}
      </DropdownMenu.Trigger>
      <DropdownMenu.Portal>
        <DropdownMenu.Content
          align={role === undefined ? "start" : "end"}
          aria-label={label}
          className={`${POPUP_FRAME} max-h-[var(--radix-dropdown-menu-content-available-height)] w-64 overflow-y-auto`}
          collisionPadding={8}
          data-anchored-panel=""
          ref={held}
          sideOffset={4}
        >
          {sections.map((section) => (
            <DropdownMenu.Group className="py-1" key={section.id}>
              {section.label === undefined ? null : (
                <DropdownMenu.Label className={GROUP_LABEL}>{section.label}</DropdownMenu.Label>
              )}
              <DropdownMenu.RadioGroup onValueChange={section.onChange} value={section.value}>
                {section.options.map((option) => (
                  <DropdownMenu.RadioItem
                    className={`${ROW} ${ACTIVE.radix} ${option.value === section.value ? CHOSEN : ""}`}
                    key={option.value}
                    onSelect={(event) => {
                      if (!closeOnChoice) event.preventDefault();
                      if (option.value === section.value) section.onChosenPress?.(option.value);
                    }}
                    value={option.value}
                  >
                    <span className="inline-flex size-4 shrink-0 items-center justify-center">
                      <DropdownMenu.ItemIndicator>●</DropdownMenu.ItemIndicator>
                    </span>
                    {option.label}
                    {option.detail === undefined ? null : <> {option.detail}</>}
                  </DropdownMenu.RadioItem>
                ))}
              </DropdownMenu.RadioGroup>
            </DropdownMenu.Group>
          ))}
        </DropdownMenu.Content>
      </DropdownMenu.Portal>
    </DropdownMenu.Root>
  );
}
