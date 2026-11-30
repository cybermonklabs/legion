import { createContext, type ReactNode, useContext } from "react";
import { createPortal } from "react-dom";

/** Where a phone's reading view draws parts of the open item (`PhoneReadingView`): the item's
 *  marks in its strip, and the More panel that holds the head's controls. Each element is null
 *  until the view has drawn it. */
export interface ReadingViewSlots {
  /** Closes More, for a control of the head that moves the reader in the item under it. */
  readonly closeMenu: () => void;
  readonly mark: HTMLElement | null;
  readonly menu: HTMLElement | null;
}

/** Set by a phone's reading view alone; null everywhere else. */
export const ReadingViewSlotsContext = createContext<ReadingViewSlots | null>(null);

/**
 * One of the open item's marks, drawn in the phone reading view's strip, beside its title: an
 * approval's state (`PaneHead`'s `mark`). A question's urgency is no mark of the strip's: its
 * card's coloured edge keeps it (`AskCard`, INFRA-3231's R7). The strip keeps the marks in the
 * order they are drawn. Nothing anywhere else, nor before the strip is drawn.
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
      <StripMark>{mark}</StripMark>
    </>
  );
}
