import {
  type FocusEvent,
  type KeyboardEvent,
  type ReactNode,
  type RefObject,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { focusOnDocument } from "../features/shell/roving";
import { observeStrip } from "../hooks/observe-strip";
import { borderDefault, borderTransparent, card } from "../theme/shell-classes";
import { AnchoredPanel } from "./AnchoredPanel";
import { BarAction, type BarActionProps } from "./BarAction";
import { barButton, FUNNEL_GLYPH, INFO_GLYPH, SLIDERS_GLYPH } from "./bar-look";
import { Chip } from "./Chip";
import { ColumnsMenu, type ColumnsMenuProps } from "./ColumnsMenu";
import {
  CONTROL,
  type ControlSize,
  controlIn,
  controlSidePadding,
  NARROW_BELOW,
} from "./control-names";
import { DisplayFields, DisplayMenu, type DisplayMenuProps } from "./DisplayMenu";
import { FieldGroup, walkFieldList } from "./field-list";
import { type FilterChip, filterChips } from "./filter-chips";
import { ARM_ON_PRESS, landWhole, useFocusPlace } from "./focus-place";
import { MoreMenu } from "./MoreMenu";
import { FIELDS_FRAME, PANEL_FRAME, PanelTrigger } from "./PanelTrigger";
import { SEARCH_HINT_ROOM, SearchBox, type SearchBoxProps } from "./SearchBox";
import { SegmentedControl, type SegmentedControlProps } from "./SegmentedControl";
import { ViewPanel, type ViewPanelProps } from "./ViewPanel";

/** The panel `+N more` opens: a card over the page, as a filter panel is (`PANEL_FRAME`), that
 *  lists the chips the line has no room for one under another, each at its own width. */
const MORE_PANEL_CLASS = `${PANEL_FRAME} items-start gap-2 p-2 ${card}`;

/** The panel a phone's bar opens (`ControlRowPhone`): a card over the page, as a filter panel is
 *  (`PANEL_FRAME`), that holds what the page puts first and the row's first line under it. */
const OPTIONS_PANEL_CLASS = `${PANEL_FRAME} items-start gap-3 p-3 text-sm ${card}`;

/** The phone's panel where the page draws its fields there (`ControlRowPhone`'s `fields`): the
 *  field list's own frame, as wide as its rows (`FIELDS_FRAME`; the panels design, 9). */
const OPTIONS_SHEET_CLASS = `${FIELDS_FRAME} text-sm ${card}`;

/** How far past its room a line of chips may reach and still fit. The widths read are rounded to
 *  the layout's own units, so their sum can miss the laid-out line by a fraction of a pixel. */
const SLACK_PX = 0.5;

/** One slot of the bar: its own single line, which cannot wrap, so whatever it holds grows
 *  sideways and never downward. `data-row-slot` marks it as the container a focused control in
 *  it is counted in, for the bar's focus hand-off. */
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

/** The chips line as the row last read it. */
interface LineLayout {
  /** The width the line's box gives the chips and `+N more` together. */
  readonly room: number;
  /** The gap between two chips, and between the last chip and `+N more`. */
  readonly gap: number;
  /** `+N more`'s width as last drawn, or 0 before it ever was. */
  readonly more: number;
  /** Each chip's width as last drawn in the line, by its key, kept while the panel holds that
   *  chip. A chip the line has not drawn since it came has none. */
  readonly widths: ReadonlyMap<string, number>;
}

/** What one read of the chips line found: the widths of the chips it draws alone, and `+N more`'s
 *  only while it is drawn. */
type LineReading = Omit<LineLayout, "more"> & { readonly more: number | undefined };

/**
 * Reads the chips line as the page lays it out now: `box` holds the strip of the chips the line
 * draws, whose keys are `drawn` in order, and `more`, `+N more` while it is drawn. Null where the
 * page lays the box out nowhere (no room in a bar with no layout): a test DOM draws every chip.
 * A fitted bar with a width can give the chips no room, which moves them behind `+N more`.
 *
 * A chip's width is its own, not the width `max-w-full` cuts a chip wider than the line to: the
 * strip is read as wide as all it holds, for this read alone. Where `+N more` is to stand whole
 * (`ControlRowFit.wholeMore`), its width is its own too (`natural`), not the width its own
 * `max-w-full` cuts it to in a box narrower than it.
 */
function readLine(
  box: HTMLElement,
  more: HTMLElement | null,
  drawn: readonly string[],
  natural = false
): LineReading | null {
  const room = box.getBoundingClientRect().width;
  const strip = box.firstElementChild;
  const laidOut =
    room > 0 ||
    (natural &&
      (box.closest('[data-control="control-row"]')?.getBoundingClientRect().width ?? 0) > 0);
  if (!laidOut || !(strip instanceof HTMLElement)) return null;
  // Read before the strip is widened, since neither the gap nor `+N more`, which never shrinks,
  // changes with the strip's width: read after it, they would lay the page out once more.
  const gap = Number.parseFloat(getComputedStyle(strip).columnGap) || 0;
  if (natural && more !== null) more.style.maxWidth = "none";
  const moreWidth = more?.getBoundingClientRect().width;
  if (natural && more !== null) more.style.maxWidth = "";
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

/** `reading` with `before`'s widths kept for the chips of `keys` it did not draw, or `before`
 *  itself where nothing changed, so a line read again unchanged draws nothing again. */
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

/**
 * How many of the chips of `keys`, from the first, the line draws: every one where all of them
 * fit its room, else as many as fit whole with `+N more` and its gap after them - none, where the
 * room holds less than one whole chip beside it, so the line shows `+N more` alone and never a
 * chip cut short. A chip with no width yet is drawn, so the next read measures it (`probe`), save
 * while the panel is open: a chip the panel holds stays there.
 */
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

/** A removal a click has started, which hands the keyboard focus on once it has committed:
 *  `from` is what was clicked - a chip, or **Clear filters** - and `index` is that chip's place
 *  among all the row's chips, the line's first and then the panel's, or -1 for **Clear
 *  filters**, whose focus goes to the row's filter trigger. `panelPlace` is its place among the
 *  panel's chips, for a chip clicked in the panel, else null. */
interface HandOff {
  readonly from: Element;
  readonly index: number;
  readonly panelPlace: number | null;
}

/** What takes the focus in a chip: a chip is a button or a link itself, and a chip may sit in a
 *  box with other controls (a chip given a link, the Inbox's agent chip with the agent's live
 *  link after it). */
const FOCUSABLE = "a[href], button";

/** The chip a click at `target` landed in: the child of `chips` - the line's strip, or the
 *  panel's list - that holds it, a chip or the box a chip is drawn in, and that child's place
 *  among them; null when `target` is `chips` itself. */
function chipHolding(chips: Element, target: EventTarget): { from: Element; index: number } | null {
  if (!(target instanceof Node)) return null;
  const children = Array.from(chips.children);
  const index = children.findIndex((child) => child.contains(target));
  const from = children[index];
  return from === undefined ? null : { from, index };
}

/** Delete takes a focused chip off as Enter and Space do, which a button does by itself. It
 *  presses a chip's own control alone - a child of the strip or the panel's list itself, or a
 *  `Chip` - and never another control drawn in its chip's box, such as a chip's link. */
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

/** The element of a chip the focus goes to: the chip itself, or the first link or button in the
 *  box its chip is drawn in. */
function focusableOf(chip: Element): HTMLElement | null {
  if (chip instanceof HTMLElement && chip.matches(FOCUSABLE)) return chip;
  return chip.querySelector<HTMLElement>(FOCUSABLE);
}

/** Where the focus goes once nothing of its own place is left: the row's filter trigger, or the
 *  search box in a row with no trigger. */
function triggerOf(root: Element): HTMLElement | null {
  return controlIn(root, CONTROL.panelTrigger) ?? controlIn(root, CONTROL.searchBox);
}

/**
 * The chips at the top of the trigger's panel, each with its remove control. The list is a focus
 * place of its own (`useFocusPlace`), as the bar's line is: a chip taken off hands the focus to the
 * chip now at its place, else to the one before it, rather than to the panel's next field, which
 * `PanelTrigger`'s own hand-off, counting the whole panel, would land on. Its check runs
 * before the panel's, a child's effect before its parent's, so it lands first. The list goes with
 * its last chip, and the panel's hand-off then lands on the control now at its place, the panel's
 * first field. A chip's press arms the hand-off at the list's root (`armOnPress`), as every
 * component that hands its focus off arms it at its own, so its going is the reader's. A chip that
 * takes the focus stands whole in the panel's box, as every control in an anchored panel does
 * (`AnchoredPanel`).
 */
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

/** Whether the bar's laid-out width is below 640 px. A bar with no layout (as in a test DOM)
 *  is not narrow. */
function useNarrowBar(ref: RefObject<HTMLElement | null>): boolean {
  const [narrow, setNarrow] = useState(false);
  useLayoutEffect(() => {
    const bar = ref.current;
    if (bar === null) return;
    const read = () => {
      const { width } = bar.getBoundingClientRect();
      setNarrow(width > 0 && width < NARROW_BELOW);
    };
    read();
    if (typeof ResizeObserver === "undefined") return;
    const sizes = new ResizeObserver(read);
    sizes.observe(bar);
    return () => sizes.disconnect();
  }, [ref]);
  return narrow;
}

/** The form the bar draws itself in: its wide line, its narrow line, or the page's phone bar. */
type BarForm = "narrow" | "phone" | "wide";

/** What a bar that fits its form to its width (`ControlRowFit`) last read: its width inside its
 *  padding, and the least width its wide and its narrow line needed when each was last drawn,
 *  while the bar held what `held` names. */
interface FitReading {
  readonly held: string;
  readonly narrow?: number;
  readonly wide?: number;
  readonly width: number;
}

const NO_FIT_READING: FitReading = { held: "", width: 0 };

/**
 * The form a bar that fits its form to its width draws (`ControlRowFit`): its wide line where its
 * width holds that line - and never below 640 px, the narrow layout's own width - else its
 * narrow line where that fits, or with no phone step, else the page's phone bar. A line it has not
 * measured while holding what it holds now is drawn so it is measured, the wide first; a bar laid
 * out nowhere (a test DOM) draws its wide line.
 */
function fitForm(
  reading: FitReading,
  held: string,
  fit: ControlRowFit,
  hasPhone: boolean
): BarForm {
  const { width } = reading;
  if (width === 0) return "wide";
  const known = reading.held === held ? reading : NO_FIT_READING;
  const fits = (need: number | undefined) => need === undefined || need <= width + SLACK_PX;
  if (width >= NARROW_BELOW && (fit.narrow !== true || fits(known.wide))) return "wide";
  return fit.phone !== true || !hasPhone || fits(known.narrow) ? "narrow" : "phone";
}

/** `before` with the width read now, and the least width the line drawn now needs, for the form
 *  it is drawn in (`form`); what was read while the bar held something else is forgotten. The
 *  same reading where nothing changed, so a read that finds nothing new draws nothing again. */
function readingAfter(
  before: FitReading,
  held: string,
  width: number,
  form: BarForm,
  need: number | undefined
): FitReading {
  const kept = before.held === held ? before : { held, width: before.width };
  const next: FitReading =
    need === undefined || form === "phone"
      ? { ...kept, width }
      : form === "wide"
        ? { ...kept, wide: need, width }
        : { ...kept, narrow: need, width };
  return next.held === before.held &&
    next.width === before.width &&
    next.wide === before.wide &&
    next.narrow === before.narrow
    ? before
    : next;
}

/**
 * The least width the bar's line needs as it is drawn now: each part's own width, the search slot
 * at its placeholder's (`placeholder`, which the slot never narrows past; none where the box has
 * no placeholder), the chips' box at `boxFloor` (its own width where that is undefined, a box that
 * does not grow), and the gaps between the parts, each the column gap of the bar's computed style
 * (`style`).
 */
function lineNeed(
  bar: HTMLElement,
  style: CSSStyleDeclaration,
  searchSlot: HTMLElement | null,
  placeholder: HTMLElement | null,
  box: HTMLElement | null,
  boxFloor: number | undefined
): number {
  const gap = Number.parseFloat(style.columnGap) || 0;
  const parts = Array.from(bar.children);
  let need = gap * Math.max(0, parts.length - 1);
  for (const part of parts) {
    if (part === searchSlot) need += placeholder?.getBoundingClientRect().width ?? 0;
    else if (part === box && boxFloor !== undefined) need += boxFloor;
    else need += part.getBoundingClientRect().width;
  }
  return need;
}

/** Whether `action` stands in **More** at every width: kept there by the page, or a check item. */
function keptInMore(action: BarActionProps): boolean {
  return action.more === true || action.checked !== undefined;
}

const NO_ACTIONS: readonly BarActionProps[] = [];

/** The parts of the row a phone's bar draws (`ControlRowPhone`'s `bar`). */
export interface PhoneRowParts {
  /** The row's main action as a filled icon, which the phone bar draws last. */
  readonly main: ReactNode;
  /** What the bar spreads on its control that opens the panel the row's first line stands in,
   *  which is that panel's anchor: it names the panel while open and says whether it is open.
   *  A press opens it or shuts it. */
  readonly options: {
    readonly "aria-controls"?: string;
    readonly "aria-expanded": boolean;
    readonly "aria-haspopup": "dialog";
    readonly onClick: () => void;
    readonly ref: RefObject<HTMLButtonElement | null>;
  };
  /** The row's search box (`search`), which the bar draws where it opens it. */
  readonly search: ReactNode;
}

/** What a phone hands the row (`ControlRowProps`'s `phone`): the page's one bar, which the row
 *  draws in its first line's place, and what the panel the bar opens holds before that line. */
export interface ControlRowPhone {
  /** The phone bar uses the row's panel trigger props to open the panel that holds its controls. */
  readonly bar: (parts: PhoneRowParts) => ReactNode;
  /** Whether the panel draws the trigger's fields and the display menu's sections themselves, as
   *  a field list (`field-list.tsx`; the panels design, 9), in place of the **Filter** and
   *  display triggers that would open them: the trigger's fields under a heading of its label,
   *  then the display menu's groups (`DisplayFields`), then the actions. The panel stands for
   *  both of their panels, so its opening and closing open and close them (each one's
   *  `onOpenChange`), and the page's state of either holds while the reader is in it. Off, the
   *  panel draws the triggers. */
  readonly fields?: boolean;
  /** The panel's accessible name, which is the name of the bar's control that opens it. */
  readonly label: string;
  /** What the panel draws above the row's first line, handed the panel's close, which puts the
   *  focus back on the bar's control: the Inbox's **Done**, whose press closes the panel onto
   *  the list it chose. */
  readonly lead?: (close: () => void) => ReactNode;
}

/** How the bar fits its own width (`ControlRowProps`' `fit`): each step an option, none by
 *  default, where the bar takes its narrow layout below 640 px of its width alone, its phone form
 *  wherever the page hands one, and a chips' box that may cut `+N more`. Threads turns all three
 *  on (dispatch://INFRA-6935, content O22, SF-1, LS-4); every other page passes none. */
export interface ControlRowFit {
  /** The narrow step: the bar takes its narrow layout wherever its wide line does not fit its
   *  width, as well as below 640 px. */
  readonly narrow?: boolean;
  /** The phone step: where the narrow line does not fit its width either, the bar draws the
   *  page's phone bar (`phone`), which the page then hands it at every width; elsewhere it draws
   *  its own line. */
  readonly phone?: boolean;
  /** `+N more` whole: the chips' box is never narrower than its `+N more` and the gap before it,
   *  so where the line's free room is short the search slot gives way first, down to its
   *  placeholder. */
  readonly wholeMore?: boolean;
}

export interface ControlRowProps<TData = unknown> {
  /** The page's actions, in its order: each a quiet button of the bar's line after its empty
   *  space, and an item of **More** where the page keeps it there (`more`, `checked`) and below
   *  640 px of the bar's width. */
  readonly actions?: readonly BarActionProps[];
  /** The chips of the narrowings that are on, in the bar's line after the trigger, behind one
   *  **+N more** where they do not fit, and at the top of the trigger's panel at every width. */
  readonly chips?: readonly FilterChip[];
  /** Whether the trigger's panel draws the chips at its top, as it does by default. A page whose
   *  panel shows each narrowing in its fields' own values - the Inbox's field list, where a value
   *  is ticked in its field and unticked there (the panels design, F14) - passes `false`, and the
   *  chips stand in the bar's line alone. */
  readonly chipsInPanel?: boolean;
  /** The caller's outer layout alone - where the bar sits on the page, and what space it keeps
   *  from what is above and below it. The order inside it is the bar's. */
  readonly className?: string;
  /** What **Clear filters** does: sets the narrowings back to the page's own. Given only while
   *  something its press sets back differs from the page's own, and drawn only where the bar is
   *  640 px wide or wider. */
  readonly clear?: () => void;
  /** A table's columns menu. */
  readonly columns?: ColumnsMenuProps<TData>;
  /** The display menu, under the label its page gives it (**View**, **Group by**), which marks
   *  the current sort and grouping. */
  readonly display?: DisplayMenuProps;
  /** How the bar fits its own width (`ControlRowFit`); none by default. */
  readonly fit?: ControlRowFit;
  /** The page's (i) hint, a `view-panel` trigger in the bar. */
  readonly hint?: ViewPanelProps;
  /** The page's one main action, the bar's last control and its one filled one. */
  readonly main?: BarActionProps;
  /** The bar's narrow display rule, which the Inbox and its drawer set: below 640 px of the
   *  bar's width the display menu is an item of **More** rather than a control of the line,
   *  because the Inbox's bar has no room for it there. **More** is then drawn while it holds the
   *  display menu alone. */
  readonly narrowDisplayInMore?: boolean;
  /** A phone's places for the row's parts (`ControlRowPhone`), below 768 px where the page has
   *  one bar of 44 px (#6159): the row draws the page's bar in its first line's place, hands it
   *  the search box to draw and the props of the control that opens a panel, and draws its first
   *  line - the switch, the trigger, the actions and the display menu - in that panel
   *  (`AnchoredPanel`), anchored under that control, over the page. The chips are in Filter.
   *  The row's box is the one element that carries the row's `data-control`.
   *  Opening the panel moves no row, and the panel is dismissed as every panel is: Escape, or
   *  Tab past its ends, closes it and hands the focus back to the bar's control, and a press
   *  outside it closes it and leaves the focus where the press put it. A panel opened from it -
   *  the trigger's - nests in it (`AnchoredPanel`). Where the trigger is in the shut panel, the
   *  bar's control is where a hand-off that names the trigger lands. */
  readonly phone?: ControlRowPhone;
  /** The page's search box, the bar's first control. */
  readonly search?: SearchBoxProps;
  /** How much room the bar's controls take (`ControlSize`): the bar hands it to every control
   *  it draws, whatever size a slot's own props name. */
  readonly size?: ControlSize;
  /** The switch (`SegmentedControl`) and a divider after it. */
  readonly switch?: SegmentedControlProps;
  /** **Filter**, the page's panel trigger, which counts the narrowings that differ from the
   *  page's own (`count`). */
  readonly trigger?: ViewPanelProps;
}

/**
 * The one control bar a page's controls sit in, laid out as established inboxes lay theirs out
 * (GitHub Notifications, Outlook on the web, Linear's Inbox, Front): one line directly above the
 * list, which never wraps onto a second line and never grows. From its start to its end it
 * holds the search box, the switch and a divider after it, **Filter** and **Clear filters**, the
 * chips of the narrowings that are on, empty space, the page's actions, the hint, the columns
 * menu, the display menu, **More** and the page's one main action - in that order on every page,
 * so a reader who learns one page's bar has learned them all. A page hands each control as that
 * control's props, in a slot of its own kind, and the bar draws each shared component itself,
 * at the page's size.
 *
 * Its buttons are quiet - no border and no fill at rest, as Primer's ActionBar and Apple's
 * toolbars draw theirs (`BarLook`) - but the chosen part of the switch, which has a filled
 * surface and a heavier label, and the main action, the one filled button, last, as Apple puts a
 * toolbar's one primary action on its trailing side. Each control writes its name into
 * `data-control`. `styles.css` draws the bar's controls at 28 px with a fine pointer or 36 px
 * with a coarse pointer, with a 44 px touch target that takes no extra height in the line.
 *
 * **Filter** reads **Filter · N** while N narrowings differ from the page's own, on a tint, with
 * **Clear filters**, a × button, beside it in the same tinted group: two buttons, not one inside
 * the other. Its panel lists each narrowing that is on at its top, above the page's own fields,
 * each with its remove control, at every width: below 640 px it is where the reader takes one off.
 * **More** (⋯) is drawn only while it holds an action: the actions the page keeps there, check
 * items among them, and every action below 640 px of the bar's width.
 *
 * The bar reads its own width (a `ResizeObserver` on the bar, not the window), so a narrow window
 * and a narrow box, the Inbox drawer, take the same rule, and it has two layouts split at 640 px
 * of that width. From 640 px it is as above. Below it the chips leave the line, and **Filter**
 * shows their count as a badge on its glyph, with no **Clear filters** beside it. A bar with
 * chips and no **Filter** - the priorities table's - keeps one `+N more` chip in the line, and no
 * other chip, which lists them all. Every action moves into **More**, and **Filter**, the display
 * menu, **More** and the main action show their glyphs alone, each keeping its name for a screen
 * reader. The switch keeps its labels, but a part the page gives a short label draws it, its name
 * unchanged (the Inbox's **All** and **You · N**); and where the page sets the bar's narrow
 * display rule (`narrowDisplayInMore`, the Inbox and its drawer) the display menu is an item of
 * **More** too. A bar laid out nowhere, as in a test DOM, takes the wide layout. A panel open
 * when the bar crosses 640 px stays open on its trigger, which the bar keeps.
 *
 * A page may have the bar fit its form to its own width (`fit`, `ControlRowFit`), as Threads does:
 * with the narrow step it takes its narrow layout wherever its wide line does not fit its width,
 * and not only below 640 px; with the phone step, where the narrow line does not fit either, it
 * draws the phone bar the page hands it at every width, and its own line everywhere else; with
 * `+N more` whole, the chips' box never narrows past `+N more` and its gap, so the search slot
 * gives way first, down to its placeholder. It measures each line as it draws it - each part's own
 * width, the search slot at its placeholder's and the chips' box at its own least - and keeps
 * what each needed until what it holds changes (`fitForm`). A page that passes none draws what
 * this comment says above and below.
 *
 * On a phone with its own head (`phone`), the page's bar takes the place of that line. Its
 * options panel shows the full labels of the switch, **Filter**, the actions and the display
 * menu, with no divider or overflow menu needed for those controls. The chips stay inside
 * **Filter** so applying a narrowing leaves the bar at one line.
 *
 * The bar never grows, which is the height rule: applying a narrowing, opening a panel, opening
 * the display menu, selecting rows or showing an action each leave the top of the list's first
 * row where it was. The whole arithmetic is these points:
 *
 * - the bar is one flex line (`flex-nowrap`), its items centred, so its height is its tallest
 *   control's, except the phone Inbox's fixed 44 px line;
 * - every slot lays its own nodes out in one line, so a slot handed more to draw grows sideways,
 *   never downward;
 * - the chips stand in that line, in the box the empty space is, which takes the line's room the
 *   rest of it leaves and gives way rather than push a control past the edge. The line draws the
 *   chips that fit that box, from the first, and a chip that does not fit is not drawn in it: one
 *   `+N more` chip at the end of the chips stands for every chip left out;
 * - the panels the bar's triggers open, the panel `+N more` opens and the selection bar take no
 *   room in it: `AnchoredPanel` portals to the body and is placed `fixed`, and `SelectionBar`
 *   draws over the list.
 *
 * The search box never narrows past a placeholder that names what it searches: its slot is never
 * narrower than the placeholder's own width in the box's own font.
 *
 * What fits the chips' box is measured, not guessed: the box the chips and `+N more` share, less
 * `+N more`'s own width and its gap, against each chip's own width and the gaps between them.
 * Where every chip fits the whole box, no `+N more` is drawn. Every chip the line draws is whole,
 * at every width: where the box has room for less than one whole chip, the line shows `+N more`
 * alone, which lists every chip - as the narrow layout of a bar with no trigger always does. A
 * chip's width is read when the line draws it and kept while the panel holds it, so the line is
 * drawn right at once when a chip is taken off: a chip after it that now fits moves into the
 * line, and `+N` counts down, or goes once every chip fits.
 * The line is read again after a commit that changed what it draws, and whenever its box, the
 * strip or `+N more` changes size (`observeStrip`): a window resized, a chip's name arriving.
 *
 * `+N more` is named for what it opens (`2 more filters`), and opens one panel (`AnchoredPanel`)
 * that lists the chips the line left out, as the same elements the line draws, each with its own
 * remove action. Each chip is drawn once, in the line or in that panel, so no id is drawn twice
 * there. The panel's focus follows every panel's rules: it opens with the focus on its first
 * chip, and Escape, or Tab or Shift+Tab past its last or first chip, close it and hand the focus
 * back to `+N more`.
 *
 * A chip or **Clear filters** that is taken off hands the keyboard focus on rather than drop it
 * onto the page, where a keyboard reader would start again from the page's first link for each
 * chip. A chip taken off - by Enter, Space or Delete, or by a pointer, under the same rule - hands
 * it to the chip now at its place, else to the chip before it, else to the row's filter trigger
 * (`data-control="panel-trigger"`, or the search box in a row with no trigger; on a phone, with
 * the panel that holds the trigger shut, the bar's control that opens it, `phone`), and **Clear
 * filters** hands it to the trigger. A chip's place is among all the row's chips, the line's
 * first and then the panel's, so a chip that moved into the line in its place takes it. A chip
 * taken off in the panel while the panel stays hands it to the panel's chip now at its place, else
 * to the one before it, since the panel is where the reader is. The panel's last chip taken off
 * closes the panel, and the focus goes by the line's rule: to the chip now at its place, else to
 * the last chip of the line. Delete presses a chip's own control alone - the child of the strip
 * or of the panel's list itself, or a `Chip` - and never another control drawn in its chip's box,
 * such as a chip's link. The hand-off waits for the removal to commit, whatever holds the focus
 * meanwhile (a pointer's click in Safari focuses no button, so the focus stays on the body), and
 * then moves the focus only if it is on the page's body, so a reader who moved it elsewhere while
 * the chip was going keeps it there. It lands the control through `landWhole`: with no scroll of
 * the engine's own, and shown whole at its nearest edge whether the reader can see a part of it
 * or none, at once and again once the commit is done, since the Inbox list's anchor puts this row
 * back where the commit found it after the hand-off has run (`ViewportAnchor`'s `keepPressedRow`).
 * A chip taken off in the trigger's panel hands it to the panel's chip now at its place, else to
 * the one before it, as the line's chips do: the panel's list of chips is a focus place of its own
 * (`PanelChips`). Its last chip takes the list with it, and `PanelTrigger` then hands the focus on
 * inside the panel, to its first field.
 *
 * Any other focused control the reader's own press takes out of a slot while the bar stays hands
 * the focus on too (`useFocusPlace`): to the control now at its place in that slot, else to the
 * nearest one before it, passing over every control that takes typed text, else to the trigger,
 * each only while the reader can see it, else to the own stop of the region the bar is in - the
 * search bar's dialog or the Inbox drawer, else the main content - with no scroll. With nothing
 * left before it in the slot and no trigger, the focus walks back from the slot's place in that
 * region instead, since the search box takes typed text. Everything after the empty space is one
 * slot, so an action that removes itself hands the focus to the control after it, and **More**
 * that goes once its last action leaves (**Mark all read** no longer offered) hands it to the main
 * action, else to the control before it. A loss is the reader's only while a press of theirs is
 * armed (`armHandOff`): every press inside the bar arms the hand-off at the bar's root
 * (`armOnPress`), a press in a panel the bar opens included, which React hands up through the bar,
 * and an item of **More** arms it on **More** itself, as the menu shuts and puts the reader back
 * there (`MoreMenu`). A control a live update or a refetch takes away, with nothing armed, leaves
 * the focus on the page with no scroll. An action of the line that holds the focus when the bar
 * narrows past 640 px, and so moves into **More**, hands the focus to **More**'s trigger, where
 * that action now is, whatever narrowed the bar: the focus follows the action and lands on no
 * other control. **Clear filters**' own rule, the trigger, comes first wherever it sits. A control
 * of a dialog, a panel or a selection bar a page draws in a slot is that region's and none of the
 * bar's, so the bar hands its focus nowhere, and never to a control of the bar outside that
 * region. In a selection bar, the bar's own hand-off (`SelectionBar`) answers a loss the reader
 * caused.
 */
export function ControlRow<TData = unknown>({
  actions = NO_ACTIONS,
  chips,
  chipsInPanel = true,
  className,
  clear,
  columns,
  display,
  fit,
  hint,
  main,
  narrowDisplayInMore = false,
  phone,
  search,
  size = "comfortable",
  switch: segments,
  trigger,
}: ControlRowProps<TData>): ReactNode {
  const rowRef = useRef<HTMLDivElement>(null);
  const handOff = useRef<HandOff | null>(null);
  // The box the chips and `+N more` share. The bar draws it in every layout except the phone
  // head, so a ref holds it while that line stands and a bar taken away sets no state as it goes.
  const boxRef = useRef<HTMLDivElement>(null);
  const moreRef = useRef<HTMLButtonElement>(null);
  const panelRef = useRef<HTMLDivElement>(null);
  // The search slot and its placeholder, which a bar that fits its form to its width reads.
  const searchSlotRef = useRef<HTMLDivElement>(null);
  const placeholderRef = useRef<HTMLSpanElement>(null);
  const [layout, setLayout] = useState<LineLayout | null>(null);
  const [open, setOpen] = useState(false);
  // The action of the bar's line that holds the focus, noted as it takes it, for the hand-off to
  // **More** when the bar narrows and the action moves there.
  const focusedAction = useRef<Element | null>(null);

  const narrowBelow = useNarrowBar(rowRef);
  // A bar that fits its form to its width (`fit`) reads its own width and the least width each of
  // its lines needs (`FitReading`), and forgets those needs when what it holds changes (`held`).
  const fits = fit !== undefined && (fit.narrow === true || fit.phone === true);
  const [reading, setReading] = useState<FitReading>(NO_FIT_READING);
  const held = fits
    ? [
        size,
        search?.placeholder,
        segments?.parts.map((part) => `${part.label}:${part.short}:${part.count}`).join(","),
        trigger?.label,
        trigger?.count,
        clear !== undefined,
        chips?.length,
        actions.map((action) => action.label).join(","),
        hint !== undefined,
        columns !== undefined,
        display?.label,
        main?.label,
      ].join("\n")
    : "";
  const form: BarForm =
    fit !== undefined && fits
      ? fitForm(reading, held, fit, phone !== undefined)
      : phone !== undefined
        ? "phone"
        : narrowBelow
          ? "narrow"
          : "wide";
  const inPhone = form === "phone";
  const narrowBar = fits ? form !== "wide" : narrowBelow;
  const narrowControls = !inPhone && narrowBar;

  // The chips as `filterChips` draws them, one element each, each keeping its own key, so a chip
  // the line hands to the panel stays the same chip. Below 640 px a trigger whose badge stands
  // for the chips takes them out of the line, and a bar with no trigger keeps every chip behind
  // one `+N more`.
  const all =
    chips === undefined || inPhone || (narrowBar && trigger !== undefined)
      ? []
      : filterChips(chips, size);
  const keys = all.map((chip) => String(chip.key));
  const shown = narrowBar ? 0 : layout === null ? all.length : chipsThatFit(keys, layout, !open);
  const inLine = all.slice(0, shown);
  const inPanel = all.slice(shown);
  // `+N more` goes once every chip fits the line, and its panel with it: the next `+N more` opens
  // a panel afresh rather than one left open. The row draws again at once with the panel shut,
  // before anything is committed, so no drawn row holds the panel open with no chip in it.
  if (open && inPanel.length === 0) setOpen(false);
  const moreName = `${inPanel.length} more ${inPanel.length === 1 ? "filter" : "filters"}`;
  // `+N more` and the gap before it, as last read: the least width of a chips' box that keeps it
  // whole (`ControlRowFit.wholeMore`), while the line draws it in a box that grows.
  const moreWhole =
    fit?.wholeMore === true && layout !== null && layout.more > 0
      ? layout.gap + layout.more
      : undefined;
  const boxLeast = !narrowBar && inPanel.length > 0 ? moreWhole : undefined;
  // The least width of the chips' box in the line drawn now (`lineNeed`): its own, where it does
  // not grow; `+N more` whole where the line holds chips and keeps it whole, since where the
  // room is short every chip goes behind it; else none.
  const boxFloor =
    narrowBar && inPanel.length > 0 ? undefined : all.length > 0 ? (moreWhole ?? 0) : 0;
  // On a phone the first line stands in the panel the bar's control opens (`phone`): the
  // panel's id, the control, the line while the panel is open, and whether it is.
  const optionsId = useId();
  const optionsRef = useRef<HTMLButtonElement>(null);
  const lineRef = useRef<HTMLDivElement>(null);
  const [optionsOpen, setOptionsShown] = useState(false);
  // Where the panel draws the page's fields itself (`phone.fields`), it stands for the trigger's
  // panel and the display menu's: their hosts are told it opened or shut, so the state each
  // keeps of its open fields holds while the reader is in it and goes with it. A bar that fits
  // its form to its width (`fit`) draws them so in its phone form alone.
  const phoneFields = inPhone && phone?.fields === true;
  const setOptionsOpen = (next: boolean) => {
    setOptionsShown(next);
    if (!phoneFields) return;
    trigger?.onOpenChange(next);
    display?.onOpenChange(next);
  };
  // A bar that leaves its phone form shuts the panel its phone bar opened: drawn again, the phone
  // bar opens it afresh.
  if (!inPhone && optionsOpen) setOptionsShown(false);
  // Where a hand-off that names the trigger lands: the row's (`triggerOf`), or on a phone the
  // trigger in the open panel, else the bar's control that opens it - never the search box the
  // bar holds, whose focus would raise a phone's keyboard the reader never asked for.
  const triggerNow = (): HTMLElement | null => {
    if (!inPhone) return rowRef.current === null ? null : triggerOf(rowRef.current);
    const line = lineRef.current;
    return (line === null ? null : controlIn(line, CONTROL.panelTrigger)) ?? optionsRef.current;
  };

  const goesInMore = inPhone
    ? (action: BarActionProps) => action.checked !== undefined
    : keptInMore;
  const inMore = narrowControls ? actions : actions.filter(goesInMore);
  const inBar = narrowControls ? NO_ACTIONS : actions.filter((action) => !goesInMore(action));
  // The display menu, below 640 px, as **More**'s first item where the page sets the bar's narrow
  // display rule.
  const displayInMore = narrowControls && narrowDisplayInMore && display !== undefined;
  // The display menu as this render draws it, which the effect below reads as the layout changes.
  const displayNow = useRef(display);
  displayNow.current = display;

  // Reads the line again, against what this commit drew. A read lays the page out, so a commit
  // reads it only when what the line draws, or what `+N more` counts, has changed; a change of
  // size the line's observers report reads it whatever it draws.
  const measure = useRef(() => {});
  const measuredFor = useRef("");
  useLayoutEffect(() => {
    const drawn = keys.slice(0, shown);
    measure.current = () => {
      const box = boxRef.current;
      if (box === null) return;
      const reading = readLine(box, moreRef.current, drawn, fit?.wholeMore === true);
      setLayout((before) => merged(before, reading, keys));
    };
    if (boxRef.current === null) {
      // A line drawn afresh is read afresh, whatever it draws.
      measuredFor.current = "";
      return;
    }
    const drawing = `${inPanel.length}\n${drawn.join("\n")}`;
    if (drawing === measuredFor.current) return;
    measuredFor.current = drawing;
    measure.current();
  });
  useLayoutEffect(() => {
    if (inPhone) return;
    const box = boxRef.current;
    if (box === null) return;
    return observeStrip(box, () => measure.current(), { childList: true });
  }, [inPhone]);
  // A bar that fits its form to its width reads its width, and the least width the line it draws
  // now needs, after every commit and whenever it or one of its parts changes size: the form it
  // draws next follows from them (`fitForm`).
  const readFit = useRef(() => {});
  readFit.current = () => {
    const bar = rowRef.current;
    if (!fits || bar === null) return;
    // The phone root extends into the page margin and gives that width back as padding. Only
    // the space inside it can hold the line: counting the padding makes a narrow line that
    // needed the phone form fit again just because the form changed.
    const style = getComputedStyle(bar);
    const width = Math.max(
      0,
      bar.getBoundingClientRect().width -
        (Number.parseFloat(style.paddingLeft) || 0) -
        (Number.parseFloat(style.paddingRight) || 0)
    );
    const searchSlot = searchSlotRef.current;
    const placeholder = placeholderRef.current;
    if (searchSlot !== null && placeholder !== null) {
      // The fit calculation's floor must also constrain the actual flex item. Otherwise the
      // search can shrink below it while a filter and its overflow chip share the line.
      const floor = `${placeholder.getBoundingClientRect().width}px`;
      if (searchSlot.style.minWidth !== floor) searchSlot.style.minWidth = floor;
    }
    const need = inPhone
      ? undefined
      : lineNeed(
          bar,
          style,
          searchSlotRef.current,
          placeholderRef.current,
          boxRef.current,
          boxFloor
        );
    setReading((before) => readingAfter(before, held, width, form, need));
  };
  useLayoutEffect(() => readFit.current());
  useLayoutEffect(() => {
    const bar = rowRef.current;
    if (!fits || bar === null) return;
    return observeStrip(bar, () => readFit.current(), { childList: true });
  }, [fits]);
  // After every commit of the row: a removal a click started hands the focus on once it has
  // committed.
  useLayoutEffect(() => {
    const pending = handOff.current;
    if (pending === null) return;
    // What was clicked is still in the page: its removal commits later, whatever holds the
    // focus meanwhile.
    if (pending.from.isConnected) return;
    handOff.current = null;
    // Gone: a reader who has moved the focus elsewhere meanwhile keeps it there.
    if (!focusOnDocument()) return;
    const root = rowRef.current;
    if (root === null) return;
    // The chips as they are drawn now: the line's, read through the row, and the panel's while
    // it stands. A chip clicked in a panel that still stands is placed among the panel's chips,
    // and any other among all the row's.
    const line = Array.from(root.querySelector("[data-chip-strip]")?.children ?? []);
    const panel = Array.from(panelRef.current?.children ?? []);
    const panelPlace = panel.length > 0 ? pending.panelPlace : null;
    const among = panelPlace === null ? [...line, ...panel] : panel;
    const at = panelPlace ?? pending.index;
    const chip = at === -1 ? undefined : (among[at] ?? among[at - 1]);
    const next = chip === undefined ? triggerNow() : focusableOf(chip);
    if (next !== null) landWhole(next);
  });
  // An action of the line that held the focus as the bar narrowed has moved into **More**: the
  // focus goes to **More**'s trigger, where the action now is. It runs before the slots' hand-off
  // below, which then finds the focus placed.
  useLayoutEffect(() => {
    const held = focusedAction.current;
    if (held === null || held.isConnected) return;
    focusedAction.current = null;
    if (!narrowBar || !focusOnDocument() || rowRef.current === null) return;
    controlIn(rowRef.current, CONTROL.moreMenu)?.focus();
  }, [narrowBar]);
  // An open display menu whose trigger moves into **More** as the bar narrows closes with it -
  // its panel hung off a trigger that is gone, and opened again it would stand over **More**
  // unasked - and the focus it held goes to **More**'s trigger, where the menu now is, as an
  // action's does above.
  const displayWasInMore = useRef(displayInMore);
  useLayoutEffect(() => {
    if (displayWasInMore.current === displayInMore) return;
    displayWasInMore.current = displayInMore;
    const menu = displayNow.current;
    if (!displayInMore || menu === undefined || !menu.open) return;
    menu.onOpenChange(false);
    if (focusOnDocument() && rowRef.current !== null) {
      controlIn(rowRef.current, CONTROL.moreMenu)?.focus();
    }
  }, [displayInMore]);
  // A focused control a commit takes out of a slot hands the focus on too. Its check runs after
  // the chips' hand-off above, so that one's rule for Clear filters wins. On a
  // phone the first line's slots stand in the panel, which is the row's own line.
  const noteFocus = useFocusPlace((element) => {
    // The phone's field list is one focus group, including the actions after View. An action
    // that goes hands focus to the preceding field, not out of the still-open sheet.
    if (phoneFields && lineRef.current?.contains(element)) return lineRef.current;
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

  // The chips, in the bar's empty space: the box takes the room the rest of the line leaves,
  // and gives way rather than push a control after it past the bar's edge.
  // In a narrow bar with no Filter, +N more stands in the line and needs a slot of its own.
  const chipsBox = (
    <div
      className={`flex min-w-0 flex-nowrap items-center gap-2 ${
        narrowBar && inPanel.length > 0 ? "shrink-0" : "flex-1"
      }`}
      ref={boxRef}
      // `+N more` whole (`ControlRowFit.wholeMore`): the box keeps `+N more` and its gap, so the
      // search slot gives way first.
      style={boxLeast === undefined ? undefined : { minWidth: boxLeast }}
    >
      {/* `[&>*]:shrink-0`: the line never squeezes a chip it draws. A box a chip is drawn in
          with its link could otherwise shrink narrower than its text, and the next chip would
          sit over its end and take its clicks. The line draws only the chips that fit it whole
          (`chipsThatFit`); the strip itself gives way, so a chip it draws for one read before
          its width is known is cut by its own `max-w-full` in no frame the page paints. */}
      {/* biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the handlers only act on a chip of the strip, which is a button or a link of its own: they note which chip a click takes off, and press the focused chip on Delete, so the strip needs no role of its own. */}
      <div
        className="flex min-w-0 flex-nowrap items-center gap-2 [&>*]:shrink-0"
        data-chip-strip=""
        onClickCapture={(event) => {
          const held = chipHolding(event.currentTarget, event.target);
          if (held !== null) handOff.current = { ...held, panelPlace: null };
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
          {`+${inPanel.length} more`}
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
          {/* The panel's chips, without a box of their own (`contents`), so the panel lays them
              out one under another. */}
          {/* biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the handlers only act on a chip of the panel, which is a button or a link of its own: they note which chip a click takes off, and press the focused chip on Delete, so the list needs no role of its own. */}
          <div
            className="contents"
            onClickCapture={(event) => {
              const held = chipHolding(event.currentTarget, event.target);
              if (held === null) return;
              handOff.current = {
                from: held.from,
                index: shown + held.index,
                panelPlace: held.index,
              };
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

  // The box's own placeholder, drawn with no height and seen by nobody, is what keeps the slot
  // from narrowing past it: its width in the box's font - `text-sm`, and the 16 px `styles.css`
  // gives every field below 1280 px - with the box's own side padding and border, and the room a
  // hint takes at the box's end.
  const searchSlot =
    inPhone || search === undefined ? null : (
      <div className="flex flex-1 basis-64 flex-col" data-row-slot="" ref={searchSlotRef}>
        {search.placeholder === undefined ? null : (
          <span
            aria-hidden="true"
            // A bar that fits its form to its width reads the placeholder's own width, which the
            // slot never narrows past (`lineNeed`): at the slot's start, rather than stretched
            // across it, it is drawn at that width, in a box no taller than nothing.
            className={`invisible h-0 border-x text-sm whitespace-pre max-xl:text-base ${controlSidePadding[size]} ${search.hint === undefined ? "" : SEARCH_HINT_ROOM} ${borderTransparent}${fits ? " w-max self-start" : ""}`}
            ref={placeholderRef}
          >
            {search.placeholder}
          </span>
        )}
        {searchBox}
      </div>
    );

  // **Filter** and **Clear filters**, one group. The trigger's panel lists the chips at its top,
  // above the page's own fields, each with its remove control.
  let triggerSlot: ReactNode = null;
  if (trigger !== undefined) {
    const tinted = trigger.count !== undefined && trigger.count > 0;
    const clearShown = clear !== undefined && !narrowBar;
    const fields = trigger.children;
    triggerSlot = (
      <div className="flex shrink-0 items-stretch" data-row-slot="">
        <PanelTrigger
          {...trigger}
          appearance={{
            kind: "bar",
            look: { icon: narrowControls ? FUNNEL_GLYPH : undefined, joined: clearShown },
          }}
          size={size}
        >
          {(close) => (
            <>
              {!chipsInPanel || chips === undefined || chips.length === 0 ? null : (
                <PanelChips chips={chips} size={size} />
              )}
              {fields(close)}
            </>
          )}
        </PanelTrigger>
        {clearShown ? (
          // **Clear filters**: a × button beside the trigger, which hands the focus to the
          // trigger once its press has committed.
          <button
            aria-label="Clear filters"
            className={barButton(size, tinted ? "tint" : "quiet", true, "rounded-r-lg")}
            onClick={(event) => {
              handOff.current = { from: event.currentTarget, index: -1, panelPlace: null };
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

  // Everything after the empty space is one slot, for the focus hand-off: the actions of the
  // line, the hint, the columns menu, the display menu, **More** and the main action.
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
  // The display menu, in its own place, or below 640 px as **More**'s first item. A phone panel
  // that draws the page's fields draws its sections itself (`phone.fields`), and no trigger.
  if (display !== undefined && !displayInMore && !phoneFields) {
    end.push(
      <DisplayMenu
        {...display}
        appearance={{ kind: "bar", look: { icon: narrowControls ? SLIDERS_GLYPH : undefined } }}
        key="display"
        size={size}
      />
    );
  }
  if (inMore.length > 0 || displayInMore) {
    end.push(
      <MoreMenu
        actions={inMore}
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
  const phoneBar = !inPhone
    ? undefined
    : phone?.bar({
        main: mainAction,
        options: {
          "aria-controls": optionsOpen ? optionsId : undefined,
          "aria-expanded": optionsOpen,
          "aria-haspopup": "dialog",
          onClick: () => setOptionsOpen(!optionsOpen),
          ref: optionsRef,
        },
        search: searchBox,
      });
  // On a phone the bar sets its two end controls 10 px into the page's margin (#6159's
  // `PhoneInboxBar`, `-ml-2.5` and `-mr-2.5`), so their 44 px targets reach the screen's edge
  // while their shapes line up with the page's words. The row's box takes in that margin too,
  // `-mx-2.5` given back as `px-2.5`, so every control of the row stands inside its box and
  // nothing in it moves.
  const own = inPhone
    ? "flex min-w-0 flex-col -mx-2.5 px-2.5"
    : "flex min-w-0 flex-nowrap items-center gap-2";
  // A choice in the phone's options panel that closes a panel closes this one, with the focus
  // back on the bar's control that opened it.
  const closeOptions = () => {
    setOptionsOpen(false);
    optionsRef.current?.focus();
  };

  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the focus handler only notes which control of a slot took the focus, for the hand-off when a commit takes that control away (`useFocusPlace`), and the capture handlers only arm that hand-off at a press inside the bar (`armOnPress`), so the bar needs no role of its own.
    <div
      className={className === undefined ? own : `${own} ${className}`}
      data-control={CONTROL.controlRow}
      {...ARM_ON_PRESS}
      onFocus={onFocus}
      ref={rowRef}
    >
      {!inPhone ? (
        <>
          {searchSlot}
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
      {inPhone && phone !== undefined && optionsOpen ? (
        <AnchoredPanel
          align="right"
          anchorRef={optionsRef}
          className={phoneFields ? OPTIONS_SHEET_CLASS : OPTIONS_PANEL_CLASS}
          id={optionsId}
          label={phone.label}
          onDismiss={() => setOptionsOpen(false)}
          role="dialog"
        >
          {phone.lead?.(closeOptions)}
          {phoneFields ? (
            // The page's fields as one field list (the panels design, 9): the switch, then the
            // trigger's fields under its label's heading, then the display menu's groups, then
            // the actions. A choice that closes a panel closes this one, with the focus back on
            // the bar's control that opened it. The row counts a focus in it as one in its slots
            // (`lineRef`), and the list's Up and Down walk its rows (`walkFieldList`).
            // biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the handler only moves the focus between the rows the list already holds (`walkFieldList`), so the list needs no role of its own.
            <div
              className="flex flex-col"
              onKeyDown={(event) => walkFieldList(event, lineRef.current)}
              ref={lineRef}
            >
              {switchSlot === null ? null : <div className="px-3 py-1">{switchSlot}</div>}
              {trigger === undefined ? null : (
                <FieldGroup
                  heading={typeof trigger.label === "string" ? trigger.label : undefined}
                  id={`${optionsId}-fields`}
                  rule={phone.lead !== undefined || switchSlot !== null}
                >
                  {trigger.children(closeOptions)}
                </FieldGroup>
              )}
              {display === undefined ? null : (
                <div className="flex flex-col" data-view-fields="">
                  <DisplayFields rule={trigger !== undefined} sections={display.sections} />
                </div>
              )}
              {endControls === null ? null : (
                <div className="mt-1 px-3 py-1">
                  <Slot stacked>{endControls}</Slot>
                </div>
              )}
            </div>
          ) : (
            // The row's first line, one control under another: the row's own line, which stands
            // here while the panel is open, and no second control row, so it carries no row's
            // mark; the row counts a focus in it as one in its slots (`lineRef`).
            <div className="flex flex-col items-start gap-2" ref={lineRef}>
              {switchSlot}
              {triggerSlot}
              <Slot stacked>{endControls}</Slot>
            </div>
          )}
        </AnchoredPanel>
      ) : null}
    </div>
  );
}
