import type { ReactNode } from "react";

import { StopTrying } from "../writes/StopTrying";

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
    <div className="flex flex-wrap items-center gap-3">
      <p className={`text-sm ${quietTone}`} role="status">
        {message}
      </p>
      <StopTrying onStop={onStop} stopping={stopping} />
    </div>
  );
}
