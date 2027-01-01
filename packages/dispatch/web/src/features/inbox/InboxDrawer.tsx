import { type ReactNode, useCallback, useRef, useState } from "react";

import { ColumnEdgesContext, useColumnEdges, useOwnColumnEdges } from "../../hooks/useColumnEdges";
import { AppDialog } from "../shell/AppDialog";
import { DIALOG_SCOPE } from "../shell/keymap";
import { Inbox } from "./Inbox";
import type { InboxRoute } from "./inbox-route";
import { useRememberedView } from "./remembered-view";

export function InboxDrawer({ onClose, open }: { onClose: () => void; open: boolean }): ReactNode {
  const closeButtonRef = useRef<HTMLButtonElement>(null);
  const [filter, setFilter] = useState<InboxRoute>({});
  const [remembered] = useRememberedView();
  const [popup, setPopup] = useState<HTMLElement | null>(null);
  const box = useRef<HTMLElement | null>(null);
  const takePopup = useCallback((node: HTMLElement | null) => {
    box.current = node;
    setPopup(node);
  }, []);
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
      popupRef={takePopup}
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
