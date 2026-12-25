import type { ReactNode } from "react";

import { textSecondaryOnSurface } from "../../theme/shell-classes";

export function LandedWithoutAnswer({
  children,
  what,
}: {
  readonly children?: ReactNode;
  readonly what: string;
}): ReactNode {
  return (
    <p
      className={`text-sm ${textSecondaryOnSurface}`}
      data-testid="landed-without-answer"
      role="status"
    >
      {what} was made, but Dispatch lost its answer, so it may take a moment to appear.
      {children === undefined ? null : <> {children}</>}
    </p>
  );
}
