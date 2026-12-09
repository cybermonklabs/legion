import type { RefObject } from "react";

import { ROW_ATTRIBUTE } from "./inbox-row";
import { usePendingLanding } from "./reading-view-landing";

/** What a drawer landing has left to do once its `act` has found what it named: nothing, since
 *  `act` acts as it finds. */
function landed(): void {}

/**
 * In the drawer one row is open at a time and a closed row is the short row, which draws no card
 * (the design's Part 2, 9.1), so a key that acts inside a question's card opens its row first and
 * acts on the card the commit draws: Enter's answer box, `1`-`9`'s option, `y`'s Copy reference
 * and `h`'s Snooze, which is the key's way to the press a click makes, as it is on the phone
 * (`reading-view-landing.ts`).
 *
 * `act` answers whether it found what the key named. While it has not - a decision block and an
 * approval draw a skeleton before their card - the landing waits for the commit or the DOM change
 * that draws it (`usePendingLanding`). A reader who puts the focus somewhere of their own
 * meanwhile keeps it there, and a row opened over the one the landing waits for drops it.
 */
export function useDrawerRowLanding({
  listRef,
  open,
  openId,
}: {
  /** The list the drawer draws its rows in, where the opened row is looked up. */
  listRef: RefObject<HTMLElement | null>;
  /** Opens the row in the drawer, the press's own pick (`Inbox`'s `setOpenInDrawer`). */
  open: (id: string) => void;
  /** The row the drawer holds open this commit. */
  openId: string | undefined;
}): (id: string, act: (row: HTMLElement) => boolean) => void {
  const hold = usePendingLanding<(row: HTMLElement) => boolean>({
    find: (list, want) => {
      const row = list.querySelector<HTMLElement>(`[${ROW_ATTRIBUTE}="${CSS.escape(want.id)}"]`);
      return row !== null && want.target(row) ? landed : null;
    },
    openId,
    rootRef: listRef,
  });
  return (id, act) => {
    hold(id, act);
    open(id);
  };
}
