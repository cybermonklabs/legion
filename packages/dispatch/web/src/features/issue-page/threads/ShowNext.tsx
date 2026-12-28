import type { ReactNode } from "react";

import { ownRead, useReadButton } from "../../../components/read-button";
import { pageLineBorder, pageMutedText } from "../../../theme/shell-classes";
import { authorText, pageChrome } from "../page-structure";
import { DASHBOARD_WORDS } from "../page-words";

export function ShowNext({
  busy,
  error,
  held = false,
  left,
  onShow,
}: {
  readonly busy: boolean;
  /** How the read of the next pages ended last. */
  readonly error?: unknown;
  readonly held?: boolean;
  readonly left: number;
  readonly onShow: () => void;
}): ReactNode {
  const next = useReadButton({
    held,
    reads: [ownRead(busy, error)],
    start: onShow,
    words: { busy: DASHBOARD_WORDS.next_twenty_busy, idle: DASHBOARD_WORDS.next_twenty },
  });
  if (left <= 0) return null;
  return (
    <button
      aria-busy={busy || undefined}
      className={`self-start rounded-lg border px-3 py-1 text-sm font-medium aria-disabled:opacity-50 ${pageLineBorder} ${pageMutedText}`}
      {...next.props}
      type="button"
      {...pageChrome}
    >
      <span>
        {`${next.label} · `}
        <span {...authorText}>{left}</span>
        {` ${DASHBOARD_WORDS.left}`}
      </span>
    </button>
  );
}
