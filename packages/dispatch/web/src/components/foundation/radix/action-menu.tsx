import * as DropdownMenu from "@radix-ui/react-dropdown-menu";
import { Fragment, type ReactNode } from "react";

import type { ActionMenuProps } from "../action-menu";
import { ACTIVE, itemKeys, POPUP_LAYER } from "../parts";

/** The card's **More actions** on Radix's dropdown menu: each group under a separator, a
 *  refused item disabled, and each item's key run from the open menu. */
export function ActionMenuRadix({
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
    <DropdownMenu.Root onOpenChange={onOpenChange} open={open}>
      <DropdownMenu.Trigger
        aria-label="More actions"
        className={triggerClassName}
        data-ask-menu-button=""
        // A press here must not take the reader's selection of words, which Define reads.
        onMouseDown={(event) => event.preventDefault()}
        ref={triggerRef}
        title={triggerTitle}
      >
        {children}
      </DropdownMenu.Trigger>
      <DropdownMenu.Portal>
        <DropdownMenu.Content
          align="end"
          aria-label="More actions"
          className={`${POPUP_LAYER} ${popupClassName}`}
          collisionPadding={8}
          data-ask-menu=""
          // Escape returns to the trigger; an action that opened a different dialog keeps
          // the focus that dialog has already taken.
          onCloseAutoFocus={(event) => {
            const active = document.activeElement;
            const dialog = active instanceof HTMLElement ? active.closest('[role="dialog"]') : null;
            if (dialog !== null && !dialog.contains(triggerRef.current)) event.preventDefault();
          }}
          onKeyDownCapture={itemKeys(groups, onRun)}
          sideOffset={4}
        >
          {groups.map((group, index) => (
            <Fragment key={group[0]?.id ?? index}>
              {index === 0 ? null : <DropdownMenu.Separator className={ruleClassName} />}
              {group.map((item) => (
                <DropdownMenu.Item
                  aria-keyshortcuts={item.hotkey === "Esc" ? "Escape" : item.hotkey}
                  className={`${itemClassName} ${ACTIVE.radix}`}
                  data-ask-menu-item={item.id}
                  disabled={item.refused !== undefined}
                  key={item.id}
                  onSelect={() => onRun(item)}
                  title={item.refused}
                >
                  <span {...wordsMark}>{item.label}</span>
                  <kbd className={keyClassName}>{item.hotkey}</kbd>
                </DropdownMenu.Item>
              ))}
            </Fragment>
          ))}
        </DropdownMenu.Content>
      </DropdownMenu.Portal>
    </DropdownMenu.Root>
  );
}
