import { type ReactNode, useRef, useState } from "react";

import { dsGhostControl } from "../../components/design-controls";
import { textPrimaryOnSurface } from "../../theme/classes";
import { backdrop50, borderDefault, card, textMutedOnSurface } from "../../theme/shell-classes";
import type { InboxRoute } from "../refs/page-routes";
import { DIALOG_SCOPE, useKeymap } from "../shell/keymap";
import { useCloseOnNavigation, useDialog } from "../shell/useDialog";
import { Inbox } from "./Inbox";

/**
 * The Inbox as a peek over whatever page is open (LEGION-547): the same list, cards and actions
 * as the Inbox page, mounted once in the app shell as a sibling of `<main>` so a route change
 * underneath never unmounts the page beneath it - the drawer itself closes instead
 * (`useCloseOnNavigation`), which is also what "open the item" from inside it does.
 *
 * Its filters, sort, grouping, Inbox-or-Dismissed switch and search text are its own `useState`,
 * never the URL: `Inbox`'s `filter`/`onFilterChange` exist exactly so a peek embedded on, say,
 * the Agents page does not navigate it to `/` the moment someone picks a person or types a word.
 * `keymapScope={DIALOG_SCOPE}` puts its j/k/Enter/Escape bindings on the scope a dialog anywhere
 * on the stack exclusively consults, instead of the standalone page's `inbox` scope, which a
 * dialog's keydown handling never reaches. `pane={false}` is the third: a peek is a strip beside
 * the page it covers, not a reader of one row at a time, so the row a press opens draws its card
 * in place at every width - one row at a time, every other row the short row with its mark
 * checkbox (the design's Part 2, 9.1) - where the Inbox page lists short rows and opens one
 * row's view. The rows scroll in this `aside` rather than in the window, so it is also the box
 * the Inbox's viewport anchor is given
 * (`scroller`): without it the anchor compensates a removed row with `window.scrollBy`, which
 * moves nothing here, and the row the reader's hand is on jumps by a card's height. What the
 * reader's browser keeps - the thread order, and which bands they folded - is theirs rather than
 * the address's, so the drawer and the page agree.
 */
export function InboxDrawer({ onClose, open }: { onClose: () => void; open: boolean }): ReactNode {
  const closeButtonRef = useRef<HTMLButtonElement>(null);
  // An empty route is the Inbox as it opens: the reader's own work, newest first, banded by
  // priority, every thread they have not dismissed, and nothing typed in the search box.
  const [filter, setFilter] = useState<InboxRoute>({});
  const dialog = useDialog<HTMLElement>({ initialFocusRef: closeButtonRef, onClose, open });
  // `i` opens the drawer from the page under it (`app.tsx`) and closes it from inside: a
  // dialog's keys are the dialog scope's alone, so the shell's own binding never reaches here
  // and the one key would open the drawer and then do nothing.
  useKeymap(
    DIALOG_SCOPE,
    open
      ? [
          {
            // Closing the drawer gives the focus back to what opened it (`useDialog`).
            effect: "moves the reader" as const,
            id: "inbox-drawer.close",
            keys: "i",
            label: "Close the inbox",
            run: onClose,
          },
        ]
      : []
  );
  useCloseOnNavigation(open, onClose);

  if (!open) {
    return null;
  }
  return (
    <>
      <div aria-hidden="true" className={`fixed inset-0 z-30 ${backdrop50}`} onClick={onClose} />
      <aside
        aria-label="Inbox"
        aria-modal="true"
        className={`fixed inset-y-0 right-0 z-40 flex w-full flex-col overflow-y-auto border-l p-4 shadow-2xl md:max-w-md ${card} ${borderDefault}`}
        data-testid="inbox-drawer"
        ref={dialog.containerRef}
        role="dialog"
      >
        <div className={`mb-4 flex items-center justify-between border-b pb-3 ${borderDefault}`}>
          <h2 className={`text-base font-semibold ${textPrimaryOnSurface}`}>Inbox</h2>
          <button
            // A ghost control at the design language's one control height, not a 44 px box
            // outlined by its own focus among the drawer's ghost controls, at every width (the
            // design's Part 5, 21.2 rule 3; the triage's item 28).
            className={`${dsGhostControl} ${textMutedOnSurface}`}
            onClick={onClose}
            ref={closeButtonRef}
            type="button"
          >
            Close
          </button>
        </div>
        <Inbox
          filter={filter}
          keymapScope={DIALOG_SCOPE}
          onFilterChange={setFilter}
          pane={false}
          scroller={dialog.containerRef}
        />
      </aside>
    </>
  );
}
