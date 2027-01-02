import { Chip, CONTROL_GAP, ToolbarButton, XL_CLEARANCE_FOR_32 } from "@legion/design/ui";
import {
  createContext,
  type FocusEvent,
  type KeyboardEvent,
  type ReactNode,
  type RefObject,
  useContext,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { focusOnDocument } from "../../features/shell/roving";
import { observeStrip } from "../../hooks/observe-strip";
import { useLeavingWatch } from "../../hooks/useFocusHandOff";
import { borderDefault, borderTransparent } from "../../theme/shell-classes";
import { BarAction, type BarActionProps } from "../BarAction";
import type { ColumnsMenu, ColumnsMenuProps } from "../ColumnsMenu";
import {
  type ControlRowScope,
  DISPLAY_IN_MORE,
  keepHandBack,
  useControlRowKeys,
} from "../control-keys";
import { CONTROL, type ControlSize, controlIn, controlSidePadding } from "../control-names";
import {
  DisplayMenu,
  type DisplayMenuProps,
  displayFieldGroups,
  LoadedFieldMenu,
} from "../DisplayMenu";
import type { FieldGroup, MenuField } from "../field-menu";
import { type FilterChip, filterChips } from "../filter-chips";
import { ARM_ON_PRESS, focusNoScroll, landWhole, useFocusPlace } from "../focus-place";
import { MoreMenu } from "../MoreMenu";
import { useNarrowBar } from "../narrow-bar";
import { PanelPopover } from "../PanelPopover";
import { PANEL_FRAME, PanelTrigger } from "../PanelTrigger";
import { SEARCH_HINT_ROOM, SearchBox, type SearchBoxProps } from "../SearchBox";
import { SegmentedControl, type SegmentedControlProps } from "../SegmentedControl";
import { ViewPanel, type ViewPanelOptions } from "../ViewPanel";
import { useWrapWhenFull } from "./wrap-when-full";

const MORE_PANEL_CLASS = `${PANEL_FRAME} items-start gap-2 p-2 ${XL_CLEARANCE_FOR_32}`;

export type FilterTriggerProps = Omit<ViewPanelOptions, "label"> & { readonly count?: number };

export interface FilterFields {
  readonly actionName?: string;
  readonly count: number;
  readonly fields: () => readonly MenuField[];
  readonly focusOnOpen?: boolean;
  readonly onOpenChange: (open: boolean) => void;
  readonly open: boolean;
  readonly switch?: SegmentedControlProps;
}

const FIELDS_SHEET_CLASS = "flex w-[294px] flex-col";

const FILTER_WORD = "Filter";

const OPTIONS_PANEL_CLASS = `${PANEL_FRAME} items-start gap-3 p-3`;

const STACK = `flex flex-col items-start ${CONTROL_GAP}`;

const SLACK_PX = 0.5;

const CHIPS_ROOM = "min-w-24 flex-1";

function Slot({
  children,
  pressRoom = false,
  stacked = false,
}: {
  children: ReactNode;
  pressRoom?: boolean;
  stacked?: boolean;
}): ReactNode {
  if (children === undefined || children === null) return null;
  return (
    <div
      className={`shrink-0 ${stacked ? STACK : `flex flex-nowrap items-center gap-2 ${pressRoom ? "any-pointer-coarse:min-h-11" : ""}`}`}
      data-row-slot=""
    >
      {children}
    </div>
  );
}

interface LineLayout {
  readonly byReader: boolean;
  readonly room: number;
  readonly gap: number;
  readonly more: number;
  readonly widths: ReadonlyMap<string, number>;
}

type LineReading = Omit<LineLayout, "byReader" | "more"> & { readonly more: number | undefined };

function chipRoom(box: HTMLElement, row: HTMLElement): number {
  const gap = Number.parseFloat(getComputedStyle(row).columnGap) || 0;
  const items = Array.from(row.children).filter((item) => item.getClientRects().length > 0);
  let room = row.clientWidth - gap * Math.max(0, items.length - 1);
  for (const item of items) {
    if (item === box) continue;
    if (item.hasAttribute("data-row-search")) {
      const widths = Array.from(
        item.querySelectorAll("[data-row-search-floor]"),
        (floor) => floor.getBoundingClientRect().width
      );
      room -= Math.ceil(Math.max(0, ...widths)) + 2;
    } else {
      room -= item.getBoundingClientRect().width;
    }
  }
  return Math.max(0, room);
}

function readLine(
  box: HTMLElement,
  more: HTMLElement | null,
  drawn: readonly string[],
  searchGivesWay: boolean
): LineReading | null {
  const width = box.getBoundingClientRect().width;
  const strip = box.firstElementChild;
  const row = box.parentElement;
  if (!(strip instanceof HTMLElement)) return null;
  if (width === 0 && (row === null || row.getBoundingClientRect().width === 0)) return null;
  const room = searchGivesWay && row !== null ? chipRoom(box, row) : width;
  const gap = Number.parseFloat(getComputedStyle(strip).columnGap) || 0;
  const moreWidth = more?.getBoundingClientRect().width;
  strip.style.flex = "none";
  strip.style.width = "max-content";
  const widths = new Map<string, number>();
  for (const [index, key] of drawn.entries()) {
    const chip = strip.children[index];
    if (chip !== undefined) widths.set(key, chip.getBoundingClientRect().width);
  }
  strip.style.flex = "";
  strip.style.width = "";
  return { gap, more: moreWidth, room, widths };
}

function merged(
  before: LineLayout | null,
  reading: LineReading | null,
  keys: readonly string[],
  byReader: boolean
): LineLayout | null {
  if (reading === null) return null;
  const widths = new Map<string, number>();
  for (const key of keys) {
    const width = reading.widths.get(key) ?? before?.widths.get(key);
    if (width !== undefined) widths.set(key, width);
  }
  const more = reading.more ?? before?.more ?? 0;
  const same =
    before !== null &&
    before.room === reading.room &&
    before.gap === reading.gap &&
    before.more === more &&
    before.widths.size === widths.size &&
    [...widths].every(([key, width]) => before.widths.get(key) === width);
  return same ? before : { byReader, gap: reading.gap, more, room: reading.room, widths };
}

function chipsThatFit(keys: readonly string[], line: LineLayout, probe: boolean): number {
  const { gap, more, room, widths } = line;
  let end = -gap;
  for (const key of keys) end += gap + (widths.get(key) ?? Number.POSITIVE_INFINITY);
  if (end <= room + SLACK_PX) return keys.length;
  const limit = room - gap - more;
  let count = 0;
  end = -gap;
  for (const key of keys) {
    const width = widths.get(key);
    if (width === undefined) return probe ? count + 1 : count;
    end += gap + width;
    if (end > limit + SLACK_PX) break;
    count += 1;
  }
  return count;
}

interface HandOff {
  readonly from: Element;
  readonly index: number;
  readonly panelPlace: number | null;
}

const FOCUSABLE = "a[href], button";

function chipHolding(chips: Element, target: EventTarget): { from: Element; index: number } | null {
  if (!(target instanceof Node)) return null;
  const children = Array.from(chips.children);
  const index = children.findIndex((child) => child.contains(target));
  const from = children[index];
  return from === undefined ? null : { from, index };
}

function deleteChip(event: KeyboardEvent<HTMLElement>): void {
  const { currentTarget: chips, key, target } = event;
  if (key !== "Delete" || !(target instanceof HTMLElement)) return;
  const own =
    (target.parentElement === chips && target.matches(FOCUSABLE)) ||
    target.getAttribute("data-control") === CONTROL.chip;
  if (!own) return;
  event.preventDefault();
  target.click();
}

function focusableOf(chip: Element): HTMLElement | null {
  if (chip instanceof HTMLElement && chip.matches(FOCUSABLE)) return chip;
  return chip.querySelector<HTMLElement>(FOCUSABLE);
}

function triggerOf(root: Element): HTMLElement | null {
  return controlIn(root, CONTROL.panelTrigger) ?? controlIn(root, CONTROL.searchBox);
}

function PanelChips({
  chips,
  size,
}: {
  chips: readonly FilterChip[];
  size: ControlSize;
}): ReactNode {
  const list = useRef<HTMLDivElement>(null);
  const noteFocus = useFocusPlace(
    () => list.current,
    () => null
  );
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the focus handler only notes which chip of the list took the focus, for the hand-off when a commit takes that chip away (`useFocusPlace`), and the capture handlers only arm that hand-off at a press inside the list (`armOnPress`), so the list needs no role of its own.
    <div
      className={`flex w-full flex-col items-start gap-2 ${XL_CLEARANCE_FOR_32}`}
      {...ARM_ON_PRESS}
      onFocus={noteFocus}
      ref={list}
    >
      {filterChips(chips, size)}
    </div>
  );
}

function keptInMore(action: BarActionProps): boolean {
  return action.more === true || action.checked !== undefined;
}

function focusLeaves(noted: Element | undefined, event: FocusEvent): boolean {
  if (event.target !== noted) return false;
  return event.relatedTarget !== null || document.activeElement !== event.target;
}

const NO_ACTIONS: readonly BarActionProps[] = [];

export interface PhoneRowOptions {
  readonly "aria-controls"?: string;
  readonly "aria-expanded": boolean;
  readonly "aria-haspopup": "dialog";
  readonly onClick: () => void;
  readonly ref: RefObject<HTMLButtonElement | null>;
}

interface PhoneRowParts {
  readonly main: BarActionProps | undefined;
  readonly options: PhoneRowOptions;
  readonly search: SearchBoxProps | undefined;
  readonly size: ControlSize;
}

const PhoneRowContext = createContext<PhoneRowParts | null>(null);

function usePhoneRow(): PhoneRowParts {
  const parts = useContext(PhoneRowContext);
  if (parts === null) throw new Error("a phone bar part is drawn outside its ControlRow");
  return parts;
}

export function usePhoneRowControls(): {
  readonly hasMain: boolean;
  readonly options: PhoneRowOptions;
} {
  const { main, options } = usePhoneRow();
  return { hasMain: main !== undefined, options };
}

export function PhoneRowMain(): ReactNode {
  const { main, size } = usePhoneRow();
  return main === undefined ? null : <BarAction {...main} filled iconOnly size={size} />;
}

export function PhoneRowSearch(): ReactNode {
  const { search, size } = usePhoneRow();
  return search === undefined ? null : (
    <SearchBox {...search} className="w-full" inBar size={size} />
  );
}

export type PhoneRowPlace = "bar" | "lead";

export interface ControlRowPhone {
  readonly label: string;
}

export interface ControlRowProps<TData = unknown> {
  readonly children?: (place: PhoneRowPlace) => ReactNode;
  readonly actions?: readonly BarActionProps[];
  readonly chips?: readonly FilterChip[];
  readonly className?: string;
  readonly clear?: () => void;
  readonly columns?: ColumnsMenuProps<TData> & { readonly Menu: typeof ColumnsMenu };
  readonly display?: DisplayMenuProps;
  readonly filter?: FilterFields;
  readonly hint?: ViewPanelOptions & { readonly label: string };
  readonly keyScope?: ControlRowScope;
  readonly main?: BarActionProps;
  readonly narrowClearInMore?: boolean;
  readonly narrowDisplayInMore?: boolean;
  readonly phone?: ControlRowPhone;
  /** By touch, each slot of the wide row is as high as the design's press square, so a control's press area stays in its line; the row grows to hold it. */
  readonly pressRoom?: boolean;
  readonly search?: SearchBoxProps;
  readonly searchGivesWay?: boolean;
  readonly size?: ControlSize;
  readonly switch?: SegmentedControlProps;
  readonly trigger?: FilterTriggerProps;
  readonly wrap?: boolean;
}

export function ControlRow<TData = unknown>({
  actions = NO_ACTIONS,
  children,
  chips,
  className,
  clear,
  columns,
  display,
  filter,
  hint,
  keyScope,
  main,
  narrowClearInMore = false,
  narrowDisplayInMore = false,
  phone,
  pressRoom = false,
  search,
  searchGivesWay = false,
  size = "comfortable",
  switch: segments,
  trigger,
  wrap = false,
}: ControlRowProps<TData>): ReactNode {
  const rowRef = useRef<HTMLDivElement>(null);
  useControlRowKeys(keyScope, rowRef);
  const handOff = useLeavingWatch<HandOff>();
  const boxRef = useRef<HTMLDivElement>(null);
  const moreRef = useRef<HTMLButtonElement>(null);
  const panelRef = useRef<HTMLDivElement>(null);
  const [layout, setLayout] = useState<LineLayout | null>(null);
  const [open, setOpen] = useState(false);
  const focused = useRef<{ element: Element; from: "action" | "chips" | "more" } | null>(null);
  const focusedDisplay = useRef<Element | null>(null);
  const layoutBefore = useRef(layout);

  const [narrowWidth, changedByReader, byReader] = useNarrowBar(rowRef);
  const narrowBar =
    narrowWidth || ((chips !== undefined || filter !== undefined) && search === undefined);
  const inPhone = phone !== undefined;
  const narrowControls = !inPhone && narrowBar;
  const wraps = useWrapWhenFull(
    rowRef,
    wrap && !inPhone,
    `${narrowBar} ${filter?.count ?? ""} ${clear === undefined} ${segments?.value ?? ""}`
  );

  const all =
    chips === undefined || inPhone || (narrowBar && trigger !== undefined)
      ? []
      : filterChips(chips, size);
  const keys = all.map((chip) => String(chip.key));
  const shown = narrowBar ? 0 : layout === null ? all.length : chipsThatFit(keys, layout, !open);
  const inLine = all.slice(0, shown);
  const inPanel = all.slice(shown);
  if (open && inPanel.length === 0) setOpen(false);
  const moreName = `${inPanel.length} more ${inPanel.length === 1 ? "filter" : "filters"}`;
  const optionsId = useId();
  const optionsRef = useRef<HTMLButtonElement>(null);
  const lineRef = useRef<HTMLDivElement>(null);
  const [optionsOpen, setOptionsOpen] = useState(false);
  const triggerNow = (): HTMLElement | null => {
    if (phone === undefined) return rowRef.current === null ? null : triggerOf(rowRef.current);
    const line = lineRef.current;
    return (line === null ? null : controlIn(line, CONTROL.panelTrigger)) ?? optionsRef.current;
  };

  const goesInMore = inPhone
    ? (action: BarActionProps) => action.checked !== undefined
    : keptInMore;
  const inMore = narrowControls ? actions : actions.filter(goesInMore);
  const clearInMore = narrowClearInMore && (narrowBar || inPhone);
  const fieldSheet = inPhone && (filter !== undefined || display?.layout === "fields");
  const moreActions =
    clearInMore &&
    clear !== undefined &&
    (trigger !== undefined || (filter !== undefined && !fieldSheet))
      ? [...inMore, { label: "Clear filters", onPress: clear }]
      : inMore;
  const inBar = narrowControls ? NO_ACTIONS : actions.filter((action) => !goesInMore(action));
  const displayInMore = narrowControls && narrowDisplayInMore && display !== undefined;
  const displayNow = useRef(display);
  displayNow.current = display;

  const causedByReader = () =>
    layout === layoutBefore.current ? byReader.current() : layout?.byReader === true;
  const measure = useRef((_byReader: boolean) => {});
  const measuredFor = useRef("");
  useLayoutEffect(() => {
    const drawn = keys.slice(0, shown);
    measure.current = (caused) => {
      const box = boxRef.current;
      if (box === null) return;
      const reading = readLine(box, moreRef.current, drawn, searchGivesWay);
      setLayout((before) => merged(before, reading, keys, caused));
    };
    if (boxRef.current === null) {
      measuredFor.current = "";
      return;
    }
    const drawing = JSON.stringify([inPanel.length, drawn, searchGivesWay ? search?.value : null]);
    if (drawing === measuredFor.current) return;
    measuredFor.current = drawing;
    measure.current(causedByReader());
  });
  useLayoutEffect(() => {
    if (inPhone) return;
    const box = boxRef.current;
    if (box === null) return;
    const read = () => measure.current(byReader.current());
    const stopBox = observeStrip(box, read, { childList: true });
    const row = searchGivesWay ? rowRef.current : null;
    const stopRow = row === null ? undefined : observeStrip(row, read, { childList: true });
    return () => {
      stopBox();
      stopRow?.();
    };
  }, [byReader, inPhone, searchGivesWay]);
  useLayoutEffect(() => {
    const pending = handOff.held();
    if (pending === undefined || pending.from.isConnected) return;
    handOff.take();
    if (!focusOnDocument()) return;
    const root = rowRef.current;
    if (root === null) return;
    const line = Array.from(root.querySelector("[data-chip-strip]")?.children ?? []);
    const panel = Array.from(panelRef.current?.children ?? []);
    const panelPlace = panel.length > 0 ? pending.panelPlace : null;
    const among = panelPlace === null ? [...line, ...panel] : panel;
    const at = panelPlace ?? pending.index;
    const chip = at === -1 ? undefined : among[Math.min(at, among.length - 1)];
    const next = chip === undefined ? triggerNow() : focusableOf(chip);
    if (next !== null) landWhole(next);
  });
  const wasNarrow = useRef(narrowBar);
  const displayWasInMore = useRef(displayInMore);
  const inPlaceOfMore = (row: HTMLElement) => {
    if (controlIn(row, CONTROL.moreMenu) !== null) return null;
    const first = displayWasInMore.current ? controlIn(row, CONTROL.displayMenu) : null;
    if (first !== null && displayNow.current?.open === true) return null;
    return first ?? row.querySelector<HTMLElement>("[data-bar-actions] button") ?? triggerNow();
  };
  useLayoutEffect(() => {
    const refitted = causedByReader();
    layoutBefore.current = layout;
    const changed = narrowBar !== wasNarrow.current;
    wasNarrow.current = narrowBar;
    const held = focused.current;
    if (held === null || held.element.isConnected) return;
    focused.current = null;
    const ofChips = held.from === "chips";
    const ofMore = held.from === "more";
    const byTheReader =
      changed && (narrowBar || ofMore) ? changedByReader.current : ofChips && refitted;
    if (!byTheReader || !focusOnDocument() || rowRef.current === null) return;
    const lastChip = boxRef.current?.firstElementChild?.lastElementChild ?? null;
    const next = ofChips
      ? (moreRef.current ?? (lastChip === null ? triggerNow() : focusableOf(lastChip)))
      : ofMore && !narrowBar
        ? inPlaceOfMore(rowRef.current)
        : controlIn(rowRef.current, CONTROL.moreMenu);
    if (next !== null) focusNoScroll(next);
  });
  useLayoutEffect(() => {
    const moved = displayInMore !== displayWasInMore.current;
    displayWasInMore.current = displayInMore;
    const held = focusedDisplay.current;
    const taken = held !== null && !held.isConnected;
    if (taken) focusedDisplay.current = null;
    const menu = displayNow.current;
    const root = rowRef.current;
    if (!moved || menu === undefined || !menu.open || root === null) return;
    if (displayInMore) menu.onOpenChange(false);
    if (keepHandBack(root) || !displayInMore) return;
    if (!taken || !changedByReader.current || !focusOnDocument()) return;
    const more = controlIn(root, CONTROL.moreMenu);
    if (more !== null) focusNoScroll(more);
  });
  const noteFocus = useFocusPlace((element) => {
    const slot = element.closest("[data-row-slot]");
    if (slot === null) return null;
    return rowRef.current?.contains(slot) === true || lineRef.current?.contains(slot) === true
      ? slot
      : null;
  }, triggerNow);
  const onFocus = (event: FocusEvent<HTMLDivElement>) => {
    noteFocus(event);
    const element = event.target;
    if (boxRef.current?.contains(element) === true) focused.current = { element, from: "chips" };
    else if (element.closest("[data-bar-actions]") !== null) {
      focused.current = { element, from: "action" };
    } else if (focused.current?.element !== element) focused.current = null;
  };
  const onBlur = (event: FocusEvent<HTMLDivElement>) => {
    if (focusLeaves(focused.current?.element, event)) focused.current = null;
    if (focusLeaves(focusedDisplay.current ?? undefined, event)) focusedDisplay.current = null;
  };

  const chipsBox = (
    <div
      className={`flex flex-nowrap items-center gap-2 [&>button]:tabular-nums ${
        narrowBar && inPanel.length > 0
          ? "min-w-0 shrink-0"
          : searchGivesWay
            ? "min-w-0 flex-auto [flex-shrink:0.001]"
            : all.length > 0 && search !== undefined
              ? CHIPS_ROOM
              : "min-w-0 flex-1"
      }`}
      ref={boxRef}
    >
      {}
      {/* biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the handlers only act on a chip of the strip, which is a button or a link of its own: they note which chip a click takes off, and press the focused chip on Delete, so the strip needs no role of its own. */}
      <div
        className="flex min-w-0 flex-nowrap items-center gap-2 [&>*]:shrink-0"
        data-chip-strip=""
        onClickCapture={(event) => {
          const held = chipHolding(event.currentTarget, event.target);
          if (held !== null) {
            handOff.start({ ...held, panelPlace: null }, (into) => held.from.contains(into));
          }
        }}
        onKeyDown={deleteChip}
      >
        {inLine}
      </div>
      {inPanel.length === 0 ? null : (
        <Chip
          aria-expanded={open}
          aria-haspopup="dialog"
          aria-label={moreName}
          data-control={CONTROL.chip}
          label={searchGivesWay ? `+${inPanel.length}` : `+${inPanel.length} more`}
          onClick={() => setOpen((was) => !was)}
          ref={moreRef}
          size={size}
        />
      )}
      <PanelPopover
        anchorRef={moreRef}
        className={MORE_PANEL_CLASS}
        label={moreName}
        onOpenChange={setOpen}
        open={open}
      >
        {}
        {/* biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the handlers only act on a chip of the panel, which is a button or a link of its own: they note which chip a click takes off, and press the focused chip on Delete, so the list needs no role of its own. */}
        <div
          className="contents"
          onClickCapture={(event) => {
            const held = chipHolding(event.currentTarget, event.target);
            if (held === null) return;
            handOff.start(
              { from: held.from, index: shown + held.index, panelPlace: held.index },
              (into) => held.from.contains(into)
            );
          }}
          onKeyDown={deleteChip}
          ref={panelRef}
        >
          {inPanel}
        </div>
      </PanelPopover>
    </div>
  );

  const searchBox =
    search === undefined ? null : <SearchBox {...search} className="w-full" inBar size={size} />;
  const searchFloorClass = `invisible h-0 border-x text-sm whitespace-pre ${searchGivesWay ? "mr-px self-start" : "max-xl:text-base"} ${controlSidePadding[size]} ${search?.hint === undefined ? "" : SEARCH_HINT_ROOM} ${borderTransparent}`;

  const searchSlot =
    inPhone || search === undefined ? null : (
      <div
        className="flex flex-1 basis-64 flex-col"
        data-row-search={searchGivesWay ? "" : undefined}
        data-row-slot=""
      >
        {search.placeholder === undefined ? null : (
          <span
            aria-hidden="true"
            className={searchFloorClass}
            data-row-search-floor={searchGivesWay ? "" : undefined}
          >
            {search.placeholder}
          </span>
        )}
        {searchGivesWay && search.value !== "" ? (
          <div aria-hidden="true" className="absolute size-0 overflow-hidden">
            <span className={`${searchFloorClass} inline-block`} data-row-search-floor="">
              {search.value}
            </span>
          </div>
        ) : null}
        {searchBox}
      </div>
    );

  const clearShown = clear !== undefined && !narrowBar && !clearInMore;
  const clearButton = clearShown ? (
    <ToolbarButton
      glyph={{ text: "×" }}
      glyphOnly
      joined="right"
      label="Clear filters"
      onClick={(event) => {
        const from = event.currentTarget;
        handOff.start({ from, index: -1, panelPlace: null }, (into) => from.contains(into));
        clear();
      }}
      size={size}
      tone={(trigger?.count ?? filter?.count ?? 0) > 0 ? "tint" : "quiet"}
    />
  ) : null;
  const filterLook = {
    kind: "bar",
    look: { icon: narrowControls ? "funnel" : undefined, joined: clearShown },
  } as const;
  const filterGroup = (heading?: string): FieldGroup[] =>
    filter === undefined
      ? []
      : [
          {
            fields: filter.fields(),
            foot: clear === undefined ? undefined : { label: "Clear filters", onPress: clear },
            heading,
            id: "filter",
          },
        ];
  let triggerSlot: ReactNode = null;
  if (trigger !== undefined) {
    const fields = trigger.children;
    triggerSlot = (
      <div className="flex shrink-0 items-stretch" data-row-slot="">
        <PanelTrigger {...trigger} appearance={filterLook} label={FILTER_WORD} size={size}>
          {(close) => (
            <>
              {chips === undefined || chips.length === 0 ? null : (
                <PanelChips chips={chips} size={size} />
              )}
              {fields(close)}
            </>
          )}
        </PanelTrigger>
        {clearButton}
      </div>
    );
  } else if (filter !== undefined && !fieldSheet) {
    triggerSlot = (
      <div className="flex shrink-0 items-stretch" data-row-slot="">
        <PanelTrigger
          actionName={filter.actionName}
          appearance={filterLook}
          count={filter.count}
          fields
          focusOnOpen={filter.focusOnOpen}
          handOffOnPress={false}
          label={FILTER_WORD}
          onOpenChange={filter.onOpenChange}
          open={filter.open}
          openOnArrow
          size={size}
        >
          {() => (
            <LoadedFieldMenu groups={filterGroup()}>
              {filter.switch === undefined ? undefined : (
                <div className="px-2 pb-1">
                  <SegmentedControl {...filter.switch} />
                </div>
              )}
            </LoadedFieldMenu>
          )}
        </PanelTrigger>
        {clearButton}
      </div>
    );
  }

  const end: ReactNode[] = [];
  if (inBar.length > 0) {
    end.push(
      <span className="contents" data-bar-actions="" key="actions">
        {inBar.map((action) => (
          <BarAction {...action} key={action.label} size={size} />
        ))}
      </span>
    );
  }
  if (hint !== undefined) {
    end.push(
      <ViewPanel
        {...hint}
        appearance={{ kind: "bar", look: { icon: "info" } }}
        key="hint"
        size={size}
      />
    );
  }
  if (columns !== undefined) {
    const { Menu, ...menu } = columns;
    end.push(<Menu {...menu} appearance={{ kind: "bar", look: {} }} key="columns" size={size} />);
  }
  if (display !== undefined && !displayInMore && !(fieldSheet && display.layout === "fields")) {
    end.push(
      // biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the focus handler only notes which control of the display menu took the focus, for the hand-off to **More** as the bar narrows, so the box needs no role of its own.
      <span
        className="contents"
        key="display"
        onFocus={(event) => {
          focusedDisplay.current = event.target;
        }}
      >
        <DisplayMenu
          {...display}
          appearance={{ kind: "bar", look: { icon: narrowControls ? "sliders" : undefined } }}
          size={size}
        />
      </span>
    );
  }
  if (moreActions.length > 0 || displayInMore) {
    end.push(
      // biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the focus handler only notes which control of **More** took the focus, for the hand-off to the bar as it gets wider, so the box needs no role of its own.
      <span
        className="contents"
        key="more"
        onFocus={(event) => {
          focused.current = { element: event.target, from: "more" };
        }}
      >
        <MoreMenu actions={moreActions} display={displayInMore ? display : undefined} size={size} />
      </span>
    );
  }
  const mainAction =
    main === undefined ? null : (
      <BarAction {...main} filled iconOnly={inPhone || narrowBar} key="main" size={size} />
    );
  if (mainAction !== null && !inPhone) end.push(mainAction);
  const endControls = end.length === 0 ? null : end;

  const switchSlot =
    segments === undefined ? null : (
      <Slot pressRoom={pressRoom}>
        <SegmentedControl {...segments} narrow={narrowControls} size={size} />
      </Slot>
    );
  const phoneBar = (
    <PhoneRowContext.Provider
      value={{
        main,
        options: {
          "aria-controls": optionsOpen ? optionsId : undefined,
          "aria-expanded": optionsOpen,
          "aria-haspopup": "dialog",
          onClick: () => setOptionsOpen((was) => !was),
          ref: optionsRef,
        },
        search,
        size,
      }}
    >
      {children?.("bar")}
    </PhoneRowContext.Provider>
  );
  const own = inPhone
    ? "flex min-w-0 flex-col -mx-2.5 px-2.5"
    : `flex min-w-0 ${wraps ? "flex-wrap" : "flex-nowrap"} items-center gap-2`;

  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the focus and blur handlers only note which control of a slot holds the focus, for the hand-off when a commit takes that control away (`useFocusPlace`) and for the one to **More** as the bar narrows, and the capture handlers only arm that hand-off at a press inside the bar (`armOnPress`), so the bar needs no role of its own.
    <div
      className={className === undefined ? own : `${own} ${className}`}
      data-control={CONTROL.controlRow}
      data-list-part="controls"
      {...(displayInMore ? { [DISPLAY_IN_MORE]: "" } : undefined)}
      {...ARM_ON_PRESS}
      onBlur={onBlur}
      onFocus={onFocus}
      ref={rowRef}
    >
      {phone === undefined ? (
        <>
          {searchSlot}
          <Slot pressRoom={pressRoom}>{children?.("lead")}</Slot>
          {switchSlot}
          {segments === undefined ? null : (
            <span
              aria-hidden="true"
              className={`h-6 shrink-0 border-l ${borderDefault}`}
              data-bar-divider=""
            />
          )}
          {triggerSlot}
          {chipsBox}
          <Slot pressRoom={pressRoom}>{endControls}</Slot>
        </>
      ) : (
        phoneBar
      )}
      {phone === undefined ? null : (
        <PanelPopover
          align="right"
          anchorRef={optionsRef}
          className={fieldSheet ? FIELDS_SHEET_CLASS : OPTIONS_PANEL_CLASS}
          id={optionsId}
          label={phone.label}
          onOpenChange={setOptionsOpen}
          open={optionsOpen}
        >
          {fieldSheet ? (
            <>
              <LoadedFieldMenu
                groups={[
                  ...filterGroup("Filter"),
                  ...(display?.layout === "fields" ? displayFieldGroups(display) : []),
                ]}
              >
                <div className={`${STACK} px-2 pt-1 pb-2`} ref={lineRef}>
                  {children?.("lead")}
                  {switchSlot}
                </div>
              </LoadedFieldMenu>
              {endControls === null ? null : (
                <div className={`mt-1 border-t px-2 pt-2 pb-1 ${borderDefault}`}>
                  <Slot stacked>{endControls}</Slot>
                </div>
              )}
            </>
          ) : (
            <>
              {children?.("lead")}
              {}
              <div className={STACK} ref={lineRef}>
                {switchSlot}
                {triggerSlot}
                <Slot stacked>{endControls}</Slot>
              </div>
            </>
          )}
        </PanelPopover>
      )}
    </div>
  );
}
