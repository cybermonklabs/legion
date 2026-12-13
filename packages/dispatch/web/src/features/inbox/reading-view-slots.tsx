import { EnclosingPanel, type HoldPanel } from "@legion/design/components/panel-nesting";
import { createContext, type ReactNode, useContext, useLayoutEffect, useRef } from "react";
import { createPortal } from "react-dom";

/** Where a phone's reading view draws parts of the open item (`PhoneReadingView`): the item's
 *  marks in its strip, and the More panel that holds the head's controls. Each element is null
 *  until the view has drawn it. */
export interface ReadingViewSlots {
  /** Closes More, for a control of the head that moves the reader in the item under it. */
  readonly closeMenu: () => void;
  /** Counts portalled controls as part of More's foundation popup. */
  readonly holdPanels: HoldPanel | null;
  readonly mark: HTMLElement | null;
  readonly menu: HTMLElement | null;
}

/** Set by a phone's reading view alone; null everywhere else. */
export const ReadingViewSlotsContext = createContext<ReadingViewSlots | null>(null);

/** The head is portalled from outside the popup's React subtree, so it needs the popup's hold. */
export function ReadingViewMenuSlot({
  onMount,
}: {
  onMount: (menu: HTMLDivElement | null, hold: HoldPanel) => void;
}): ReactNode {
  const hold = useContext(EnclosingPanel);
  const menu = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    if (hold === null) return;
    onMount(menu.current, hold);
    return () => onMount(null, hold);
  }, [hold, onMount]);
  return <div ref={menu} />;
}

/**
 * One of the open item's marks, drawn in the phone reading view's strip, beside its title: a
 * settled ask record's urgency (`AskHeader`), a word short enough for the strip's one line. An
 * open question's card keeps its urgency on its coloured edge alone (`AskCard`). The strip keeps
 * the marks in the order they are drawn. Nothing anywhere else, nor before the strip is drawn.
 */
export function StripMark({ children }: { children: ReactNode }): ReactNode {
  const slots = useContext(ReadingViewSlotsContext);
  if (slots === null || slots.mark === null) return null;
  return createPortal(children, slots.mark);
}

/**
 * The open item's head (`ReadingPaneHead`, `ThreadPaneHead`): its controls, on one line that
 * wraps. Inside a phone's reading view the controls go into the view's More panel, so the item's
 * own words start under the strip. A panel a control there opens - a Snooze's list - is More's
 * while it stands open (`EnclosingPanel`). Everywhere else the head stands where the pane draws
 * it.
 */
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
