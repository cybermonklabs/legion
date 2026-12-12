import { Select as BaseSelect } from "@base-ui/react/select";
import { type ComponentPropsWithRef, createContext, useContext, useState } from "react";
import { PANEL_ATTRIBUTE } from "../shell/keymap";
import { type OverlayFinalFocus, useOverlayFinalFocus, usePopupLayerClass } from "./overlay-layer";
import {
  BUTTON_BASE_CLASS,
  FIELD_INPUT_BASE_CLASS,
  FIELD_INPUT_CLASS,
  LIST_ROW_CLASS,
  POPUP_SURFACE_CLASS,
} from "./recipes";

const SelectFocusContext = createContext<OverlayFinalFocus>(() => true);

export type SelectProps<
  Value,
  Multiple extends boolean | undefined = false,
> = BaseSelect.Root.Props<Value, Multiple> & {
  restoreFocusTo?: () => HTMLElement | false | null | undefined;
};

export function Select<Value, Multiple extends boolean | undefined = false>({
  open: controlledOpen,
  defaultOpen = false,
  onOpenChange,
  restoreFocusTo,
  ...props
}: SelectProps<Value, Multiple>) {
  const [uncontrolledOpen, setOpen] = useState(defaultOpen);
  const open = controlledOpen ?? uncontrolledOpen;
  const finalFocus = useOverlayFinalFocus(open, restoreFocusTo);
  return (
    <SelectFocusContext.Provider value={finalFocus}>
      <BaseSelect.Root<Value, Multiple>
        {...props}
        open={open}
        onOpenChange={(next, details) => {
          onOpenChange?.(next, details);
          if (!details.isCanceled && controlledOpen === undefined) setOpen(next);
        }}
      />
    </SelectFocusContext.Provider>
  );
}

export type SelectTriggerProps = Omit<
  ComponentPropsWithRef<typeof BaseSelect.Trigger>,
  "className" | "aria-haspopup"
> & { className?: string; sizing?: "fill" | "content" };
export function SelectTrigger({ className, sizing = "fill", ...props }: SelectTriggerProps) {
  // Base UI 1.9.0 also sets this attribute; keep the wrapper's listbox contract explicit.
  return (
    <BaseSelect.Trigger
      {...props}
      aria-haspopup="listbox"
      className={[
        BUTTON_BASE_CLASS,
        sizing === "content" ? FIELD_INPUT_BASE_CLASS : FIELD_INPUT_CLASS,
        "justify-between",
        className,
      ]
        .filter(Boolean)
        .join(" ")}
    />
  );
}

export type SelectValueProps = ComponentPropsWithRef<typeof BaseSelect.Value>;
export const SelectValue = BaseSelect.Value;

export type SelectPopupProps = Omit<
  ComponentPropsWithRef<typeof BaseSelect.Popup>,
  "className" | "finalFocus"
> &
  Pick<
    BaseSelect.Positioner.Props,
    "side" | "align" | "sideOffset" | "alignOffset" | "anchor" | "alignItemWithTrigger"
  > & { className?: string };
export function SelectPopup({
  className,
  side,
  align,
  sideOffset = 4,
  alignOffset,
  anchor,
  alignItemWithTrigger = false,
  ...props
}: SelectPopupProps) {
  const layer = usePopupLayerClass();
  const finalFocus = useContext(SelectFocusContext);
  return (
    <BaseSelect.Portal>
      <BaseSelect.Positioner
        side={side}
        align={align}
        sideOffset={sideOffset}
        alignOffset={alignOffset}
        anchor={anchor}
        alignItemWithTrigger={alignItemWithTrigger}
        className={layer}
      >
        <BaseSelect.Popup
          {...props}
          {...{ [PANEL_ATTRIBUTE]: "" }}
          finalFocus={finalFocus}
          className={[POPUP_SURFACE_CLASS, layer, className].filter(Boolean).join(" ")}
        />
      </BaseSelect.Positioner>
    </BaseSelect.Portal>
  );
}

export type SelectItemProps = Omit<ComponentPropsWithRef<typeof BaseSelect.Item>, "className"> & {
  className?: string;
};
/** The row groups are the selection mark, then the option text. */
export function SelectItem({ children, className, ...props }: SelectItemProps) {
  return (
    <BaseSelect.Item
      {...props}
      className={[LIST_ROW_CLASS, "cursor-pointer select-none", className]
        .filter(Boolean)
        .join(" ")}
    >
      <BaseSelect.ItemIndicator className="inline-flex size-4 shrink-0 items-center justify-center">
        <svg aria-hidden="true" viewBox="0 0 16 16" fill="none" className="size-4">
          <path d="m3 8 3 3 7-7" stroke="currentColor" strokeWidth="2" />
        </svg>
      </BaseSelect.ItemIndicator>
      <BaseSelect.ItemText>{children}</BaseSelect.ItemText>
    </BaseSelect.Item>
  );
}

export type SelectGroupProps = ComponentPropsWithRef<typeof BaseSelect.Group>;
export const SelectGroup = BaseSelect.Group;
export type SelectGroupLabelProps = Omit<
  ComponentPropsWithRef<typeof BaseSelect.GroupLabel>,
  "className"
> & { className?: string };
export function SelectGroupLabel({ className, ...props }: SelectGroupLabelProps) {
  return (
    <BaseSelect.GroupLabel
      {...props}
      className={["px-2 py-1 type-meta font-medium text-text-muted", className]
        .filter(Boolean)
        .join(" ")}
    />
  );
}
