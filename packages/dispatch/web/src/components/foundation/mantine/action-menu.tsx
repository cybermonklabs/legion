import { Menu } from "@mantine/core";
import { Fragment, type ReactNode } from "react";

import type { ActionMenuProps } from "../action-menu";
import { itemKeys } from "../parts";

/** The card's **More actions** on Mantine's menu, in Mantine's own look: each group under a
 *  divider, a refused item disabled, and each item's key run from the open menu. */
export function ActionMenuMantine({
  children,
  groups,
  keyClassName,
  onOpenChange,
  onRun,
  open,
  triggerClassName,
  triggerRef,
  triggerTitle,
  wordsMark,
}: ActionMenuProps): ReactNode {
  return (
    <Menu offset={4} onChange={onOpenChange} opened={open} position="bottom-end" width={240} zIndex={310}>
      <Menu.Target>
        <button
          aria-label="More actions"
          className={triggerClassName}
          data-ask-menu-button=""
          // A press here must not take the reader's selection of words, which Define reads.
          onMouseDown={(event) => event.preventDefault()}
          ref={triggerRef}
          title={triggerTitle}
          type="button"
        >
          {children}
        </button>
      </Menu.Target>
      <Menu.Dropdown
        aria-label="More actions"
        data-ask-menu=""
        onKeyDownCapture={itemKeys(groups, onRun)}
      >
        {groups.map((group, index) => (
          <Fragment key={group[0]?.id ?? index}>
            {index === 0 ? null : <Menu.Divider />}
            {group.map((item) => (
              <Menu.Item
                aria-keyshortcuts={item.hotkey === "Esc" ? "Escape" : item.hotkey}
                data-ask-menu-item={item.id}
                disabled={item.refused !== undefined}
                key={item.id}
                onClick={() => onRun(item)}
                rightSection={<kbd className={keyClassName}>{item.hotkey}</kbd>}
                title={item.refused}
              >
                <span {...wordsMark}>{item.label}</span>
              </Menu.Item>
            ))}
          </Fragment>
        ))}
      </Menu.Dropdown>
    </Menu>
  );
}
