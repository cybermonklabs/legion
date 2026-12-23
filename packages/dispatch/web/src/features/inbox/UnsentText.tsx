import type { ReactNode } from "react";

import { textPrimaryOnSurface } from "../../theme/classes";
import { borderDefault, textMutedOnSurface } from "../../theme/shell-classes";

export function UnsentText({
  className = "",
  testId,
  text,
  why,
}: {
  className?: string;
  testId: string;
  text: string;
  why: string;
}): ReactNode {
  return (
    <div className={`rounded-xl border p-3 ${borderDefault} ${className}`} data-testid={testId}>
      <p className={`text-xs ${textMutedOnSurface}`}>{why}</p>
      <p className={`mt-1 text-sm whitespace-pre-wrap ${textPrimaryOnSurface}`}>{text}</p>
    </div>
  );
}
