import {
  type ComponentPropsWithRef,
  createContext,
  type KeyboardEvent,
  useCallback,
  useContext,
  useId,
  useLayoutEffect,
  useState,
} from "react";
import { CONTROL_FACE, CONTROL_TARGET } from "./control-size";
import { usePaletteMark } from "./PaletteScope";

interface TabsState {
  readonly selected: string;
  readonly select: (value: string) => void;
  readonly stop: string;
  readonly setStop: (value: string) => void;
  readonly leaveStop: (value: string) => void;
  readonly tabId: string | undefined;
  readonly setTabId: (id: string | undefined) => void;
  readonly panelId: string | undefined;
  readonly setPanelId: (id: string | undefined) => void;
}

const TabsContext = createContext<TabsState | null>(null);

function useTabs(): TabsState {
  const tabs = useContext(TabsContext);
  if (tabs === null) throw new Error("a tab, its list and its panel stand inside Tabs");
  return tabs;
}

function useShownId(id: string, shown: boolean, setId: (id: string | undefined) => void) {
  useLayoutEffect(() => {
    if (!shown) return;
    setId(id);
    return () => setId(undefined);
  }, [id, setId, shown]);
}

export type TabsProps<Value extends string = string> = Omit<
  ComponentPropsWithRef<"div">,
  "defaultValue"
> & {
  readonly onValueChange?: (value: Value) => void;
} & (
    | { readonly value: Value; readonly defaultValue?: never }
    | { readonly value?: never; readonly defaultValue: Value }
  );

export function Tabs<Value extends string>({
  defaultValue,
  onValueChange,
  value,
  ...props
}: TabsProps<Value>) {
  const [chosen, setChosen] = useState<string>(defaultValue ?? "");
  const [tabId, setTabId] = useState<string>();
  const [panelId, setPanelId] = useState<string>();
  const selected = value ?? chosen;
  const [last, setLast] = useState({ selected, stop: selected });
  const stop = last.selected === selected ? last.stop : selected;
  const setStop = (next: string) => setLast({ selected, stop: next });
  const leaveStop = useCallback((gone: string) => {
    setLast((now) => (now.stop === gone ? { ...now, stop: now.selected } : now));
  }, []);
  const select = (next: string) => {
    setChosen(next);
    onValueChange?.(next as Value);
  };
  return (
    <TabsContext
      value={{ selected, select, stop, setStop, leaveStop, tabId, setTabId, panelId, setPanelId }}
    >
      <div {...props} />
    </TabsContext>
  );
}

function moveFocus(event: KeyboardEvent<HTMLElement>) {
  if (event.defaultPrevented || event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) {
    return;
  }
  const tabs = [...event.currentTarget.querySelectorAll<HTMLElement>('[role="tab"]')];
  const current = tabs.indexOf(event.target as HTMLElement);
  if (current === -1) return;
  let next: number;
  if (event.key === "ArrowRight") next = (current + 1) % tabs.length;
  else if (event.key === "ArrowLeft") next = current - 1;
  else if (event.key === "Home") next = 0;
  else if (event.key === "End") next = -1;
  else return;
  event.preventDefault();
  tabs.at(next)?.focus();
}

export type TabListProps = ComponentPropsWithRef<"div"> & { readonly lineBelow?: boolean };

export function TabList({ className, lineBelow = true, onKeyDown, ...props }: TabListProps) {
  return (
    <div
      {...props}
      {...usePaletteMark()}
      className={`flex min-w-0 flex-wrap items-center gap-0 ${lineBelow ? "border-b border-border" : ""} md:gap-1 md:any-pointer-coarse:gap-x-2 md:any-pointer-coarse:gap-y-4 ${className ?? ""}`}
      onKeyDown={(event) => {
        onKeyDown?.(event);
        moveFocus(event);
      }}
      role="tablist"
    />
  );
}

export type TabProps = Omit<ComponentPropsWithRef<"button">, "disabled" | "type" | "value"> & {
  readonly value: string;
};

export function Tab({ className, id, onClick, onFocus, onKeyDown, value, ...props }: TabProps) {
  const { leaveStop, panelId, select, selected, setStop, setTabId, stop } = useTabs();
  const ownId = useId();
  const tabId = id ?? ownId;
  const active = value === selected;
  useShownId(tabId, active, setTabId);
  useLayoutEffect(() => () => leaveStop(value), [leaveStop, value]);
  return (
    <button
      aria-controls={active ? panelId : undefined}
      tabIndex={value === stop ? 0 : -1}
      {...props}
      {...usePaletteMark()}
      aria-selected={active}
      className={`${CONTROL_FACE} ${CONTROL_TARGET} inline-flex min-w-11 shrink-0 items-center justify-center gap-2 whitespace-nowrap border-b-2 border-transparent px-2 text-sm text-text-muted aria-selected:border-focus aria-selected:font-semibold aria-selected:text-primary dark:aria-selected:text-accent ${className ?? ""}`}
      data-design-focus=""
      id={tabId}
      onClick={(event) => {
        onClick?.(event);
        const refused = event.currentTarget.getAttribute("aria-disabled") === "true";
        if (!active && !refused && !event.defaultPrevented) select(value);
      }}
      onFocus={(event) => {
        onFocus?.(event);
        setStop(value);
      }}
      onKeyDown={(event) => {
        onKeyDown?.(event);
        if (event.defaultPrevented || event.key !== " ") return;
        event.preventDefault();
        if (!event.repeat) event.currentTarget.click();
      }}
      role="tab"
      type="button"
    />
  );
}

export type TabPanelProps = ComponentPropsWithRef<"div"> & { readonly value: string };

export function TabPanel({ className, id, value, ...props }: TabPanelProps) {
  const { selected, setPanelId, tabId } = useTabs();
  const ownId = useId();
  const panelId = id ?? ownId;
  const shown = value === selected;
  useShownId(panelId, shown, setPanelId);
  if (!shown) return null;
  return (
    <div
      aria-labelledby={tabId}
      {...props}
      {...usePaletteMark()}
      className={`text-sm text-text ${className ?? ""}`}
      data-design-focus=""
      id={panelId}
      role="tabpanel"
      // biome-ignore lint/a11y/noNoninteractiveTabindex: the Tab key reaches a panel that holds no control
      tabIndex={0}
    />
  );
}
