import { Menu as BaseMenu } from "@base-ui/react/menu";
import {
  createContext,
  type KeyboardEvent as ReactKeyboardEvent,
  type ReactNode,
  useContext,
  useState,
} from "react";
import { buttonLook, PLAIN_LOOK } from "./button-look";
import {
  isInputMethodKey,
  PANEL_MARKER,
  type PortalContainer,
  type RestoreFocus,
  stopPopupKey,
  usePopupFinalFocus,
  usePopupLayer,
} from "./layers";
import { CHECK_PATH, LIST_MARK, LIST_ROW, MENU_POPUP, MENU_ROW } from "./list-row";
import { usePaletteMark } from "./PaletteScope";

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
  modal = false,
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
        modal={modal}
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

function keepInputMethodKeyOut(event: ReactKeyboardEvent) {
  const { key, nativeEvent, target } = event;
  if (key !== "Enter" && key !== " ") return;
  if (!(target instanceof Element) || !target.matches('[role^="menuitem"]')) return;
  if (isInputMethodKey(nativeEvent)) event.stopPropagation();
}

export type MenuTriggerProps<Payload = unknown> = Omit<
  BaseMenu.Trigger.Props<Payload>,
  "className"
> & { className?: string; keepSelection?: boolean; variant?: "ghost" | "plain" };

export function MenuTrigger<Payload = unknown>({
  keepSelection = false,
  variant = "ghost",
  className,
  render,
  onMouseDown,
  ...props
}: MenuTriggerProps<Payload>) {
  const { held } = useContext(MenuContext);
  const palette = usePaletteMark();
  return (
    <BaseMenu.Trigger
      {...props}
      {...(render ? undefined : palette)}
      data-design-focus=""
      render={render}
      className={
        render
          ? className
          : `${variant === "plain" ? PLAIN_LOOK : buttonLook("ghost", false)} ${className ?? ""}`
      }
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

function triggerOf(menu: HTMLElement, anchor: MenuPopupProps["anchor"]) {
  const own = menu.ownerDocument.querySelector(`[aria-controls="${CSS.escape(menu.id)}"]`);
  if (own !== null) return own;
  const place = typeof anchor === "function" ? anchor() : anchor;
  const anchored = place && "current" in place ? place.current : place;
  return anchored instanceof Element ? anchored : null;
}

function takeKeyOnce(event: ReactKeyboardEvent<HTMLElement>, anchor: MenuPopupProps["anchor"]) {
  const { currentTarget: menu, key, target } = event;
  if (key !== "Enter" && key !== " ") return;
  if (!(target instanceof Element) || !target.matches('[role^="menuitem"]')) return;
  if (!menu.contains(target)) return;
  if (event.repeat) {
    event.preventDefault();
    event.stopPropagation();
    return;
  }
  const trigger = triggerOf(menu, anchor);
  const page = menu.ownerDocument;
  const hold = new AbortController();
  const heard = { capture: true, signal: hold.signal };
  const release = () => hold.abort();
  page.addEventListener(
    "keydown",
    (next) => {
      if (next.key !== key || isInputMethodKey(next)) return;
      if (!next.repeat) release();
      else if (trigger !== null && next.composedPath().includes(trigger)) {
        next.preventDefault();
        next.stopPropagation();
      }
    },
    heard
  );
  page.addEventListener("keyup", (next) => next.key === key && release(), heard);
  page.defaultView?.addEventListener("blur", release, { signal: hold.signal });
}

export function MenuPopup({
  className,
  side,
  align,
  sideOffset = 4,
  alignOffset,
  anchor,
  container,
  onKeyDown,
  onKeyDownCapture,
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
        onKeyDownCapture={keepInputMethodKeyOut}
      >
        <BaseMenu.Popup
          {...props}
          {...PANEL_MARKER}
          {...usePaletteMark()}
          finalFocus={finalFocus}
          onKeyDown={(event) => {
            onKeyDown?.(event);
            stopPopupKey(event);
          }}
          onKeyDownCapture={(event) => {
            onKeyDownCapture?.(event);
            takeKeyOnce(event, anchor);
          }}
          className={`${MENU_POPUP} ${placement.layer} ${className ?? ""}`}
        />
      </BaseMenu.Positioner>
    </BaseMenu.Portal>
  );
}

const nameOf = (label: string | undefined, children: ReactNode) =>
  label ?? (typeof children === "string" ? children : undefined);

export type MenuItemProps = Omit<BaseMenu.Item.Props, "className"> & { className?: string };
export function MenuItem({ className, ...props }: MenuItemProps) {
  return (
    <BaseMenu.Item
      {...props}
      label={nameOf(props.label, props.children)}
      {...usePaletteMark()}
      data-design-focus=""
      className={`${MENU_ROW} ${className ?? ""}`}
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
      label={nameOf(props.label, children)}
      {...usePaletteMark()}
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
      label={nameOf(props.label, children)}
      {...usePaletteMark()}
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
    <BaseMenu.Separator
      {...props}
      {...usePaletteMark()}
      className={`my-1 border-t border-border ${className ?? ""}`}
    />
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
      {...usePaletteMark()}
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
      label={nameOf(props.label, props.children)}
      {...usePaletteMark()}
      data-design-focus=""
      className={`${LIST_ROW} cursor-pointer ${className ?? ""}`}
    />
  );
}
