import type { ReactNode } from "react";

import { LateStatus } from "../writes/LateStatus";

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
      className="any-pointer-coarse:py-2.5"
      onStop={onStop}
      stopping={stopping}
      text={message}
      tone={quietTone}
    />
  );
}
