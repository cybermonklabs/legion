import { useId, useState } from "react";

import { type Address, sameAddress } from "./send-request";

export function usePressedReason(
  pressedAt: Address,
  outlined: boolean,
  submitReason: string | undefined,
  outlineReason: string | undefined
) {
  const [pressed, setPressed] = useState<{ readonly at: Address; readonly said: string }>();
  const stale =
    pressed !== undefined && (pressed.said !== submitReason || !sameAddress(pressed.at, pressedAt));
  if (stale) setPressed(undefined);
  const pressedReason = stale ? undefined : pressed?.said;
  const pressedReasonId = useId();
  const pressRefusal = (said: string | undefined) => {
    if (outlined && said !== undefined && said !== outlineReason) {
      setPressed({ at: pressedAt, said });
    }
  };
  return {
    pressedReason,
    pressedReasonId,
    pressRefusal,
    refusedPress: () => pressRefusal(submitReason),
  };
}
