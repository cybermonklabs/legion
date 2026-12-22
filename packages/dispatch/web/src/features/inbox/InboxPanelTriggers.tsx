import { createContext, lazy, type ReactNode, type RefObject } from "react";
import { ControlPopover } from "../../components/ControlRow";
import { CONTROL } from "../../components/control-names";
import type { DisplayMenuProps } from "../../components/DisplayMenu";
import type { ViewPanelProps } from "../../components/ViewPanel";

export const InboxPanelContainer = createContext<RefObject<HTMLDivElement | null> | undefined>(
  undefined
);
export const INBOX_PANEL_SCROLL =
  "max-h-[max(0px,calc(var(--available-height)_-_10px))] overflow-y-auto";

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
