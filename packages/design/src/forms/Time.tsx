import type { ComponentPropsWithRef } from "react";
import { Tooltip } from "../ui/Tooltip";
import { useTooltipsOn } from "../ui/TooltipsOff";
import type { TimeValue } from "./types";

export type TimeProps = Omit<ComponentPropsWithRef<"time">, "children" | "dateTime"> & {
  readonly value: TimeValue;
  readonly compact?: boolean;
  readonly focusableWhenNoTooltips?: boolean;
};

/** The exact date describes the time even before its tooltip opens. */
export function Time({
  value,
  compact = false,
  focusableWhenNoTooltips = true,
  className,
  tabIndex,
  ...props
}: TimeProps) {
  const tooltips = useTooltipsOn();
  const time = (
    <time
      {...props}
      {...value.dataAttributes}
      aria-description={value.full}
      className={`text-xs text-text-muted tabular-nums ${className ?? ""}`}
      data-design-focus=""
      dateTime={value.dateTime}
      tabIndex={tabIndex ?? (tooltips || focusableWhenNoTooltips ? 0 : undefined)}
    >
      {compact ? (value.compact ?? value.relative) : value.relative}
    </time>
  );
  return tooltips ? <Tooltip label={value.full}>{time}</Tooltip> : time;
}
