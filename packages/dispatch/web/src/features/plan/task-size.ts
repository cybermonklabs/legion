import { MINUTES_ATTRIBUTE_MAX } from "@legion/contracts/dispatch-api-limits";

import type { BlockAttributeValue } from "../../api/types";

/**
 * A `size` item's value as the blocks read gives a `minutes` item, a JSON number of minutes
 * (`model.BlockAttributeValue`'s MarshalJSON), as whole minutes from 1 to `MINUTES_ATTRIBUTE_MAX`
 * (10,000), the bound of a written estimate. The server also stores 0 and more than 10,000, up to
 * the largest safe integer, which give no estimate, and so does any value that is not a number.
 */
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

/** The one written form for estimates: 45m, 2h, 1h30m. */
export function estimateWords(minutes: number): string {
  if (minutes < 60) return `${minutes}m`;
  const hours = Math.floor(minutes / 60);
  const rest = minutes % 60;
  return rest === 0 ? `${hours}h` : `${hours}h${rest}m`;
}
