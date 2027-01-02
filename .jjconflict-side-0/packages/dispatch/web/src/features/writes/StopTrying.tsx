import { Button } from "@legion/design/ui";
import type { ReactNode } from "react";

import { heldPress, useHeldThroughAnswer } from "../../components/held-press";
import { PagePalette } from "../../components/tooltips";
import { STOP_TRYING_LABEL, STOPPING_LABEL, STOPPING_REASON } from "./write-words";

export function StopTrying({
  onStop,
  stopping,
}: {
  readonly onStop: () => void;
  readonly stopping: boolean;
}): ReactNode {
  useHeldThroughAnswer(stopping);
  return (
    <PagePalette>
      <Button
        data-acts-at-once=""
        onClick={heldPress(stopping, onStop).onClick}
        refused={stopping ? STOPPING_REASON : undefined}
        variant="secondary-compact"
      >
        {stopping ? STOPPING_LABEL : STOP_TRYING_LABEL}
      </Button>
    </PagePalette>
  );
}
