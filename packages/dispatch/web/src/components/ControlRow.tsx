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
import { useLeavingWatch } from "../hooks/useFocusHandOff";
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
import { DisplayMenu, type DisplayMenuProps } from "./DisplayMenu";
import { type FilterChip, filterChips } from "./filter-chips";
import { ARM_ON_PRESS, armHandOff, landWhole, pressMadeIn, useFocusPlace } from "./focus-place";
import { MoreMenu } from "./MoreMenu";
import { PANEL_FRAME, PanelTrigger } from "./PanelTrigger";
import { SEARCH_HINT_ROOM, SearchBox, type SearchBoxProps } from "./SearchBox";
import { SegmentedControl, type SegmentedControlProps } from "./SegmentedControl";
import { ViewPanel, type ViewPanelProps } from "./ViewPanel";

/** The panel `+N more` opens: a card over the page, as a filter panel is (`PANEL_FRAME`), that
 *  lists the chips the line has no room for one under another, each at its own width. */
const MORE_PANEL_CLASS = `${PANEL_FRAME} items-start gap-2 p-2 ${card}`;

/** The panel a phone's bar opens (`ControlRowPhone`): a card over the page, as a filter panel is
 *  (`PANEL_FRAME`), that holds what the page puts first and the row's first line under it. */
const OPTIONS_PANEL_CLASS = `${PANEL_FRAME} items-start gap-3 p-3 text-sm ${card}`;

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
 * page lays the box out nowhere (no room): a test DOM, or a line in a box the page does not draw,
 * which draws every chip until it has room to share out.
 *
 * A chip's width is its own, not the width `max-w-full` cuts a chip wider than the line to: the
 * strip is read as wide as all it holds, for this read alone.
 */
function readLine(
  box: HTMLElement,
  more: HTMLElement | null,
  drawn: readonly string[]
): LineReading | null {
  const room = box.getBoundingClientRect().width;
  const strip = box.firstElementChild;
  if (room === 0 || !(strip instanceof HTMLElement)) return null;
  // Read before the strip is widened, since neither the gap nor `+N more`, which never shrinks,
  // changes with the strip's width: read after it, they would lay the page out once more.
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

/** The chip box or **Clear filters** a click starts watching, with its place among all chips
 *  and, where clicked there, among the panel's chips. The doc of `components/focus-place.ts`
 *  states the hand-off rule. */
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

/** Whether the bar's laid-out width is below 640 px, and whether the read that last found it turn
 *  narrow found that narrowing this tab's reader's own act (`narrowedByReader`), by the test the
 *  agent workspace reads of a loss (`lossCaused` in `features/agent-view/workspace-focus.ts`): a
 *  press or a key of theirs still armed in the bar (`pressMadeIn`), as a key that folds a column
 *  beside the bar arms one there (`armBarFor`), or the window answering an actual viewport
 *  resize, as a window resized or a device turned gives one. A viewport other than the one the
 *  `resize` listener last answered is a resize whose event is still to come. From that event on,
 *  the resize lasts until the bar is laid out at the new size, which a new observation of the bar
 *  reports even where the bar kept its width: a narrowing after that is no longer the window's.
 *  A box that changed size alone proves nothing: a sidebar another tab stores, or a live update,
 *  narrows the bar at the same viewport. A bar with no layout (as in a test DOM) is not narrow. */
function useNarrowBar(ref: RefObject<HTMLElement | null>): readonly [boolean, RefObject<boolean>] {
  const [narrow, setNarrow] = useState(false);
  const narrowedByReader = useRef(false);
  useLayoutEffect(() => {
    const bar = ref.current;
    if (bar === null) return;
    let wasNarrow = false;
    // The viewport the `resize` listener last answered.
    let width = window.innerWidth;
    let height = window.innerHeight;
    // The resize being answered: its watch on the bar (`onResize`), until it ends.
    let resizing: ResizeObserver | null = null;
    const read = () => {
      const drawn = bar.getBoundingClientRect().width;
      const next = drawn > 0 && drawn < NARROW_BELOW;
      if (next === wasNarrow) return;
      wasNarrow = next;
      if (next) {
        narrowedByReader.current =
          pressMadeIn(bar) ||
          resizing !== null ||
          window.innerWidth !== width ||
          window.innerHeight !== height;
      }
      setNarrow(next);
    };
    const finishResize = () => {
      resizing?.disconnect();
      resizing = null;
    };
    const onResize = () => {
      if (window.innerWidth === width && window.innerHeight === height) return;
      width = window.innerWidth;
      height = window.innerHeight;
      finishResize();
      if (typeof ResizeObserver === "undefined") return;
      const watch = new ResizeObserver(() => {
        read();
        if (resizing === watch) finishResize();
      });
      resizing = watch;
      watch.observe(bar);
    };
    read();
    window.addEventListener("resize", onResize);
    const sizes = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(read);
    sizes?.observe(bar);
    return () => {
      window.removeEventListener("resize", onResize);
      finishResize();
      sizes?.disconnect();
    };
  }, [ref]);
  return [narrow, narrowedByReader];
}

/** Arms the bar's hand-off (`armHandOff`) at the bar that holds `focused`, for a key of the
 *  reader's that folds a column beside the bar while one of its controls holds the focus: the
 *  shell's Shift+S and Shift+M (`app.tsx`). The narrowing that key makes is then their own act
 *  (`useNarrowBar`), and the action it moves into **More** hands its focus there. A page's
 *  landing that answers the reader's own act on a bar's action arms it too, where the bar's first
 *  layout can still move that action into **More** (`PrioritiesPage`'s landing of the first Add):
 *  the action hands its focus there as well (`ControlRow`). A focus outside every bar arms
 *  nothing. */
export function armBarFor(focused: Element | null): void {
  const bar = focused?.closest(`[data-control="${CONTROL.controlRow}"]`) ?? null;
  if (focused !== null && bar !== null) armHandOff(focused, bar);
}

/** Whether `action` stands in **More** at every width: kept there by the page, or a check item. */
function keptInMore(action: BarActionProps): boolean {
  return action.more === true || action.checked !== undefined;
}

/** Forgets the control `noted` holds once the focus leaves it, by `event`, the blur of a control
 *  of the bar: for another element, or for the page's body. A window that loses the focus blurs
 *  its control too, with no element the focus goes to, and leaves that control the document's
 *  focused element: it still holds the focus, and stays noted. React hears no blur fired while it
 *  commits, so a control a commit takes away is read after that commit instead (`ControlRow`'s
 *  hand-offs to **More**). */
function forgetOnBlur(noted: RefObject<Element | null>, event: FocusEvent): void {
  if (event.target !== noted.current) return;
  if (event.relatedTarget === null && document.activeElement === event.target) return;
  noted.current = null;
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
  /** The panel's accessible name, which is the name of the bar's control that opens it. */
  readonly label: string;
  /** What the panel draws above the row's first line: the Inbox's Answered by you. */
  readonly lead?: ReactNode;
}

export interface ControlRowProps<TData = unknown> {
  /** The page's actions, in its order: each a quiet button of the bar's line after its empty
   *  space, and an item of **More** where the page keeps it there (`more`, `checked`) and below
   *  640 px of the bar's width. */
  readonly actions?: readonly BarActionProps[];
  /** The chips of the narrowings that are on, in the bar's line after the trigger, behind one
   *  **+N more** where they do not fit, and at the top of the trigger's panel at every width. */
  readonly chips?: readonly FilterChip[];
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
 * The chips' hand-off watches each click with `useLeavingWatch` and lands the chip now at its
 * place, else the one before it, else the filter trigger (or the search box with no trigger);
 * **Clear filters** lands the trigger, under the rule in the doc of `components/focus-place.ts`.
 * A chip removed in `+N more`'s panel stays among that panel's chips while it stands, and each
 * landing uses `landWhole`; the trigger panel's chips have their own place (`PanelChips`).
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
 * the focus on the page with no scroll. An action of the line that holds the focus as the bar
 * narrows past 640 px, and so moves into **More**, hands the focus to **More**'s trigger, where
 * that action now is, where that narrowing was this tab's reader's own act (`useNarrowBar`): a
 * window resized, a device turned, or a press or a key of theirs in this tab, such as the key
 * that folds a column beside the bar (`armBarFor`), or where a page's landing that answers their
 * own act put the focus on the action as the bar first laid out narrow (`armBarFor` too). The
 * focus follows the action and lands on no other control. So does an open display menu that
 * moves into **More** (`narrowDisplayInMore`) while the focus is on its trigger or in its panel.
 * A sidebar another tab stores, or a live update, narrows the bar at the same viewport, and the
 * focus stays on the body with nothing scrolled; the module doc of `components/focus-place.ts`
 * states the rule. Neither moves a focus that is elsewhere as the bar narrows: one the reader
 * moved off the bar stays where they put it, and one a live update left on the body stays there,
 * whether the update took away the control outside the bar that held it or the action itself
 * while the bar kept its width.
 * **Clear filters**' own rule, the trigger, comes first wherever it sits. A control of a dialog, a
 * panel or a selection bar a page draws in a slot is that region's and none of the bar's, so the
 * bar hands its focus nowhere, and never to a control of the bar outside that region. In a
 * selection bar, the bar's own hand-off (`SelectionBar`) answers a loss the reader caused.
 */
export function ControlRow<TData = unknown>({
  actions = NO_ACTIONS,
  chips,
  className,
  clear,
  columns,
  display,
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
  const handOff = useLeavingWatch<HandOff>();
  // The box the chips and `+N more` share. The bar draws it in every layout except the phone
  // head, so a ref holds it while that line stands and a bar taken away sets no state as it goes.
  const boxRef = useRef<HTMLDivElement>(null);
  const moreRef = useRef<HTMLButtonElement>(null);
  const panelRef = useRef<HTMLDivElement>(null);
  const [layout, setLayout] = useState<LineLayout | null>(null);
  const [open, setOpen] = useState(false);
  // The action of the bar's line that holds the focus, noted as it takes the focus and forgotten
  // as the focus leaves it (`forgetOnBlur`), for the hand-off to **More** when the bar narrows and
  // the action moves there. The hand-off follows an action the focus is on as the bar narrows; a
  // focus the reader moved off the bar, or one a live update left on the body, is not moved.
  const focusedAction = useRef<Element | null>(null);
  // The display menu's control that holds the focus, its trigger or one in its panel, noted and
  // forgotten as the action is, for the same hand-off where the menu moves into **More**.
  const focusedDisplay = useRef<Element | null>(null);

  const [narrowBar, narrowedByReader] = useNarrowBar(rowRef);
  const inPhone = phone !== undefined;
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
  // On a phone the first line stands in the panel the bar's control opens (`phone`): the
  // panel's id, the control, the line while the panel is open, and whether it is.
  const optionsId = useId();
  const optionsRef = useRef<HTMLButtonElement>(null);
  const lineRef = useRef<HTMLDivElement>(null);
  const [optionsOpen, setOptionsOpen] = useState(false);
  // Where a hand-off that names the trigger lands: the row's (`triggerOf`), or on a phone the
  // trigger in the open panel, else the bar's control that opens it - never the search box the
  // bar holds, whose focus would raise a phone's keyboard the reader never asked for.
  const triggerNow = (): HTMLElement | null => {
    if (phone === undefined) return rowRef.current === null ? null : triggerOf(rowRef.current);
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
      const reading = readLine(box, moreRef.current, drawn);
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
  // A watched click whose chip has left lands its replacement after the commit; the doc of
  // `components/focus-place.ts` states the hand-off rule.
  useLayoutEffect(() => {
    const pending = handOff.held();
    if (pending === undefined || pending.from.isConnected) return;
    handOff.take();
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
  // focus goes to **More**'s trigger, where the action now is, only where that narrowing was this
  // tab's reader's own act (`narrowedByReader`); after any other narrowing it stays on the body.
  // The module doc of `components/focus-place.ts` states the rule. The hand-off follows an action
  // the focus is on as the bar narrows, and moves no other focus: a blur forgets the action as the
  // reader moves the focus off it (`forgetOnBlur`), and a commit that takes the action away while
  // the bar keeps its width - a live update's, which no blur tells of - forgets it here, so a
  // focus such an update left on the body stays there when the bar narrows later. So it reads
  // every commit, and it runs before the slots' hand-off below, which then finds the focus placed.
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
  // An open display menu whose trigger moves into **More** as the bar narrows closes with it -
  // its panel hung off a trigger that is gone, and opened again it would stand over **More**
  // unasked. The focus goes to **More**'s trigger, where the menu now is, only where the menu held
  // it as the bar narrowed, on its trigger or in its panel (`focusedDisplay`), and that narrowing
  // was this tab's reader's own act (`narrowedByReader`), by the action's rule above: a blur
  // forgets the menu's control as the reader moves the focus off it, and a commit that takes that
  // control away while the menu stays in the bar - a live update's - forgets it here, so a focus
  // such an update left on the body stays there as the menu moves.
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
  // A focused control a commit takes out of a slot hands the focus on too. Its check runs after
  // the chips' hand-off above, so that one's rule for Clear filters wins. On a
  // phone the first line's slots stand in the panel, which is the row's own line.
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
  // A blur forgets the action, or the display menu's control, that it takes the focus from: a
  // focus the reader moves off it is moved by no hand-off to **More**.
  const onBlur = (event: FocusEvent<HTMLDivElement>) => {
    forgetOnBlur(focusedAction, event);
    forgetOnBlur(focusedDisplay, event);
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

  // The box's own placeholder, drawn with no height and seen by nobody, is what keeps the slot
  // from narrowing past it: its width in the box's font - `text-sm`, and the 16 px `styles.css`
  // gives every field below 1280 px - with the box's own side padding and border, and the room a
  // hint takes at the box's end.
  const searchSlot =
    inPhone || search === undefined ? null : (
      <div className="flex flex-1 basis-64 flex-col" data-row-slot="">
        {search.placeholder === undefined ? null : (
          <span
            aria-hidden="true"
            className={`invisible h-0 border-x text-sm whitespace-pre max-xl:text-base ${controlSidePadding[size]} ${search.hint === undefined ? "" : SEARCH_HINT_ROOM} ${borderTransparent}`}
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
              {chips === undefined || chips.length === 0 ? null : (
                <PanelChips chips={chips} size={size} />
              )}
              {fields(close)}
            </>
          )}
        </PanelTrigger>
        {clearShown ? (
          // **Clear filters** watches its click through the commit and lands the trigger; the
          // doc of `components/focus-place.ts` states the hand-off rule.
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
  // The display menu, in its own place, or below 640 px as **More**'s first item. In its own place
  // it stands in a box of its own (`contents`), which hears the focus of its trigger and of its
  // panel - React hands the panel's up through the box from the body the panel is portalled to -
  // and notes it for the hand-off to **More** (`focusedDisplay`).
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
  const phoneBar = phone?.bar({
    main: mainAction,
    options: {
      "aria-controls": optionsOpen ? optionsId : undefined,
      "aria-expanded": optionsOpen,
      "aria-haspopup": "dialog",
      onClick: () => setOptionsOpen((was) => !was),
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

  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the focus and blur handlers only note which control of a slot holds the focus, for the hand-off when a commit takes that control away (`useFocusPlace`) and for the one to **More** as the bar narrows, and the capture handlers only arm that hand-off at a press inside the bar (`armOnPress`), so the bar needs no role of its own.
    <div
      className={className === undefined ? own : `${own} ${className}`}
      data-control={CONTROL.controlRow}
      {...ARM_ON_PRESS}
      onBlur={onBlur}
      onFocus={onFocus}
      ref={rowRef}
    >
      {phone === undefined ? (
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
          {phone.lead}
          {/* The row's first line, one control under another: the row's own line, which stands
              here while the panel is open, and no second control row, so it carries no row's
              mark; the row counts a focus in it as one in its slots (`lineRef`). */}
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
