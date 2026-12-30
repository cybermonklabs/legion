import type { Collapsible as BaseCollapsible } from "@base-ui/react/collapsible";
import { createChangeEventDetails } from "@base-ui/react/internals/createBaseUIEventDetails";
import { type ReactNode, useId, useState } from "react";
import { buttonLook } from "./Button";
import { CONTROL_GAP } from "./control-size";
import { Icon } from "./Icon";
import { usePaletteMark } from "./PaletteScope";

export type CollapsibleProps = Omit<
  BaseCollapsible.Root.Props,
  "children" | "className" | "render" | "style"
> & {
  readonly label: string;
  readonly variant?: "default" | "navigation";
  readonly triggerLabel?: string;
  readonly controls?: string;
  readonly children: ReactNode;
};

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
  const heading = navigation
    ? " max-w-full border-0! px-2! text-left text-xs! whitespace-normal! text-text-muted!"
    : "";
  return (
    <div {...props} {...state} className={`flex flex-col ${navigation ? CONTROL_GAP : "gap-2"}`}>
      <button
        {...usePaletteMark()}
        aria-controls={shown ? (controls ?? panel) : undefined}
        aria-expanded={shown}
        aria-label={triggerLabel}
        className={`group self-start ${buttonLook("ghost", false)}${heading}`}
        data-design-focus=""
        data-disabled={disabled ? "" : undefined}
        data-panel-open={shown ? "" : undefined}
        disabled={disabled}
        onClick={(event) => {
          const details = createChangeEventDetails("trigger-press", event.nativeEvent);
          onOpenChange?.(!shown, details);
          if (!details.isCanceled) setOwnOpen(!shown);
        }}
        tabIndex={0}
        type="button"
      >
        <span className="inline-flex -rotate-90 group-data-[panel-open]:rotate-0">
          <Icon name="chevron-down" />
        </span>
        {label}
      </button>
      {shown ? (
        <div {...state} className={navigation ? "pl-3" : "pl-indent"} id={panel}>
          {children}
        </div>
      ) : null}
    </div>
  );
}
