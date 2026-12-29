import { Tabs as BaseTabs } from "@base-ui/react/tabs";
import { CONTROL_FACE, CONTROL_TARGET } from "./control-size";
import { usePaletteMark } from "./PaletteScope";

export const Tabs = BaseTabs.Root;
export type TabsProps = BaseTabs.Root.Props;
export type TabListProps = Omit<BaseTabs.List.Props, "className"> & { className?: string };
export type TabProps = Omit<BaseTabs.Tab.Props, "className"> & { className?: string };
export type TabPanelProps = Omit<BaseTabs.Panel.Props, "className"> & { className?: string };

export function TabList({ className, activateOnFocus = true, ...props }: TabListProps) {
  return (
    <BaseTabs.List
      {...props}
      {...usePaletteMark()}
      activateOnFocus={activateOnFocus}
      className={`flex min-w-0 flex-wrap items-center gap-2 border-b border-border md:any-pointer-coarse:gap-4 ${className ?? ""}`}
    />
  );
}

export function Tab({ className, ...props }: TabProps) {
  return (
    <BaseTabs.Tab
      {...props}
      {...usePaletteMark()}
      data-design-focus=""
      className={`${CONTROL_FACE} ${CONTROL_TARGET} inline-flex shrink-0 items-center justify-center gap-2 whitespace-nowrap border-b-2 border-transparent px-2 text-sm text-text-muted hover:bg-surface-hover aria-selected:border-accent aria-selected:text-text aria-selected:font-semibold ${className ?? ""}`}
    />
  );
}

export function TabPanel({ className, ...props }: TabPanelProps) {
  return (
    <BaseTabs.Panel
      {...props}
      {...usePaletteMark()}
      data-design-focus=""
      className={`text-sm text-text ${className ?? ""}`}
    />
  );
}
