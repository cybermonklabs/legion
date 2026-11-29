import { createContext, type ReactNode, useContext } from "react";
import { createPortal } from "react-dom";

/** Where a phone's reading view draws the open item's head (`ReadingView`): the one small mark
 *  its strip keeps, and the More panel that holds the head's controls. Each is null until the
 *  view has drawn it. */
export interface ReadingViewSlots {
  /** Closes More, for a control of the head that moves the reader in the item under it. */
  readonly closeMenu: () => void;
  readonly mark: HTMLElement | null;
  readonly menu: HTMLElement | null;
}

/** Set by a phone's reading view alone; null everywhere else. */
export const ReadingViewSlotsContext = createContext<ReadingViewSlots | null>(null);

/**
 * The open item's head (`ReadingPaneHead`, `ThreadPaneHead`): its controls, on one line that
 * wraps. Inside a phone's reading view the controls go into the view's menu, and `mark` (an
 * approval's state) into the view's top line, so the item's own words start under that one line.
 * Everywhere else the head stands where the pane draws it, and `mark` is not drawn: the
 * controls carry the same state.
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
            <header className="flex flex-wrap items-center gap-x-3 gap-y-2">{children}</header>,
            slots.menu
          )}
      {slots.mark === null || mark === undefined ? null : createPortal(mark, slots.mark)}
    </>
  );
}
