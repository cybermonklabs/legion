import type { ReactNode } from "react";

import { textMutedOnCanvas } from "../../theme/classes";
import { dangerText } from "../../theme/shell-classes";

/** One line of `file-words.ts` in a file's view: why the view draws no file, or that it is
 *  loading. A read that failed shows in the danger colour. */
export function FileLine({
  failed = false,
  words,
}: {
  failed?: boolean;
  words: string;
}): ReactNode {
  return <p className={`text-sm ${failed ? dangerText : textMutedOnCanvas}`}>{words}</p>;
}
