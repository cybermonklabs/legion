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
export const CompactPaneHeadingTarget = createContext<HTMLElement | null>(null);
export const CardReferenceInHead = createContext<string | undefined>(undefined);

export function StripMark({ children }: { children: ReactNode }): ReactNode {
  const slots = useContext(ReadingViewSlotsContext);
  if (slots === null || slots.mark === null) return null;
  return createPortal(children, slots.mark);
}

export function PaneHead({
  children,
  heading,
}: {
  children: ReactNode;
  heading?: ReactNode;
}): ReactNode {
  const slots = useContext(ReadingViewSlotsContext);
  const headingTarget = useContext(CompactPaneHeadingTarget);
  if (slots === null) {
    return (
      <header className="relative flex flex-wrap items-center gap-x-2 gap-y-1">
        {heading}
        {children}
      </header>
    );
  }
  return (
    <>
      {heading === undefined || headingTarget === null
        ? null
        : createPortal(<header className="relative mb-3 min-w-0">{heading}</header>, headingTarget)}
      {slots.menu === null
        ? null
        : createPortal(
            <EnclosingPanel.Provider value={slots.holdPanels}>
              <header className="flex flex-wrap items-center gap-x-3 gap-y-2">{children}</header>
            </EnclosingPanel.Provider>,
            slots.menu
          )}
    </>
  );
}
