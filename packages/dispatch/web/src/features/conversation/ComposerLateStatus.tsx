import type { ReactNode } from "react";

import { LateStatus } from "../writes/LateStatus";

/** Stop trying is outside the held fieldset, so it remains available while the send is out. */
export function ComposerLateStatus({
  message,
  onStop,
  quietTone,
  stopping,
}: {
  readonly message: string;
  readonly onStop: () => void;
  readonly quietTone: string;
  readonly stopping: boolean;
}): ReactNode {
  return (
    <LateStatus
      onStop={onStop}
      sr="sr-spec-composer-send-late"
      stopping={stopping}
      text={message}
      tone={quietTone}
    />
  );
}
