import type { ComponentPropsWithRef } from "react";
import { FOCUS_RING_CLASS } from "../recipes";
import { useTooltips } from "../surface";
import { Tooltip } from "../Tooltip";
import type { TimeValue } from "./types";

export type TimeProps = Omit<ComponentPropsWithRef<"time">, "children" | "dateTime"> & {
  value: TimeValue;
  focusableWhenNoTooltips?: boolean;
};

/** Relative time with the full date on focus or hover, or in its name on a tooltip-free surface. */
export function Time({
  value,
  focusableWhenNoTooltips = true,
  className,
  tabIndex,
  "aria-label": ariaLabel,
  ...props
}: TimeProps) {
  const tooltips = useTooltips();
  return (
    <Tooltip content={value.full}>
      <time
        {...props}
        dateTime={value.dateTime}
        className={["tabular-nums type-meta text-text-muted", FOCUS_RING_CLASS, className]
          .filter(Boolean)
          .join(" ")}
        tabIndex={tabIndex ?? (tooltips || focusableWhenNoTooltips ? 0 : undefined)}
        aria-label={tooltips ? ariaLabel : `${value.relative} (${value.full})`}
      >
        {value.relative}
      </time>
    </Tooltip>
  );
}
