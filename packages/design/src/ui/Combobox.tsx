import { Combobox as BaseCombobox } from "@base-ui/react/combobox";
import {
  type ComponentPropsWithRef,
  type CSSProperties,
  createContext,
  type KeyboardEvent as ReactKeyboardEvent,
  type ReactNode,
  useCallback,
  useContext,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { buttonLook } from "./Button";
import { CONTROL_FACE } from "./control-size";
import {
  isInputMethodKey,
  PANEL_MARKER,
  type PortalContainer,
  type RestoreFocus,
  stopPopupKey,
  usePopupFinalFocus,
  usePopupLayer,
} from "./layers";
import {
  CHECK_PATH,
  LIST_MARK,
  LIST_ROW,
  PICKER_FIELD,
  POPUP_SURFACE,
  SCROLL_LIST,
} from "./list-row";
import { usePaletteMark } from "./PaletteScope";
import { PickerFace, usePickerLook } from "./PickerFace";

export type ComboboxActions = BaseCombobox.Root.Actions;

const ComboboxContext = createContext<{
  open: boolean;
  inline: boolean;
  actions?: { current: ComboboxActions | null };
  finalFocus?: BaseCombobox.Popup.Props["finalFocus"];
}>({ open: false, inline: false });

export type ComboboxProps<
  Value,
  Multiple extends boolean | undefined = false,
  Item = Value,
> = BaseCombobox.Root.Props<Value, Multiple, Item> & { restoreFocusTo?: RestoreFocus };

export function Combobox<Value, Multiple extends boolean | undefined = false, Item = Value>({
  open: controlledOpen,
  defaultOpen = false,
  onOpenChange,
  actionsRef,
  inline = false,
  restoreFocusTo,
  ...props
}: ComboboxProps<Value, Multiple, Item>) {
  const [uncontrolledOpen, setOpen] = useState(defaultOpen);
  const localActions = useRef<ComboboxActions | null>(null);
  const actions = actionsRef ?? localActions;
  const open = controlledOpen ?? uncontrolledOpen;
  const finalFocus = usePopupFinalFocus(open, restoreFocusTo);
  return (
    <ComboboxContext.Provider value={{ open, inline, actions, finalFocus }}>
      <BaseCombobox.Root<Value, Multiple, Item>
        {...props}
        inline={inline}
        actionsRef={actions}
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
    </ComboboxContext.Provider>
  );
}

export type ComboboxInputProps = Omit<BaseCombobox.Input.Props, "className"> & {
  className?: string;
};
export function ComboboxInput({ className, onKeyDown, ...props }: ComboboxInputProps) {
  const { open, inline } = useContext(ComboboxContext);
  return (
    <BaseCombobox.Input
      {...props}
      {...usePaletteMark()}
      data-design-focus=""
      className={`${CONTROL_FACE} ${PICKER_FIELD} w-full ${className ?? ""}`}
      onKeyDown={(event) => {
        onKeyDown?.(event);
        if (open || inline) stopPopupKey(event);
      }}
    />
  );
}

type TextareaKey = ReactKeyboardEvent<HTMLTextAreaElement> & { preventBaseUIHandler: () => void };
export type ComboboxTextareaProps = Omit<ComponentPropsWithRef<"textarea">, "onKeyDown"> & {
  onKeyDown?: (event: TextareaKey) => void;
};

export function ComboboxTextarea({ ref, className, onKeyDown, ...props }: ComboboxTextareaProps) {
  const { open, inline, actions } = useContext(ComboboxContext);
  const [textarea, setTextarea] = useState<HTMLTextAreaElement | null>(null);
  const attach = useCallback(
    (node: HTMLTextAreaElement | null) => {
      setTextarea(node);
      if (typeof ref === "function") return ref(node);
      if (ref) ref.current = node;
    },
    [ref]
  );

  useLayoutEffect(() => {
    if (!textarea || !open) return;
    const handleEscape = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || isInputMethodKey(event)) return;
      event.preventDefault();
      event.stopPropagation();
      actions?.current?.close();
    };
    textarea.addEventListener("keydown", handleEscape);
    return () => textarea.removeEventListener("keydown", handleEscape);
  }, [textarea, open, actions]);

  return (
    <BaseCombobox.Input
      className={`${PICKER_FIELD} w-full py-1 ${className ?? ""}`}
      render={
        <textarea
          {...props}
          {...usePaletteMark()}
          data-design-focus=""
          ref={attach}
          onKeyDown={(event: TextareaKey) => {
            onKeyDown?.(event);
            if (open || inline) stopPopupKey(event);
            if (
              event.key === "Home" ||
              event.key === "End" ||
              isInputMethodKey(event.nativeEvent) ||
              (event.key === "Escape" && !open) ||
              (event.key === "Enter" &&
                (event.shiftKey || event.ctrlKey || event.metaKey || event.altKey))
            ) {
              event.preventBaseUIHandler();
            }
          }}
        />
      }
    />
  );
}

export type ComboboxTriggerProps = Omit<BaseCombobox.Trigger.Props, "className"> & {
  className?: string;
  wordsTitle?: string | undefined;
};
export function ComboboxTrigger({
  children,
  className,
  render,
  wordsTitle,
  ...props
}: ComboboxTriggerProps) {
  const palette = usePaletteMark();
  const look = usePickerLook();
  return (
    <BaseCombobox.Trigger
      {...props}
      {...(render ? undefined : palette)}
      data-design-focus=""
      render={render}
      className={render ? className : `${look} max-w-full ${className ?? ""}`}
    >
      {render ? children : <PickerFace wordsTitle={wordsTitle}>{children}</PickerFace>}
    </BaseCombobox.Trigger>
  );
}

export type ComboboxPopupProps = Omit<
  ComponentPropsWithRef<typeof BaseCombobox.Popup>,
  "className" | "finalFocus" | "style" | "render"
> &
  Pick<
    BaseCombobox.Positioner.Props,
    "side" | "align" | "sideOffset" | "alignOffset" | "anchor"
  > & { className?: string; container?: PortalContainer | null; style?: CSSProperties };

export function ComboboxPopup({
  className,
  container,
  initialFocus = false,
  side,
  align,
  sideOffset = 4,
  alignOffset,
  anchor,
  onKeyDown,
  ...props
}: ComboboxPopupProps) {
  const placement = usePopupLayer(container);
  const { inline, finalFocus } = useContext(ComboboxContext);
  const classes = `${POPUP_SURFACE} ${placement.layer} flex max-h-(--available-height) flex-col ${className ?? ""}`;
  const palette = usePaletteMark();
  const surfaceProps = { ...props, ...PANEL_MARKER, ...palette, onKeyDown, className: classes };
  if (inline) return <div {...surfaceProps} />;
  return (
    <BaseCombobox.Portal container={placement.container}>
      <BaseCombobox.Positioner
        side={side}
        align={align}
        sideOffset={sideOffset}
        alignOffset={alignOffset}
        anchor={anchor}
        className={placement.layer}
      >
        <BaseCombobox.Popup
          {...surfaceProps}
          initialFocus={initialFocus}
          finalFocus={finalFocus}
          onKeyDown={(event) => {
            onKeyDown?.(event);
            stopPopupKey(event);
          }}
        />
      </BaseCombobox.Positioner>
    </BaseCombobox.Portal>
  );
}

export type ComboboxListProps = Omit<BaseCombobox.List.Props, "className"> & {
  className?: string;
};
export function ComboboxList({ className, ...props }: ComboboxListProps) {
  return (
    <BaseCombobox.List
      {...props}
      {...usePaletteMark()}
      className={`${SCROLL_LIST} min-w-0 ${className ?? ""}`}
    />
  );
}

export type ComboboxItemProps = Omit<BaseCombobox.Item.Props, "className"> & {
  className?: string;
  leading?: ReactNode;
};
export function ComboboxItem({ children, className, leading, ...props }: ComboboxItemProps) {
  return (
    <BaseCombobox.Item
      {...props}
      {...usePaletteMark()}
      data-design-focus=""
      className={`${LIST_ROW} cursor-pointer select-none ${className ?? ""}`}
    >
      <span className={LIST_MARK}>
        <BaseCombobox.ItemIndicator>
          <svg aria-hidden="true" viewBox="0 0 16 16" fill="none" className="size-4">
            <path d={CHECK_PATH} stroke="currentColor" strokeWidth="1.5" />
          </svg>
        </BaseCombobox.ItemIndicator>
      </span>
      {leading}
      {children}
    </BaseCombobox.Item>
  );
}

export type ComboboxEmptyProps = Omit<BaseCombobox.Empty.Props, "className"> & {
  className?: string;
};
export function ComboboxEmpty({ className, ...props }: ComboboxEmptyProps) {
  return (
    <BaseCombobox.Empty
      {...props}
      {...usePaletteMark()}
      className={`px-2 py-1 text-sm text-text-muted ${className ?? ""}`}
    />
  );
}

export type ComboboxStatusProps = Omit<BaseCombobox.Status.Props, "className"> & {
  className?: string;
};
export function ComboboxStatus({ className, ...props }: ComboboxStatusProps) {
  return (
    <BaseCombobox.Status
      {...props}
      {...usePaletteMark()}
      className={`text-xs text-text-muted ${className ?? ""}`}
    />
  );
}

export type ComboboxChipsProps = Omit<BaseCombobox.Chips.Props, "className"> & {
  className?: string;
};
export function ComboboxChips({ className, ...props }: ComboboxChipsProps) {
  return (
    <BaseCombobox.Chips
      {...props}
      className={`flex min-w-0 flex-wrap items-center gap-2 ${className ?? ""}`}
    />
  );
}

export type ComboboxChipProps = Omit<BaseCombobox.Chip.Props, "className"> & {
  className?: string;
};
export function ComboboxChip({ className, ...props }: ComboboxChipProps) {
  return (
    <BaseCombobox.Chip
      {...props}
      {...usePaletteMark()}
      data-design-focus=""
      className={`inline-flex items-center gap-1 rounded-full border border-border bg-surface px-2 text-xs text-text ${className ?? ""}`}
    />
  );
}

export type ComboboxChipRemoveProps = Omit<BaseCombobox.ChipRemove.Props, "className"> & {
  className?: string;
  "aria-label": string;
};
export function ComboboxChipRemove({ className, ...props }: ComboboxChipRemoveProps) {
  return (
    <BaseCombobox.ChipRemove
      {...props}
      {...usePaletteMark()}
      data-design-focus=""
      className={`${buttonLook("ghost", true)} ${className ?? ""}`}
    />
  );
}

export type ComboboxClearProps = Omit<BaseCombobox.Clear.Props, "className" | "children"> & {
  className?: string;
  children: string;
};
export function ComboboxClear({ className, tabIndex = 0, ...props }: ComboboxClearProps) {
  return (
    <BaseCombobox.Clear
      {...props}
      {...usePaletteMark()}
      data-design-focus=""
      tabIndex={tabIndex}
      className={`${buttonLook("ghost", false)} ${className ?? ""}`}
    />
  );
}
