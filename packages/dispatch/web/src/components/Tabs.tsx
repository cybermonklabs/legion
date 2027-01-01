import { Tab, TabList, type TabProps, Tabs as TabRoot } from "@legion/design/ui";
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

interface TabRowProps<Id extends string> {
  ariaLabel: string;
  compact?: boolean;
  /** What the tabs are of, such as an issue's key: a count that goes keeps its room as long as
   *  the subject stays, and a count shown for one subject keeps no room for another. */
  subject?: string;
  tabProps?: (id: Id) => Omit<TabProps, "value">;
  tabs: readonly TabDefinition<Id>[];
}

export function TabRow<Id extends string>({
  ariaLabel,
  compact = false,
  subject = "",
  tabProps,
  tabs,
}: TabRowProps<Id>): ReactNode {
  const counts = useKeptWords(
    Object.fromEntries(
      tabs.flatMap((tab) => (tab.count === undefined ? [] : [[tab.id, String(tab.count)]]))
    ),
    subject
  );

  return (
    <TabList
      aria-label={ariaLabel}
      className={`${compact ? "md:any-pointer-coarse:mb-2" : "mb-3"} [overflow-anchor:none]`}
    >
      {tabs.map((tab) => (
        <Tab
          aria-label={tab.count === undefined ? undefined : `${tab.label} ${tab.count}`}
          key={tab.id}
          value={tab.id}
          {...tabProps?.(tab.id)}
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
  );
}

export function Tabs<Id extends string>({
  activeTab,
  idPrefix,
  onBeforeTabChange,
  onSelect,
  ...row
}: Omit<TabRowProps<Id>, "tabProps"> & {
  activeTab: Id;
  idPrefix: string;
  onBeforeTabChange?: (current: Id) => void;
  onSelect: (tab: Id) => void;
}): ReactNode {
  const pointerCapturedScroll = useRef(false);
  return (
    <TabRoot onValueChange={onSelect} value={activeTab}>
      <TabRow
        {...row}
        tabProps={(id) => ({
          "aria-controls": `${idPrefix}-${id}-panel`,
          id: tabButtonId(idPrefix, id),
          // A press on the selected tab changes nothing: the design's Tab selects nothing then,
          // and the page is told nothing either. The row is a row of tabs.
          onClick: (event) => {
            const told = pointerCapturedScroll.current && event.detail !== 0;
            pointerCapturedScroll.current = false;
            if (id !== activeTab && !told) onBeforeTabChange?.(activeTab);
          },
          onPointerDown: () => {
            if (id === activeTab) return;
            onBeforeTabChange?.(activeTab);
            pointerCapturedScroll.current = true;
          },
        })}
      />
    </TabRoot>
  );
}
