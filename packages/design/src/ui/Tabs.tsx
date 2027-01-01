import {
  type ComponentPropsWithRef,
  createContext,
  type KeyboardEvent,
  type RefObject,
  useCallback,
  useContext,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { CONTROL_FACE, CONTROL_TARGET } from "./control-size";
import { usePaletteMark } from "./PaletteScope";

interface ListedTab {
  readonly element: Element;
  readonly value: string;
}

interface TabsState {
  readonly selected: string;
  readonly select: (value: string) => void;
  readonly stop: string;
  readonly setStop: (value: string | undefined) => void;
  readonly tabs: readonly ListedTab[];
  readonly join: (tab: ListedTab) => () => void;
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

function firstOf(tabs: readonly ListedTab[]): string {
  return tabs.reduce((first, tab) =>
    first.element.compareDocumentPosition(tab.element) & Node.DOCUMENT_POSITION_PRECEDING
      ? tab
      : first
  ).value;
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
  const [tabs, setTabs] = useState<readonly ListedTab[]>([]);
  const [focused, setFocused] = useState<string>();
  const [under, setUnder] = useState(selected);
  if (under !== selected) {
    setUnder(selected);
    setFocused(undefined);
  }
  const join = useCallback((tab: ListedTab) => {
    setTabs((now) => [...now, tab]);
    return () => {
      setTabs((now) => now.filter((each) => each !== tab));
      setFocused((now) => (now === tab.value ? undefined : now));
    };
  }, []);
  const listed = tabs.length === 0 || tabs.some((tab) => tab.value === selected);
  const stop = focused ?? (listed ? selected : firstOf(tabs));
  const select = (next: string) => {
    setChosen(next);
    onValueChange?.(next as Value);
  };
  return (
    <TabsContext
      value={{
        selected,
        select,
        stop,
        setStop: setFocused,
        tabs,
        join,
        tabId,
        setTabId,
        panelId,
        setPanelId,
      }}
    >
      <div {...props} />
    </TabsContext>
  );
}

function moveFocus(event: KeyboardEvent<HTMLElement>) {
  if (event.defaultPrevented || event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) {
    return;
  }
  const tabs = [...event.currentTarget.querySelectorAll<HTMLElement>('[role="tab"]:not([inert])')];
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

export type TabListProps = ComponentPropsWithRef<"div"> & {
  readonly lineBelow?: boolean;
  readonly oneLine?: boolean;
};

/** Below md, one line that scrolls sideways. It clips what stands outside it, so on a coarse
 *  pointer each tab is as tall as its 44 px target, and its underline lies on the line below the
 *  row. From md on, the list wraps to a second line when it must, as a list without `oneLine`. */
const ONE_LINE =
  "md:flex-wrap max-md:overflow-x-auto max-md:overflow-y-hidden max-md:overscroll-x-contain max-md:[scrollbar-width:none] max-md:any-pointer-coarse:[&>[role=tab]]:h-11";

/** Keeps the selected tab of a one-line list in sight while the list overflows: when it is
 *  selected, and when a tab joins or the tabs grow (a count, a late font), until the reader
 *  scrolls the row by hand. A list that wraps, or has room for every tab, is left alone. It
 *  returns what shows a focused tab whole, since a browser leaves a tab it can partly see cut. */
function useSelectedInSight(
  list: RefObject<HTMLDivElement | null>,
  oneLine: boolean
): (tab: Element) => void {
  const { selected, tabs } = useTabs();
  const byHand = useRef(false);
  const ours = useRef<number | undefined>(undefined);
  const showWhole = useCallback(
    (tab: Element | null | undefined) => {
      const box = list.current;
      if (box == null || tab == null || box.scrollWidth <= box.clientWidth) return;
      const room = box.getBoundingClientRect();
      const at = tab.getBoundingClientRect();
      const by = at.left < room.left ? at.left - room.left : Math.max(0, at.right - room.right);
      if (by === 0) return;
      box.scrollLeft += by;
      ours.current = box.scrollLeft;
    },
    [list]
  );
  const bringIntoSight = useCallback(
    () => showWhole(list.current?.querySelector('[role="tab"][aria-selected="true"]')),
    [list, showWhole]
  );
  // biome-ignore lint/correctness/useExhaustiveDependencies: the selected tab is the trigger; its button is read from the list
  useLayoutEffect(() => {
    if (!oneLine) return;
    byHand.current = false;
    bringIntoSight();
  }, [bringIntoSight, oneLine, selected]);
  useLayoutEffect(() => {
    const box = list.current;
    if (!oneLine || box == null) return;
    const scrolled = () => {
      if (ours.current === undefined || Math.abs(box.scrollLeft - ours.current) > 1) {
        byHand.current = true;
      }
      ours.current = undefined;
    };
    const grown =
      typeof ResizeObserver === "undefined"
        ? undefined
        : new ResizeObserver(() => {
            if (!byHand.current) bringIntoSight();
          });
    grown?.observe(box);
    for (const { element } of tabs) grown?.observe(element);
    box.addEventListener("scroll", scrolled, { passive: true });
    return () => {
      grown?.disconnect();
      box.removeEventListener("scroll", scrolled);
    };
  }, [bringIntoSight, list, oneLine, tabs]);
  return useCallback(
    (tab: Element) => {
      if (!oneLine) return;
      if (tab.getAttribute("aria-selected") !== "true") byHand.current = true;
      showWhole(tab);
    },
    [oneLine, showWhole]
  );
}

export function TabList({
  className,
  lineBelow = true,
  onBlur,
  onFocus,
  onKeyDown,
  oneLine = false,
  ...props
}: TabListProps) {
  const { setStop } = useTabs();
  const list = useRef<HTMLDivElement>(null);
  const showFocused = useSelectedInSight(list, oneLine);
  return (
    <div
      ref={list}
      {...props}
      {...usePaletteMark()}
      className={`flex min-w-0 items-center gap-0 ${oneLine ? ONE_LINE : "flex-wrap"} ${lineBelow ? "border-b border-border" : ""} md:gap-1 md:any-pointer-coarse:gap-x-2 md:any-pointer-coarse:gap-y-4 ${className ?? ""}`}
      onBlur={(event) => {
        onBlur?.(event);
        if (!event.currentTarget.contains(event.relatedTarget)) setStop(undefined);
      }}
      onFocus={(event) => {
        onFocus?.(event);
        if (event.target.getAttribute("role") === "tab") showFocused(event.target);
      }}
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

/** An `inert` tab names its panel and stands in no list: it is no stop of the arrow keys or Tab. */
export function Tab({
  className,
  id,
  inert,
  onClick,
  onFocus,
  onKeyDown,
  value,
  ...props
}: TabProps) {
  const { join, panelId, select, selected, setStop, setTabId, stop } = useTabs();
  const ownId = useId();
  const tabId = id ?? ownId;
  const active = value === selected;
  useShownId(tabId, active, setTabId);
  useLayoutEffect(() => {
    const element = inert ? null : document.getElementById(tabId);
    return element === null ? undefined : join({ element, value });
  }, [inert, join, tabId, value]);
  return (
    <button
      aria-controls={active ? panelId : undefined}
      tabIndex={value === stop ? 0 : -1}
      {...props}
      {...usePaletteMark()}
      aria-selected={active}
      className={`${CONTROL_FACE} ${CONTROL_TARGET} any-pointer-coarse:before:mt-px inline-flex min-w-11 shrink-0 items-center justify-center gap-2 whitespace-nowrap border-b-2 border-transparent px-2 text-sm text-text-muted aria-selected:border-focus aria-selected:font-semibold aria-selected:text-primary dark:aria-selected:text-accent ${className ?? ""}`}
      data-design-focus=""
      id={tabId}
      inert={inert}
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

export function TabPanel({ className, id, tabIndex = 0, value, ...props }: TabPanelProps) {
  const { selected, setPanelId, tabId } = useTabs();
  const paletteMark = usePaletteMark();
  const ownId = useId();
  const panelId = id ?? ownId;
  const shown = value === selected;
  useShownId(panelId, shown, setPanelId);
  if (!shown) return null;
  return (
    <div
      aria-labelledby={tabId}
      {...props}
      {...paletteMark}
      className={`text-sm text-text ${className ?? ""}`}
      data-design-focus=""
      id={panelId}
      role="tabpanel"
      tabIndex={tabIndex}
    />
  );
}
