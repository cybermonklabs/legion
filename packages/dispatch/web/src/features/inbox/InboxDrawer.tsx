import { type ReactNode, useEffect, useRef, useState } from "react";

import { ColumnEdgesContext, useColumnEdges, useOwnColumnEdges } from "../../hooks/useColumnEdges";
import { backdrop50, borderDefault, card } from "../../theme/shell-classes";
import { DIALOG_SCOPE } from "../shell/keymap";
import { useDialog } from "../shell/useDialog";
import { warmCompose } from "./ComposeDialog";
import { Inbox } from "./Inbox";
import type { InboxRoute } from "./inbox-route";
import { useRememberedView } from "./remembered-view";

export function InboxDrawer({ onClose, open }: { onClose: () => void; open: boolean }): ReactNode {
  const closeButtonRef = useRef<HTMLButtonElement>(null);
  const [filter, setFilter] = useState<InboxRoute>({});
  const [remembered] = useRememberedView();
  const dialog = useDialog<HTMLElement>({ initialFocusRef: closeButtonRef, onClose, open });
  const column = useOwnColumnEdges();
  useColumnEdges(dialog.containerRef, open, column);
  useEffect(() => {
    if (open) warmCompose();
  }, [open]);

  if (!open) {
    return null;
  }
  return (
    <>
      {/* biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change */}
      <div aria-hidden="true" className={`fixed inset-0 z-30 ${backdrop50}`} onClick={onClose} />
      {/* biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change */}
      <aside
        aria-label="Inbox"
        aria-modal="true"
        // biome-ignore lint/plugin: main's existing markup, which INFRA-5939's Inbox split does not change
        className={`fixed inset-y-0 right-0 z-40 flex w-full flex-col overflow-y-auto border-l p-4 shadow-2xl md:max-w-md ${card} ${borderDefault}`}
        data-testid="inbox-drawer"
        ref={dialog.containerRef}
        role="dialog"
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
            scroller={dialog.containerRef}
          />
        </ColumnEdgesContext.Provider>
      </aside>
    </>
  );
}
