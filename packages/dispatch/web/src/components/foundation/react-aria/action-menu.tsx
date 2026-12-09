import type { ReactNode } from "react";
import {
  Button,
  Menu,
  MenuItem,
  MenuSection,
  MenuTrigger,
  Popover,
  Separator,
} from "react-aria-components";

import type { ActionMenuProps } from "../action-menu";
import { ACTIVE, itemKeys, POPUP_LAYER } from "../parts";

/** The card's **More actions** on React Aria's menu: each group a section under a separator, a
 *  refused item disabled, and each item's key run from the open menu. */
export function ActionMenuReactAria({
  children,
  groups,
  itemClassName,
  keyClassName,
  onOpenChange,
  onRun,
  open,
  popupClassName,
  ruleClassName,
  triggerClassName,
  triggerRef,
  wordsMark,
}: ActionMenuProps): ReactNode {
  const items = groups.flat();
  return (
    <MenuTrigger isOpen={open} onOpenChange={onOpenChange}>
      <Button
        aria-label="More actions"
        className={triggerClassName}
        data-ask-menu-button=""
        ref={triggerRef}
      >
        {children}
      </Button>
      <Popover className={`${POPUP_LAYER} ${popupClassName}`} offset={4} placement="bottom end">
        {/* biome-ignore lint/a11y/noStaticElementInteractions: the capture of each item's key before the menu's typeahead hears it; the menu inside is the control. */}
        <div data-ask-menu="" onKeyDownCapture={itemKeys(groups, onRun)}>
          <Menu
            aria-label="More actions"
            className="outline-none"
            disabledKeys={items.filter((item) => item.refused !== undefined).map((item) => item.id)}
            onAction={(key) => {
              const item = items.find((one) => one.id === key);
              if (item !== undefined) onRun(item);
            }}
          >
            {groups.flatMap((group, index) => [
              index === 0 ? null : (
                <Separator className={ruleClassName} key={`rule-${group[0]?.id ?? index}`} />
              ),
              <MenuSection id={group[0]?.id ?? String(index)} key={group[0]?.id ?? index}>
                {group.map((item) => (
                  <MenuItem
                    className={`${itemClassName} ${ACTIVE.reactAria}`}
                    data-ask-menu-item={item.id}
                    id={item.id}
                    key={item.id}
                    textValue={item.label}
                  >
                    <span {...wordsMark}>{item.label}</span>
                    <kbd className={keyClassName}>{item.hotkey}</kbd>
                  </MenuItem>
                ))}
              </MenuSection>,
            ])}
          </Menu>
        </div>
      </Popover>
    </MenuTrigger>
  );
}
