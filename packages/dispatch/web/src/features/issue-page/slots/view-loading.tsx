import type { ReactNode } from "react";

import { pageMutedText } from "../../../theme/shell-classes";
import { pageChrome } from "../page-structure";
import { ANSWER_LINES, PRESET_NAMES, type Preset } from "../page-words";

export function ViewLoadingLine({ preset }: { readonly preset: Preset }): ReactNode {
  return (
    <p
      aria-busy="true"
      aria-label={PRESET_NAMES[preset]}
      className={`py-4 text-sm ${pageMutedText}`}
      data-view-loading={preset}
      role="status"
      {...pageChrome}
    >
      {PRESET_NAMES[preset]} · {ANSWER_LINES.loading_view}
    </p>
  );
}
