import type { ReactNode } from "react";
import { successText, textMutedOnCanvas } from "../theme/classes";
import { dangerText } from "../theme/shell-classes";

export type TargetDirection = "atLeast" | "atMost";

export interface TargetCellProps {
  readonly value: number | undefined;
  readonly target: number;
  readonly format?: (value: number) => string;
  readonly direction?: TargetDirection;
  readonly empty?: ReactNode;
}

export function TargetCell({
  direction = "atLeast",
  empty = "no data",
  format,
  target,
  value,
}: TargetCellProps): ReactNode {
  if (value === undefined) return <span className={textMutedOnCanvas}>{empty}</span>;
  const show = format ?? ((reading: number) => String(reading));
  const difference = value - target;
  const met = direction === "atMost" ? difference <= 0 : difference >= 0;
  const verdict = met ? successText : dangerText;
  const sign = difference > 0 ? "+" : difference < 0 ? "-" : "±";
  return (
    <span className="flex flex-wrap items-baseline gap-x-2 tabular-nums">
      <span className={verdict}>{show(value)}</span>
      <span className={`text-xs ${textMutedOnCanvas}`}>of {show(target)}</span>
      <span className={`text-xs ${verdict}`}>
        {sign}
        {show(Math.abs(difference))}
      </span>
    </span>
  );
}
