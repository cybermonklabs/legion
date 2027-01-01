import { Tab, TabList, Tabs as TabRoot } from "@legion/design/ui";
import { type ReactNode, useRef } from "react";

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
  onOpenTabPress,
  onSelect,
  oneLine = false,
  tabs,
}: {
  activeTab: Id;
  ariaLabel: string;
  children?: ReactNode;
  compact?: boolean;
  idPrefix: string;
  onBeforeTabChange?: (current: Id) => void;
  onOpenTabPress?: (tab: Id) => void;
  onSelect: (tab: Id) => void;
  oneLine?: boolean;
  tabs: readonly TabDefinition<Id>[];
}): ReactNode {
  const pointerCapturedScroll = useRef(false);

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
            {tab.label}
            {tab.count === undefined ? null : (
              <>
                {" "}
                <Pill>{tab.count}</Pill>
              </>
            )}
          </Tab>
        ))}
      </TabList>
      {children}
    </TabRoot>
  );
}
