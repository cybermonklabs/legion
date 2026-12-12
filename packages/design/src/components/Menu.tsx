import { Menu as BaseMenu } from "@base-ui/react/menu";
import { createContext, useContext, useState } from "react";
import { PANEL_ATTRIBUTE } from "../shell/keymap";
import { type OverlayFinalFocus, useOverlayFinalFocus, usePopupLayerClass } from "./overlay-layer";
import { buttonClassName, FIELD_LABEL_CLASS, MENU_ITEM_CLASS, MENU_LIST_CLASS } from "./recipes";

const MenuContext = createContext<{
  held: boolean;
  finalFocus: OverlayFinalFocus;
}>({ held: false, finalFocus: () => true });

export type MenuProps<Payload = unknown> = BaseMenu.Root.Props<Payload> & {
  held?: boolean;
  restoreFocusTo?: () => HTMLElement | false | null | undefined;
};

/** Base UI owns navigation and dismissal; a held menu rejects only requests to open. */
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
  const finalFocus = useOverlayFinalFocus(open, restoreFocusTo);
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
> & {
  className?: string;
  keepSelection?: boolean;
};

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
      render={render}
      className={render ? className : buttonClassName({ className })}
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
  };

export function MenuPopup({
  className,
  side,
  align,
  sideOffset = 4,
  alignOffset,
  anchor,
  ...props
}: MenuPopupProps) {
  const layer = usePopupLayerClass();
  const { finalFocus } = useContext(MenuContext);
  return (
    <BaseMenu.Portal>
      <BaseMenu.Positioner
        side={side}
        align={align}
        sideOffset={sideOffset}
        alignOffset={alignOffset}
        anchor={anchor}
        className={layer}
      >
        <BaseMenu.Popup
          {...props}
          {...{ [PANEL_ATTRIBUTE]: "" }}
          finalFocus={finalFocus}
          className={[MENU_LIST_CLASS, layer, className].filter(Boolean).join(" ")}
        />
      </BaseMenu.Positioner>
    </BaseMenu.Portal>
  );
}

export type MenuItemProps = Omit<BaseMenu.Item.Props, "className"> & { className?: string };
export function MenuItem({ className, ...props }: MenuItemProps) {
  return (
    <BaseMenu.Item {...props} className={[MENU_ITEM_CLASS, className].filter(Boolean).join(" ")} />
  );
}

export type MenuCheckboxItemProps = Omit<BaseMenu.CheckboxItem.Props, "className"> & {
  className?: string;
};
export function MenuCheckboxItem({ children, className, ...props }: MenuCheckboxItemProps) {
  return (
    <BaseMenu.CheckboxItem
      {...props}
      className={[MENU_ITEM_CLASS, className].filter(Boolean).join(" ")}
    >
      <span className="inline-flex size-4 shrink-0 items-center justify-center">
        <BaseMenu.CheckboxItemIndicator>
          <svg
            aria-hidden="true"
            viewBox="0 0 16 16"
            className="size-3"
            fill="none"
            stroke="currentColor"
            strokeWidth="2"
          >
            <path d="m3 8 3 3 7-7" />
          </svg>
        </BaseMenu.CheckboxItemIndicator>
      </span>
      {children}
    </BaseMenu.CheckboxItem>
  );
}

export type MenuRadioGroupProps = BaseMenu.RadioGroup.Props;
export const MenuRadioGroup = BaseMenu.RadioGroup;

export type MenuRadioItemProps = Omit<BaseMenu.RadioItem.Props, "className"> & {
  className?: string;
};
export function MenuRadioItem({ children, className, ...props }: MenuRadioItemProps) {
  return (
    <BaseMenu.RadioItem
      {...props}
      className={[MENU_ITEM_CLASS, className].filter(Boolean).join(" ")}
    >
      <span className="inline-flex size-4 shrink-0 items-center justify-center">
        <BaseMenu.RadioItemIndicator>
          <svg aria-hidden="true" viewBox="0 0 16 16" className="size-3" fill="currentColor">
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
    <BaseMenu.Separator
      {...props}
      className={["my-1 border-t border-border", className].filter(Boolean).join(" ")}
    />
  );
}

export type MenuGroupProps = BaseMenu.Group.Props;
export const MenuGroup = BaseMenu.Group;
export type MenuGroupLabelProps = Omit<BaseMenu.GroupLabel.Props, "className"> & {
  className?: string;
};
export function MenuGroupLabel({ className, ...props }: MenuGroupLabelProps) {
  return (
    <BaseMenu.GroupLabel
      {...props}
      className={[FIELD_LABEL_CLASS, "px-2 py-1", className].filter(Boolean).join(" ")}
    />
  );
}

export type MenuSubProps = Omit<BaseMenu.SubmenuRoot.Props, "closeParentOnEsc"> & {
  restoreFocusTo?: () => HTMLElement | null | undefined;
};
export function MenuSub({
  open: controlledOpen,
  defaultOpen = false,
  onOpenChange,
  restoreFocusTo,
  ...props
}: MenuSubProps) {
  const [uncontrolledOpen, setOpen] = useState(defaultOpen);
  const open = controlledOpen ?? uncontrolledOpen;
  const finalFocus = useOverlayFinalFocus(open, restoreFocusTo);
  return (
    <MenuContext.Provider value={{ held: false, finalFocus }}>
      <BaseMenu.SubmenuRoot
        {...props}
        open={open}
        closeParentOnEsc={false}
        onOpenChange={(next, details) => {
          onOpenChange?.(next, details);
          if (!details.isCanceled && controlledOpen === undefined) setOpen(next);
        }}
      />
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
      className={[MENU_ITEM_CLASS, className].filter(Boolean).join(" ")}
    />
  );
}
