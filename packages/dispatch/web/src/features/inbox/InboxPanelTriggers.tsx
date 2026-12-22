import { lazy, type ReactNode } from "react";
import { CONTROL } from "../../components/control-names";
import type { DisplayMenuProps } from "../../components/DisplayMenu";
import { ControlPopover } from "../../components/list/ControlRow";
import type { ViewPanelProps } from "../../components/ViewPanel";
import { INBOX_PANEL_SCROLL, InboxPanelContainer } from "./inbox-panel-context";

const loadFields = () => import("./InboxPanels");
export const InboxFieldControl = lazy(() =>
  loadFields().then(({ InboxFilterField }) => ({ default: InboxFilterField }))
);
export const InboxFilterPanel = lazy(() =>
  loadFields().then((fields) => ({ default: fields.InboxFilterPanel }))
);
const InboxViewFields = lazy(() =>
  loadFields().then((fields) => ({ default: fields.InboxViewFields }))
);

// The bar draws its triggers at first paint. A popup only loads its fields when it opens.
export function renderInboxPanel(props: ViewPanelProps): ReactNode {
  return (
    <ControlPopover {...props} openOnArrow panelClassName="w-[294px]">
      {(close, container) => (
        <InboxPanelContainer.Provider value={container}>
          <div className={INBOX_PANEL_SCROLL}>{props.children(close)}</div>
        </InboxPanelContainer.Provider>
      )}
    </ControlPopover>
  );
}

export function renderInboxView({
  appearance,
  label,
  onOpenChange,
  open,
  role,
  sections,
  size,
}: Omit<DisplayMenuProps, "renderPanel">): ReactNode {
  return (
    <ControlPopover
      align={role === undefined ? "left" : "right"}
      appearance={appearance}
      control={CONTROL.displayMenu}
      label={label}
      onOpenChange={onOpenChange}
      open={open}
      openOnArrow={role === undefined}
      panelClassName="w-64"
      role={role}
      size={size}
    >
      {(_, container) => (
        <InboxPanelContainer.Provider value={container}>
          <InboxViewFields sections={sections} />
        </InboxPanelContainer.Provider>
      )}
    </ControlPopover>
  );
}
