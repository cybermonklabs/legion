import {
  MD_CLEARANCE_FOR_28,
  Tab,
  TabList,
  type TabProps,
  Tabs as TabRoot,
} from "@legion/design/ui";
import { type ReactNode, type RefObject, useRef } from "react";

import { useKeptWords } from "./kept-room";
import { Pill } from "./Pill";

export interface TabDefinition<Id extends string> {
  id: Id;
  label: string;
  count?: number;
}

/** Out of the row and out of reach, and still as wide as in it, so the row can measure it. */
export const OFF_THE_ROW = "invisible absolute! top-0 left-0";

export function tabButtonId(idPrefix: string, id: string): string {
  return `${idPrefix}-${id}-tab`;
}

interface TabRowProps<Id extends string> {
  ariaLabel: string;
  children?: ReactNode;
  compact?: boolean;
  /** The tabs that `children` offer in the row's place. A row that gets them never wraps. */
  offRow?: ReadonlySet<Id>;
  rowRef?: RefObject<HTMLDivElement | null>;
  /** What the tabs are of, such as an issue's key: a count that goes keeps its room as long as
   *  the subject stays, and a count shown for one subject keeps no room for another. */
  subject?: string;
  tabProps?: (id: Id) => Omit<TabProps, "value">;
  tabs: readonly TabDefinition<Id>[];
}

export function TabRow<Id extends string>({
  ariaLabel,
  children,
  compact = false,
  offRow,
  rowRef,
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

  const margin = compact ? "md:any-pointer-coarse:mb-2" : "mb-3";
  const noneInRow = offRow?.size === tabs.length;
  const list = (
    <TabList
      aria-label={ariaLabel}
      className={offRow === undefined ? `${margin} [overflow-anchor:none]` : "flex-nowrap!"}
      inert={noneInRow}
      lineBelow={offRow === undefined}
    >
      {tabs.map((tab) => (
        <Tab
          aria-label={tab.count === undefined ? undefined : `${tab.label} ${tab.count}`}
          className={offRow?.has(tab.id) ? OFF_THE_ROW : undefined}
          inert={offRow?.has(tab.id)}
          key={tab.id}
          value={tab.id}
          {...tabProps?.(tab.id)}
        >
          <TabWords kept={counts[tab.id]} tab={tab} />
        </Tab>
      ))}
    </TabList>
  );
  if (offRow === undefined) return list;
  return (
    <div
      className={`${margin} relative flex ${noneInRow ? "flex-wrap" : ""} items-end gap-1 border-b border-border [overflow-anchor:none] ${MD_CLEARANCE_FOR_28}`}
      ref={rowRef}
    >
      {list}
      {children}
    </div>
  );
}

/** `kept` is the count that this tab showed last, which keeps its room in the row when it goes. */
export function TabWords({
  kept,
  tab,
}: {
  kept?: string | undefined;
  tab: TabDefinition<string>;
}): ReactNode {
  return (
    <>
      {tab.label}
      {tab.count !== undefined ? (
        <>
          {" "}
          <Pill>{tab.count}</Pill>
        </>
      ) : kept === undefined ? null : (
        // Its words are drawn by CSS, so no one reads them.
        <Pill
          aria-hidden="true"
          className="invisible before:content-[attr(data-kept)]"
          data-kept={kept}
        >
          {null}
        </Pill>
      )}
    </>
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
