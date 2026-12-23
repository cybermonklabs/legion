import { type ReactNode, useRef, useState } from "react";

import { ColumnEdgesContext, useColumnEdges, useOwnColumnEdges } from "../../hooks/useColumnEdges";
import { backdrop50, borderDefault, card } from "../../theme/shell-classes";
import { DIALOG_SCOPE } from "../shell/keymap";
import { useCloseOnNavigation, useDialog } from "../shell/useDialog";
import { Inbox } from "./Inbox";
import type { InboxRoute } from "./inbox-route";
import { useRememberedView, withRemembered } from "./remembered-view";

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
 * the page it covers, not a reader of one row at a time, so it keeps the card in the row at every
 * width, where the Inbox page lists short rows and opens one row's view. The rows scroll in this
 * `aside` rather than in the window, so it is also the box the Inbox's viewport anchor is given
 * (`scroller`): without it the anchor compensates a removed row with `window.scrollBy`, which
 * moves nothing here, and the row the reader's hand is on jumps by a card's height. What the
 * reader's browser keeps - the thread order, which bands they folded, and the view they last set
 * (`remembered-view.ts`) - is theirs rather than the address's, so the drawer and the page agree.
 */
export function InboxDrawer({ onClose, open }: { onClose: () => void; open: boolean }): ReactNode {
  const closeButtonRef = useRef<HTMLButtonElement>(null);
  // An empty route is the Inbox as it opens: the view the reader last set (`remembered-view.ts`),
  // else their own work, newest first, banded by priority, every thread they have not dismissed,
  // and nothing typed in the search box. The page and the drawer read one stored view, and the
  // list writes the reader's changes to it, so a view set or cleared in either is the other's.
  const [filter, setFilter] = useState<InboxRoute>({});
  const [remembered] = useRememberedView();
  const dialog = useDialog<HTMLElement>({ initialFocusRef: closeButtonRef, onClose, open });
  useCloseOnNavigation(open, onClose);
  // The drawer is the column of the list it holds: its selection bar stands over the drawer, not
  // over the page beside it (`useColumnEdges`).
  const column = useOwnColumnEdges();
  useColumnEdges(dialog.containerRef, open, column);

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
        <ColumnEdgesContext.Provider value={column}>
          <Inbox
            filter={withRemembered(filter, remembered)}
            header={{ closeRef: closeButtonRef, kind: "drawer", onClose }}
            keymapScope={DIALOG_SCOPE}
            onFilterChange={setFilter}
            pane={false}
            scroller={dialog.containerRef}
          />
        </ColumnEdgesContext.Provider>
      </aside>
    </>
  );
}
