import {
  Menu,
  MenuCheckboxItem,
  MenuItem,
  MenuPopup,
  type MenuPopupProps,
  type MenuProps,
} from "@legion/design/ui";
import { type ReactNode, type RefObject, useLayoutEffect, useRef, useState } from "react";

import type { BarActionProps } from "./BarAction";
import { ARM_ON_PRESS, useFocusPlace } from "./focus-place";
import { heldPress } from "./held-press";
import { useButtonKeys } from "./menu-item-keys";
import type { PanelItemProps } from "./PanelTrigger";
import { EnclosingPanel, usePanelNesting } from "./panel-nesting";
import { useRoomToOpen } from "./panel-room";

function itemsIn(menu: Element | null): HTMLElement[] {
  return [
    ...(menu?.querySelectorAll<HTMLElement>('[role="menuitem"], [role="menuitemcheckbox"]') ?? []),
  ];
}

export function MorePanelItem({ "aria-disabled": held, ref, ...props }: PanelItemProps): ReactNode {
  const keys = useButtonKeys();
  return (
    <MenuItem
      {...props}
      {...keys}
      closeOnClick={false}
      disabled={held === true}
      label={props["aria-label"]}
      ref={(item) => {
        ref.current = item;
      }}
    />
  );
}

export interface MoreMenuItemProps
  extends Pick<BarActionProps, "checked" | "label" | "onPress" | "refusal"> {
  readonly children: ReactNode;
}

export function MoreMenuItem({
  checked,
  children,
  label,
  onPress,
  refusal,
}: MoreMenuItemProps): ReactNode {
  const held = refusal !== undefined;
  const keys = useButtonKeys();
  const own = {
    ...keys,
    "aria-describedby": refusal?.id,
    "aria-label": held ? label : undefined,
    disabled: held,
    label,
  };
  const press = heldPress(held, onPress).onClick;
  return checked === undefined ? (
    <MenuItem
      {...own}
      onClick={(event) => {
        event.preventBaseUIHandler();
        press(event);
      }}
    >
      {children}
    </MenuItem>
  ) : (
    <MenuCheckboxItem {...own} checked={checked} onClick={press}>
      {children}
    </MenuCheckboxItem>
  );
}

export interface MoreMenuBodyProps {
  readonly anchorRef: RefObject<HTMLButtonElement | null>;
  readonly children: ReactNode;
  readonly label: string;
  readonly onOpenChange: (open: boolean) => void;
}

export function MoreMenuBody({
  anchorRef,
  children,
  label,
  onOpenChange,
}: MoreMenuBodyProps): ReactNode {
  const [popup, setPopup] = useState<HTMLDivElement | null>(null);
  const { hold } = usePanelNesting(popup, anchorRef, () => onOpenChange(false));
  useRoomToOpen(popup, anchorRef);
  const focusedAt = useRef(0);
  const noteFocus = useFocusPlace(
    () => popup,
    () => {
      const items = itemsIn(popup);
      return items[focusedAt.current] ?? items.at(-1) ?? popup;
    }
  );
  useLayoutEffect(() => {
    itemsIn(popup)[0]?.focus({ preventScroll: true });
  }, [popup]);
  const shut = () => {
    if (popup?.contains(document.activeElement)) anchorRef.current?.focus();
    onOpenChange(false);
  };
  const change: MenuProps["onOpenChange"] = (_open, details) => {
    const { event, reason } = details;
    const onAnchor = event.target instanceof Node && anchorRef.current?.contains(event.target);
    if (reason === "focus-out" || (reason === "outside-press" && onAnchor)) details.cancel();
    else shut();
  };
  const onKeyDown: MenuPopupProps["onKeyDown"] = (event) => {
    const { currentTarget: menu, key, shiftKey, target } = event;
    if (!(target instanceof HTMLElement && menu.contains(target))) {
      event.preventBaseUIHandler();
      return;
    }
    if (key !== "Tab") return;
    event.preventBaseUIHandler();
    event.preventDefault();
    const items = itemsIn(menu);
    const next = items[items.indexOf(target) + (shiftKey ? -1 : 1)];
    if (next === undefined) shut();
    else next.focus();
  };
  return (
    <Menu
      highlightItemOnHover={false}
      loopFocus={false}
      onOpenChange={change}
      open
      restoreFocusTo={() => false}
    >
      <MenuPopup
        {...ARM_ON_PRESS}
        align="end"
        anchor={anchorRef}
        aria-label={label}
        onFocus={(event) => {
          noteFocus(event);
          const at = itemsIn(popup).indexOf(event.target);
          if (at !== -1) focusedAt.current = at;
        }}
        onKeyDown={onKeyDown}
        ref={setPopup}
      >
        <EnclosingPanel.Provider value={hold}>{children}</EnclosingPanel.Provider>
      </MenuPopup>
    </Menu>
  );
}
