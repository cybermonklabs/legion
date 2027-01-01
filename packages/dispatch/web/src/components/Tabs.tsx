import { Tab, TabList, Tabs as TabRoot } from "@legion/design/ui";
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

export function Tabs<Id extends string>({
  activeTab,
  ariaLabel,
  children,
  compact = false,
  idPrefix,
  onBeforeTabChange,
  offRow,
  onOpenTabPress,
  onSelect,
  oneLine = false,
  rowRef,
  subject = "",
  tabs,
}: {
  activeTab: Id;
  ariaLabel: string;
  children?: ReactNode;
  compact?: boolean;
  idPrefix: string;
  /** The tabs that `children` offer in the row's place. A row that gets them never wraps. */
  offRow?: ReadonlySet<Id>;
  onBeforeTabChange?: (current: Id) => void;
  onOpenTabPress?: (tab: Id) => void;
  onSelect: (tab: Id) => void;
  oneLine?: boolean;
  rowRef?: RefObject<HTMLDivElement | null>;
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
      className={`${compact ? "mb-0 md:any-pointer-coarse:mb-2" : "mb-3"} flex ${offRow === undefined ? "flex-wrap" : "relative"} items-end gap-1 border-b border-border [overflow-anchor:none] md:any-pointer-coarse:gap-y-4`}
      onValueChange={onSelect}
      ref={rowRef}
      value={activeTab}
    >
      <TabList
        aria-label={ariaLabel}
        className={offRow === undefined ? undefined : "flex-nowrap!"}
        inert={offRow?.size === tabs.length}
        lineBelow={false}
        oneLine={oneLine}
      >
        {tabs.map((tab) => (
          <Tab
            aria-controls={`${idPrefix}-${tab.id}-panel`}
            aria-label={tab.count === undefined ? undefined : `${tab.label} ${tab.count}`}
            className={offRow?.has(tab.id) ? OFF_THE_ROW : undefined}
            id={tabButtonId(idPrefix, tab.id)}
            inert={offRow?.has(tab.id)}
            key={tab.id}
            // A press on the selected tab selects nothing, so the design's Tab tells onSelect
            // nothing; the page hears it through onOpenTabPress and decides what it means.
            onClick={(event) => {
              const told = pointerCapturedScroll.current && event.detail !== 0;
              pointerCapturedScroll.current = false;
              if (tab.id === activeTab) onOpenTabPress?.(tab.id);
              else if (!told) onBeforeTabChange?.(activeTab);
            }}
            onPointerDown={() => {
              if (tab.id === activeTab) return;
              onBeforeTabChange?.(activeTab);
              pointerCapturedScroll.current = true;
            }}
            value={tab.id}
          >
            <TabWords kept={counts[tab.id]} tab={tab} />
          </Tab>
        ))}
      </TabList>
      {children}
    </TabRoot>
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
