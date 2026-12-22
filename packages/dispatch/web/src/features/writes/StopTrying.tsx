import type { ReactNode } from "react";

import { useHeldThroughAnswer } from "../../components/held-press";
import { RefusableButton } from "../../components/RefusableButton";
import { STOP_TRYING_LABEL, STOPPING_LABEL, STOPPING_REASON } from "./write-words";

/** Stop trying, for a late write - a composer's send, a broadcast, or any other write. Once the
 *  reader has stopped it, and while its last attempt is still out (`stopping`), it reads Stopping…
 *  and is refused (`aria-disabled`): it takes no press and keeps its place in the tab order. That
 *  attempt can end past the write deadline after the press, where the refusal alone no longer
 *  keeps the press live, so the hold through its answer does (`useHeldThroughAnswer`), within the
 *  bound of every hold (`holdHandOff`): the going of the control as the attempt ends is still the
 *  press's answer, and hands the focus on. */
export function StopTrying({
  onStop,
  stopping,
}: {
  readonly onStop: () => void;
  readonly stopping: boolean;
}): ReactNode {
  useHeldThroughAnswer(stopping);
  if (stopping) {
    // Refused, so the button says why it takes no press: a screen reader reads the reason beside
    // it. A refused button stays in the tab order and keeps the focus of a reader who pressed it
    // by keyboard (`RefusableButton`).
    return (
      <RefusableButton look="secondary-compact" refusal={STOPPING_REASON}>
        {STOPPING_LABEL}
      </RefusableButton>
    );
  }
  return (
    <RefusableButton look="secondary-compact" onPress={onStop} refusal={null}>
      {STOP_TRYING_LABEL}
    </RefusableButton>
  );
}
