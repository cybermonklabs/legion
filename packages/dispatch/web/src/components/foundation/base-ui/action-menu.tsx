import { Menu } from "@base-ui/react/menu";
import { Fragment, type ReactNode } from "react";

import type { ActionMenuProps } from "../action-menu";
import { ACTIVE, itemKeys, POPUP_LAYER } from "../parts";

/** The card's **More actions** on Base UI's menu: each group under a separator, a refused item
 *  disabled, and each item's key run from the open menu. */
export function ActionMenuBaseUi({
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
  triggerTitle,
  wordsMark,
}: ActionMenuProps): ReactNode {
  return (
    <Menu.Root onOpenChange={(next) => onOpenChange(next)} open={open}>
      <Menu.Trigger
        aria-label="More actions"
        className={triggerClassName}
        data-ask-menu-button=""
        // A press here must not take the reader's selection of words, which Define reads.
        onMouseDown={(event) => event.preventDefault()}
        ref={triggerRef}
        title={triggerTitle}
      >
        {children}
      </Menu.Trigger>
      <Menu.Portal>
        <Menu.Positioner align="end" className={POPUP_LAYER} collisionPadding={8} sideOffset={4}>
          <Menu.Popup
            aria-label="More actions"
            className={popupClassName}
            data-ask-menu=""
            onKeyDownCapture={itemKeys(groups, onRun)}
          >
            {groups.map((group, index) => (
              <Fragment key={group[0]?.id ?? index}>
                {index === 0 ? null : <Menu.Separator className={ruleClassName} />}
                {group.map((item) => (
                  <Menu.Item
                    aria-keyshortcuts={item.hotkey === "Esc" ? "Escape" : item.hotkey}
                    className={`${itemClassName} ${ACTIVE.baseUi}`}
                    data-ask-menu-item={item.id}
                    disabled={item.refused !== undefined}
                    key={item.id}
                    onClick={() => onRun(item)}
                    title={item.refused}
                  >
                    <span {...wordsMark}>{item.label}</span>
                    <kbd className={keyClassName}>{item.hotkey}</kbd>
                  </Menu.Item>
                ))}
              </Fragment>
            ))}
          </Menu.Popup>
        </Menu.Positioner>
      </Menu.Portal>
    </Menu.Root>
  );
}
