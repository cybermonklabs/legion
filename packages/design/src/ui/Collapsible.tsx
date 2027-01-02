import { type ComponentPropsWithRef, type ReactNode, useId, useState } from "react";
import { buttonLook, HEADING_ARROW_LOOK, HEADING_LOOK } from "./button-look";
import { NAVIGATION_GAP } from "./control-size";
import { Icon } from "./Icon";
import { usePaletteMark } from "./PaletteScope";

export type CollapsibleProps = Omit<
  ComponentPropsWithRef<"div">,
  "children" | "className" | "style"
> & {
  readonly heading?: ReactNode;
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
  heading,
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
  const own = heading === undefined;
  const look = own
    ? `self-start ${navigation ? HEADING_LOOK : buttonLook("ghost", false)}`
    : HEADING_ARROW_LOOK;
  const fold = (
    <button
      {...usePaletteMark()}
      aria-controls={shown ? (controls ?? panel) : undefined}
      aria-expanded={shown}
      aria-label={triggerLabel ?? (own ? undefined : label)}
      className={look}
      data-design-focus=""
      onClick={() => {
        onOpenChange?.(!shown);
        setOwnOpen(!shown);
      }}
      tabIndex={0}
      type="button"
    >
      <Icon name={shown ? "chevron-down" : "chevron-right"} />
      {own ? label : null}
    </button>
  );
  return (
    <div {...props} {...state} className={`flex flex-col ${navigation ? NAVIGATION_GAP : "gap-2"}`}>
      {own ? (
        fold
      ) : (
        <div className="flex min-w-0 items-center any-pointer-coarse:gap-2">
          {fold}
          {heading}
        </div>
      )}
      {shown ? (
        <div {...state} className={navigation ? undefined : "pl-indent"} id={panel}>
          {children}
        </div>
      ) : null}
    </div>
  );
}
