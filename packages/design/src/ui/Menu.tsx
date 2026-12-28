import { Menu as BaseMenu } from "@base-ui/react/menu";
import { createContext, useContext, useState } from "react";
import { buttonLook } from "./Button";
import { IconButton } from "./IconButton";
import {
  isInputMethodKey,
  PANEL_MARKER,
  type PortalContainer,
  type RestoreFocus,
  stopPopupKey,
  usePopupFinalFocus,
  usePopupLayer,
} from "./layers";
import { CHECK_PATH, LIST_MARK, LIST_ROW, POPUP_SURFACE, SCROLL_LIST } from "./list-row";

const MenuContext = createContext<{
  held: boolean;
  finalFocus?: BaseMenu.Popup.Props["finalFocus"];
}>({ held: false });

export type MenuProps<Payload = unknown> = BaseMenu.Root.Props<Payload> & {
  held?: boolean;
  restoreFocusTo?: RestoreFocus;
};

export function Menu<Payload = unknown>({
  open: controlledOpen,
  defaultOpen = false,
  onOpenChange,
  held = false,
  restoreFocusTo,
  ...props
}: MenuProps<Payload>) {
  const [uncontrolledOpen, setOpen] = useState(defaultOpen);
  const open = controlledOpen ?? uncontrolledOpen;
  const finalFocus = usePopupFinalFocus(open, restoreFocusTo);
  return (
    <MenuContext.Provider value={{ held, finalFocus }}>
      <BaseMenu.Root
        {...props}
        open={open}
        onOpenChange={(next, details) => {
          if (held && next) {
            details.cancel();
            return;
          }
          if (details.event instanceof KeyboardEvent && isInputMethodKey(details.event)) {
            details.cancel();
            details.allowPropagation();
            return;
          }
          onOpenChange?.(next, details);
          if (!details.isCanceled && controlledOpen === undefined) setOpen(next);
        }}
      />
    </MenuContext.Provider>
  );
}

export type MenuTriggerProps<Payload = unknown> = Omit<
  BaseMenu.Trigger.Props<Payload>,
  "className"
> & { className?: string; keepSelection?: boolean };

export function MenuTrigger<Payload = unknown>({
  keepSelection = false,
  className,
  render,
  onMouseDown,
  ...props
}: MenuTriggerProps<Payload>) {
  const { held } = useContext(MenuContext);
  return (
    <BaseMenu.Trigger
      {...props}
      data-design-focus=""
      render={render}
      className={render ? className : `${buttonLook("ghost", false)} ${className ?? ""}`}
      aria-disabled={held || props["aria-disabled"] || undefined}
      onMouseDown={(event) => {
        if (keepSelection) event.preventDefault();
        onMouseDown?.(event);
      }}
    />
  );
}

export type MenuPopupProps = Omit<BaseMenu.Popup.Props, "className" | "finalFocus"> &
  Pick<BaseMenu.Positioner.Props, "side" | "align" | "sideOffset" | "alignOffset" | "anchor"> & {
    className?: string;
    container?: PortalContainer | null;
  };

export function MenuPopup({
  className,
  side,
  align,
  sideOffset = 4,
  alignOffset,
  anchor,
  container,
  onKeyDown,
  ...props
}: MenuPopupProps) {
  const placement = usePopupLayer(container);
  const { finalFocus } = useContext(MenuContext);
  return (
    <BaseMenu.Portal container={placement.container}>
      <BaseMenu.Positioner
        side={side}
        align={align}
        sideOffset={sideOffset}
        alignOffset={alignOffset}
        anchor={anchor}
        className={placement.layer}
      >
        <BaseMenu.Popup
          {...props}
          {...PANEL_MARKER}
          finalFocus={finalFocus}
          onKeyDown={(event) => {
            onKeyDown?.(event);
            stopPopupKey(event);
          }}
          className={`${POPUP_SURFACE} ${SCROLL_LIST} ${placement.layer} flex max-h-(--available-height) min-w-0 flex-col ${className ?? ""}`}
        />
      </BaseMenu.Positioner>
    </BaseMenu.Portal>
  );
}

export type MenuItemProps = Omit<BaseMenu.Item.Props, "className"> & { className?: string };
export function MenuItem({ className, ...props }: MenuItemProps) {
  return (
    <BaseMenu.Item
      {...props}
      data-design-focus=""
      className={`${LIST_ROW} cursor-pointer ${className ?? ""}`}
    />
  );
}

export type MenuCheckboxItemProps = Omit<BaseMenu.CheckboxItem.Props, "className"> & {
  className?: string;
};
export function MenuCheckboxItem({ children, className, ...props }: MenuCheckboxItemProps) {
  return (
    <BaseMenu.CheckboxItem
      {...props}
      data-design-focus=""
      className={`${LIST_ROW} cursor-pointer ${className ?? ""}`}
    >
      <span className={LIST_MARK}>
        <BaseMenu.CheckboxItemIndicator>
          <svg aria-hidden="true" viewBox="0 0 16 16" className="size-4" fill="none">
            <path d={CHECK_PATH} stroke="currentColor" strokeWidth="1.5" />
          </svg>
        </BaseMenu.CheckboxItemIndicator>
      </span>
      {children}
    </BaseMenu.CheckboxItem>
  );
}

export const MenuRadioGroup = BaseMenu.RadioGroup;
export type MenuRadioGroupProps = BaseMenu.RadioGroup.Props;

export type MenuRadioItemProps = Omit<BaseMenu.RadioItem.Props, "className"> & {
  className?: string;
};
export function MenuRadioItem({ children, className, ...props }: MenuRadioItemProps) {
  return (
    <BaseMenu.RadioItem
      {...props}
      data-design-focus=""
      className={`${LIST_ROW} cursor-pointer ${className ?? ""}`}
    >
      <span className={LIST_MARK}>
        <BaseMenu.RadioItemIndicator>
          <svg aria-hidden="true" viewBox="0 0 16 16" className="size-4" fill="currentColor">
            <circle cx="8" cy="8" r="3" />
          </svg>
        </BaseMenu.RadioItemIndicator>
      </span>
      {children}
    </BaseMenu.RadioItem>
  );
}

export type MenuSeparatorProps = Omit<BaseMenu.Separator.Props, "className"> & {
  className?: string;
};
export function MenuSeparator({ className, ...props }: MenuSeparatorProps) {
  return (
    <BaseMenu.Separator {...props} className={`my-1 border-t border-border ${className ?? ""}`} />
  );
}

export const MenuGroup = BaseMenu.Group;
export type MenuGroupProps = BaseMenu.Group.Props;

export type MenuGroupLabelProps = Omit<BaseMenu.GroupLabel.Props, "className"> & {
  className?: string;
};
export function MenuGroupLabel({ className, ...props }: MenuGroupLabelProps) {
  return (
    <BaseMenu.GroupLabel
      {...props}
      className={`px-2 py-1 text-xs text-text-muted ${className ?? ""}`}
    />
  );
}

export type MenuSubProps = Omit<BaseMenu.SubmenuRoot.Props, "closeParentOnEsc">;
export function MenuSub(props: MenuSubProps) {
  return (
    <MenuContext.Provider value={{ held: false }}>
      <BaseMenu.SubmenuRoot {...props} closeParentOnEsc={false} />
    </MenuContext.Provider>
  );
}

export type MenuSubTriggerProps = Omit<BaseMenu.SubmenuTrigger.Props, "className"> & {
  className?: string;
};
export function MenuSubTrigger({ className, ...props }: MenuSubTriggerProps) {
  return (
    <BaseMenu.SubmenuTrigger
      {...props}
      data-design-focus=""
      className={`${LIST_ROW} cursor-pointer ${className ?? ""}`}
    />
  );
}

export interface MenuActionValue {
  readonly kind: "menu";
  readonly label: string;
  readonly items: readonly {
    readonly label: string;
    readonly onPress: () => void;
    readonly disabled?: boolean;
  }[];
}

export function MenuAction({ action }: { readonly action: MenuActionValue }) {
  const occurrences = new Map<string, number>();
  return (
    <Menu>
      <MenuTrigger render={<IconButton icon="more" label={action.label} />} />
      <MenuPopup align="end" aria-label={action.label}>
        {action.items.map((item) => {
          const occurrence = occurrences.get(item.label) ?? 0;
          occurrences.set(item.label, occurrence + 1);
          return (
            <MenuItem
              disabled={item.disabled ?? false}
              key={`${occurrence}:${item.label}`}
              onClick={item.onPress}
            >
              {item.label}
            </MenuItem>
          );
        })}
      </MenuPopup>
    </Menu>
  );
}
