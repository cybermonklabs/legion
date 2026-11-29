import { createContext, type ReactNode, useContext } from "react";
import { createPortal } from "react-dom";

import type { HoldPanel } from "../../components/panel-nesting";
import { HoldsPanels } from "../../components/usePanelDismiss";

/** Where a phone's reading view draws parts of the open item (`PhoneReadingView`): the item's
 *  marks in its strip, and the More panel that holds the head's controls. Each element is null
 *  until the view has drawn it. */
export interface ReadingViewSlots {
  /** Closes More, for a control of the head that moves the reader in the item under it. */
  readonly closeMenu: () => void;
  /** Counts a panel a control of More opens as part of More (`usePanelDismiss`). */
  readonly holdPanels: HoldPanel;
  readonly mark: HTMLElement | null;
  readonly menu: HTMLElement | null;
}

/** Set by a phone's reading view alone; null everywhere else. */
export const ReadingViewSlotsContext = createContext<ReadingViewSlots | null>(null);

/**
 * One of the open item's marks, drawn in the phone reading view's strip, beside its title: a
 * question's urgency (`AskCard`), an approval's state (`PaneHead`'s `mark`). The strip keeps
 * them in the order they are drawn. Nothing anywhere else, nor before the strip is drawn.
 */
export function StripMark({ children }: { children: ReactNode }): ReactNode {
  const slots = useContext(ReadingViewSlotsContext);
  if (slots === null || slots.mark === null) return null;
  return createPortal(children, slots.mark);
}

/**
 * The open item's head (`ReadingPaneHead`, `ThreadPaneHead`): its controls, on one line that
 * wraps. Inside a phone's reading view the controls go into the view's More panel, and `mark` (an
 * approval's state) into its strip (`StripMark`), so the item's own words start under the strip.
 * A panel a control there opens - a Snooze's list - is More's while it stands open
 * (`HoldsPanels`). Everywhere else the head stands where the pane draws it, and `mark` is not
 * drawn: the controls carry the same state.
 */
export function PaneHead({ children, mark }: { children: ReactNode; mark?: ReactNode }): ReactNode {
  const slots = useContext(ReadingViewSlotsContext);
  if (slots === null) {
    return <header className="flex flex-wrap items-center gap-x-2 gap-y-1">{children}</header>;
  }
  return (
    <>
      {slots.menu === null
        ? null
        : createPortal(
            <HoldsPanels hold={slots.holdPanels}>
              <header className="flex flex-wrap items-center gap-x-3 gap-y-2">{children}</header>
            </HoldsPanels>,
            slots.menu
          )}
      <StripMark>{mark}</StripMark>
    </>
  );
}
