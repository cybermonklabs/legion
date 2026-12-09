import { useId, useState } from "react";

import { type Address, sameAddress } from "./send-request";

/** The issue page's line shows the reason Send refuses only when pressed, except for reasons
 *  it already shows on their own (`outlineReason`). Clear the press as soon as its reason or
 *  address changes, including when the host opens a comment edit over this line. */
export function usePressedReason(
  pressedAt: Address,
  // A composer of the plain look that `reasonOnPress` asks for draws its reason only once
  // pressed, too.
  reasonOnPress: boolean,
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
  const refusedPress = () => {
    if (outlined && submitReason !== undefined && submitReason !== outlineReason) {
      setPressed({ at: pressedAt, said: submitReason });
    }
    if (reasonOnPress && !outlined && submitReason !== undefined) {
      setPressed({ at: pressedAt, said: submitReason });
    }
  };

  return { pressedReason, pressedReasonId, refusedPress };
}
