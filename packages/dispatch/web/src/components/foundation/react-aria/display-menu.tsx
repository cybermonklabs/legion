import type { ReactNode } from "react";
import { Button, Header, Menu, MenuItem, MenuSection, MenuTrigger, Popover } from "react-aria-components";

import { CONTROL } from "../../control-names";
import type { DisplayMenuProps } from "../../DisplayMenu";
import { ACTIVE, CHOSEN, displayTrigger, GROUP_LABEL, POPUP_BOX, POPUP_LAYER, ROW, useHeldInPanel } from "../parts";

/** The display menu on React Aria's menu: a section of single selection for each of the menu's
 *  sections. A choice leaves the menu open unless the menu ends on a choice (`closeOnChoice`). */
export function DisplayMenuReactAria(props: DisplayMenuProps): ReactNode {
  const { closeOnChoice = false, label, onOpenChange, open, role, sections } = props;
  const trigger = displayTrigger(props);
  const held = useHeldInPanel();
  return (
    <MenuTrigger isOpen={open} onOpenChange={onOpenChange}>
      <Button
        aria-label={trigger.name}
        className={trigger.className}
        data-control={CONTROL.displayMenu}
      >
        {trigger.face}
      </Button>
      <Popover
        className={POPUP_LAYER}
        data-anchored-panel=""
        ref={held}
        offset={4}
        placement={role === undefined ? "bottom start" : "bottom end"}
      >
        <Menu
          aria-label={label}
          className={`${POPUP_BOX} max-h-[inherit] w-64 overflow-y-auto`}
          shouldCloseOnSelect={closeOnChoice}
        >
          {sections.map((section) => (
            <MenuSection
              className="py-1"
              disallowEmptySelection
              id={section.id}
              key={section.id}
              onSelectionChange={(keys) => {
                if (keys === "all") return;
                const [key] = [...keys];
                const picked = section.options.find((option) => `${section.id}:${option.value}` === key);
                if (picked !== undefined && picked.value !== section.value) section.onChange(picked.value);
              }}
              selectedKeys={[`${section.id}:${section.value}`]}
              selectionMode="single"
            >
              {section.label === undefined ? null : (
                <Header className={GROUP_LABEL}>{section.label}</Header>
              )}
              {section.options.map((option) => (
                <MenuItem
                  className={`${ROW} ${ACTIVE.reactAria} ${option.value === section.value ? CHOSEN : ""}`}
                  id={`${section.id}:${option.value}`}
                  key={option.value}
                  onAction={() => {
                    if (option.value === section.value) section.onChosenPress?.(option.value);
                  }}
                  textValue={option.label}
                >
                  {({ isSelected }) => (
                    <>
                      <span className="inline-flex size-4 shrink-0 items-center justify-center">
                        {isSelected ? "●" : null}
                      </span>
                      {option.label}
                      {option.detail === undefined ? null : <> {option.detail}</>}
                    </>
                  )}
                </MenuItem>
              ))}
            </MenuSection>
          ))}
        </Menu>
      </Popover>
    </MenuTrigger>
  );
}
