import type { ComponentPropsWithRef } from "react";
import { Tooltip } from "../ui/Tooltip";
import { useTooltipsOn } from "../ui/TooltipsOff";
import type { TimeValue } from "./types";

export type TimeProps = Omit<
  ComponentPropsWithRef<"time">,
  "children" | "className" | "dateTime"
> & {
  readonly value: TimeValue;
  readonly compact?: boolean;
};

export function Time({ value, compact = false, tabIndex, ...props }: TimeProps) {
  const tooltips = useTooltipsOn();
  const { full } = value;
  const time = (
    <time
      {...props}
      {...value.dataAttributes}
      {...(full === undefined ? {} : { "aria-description": full, "data-design-focus": "" })}
      className={`whitespace-nowrap ${compact ? "tabular-nums" : ""}`}
      dateTime={value.dateTime}
      tabIndex={tabIndex ?? (full === undefined ? undefined : 0)}
    >
      {compact ? (value.compact ?? value.relative) : value.relative}
    </time>
  );
  return tooltips && full !== undefined ? <Tooltip label={full}>{time}</Tooltip> : time;
}
