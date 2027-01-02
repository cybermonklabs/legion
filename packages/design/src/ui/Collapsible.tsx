import { type ComponentPropsWithRef, type ReactNode, useId, useState } from "react";
import { buttonLook, HEADING_LOOK, PROPERTY_HEADING_LOOK } from "./button-look";
import { NAVIGATION_GAP } from "./control-size";
import { Icon } from "./Icon";
import { usePaletteMark } from "./PaletteScope";

export type CollapsibleProps = Omit<
  ComponentPropsWithRef<"div">,
  "children" | "className" | "style"
> & {
  readonly label: string;
  readonly open?: boolean;
  readonly defaultOpen?: boolean;
  readonly onOpenChange?: (open: boolean) => void;
  readonly variant?: "default" | "navigation";
  readonly triggerLabel?: string;
  readonly controls?: string;
  readonly children: ReactNode;
};

export interface CollapsibleTriggerProps {
  readonly controls: string;
  readonly label: string;
  readonly onOpenChange: (open: boolean) => void;
  readonly open: boolean;
  readonly triggerLabel?: string | undefined;
  readonly variant: "default" | "navigation" | "property";
}

const TRIGGER_LOOK: Readonly<Record<CollapsibleTriggerProps["variant"], string>> = {
  default: buttonLook("ghost", false),
  navigation: HEADING_LOOK,
  property: `group ${PROPERTY_HEADING_LOOK}`,
};

const QUIET_MARK = "inline-flex text-text-muted";

const QUIET_WHEN_OPEN =
  "opacity-0 group-hover:opacity-100 group-focus-visible:opacity-100 any-pointer-coarse:opacity-100";

export function CollapsibleTrigger({
  controls,
  label,
  onOpenChange,
  open,
  triggerLabel,
  variant,
}: CollapsibleTriggerProps) {
  const arrow = <Icon name={open ? "chevron-down" : "chevron-right"} />;
  return (
    <button
      {...usePaletteMark()}
      aria-controls={open ? controls : undefined}
      aria-expanded={open}
      aria-label={triggerLabel}
      className={`self-start ${TRIGGER_LOOK[variant]}`}
      data-design-focus=""
      onClick={() => onOpenChange(!open)}
      tabIndex={0}
      type="button"
    >
      {variant === "property" ? (
        <>
          <span className="font-semibold">{label}</span>
          <span className={open ? `${QUIET_MARK} ${QUIET_WHEN_OPEN}` : QUIET_MARK}>{arrow}</span>
        </>
      ) : (
        <>
          {arrow}
          {label}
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
  onOpenChange,
  ...props
}: CollapsibleProps) {
  const panel = useId();
  const [ownOpen, setOwnOpen] = useState(defaultOpen);
  const shown = open ?? ownOpen;
  const state = {
    "data-closed": shown ? undefined : "",
    "data-open": shown ? "" : undefined,
  };
  const navigation = variant === "navigation";
  return (
    <div {...props} {...state} className={`flex flex-col ${navigation ? NAVIGATION_GAP : "gap-2"}`}>
      <CollapsibleTrigger
        controls={controls ?? panel}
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
        <div {...state} className={navigation ? undefined : "pl-indent"} id={panel}>
          {children}
        </div>
      ) : null}
    </div>
  );
}
