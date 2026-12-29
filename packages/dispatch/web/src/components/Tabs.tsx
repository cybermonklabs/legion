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

  const selectTab = (value: unknown) => {
    const tab = tabs.find((candidate) => candidate.id === value);
    if (tab === undefined) {
      return;
    }
    if (!pointerCapturedScroll.current) {
      onBeforeTabChange?.(activeTab);
    }
    pointerCapturedScroll.current = false;
    onSelect(tab.id);
  };

  return (
    <TabRoot
      className={`${compact ? "mb-0" : "mb-3"} flex flex-wrap items-stretch`}
      onValueChange={selectTab}
      value={activeTab}
    >
      <TabList aria-label={ariaLabel} className="grow">
        {tabs.map((tab) => (
          <Tab
            aria-controls={`${idPrefix}-${tab.id}-panel`}
            aria-label={tab.count === undefined ? undefined : `${tab.label} ${tab.count}`}
            id={tabButtonId(idPrefix, tab.id)}
            key={tab.id}
            onPointerDown={() => {
              if (tab.id === activeTab) {
                return;
              }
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
      {trailing === undefined || trailing === null ? null : (
        <div className="flex grow items-center border-b border-border">{trailing}</div>
      )}
    </TabRoot>
  );
}
