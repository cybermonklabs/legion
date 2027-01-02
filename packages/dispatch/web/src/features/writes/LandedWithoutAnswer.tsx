import type { ReactNode } from "react";

import { textSecondaryOnSurface } from "../../theme/shell-classes";

export function LandedWithoutAnswer({
  children,
  tone = textSecondaryOnSurface,
  what,
}: {
  readonly children?: ReactNode;
  readonly tone?: string;
  readonly what: string;
}): ReactNode {
  return (
    <p className={`text-sm ${tone}`} data-testid="landed-without-answer" role="status">
      {what} was made, but Dispatch lost its answer, so it may take a moment to appear.
      {children === undefined ? null : <> {children}</>}
    </p>
  );
}
