/**
 * The Inbox's browser-kept choices: the ones that belong to the person's browser rather than to
 * the list they linked. The page and the drawer read the same values, so the two agree, and a
 * reload keeps them. Everything the address can carry - the filters, the sort, the grouping and
 * the switch between the Inbox and what the reader has dismissed out of it - stays in the
 * address on the page and in `useState` in the drawer.
 *
 * The thread order is a browser-kept choice too, but it is no Inbox setting: every thread in
 * Dispatch reads in it, so it lives with the thread modules (`features/threads/thread-order.ts`).
 */

import { useCallback } from "react";

import type { InboxGroupBy } from "../refs/routes";
import { useUserPreference } from "../shell/userPreference";
import { type FoldedByGrouping, foldedBands, readFolded } from "./folded-groups";

/**
 * Which bands of `by` are folded shut, and the toggle that folds one. **Later** starts folded -
 * its rows are the ones the reader already dealt with by deferring - and from the moment they
 * fold or open anything under this grouping, the set they left is the whole answer.
 */
export function useFoldedGroups(by: InboxGroupBy): [ReadonlySet<string>, (key: string) => void] {
  const [stored, setStored] = useUserPreference<FoldedByGrouping>(
    "inbox.folded-groups",
    readFolded,
    (value) => JSON.stringify(value)
  );
  const folded = foldedBands(stored, by);
  const toggle = useCallback(
    (key: string) => {
      const next = new Set(foldedBands(stored, by));
      if (!next.delete(key)) next.add(key);
      setStored({ ...stored, [by]: [...next] });
    },
    [by, setStored, stored]
  );
  return [folded, toggle];
}
