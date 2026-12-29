import { createContext, type ReactNode, type RefObject, useContext, useState } from "react";

import { quoteAccentBorder } from "../../theme/classes";
import { focusVisibleRing } from "../../theme/shell-classes";
import { HeldFootSlot } from "../ask-body/held-foot";

export interface SectionBar {
  height: number;
  top: number;
}

export interface PaneScroll {
  readonly after?: ReactNode;
  readonly content?: RefObject<HTMLDivElement | null>;
  readonly scroller?: RefObject<HTMLElement | null>;
  readonly sectionBar?: SectionBar;
}

export const PaneScrollContext = createContext<PaneScroll | null>(null);

export function usePaneScroll(): PaneScroll | null {
  return useContext(PaneScrollContext);
}

export const PANE_FILL = "flex min-h-0 flex-1 flex-col";

// The card frame does not clip, so a framed record's urgency notch can stand over its top edge,
// as it does in the drawer. The column's scroller and held foot round themselves to the frame's
// inner corners in its place: the frame is rounded-lg with a 1 px border.
export const PANE_CARD_COLUMN = PANE_FILL;

// Whole literals, so Tailwind finds each class: the scroller's top corners, its bottom corners
// while the held foot slot is empty, and the held foot's own bottom corners.
const CARD_SCROLLER_CORNERS =
  "rounded-t-[calc(var(--radius-lg)-1px)] [&:has(+[data-held-foot-slot]:empty)]:rounded-b-[calc(var(--radius-lg)-1px)]";
const CARD_FOOT_CORNERS = "[&>*]:rounded-b-[calc(var(--radius-lg)-1px)]";

export function PaneScroller({
  children,
  inCard,
  pane,
}: {
  children: ReactNode;
  inCard: boolean;
  pane: PaneScroll;
}): ReactNode {
  const { content, scroller, sectionBar } = pane;
  return (
    <section
      aria-label="Question body"
      className={`min-h-0 flex-1 overflow-y-auto outline-none focus-visible:ring-2 ${inCard ? `focus-visible:ring-inset ${CARD_SCROLLER_CORNERS}` : ""} ${focusVisibleRing}`}
      data-inbox-pane-scroller=""
      data-testid="inbox-pane-scroller"
      ref={scroller}
      // biome-ignore lint/a11y/noNoninteractiveTabindex: A region is not interactive, and this one is deliberately in the tab order: it is the column's one focus stop, and the keyboard reaches the document through it.
      tabIndex={0}
    >
      {/* A card's content stays unpositioned, so a framed record's urgency notch (absolute, 8 px
       above the record) takes the card frame as its containing block: it stands over the frame's
       top edge, outside this scroller's clip. A document's section bar needs this box positioned. */}
      <div className={inCard && sectionBar === undefined ? undefined : "relative"}>
        {sectionBar === undefined ? null : (
          <div
            className={`pointer-events-none absolute left-0 border-l-2 ${quoteAccentBorder}`}
            data-testid="pane-section-bar"
            style={{ height: `${sectionBar.height}px`, top: `${sectionBar.top}px` }}
          />
        )}
        <div
          className={inCard ? undefined : sectionBar === undefined ? "xl:pl-3" : "pl-3"}
          data-inbox-pane-content=""
          ref={content}
        >
          {children}
        </div>
      </div>
    </section>
  );
}

export function PaneCardColumn({
  children,
  pane,
}: {
  children: ReactNode;
  pane: PaneScroll;
}): ReactNode {
  const [slot, setSlot] = useState<HTMLDivElement | null>(null);
  return (
    <>
      <PaneScroller inCard pane={pane}>
        {slot === null ? null : (
          <PaneScrollContext value={null}>
            <HeldFootSlot value={slot}>{children}</HeldFootSlot>
            {pane.after}
          </PaneScrollContext>
        )}
      </PaneScroller>
      <div className={`shrink-0 ${CARD_FOOT_CORNERS}`} data-held-foot-slot="" ref={setSlot} />
    </>
  );
}
