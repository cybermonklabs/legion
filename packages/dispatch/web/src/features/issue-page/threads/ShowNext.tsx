import type { ReactNode } from "react";

import { pageLineBorder, pageMutedText } from "../../../theme/shell-classes";
import { authorText, pageChrome } from "../page-structure";
import { DASHBOARD_WORDS } from "../page-words";

export function ShowNext({
  busy,
  left,
  onShow,
}: {
  readonly busy: boolean;
  readonly left: number;
  readonly onShow: () => void;
}): ReactNode {
  if (left <= 0) return null;
  return (
    <button
      aria-busy={busy || undefined}
      className={`self-start rounded-lg border px-3 py-1 text-sm font-medium aria-busy:opacity-50 ${pageLineBorder} ${pageMutedText}`}
      onClick={() => {
        if (!busy) onShow();
      }}
      type="button"
      {...pageChrome}
    >
      {}
      <span>
        {`${DASHBOARD_WORDS.next_twenty} · `}
        <span {...authorText}>{left}</span>
        {` ${DASHBOARD_WORDS.left}`}
      </span>
    </button>
  );
}
