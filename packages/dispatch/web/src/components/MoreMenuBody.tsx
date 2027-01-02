import {
  Menu,
  MenuCheckboxItem,
  MenuItem,
  type MenuItemProps,
  MenuPopup,
  type MenuPopupProps,
  type MenuProps,
} from "@legion/design/ui";
import {
  type KeyboardEvent,
  type MouseEvent as ReactMouseEvent,
  type ReactNode,
  type RefObject,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { flushSync } from "react-dom";

import { isPlainClick } from "../lib/plain-click";
import type { MoreRowChoice } from "./bar-action-choice";
import { ARM_ON_PRESS, armHeldControl, registerDialogOpener, useFocusPlace } from "./focus-place";
import { heldPress } from "./held-press";
import type { PanelItemProps } from "./panel-item";
import { EnclosingPanel, usePanelNesting } from "./panel-nesting";
import { useRoomToOpen } from "./panel-room";

function itemsIn(menu: Element | null): HTMLElement[] {
  return [
    ...(menu?.querySelectorAll<HTMLElement>('[role="menuitem"], [role="menuitemcheckbox"]') ?? []),
  ];
}

export function MorePanelItem({ "aria-disabled": held, ref, ...props }: PanelItemProps): ReactNode {
  return (
    <MenuItem
      {...props}
      closeOnClick={false}
      disabled={held === true}
      label={props["aria-label"]}
      ref={(item) => {
        ref.current = item;
      }}
    />
  );
}

export interface MoreMenuItemProps extends MoreRowChoice {
  readonly children: ReactNode;
  readonly onLeave?: () => void;
  readonly title?: string;
}

export function MoreMenuItem({
  checked,
  children,
  held: kept = false,
  href,
  label,
  name,
  onLeave,
  onPress,
  opens,
  pending = false,
  refusal,
  title,
}: MoreMenuItemProps): ReactNode {
  const out = kept || pending;
  const held = out || refusal !== undefined;
  const own: Omit<MenuItemProps, "children"> = {
    "aria-busy": out || undefined,
    "aria-describedby": refusal?.id,
    "aria-haspopup": opens,
    "aria-label": name ?? (refusal === undefined ? undefined : label),
    disabled: held,
    label,
    onClickCapture: held
      ? ({ currentTarget }) => currentTarget.focus({ preventScroll: true })
      : undefined,
    title,
  };
  const press = (event: ReactMouseEvent<HTMLElement>) => {
    const followsHere = href !== undefined && isPlainClick(event.nativeEvent);
    if (followsHere) event.preventDefault();
    heldPress(held, (row) => {
      onLeave?.();
      if (href === undefined || followsHere) onPress(row);
    }).onClick(event);
  };
  return checked === undefined ? (
    <MenuItem
      {...own}
      onClick={(event) => {
        event.preventBaseUIHandler();
        press(event);
      }}
      render={href === undefined ? undefined : <a href={href}>{children}</a>}
    >
      {children}
    </MenuItem>
  ) : (
    <MenuCheckboxItem {...own} checked={checked} onClick={press}>
      {children}
    </MenuCheckboxItem>
  );
}

export interface MenuEntry {
  readonly row: number;
}

export interface MoreMenuBodyProps {
  readonly anchorRef: RefObject<HTMLButtonElement | null>;
  readonly children: ReactNode;
  readonly entry: MenuEntry;
  readonly label: string;
  readonly marks?: Readonly<Record<`data-${string}`, string>>;
  readonly onClose: () => void;
  readonly onKey?: (event: KeyboardEvent<HTMLElement>) => boolean;
  readonly under?: RefObject<HTMLElement | null>;
}

export function MoreMenuBody({
  anchorRef,
  children,
  entry,
  label,
  marks,
  onClose,
  onKey,
  under,
}: MoreMenuBodyProps): ReactNode {
  const [popup, setPopup] = useState<HTMLDivElement | null>(null);
  const { hold, inner } = usePanelNesting(popup, anchorRef, onClose);
  useRoomToOpen(popup, under ?? anchorRef);
  const focusedAt = useRef(0);
  const noteFocus = useFocusPlace(
    () => popup,
    () => {
      const items = itemsIn(popup);
      return items[focusedAt.current] ?? items.at(-1) ?? popup;
    }
  );
  useLayoutEffect(() => {
    if (popup !== null) registerDialogOpener(popup, () => anchorRef.current);
  }, [anchorRef, popup]);
  useLayoutEffect(() => {
    itemsIn(popup).at(entry.row)?.focus({ preventScroll: true });
  }, [entry, popup]);
  useLayoutEffect(() => {
    const anchor = anchorRef.current;
    if (popup === null || anchor === null) return;
    return () => {
      if (!popup.contains(document.activeElement)) return;
      anchor.focus({ preventScroll: true });
      armHeldControl(anchor, popup);
    };
  }, [anchorRef, popup]);
  const holds = (target: EventTarget | null) =>
    target instanceof Node && [popup, ...inner].some((panel) => panel?.contains(target));
  const onAnchor = (target: EventTarget | null) =>
    target instanceof Node && anchorRef.current?.contains(target) === true;
  const shut = (options?: FocusOptions) => {
    if (holds(document.activeElement)) anchorRef.current?.focus(options);
    onClose();
  };
  const change: MenuProps["onOpenChange"] = (_open, details) => {
    const { event, reason } = details;
    const press = reason === "outside-press";
    const swiped = event.type.startsWith("touch") && !onAnchor(event.target);
    const heldEscape = reason === "escape-key" && event instanceof KeyboardEvent && event.repeat;
    if (heldEscape || reason === "focus-out" || (press && !swiped)) details.cancel();
    else shut({ preventScroll: press });
  };
  const pressedOutside = useRef(false);
  const hear = useRef((_event: MouseEvent) => {});
  hear.current = ({ detail, target, type }) => {
    const outside = !holds(target);
    if (type === "pointerdown") pressedOutside.current = outside;
    else if (!outside) pressedOutside.current = false;
    else if (type === "click" && (detail === 0 || pressedOutside.current)) {
      pressedOutside.current = false;
      if (!onAnchor(target)) shut({ preventScroll: true });
    }
  };
  useLayoutEffect(() => {
    const listen = (event: MouseEvent) => hear.current(event);
    const heard = ["pointerdown", "pointerup", "click"] as const;
    for (const type of heard) document.addEventListener(type, listen, true);
    return () => {
      for (const type of heard) document.removeEventListener(type, listen, true);
    };
  }, []);
  const onKeyDown: MenuPopupProps["onKeyDown"] = (event) => {
    const { currentTarget: menu, key, shiftKey, target } = event;
    if (!(target instanceof HTMLElement && menu.contains(target))) {
      event.preventBaseUIHandler();
      return;
    }
    if (onKey?.(event) === true) {
      event.preventDefault();
      event.preventBaseUIHandler();
      return;
    }
    if (key !== "Tab") return;
    event.preventBaseUIHandler();
    if (shiftKey) event.preventDefault();
    flushSync(() => shut());
  };
  return (
    <Menu highlightItemOnHover={false} onOpenChange={change} open restoreFocusTo={() => false}>
      <MenuPopup
        {...ARM_ON_PRESS}
        {...marks}
        align={under === undefined ? "end" : "start"}
        anchor={under ?? anchorRef}
        aria-label={label}
        onFocus={(event) => {
          noteFocus(event);
          const at = itemsIn(popup).indexOf(event.target);
          if (at !== -1) focusedAt.current = at;
        }}
        onKeyDown={onKeyDown}
        ref={setPopup}
        staysInWindow
      >
        <EnclosingPanel.Provider value={hold}>{children}</EnclosingPanel.Provider>
      </MenuPopup>
    </Menu>
  );
}
