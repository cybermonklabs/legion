import { Tab, TabList, Tabs as TabRoot } from "@legion/design/ui";
import { type ReactNode, type RefObject, useRef } from "react";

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
  onSelect,
  oneLine = false,
  rowRef,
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
  onSelect: (tab: Id) => void;
  oneLine?: boolean;
  rowRef?: RefObject<HTMLDivElement | null>;
  tabs: readonly TabDefinition<Id>[];
}): ReactNode {
  const pointerCapturedScroll = useRef(false);

  return (
    <TabRoot
      className={`${compact ? "mb-0 md:any-pointer-coarse:mb-2" : "mb-3"} flex ${offRow === undefined ? "flex-wrap" : "relative"} items-end gap-1 border-b border-border [overflow-anchor:none] md:any-pointer-coarse:gap-y-4`}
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
            onClick={(event) => {
              if (!pointerCapturedScroll.current || event.detail === 0) {
                onBeforeTabChange?.(activeTab);
              }
              pointerCapturedScroll.current = false;
              onSelect(tab.id);
            }}
            onPointerDown={() => {
              onBeforeTabChange?.(activeTab);
              pointerCapturedScroll.current = true;
            }}
            value={tab.id}
          >
            <TabWords tab={tab} />
          </Tab>
        ))}
      </TabList>
      {children}
    </TabRoot>
  );
}

export function TabWords({ tab }: { tab: TabDefinition<string> }): ReactNode {
  return (
    <>
      {tab.label}
      {tab.count === undefined ? null : (
        <>
          {" "}
          <Pill>{tab.count}</Pill>
        </>
      )}
    </>
  );
}
