import { useLayoutEffect } from "react";

import type { FailedRead, ReadKey } from "../tree-read-state";
import type { ViewSlotProps } from "./stage";

export function useTellsAddressDrawn(
  failed: readonly FailedRead[],
  settled: boolean,
  own: readonly ReadKey[],
  onAddressDrawn: ViewSlotProps["onAddressDrawn"] | undefined
): boolean {
  const refused = failed.filter(({ placesRows }) => placesRows);
  const foreign = refused.some(({ key }) => !own.some((line) => line === key));
  useLayoutEffect(() => {
    if (settled && foreign) onAddressDrawn?.(false);
  }, [foreign, onAddressDrawn, settled]);
  return settled && refused.length === 0;
}
