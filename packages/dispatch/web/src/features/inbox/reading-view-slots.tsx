import { createContext, type ReactNode, useContext } from "react";
import { createPortal } from "react-dom";

import { EnclosingPanel, type HoldPanel } from "../../components/panel-nesting";

export interface ReadingViewSlots {
  readonly closeMenu: () => void;
  readonly holdPanels: HoldPanel;
  readonly mark: HTMLElement | null;
  readonly menu: HTMLElement | null;
}

export const ReadingViewSlotsContext = createContext<ReadingViewSlots | null>(null);

export function StripMark({ children }: { children: ReactNode }): ReactNode {
  const slots = useContext(ReadingViewSlotsContext);
  if (slots === null || slots.mark === null) return null;
  return createPortal(children, slots.mark);
}

export function PaneHead({ children }: { children: ReactNode }): ReactNode {
  const slots = useContext(ReadingViewSlotsContext);
  if (slots === null) {
    return <header className="flex flex-wrap items-center gap-x-2 gap-y-1">{children}</header>;
  }
  return slots.menu === null
    ? null
    : createPortal(
        <EnclosingPanel.Provider value={slots.holdPanels}>
          <header className="flex flex-wrap items-center gap-x-3 gap-y-2">{children}</header>
        </EnclosingPanel.Provider>,
        slots.menu
      );
}
