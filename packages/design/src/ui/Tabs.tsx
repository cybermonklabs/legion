import { Tabs as BaseTabs } from "@base-ui/react/tabs";
import { CONTROL_FACE, CONTROL_TARGET } from "./control-size";

export const Tabs = BaseTabs.Root;
export type TabsProps = BaseTabs.Root.Props;
export type TabListProps = Omit<BaseTabs.List.Props, "className"> & {
  className?: string;
  lineBelow?: boolean;
};
export type TabProps = Omit<BaseTabs.Tab.Props, "className"> & { className?: string };
export type TabPanelProps = Omit<BaseTabs.Panel.Props, "className"> & { className?: string };

export function TabList({
  className,
  activateOnFocus = false,
  lineBelow = true,
  ...props
}: TabListProps) {
  return (
    <BaseTabs.List
      {...props}
      activateOnFocus={activateOnFocus}
      className={`flex min-w-0 flex-wrap items-center gap-0 ${lineBelow ? "border-b border-border" : ""} md:gap-1 md:any-pointer-coarse:gap-x-2 md:any-pointer-coarse:gap-y-4 ${className ?? ""}`}
    />
  );
}

export function Tab({ className, ...props }: TabProps) {
  return (
    <BaseTabs.Tab
      {...props}
      data-design-focus=""
      className={`${CONTROL_FACE} ${CONTROL_TARGET} inline-flex min-w-11 shrink-0 items-center justify-center gap-2 whitespace-nowrap border-b-2 border-transparent px-2 text-sm text-text-muted aria-selected:border-focus aria-selected:font-semibold aria-selected:text-primary dark:aria-selected:text-accent ${className ?? ""}`}
    />
  );
}

export function TabPanel({ className, ...props }: TabPanelProps) {
  return (
    <BaseTabs.Panel
      {...props}
      data-design-focus=""
      className={`text-sm text-text ${className ?? ""}`}
    />
  );
}
