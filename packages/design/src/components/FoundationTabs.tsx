import { Tabs as BaseTabs } from "@base-ui/react/tabs";
import { FOCUS_RING_CLASS, TAB_CLASS, TABS_LIST_CLASS } from "./recipes";

export const Tabs = BaseTabs.Root;
export type TabsProps = BaseTabs.Root.Props;
export type TabListProps = Omit<BaseTabs.List.Props, "className"> & { className?: string };
export type TabProps = Omit<BaseTabs.Tab.Props, "className"> & { className?: string };
export type TabPanelProps = Omit<BaseTabs.Panel.Props, "className"> & { className?: string };

/** A roving tab row followed by its labelled panels; arrow focus activates each tab. */
export function TabList({ className, activateOnFocus = true, ...props }: TabListProps) {
  return (
    <BaseTabs.List
      {...props}
      activateOnFocus={activateOnFocus}
      className={[TABS_LIST_CLASS, className].filter(Boolean).join(" ")}
    />
  );
}

export function Tab({ className, ...props }: TabProps) {
  return <BaseTabs.Tab {...props} className={[TAB_CLASS, className].filter(Boolean).join(" ")} />;
}

export function TabPanel({ className, ...props }: TabPanelProps) {
  return (
    <BaseTabs.Panel
      {...props}
      className={[FOCUS_RING_CLASS, className].filter(Boolean).join(" ")}
    />
  );
}
