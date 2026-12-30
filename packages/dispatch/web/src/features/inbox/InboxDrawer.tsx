import { Dialog, DialogPopup } from "@legion/design/ui";
import { type ReactNode, useRef, useState } from "react";

import { ColumnEdgesContext, useColumnEdges, useOwnColumnEdges } from "../../hooks/useColumnEdges";
import { borderDefault, card } from "../../theme/shell-classes";
import { DIALOG_SCOPE } from "../shell/keymap";
import { usePackageDialog } from "../shell/useDialog";
import { Inbox } from "./Inbox";
import type { InboxRoute } from "./inbox-route";
import { useRememberedView } from "./remembered-view";

export function InboxDrawer({ onClose, open }: { onClose: () => void; open: boolean }): ReactNode {
  const closeButtonRef = useRef<HTMLButtonElement>(null);
  const [filter, setFilter] = useState<InboxRoute>({});
  const [remembered] = useRememberedView();
  const dialog = usePackageDialog({ initialFocusRef: closeButtonRef, onClose, open });
  const box = useRef<HTMLElement | null>(null);
  box.current = dialog.element;
  const column = useOwnColumnEdges();
  useColumnEdges(box, open && dialog.element !== null, column);

  return (
    <Dialog {...dialog.root}>
      <DialogPopup
        {...dialog.popup}
        aria-label="Inbox"
        backdrop={50}
        className={`flex flex-col ${card} ${borderDefault}`}
        data-testid="inbox-drawer"
        placement="right"
        surface={false}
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
      </DialogPopup>
    </Dialog>
  );
}
