import {
  type ComponentType,
  createContext,
  type FocusEvent,
  type KeyboardEvent,
  lazy,
  type ReactNode,
  type RefObject,
  Suspense,
  useContext,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { focusOnDocument } from "../../features/shell/roving";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { observeStrip } from "../../hooks/observe-strip";
import { useLeavingWatch } from "../../hooks/useFocusHandOff";
import { borderDefault, borderTransparent, card } from "../../theme/shell-classes";
import { AnchoredPanel } from "../AnchoredPanel";
import { BarAction, type BarActionProps } from "../BarAction";
import {
  type BarTone,
  badged,
  barButton,
  FUNNEL_GLYPH,
  INFO_GLYPH,
  SLIDERS_GLYPH,
} from "../bar-look";
import { Chip } from "../Chip";
import { ColumnsMenu, type ColumnsMenuProps } from "../ColumnsMenu";
import type { ControlPopupProps } from "../ControlPopup";
import { CONTROL, type ControlSize, controlIn, controlSidePadding } from "../control-names";
import { DisplayMenu, type DisplayMenuProps } from "../DisplayMenu";
import { type FilterChip, filterChips } from "../filter-chips";
import { ARM_ON_PRESS, landWhole, useFocusPlace } from "../focus-place";
import { MoreMenu } from "../MoreMenu";
import { useNarrowBar } from "../narrow-bar";
import { PANEL_FRAME, PanelTrigger, type PanelTriggerProps } from "../PanelTrigger";
import { SEARCH_HINT_ROOM, SearchBox, type SearchBoxProps } from "../SearchBox";
import { SegmentedControl, type SegmentedControlProps } from "../SegmentedControl";
import { ViewPanel, type ViewPanelProps } from "../ViewPanel";

const MORE_PANEL_CLASS = `${PANEL_FRAME} items-start gap-2 p-2 ${card}`;

export type FilterTriggerProps = Omit<ViewPanelProps, "label"> & {
  readonly renderPanel?: ComponentType<ViewPanelProps>;
};

const FILTER_WORD = "Filter";

interface ControlPopoverProps
  extends Pick<
    PanelTriggerProps,
    | "actionName"
    | "align"
    | "appearance"
    | "control"
    | "count"
    | "label"
    | "onOpenChange"
    | "open"
    | "openOnArrow"
    | "panelClassName"
    | "panelLabel"
    | "role"
    | "size"
  > {
  readonly children: ControlPopupProps["children"];
}

const LazyControlPopup = lazy(() =>
  import("../ControlPopup").then(({ ControlPopup }) => ({ default: ControlPopup }))
);

export function ControlPopover({
  actionName,
  align = "left",
  appearance,
  children,
  control = CONTROL.panelTrigger,
  count,
  label,
  onOpenChange,
  open,
  openOnArrow,
  panelClassName,
  panelLabel,
  role,
  size = "comfortable",
}: ControlPopoverProps): ReactNode {
  const anchor = useRef<HTMLButtonElement>(null);
  const popup = useRef<HTMLDivElement>(null);
  const popupId = useId();
  const [popupReady, setPopupReady] = useState(false);
  useLayoutEffect(() => {
    const button = anchor.current;
    if (!open || button === null) return;
    const doc = button.ownerDocument;
    const win = doc.defaultView;
    const dismissWhileLoading = (event: Event) => {
      if (popup.current === null && event.target instanceof Node && !button.contains(event.target))
        onOpenChange(false);
    };
    const escapeOnTrigger = (event: globalThis.KeyboardEvent) => {
      if (event.key !== "Escape" || inputMethodKey(event)) return;
      if (!(event.target instanceof Node) || !button.contains(event.target)) return;
      event.preventDefault();
      event.stopPropagation();
      onOpenChange(false);
    };
    win?.addEventListener("keydown", escapeOnTrigger, true);
    if (!popupReady) {
      doc.addEventListener("pointerdown", dismissWhileLoading, true);
      doc.addEventListener("focusin", dismissWhileLoading, true);
    }
    return () => {
      win?.removeEventListener("keydown", escapeOnTrigger, true);
      doc.removeEventListener("pointerdown", dismissWhileLoading, true);
      doc.removeEventListener("focusin", dismissWhileLoading, true);
      queueMicrotask(() => {
        if (!button.isConnected) onOpenChange(false);
      });
    };
  }, [onOpenChange, open, popupReady]);
  const look = appearance?.kind === "bar" ? appearance.look : undefined;
  const countShown = count !== undefined && count > 0;
  const tone: BarTone = look?.filled ? "filled" : countShown ? "tint" : "quiet";
  const name = panelLabel ?? (typeof label === "string" ? label : undefined);
  const triggerName = countShown && name !== undefined ? `${name} · ${count}` : name;
  const glyph = look?.icon;
  const className =
    appearance?.kind === "class"
      ? appearance.className
      : barButton(size, tone, glyph !== undefined);
  return (
    <>
      <button
        aria-controls={open && popupReady ? popupId : undefined}
        aria-expanded={open}
        aria-haspopup="dialog"
        aria-label={triggerName}
        className={className}
        data-control={control}
        data-dd-action-name={actionName}
        data-design-focus=""
        onClick={(event) => {
          if (!open) event.currentTarget.focus({ preventScroll: true });
          onOpenChange(!open);
        }}
        onKeyDown={(event) => {
          if (inputMethodKey(event)) return;
          if (!openOnArrow || open || (event.key !== "ArrowDown" && event.key !== "ArrowUp"))
            return;
          event.preventDefault();
          event.stopPropagation();
          onOpenChange(true);
        }}
        ref={anchor}
        role={role}
        type="button"
      >
        {glyph === undefined ? (
          <>
            {label}
            {countShown ? ` · ${count}` : null}
          </>
        ) : (
          badged(glyph, count)
        )}
      </button>
      {open ? (
        <Suspense fallback={null}>
          <LazyControlPopup
            align={align}
            anchor={anchor}
            className={panelClassName}
            id={popupId}
            label={name}
            onOpenChange={onOpenChange}
            onReadyChange={setPopupReady}
            popup={popup}
          >
            {children}
          </LazyControlPopup>
        </Suspense>
      ) : null}
    </>
  );
}

const OPTIONS_PANEL_CLASS = `${PANEL_FRAME} items-start gap-3 p-3 text-sm ${card}`;

const SLACK_PX = 0.5;

function Slot({
  children,
  stacked = false,
}: {
  children: ReactNode;
  stacked?: boolean;
}): ReactNode {
  if (children === undefined || children === null) return null;
  return (
    <div
      className={`flex shrink-0 gap-2 ${stacked ? "flex-col items-start" : "flex-nowrap items-center"}`}
      data-row-slot=""
    >
      {children}
    </div>
  );
}

interface LineLayout {
  readonly room: number;
  readonly gap: number;
  readonly more: number;
  readonly widths: ReadonlyMap<string, number>;
}

type LineReading = Omit<LineLayout, "more"> & { readonly more: number | undefined };

function chipRoom(box: HTMLElement, row: HTMLElement): number {
  const gap = Number.parseFloat(getComputedStyle(row).columnGap) || 0;
  const items = Array.from(row.children).filter((item) => item.getClientRects().length > 0);
  let room = row.clientWidth - gap * Math.max(0, items.length - 1);
  for (const item of items) {
    if (item === box) continue;
    if (item.hasAttribute("data-row-search")) {
      const widths = Array.from(item.querySelectorAll("[data-row-search-floor]"), (floor) =>
        floor.getBoundingClientRect().width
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
  if (width === 0 || !(strip instanceof HTMLElement)) return null;
  const row = box.parentElement;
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
  keys: readonly string[]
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
  return same ? before : { gap: reading.gap, more, room: reading.room, widths };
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
      className="flex w-full flex-col items-start gap-2"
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

function forgetOnBlur(noted: RefObject<Element | null>, event: FocusEvent): void {
  if (event.target !== noted.current) return;
  if (event.relatedTarget === null && document.activeElement === event.target) return;
  noted.current = null;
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
  readonly columns?: ColumnsMenuProps<TData>;
  readonly display?: DisplayMenuProps;
  readonly hint?: ViewPanelProps;
  readonly main?: BarActionProps;
  readonly narrowClearInMore?: boolean;
  readonly narrowDisplayInMore?: boolean;
  readonly phone?: ControlRowPhone;
  readonly search?: SearchBoxProps;
  readonly searchGivesWay?: boolean;
  readonly size?: ControlSize;
  readonly switch?: SegmentedControlProps;
  readonly trigger?: FilterTriggerProps;
}

export function ControlRow<TData = unknown>({
  actions = NO_ACTIONS,
  children,
  chips,
  className,
  clear,
  columns,
  display,
  hint,
  main,
  narrowClearInMore = false,
  narrowDisplayInMore = false,
  phone,
  search,
  searchGivesWay = false,
  size = "comfortable",
  switch: segments,
  trigger,
}: ControlRowProps<TData>): ReactNode {
  const rowRef = useRef<HTMLDivElement>(null);
  const handOff = useLeavingWatch<HandOff>();
  const boxRef = useRef<HTMLDivElement>(null);
  const moreRef = useRef<HTMLButtonElement>(null);
  const panelRef = useRef<HTMLDivElement>(null);
  const [layout, setLayout] = useState<LineLayout | null>(null);
  const [open, setOpen] = useState(false);
  const focusedAction = useRef<Element | null>(null);
  const focusedDisplay = useRef<Element | null>(null);

  const [narrowBar, narrowedByReader] = useNarrowBar(rowRef);
  const inPhone = phone !== undefined;
  const narrowControls = !inPhone && narrowBar;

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
  const moreActions =
    clearInMore && clear !== undefined && trigger !== undefined
      ? [...inMore, { icon: null, label: "Clear filters", onPress: clear }]
      : inMore;
  const inBar = narrowControls ? NO_ACTIONS : actions.filter((action) => !goesInMore(action));
  const displayInMore = narrowControls && narrowDisplayInMore && display !== undefined;
  const displayNow = useRef(display);
  displayNow.current = display;

  const measure = useRef(() => {});
  const measuredFor = useRef("");
  useLayoutEffect(() => {
    const drawn = keys.slice(0, shown);
    measure.current = () => {
      const box = boxRef.current;
      if (box === null) return;
      const reading = readLine(box, moreRef.current, drawn, searchGivesWay);
      setLayout((before) => merged(before, reading, keys));
    };
    if (boxRef.current === null) {
      measuredFor.current = "";
      return;
    }
    const drawing = JSON.stringify([inPanel.length, drawn, searchGivesWay ? search?.value : null]);
    if (drawing === measuredFor.current) return;
    measuredFor.current = drawing;
    measure.current();
  });
  useLayoutEffect(() => {
    if (inPhone) return;
    const box = boxRef.current;
    if (box === null) return;
    const stopBox = observeStrip(box, () => measure.current(), { childList: true });
    const row = searchGivesWay ? rowRef.current : null;
    const stopRow =
      row === null ? undefined : observeStrip(row, () => measure.current(), { childList: true });
    return () => {
      stopBox();
      stopRow?.();
    };
  }, [inPhone, searchGivesWay]);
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
    const chip = at === -1 ? undefined : (among[at] ?? among[at - 1]);
    const next = chip === undefined ? triggerNow() : focusableOf(chip);
    if (next !== null) landWhole(next);
  });
  const wasNarrow = useRef(narrowBar);
  useLayoutEffect(() => {
    const narrowed = narrowBar && !wasNarrow.current;
    wasNarrow.current = narrowBar;
    const held = focusedAction.current;
    if (held === null || held.isConnected) return;
    focusedAction.current = null;
    if (!narrowed || !narrowedByReader.current || !focusOnDocument() || rowRef.current === null) {
      return;
    }
    controlIn(rowRef.current, CONTROL.moreMenu)?.focus();
  });
  const displayWasInMore = useRef(displayInMore);
  useLayoutEffect(() => {
    const moved = displayInMore && !displayWasInMore.current;
    displayWasInMore.current = displayInMore;
    const held = focusedDisplay.current;
    const taken = held !== null && !held.isConnected;
    if (taken) focusedDisplay.current = null;
    const menu = displayNow.current;
    if (!moved || menu === undefined || !menu.open) return;
    menu.onOpenChange(false);
    if (taken && narrowedByReader.current && focusOnDocument() && rowRef.current !== null) {
      controlIn(rowRef.current, CONTROL.moreMenu)?.focus();
    }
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
    const target = event.target;
    focusedAction.current =
      target instanceof Element && target.closest("[data-bar-actions]") !== null ? target : null;
  };
  const onBlur = (event: FocusEvent<HTMLDivElement>) => {
    forgetOnBlur(focusedAction, event);
    forgetOnBlur(focusedDisplay, event);
  };

  const chipsBox = (
    <div
      className={`flex min-w-0 flex-nowrap items-center gap-2 ${
        narrowBar && inPanel.length > 0
          ? "shrink-0"
          : searchGivesWay
            ? "flex-auto [flex-shrink:0.001]"
            : "flex-1"
      }`}
      ref={boxRef}
    >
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
          onClick={() => setOpen((was) => !was)}
          ref={moreRef}
          size={size}
        >
          {searchGivesWay ? `+${inPanel.length}` : `+${inPanel.length} more`}
        </Chip>
      )}
      {open ? (
        <AnchoredPanel
          anchorRef={moreRef}
          className={MORE_PANEL_CLASS}
          label={moreName}
          onDismiss={() => setOpen(false)}
          role="dialog"
        >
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
        </AnchoredPanel>
      ) : null}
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

  let triggerSlot: ReactNode = null;
  if (trigger !== undefined) {
    const { renderPanel: Trigger = PanelTrigger, ...panel } = trigger;
    const tinted = panel.count !== undefined && panel.count > 0;
    const clearShown = clear !== undefined && !narrowBar && !clearInMore;
    const fields = panel.children;
    triggerSlot = (
      <div className="flex shrink-0 items-stretch" data-row-slot="">
        <Trigger
          {...panel}
          appearance={{
            kind: "bar",
            look: { icon: narrowControls ? FUNNEL_GLYPH : undefined, joined: clearShown },
          }}
          label={FILTER_WORD}
          size={size}
        >
          {(close) => (
            <>
              {chips === undefined || chips.length === 0 ? null : (
                <PanelChips chips={chips} size={size} />
              )}
              {fields(close)}
            </>
          )}
        </Trigger>
        {clearShown ? (
          // biome-ignore lint/plugin/native-control: INFRA-8370 R4 legacy: main's native control; the design Button takes no className and only a string child, so it cannot draw this control unchanged
          <button
            aria-label="Clear filters"
            className={barButton(size, tinted ? "tint" : "quiet", true, "rounded-r-lg")}
            onClick={(event) => {
              const from = event.currentTarget;
              handOff.start({ from, index: -1, panelPlace: null }, (into) => from.contains(into));
              clear();
            }}
            title="Clear filters"
            type="button"
          >
            <span aria-hidden="true">×</span>
          </button>
        ) : null}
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
        appearance={{ kind: "bar", look: { icon: INFO_GLYPH } }}
        key="hint"
        size={size}
      />
    );
  }
  if (columns !== undefined) {
    end.push(
      <ColumnsMenu {...columns} appearance={{ kind: "bar", look: {} }} key="columns" size={size} />
    );
  }
  if (display !== undefined && !displayInMore) {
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
          appearance={{ kind: "bar", look: { icon: narrowControls ? SLIDERS_GLYPH : undefined } }}
          size={size}
        />
      </span>
    );
  }
  if (moreActions.length > 0 || displayInMore) {
    end.push(
      <MoreMenu
        actions={moreActions}
        display={displayInMore ? display : undefined}
        key="more"
        size={size}
      />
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
      <Slot>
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
    : "flex min-w-0 flex-nowrap items-center gap-2";

  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the focus and blur handlers only note which control of a slot holds the focus, for the hand-off when a commit takes that control away (`useFocusPlace`) and for the one to **More** as the bar narrows, and the capture handlers only arm that hand-off at a press inside the bar (`armOnPress`), so the bar needs no role of its own.
    <div
      className={className === undefined ? own : `${own} ${className}`}
      data-control={CONTROL.controlRow}
      data-list-part="controls"
      {...ARM_ON_PRESS}
      onBlur={onBlur}
      onFocus={onFocus}
      ref={rowRef}
    >
      {phone === undefined ? (
        <>
          {searchSlot}
          <Slot>{children?.("lead")}</Slot>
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
          <Slot>{endControls}</Slot>
        </>
      ) : (
        phoneBar
      )}
      {phone !== undefined && optionsOpen ? (
        <AnchoredPanel
          align="right"
          anchorRef={optionsRef}
          className={OPTIONS_PANEL_CLASS}
          id={optionsId}
          label={phone.label}
          onDismiss={() => setOptionsOpen(false)}
          role="dialog"
        >
          {children?.("lead")}
          {}
          <div className="flex flex-col items-start gap-2" ref={lineRef}>
            {switchSlot}
            {triggerSlot}
            <Slot stacked>{endControls}</Slot>
          </div>
        </AnchoredPanel>
      ) : null}
    </div>
  );
}
