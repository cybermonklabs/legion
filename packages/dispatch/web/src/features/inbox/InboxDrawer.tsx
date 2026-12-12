import { Dialog, DialogPopup } from "@legion/design";
import { appKeymap, DIALOG_SCOPE } from "@legion/design/shell/keymap";
import { useCloseOnNavigation } from "@legion/design/hooks/useCloseOnNavigation";
import { borderDefault, card } from "@legion/design/theme/shell-classes";
import { type ReactNode, useRef, useState } from "react";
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
 * dialog's keydown handling never reaches. `pane={false}` is the third: a peek is a strip beside
 * the page it covers, not a reader of one row at a time, so it keeps the card in the row at every
 * width, where the Inbox page lists short rows and opens one row's view. The rows scroll in this
 * `aside` rather than in the window, so it is also the box the Inbox's viewport anchor is given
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
  const containerRef = useRef<HTMLDivElement>(null);
  useCloseOnNavigation(open, onClose);

  if (!open) {
    return null;
  }
  return (
    <Dialog
      open={open}
      maskPageKeys={false}
      onOpenChange={(next, details) => {
        if (next) return;
        if (details.reason === "escape-key" && details.event instanceof KeyboardEvent) {
          // The list's inner Escape steps act before the drawer's final Escape-to-close.
          if (!details.event.defaultPrevented) appKeymap.handleKeyDown(details.event);
          if (details.event.defaultPrevented) {
            details.cancel();
            return;
          }
        }
        onClose();
      }}
    >
      <DialogPopup
        aria-label="Inbox"
        placement="right"
        panelMarker={false}
        initialFocus={closeButtonRef}
        className={`w-full overflow-y-auto border-l p-4 shadow-2xl md:max-w-md ${card} ${borderDefault}`}
        data-testid="inbox-drawer"
        ref={containerRef}
      >
        <Inbox
          filter={filter}
          header={{ closeRef: closeButtonRef, kind: "drawer", onClose }}
          keymapScope={DIALOG_SCOPE}
          onFilterChange={setFilter}
          pane={false}
          scroller={containerRef}
        />
      </DialogPopup>
    </Dialog>
  );
}
