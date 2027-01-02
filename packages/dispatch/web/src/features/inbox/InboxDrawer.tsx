import { type ReactNode, useRef, useState } from "react";
import { AppDialog } from "../../components/AppDialog";
import { DIALOG_SCOPE } from "../../hooks/keymap";
import { ColumnEdgesContext, useColumnEdges, useOwnColumnEdges } from "../../hooks/useColumnEdges";
import { Inbox } from "./Inbox";
import type { InboxRoute } from "./inbox-route";
import { useRememberedView } from "./remembered-view";

export function InboxDrawer({ onClose, open }: { onClose: () => void; open: boolean }): ReactNode {
  const closeButtonRef = useRef<HTMLButtonElement>(null);
  const [filter, setFilter] = useState<InboxRoute>({});
  const [remembered] = useRememberedView();
  const [popup, setPopup] = useState<HTMLElement | null>(null);
  const box = useRef(popup);
  box.current = popup;
  const column = useOwnColumnEdges();
  useColumnEdges(box, popup !== null, column);

  if (!open) {
    return null;
  }
  return (
    <AppDialog
      backdrop={50}
      className="flex flex-col"
      data-testid="inbox-drawer"
      initialFocusRef={closeButtonRef}
      label="Inbox"
      onClose={onClose}
      placement="right"
      popupRef={setPopup}
      width="lg"
    >
      <ColumnEdgesContext.Provider value={column}>
        <Inbox
          filter={{
            ...filter,
            ...(filter.section === "needs-you"
              ? {}
              : { assignees: remembered.assignees, filters: remembered.filters }),
            group: remembered.group,
            sort: remembered.sort,
          }}
          header={{ closeRef: closeButtonRef, kind: "drawer", onClose }}
          keymapScope={DIALOG_SCOPE}
          onFilterChange={setFilter}
          pane={false}
          scroller={box}
        />
      </ColumnEdgesContext.Provider>
    </AppDialog>
  );
}
