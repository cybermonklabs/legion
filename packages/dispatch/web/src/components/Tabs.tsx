import { Tab, TabList, Tabs as TabRoot } from "@legion/design/ui";
import { type ReactNode, useRef } from "react";

import { Pill } from "./Pill";

export interface TabDefinition<Id extends string> {
  id: Id;
  label: string;
  count?: number;
  countRoom?: boolean;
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
  line = true,
  onBeforeTabChange,
  onSelect,
  tabs,
}: {
  activeTab: Id;
  ariaLabel: string;
  children?: ReactNode;
  compact?: boolean;
  idPrefix: string;
  line?: boolean;
  onBeforeTabChange?: (current: Id) => void;
  onSelect: (tab: Id) => void;
  tabs: readonly TabDefinition<Id>[];
}): ReactNode {
  const pointerCapturedScroll = useRef(false);

  return (
    <TabRoot
      className={`${compact ? "mb-0" : "mb-3"} flex flex-wrap items-end gap-1 ${line ? "border-b border-border" : ""} [overflow-anchor:none] md:any-pointer-coarse:gap-y-4`}
      value={activeTab}
    >
      <TabList aria-label={ariaLabel} lineBelow={false}>
        {tabs.map((tab) => (
          <Tab
            aria-controls={`${idPrefix}-${tab.id}-panel`}
            aria-label={tab.count === undefined ? undefined : `${tab.label} ${tab.count}`}
            id={tabButtonId(idPrefix, tab.id)}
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
            {tab.label}
            {tab.count === undefined && tab.countRoom !== true ? null : (
              <>
                {" "}
                <span
                  className={
                    tab.countRoom === true
                      ? "inline-flex min-w-[calc(2ch+1rem)] text-xs font-medium"
                      : "contents"
                  }
                >
                  {tab.count === undefined ? null : <Pill>{tab.count}</Pill>}
                </span>
              </>
            )}
          </Tab>
        ))}
      </TabList>
      {children}
    </TabRoot>
  );
}
