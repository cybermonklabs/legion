import { Tab, TabList, Tabs as TabRoot } from "@legion/design/ui";
import { type ReactNode, useRef } from "react";

import { useKeptWords } from "./kept-room";
import { Pill } from "./Pill";

export interface TabDefinition<Id extends string> {
  id: Id;
  label: string;
  count?: number;
}

export function tabButtonId(idPrefix: string, id: string): string {
  return `${idPrefix}-${id}-tab`;
}

export function Tabs<Id extends string>({
  activeTab,
  ariaLabel,
  children,
  compact = false,
  idPrefix,
  onBeforeTabChange,
  onSelect,
  oneLine = false,
  subject = "",
  tabs,
}: {
  activeTab: Id;
  ariaLabel: string;
  children?: ReactNode;
  compact?: boolean;
  idPrefix: string;
  onBeforeTabChange?: (current: Id) => void;
  onSelect: (tab: Id) => void;
  oneLine?: boolean;
  /** What the tabs are of, such as an issue's key: a count that goes keeps its room as long as
   *  the subject stays, and a count shown for one subject keeps no room for another. */
  subject?: string;
  tabs: readonly TabDefinition<Id>[];
}): ReactNode {
  const pointerCapturedScroll = useRef(false);
  const counts = useKeptWords(
    Object.fromEntries(
      tabs.flatMap((tab) => (tab.count === undefined ? [] : [[tab.id, String(tab.count)]]))
    ),
    subject
  );

  return (
    <TabRoot
      className={`${compact ? "mb-0 md:any-pointer-coarse:mb-2" : "mb-3"} flex flex-wrap items-end gap-1 border-b border-border [overflow-anchor:none] md:any-pointer-coarse:gap-y-4`}
      onValueChange={onSelect}
      value={activeTab}
    >
      <TabList aria-label={ariaLabel} lineBelow={false} oneLine={oneLine}>
        {tabs.map((tab) => (
          <Tab
            aria-controls={`${idPrefix}-${tab.id}-panel`}
            aria-label={tab.count === undefined ? undefined : `${tab.label} ${tab.count}`}
            id={tabButtonId(idPrefix, tab.id)}
            key={tab.id}
            // A press on the selected tab changes nothing: the design's Tab selects nothing then,
            // and the page is told nothing either. The row is a row of tabs.
            onClick={(event) => {
              const told = pointerCapturedScroll.current && event.detail !== 0;
              pointerCapturedScroll.current = false;
              if (tab.id !== activeTab && !told) onBeforeTabChange?.(activeTab);
            }}
            onPointerDown={() => {
              if (tab.id === activeTab) return;
              onBeforeTabChange?.(activeTab);
              pointerCapturedScroll.current = true;
            }}
            value={tab.id}
          >
            {tab.label}
            {tab.count !== undefined ? (
              <>
                {" "}
                <Pill>{tab.count}</Pill>
              </>
            ) : counts[tab.id] === undefined ? null : (
              // A count shown on this visit keeps its room when it goes, so no tab after it moves
              // and the row keeps its lines. Its words are drawn by CSS, so no one reads them.
              <Pill
                aria-hidden="true"
                className="invisible before:content-[attr(data-kept)]"
                data-kept={counts[tab.id]}
              >
                {null}
              </Pill>
            )}
          </Tab>
        ))}
      </TabList>
      {children}
    </TabRoot>
  );
}
