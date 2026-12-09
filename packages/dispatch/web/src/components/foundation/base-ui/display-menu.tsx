import { Menu } from "@base-ui/react/menu";
import type { ReactNode } from "react";

import { CONTROL } from "../../control-names";
import type { DisplayMenuProps } from "../../DisplayMenu";
import { ACTIVE, CHOSEN, displayTrigger, GROUP_LABEL, POPUP_BOX, POPUP_LAYER, ROW, useHeldInPanel } from "../parts";

/** The display menu on Base UI's menu: a radio group for each section. A choice leaves
 *  the menu open unless the menu ends on a choice (`closeOnChoice`). */
export function DisplayMenuBaseUi(props: DisplayMenuProps): ReactNode {
  const { closeOnChoice = false, label, onOpenChange, open, role, sections } = props;
  const trigger = displayTrigger(props);
  const held = useHeldInPanel();
  return (
    <Menu.Root onOpenChange={(next) => onOpenChange(next)} open={open}>
      <Menu.Trigger
        aria-label={trigger.name}
        className={trigger.className}
        data-control={CONTROL.displayMenu}
        role={role}
      >
        {trigger.face}
      </Menu.Trigger>
      <Menu.Portal>
        <Menu.Positioner
          align={role === undefined ? "start" : "end"}
          className={POPUP_LAYER}
          collisionPadding={8}
          sideOffset={4}
        >
          <Menu.Popup
            aria-label={label}
            className={`${POPUP_BOX} max-h-[var(--available-height)] w-64 overflow-y-auto`}
            data-anchored-panel=""
            ref={held}
          >
            {sections.map((section) => (
              <Menu.RadioGroup
                className="py-1"
                key={section.id}
                onValueChange={(value) => section.onChange(value as string)}
                value={section.value}
              >
                {section.label === undefined ? null : (
                  <Menu.GroupLabel className={GROUP_LABEL}>{section.label}</Menu.GroupLabel>
                )}
                {section.options.map((option) => (
                  <Menu.RadioItem
                    className={`${ROW} ${ACTIVE.baseUi} ${option.value === section.value ? CHOSEN : ""}`}
                    closeOnClick={closeOnChoice}
                    key={option.value}
                    onClick={() => {
                      if (option.value === section.value) section.onChosenPress?.(option.value);
                    }}
                    value={option.value}
                  >
                    <span className="inline-flex size-4 shrink-0 items-center justify-center">
                      <Menu.RadioItemIndicator>●</Menu.RadioItemIndicator>
                    </span>
                    {option.label}
                    {option.detail === undefined ? null : <> {option.detail}</>}
                  </Menu.RadioItem>
                ))}
              </Menu.RadioGroup>
            ))}
          </Menu.Popup>
        </Menu.Positioner>
      </Menu.Portal>
    </Menu.Root>
  );
}
