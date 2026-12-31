import type { ReactNode } from "react";

import { LateStatus } from "../writes/LateStatus";

export function ComposerLateStatus({
  message,
  onStop,
  outlined,
  quietTone,
  stopping,
}: {
  readonly message: string;
  readonly onStop: () => void;
  readonly outlined: boolean;
  readonly quietTone: string;
  readonly stopping: boolean;
}): ReactNode {
  return (
    <LateStatus
      className={outlined ? "any-pointer-coarse:mt-1" : undefined}
      onStop={onStop}
      stopping={stopping}
      text={message}
      tone={quietTone}
    />
  );
}
