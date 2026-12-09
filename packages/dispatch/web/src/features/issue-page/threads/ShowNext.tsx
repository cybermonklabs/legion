import type { ReactNode } from "react";

import { pageLineBorder, pageMutedText } from "../../../theme/shell-classes";
import { authorText, pageChrome } from "../page-structure";
import { DASHBOARD_WORDS } from "../page-words";

/**
 * The control under a choice's rows while rows are left (dispatch://INFRA-5704/spec#b-r-view, R2):
 * it shows the next 20 and says how many are left, as "Show the next 20 · 31 left". It is this
 * part's own control, in the words a tile's list on Dashboard draws for the same act
 * (`DASHBOARD_WORDS`), and it draws nothing once no row is left. Paging is no fold: the rows it
 * shows stay drawn.
 *
 * A press asks the view for the next 20 rows, and the view reads a route's next page only then
 * (R3, R15). While those rows wait on a read the control reads busy. No choice advances another
 * page while busy. Only Waiting on me opens an interactive scope and marks the page requested
 * before the busy check, so its pending reads can be promoted. The control is never disabled,
 * so the focus stays on it.
 */
export function ShowNext({
  busy,
  left,
  onShow,
}: {
  /** Whether the rows a press asked for wait on a read. */
  readonly busy: boolean;
  /** The number the control says is left. */
  readonly left: number;
  /** Asks for the next 20 rows unless busy. Only Waiting on me opens an interactive scope and
   *  marks the page requested before the busy check, so its pending reads can be promoted. */
  readonly onShow: () => void;
}): ReactNode {
  if (left <= 0) return null;
  return (
    <button
      aria-busy={busy || undefined}
      className={`self-start rounded-lg border px-3 py-1 text-sm font-medium aria-busy:opacity-50 ${pageLineBorder} ${pageMutedText}`}
      onClick={onShow}
      type="button"
      {...pageChrome}
    >
      {/* One span preserves the spaces around the number below 1280 px, where a coarse pointer
          on the device makes the button a flex box under `styles.css`. */}
      <span>
        {`${DASHBOARD_WORDS.next_twenty} · `}
        <span {...authorText}>{left}</span>
        {` ${DASHBOARD_WORDS.left}`}
      </span>
    </button>
  );
}
