import { type ReactNode, useRef } from "react";
import { Tab, TabList, Tabs as TabsRoot } from "./FoundationTabs";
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
 * beside the tabs. The tabs are Base UI's (`FoundationTabs`), one roving stop: the arrow keys,
 * Home and End select and focus a tab. The page draws each tab's panel itself, under the id the
 * tab controls (`<idPrefix>-<id>-panel`).
 * The groups follow `packages/design/AGENTS.md`, "Layout".
 */
export function Tabs<Id extends string>({
  activeTab,
  ariaLabel,
  compact = false,
  idPrefix,
  onBeforeTabChange,
  onSelect,
  tabs,
  trailing,
}: {
  activeTab: Id;
  ariaLabel: string;
  compact?: boolean;
  idPrefix: string;
  onBeforeTabChange?: (current: Id) => void;
  onSelect: (tab: Id) => void;
  trailing?: ReactNode;
  tabs: readonly TabDefinition<Id>[];
}): ReactNode {
  const pointerCapturedScroll = useRef(false);

  const selectTab = (tab: Id) => {
    if (!pointerCapturedScroll.current) {
      onBeforeTabChange?.(activeTab);
    }
    pointerCapturedScroll.current = false;
    onSelect(tab);
  };

  const tabSize = compact
    ? "min-h-[var(--size-touch-target)] pointer-fine:min-h-[var(--size-control-coarse)]"
    : "min-h-[var(--size-touch-target)]";

  return (
    <TabsRoot
      className={`${compact ? "mb-0" : "mb-3"} flex flex-wrap items-center gap-1`}
      onValueChange={(next: Id) => selectTab(next)}
      value={activeTab}
    >
      <TabList aria-label={ariaLabel} className="flex-wrap">
        {tabs.map((tab) => (
          <Tab
            aria-controls={`${idPrefix}-${tab.id}-panel`}
            // The name has to contain the visible text, word for word, or a voice user who says
            // what the tab reads cannot press it (WCAG 2.5.3, axe's
            // `label-content-name-mismatch`). The pill's count is part of that text, and
            // parentheses around it are dropped before the two are compared, so the name spells
            // the count plainly.
            aria-label={tab.count === undefined ? undefined : `${tab.label} ${tab.count}`}
            className={`${tabSize} shrink-0 whitespace-nowrap aria-selected:font-semibold`}
            id={tabButtonId(idPrefix, tab.id)}
            key={tab.id}
            // A press of the tab already chosen selects it again, as the page asks.
            onClick={() => {
              if (tab.id === activeTab) selectTab(tab.id);
            }}
            onPointerDown={() => {
              onBeforeTabChange?.(activeTab);
              pointerCapturedScroll.current = true;
            }}
            value={tab.id}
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
          </Tab>
        ))}
      </TabList>
      {trailing}
    </TabsRoot>
  );
}
