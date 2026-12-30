import { Menu as BaseMenu } from "@base-ui/react/menu";
import {
  createContext,
  type KeyboardEvent as ReactKeyboardEvent,
  type ReactNode,
  useContext,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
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
import { CHECK_PATH, LIST_MARK, LIST_ROW, MENU_POPUP, MENU_ROW } from "./list-row";
import { usePaletteMark } from "./PaletteScope";
import { useAnchorWatch } from "./popup-rules";

const NO_MENU = { close: () => {}, held: false, open: false };
const MenuContext = createContext<{
  close: () => void;
  held: boolean;
  finalFocus?: BaseMenu.Popup.Props["finalFocus"];
  open: boolean;
}>(NO_MENU);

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
  actionsRef,
  ...props
}: MenuProps<Payload>) {
  const [uncontrolledOpen, setOpen] = useState(defaultOpen);
  const open = controlledOpen ?? uncontrolledOpen;
  const finalFocus = usePopupFinalFocus(open, restoreFocusTo);
  const ownActions = useRef<BaseMenu.Root.Actions | null>(null);
  const actions = actionsRef ?? ownActions;
  const close = () => actions.current?.close();
  return (
    <MenuContext.Provider value={{ close, held, finalFocus, open }}>
      <BaseMenu.Root
        {...props}
        actionsRef={actions}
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

const isPressKey = (key: string) => key === "Enter" || key === " ";

function keepFromItems(event: ReactKeyboardEvent) {
  const { key, nativeEvent, repeat, target } = event;
  if (!isPressKey(key) || !(target instanceof Element)) return;
  if (!target.matches('[role^="menuitem"]')) return;
  if (isInputMethodKey(nativeEvent)) event.stopPropagation();
  else if (repeat) {
    event.preventDefault();
    event.stopPropagation();
  }
}

function useRowInFocus(positioner: HTMLElement | null) {
  useLayoutEffect(() => {
    if (positioner === null) return;
    let place = 0;
    let held: Element | null = null;
    const rows = () => [...positioner.querySelectorAll<HTMLElement>('[role^="menuitem"]')];
    const note = () => {
      const active = document.activeElement;
      const at = active instanceof HTMLElement ? rows().indexOf(active) : -1;
      if (at !== -1) [place, held] = [at, active];
    };
    const changes = new MutationObserver(() => {
      const active = document.activeElement;
      if (held !== null && !held.isConnected) {
        const lost = active === document.body || active?.matches('[role="menu"]');
        if (lost) (rows()[place] ?? rows().at(-1))?.focus();
      } else if (held === active && held?.matches(":not([data-highlighted])")) {
        held.dispatchEvent(new FocusEvent("focusin", { bubbles: true }));
      }
      note();
    });
    note();
    positioner.addEventListener("focusin", note);
    changes.observe(positioner, { childList: true, subtree: true });
    return () => {
      positioner.removeEventListener("focusin", note);
      changes.disconnect();
    };
  }, [positioner]);
}

export type MenuTriggerProps<Payload = unknown> = Omit<
  BaseMenu.Trigger.Props<Payload>,
  "className"
> & { className?: string; keepSelection?: boolean };

export function MenuTrigger<Payload = unknown>({
  keepSelection = false,
  className,
  render,
  onKeyDown,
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
      className={render ? className : `${buttonLook("ghost", false)} ${className ?? ""}`}
      aria-disabled={held || props["aria-disabled"] || undefined}
      onKeyDown={(event) => {
        if (event.repeat && isPressKey(event.key)) {
          event.preventDefault();
          event.preventBaseUIHandler();
        } else onKeyDown?.(event);
      }}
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
    staysInWindow?: boolean;
  };

export function MenuPopup({
  className,
  side,
  align,
  sideOffset = 4,
  alignOffset,
  anchor,
  container,
  staysInWindow = false,
  onKeyDown,
  ...props
}: MenuPopupProps) {
  const placement = usePopupLayer(container);
  const { close, finalFocus, open } = useContext(MenuContext);
  const [positioner, setPositioner] = useState<HTMLDivElement | null>(null);
  const anchorOut = useAnchorWatch(positioner, open && staysInWindow, anchor, close);
  useRowInFocus(positioner);
  return (
    <BaseMenu.Portal container={placement.container}>
      <BaseMenu.Positioner
        side={side}
        align={align}
        sideOffset={sideOffset}
        alignOffset={alignOffset}
        anchor={anchor}
        positionMethod={staysInWindow ? "fixed" : "absolute"}
        ref={setPositioner}
        sticky={staysInWindow && anchorOut}
        className={placement.layer}
        onKeyDownCapture={keepFromItems}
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
    <MenuContext.Provider value={NO_MENU}>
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
