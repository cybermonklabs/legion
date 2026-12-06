import { createContext, type ReactNode, useContext } from "react";
import { createPortal } from "react-dom";

import { EnclosingPanel, type HoldPanel } from "../../components/panel-nesting";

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
 * One of the open item's marks, drawn in the phone reading view's strip, before its title: a
 * question's kind with its word (`AskCard`), an approval's state (`PaneHead`'s `mark`). Each is
 * a word short enough for the strip's one line, which never wraps: the request's state is drawn
 * here by `RequestAwaits`, which names the one document that awaits the reader and no more
 * (INFRA-5200 took the request's whole chip out of the strip, which was cut there; the card
 * draws that chip in full under the question, `ApprovalState`). The strip keeps the marks in the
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
 * approval's short state) into its strip (`StripMark`), so the item's own words start under the
 * strip. A panel a control there opens - a Snooze's list - is More's while it stands open
 * (`EnclosingPanel`). Everywhere else the head stands where the pane draws it, and `mark` is not
 * drawn: the controls carry the same state.
 *
 * A head with no controls draws no line at all, and no panel: the card's frame head carries
 * them now (the design's Part 2, 9.4; step 9's review, fix 5), and a bar of its own over the
 * card would be the loose head line that went. The view reads the empty panel and draws no
 * More for it (`PhoneReadingView`).
 */
export function PaneHead({
  children,
  mark,
}: {
  children?: ReactNode;
  mark?: ReactNode;
}): ReactNode {
  const slots = useContext(ReadingViewSlotsContext);
  const empty = children === undefined || children === null || children === false;
  if (slots === null) {
    return empty ? null : (
      <header className="flex flex-wrap items-center gap-x-2 gap-y-1">{children}</header>
    );
  }
  return (
    <>
      {slots.menu === null || empty
        ? null
        : createPortal(
            <EnclosingPanel.Provider value={slots.holdPanels}>
              <header className="flex flex-wrap items-center gap-x-3 gap-y-2">{children}</header>
            </EnclosingPanel.Provider>,
            slots.menu
          )}
      <StripMark>{mark}</StripMark>
    </>
  );
}
