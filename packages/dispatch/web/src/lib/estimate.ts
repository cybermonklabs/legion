import type { BlockAttributeValue } from "@legion/contracts";
import { MINUTES_ATTRIBUTE_MAX } from "@legion/contracts/dispatch-api-limits";

export function estimateMinutes(
  value: BlockAttributeValue["value"] | undefined
): number | undefined {
  return typeof value === "number" &&
    Number.isInteger(value) &&
    value >= 1 &&
    value <= MINUTES_ATTRIBUTE_MAX
    ? value
    : undefined;
}

export function estimateWords(minutes: number): string {
  if (minutes < 60) return `${minutes}m`;
  const hours = Math.floor(minutes / 60);
  const rest = minutes % 60;
  return rest === 0 ? `${hours}h` : `${hours}h${rest}m`;
}
