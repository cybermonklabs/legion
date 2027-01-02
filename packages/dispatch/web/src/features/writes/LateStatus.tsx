import type { ReactNode } from "react";

import { pressClearanceAround, pressClearanceInComposer } from "../../theme/shell-classes";
import { StopTrying } from "./StopTrying";

export function LateStatus({
  className,
  live = true,
  marks,
  onStop,
  stopping,
  text,
  tone,
}: {
  readonly className?: string;
  readonly live?: boolean;
  readonly marks?: Readonly<Record<string, string>>;
  readonly onStop: () => void;
  readonly stopping: boolean;
  readonly text: string;
  readonly tone: string;
}): ReactNode {
  return (
    <div
      className={`${className === undefined ? "" : `${className} `}flex flex-wrap items-center gap-3 ${pressClearanceAround} ${pressClearanceInComposer}`}
    >
      <p className={`text-sm ${tone}`} role={live ? "status" : undefined} {...marks}>
        {text}
      </p>
      <StopTrying onStop={onStop} stopping={stopping} />
    </div>
  );
}
