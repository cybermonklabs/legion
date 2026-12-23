import { Menu as BaseMenu } from "@base-ui/react/menu";
import { createContext, useContext, useState } from "react";
import { buttonLook } from "./Button";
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

export type MenuRadioItemProps = Omit<
  BaseMenu.RadioItem.Props,
  "className" | "render" | "value"
> & { className?: string } & (
    // The input exposes native radio semantics; the menu still handles arrows and activation.
    | { nativeRadio: true; render?: never; value: string }
    | {
        nativeRadio?: false;
        render?: BaseMenu.RadioItem.Props["render"];
        value: BaseMenu.RadioItem.Props["value"];
      }
  );
export function MenuRadioItem({
  children,
  className,
  nativeRadio,
  render,
  value,
  ...props
}: MenuRadioItemProps) {
  return (
    <BaseMenu.RadioItem
      {...props}
      data-design-focus=""
      className={`${LIST_ROW} cursor-pointer ${className ?? ""}`}
      render={
        nativeRadio
          ? ({ "aria-checked": _checked, children, className, role: _role, ...item }, state) => (
              <label className="relative block">
                <input
                  {...item}
                  checked={state.checked}
                  className="peer absolute inset-0 size-full cursor-pointer opacity-0"
                  readOnly
                  type="radio"
                  value={value}
                />
                <span
                  className={`${className} peer-focus-visible:ring-2 peer-focus-visible:ring-focus ${state.highlighted ? "bg-surface-hover" : ""}`}
                >
                  {children}
                </span>
              </label>
            )
          : render
      }
      value={value}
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
