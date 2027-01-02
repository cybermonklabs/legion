import type { ReactNode } from "react";

import { useKeptElement } from "../../components/useKeptElement";
import { quoteAccentBorder } from "../../theme/classes";
import { focusVisibleRing } from "../../theme/shell-classes";
import { HeldFootSlot } from "../ask-body/held-foot";
import { PaneItemHeadHost } from "./pane-item-nav";
import { type PaneScroll, PaneScrollContext } from "./pane-scroll";

const CARD_SCROLLER_CORNERS =
  "rounded-t-[calc(var(--radius-lg)-1px)] [&:has(+[data-held-foot-slot]:empty)]:rounded-b-[calc(var(--radius-lg)-1px)]";
const CARD_FOOT_CORNERS = "[&>*]:rounded-b-[calc(var(--radius-lg)-1px)]";

function PaneScroller({ children, pane }: { children: ReactNode; pane: PaneScroll }): ReactNode {
  const { content, scroller, sectionBar } = pane;
  return (
    <section
      aria-label="Question body"
      className={`min-h-0 flex-1 overflow-y-auto outline-none focus-visible:ring-2 focus-visible:ring-inset ${CARD_SCROLLER_CORNERS} ${focusVisibleRing}`}
      data-inbox-pane-scroller=""
      data-testid="inbox-pane-scroller"
      ref={scroller}
      // biome-ignore lint/a11y/noNoninteractiveTabindex: A region is not interactive, and this one is deliberately in the tab order: it is the column's one focus stop, and the keyboard reaches the document through it.
      tabIndex={0}
    >
      <div className={sectionBar === undefined ? undefined : "relative"}>
        {sectionBar === undefined ? null : (
          <div
            className={`pointer-events-none absolute left-0 border-l-2 ${quoteAccentBorder}`}
            data-testid="pane-section-bar"
            style={{ height: `${sectionBar.height}px`, top: `${sectionBar.top}px` }}
          />
        )}
        <div data-inbox-pane-content="" ref={content}>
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
  const [slot, holdSlot] = useKeptElement<HTMLDivElement>();
  return (
    <>
      <PaneScroller pane={pane}>
        {slot === null ? null : (
          <PaneScrollContext value={null}>
            <PaneItemHeadHost>
              <HeldFootSlot value={slot}>{children}</HeldFootSlot>
            </PaneItemHeadHost>
            {pane.after}
          </PaneScrollContext>
        )}
      </PaneScroller>
      <div className={`shrink-0 ${CARD_FOOT_CORNERS}`} data-held-foot-slot="" ref={holdSlot} />
    </>
  );
}
