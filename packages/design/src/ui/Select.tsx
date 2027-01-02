import { Select as BaseSelect } from "@base-ui/react/select";
import { createContext, useContext, useState } from "react";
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
import { usePaletteMark } from "./PaletteScope";
import { PickerFace, type PickerSizing, usePickerLook } from "./PickerFace";

const SelectFocus = createContext<BaseSelect.Popup.Props["finalFocus"]>(undefined);

export type SelectProps<
  Value,
  Multiple extends boolean | undefined = false,
> = BaseSelect.Root.Props<Value, Multiple> & { restoreFocusTo?: RestoreFocus };

export function Select<Value, Multiple extends boolean | undefined = false>({
  open: controlledOpen,
  defaultOpen = false,
  onOpenChange,
  restoreFocusTo,
  ...props
}: SelectProps<Value, Multiple>) {
  const [uncontrolledOpen, setOpen] = useState(defaultOpen);
  const open = controlledOpen ?? uncontrolledOpen;
  const finalFocus = usePopupFinalFocus(open, restoreFocusTo);
  return (
    <SelectFocus.Provider value={finalFocus}>
      <BaseSelect.Root<Value, Multiple>
        {...props}
        open={open}
        onOpenChange={(next, details) => {
          if (details.event instanceof KeyboardEvent && isInputMethodKey(details.event)) {
            details.cancel();
            details.allowPropagation();
            return;
          }
          onOpenChange?.(next, details);
          if (!details.isCanceled && controlledOpen === undefined) setOpen(next);
        }}
      />
    </SelectFocus.Provider>
  );
}

type SelectTriggerFace =
  | {
      render?: undefined;
      sizing?: PickerSizing | undefined;
      wordsTitle?: string | undefined;
    }
  | {
      render: NonNullable<BaseSelect.Trigger.Props["render"]>;
      sizing?: undefined;
      wordsTitle?: undefined;
    };

export type SelectTriggerProps = Omit<BaseSelect.Trigger.Props, "className" | "render"> &
  SelectTriggerFace & { className?: string };
export function SelectTrigger({
  children,
  className,
  onKeyDown,
  sizing = "fill",
  render,
  wordsTitle,
  ...props
}: SelectTriggerProps) {
  const palette = usePaletteMark();
  const look = usePickerLook(sizing);
  return (
    <BaseSelect.Trigger
      {...props}
      onKeyDown={(event) => {
        const heldLetter = event.repeat && event.key.length === 1 && event.key !== " ";
        if (heldLetter || isInputMethodKey(event.nativeEvent)) {
          event.preventBaseUIHandler();
          return;
        }
        onKeyDown?.(event);
      }}
      {...(render ? undefined : palette)}
      data-design-focus=""
      render={render}
      className={render ? className : `${look} ${className ?? ""}`}
    >
      {render ? children : <PickerFace wordsTitle={wordsTitle}>{children}</PickerFace>}
    </BaseSelect.Trigger>
  );
}

export const SelectValue = BaseSelect.Value;
export type SelectValueProps = BaseSelect.Value.Props;

export type SelectPopupProps = Omit<BaseSelect.Popup.Props, "className" | "finalFocus"> &
  Pick<
    BaseSelect.Positioner.Props,
    "side" | "align" | "sideOffset" | "alignOffset" | "anchor" | "alignItemWithTrigger"
  > & { className?: string; container?: PortalContainer | null };

export function SelectPopup({
  className,
  side,
  align,
  sideOffset = 4,
  alignOffset,
  anchor,
  alignItemWithTrigger = false,
  container,
  onKeyDown,
  ...props
}: SelectPopupProps) {
  const placement = usePopupLayer(container);
  const finalFocus = useContext(SelectFocus);
  return (
    <BaseSelect.Portal container={placement.container}>
      <BaseSelect.Positioner
        side={side}
        align={align}
        sideOffset={sideOffset}
        alignOffset={alignOffset}
        anchor={anchor}
        alignItemWithTrigger={alignItemWithTrigger}
        className={placement.layer}
      >
        <BaseSelect.Popup
          {...props}
          {...PANEL_MARKER}
          {...usePaletteMark()}
          finalFocus={finalFocus}
          onKeyDown={(event) => {
            if (isInputMethodKey(event.nativeEvent)) event.preventBaseUIHandler();
            onKeyDown?.(event);
            stopPopupKey(event);
          }}
          className={`${POPUP_SURFACE} ${SCROLL_LIST} ${placement.layer} max-h-(--available-height) ${className ?? ""}`}
        />
      </BaseSelect.Positioner>
    </BaseSelect.Portal>
  );
}

export type SelectItemProps = Omit<BaseSelect.Item.Props, "className"> & { className?: string };
export function SelectItem({ children, className, onKeyDown, ...props }: SelectItemProps) {
  return (
    <BaseSelect.Item
      {...props}
      {...usePaletteMark()}
      data-design-focus=""
      onKeyDown={(event) => {
        if (isInputMethodKey(event.nativeEvent)) event.preventBaseUIHandler();
        onKeyDown?.(event);
      }}
      className={`${LIST_ROW} cursor-pointer select-none ${className ?? ""}`}
    >
      <span className={LIST_MARK}>
        <BaseSelect.ItemIndicator>
          <svg aria-hidden="true" viewBox="0 0 16 16" fill="none" className="size-4">
            <path d={CHECK_PATH} stroke="currentColor" strokeWidth="1.5" />
          </svg>
        </BaseSelect.ItemIndicator>
      </span>
      <BaseSelect.ItemText>{children}</BaseSelect.ItemText>
    </BaseSelect.Item>
  );
}

export const SelectGroup = BaseSelect.Group;
export type SelectGroupProps = BaseSelect.Group.Props;

export type SelectGroupLabelProps = Omit<BaseSelect.GroupLabel.Props, "className"> & {
  className?: string;
};
export function SelectGroupLabel({ className, ...props }: SelectGroupLabelProps) {
  return (
    <BaseSelect.GroupLabel
      {...props}
      {...usePaletteMark()}
      className={`px-2 py-1 text-xs font-medium text-text-muted ${className ?? ""}`}
    />
  );
}
