import { type ComponentPropsWithRef, type ReactNode, useId, useState } from "react";
import { buttonLook, HEADING_LOOK, PROPERTY_HEADING_LOOK } from "./button-look";
import { CONTROL_GAP } from "./control-size";
import { Icon } from "./Icon";
import { usePaletteMark } from "./PaletteScope";

export type CollapsibleProps = Omit<
  ComponentPropsWithRef<"div">,
  "children" | "className" | "style"
> & {
  readonly label: string;
  readonly open?: boolean;
  readonly defaultOpen?: boolean;
  readonly disabled?: boolean;
  readonly onOpenChange?: (open: boolean) => void;
  readonly variant?: "default" | "navigation";
  readonly triggerLabel?: string;
  readonly controls?: string;
  readonly children: ReactNode;
};

export interface CollapsibleTriggerProps {
  readonly controls: string;
  readonly disabled?: boolean;
  readonly label: string;
  readonly onOpenChange: (open: boolean) => void;
  readonly open: boolean;
  readonly triggerLabel?: string | undefined;
  readonly variant: "default" | "heading" | "navigation" | "property";
}

const TRIGGER_LOOK: Readonly<Record<CollapsibleTriggerProps["variant"], string>> = {
  default: buttonLook("ghost", false),
  heading: HEADING_LOOK,
  navigation: HEADING_LOOK,
  property: PROPERTY_HEADING_LOOK,
};

const QUIET_MARK =
  "inline-flex -rotate-90 text-text-muted group-data-[panel-open]:rotate-0 group-data-[panel-open]:opacity-0 group-data-[panel-open]:group-hover:opacity-100 group-data-[panel-open]:group-focus-visible:opacity-100 any-pointer-coarse:group-data-[panel-open]:opacity-100";

export function CollapsibleTrigger({
  controls,
  disabled = false,
  label,
  onOpenChange,
  open,
  triggerLabel,
  variant,
}: CollapsibleTriggerProps) {
  return (
    <button
      {...usePaletteMark()}
      aria-controls={open ? controls : undefined}
      aria-expanded={open}
      aria-label={triggerLabel}
      className={`group self-start ${TRIGGER_LOOK[variant]}`}
      data-design-focus=""
      data-disabled={disabled ? "" : undefined}
      data-panel-open={open ? "" : undefined}
      disabled={disabled}
      onClick={() => onOpenChange(!open)}
      tabIndex={0}
      type="button"
    >
      {variant === "property" ? (
        <>
          <span className="font-semibold">{label}</span>
          <span className={QUIET_MARK}>
            <Icon name="chevron-down" />
          </span>
        </>
      ) : (
        <>
          <span className="inline-flex -rotate-90 group-data-[panel-open]:rotate-0">
            <Icon name="chevron-down" />
          </span>
          {variant === "heading" ? <span className="font-semibold">{label}</span> : label}
        </>
      )}
    </button>
  );
}

export function Collapsible({
  label,
  triggerLabel,
  variant = "default",
  controls,
  children,
  open,
  defaultOpen = false,
  disabled = false,
  onOpenChange,
  ...props
}: CollapsibleProps) {
  const panel = useId();
  const [ownOpen, setOwnOpen] = useState(defaultOpen);
  const shown = open ?? ownOpen;
  const state = {
    "data-closed": shown ? undefined : "",
    "data-disabled": disabled ? "" : undefined,
    "data-open": shown ? "" : undefined,
  };
  const navigation = variant === "navigation";
  return (
    <div {...props} {...state} className={`flex flex-col ${navigation ? CONTROL_GAP : "gap-2"}`}>
      <CollapsibleTrigger
        controls={controls ?? panel}
        disabled={disabled}
        label={label}
        onOpenChange={(next) => {
          onOpenChange?.(next);
          setOwnOpen(next);
        }}
        open={shown}
        triggerLabel={triggerLabel}
        variant={variant}
      />
      {shown ? (
        <div {...state} className={navigation ? "pl-3" : "pl-indent"} id={panel}>
          {children}
        </div>
      ) : null}
    </div>
  );
}
