import { type ReactNode, useRef, useState } from "react";

import { ColumnEdgesContext, useColumnEdges, useOwnColumnEdges } from "../../hooks/useColumnEdges";
import { backdrop50, borderDefault, card } from "../../theme/shell-classes";
import { DIALOG_SCOPE } from "../shell/keymap";
import { useCloseOnNavigation, useDialog } from "../shell/useDialog";
import { Inbox } from "./Inbox";
import type { InboxRoute } from "./inbox-route";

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
 * dialog's keydown handling never reaches. `pane={false}` draws short rows and opens at most
 * one card among them, at every width. The rows scroll in this `aside`, so the viewport anchor
 * uses the drawer's scroller and can keep the row under the reader's hand in place.
 * Thread order and folded bands stay in the browser, so the drawer and page agree.
 */
export function InboxDrawer({ onClose, open }: { onClose: () => void; open: boolean }): ReactNode {
  const closeButtonRef = useRef<HTMLButtonElement>(null);
  // An empty route is the Inbox as it opens: the reader's own work, newest first, banded by
  // priority, every thread they have not dismissed, and nothing typed in the search box.
  const [filter, setFilter] = useState<InboxRoute>({});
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
        // Short-row checkbox labels extend 20 px left of the checkbox.
        className={`fixed inset-y-0 right-0 z-40 flex w-full flex-col overflow-y-auto border-l p-4 shadow-2xl md:max-w-md [&_[data-inbox-row-head]]:pl-1 ${card} ${borderDefault}`}
        data-testid="inbox-drawer"
        ref={dialog.containerRef}
        role="dialog"
      >
        <ColumnEdgesContext.Provider value={column}>
          <Inbox
            filter={filter}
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
