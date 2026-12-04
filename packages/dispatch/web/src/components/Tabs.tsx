import { type KeyboardEvent, type ReactNode, useRef } from "react";

import { activeTabIndicatorBorder, activeTabIndicatorText } from "../theme/classes";
import { borderDefault, textSecondaryOnCanvas } from "../theme/shell-classes";
import { Pill } from "./Pill";

export interface TabDefinition<Id extends string> {
  id: Id;
  label: string;
  /** Shown as a small pill after the label; the tab's accessible name is `<label> <count>`. */
  count?: number;
}

/** The DOM id of the tablist button for `id` under `idPrefix`. A keyboard binding that
 *  activates a tab finds its button by this, so the format has one owner. */
export function tabButtonId(idPrefix: string, id: string): string {
  return `${idPrefix}-${id}-tab`;
}

/**
 * A tablist and, after it, `trailing` (a toolbar of the selected tab's). Its groups, in this
 * order: the tabs, and `trailing`. A tablist narrower than its tabs - the issue's ten tabs on a
 * phone, or beside the comment margin - wraps onto a further line rather than scrolling, so every
 * tab is in view at every width; `trailing` moves to the next line whole when it does not fit
 * beside the tabs. With `oneRow` the bar keeps one row and scrolls inside itself instead: the
 * issue page's eleven tabs wrapped onto two rows at 1440 px, which parted the selected tab's
 * underline from the row the reader reads (`issue-481-today-1440x900.png`; the design's Part 5,
 * 21.2 rules 1 and 8). The tabs take the keyboard as one roving stop: the arrow keys, Home and
 * End select and focus a tab, and the browser brings a focused tab into view.
 */
export function Tabs<Id extends string>({
  activeTab,
  ariaLabel,
  compact = false,
  idPrefix,
  onBeforeTabChange,
  oneRow = false,
  onSelect,
  tabs,
  trailing,
}: {
  activeTab: Id;
  ariaLabel: string;
  compact?: boolean;
  idPrefix: string;
  onBeforeTabChange?: (current: Id) => void;
  /** Whether the bar keeps one row and scrolls inside itself rather than wrapping. */
  oneRow?: boolean;
  onSelect: (tab: Id) => void;
  trailing?: ReactNode;
  tabs: readonly TabDefinition<Id>[];
}): ReactNode {
  const tabRefs = useRef<Partial<Record<Id, HTMLButtonElement | null>>>({});
  const pointerCapturedScroll = useRef(false);

  const selectTab = (tab: Id) => {
    if (!pointerCapturedScroll.current) {
      onBeforeTabChange?.(activeTab);
    }
    pointerCapturedScroll.current = false;
    onSelect(tab);
  };
  const onTabKeyDown = (event: KeyboardEvent<HTMLButtonElement>, current: Id) => {
    const index = tabs.findIndex((tab) => tab.id === current);
    let nextIndex: number | undefined;
    if (event.key === "ArrowRight") {
      nextIndex = (index + 1) % tabs.length;
    } else if (event.key === "ArrowLeft") {
      nextIndex = (index - 1 + tabs.length) % tabs.length;
    } else if (event.key === "Home") {
      nextIndex = 0;
    } else if (event.key === "End") {
      nextIndex = tabs.length - 1;
    }
    if (nextIndex === undefined) {
      return;
    }
    event.preventDefault();
    const next = tabs[nextIndex];
    if (next === undefined) {
      return;
    }
    selectTab(next.id);
    tabRefs.current[next.id]?.focus();
  };

  const tabMinHeight = compact ? "min-h-11 md:min-h-9" : "min-h-11";
  const tabPadding = compact ? "px-1.5 md:px-2" : "px-3";
  const tabGap = compact ? "gap-0 md:gap-1" : "gap-1";

  return (
    <div
      className={`${compact ? "mb-0" : "mb-3"} flex items-center gap-1 border-b ${oneRow ? "flex-nowrap" : "flex-wrap"} ${borderDefault}`}
    >
      {/* With `oneRow` the tabs keep their row and the row scrolls sideways in itself, as a
          code block does: the page itself never scrolls sideways (the layout rule), and every
          tab stays one scroll or one arrow key away. */}
      <div
        aria-label={ariaLabel}
        className={`flex min-w-0 ${oneRow ? "flex-nowrap overflow-x-auto" : "flex-wrap"} ${tabGap}`}
        role="tablist"
      >
        {tabs.map((tab) => (
          <button
            aria-controls={`${idPrefix}-${tab.id}-panel`}
            // The name has to contain the visible text, word for word, or a voice user who says
            // what the tab reads cannot press it (WCAG 2.5.3, axe's
            // `label-content-name-mismatch`). The pill's count is part of that text, and
            // parentheses around it are dropped before the two are compared, so the name spells
            // the count plainly.
            aria-label={tab.count === undefined ? undefined : `${tab.label} ${tab.count}`}
            aria-selected={activeTab === tab.id}
            className={
              activeTab === tab.id
                ? `${tabMinHeight} ${tabPadding} inline-flex shrink-0 items-center gap-1.5 border-b-2 py-2 text-sm font-semibold whitespace-nowrap ${activeTabIndicatorBorder} ${activeTabIndicatorText}`
                : `${tabMinHeight} ${tabPadding} inline-flex shrink-0 items-center gap-1.5 py-2 text-sm whitespace-nowrap ${textSecondaryOnCanvas}`
            }
            id={tabButtonId(idPrefix, tab.id)}
            key={tab.id}
            onClick={() => selectTab(tab.id)}
            onKeyDown={(event) => onTabKeyDown(event, tab.id)}
            onPointerDown={() => {
              onBeforeTabChange?.(activeTab);
              pointerCapturedScroll.current = true;
            }}
            ref={(node) => {
              tabRefs.current[tab.id] = node;
            }}
            role="tab"
            tabIndex={activeTab === tab.id ? 0 : -1}
            type="button"
          >
            {tab.label}
            {/* The space is the one between the label and the count: a flex container does not
                render a white-space-only child, so this changes no pixel, and without it the
                label and the count read as one word against the name above. */}
            {tab.count === undefined ? null : (
              <>
                {" "}
                <Pill>{tab.count}</Pill>
              </>
            )}
          </button>
        ))}
      </div>
      {trailing}
    </div>
  );
}
