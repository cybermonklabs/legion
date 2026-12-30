import type { ReactNode } from "react";

import { useHeldThroughAnswer } from "../../components/held-press";
import { RefusableButton } from "../../components/RefusableButton";
import { STOP_TRYING_LABEL, STOPPING_LABEL, STOPPING_REASON } from "./write-words";

export function StopTrying({
  onStop,
  stopping,
}: {
  readonly onStop: () => void;
  readonly stopping: boolean;
}): ReactNode {
  useHeldThroughAnswer(stopping);
  if (stopping) {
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
