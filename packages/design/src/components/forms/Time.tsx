import type { ComponentPropsWithRef } from "react";
import { FOCUS_RING_CLASS } from "../recipes";
import { useTooltips } from "../surface";
import { Tooltip } from "../Tooltip";
import type { TimeValue } from "./types";

export type TimeProps = Omit<ComponentPropsWithRef<"time">, "children" | "dateTime"> & {
  value: TimeValue;
  focusableWhenNoTooltips?: boolean;
};

/** Relative time with the full date on focus or hover, or described on a tooltip-free surface. */
export function Time({
  value,
  focusableWhenNoTooltips = true,
  className,
  tabIndex,
  ...props
}: TimeProps) {
  const tooltips = useTooltips();
  return (
    <Tooltip content={value.full}>
      <time
        {...props}
        {...value.dataAttributes}
        dateTime={value.dateTime}
        aria-description={
          props["aria-description"] ??
          (!tooltips && props["aria-describedby"] === undefined ? value.full : undefined)
        }
        className={["tabular-nums type-meta text-text-muted", FOCUS_RING_CLASS, className]
          .filter(Boolean)
          .join(" ")}
        tabIndex={tabIndex ?? (tooltips || focusableWhenNoTooltips ? 0 : undefined)}
      >
        {tooltips && value.compact !== undefined && value.compact !== value.relative ? (
          <>
            <span className="design-time-long" data-time-form="long">
              {value.relative}
            </span>
            <span className="design-time-compact" data-time-form="short">
              {value.compact}
            </span>
          </>
        ) : (
          value.relative
        )}
      </time>
    </Tooltip>
  );
}
