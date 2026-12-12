import { Combobox as BaseCombobox } from "@base-ui/react/combobox";
import {
  type ComponentPropsWithRef,
  type CSSProperties,
  createContext,
  type KeyboardEvent,
  type Ref,
  useCallback,
  useContext,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { PANEL_ATTRIBUTE } from "../shell/keymap";
import { type OverlayFinalFocus, useOverlayFinalFocus, usePopupLayerClass } from "./overlay-layer";
import {
  buttonClassName,
  CHIP_CLASS,
  FIELD_INPUT_CLASS,
  LIST_ROW_CLASS,
  POPUP_SURFACE_CLASS,
} from "./recipes";

/**
 * Base UI is pinned to 1.9.0. patches/@base-ui%2Freact@1.9.0.patch attaches the real
 * ProseMirror contenteditable and reconciles highlighted identity after async result changes.
 * It also skips composite scrolling only when nothing would move on a non-scrolling container.
 * Textareas use the public Input render prop, not the patch or a second navigation engine.
 */
export type ComboboxActions = BaseCombobox.Root.Actions;

const ComboboxContext = createContext<{
  open: boolean;
  inline: boolean;
  close: () => void;
  finalFocus: OverlayFinalFocus;
}>({ open: false, inline: false, close: () => {}, finalFocus: () => true });

export type ComboboxProps<
  Value,
  Multiple extends boolean | undefined = false,
  Item = Value,
> = BaseCombobox.Root.Props<Value, Multiple, Item> & {
  restoreFocusTo?: () => HTMLElement | null | undefined;
};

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
  const ownActionsRef = useRef<ComboboxActions | null>(null);
  const resolvedActionsRef = actionsRef ?? ownActionsRef;
  const open = controlledOpen ?? uncontrolledOpen;
  const finalFocus = useOverlayFinalFocus(open, restoreFocusTo);
  // The public action calls Root's public onOpenChange with Base UI's own cancelable details.
  const close = useCallback(() => resolvedActionsRef.current?.close(), [resolvedActionsRef]);
  return (
    <ComboboxContext.Provider value={{ open, inline, close, finalFocus }}>
      <BaseCombobox.Root<Value, Multiple, Item>
        {...props}
        inline={inline}
        actionsRef={resolvedActionsRef}
        open={open}
        onOpenChange={(next, details) => {
          onOpenChange?.(next, details);
          if (!details.isCanceled && controlledOpen === undefined) setOpen(next);
        }}
      />
    </ComboboxContext.Provider>
  );
}

export type ComboboxInputProps = Omit<
  ComponentPropsWithRef<typeof BaseCombobox.Input>,
  "className"
> & { className?: string };
export function ComboboxInput({ className, ...props }: ComboboxInputProps) {
  return (
    <BaseCombobox.Input
      {...props}
      className={[FIELD_INPUT_CLASS, className].filter(Boolean).join(" ")}
    />
  );
}

type TextareaKeyEvent = KeyboardEvent<HTMLTextAreaElement> & { preventBaseUIHandler: () => void };
export type ComboboxTextareaProps = Omit<ComponentPropsWithRef<"textarea">, "onKeyDown"> & {
  onKeyDown?: (event: TextareaKeyEvent) => void;
};

/** Keeps the host's multiline editing and intercepts open-picker Escape at the native field. */
export function ComboboxTextarea({ ref, className, onKeyDown, ...props }: ComboboxTextareaProps) {
  const { open, close } = useContext(ComboboxContext);
  const [textarea, setTextarea] = useState<HTMLTextAreaElement | null>(null);
  const textareaRef = useCallback(
    (element: HTMLTextAreaElement | null) => {
      setTextarea(element);
      if (typeof ref === "function") return ref(element);
      if (ref) ref.current = element;
    },
    [ref]
  );
  useLayoutEffect(() => {
    if (!textarea || !open) return;
    const handleEscape = (event: globalThis.KeyboardEvent) => {
      if (event.key !== "Escape" || event.isComposing) return;
      event.preventDefault();
      event.stopPropagation();
      close();
    };
    textarea.addEventListener("keydown", handleEscape);
    return () => textarea.removeEventListener("keydown", handleEscape);
  }, [textarea, open, close]);
  return (
    <BaseCombobox.Input
      className={[FIELD_INPUT_CLASS, className].filter(Boolean).join(" ")}
      render={
        <textarea
          {...props}
          ref={textareaRef}
          onKeyDown={(event: TextareaKeyEvent) => {
            onKeyDown?.(event);
            if (
              event.key === "Home" ||
              event.key === "End" ||
              event.nativeEvent.isComposing ||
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

export type ComboboxTriggerProps = Omit<
  ComponentPropsWithRef<typeof BaseCombobox.Trigger>,
  "className"
> & { className?: string };
export function ComboboxTrigger({ className, ...props }: ComboboxTriggerProps) {
  return <BaseCombobox.Trigger {...props} className={buttonClassName({ className })} />;
}

export type ComboboxPopupProps = Omit<
  ComponentPropsWithRef<typeof BaseCombobox.Popup>,
  "className" | "finalFocus" | "style" | "render" | "ref"
> &
  Pick<
    BaseCombobox.Positioner.Props,
    "side" | "align" | "sideOffset" | "alignOffset" | "anchor"
  > & {
    className?: string;
    style?: CSSProperties;
    ref?: Ref<HTMLDivElement>;
    inline?: boolean;
  };
export function ComboboxPopup({
  className,
  inline: inlineProp,
  initialFocus = false,
  side,
  align,
  sideOffset = 4,
  alignOffset,
  anchor,
  ...props
}: ComboboxPopupProps) {
  const layer = usePopupLayerClass();
  const { inline, finalFocus } = useContext(ComboboxContext);
  const surfaceClass = [POPUP_SURFACE_CLASS, layer, className].filter(Boolean).join(" ");
  if (inlineProp ?? inline) {
    return <div {...props} {...{ [PANEL_ATTRIBUTE]: "" }} className={surfaceClass} />;
  }
  return (
    <BaseCombobox.Portal>
      <BaseCombobox.Positioner
        side={side}
        align={align}
        sideOffset={sideOffset}
        alignOffset={alignOffset}
        anchor={anchor}
        className={layer}
      >
        <BaseCombobox.Popup
          {...props}
          {...{ [PANEL_ATTRIBUTE]: "" }}
          initialFocus={initialFocus}
          finalFocus={finalFocus}
          className={surfaceClass}
        />
      </BaseCombobox.Positioner>
    </BaseCombobox.Portal>
  );
}

export type ComboboxListProps = Omit<
  ComponentPropsWithRef<typeof BaseCombobox.List>,
  "className"
> & { className?: string };
export function ComboboxList({ className, ...props }: ComboboxListProps) {
  return (
    <BaseCombobox.List
      {...props}
      className={["flex min-w-0 flex-col gap-1", className].filter(Boolean).join(" ")}
    />
  );
}

export type ComboboxItemProps = Omit<
  ComponentPropsWithRef<typeof BaseCombobox.Item>,
  "className"
> & { className?: string };
/** The row groups are the selection mark, then the option text. */
export function ComboboxItem({ children, className, ...props }: ComboboxItemProps) {
  return (
    <BaseCombobox.Item
      {...props}
      className={[LIST_ROW_CLASS, "cursor-pointer select-none", className]
        .filter(Boolean)
        .join(" ")}
    >
      <BaseCombobox.ItemIndicator className="inline-flex size-4 shrink-0 items-center justify-center">
        <svg aria-hidden="true" viewBox="0 0 16 16" fill="none" className="size-4">
          <path d="m3 8 3 3 7-7" stroke="currentColor" strokeWidth="2" />
        </svg>
      </BaseCombobox.ItemIndicator>
      {children}
    </BaseCombobox.Item>
  );
}

export type ComboboxEmptyProps = Omit<
  ComponentPropsWithRef<typeof BaseCombobox.Empty>,
  "className"
> & { className?: string };
export function ComboboxEmpty({ className, ...props }: ComboboxEmptyProps) {
  return (
    <BaseCombobox.Empty
      {...props}
      className={["px-2 py-1 type-body text-text-muted", className].filter(Boolean).join(" ")}
    />
  );
}

export type ComboboxStatusProps = Omit<
  ComponentPropsWithRef<typeof BaseCombobox.Status>,
  "className"
> & { className?: string };
export function ComboboxStatus({ className, ...props }: ComboboxStatusProps) {
  return (
    <BaseCombobox.Status
      {...props}
      className={["type-meta text-text-muted", className].filter(Boolean).join(" ")}
    />
  );
}

export type ComboboxChipsProps = Omit<
  ComponentPropsWithRef<typeof BaseCombobox.Chips>,
  "className"
> & { className?: string };
/** The wrapping group holds selected chips followed by the query input. */
export function ComboboxChips({ className, ...props }: ComboboxChipsProps) {
  return (
    <BaseCombobox.Chips
      {...props}
      className={["flex min-w-0 flex-wrap items-center gap-1", className].filter(Boolean).join(" ")}
    />
  );
}

export type ComboboxChipProps = Omit<
  ComponentPropsWithRef<typeof BaseCombobox.Chip>,
  "className"
> & { className?: string };
/** The chip groups are its label, then its remove action. */
export function ComboboxChip({ className, ...props }: ComboboxChipProps) {
  return (
    <BaseCombobox.Chip {...props} className={[CHIP_CLASS, className].filter(Boolean).join(" ")} />
  );
}

export type ComboboxChipRemoveProps = Omit<
  ComponentPropsWithRef<typeof BaseCombobox.ChipRemove>,
  "className"
> & { className?: string };
export function ComboboxChipRemove({ className, ...props }: ComboboxChipRemoveProps) {
  return (
    <BaseCombobox.ChipRemove
      {...props}
      className={buttonClassName({ iconOnly: true, className })}
    />
  );
}
