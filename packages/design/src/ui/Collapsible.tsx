import { type ComponentPropsWithRef, type ReactNode, useId, useState } from "react";
import { buttonLook, HEADING_LOOK } from "./button-look";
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
      <button
        {...usePaletteMark()}
        aria-controls={shown ? (controls ?? panel) : undefined}
        aria-expanded={shown}
        aria-label={triggerLabel}
        className={`self-start ${navigation ? HEADING_LOOK : buttonLook("ghost", false)}`}
        data-design-focus=""
        onClick={() => {
          onOpenChange?.(!shown);
          setOwnOpen(!shown);
        }}
        tabIndex={0}
        type="button"
      >
        <Icon name={shown ? "chevron-down" : "chevron-right"} />
        {label}
      </button>
      {shown ? (
        <div {...state} className={navigation ? undefined : "pl-indent"} id={panel}>
          {children}
        </div>
      ) : null}
    </div>
  );
}
