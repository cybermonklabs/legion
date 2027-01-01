import {
  Icon,
  Menu,
  MenuPopup,
  MenuRadioGroup,
  MenuRadioItem,
  MenuTrigger,
} from "@legion/design/ui";
import {
  type ReactNode,
  type RefObject,
  useCallback,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { flushSync } from "react-dom";

import { usePanelNesting } from "./panel-nesting";
import { OFF_THE_ROW, type TabDefinition, Tabs, TabWords } from "./Tabs";

const MENU_BUTTON = "[data-tabs-menu]";
const FEWEST_IN_A_ROW = 2;
// On the narrowest window and in large letters the words of the one control break before the page
// grows wider than the window.
const ALONE = "h-auto! min-w-0 max-w-full shrink! text-left whitespace-normal! wrap-anywhere";

/**
 * One line of tabs that never wraps: the tabs that do not fit move, from its end, into the menu
 * after the last one. With `asMenu`, and where not even the first two fit, the menu holds them all.
 * A tab in the menu stays drawn off the row, where it still names its panel and is measured.
 */
export function FittingTabs<Id extends string>({
  activeTab,
  ariaLabel,
  asMenu,
  children,
  compact,
  idPrefix,
  inMenu,
  onBeforeTabChange,
  onSelect,
  subject,
  tabs,
}: {
  readonly activeTab: Id;
  readonly ariaLabel: string;
  readonly asMenu: boolean;
  /** A control at the end of the line. Only `asMenu` leaves room for one, unless the control carries
   *  {@link TABS_END_ATTRIBUTE}: the tabs then fit in the room it leaves. */
  readonly children?: ReactNode;
  readonly compact?: boolean;
  readonly idPrefix: string;
  /** The tabs the menu holds at every width. They stand last in `tabs`. */
  readonly inMenu: ReadonlySet<Id>;
  readonly onBeforeTabChange?: (current: Id) => void;
  readonly onSelect: (tab: Id) => void;
  readonly subject?: string;
  readonly tabs: readonly TabDefinition<Id>[];
}): ReactNode {
  const row = useRef<HTMLDivElement>(null);
  const fits = useTabsThatFit(row, { activeTab, inMenu, tabs });
  const inRow = asMenu || fits < FEWEST_IN_A_ROW ? 0 : fits;
  const under = tabs.slice(inRow);
  const offRow = new Set(under.map((tab) => tab.id));
  useFocusStaysOnTheRow(row);
  return (
    <Tabs
      activeTab={activeTab}
      ariaLabel={ariaLabel}
      compact={compact}
      idPrefix={idPrefix}
      offRow={offRow}
      onBeforeTabChange={onBeforeTabChange}
      onSelect={onSelect}
      rowRef={row}
      subject={subject}
      tabs={tabs}
    >
      <TabsMenu
        active={under.find((tab) => tab.id === activeTab)}
        alone={inRow === 0}
        ariaLabel={ariaLabel}
        onSelect={(tab) => {
          onBeforeTabChange?.(activeTab);
          onSelect(tab);
        }}
        tabs={under}
      />
      {children}
    </Tabs>
  );
}

function TabsMenu<Id extends string>({
  active,
  alone,
  ariaLabel,
  onSelect,
  tabs,
}: {
  readonly active: TabDefinition<Id> | undefined;
  readonly alone: boolean;
  readonly ariaLabel: string;
  readonly onSelect: (tab: Id) => void;
  readonly tabs: readonly TabDefinition<Id>[];
}): ReactNode {
  const [open, setOpen] = useState(false);
  const [popup, setPopup] = useState<HTMLDivElement | null>(null);
  const button = useRef<HTMLButtonElement>(null);
  usePanelNesting(popup, button, () => setOpen(false));
  const empty = tabs.length === 0;
  const line = alone
    ? "min-w-0 py-1"
    : `-mb-px border-b-2 ${active ? "border-focus" : "border-transparent"}`;
  return (
    <div
      className={`flex ${alone ? "" : "shrink-0"} ${line} ${empty ? OFF_THE_ROW : ""}`}
      inert={empty}
    >
      <span
        aria-hidden="true"
        className={`text-sm font-medium ${OFF_THE_ROW}`}
        data-tabs-menu-more=""
      >
        More
      </span>
      <Menu onOpenChange={setOpen} open={open}>
        <MenuTrigger
          className={alone ? ALONE : undefined}
          data-tabs-menu=""
          ref={button}
          variant={alone ? "secondary" : "ghost"}
        >
          <span className={active === undefined ? "" : "font-semibold"} data-tabs-menu-words="">
            {active === undefined ? "More" : <TabWords tab={active} />}
          </span>
          <Icon name="chevron-down" />
        </MenuTrigger>
        <MenuPopup align={alone ? "start" : "end"} aria-label={ariaLabel} ref={setPopup}>
          <MenuRadioGroup
            onValueChange={(tab: Id) => {
              if (tab !== active?.id) onSelect(tab);
            }}
            value={active?.id ?? ""}
          >
            {tabs.map((tab) => (
              <MenuRadioItem closeOnClick key={tab.id} label={tab.label} value={tab.id}>
                <span>
                  <TabWords tab={tab} />
                </span>
              </MenuRadioItem>
            ))}
          </MenuRadioGroup>
        </MenuPopup>
      </Menu>
    </div>
  );
}

function useTabsThatFit<Id extends string>(
  row: RefObject<HTMLDivElement | null>,
  {
    activeTab,
    inMenu,
    tabs,
  }: {
    readonly activeTab: Id;
    readonly inMenu: ReadonlySet<Id>;
    readonly tabs: readonly TabDefinition<Id>[];
  }
): number {
  const candidates = tabs.length - inMenu.size;
  const [fits, setFits] = useState(candidates);
  const measure = useCallback(() => {
    if (row.current === null) return;
    const activeAt = tabs.findIndex((tab) => tab.id === activeTab);
    setFits(tabsThatFit(widthsIn(row.current, activeAt), candidates, activeAt, inMenu.size > 0));
  }, [activeTab, candidates, inMenu, row, tabs]);
  useLayoutEffect(() => {
    measure();
    const box = row.current;
    if (box === null || typeof ResizeObserver === "undefined") return;
    // Drawn at once, so that no frame shows a row too wide for its place.
    const sizes = new ResizeObserver(() => flushSync(measure));
    for (const element of [
      box,
      ...tabsIn(box),
      ...box.querySelectorAll(MENU_BUTTON),
      ...box.querySelectorAll(TABS_END),
    ]) {
      sizes.observe(element);
    }
    return () => sizes.disconnect();
  }, [measure, row]);
  return Math.min(fits, candidates);
}

interface Widths {
  readonly gap: number;
  /** The menu's button when it reads More, and when it reads the active tab's name. */
  readonly more: number;
  readonly named: number;
  readonly room: number;
  readonly tabs: readonly number[];
}

function tabsIn(row: HTMLElement): HTMLElement[] {
  return [...row.querySelectorAll<HTMLElement>('[role="tab"]')];
}

/** The mark of a control at the end of a row of tabs that the tabs leave room for. */
export const TABS_END_ATTRIBUTE = "data-tabs-end";

const TABS_END = `[${TABS_END_ATTRIBUTE}]`;

function endWidth(row: HTMLElement, widthOf: (element: Element | null) => number): number {
  const end = row.querySelector(TABS_END);
  if (end === null) return 0;
  return widthOf(end) + (Number.parseFloat(getComputedStyle(row).columnGap) || 0);
}

function widthsIn(row: HTMLElement, activeAt: number): Widths {
  const widthOf = (element: Element | null | undefined) =>
    element?.getBoundingClientRect().width ?? 0;
  const tabs = tabsIn(row);
  const list = tabs[0]?.parentElement;
  const button = row.querySelector(MENU_BUTTON);
  const bare = widthOf(button) - widthOf(button?.querySelector("[data-tabs-menu-words]"));
  return {
    gap: list == null ? 0 : Number.parseFloat(getComputedStyle(list).columnGap) || 0,
    more: bare + widthOf(row.querySelector("[data-tabs-menu-more]")),
    named: bare + widthOf(tabs[activeAt]),
    room: widthOf(row) - endWidth(row, widthOf),
    tabs: tabs.map(widthOf),
  };
}

function tabsThatFit(
  { gap, more, named, room, tabs }: Widths,
  candidates: number,
  activeAt: number,
  menuStands: boolean
): number {
  const beside = (end: number) => {
    let left = room - end;
    let count = 0;
    for (const width of tabs.slice(0, candidates)) {
      left -= width + gap;
      if (left < 0) break;
      count += 1;
    }
    return count;
  };
  if (!menuStands && beside(-gap) === candidates) return candidates;
  const count = beside(more);
  return activeAt < count ? count : beside(Math.max(more, named));
}

/** A tab that leaves the row with the focus hands it to the menu, and the menu to the row. */
function useFocusStaysOnTheRow(row: RefObject<HTMLDivElement | null>): void {
  useLayoutEffect(() => {
    const held = document.activeElement;
    if (held === null || row.current?.contains(held) !== true) return;
    if (held.closest("[inert]") === null) return;
    const next = held.matches(MENU_BUTTON) ? '[role="tab"]:not([inert])' : MENU_BUTTON;
    row.current.querySelector<HTMLElement>(next)?.focus({ preventScroll: true });
  });
}
