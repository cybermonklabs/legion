import type { ReactNode } from "react";

import { textMutedOnCanvas } from "../../theme/classes";
import { dangerText } from "../../theme/shell-classes";

export function FileLine({
  failed = false,
  words,
}: {
  failed?: boolean;
  words: string;
}): ReactNode {
  return <p className={`text-sm ${failed ? dangerText : textMutedOnCanvas}`}>{words}</p>;
}
