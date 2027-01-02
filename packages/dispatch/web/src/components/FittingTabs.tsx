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

import { borderTransparent } from "../theme/shell-classes";
import { countRoomOf } from "./count-room";
import { useKeptCounts } from "./kept-counts";
import { usePanelNesting } from "./panel-nesting";
import { OFF_THE_ROW, type TabDefinition, Tabs, TabWords } from "./Tabs";
import { MENU_BUTTON } from "./tab-in-reach";

const FEWEST_IN_A_ROW = 2;
const ALONE =
  "h-auto! min-h-9 min-w-0 max-w-full shrink! text-left whitespace-normal! wrap-anywhere md:min-h-7";

export function FittingTabs<Id extends string>({
  activeTab,
  ariaLabel,
  asMenu,
  children,
  compact,
  idPrefix,
  onBeforeTabChange,
  onSelect,
  openOffRow,
  subject,
  tabs,
}: {
  readonly activeTab: Id;
  readonly ariaLabel: string;
  readonly asMenu: boolean;
  readonly children?: ReactNode;
  readonly compact?: boolean;
  readonly idPrefix: string;
  readonly onBeforeTabChange?: (current: Id) => void;
  readonly onSelect: (tab: Id) => void;
  readonly openOffRow?: string | undefined;
  readonly subject?: string;
  readonly tabs: readonly TabDefinition<Id>[];
}): ReactNode {
  const row = useRef<HTMLDivElement>(null);
  const { fits, roomsGivenUp } = useTabsThatFit(row, activeTab, tabs);
  const inRow = asMenu || fits < FEWEST_IN_A_ROW ? 0 : fits;
  const under = tabs.slice(inRow);
  const offRow = new Set(under.map((tab) => tab.id));
  const kept = useKeptCounts(tabs, subject);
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
      roomsGivenUp={roomsGivenUp}
      rowRef={row}
      subject={subject}
      tabs={tabs}
    >
      <TabsMenu
        active={under.find((tab) => tab.id === activeTab)}
        alone={inRow === 0}
        ariaLabel={ariaLabel}
        kept={kept[activeTab]}
        onSelect={(tab) => {
          onBeforeTabChange?.(activeTab);
          onSelect(tab);
        }}
        openOffRow={openOffRow}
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
  kept,
  onSelect,
  openOffRow,
  tabs,
}: {
  readonly active: TabDefinition<Id> | undefined;
  readonly alone: boolean;
  readonly ariaLabel: string;
  readonly kept: string | undefined;
  readonly onSelect: (tab: Id) => void;
  readonly openOffRow: string | undefined;
  readonly tabs: readonly TabDefinition<Id>[];
}): ReactNode {
  const [open, setOpen] = useState(false);
  const [popup, setPopup] = useState<HTMLDivElement | null>(null);
  const button = useRef<HTMLButtonElement>(null);
  usePanelNesting(popup, button, () => setOpen(false));
  const empty = tabs.length === 0;
  const named = alone ? openOffRow : undefined;
  const line = alone
    ? "min-w-0 py-1"
    : `-mb-px border-b-2 ${active ? "border-focus" : borderTransparent}`;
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
          <span
            className={(active ?? named) === undefined ? "" : "font-semibold"}
            data-tabs-menu-words=""
          >
            {active === undefined ? (named ?? "More") : <TabWords kept={kept} tab={active} />}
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
  activeTab: Id,
  tabs: readonly TabDefinition<Id>[]
): { fits: number; roomsGivenUp: boolean } {
  const [fitting, setFitting] = useState({ fits: tabs.length, roomsGivenUp: false });
  const givenUp = useRef(false);
  const measure = useCallback(() => {
    if (row.current === null) return;
    const activeAt = tabs.findIndex((tab) => tab.id === activeTab);
    const widths = widthsIn(row.current, activeAt, givenUp.current);
    const whole = tabsThatFit(widths, activeAt);
    const bare = tabsThatFit({ ...widths, tabs: widths.roomless }, activeAt);
    givenUp.current = bare > whole;
    setFitting({ fits: givenUp.current ? bare : whole, roomsGivenUp: givenUp.current });
  }, [activeTab, row, tabs]);
  useLayoutEffect(() => {
    measure();
    const box = row.current;
    if (box === null || typeof ResizeObserver === "undefined") return;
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
  return { fits: Math.min(fitting.fits, tabs.length), roomsGivenUp: fitting.roomsGivenUp };
}

interface Widths {
  readonly gap: number;
  readonly more: number;
  readonly named: number;
  readonly room: number;
  readonly roomless: readonly number[];
  readonly tabs: readonly number[];
}

function tabsIn(row: HTMLElement): HTMLElement[] {
  return [...row.querySelectorAll<HTMLElement>('[role="tab"]')];
}

export const TABS_END_ATTRIBUTE = "data-tabs-end";

const TABS_END = `[${TABS_END_ATTRIBUTE}]`;

function endWidth(row: HTMLElement, widthOf: (element: Element | null) => number): number {
  const end = row.querySelector(TABS_END);
  if (end === null) return 0;
  return widthOf(end) + (Number.parseFloat(getComputedStyle(row).columnGap) || 0);
}

function widthsIn(row: HTMLElement, activeAt: number, roomsGivenUp: boolean): Widths {
  const widthOf = (element: Element | null | undefined) =>
    element?.getBoundingClientRect().width ?? 0;
  const tabs = tabsIn(row);
  const list = tabs[0]?.parentElement;
  const button = row.querySelector(MENU_BUTTON);
  const bare = widthOf(button) - widthOf(button?.querySelector("[data-tabs-menu-words]"));
  const whole = tabs.map((tab) => widthOf(tab) + (roomsGivenUp ? countRoomOf(tab) : 0));
  return {
    gap: list == null ? 0 : Number.parseFloat(getComputedStyle(list).columnGap) || 0,
    more: bare + widthOf(row.querySelector("[data-tabs-menu-more]")),
    named: bare + widthOf(tabs[activeAt]),
    room: widthOf(row) - endWidth(row, widthOf),
    roomless: whole.map((width, at) => width - countRoomOf(tabs[at] ?? row)),
    tabs: whole,
  };
}

function tabsThatFit({ gap, more, named, room, tabs }: Widths, activeAt: number): number {
  const beside = (end: number) => {
    let left = room - end;
    let count = 0;
    for (const width of tabs) {
      left -= width + gap;
      if (left < 0) break;
      count += 1;
    }
    return count;
  };
  if (beside(-gap) === tabs.length) return tabs.length;
  const count = beside(more);
  return activeAt < count ? count : beside(Math.max(more, named));
}

function useFocusStaysOnTheRow(row: RefObject<HTMLDivElement | null>): void {
  useLayoutEffect(() => {
    const held = document.activeElement;
    if (held === null || row.current?.contains(held) !== true) return;
    if (held.closest("[inert]") === null) return;
    const next = held.matches(MENU_BUTTON) ? '[role="tab"]:not([inert])' : MENU_BUTTON;
    row.current.querySelector<HTMLElement>(next)?.focus({ preventScroll: true });
  });
}
