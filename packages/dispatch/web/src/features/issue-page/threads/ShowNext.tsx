import type { ReactNode } from "react";

import { dsGhostControlStart } from "../../../components/design-controls";
import { pageMutedText } from "../../../theme/shell-classes";
import { authorText, pageChrome } from "../../issue/text-marks";
import { DASHBOARD_WORDS } from "../page-words";

/**
 * The control under a choice's rows while rows are left (dispatch://INFRA-5704/spec#b-r-view, R2):
 * it shows the next 20 and says how many are left, as "Show the next 20 · 31 left". It is this
 * part's own control, in the words a tile's list on Dashboard draws for the same act
 * (`DASHBOARD_WORDS`), and it draws nothing once no row is left. Paging is no fold: the rows it
 * shows stay drawn.
 *
 * A press asks the view for the next 20 rows, and the view reads a route's next page only then
 * (R3, R15). While those rows wait on a read the control reads busy, and a press asks for nothing
 * more, as a failed read's Retry does (`FailedReadLine`): the control is never disabled, so the
 * focus stays on it.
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
  /** Asks for the next 20 rows. */
  readonly onShow: () => void;
}): ReactNode {
  if (left <= 0) return null;
  return (
    <button
      aria-busy={busy || undefined}
      // A ghost control that starts its line, never an outlined button standing alone under
      // the rows (the design's Part 5, 21.2 rules 1 and 3; the triage's items 28 and 30).
      className={`${dsGhostControlStart} self-start aria-busy:opacity-50 ${pageMutedText}`}
      onClick={() => {
        if (!busy) onShow();
      }}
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
