import {
  type KeyboardEvent,
  type ReactNode,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { PANEL_ATTRIBUTE } from "../features/shell/keymap";
import { inputMethodKey } from "../hooks/inputMethodKey";
import {
  bgTransparent,
  cardHoverBorder,
  focusBorder,
  focusWithinBorder,
  pageFailedText,
  pageHairBorder,
  pageMarkBg,
  pagePaneBg,
  pagePaperBg,
  pageRowHoverBg,
  selectedCardBg,
  selectedCardBorder,
  textSecondaryOnSurfaceMuted,
} from "../theme/classes";
import {
  borderDefault,
  borderStrong,
  card,
  dangerText,
  focusVisibleRing,
  inputClasses,
  linkText,
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
  surfaceMutedBg,
  textMutedOnSurface,
  textMutedOnSurfaceMuted,
  textSecondaryOnCanvas,
  textSecondaryOnSurface,
} from "../theme/shell-classes";
import { AnchoredPanel, type PanelDismissal, scrollToShow, shownSpan } from "./AnchoredPanel";
import {
  type ControlName,
  type PageControlSize,
  paddingOf,
  pageControlPadding,
} from "./control-names";
import { ChevronIcon } from "./DisclosureToggle";
import {
  FIELD_CHOICE,
  FIELD_NOTE,
  FieldMark,
  FieldNote,
  FieldRowFace,
  FieldValue,
  fieldRowClass,
} from "./field-list";
import { focusableIn, focusLost } from "./focus-place";
import { heldPress } from "./held-press";
import { SearchBox } from "./SearchBox";
import { TruncatedText } from "./TruncatedText";
import { useTooltips } from "./tooltips";

/** The control that follows `anchor` in the page's Tab order (`formFilter`), or undefined where
 *  none does. A panel portalled to the body is no part of the page there: neither the panel, nor
 *  its own two Tab stops, which stand right under the body beside it (`AnchoredPanel`). */
function nextAfter(anchor: HTMLElement | null): HTMLElement | undefined {
  if (anchor === null) return undefined;
  return focusableIn(document.body).find(
    (control) =>
      (anchor.compareDocumentPosition(control) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0 &&
      !anchor.contains(control) &&
      control.parentElement !== document.body &&
      control.closest(`[${PANEL_ATTRIBUTE}]`) === null
  );
}

function fold(value: string | undefined): string {
  return (value ?? "").trim().toLocaleLowerCase();
}

/** What an open keeps shown whole (`MultiSelect`'s `opening`): a single pick's option it starts
 *  on, under the search it starts with, from the open until the reader moves on in the list or it
 *  closes; the rows it last looked for that option among, each by its value and the text it draws
 *  (`among`), null before the commit that draws that search; and what watches the list's box for a
 *  change of its size (`resized`), null until the open's effects have run. */
interface Opening {
  among: readonly string[] | null;
  readonly query: string;
  resized: ResizeObserver | null;
  readonly value: string;
}

/** Ends what an open keeps shown whole (`Opening`), and stops watching the list's box for it. */
function letGo(opening: { current: Opening | null }): void {
  opening.current?.resized?.disconnect();
  opening.current = null;
}

/** What four changes of the reader's wait for before the list marks active an option it shows
 *  whole (`MultiSelect`'s `awaiting`): the commit that draws the search they typed in its text
 *  box, or the empty search a multi-select's Create row starts (`query`); for the value a
 *  multi-select's Enter or press ticked or unticked (`value`), the commit in which the host's pick
 *  holds that value otherwise than it did at the press (`picked`), with whether a pointer pressed
 *  its row (`pointer`), which scrolls nothing; or, for a multi-select's Clear, the commit in which
 *  the host's pick holds no value (`cleared`). No other change waits. */
type Awaiting =
  | { readonly query: string }
  | { readonly picked: boolean; readonly pointer: boolean; readonly value: string }
  | { readonly cleared: true };

/** What closed the list, which `onOpenChange` hands its host with the close: a single pick's
 *  pick, its trigger pressed again, or what dismisses the panel it stands in - Escape, Tab or
 *  Shift+Tab, a press outside it, its trigger gone, a dialog opening over it (`PanelDismissal`). */
export type ListClosing = PanelDismissal | "pick" | "trigger";

/** `data-*` attributes a host writes on the list's own elements, for its own code to find
 *  them by: the trigger, and the text box, which the list portals out of the host's tree. */
export interface ListMarks {
  readonly search?: Readonly<Record<`data-${string}`, string>>;
  readonly trigger?: Readonly<Record<`data-${string}`, string>>;
}

/**
 * Each colour the picker draws inside `NoTooltips`, the new issue page's, by the role `main`'s
 * colour has: the trigger is the page's header control (its rule and muted words on the
 * paper); the popover is the page's menu (the prototype's `#menu`: the hairline rule on the
 * paper), whose rows are its items, in the ink with the mark grey under the pointer and on the
 * active row; an empty list is quiet words, a refusal the failed red, and Clear the page's pane
 * with muted words. A detail is muted words too, not quiet ones: it is drawn on its row's mark
 * grey under the pointer and on the active row, where the quiet grey reads 4.11:1 in the light
 * scheme, under the 4.5:1 its words need. The search box keeps `main`'s focus rule, the one
 * focus indicator of the application.
 *
 * They stand in this table, not beside `main`'s classes, because `theme/text-on-background.test.ts`
 * pairs each text class with the nearest enclosing ground of the same file across both branches
 * of a ternary: a page colour written beside `main`'s would pair `main`'s words with the page's
 * paper and the page's words with `main`'s card. Each pair here is one `theme/classes.ts`
 * registers for the page, which `shared-controls.tooltips.test.tsx` holds.
 */
const ON_PAGE = {
  checkbox: pageHairBorder,
  clear: `${pagePaneBg} ${pageMutedText}`,
  detail: pageMutedText,
  empty: pageQuietText,
  failure: `${pageLineBorder} ${pageFailedText}`,
  panel: `${pageHairBorder} ${pagePaperBg}`,
  search: `${pageHairBorder} ${pagePaperBg} ${pageInkText} placeholder:text-page-quiet ${focusBorder}`,
  trigger: `min-h-11 rounded-lg border px-3 py-2 text-sm font-semibold ${pageLineBorder} ${pagePaperBg} ${pageMutedText}`,
  /** The trigger at the page's control height (`size="page"`), which `pageControlPadding` sizes. */
  pageTrigger: `rounded-lg border text-sm font-semibold ${pageLineBorder} ${pagePaperBg} ${pageMutedText}`,
} as const;

/** The trigger's look: the host's own (`triggerClassName`), with the room `size` names put
 *  before it where the host passes one; else `main`'s, at `size`'s room or the comfortable one;
 *  else, inside `NoTooltips`, the page's, at the page's control height (`size="page"`) or at its
 *  own 44 px. */
function triggerLook(
  own: string | undefined,
  tooltips: boolean,
  size: PageControlSize | undefined
): string {
  if (own !== undefined) return size === undefined ? own : `${paddingOf(size)} ${own}`;
  if (tooltips) {
    return `rounded-lg border text-sm font-semibold ${paddingOf(size ?? "comfortable")} ${borderDefault} ${surfaceMutedBg} ${textSecondaryOnCanvas}`;
  }
  if (size === "page") return `${pageControlPadding} ${ON_PAGE.pageTrigger}`;
  return ON_PAGE.trigger;
}

/** The text box's look: inline, a line over a rule; in the popover, at the page's control height
 *  (`atPageHeight`) or at its own 44 px, in `main`'s colours or the page's. */
function searchLook(inline: boolean, atPageHeight: boolean, tooltips: boolean): string {
  if (inline) {
    return `bar-control block w-full border-b text-sm outline-none ${bgTransparent} ${borderStrong} ${focusBorder}`;
  }
  if (atPageHeight) {
    return `block w-full rounded-lg py-1 text-sm outline-none ${pageControlPadding} ${tooltips ? inputClasses(true) : ON_PAGE.search}`;
  }
  return `block min-h-11 w-full rounded-lg px-3 py-2 text-sm outline-none ${tooltips ? inputClasses(true) : ON_PAGE.search}`;
}

interface SharedProps {
  /** Trigger content. A multi-select's defaults to the label with the selection count
   *  (`Labels · 2`), a single pick's to the picked value's row text, else to the label. */
  readonly children?: ReactNode;
  /** Whether the trigger ends in a chevron, as it does by default: the sign a sighted reader
   *  reads that the trigger opens a list (`aria-haspopup` tells a screen reader alone), with
   *  the trigger's text in front of it ending in an ellipsis where the trigger is too narrow for
   *  it. A trigger whose children are a look of their own passes `false` and draws them as they
   *  are: the tinted badge an ask card's hand-on and the issue header's Assignee show
   *  (`badge-select.ts`), each of which replaced a badge over an invisible select, and a table
   *  header's funnel, whose text-filter twin is a `PanelTrigger` that draws none either. */
  readonly chevron?: boolean;
  /** The text of the row `onCreate` adds for a search that matches no option, drawn from the
   *  typed value. Defaults to `Create "<value>"`. */
  readonly createLabel?: (value: string) => string;
  readonly disabled?: boolean;
  /** A row drawn first in the list that names a value no pick can take, as a `<select>` lists
   *  an `<option disabled>` in its open list and lets no pick take it: the ask card's hand-on
   *  lists Nobody so (`AskHandOn`), as the native select it replaced did. The row is held
   *  (`aria-disabled`, in the words of the empty message), and a press of it picks nothing,
   *  keeps the focus where it is and leaves the list open; it is never the active option, so the
   *  arrows pass it by and Enter never takes it. The search narrows it by its words as it
   *  narrows an option, and it is marked selected while the pick holds its value, as a select
   *  whose value is that option's shows it picked. */
  readonly disabledOption?: { readonly label: string; readonly value: string };
  /** Which control of the vocabulary this is, written into the trigger's `data-control`: a
   *  column filter is a multi-select under its own name, while a multi-select a page draws for
   *  itself is a part of the vocabulary rather than one of its controls, and carries nothing. */
  readonly control?: ControlName;
  /** The trigger is busy with what the last close committed: it stays focusable, and says so
   *  rather than looking actionable and doing nothing. */
  readonly ariaDisabled?: boolean;
  /** Shown under the list, e.g. a host's validation message for a rejected `onCreate`, or a pick
   *  the host refused. Its words are announced as they appear (`role="alert"`, as `QueryError`
   *  and the selection bar say a refusal), and the text box names them as its description while
   *  they stand. */
  readonly error?: string | null;
  /** Keep the error with the sticky search head instead of below the options. Off by default.
   *  The head's measured height then also bounds keyboard option reveal. */
  readonly errorAtHead?: boolean;
  /** Shown in place of the list when nothing is left to choose or nothing matches the search. A
   *  single pick shows it over its `onCreate` row too: that row takes the typed value as it is,
   *  and the message says no option holds it. */
  readonly emptyMessage: string;
  /** Whether opening moves the focus into the text box, as it does by default. A host that
   *  opens the list before its options have come passes `false`, and hands the focus in itself
   *  once they have. Read as the list opens. */
  readonly focusOnOpen?: boolean;
  /** The list as the filter of a form it stands in, as Threads' New thread chooser draws it
   *  (dispatch://INFRA-6935, spec R4): its text box is the shared `SearchBox`, holding the same
   *  keys; Tab in it closes the list and hands the focus on to the control that follows the
   *  trigger in the page, where the form goes on, in place of back to the trigger; and a single
   *  pick that draws avatars draws its picked row's mark at the row's end. None by default: the
   *  text box is the list's own, Tab goes back to the trigger, and avatars take the mark's place. */
  readonly formFilter?: boolean;
  /** How the trigger is drawn: its own look by default (`triggerClassName`, else the page's), or
   *  a row of a field list (`field`, `field-list.tsx`; the panels design, 4.2): the label on its
   *  track, what the pick holds on the value track - `children` where the host gives them, else
   *  the picked values' words (`FieldValue`), "Any" while nothing is picked - and the chevron on
   *  the mark track, at the bar's height. A field row's Down and Up are its list's (it walks the
   *  rows, `walkFieldList`), so the closed list opens on Enter, Space, Right or a typed
   *  character. */
  readonly look?: "field" | "trigger";
  /** The concept the control picks from: the default trigger text, `Clear <label>`, the
   *  listbox's accessible name, and the start of a single pick's trigger's accessible name. */
  readonly label: string;
  /** Marks the host's own code finds the trigger and the text box by. */
  readonly marks?: ListMarks;
  /** The trigger pressed, a pick or a dismissal: `true` to open, `false` with what closed it. */
  readonly onOpenChange: (open: boolean, closedBy?: ListClosing) => void;
  /** Every keystroke in the search input, so a host can drop a message it showed for the
   *  previous query (a rejected create). */
  readonly onQueryChange?: (query: string) => void;
  /** The focus arriving on the trigger from outside the list, with the element it came from
   *  (the focus event's `relatedTarget`, null where it came from nowhere): a host that keeps
   *  where the reader came from, for a way back there, records it here. The list handing the
   *  focus back to its trigger is no arrival and calls nothing: a pick, Escape, Tab, or a press
   *  of the trigger while the list is open. So the record outlives the reader's use of the list. */
  readonly onTriggerFocus?: (from: Element | null) => void;
  readonly open: boolean;
  /** The values the host stores (URL keys, label strings) in list order. */
  readonly options: readonly string[];
  /** Row text for a value, or `undefined` for a value the host has no text for, which then
   *  reads as itself; the search matches this text, and a single pick's trigger shows it for the
   *  picked value. Defaults to the value itself. */
  readonly optionLabel?: (value: string) => string | undefined;
  /** Optional presentation of a label in its row and chosen trigger. `optionLabel` remains the
   *  string used for filtering, tooltips and accessible names. */
  readonly renderOptionLabel?: (label: string) => ReactNode;
  /** Muted text at the end of a value's row, such as how many items carry it, or `undefined`
   *  for a row with no detail at all. The row's accessible name reads it after the label and a
   *  comma ("api, 3"), never run together. */
  readonly optionDetail?: (value: string) => string | undefined;
  /** An avatar for a value - the agent's square or emoji a host draws - at the start of its row,
   *  on the trigger's edge, and on the trigger itself before a single pick's picked words. A
   *  single pick that draws avatars draws no mark column; its pick is the row `aria-selected`,
   *  the row it opens on. Each avatar is hidden from a screen reader, which reads the row's and
   *  the trigger's words. None by default: Threads' New thread chooser draws its agents' avatars
   *  (dispatch://INFRA-6935, content NEW-9 and O7). */
  readonly optionAvatar?: (value: string) => ReactNode;
  /** What the row's accessible name says in place of `optionDetail`'s text, such as "3 PRs" for
   *  a bare count, or `undefined` for that text itself, which is what it says by default. A row
   *  both answer `undefined` for draws no detail and is named by its label alone. */
  readonly optionDetailLabel?: (value: string) => string | undefined;
  /** A press that reads again what the list failed to read, drawn under `error` as a quiet row
   *  (`Retry`): the Inbox's people read. None where the host offers none. */
  readonly onRetry?: () => void;
  /** The text box's current value was refused, rather than the list or one of its picks. */
  readonly searchInvalid?: boolean;
  /** Where the open list stands: `popover`, the default, a panel portalled over the page under
   *  the trigger (`AnchoredPanel`); or `inline`, in the flow right under the trigger, inside the
   *  panel the host draws it in, which grows downward and moves nothing above the open field
   *  (the panels design, 4.4). Inline, Escape or Left in the list closes it with the focus back
   *  on its trigger, and the panel around it stays open; the host's panel owns every other way
   *  out of it. At most seven choices show, and a longer list scrolls in itself. At the page size,
   *  the search, choices and Clear keep separate 44 px layout cells wherever a coarse pointer is
   *  available, so their invisible press targets never overlap the next control. */
  readonly placement?: "inline" | "popover";
  readonly searchLabel: string;
  /** Whether the list holds a text box that narrows it, as it does by default. `false` for a
   *  fixed vocabulary short enough to read whole - the Inbox's Priority, Urgency and Type, five
   *  values each (the panels design, F9) - where the listbox itself takes the focus and the keys:
   *  the arrows walk the options, and Space or Enter ticks or unticks the active one. */
  readonly searchable?: boolean;
  /** Visible hint when the search label does not describe the format of a typed value. */
  readonly searchPlaceholder?: string;
  /** The open panel's width from its host: as wide as the trigger, at most `max` px, and never
   *  wider than the window less 16 px. None by default, where the panel is 256 px wide. Threads'
   *  New thread chooser passes 560 (dispatch://INFRA-6935, content NEW-4 and O5). */
  readonly panelWidth?: { readonly max: number };
  /** Preferred open height in pixels, including the search and any notice, even with no options.
   *  The existing panel placement can still cap it to the available viewport space. Unset, the
   *  panel sizes to its contents as before. */
  readonly panelHeight?: { readonly desktop: number; readonly phone: number };
  /** How much room the trigger takes (`controlPadding`): the page's size, which the page passes.
   *  The default trigger outside `NoTooltips` takes the comfortable size where none is passed. A
   *  `triggerClassName` draws a host's own look, and the size passed with it is added to it, so a
   *  host's trigger is sized as the page's other controls are; one passed without a size keeps
   *  the room it writes itself. The new issue page's control height (`page`, `PageControlSize`)
   *  sizes the trigger inside `NoTooltips` too, and the text box and the rows with it: 36 px
   *  below 768 px or with a coarse pointer, and 28 px on a fine-pointer desktop, each with its
   *  44 px press square. Threads' New thread chooser takes it (content U8, O6 and O13). */
  readonly size?: PageControlSize;
  /** A multi-select trigger's accessible name in place of its text; a single pick's trigger's
   *  name starts with it in place of `label`, before what the trigger shows. */
  readonly triggerAriaLabel?: string;
  readonly triggerClassName?: string;
  /** The id of an element whose words describe the trigger (`aria-describedby`), heard after its
   *  name: words the trigger does not show, as the priority's "P0, from ACME-1" for a level it
   *  inherits, whose badge shows P0 alone (`PriorityControl.tsx`). */
  readonly triggerDescribedBy?: string;
  /** Classes for the element that holds the trigger's text, beside the chevron: where a trigger
   *  stands in a `<select>`'s place and has to take its box, the text's line is the place to
   *  say so (`features/settings/classes.ts`, `settingsListText`). A single pick with no chevron
   *  holds its host's children in that element alone, which is a block by default: a host whose
   *  children are a look of their own laid out in a row passes its layout here, so the words in
   *  them stand where the trigger centres them rather than on that block's own line
   *  (`design-controls.tsx`'s `dsGhostTriggerFace`). */
  readonly triggerTextClassName?: string;
  /** The `title` of the element that holds the trigger's text, beside the chevron, in place of
   *  a single pick's picked row text: for a host whose children mean more than that row says, as
   *  the issue header's Repository badge names the repository an issue inherits where its picked
   *  row reads Inherit. An empty string shows no tooltip. */
  readonly triggerTitle?: string;
}

/** Any number of values: a row ticks or unticks its value, and a `Clear` foot empties them. */
interface MultipleProps extends SharedProps {
  readonly mode?: "multiple";
  readonly onChange: (selected: string[]) => void;
  /** Enables the `createLabel` row for a search that matches no option, which adds the typed
   *  value. */
  readonly onCreate?: (value: string) => void;
  readonly selected: readonly string[];
}

/** One value: a pick hands it to `onPick`, closes the list and puts the focus on the trigger. */
interface SingleProps extends SharedProps {
  readonly mode: "single";
  /** Enables the `createLabel` row for a search that matches no option, which hands the typed
   *  value, trimmed, to the host: `true` takes it, and the list closes as a pick does; `false`
   *  refuses it, and the list stays open with the text in its box. */
  readonly onCreate?: (value: string) => boolean;
  readonly onPick: (value: string) => void;
  /** The value picked now, which the list marks selected and the trigger shows; absent while
   *  the host holds none. */
  readonly value?: string;
}

export type MultiSelectProps = MultipleProps | SingleProps;

/**
 * The one searchable list a reader picks from: a trigger button and a portalled popover holding
 * a `combobox` search input that narrows the listbox under it. Arrow keys move the active option
 * and Enter takes it; Escape and Tab close with nothing taken, an outside pointer press closes
 * too, and closing returns the focus to the trigger from the list it closed (a focus the reader
 * or the host has put somewhere else stays there). The host owns `open`, so it can stage a draft
 * on open and commit on close, and every close tells it what closed the list (`ListClosing`).
 *
 * By default it picks many: the listbox is `aria-multiselectable`, a row (or Enter) ticks or
 * unticks its value in the checkbox drawn beside it, `onCreate` adds a row for a search that
 * matches no option, and a `Clear` foot empties the selection. `mode="single"` picks one: the
 * rows are plain options, the picked one `aria-selected` and marked, and a pick hands its one
 * value to `onPick`, closes the list and returns the focus to the trigger. Its `onCreate` row
 * hands a typed value no option holds to the host, which takes it, and the list closes as a pick
 * does, or refuses it, and the list stays open with the text in its box. It opens with its
 * picked value active, as a `<select>` and the WAI-ARIA select-only combobox do, so Enter there
 * keeps the value and the arrows move on from it; Escape picks nothing, changes no value and
 * returns the focus to the trigger. Its trigger is named for the list (`label`) and then for what
 * it shows, so the words a reader sees on it are in its name and a screen reader hears the list
 * and the value staged in it, as a `<select>` reads. While the list is open the trigger
 * names the panel holding it (`aria-controls`), the text box and the listbox both. The trigger
 * ends in a chevron, as a `<select>` ends in its arrow, unless its host draws a look of its own
 * (`chevron`). A host can list first a row no pick takes (`disabledOption`), as a `<select>`
 * lists an `<option disabled>`.
 *
 * A multi-select's `Clear` foot comes with the first value picked and keeps its room until the
 * list closes: with nothing picked, its Clear is held and says that nothing is picked.
 *
 * The closed trigger opens the list on the keys the WAI-ARIA select-only combobox opens it on:
 * Enter and Space, which press it, ArrowDown and ArrowUp, with Alt or without, and a typed
 * character, which goes into the text box and narrows the list by it.
 */
export function MultiSelect(props: MultiSelectProps): ReactNode {
  const {
    ariaDisabled = false,
    children,
    chevron = true,
    control,
    createLabel = (value: string) => `Create "${value}"`,
    disabled = false,
    disabledOption,
    emptyMessage,
    error = null,
    errorAtHead = false,
    focusOnOpen = true,
    formFilter = false,
    label,
    look = "trigger",
    marks,
    onOpenChange,
    onQueryChange,
    onTriggerFocus,
    open,
    options,
    optionAvatar,
    optionDetail,
    optionDetailLabel,
    optionLabel = (value: string) => value,
    onRetry,
    panelWidth,
    panelHeight,
    renderOptionLabel,
    placement = "popover",
    searchable = true,
    searchInvalid,
    searchLabel,
    searchPlaceholder = searchLabel,
    size,
    triggerAriaLabel,
    triggerClassName,
    triggerDescribedBy,
    triggerTextClassName = "",
    triggerTitle,
  } = props;
  const single = props.mode === "single";
  const inline = placement === "inline";
  const field = look === "field";
  // What is picked now, a single pick's value as a list of one, so both modes read it alike.
  const selected =
    props.mode !== "single" ? props.selected : props.value === undefined ? [] : [props.value];
  const id = useId();
  const panelId = `${id}-panel`;
  const tooltips = useTooltips();
  // The page's control height (`size="page"`), for the text box and the rows, as the trigger
  // takes it (`triggerLook`).
  const atPageHeight = size === "page";
  const trigger = triggerLook(triggerClassName, tooltips, size);
  const listboxId = `${id}-options`;
  const errorId = `${id}-error`;
  const nameId = `${id}-name`;
  const searchId = `${id}-search`;
  const shownId = `${id}-shown`;
  const optionId = (value: string) => `${id}-option-${encodeURIComponent(value)}`;
  const [query, setQuery] = useState("");
  // The option marked active: undefined while none is marked, which leaves the first row active,
  // and null where a pointer's press left no option whole in sight to mark (`awaiting`), which
  // leaves no row active until an arrow or a word typed marks one.
  const [activeValue, setActiveValue] = useState<string | null | undefined>(undefined);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const inputRef = useRef<HTMLInputElement>(null);
  // The listbox, which takes the focus and the keys where the list holds no text box
  // (`searchable`), and the inline list's own box (`placement`).
  const listboxRef = useRef<HTMLDivElement>(null);
  const inlineRef = useRef<HTMLDivElement>(null);
  // What takes the keys while the list is open: its text box, or the listbox where it has none.
  const focusKeys = () => (searchable ? inputRef.current : listboxRef.current)?.focus();
  const wasOpen = useRef(false);
  // What an open reads of this render: the value it starts on.
  const opensOn = useRef<string | undefined>(undefined);
  // What the next open puts in the text box: the character typed on the closed trigger, if any.
  const opensWith = useRef("");
  // What an open keeps shown whole (`Opening`), null while it keeps nothing.
  const opening = useRef<Opening | null>(null);
  // What a change of the reader's that `Awaiting` names waits for before the list shows its
  // active option whole, null while none waits.
  const awaiting = useRef<Awaiting | null>(null);

  const searchText = query.trim();
  const needle = fold(searchText);
  // A host's label function can answer nothing for a value it does not know — a `?status=` of
  // another deploy, say — and a value with no label is still an option, read as itself.
  const labelOf = (option: string) => optionLabel(option) ?? option;
  // The rows exist only in the open panel, so a closed list narrows nothing.
  const visibleOptions = open
    ? options.filter((option) => fold(labelOf(option)).includes(needle))
    : [];
  const visibleDisabledOption =
    open && disabledOption !== undefined && fold(disabledOption.label).includes(needle)
      ? disabledOption
      : undefined;
  // A search that names an option, by its value or by the text its row shows, creates nothing.
  const createValue =
    open &&
    props.onCreate !== undefined &&
    searchText !== "" &&
    !options.some((option) => fold(option) === needle || fold(labelOf(option)) === needle)
      ? searchText
      : undefined;
  const rows = createValue === undefined ? visibleOptions : [...visibleOptions, createValue];
  const activeRow =
    activeValue === null
      ? undefined
      : activeValue !== undefined && rows.includes(activeValue)
        ? activeValue
        : rows[0];
  // The empty message stays out while any option is drawn, even one no pick takes. A
  // multi-select's create row stands in its place, since it adds an option; a single pick's row
  // takes the typed value as it is, so the message stays over it.
  const showsEmpty =
    visibleOptions.length === 0 &&
    visibleDisabledOption === undefined &&
    (single || createValue === undefined);

  // What the reader picked, compared as the server compares a label: a URL that lower-cased
  // `Epic` still ticks the option the project spells `Epic`, and ticking it again removes it
  // rather than adding a second spelling.
  const isPicked = (value: string) => selected.some((current) => fold(current) === fold(value));
  // A single pick opens on the option its value picks - in the option's own spelling, which is
  // the one the arrows find in the list - or on the value itself while no option has come yet.
  // Only the render that opens the list reads it.
  opensOn.current =
    open && props.mode === "single" ? (options.find(isPicked) ?? props.value) : undefined;
  // A single pick puts the focus on the trigger before it hands the value over, so a pick that
  // takes the trigger away - the search bar's Project list, gone once its narrowing is on - takes
  // it from the trigger's own place, from which the panel around it hands the focus on
  // (`useFocusPlace`), rather than from a list portalled outside that panel. A multi-select's pick
  // waits for the host's answer (`awaiting`), with whether a pointer pressed the row (`pointer`).
  const choose = (value: string, pointer: boolean) => {
    setActiveValue(value);
    if (props.mode === "single") {
      onOpenChange(false, "pick");
      triggerRef.current?.focus();
      props.onPick(value);
      return;
    }
    const picked = isPicked(value);
    awaiting.current = { picked, pointer, value };
    props.onChange(
      picked ? selected.filter((current) => fold(current) !== fold(value)) : [...selected, value]
    );
  };
  // A multi-select's row adds the typed value and starts a fresh search, which shows the option
  // it then marks active whole once it is drawn (`awaiting`). A single pick's row hands it to the
  // host, which answers whether it took it: taken, the list closes as a pick does; refused, the
  // list stays open with the text in its box for the reader to correct.
  const create = (value: string) => {
    setActiveValue(value);
    if (props.mode !== "single") {
      props.onCreate?.(value);
      setQuery("");
      awaiting.current = { query: "" };
    } else if (props.onCreate?.(value) === true) {
      onOpenChange(false, "pick");
      triggerRef.current?.focus();
    }
  };

  // Opening starts a fresh search on the value a single pick holds, with the character typed on
  // the closed trigger in the text box, if one opened it, before the open paints: the search the
  // list last closed on would otherwise narrow the rows its first frame draws. The option it
  // starts on is then kept shown whole (`opening`) until the close ends that, and the panel hands
  // the focus to the search unless the host hands it in itself (`focusOnOpen`). The close ends
  // what a change of the reader's waits for too (`awaiting`), so the next open scrolls nothing
  // for it.
  useLayoutEffect(() => {
    if (!open) {
      letGo(opening);
      awaiting.current = null;
      return;
    }
    const value = opensOn.current;
    setQuery(opensWith.current);
    setActiveValue(value);
    opening.current =
      value === undefined ? null : { among: null, query: opensWith.current, resized: null, value };
    opensWith.current = "";
  }, [open]);
  // Closing returns the focus to the trigger when the close left it nowhere - the list that held
  // it is gone - and leaves a focus that is somewhere. A focus still on the text box the close
  // took away is nowhere (`focusLost`): an engine that moves the focus off a removed element only
  // at its next rendering update still names the box focused when this effect runs, before that
  // update, and a Tab out of the box would otherwise leave the focus there, to fall onto the page,
  // rather than on the trigger. A press outside moves the focus after this runs, so the focus ends
  // where that press put it.
  useEffect(() => {
    if (!open && wasOpen.current && focusLost()) triggerRef.current?.focus();
    wasOpen.current = open;
  }, [open]);
  // An inline list stands in the host's own panel rather than in an anchored one of its own,
  // which would hand the focus in as it opens: it takes the focus itself, on the text box or, in
  // a list with none, on the listbox (`focusKeys`), unless the host hands it in (`focusOnOpen`).
  // biome-ignore lint/correctness/useExhaustiveDependencies: `focusKeys` reads refs alone; the open is what this answers.
  useLayoutEffect(() => {
    if (open && inline && focusOnOpen) focusKeys();
  }, [open]);
  // Escape in an inline list closes the list alone, with the focus back on its trigger, and the
  // panel around it stays open (the panels design, 7): heard on the window's capture, before the
  // panel's own Escape on the document's, and stopped there. Escape on the trigger itself is the
  // panel's, which it closes. An input method's Escape is the method's (`inputMethodKey`).
  useEffect(() => {
    if (!open || !inline) return;
    const closeOnEscape = (event: globalThis.KeyboardEvent) => {
      if (event.key !== "Escape" || inputMethodKey(event)) return;
      const target = event.target;
      if (!(target instanceof Node) || inlineRef.current?.contains(target) !== true) return;
      event.preventDefault();
      event.stopPropagation();
      triggerRef.current?.focus();
      onOpenChange(false, "escape");
    };
    window.addEventListener("keydown", closeOnEscape, true);
    return () => window.removeEventListener("keydown", closeOnEscape, true);
  }, [inline, onOpenChange, open]);

  // ArrowDown and ArrowUp, with Alt or without, open the closed list as a click does. A typed
  // character opens it with that character in the text box, and the caret after it. The key's
  // own typing is cancelled, so the character is not typed a second time into the text box the
  // focus moves to. Space is left to the button, which opens the list with an empty search. A
  // disabled or busy trigger opens on none of these keys, and a key held with Ctrl or Meta is
  // the browser's.
  const handleTriggerKeyDown = (event: KeyboardEvent<HTMLButtonElement>) => {
    if (open || disabled || ariaDisabled || event.ctrlKey || event.metaKey) return;
    // A field row's Down and Up walk the rows of its list (`walkFieldList`); Right opens it.
    const arrow = field
      ? event.key === "ArrowRight"
      : event.key === "ArrowDown" || event.key === "ArrowUp";
    const typed = searchable && !event.altKey && event.key.length === 1 && event.key !== " ";
    if (!arrow && !typed) return;
    event.preventDefault();
    if (typed) {
      opensWith.current = event.key;
      onQueryChange?.(event.key);
    }
    onOpenChange(true);
  };

  // Every row, the Create row and Clear are buttons, so the focus can reach one, as a screen
  // reader's cursor puts it there, and a press of each can take that focus to the body, where
  // Escape no longer reaches the popover. A press of Clear or of the Create row that holds the
  // focus gives it to the search box at the press itself, before the press acts, so the move does
  // not depend on when the host applies the press. Clear stays as the pick empties, held and saying
  // that nothing is picked (below), with nothing more for the reader to do there. A multi-select's
  // Create row goes as its value is made and the search empties. A single pick's Create row goes
  // with the list where the host takes the value, and the focus goes on to the trigger. Where the
  // host refuses the value, the Create row stays, and the focus stays in the search box, where the
  // reader corrects the text. A row's press need not take the row away. It can move the row, since
  // a host can order the rows by the pick (`IssueLabels`, `ComponentPicker`), but a row the press
  // only moves keeps its focus: as React ends a commit that took the focus away, it focuses again
  // the element that held it before, where that element is still on the page (react-dom's
  // `flushMutationEffects`). A row the press takes off the page loses the focus, as in Details a
  // label only the open draft holds does as the reader unpicks it: `IssueLabels` lists the draft's
  // labels with the issue's and the project's, so that label is listed only while the draft holds
  // it. So a press of a row that holds the focus only notes it, with whether the host's pick held
  // its value, and waits for the commit that answers the press: the one in which the host's pick
  // holds that value otherwise. That commit can come after the press's own, since a host applies a
  // pick in its own time: the Inbox's Filter panel applies it through the address, and its Project
  // list draws a project no row carries only while the address names it, so the commit that
  // answers the unpick of that project takes its row away. The commit that answers the press gives
  // the search box the focus only where the focus is lost then (`focusLost`): on the body, or still
  // on the removed row in an engine that moves the focus off a removed element only at its next
  // rendering update. A panel the list stands in leaves that loss to the list (`useFocusPlace`). A
  // press the host's pick does not answer, as where the host keeps its pick, answers nothing: the
  // next press of a row or the close ends its wait. A pointer press focuses none of them
  // (`onMouseDown` below), and leaves the focus where it is. A row or a Create row the options take
  // away holds no press, and its focus stays on the page's body, as for every change the reader did
  // not make. A popover that closes takes the search box along, and the close above gives the focus
  // back to the trigger instead.
  const focusSearchFirst = (event: { readonly currentTarget: EventTarget }) => {
    if (event.currentTarget === document.activeElement) focusKeys();
  };
  // The press of a row that held the focus, by the row's value, with whether the host's pick held
  // that value at the press, until the commit that answers it; null while no such press waits.
  const focusedPress = useRef<{ readonly picked: boolean; readonly value: string } | null>(null);
  const noteFocusedRow = (event: { readonly currentTarget: EventTarget }, value: string) => {
    focusedPress.current =
      event.currentTarget === document.activeElement ? { picked: isPicked(value), value } : null;
  };
  useEffect(() => {
    const pressed = focusedPress.current;
    if (pressed === null) return;
    if (!open) {
      focusedPress.current = null;
      return;
    }
    if (isPicked(pressed.value) === pressed.picked) return;
    focusedPress.current = null;
    if (focusLost()) focusKeys();
  });

  // Whether this open draws the Clear foot: a multi-select draws it once its pick holds a value,
  // and keeps it, with its room, until the list closes. A foot drawn only while a value is picked
  // goes with the last value unticked, the box grows shorter and the browser clamps its scroll: a
  // pointer untick at the end of the project List's Labels filter scrolled it from 716 to 655 px,
  // and the row under the pointer became the one above the row pressed. With nothing picked its
  // Clear is held, `aria-disabled` and never `disabled`, so a focus on it stays, and says that
  // nothing is picked. An open with nothing picked draws no foot. Set during render (React's
  // pattern for state derived from props), so no commit draws the list without the foot it keeps.
  const [footKept, setFootKept] = useState(false);
  const drawsFoot = open && !single && (selected.length > 0 || footKept);
  if (drawsFoot !== footKept) setFootKept(drawsFoot);
  // The text box stuck to the list's top, and the Clear foot stuck to its bottom while it is
  // drawn: the rows scroll under both.
  const headRef = useRef<HTMLDivElement>(null);
  const footRef = useRef<HTMLDivElement>(null);
  // The part of the list's box, in the window, that shows a row whole: from the bottom of the text
  // box to the top of the Clear foot, or to the box's own bottom where no foot is drawn, which is
  // measured only then; null while no list is drawn.
  const rowsShown = () => {
    // Inline, the listbox is the box that scrolls, under the search line that stands over it.
    if (inline) {
      const box = listboxRef.current;
      if (box === null) return null;
      const { bottom, top } = shownSpan(box);
      return { bottom, box, top };
    }
    const head = headRef.current;
    const box = head?.parentElement ?? null;
    if (head === null || box === null) return null;
    const top = head.getBoundingClientRect().bottom;
    const bottom = footRef.current?.getBoundingClientRect().top ?? shownSpan(box).bottom;
    return { bottom, box, top };
  };
  // Scrolls the list the least that shows option `value` whole in that part (`rowsShown`), so an
  // option already whole scrolls nothing. Only the list's own box scrolls (`scrollToShow`).
  const showOption = (value: string) => {
    const option = document.getElementById(optionId(value));
    if (option === null) return;
    const shown = rowsShown();
    if (shown !== null) scrollToShow(shown.box, option.getBoundingClientRect(), shown);
  };
  // A notice arriving in the sticky head can cover the active row without resizing the panel.
  // Reveal it against the same measured head bounds the arrows use, only when that notice changes.
  // biome-ignore lint/correctness/useExhaustiveDependencies: `showOption` reads this commit's refs and active row; ordinary renders must not undo a reader's scroll.
  useLayoutEffect(() => {
    if (open && errorAtHead && activeRow !== undefined) showOption(activeRow);
  }, [error, errorAtHead, open]);
  // ArrowDown and ArrowUp show the option they mark active whole. The reader has moved on from the
  // option the list opened on, which is no longer kept shown (`letGo`), and from what a change of
  // theirs waited for (`awaiting`), which then scrolls nothing.
  const markActive = (value: string) => {
    letGo(opening);
    awaiting.current = null;
    setActiveValue(value);
    showOption(value);
  };
  // Four changes of the reader's show the option the list then marks active whole, as the arrows
  // do, in the commit that draws what answers them (`awaiting`), before it paints. A word typed in
  // the text box or cleared marks the first option it leaves active. The empty search a
  // multi-select's Create row starts marks active the value it made, where the host lists it by
  // then, else the first option. Without that scroll the box stayed where the arrows had scrolled
  // it: in the issue header's Status, Triage stood 39 px above what the box showed after "e". A
  // multi-select's Enter ticks or unticks the active option, and a key's press of a row that holds
  // the focus the row it presses, which it marks active. The host's pick that answers it can draw
  // the Clear foot over the bottom of the box - the first tick drew it over lab-07 in the project
  // List's Labels filter - or move the option, as a host that lists the picked values first does
  // (the Delivery page's facets): a tick took acme/r06 to the top of a box scrolled 83 px, and the
  // untick took it back below what the box showed. Clear keeps active the option it finds active.
  // Where that option is picked, such a host moves it from the top back to its own place, which
  // can stand below what the box shows. Neither answer need come in a commit of the list's own:
  // the host applies the pick in its own time, the Delivery page's through the address. So the
  // list waits for the commit in which the host's pick holds the value otherwise, or holds nothing
  // after Clear, which draws the foot and the order that come with it, and shows the option then.
  //
  // A pointer's press of a row ticks or unticks it as well, and marks it active, but scrolls
  // nothing: the reader picks among the rows the box shows, and a scroll moves those rows under
  // the pointer. Once the host's pick answers the press, the list keeps that option active where
  // it stands whole between the text box and the Clear foot (`rowsShown`), and else marks active
  // the first option that does, so the next Enter takes an option the reader sees rather than the
  // one the press moved out of sight. Where no option stands whole there, it marks none, and Enter
  // takes nothing until an arrow or a word typed marks one. Single picks and their Create rows
  // set no wait. Arrows and closing cancel the wait; another pick, Clear, or text edit replaces it.
  useLayoutEffect(() => {
    const awaited = awaiting.current;
    if (awaited === null) return;
    const answered =
      "query" in awaited
        ? awaited.query === query
        : "value" in awaited
          ? isPicked(awaited.value) !== awaited.picked
          : selected.length === 0;
    if (!answered) return;
    awaiting.current = null;
    if (activeRow === undefined) return;
    if (!("pointer" in awaited && awaited.pointer)) {
      showOption(activeRow);
      return;
    }
    const shown = rowsShown();
    if (shown === null) return;
    const whole = (row: string) => {
      const drawn = document.getElementById(optionId(row))?.getBoundingClientRect();
      return drawn !== undefined && drawn.top >= shown.top && drawn.bottom <= shown.bottom;
    };
    if (!whole(activeRow)) setActiveValue(rows.find(whole) ?? null);
  });
  // The list opens with the option it starts on shown whole (`opening`), a single pick's picked
  // value, as a `<select>` opens on it: the issue header's Status list on an issue in Testing,
  // Needs review or Retro opened with that status below the five rows its box shows, and Enter
  // took it unseen. A layout effect, in the commit that draws the rows of the open's own search:
  // the open's own commit where the list last closed on that search, else the one its setting of
  // the search makes right after it, before anything paints. So the first frame that paints those
  // rows already shows the option whole. Every later commit that changes the rows, or the text one
  // of them draws, shows it whole again, until the reader moves on in the list: the issue's
  // Assignee list reads its people only once it is opened, so it opens on Unassigned and the
  // assignee, and when the people came the assignee moved to its place among everyone, still the
  // active option, below the rows its box shows. A host's label or detail of a row can answer
  // otherwise once a read has come, with the same rows: a longer label wraps and makes its row
  // taller while the box keeps its size. A change of the list box's own size shows it whole again
  // too (below). An arrow (`markActive`), a word typed in the text box and a scroll of the
  // reader's own (below) each end that, and so does the close.
  useLayoutEffect(() => {
    const opened = opening.current;
    if (opened === null || opened.query !== query) return;
    // Each row by its value and the text it draws, the Create row's label or an option's label and
    // detail, written as JSON so that two different rows never read the same.
    const drawn = rows.map((row) =>
      JSON.stringify(
        row === createValue ? [row, createLabel(row)] : [row, labelOf(row), optionDetail?.(row)]
      )
    );
    const { among } = opened;
    if (among?.length === drawn.length && among.every((row, at) => row === drawn[at])) return;
    opened.among = drawn;
    if (rows.includes(opened.value)) showOption(opened.value);
  });
  // While the open keeps the option shown (`opening`), a change of the list box's own size shows
  // it whole again: where the window has too little room for the panel, the panel cuts its box to
  // that room (`AnchoredPanel`) in a commit after the one that showed the option, and a box cut
  // shorter can leave the option cut at its bottom. What watches the box stops as the open lets
  // go of the option (`letGo`) and as the list closes.
  //
  // The reader's own scroll of the list ends what the open keeps shown, so a later change of the
  // rows or of the box leaves the list where they put it: a turn of the wheel or a touch dragged
  // over it; a press on it outside its text box - on its scrollbar, a middle button's autoscroll,
  // a drag that selects its words past its edge; a key that can scroll it - PageUp or PageDown,
  // even from its text box, or any key while the focus is in the list but not in its text box;
  // and the focus reaching a row, as a screen reader's cursor puts it there, which the panel
  // scrolls into the box's view (`AnchoredPanel`). Heard on the list's box in the capture phase,
  // before anything inside it can stop them, and passively, so no scroll waits on them.
  // biome-ignore lint/correctness/useExhaustiveDependencies: `showOption` reads refs and the list's own id alone, so the open's copy shows the option as any later render's would; with it the effect would watch and listen anew at every render.
  useEffect(() => {
    const head = headRef.current;
    const box = head?.parentElement ?? null;
    const kept = opening.current;
    if (!open || kept === null || head === null || box === null) return;
    const resized = new ResizeObserver(() => showOption(kept.value));
    resized.observe(box);
    kept.resized = resized;
    const moved = () => letGo(opening);
    const outsideHead = (event: Event) => {
      if (!(event.target instanceof Node && head.contains(event.target))) moved();
    };
    const keyed = (event: globalThis.KeyboardEvent) => {
      const paging = event.key === "PageUp" || event.key === "PageDown";
      if (paging || event.target !== inputRef.current) moved();
    };
    const heard = { capture: true, passive: true };
    box.addEventListener("wheel", moved, heard);
    box.addEventListener("touchmove", moved, heard);
    box.addEventListener("pointerdown", outsideHead, heard);
    box.addEventListener("focusin", outsideHead, heard);
    box.addEventListener("keydown", keyed, heard);
    return () => {
      resized.disconnect();
      box.removeEventListener("wheel", moved, true);
      box.removeEventListener("touchmove", moved, true);
      box.removeEventListener("pointerdown", outsideHead, true);
      box.removeEventListener("focusin", outsideHead, true);
      box.removeEventListener("keydown", keyed, true);
    };
  }, [open]);

  const handleKeyDown = (event: KeyboardEvent<HTMLElement>) => {
    // A key that ends or moves an IME composition is the input method's: Enter commits the
    // composed text into the box and picks nothing, and Tab leaves the list open.
    if (inputMethodKey(event)) return;
    // A screen reader can focus an option button itself. Its Enter and Space press that
    // button, not the different option the listbox or search line marks active.
    if (
      (event.key === "Enter" || event.key === " ") &&
      event.target instanceof HTMLElement &&
      event.target !== event.currentTarget &&
      event.target.getAttribute("role") === "option"
    )
      return;
    // In a list with no text box the listbox holds the keys, and Space ticks or unticks the
    // active option as Enter does, as a listbox's Space does (the panels design, 7).
    if (!searchable && event.key === " " && activeRow !== undefined && activeRow !== createValue) {
      event.preventDefault();
      choose(activeRow, false);
      return;
    }
    // Left in an inline list with no text box under the caret closes it, with the focus back on
    // its field's row (the panels design, 7).
    if (inline && !searchable && event.key === "ArrowLeft") {
      event.preventDefault();
      triggerRef.current?.focus();
      onOpenChange(false, "escape");
      return;
    }
    if (event.key === "ArrowDown" && rows.length > 0) {
      event.preventDefault();
      const index = activeRow === undefined ? -1 : rows.indexOf(activeRow);
      markActive(rows[(index + 1) % rows.length]);
      return;
    }
    if (event.key === "ArrowUp" && rows.length > 0) {
      event.preventDefault();
      const index = activeRow === undefined ? 0 : rows.indexOf(activeRow);
      markActive(rows[(index - 1 + rows.length) % rows.length]);
      return;
    }
    if (event.key === "Enter" && activeRow !== undefined) {
      event.preventDefault();
      if (activeRow === createValue) {
        create(activeRow);
      } else {
        choose(activeRow, false);
      }
      return;
    }
    // Tab and Shift+Tab close the list and leave the reader on its trigger, as Escape does. The
    // close puts the focus back on the trigger before the browser's own Tab would run, which
    // would carry it on past the trigger: out of a filter panel altogether from its first
    // control, where a list inside the panel is to be left for its trigger (`useNestedPanels`).
    // The filter of a form (`formFilter`) hands Tab on to the control that follows the trigger in
    // the page instead, before the close, which then leaves that focus where it is.
    if (event.key === "Tab") {
      event.preventDefault();
      if (formFilter && !event.shiftKey) nextAfter(triggerRef.current)?.focus();
      onOpenChange(false, "tab");
    }
  };

  // A row's shape, and its border colour at rest. An active row of the dashboard's list takes
  // the selected card's border in place of the resting one, never both on one element. At the
  // page's control height (`size="page"`) the row takes that height's padding.
  const rowShapeClassName = atPageHeight
    ? `flex w-full items-center gap-2 border-b text-left text-sm last:border-b-0 ${pageControlPadding}`
    : "flex min-h-11 w-full items-center gap-2 border-b px-3 py-2 text-left text-sm last:border-b-0";
  const rowBaseClassName = `${rowShapeClassName} ${tooltips ? borderDefault : pageLineBorder}`;
  const rowClassName = (active: boolean) =>
    tooltips
      ? `${rowShapeClassName} ${textSecondaryOnSurface} ${cardHoverBorder} ${
          active ? `${selectedCardBg} ${selectedCardBorder}` : borderDefault
        }`
      : `${rowBaseClassName} ${pageInkText} ${pageRowHoverBg} ${active ? pageMarkBg : ""}`;
  // A choice row of a field list's open field (`placement="inline"`, `field-list.tsx`): the
  // check row on the field list's muted surface, the row under the arrows filled. The page size
  // keeps its painted bar height and carries its own press square outside the bar.
  const choiceRowClassName = (active: boolean) =>
    `${FIELD_CHOICE} ${atPageHeight ? "ds-control" : ""} ${textSecondaryOnSurfaceMuted} ${active ? surfaceMutedBg : ""}`;
  // A value's avatar (`optionAvatar`), hidden from a screen reader, which reads the words beside
  // it; null where the host draws none.
  const avatarOf = (value: string) =>
    optionAvatar === undefined ? null : (
      <span aria-hidden="true" className="flex shrink-0 items-center">
        {optionAvatar(value)}
      </span>
    );
  const labelNode = (words: string): ReactNode =>
    renderOptionLabel === undefined ? words : renderOptionLabel(words);
  // What a row draws: a single pick's mark of the picked value, or a multi-select's checkbox,
  // ticked where its value is picked, then the value's avatar where the host draws one, and then
  // its words. A single pick that draws avatars draws no mark.
  const rowWords = (picked: boolean, words: string, value: string) => (
    <>
      {single && optionAvatar !== undefined ? null : (
        <span
          aria-hidden="true"
          className={
            single
              ? "w-4 shrink-0 text-center"
              : `grid size-4 shrink-0 place-items-center rounded border text-xs leading-none ${tooltips ? borderStrong : ON_PAGE.checkbox}`
          }
        >
          {picked ? "✓" : ""}
        </span>
      )}
      {avatarOf(value)}
      {tooltips ? (
        <TruncatedText className="min-w-0 flex-1" title={words}>
          {labelNode(words)}
        </TruncatedText>
      ) : (
        // Inside `NoTooltips` (the new issue page) no `title` can give back what an ellipsis
        // cut, so the words wrap instead and are read whole.
        <span className="min-w-0 flex-1 [overflow-wrap:anywhere]">{labelNode(words)}</span>
      )}
    </>
  );
  // The picked value's row text, which a single pick's trigger shows unless its host passes
  // words of its own.
  const pickedLabel = single && selected[0] !== undefined ? labelOf(selected[0]) : undefined;
  const pickedText = pickedLabel === undefined ? undefined : labelNode(pickedLabel);
  const triggerText = single
    ? (children ?? pickedText ?? label)
    : (children ?? (selected.length === 0 ? label : `${label} · ${selected.length}`));
  // A single pick's picked value's avatar, on the trigger's edge before its words.
  const triggerAvatar = single && selected[0] !== undefined ? avatarOf(selected[0]) : null;
  // A single pick's trigger is named for its list and then for what it shows - "Assignee of
  // CORE-1 alice", "Merge into another epic Choose an epic…" - so the words on it, the ones a
  // sighted reader reads and a speech-input reader says to press it, are in its name (WCAG 2.5.3,
  // Label in Name), and a screen reader hears the list and the value staged in it. The list's
  // name is a hidden element beside the trigger, outside it so the trigger's text stays the words
  // it shows, and what it shows is the element that holds that text, so words a host hides from
  // assistive technology there - a badge beside the `sr-only` words that read it - stay out of the
  // name. A trigger that shows the list's own name is named by that name once.
  const triggerName = triggerAriaLabel ?? label;
  const namedBy = !single
    ? undefined
    : triggerText === triggerName
      ? nameId
      : `${nameId} ${shownId}`;
  // A word typed in the text box moves the reader on from the option the list opened on, which is
  // no longer kept shown (`letGo`), even once the search is back where it began, and the option it
  // marks active is shown whole once its search is drawn (`awaiting`).
  const typed = (value: string) => {
    letGo(opening);
    awaiting.current = { query: value };
    setQuery(value);
    setActiveValue(undefined);
    onQueryChange?.(value);
  };
  // The list's parts, drawn in the popover or inline (`placement`): the text box, the listbox,
  // the error with its Retry, and the Clear foot. Inline, each stands on the field list's grid
  // (`field-list.tsx`), so the search line's words, the choices' words, a note and Clear start at
  // one place, and the list keeps the panel's ground rather than a card of its own.
  //
  // The text box: inline, a line over a rule; in the popover, at the page's control height
  // (`size="page"`) or at its own 44 px. At the page's height a popover's `label` carries its
  // 44 px press square (`ds-control`). Inline, the label paints the bar-height line while the
  // native input takes the larger target (`bar-search-input`, as `SearchBox` does in the bar).
  // The filter of a form draws the shared `SearchBox` instead (`formFilter`).
  const searchInput = formFilter ? (
    <SearchBox
      className="w-full"
      combobox={{
        activeId: activeRow === undefined ? undefined : optionId(activeRow),
        controls: listboxId,
        describedBy: error === null ? undefined : errorId,
        expanded: true,
      }}
      label={searchLabel}
      maxLength={null}
      onChange={typed}
      onKeyDown={handleKeyDown}
      placeholder={searchPlaceholder}
      ref={inputRef}
      size="compact"
      value={query}
    />
  ) : (
    <input
      aria-activedescendant={activeRow === undefined ? undefined : optionId(activeRow)}
      aria-autocomplete="list"
      aria-controls={listboxId}
      aria-describedby={error === null ? undefined : errorId}
      aria-expanded="true"
      aria-invalid={searchInvalid || undefined}
      aria-label={searchLabel}
      {...marks?.search}
      className={
        inline && atPageHeight
          ? `bar-search-input inset-x-0! w-full! border-0 text-sm outline-none ${bgTransparent}`
          : searchLook(inline, atPageHeight, tooltips)
      }
      disabled={disabled}
      id={atPageHeight ? searchId : undefined}
      onChange={(event) => typed(event.target.value)}
      onKeyDown={handleKeyDown}
      placeholder={searchPlaceholder}
      ref={inputRef}
      role="combobox"
      type="search"
      value={query}
    />
  );
  // The panel as wide as its trigger, at most `panelWidth.max` px: set on the panel as its head
  // is attached, which comes before the panel places itself in a layout effect of its own (a
  // child's ref is attached before its parent's layout effects run), so the panel is placed at
  // the width it is drawn at. A trigger laid out nowhere, as in a test DOM, leaves the panel's
  // own 256 px.
  const sizeHead = (head: HTMLDivElement | null) => {
    headRef.current = head;
    const panel = head?.parentElement;
    const width = triggerRef.current?.getBoundingClientRect().width ?? 0;
    if (panel === null || panel === undefined) return;
    if (panelWidth !== undefined && width > 0) {
      panel.style.width = `${Math.min(width, panelWidth.max)}px`;
    }
    if (panelHeight !== undefined) {
      panel.style.setProperty("--list-panel-height", `${panelHeight.desktop}px`);
      panel.style.setProperty("--list-panel-phone-height", `${panelHeight.phone}px`);
    }
  };
  const errorLine =
    error === null ? null : (
      <>
        <p
          className={
            inline
              ? `${FIELD_NOTE} ${dangerText}`
              : `border-t px-3 py-2 text-sm ${tooltips ? `${borderDefault} ${dangerText}` : ON_PAGE.failure}`
          }
          id={errorId}
          role="alert"
        >
          {inline ? <span /> : null}
          {error}
        </p>
        {onRetry === undefined ? null : (
          <button
            className={
              inline
                ? `${FIELD_CHOICE} ${linkText}`
                : `mx-2 mb-2 min-h-11 rounded-lg px-3 text-left text-sm font-medium ${linkText}`
            }
            onClick={onRetry}
            type="button"
          >
            {inline ? <span /> : null}
            Retry
          </button>
        )}
      </>
    );
  const searchHead = !searchable ? null : inline ? (
    // The search line: the glyph in the mark column, the words over a rule in the words column
    // (the panels design, 4.4), so its words start on the choices' words. At the page size the
    // coarse-pointer cell holds the native input's whole 44 px target inside it.
    <div
      className={`${FIELD_NOTE} items-center py-0 ${atPageHeight ? "any-pointer-coarse:min-h-11" : ""}`}
      ref={headRef}
    >
      <span aria-hidden="true" className={`text-center text-sm ${textMutedOnSurfaceMuted}`}>
        ⌕
      </span>
      {atPageHeight && !formFilter ? (
        <label
          className={`${searchLook(true, atPageHeight, tooltips)} ${focusWithinBorder}`}
          htmlFor={searchId}
        >
          {searchInput}
        </label>
      ) : (
        searchInput
      )}
    </div>
  ) : (
    <div
      className={`sticky top-0 border-b p-2 ${tooltips ? card : ON_PAGE.panel}`}
      ref={panelWidth === undefined && panelHeight === undefined ? headRef : sizeHead}
    >
      {atPageHeight && !formFilter ? (
        <label className="ds-control block" htmlFor={searchId}>
          {searchInput}
        </label>
      ) : (
        searchInput
      )}
      {errorAtHead ? errorLine : null}
    </div>
  );
  // An option's row: inline, a choice of the field list (its mark, its words, its count), else
  // the list's own row. Coarse-pointer cells keep each page-sized row's press square separate.
  const optionRow = (option: string) => {
    const isSelected = isPicked(option);
    const words = labelOf(option);
    const detail = optionDetail?.(option);
    const spokenDetail = optionDetailLabel?.(option) ?? detail;
    const active = activeRow === option;
    return (
      <button
        aria-label={spokenDetail === undefined ? undefined : `${words}, ${spokenDetail}`}
        aria-selected={isSelected}
        className={inline ? choiceRowClassName(active) : rowClassName(active)}
        disabled={disabled}
        id={optionId(option)}
        key={option}
        // A pointer's click counts its clicks (`detail` 1 or more); the click a key makes
        // on a row that holds the focus counts none.
        onClick={(event) => choose(option, event.detail > 0)}
        onClickCapture={(event) => noteFocusedRow(event, option)}
        onMouseDown={(event) => event.preventDefault()}
        role="option"
        tabIndex={inline ? -1 : undefined}
        type="button"
      >
        {inline ? (
          <>
            <FieldMark checked={isSelected} multiple={!single} />
            <TruncatedText className="min-w-0" title={words}>
              {labelNode(words)}
            </TruncatedText>
            <span className={`text-xs tabular-nums ${textMutedOnSurfaceMuted}`}>{detail}</span>
          </>
        ) : (
          <>
            {rowWords(isSelected, words, option)}
            {detail === undefined ? null : (
              <span
                className={`shrink-0 text-xs tabular-nums ${tooltips ? textMutedOnSurface : ON_PAGE.detail}`}
              >
                {detail}
              </span>
            )}
            {formFilter && single && optionAvatar !== undefined ? (
              // The picked row's mark, at its end, where avatars took the mark column.
              <span aria-hidden="true" className="w-4 shrink-0 text-center">
                {isSelected ? "✓" : ""}
              </span>
            ) : null}
          </>
        )}
      </button>
    );
  };
  // Seven painted rows under a fine pointer, or seven whole press-target cells under a coarse
  // one. The cells reserve room without changing the page's 28/36 px painted row height.
  const inlineListHeight = !searchable
    ? ""
    : atPageHeight
      ? "max-h-[196px] overflow-y-auto any-pointer-coarse:max-h-[308px]"
      : "max-h-[196px] overflow-y-auto pointer-coarse:max-h-[252px]";
  // A list with no text box takes the keys on the listbox itself, which names its active option
  // as the text box does (`aria-activedescendant`).
  const listKeys = searchable
    ? {}
    : {
        "aria-activedescendant": activeRow === undefined ? undefined : optionId(activeRow),
        onKeyDown: handleKeyDown,
        tabIndex: 0,
      };
  const listbox = (
    <div
      aria-label={`${label} options`}
      aria-multiselectable={single ? undefined : "true"}
      className={
        inline
          ? `flex flex-col rounded-md outline-none focus-visible:ring-2 ${focusVisibleRing} ${
              atPageHeight
                ? "any-pointer-coarse:grid any-pointer-coarse:auto-rows-[minmax(44px,auto)] any-pointer-coarse:[&>button]:self-center"
                : ""
            } ${inlineListHeight}`
          : undefined
      }
      id={listboxId}
      ref={listboxRef}
      role="listbox"
      {...listKeys}
    >
      {visibleDisabledOption === undefined ? null : (
        // The row no pick takes (`disabledOption`) presses nothing, and it stands outside
        // the rows the arrows and Enter walk (`rows`), so it is never active. A pointer's
        // press of it keeps the focus where it is, as a row's does.
        <button
          aria-disabled="true"
          aria-selected={isPicked(visibleDisabledOption.value)}
          className={`${rowBaseClassName} ${tooltips ? textMutedOnSurface : ON_PAGE.empty}`}
          onMouseDown={(event) => event.preventDefault()}
          role="option"
          type="button"
        >
          {rowWords(
            isPicked(visibleDisabledOption.value),
            visibleDisabledOption.label,
            visibleDisabledOption.value
          )}
        </button>
      )}
      {visibleOptions.map(optionRow)}
      {!showsEmpty ? null : inline ? (
        <FieldNote className={textMutedOnSurfaceMuted}>{emptyMessage}</FieldNote>
      ) : (
        <p className={`px-3 py-2 text-sm ${tooltips ? textMutedOnSurface : ON_PAGE.empty}`}>
          {emptyMessage}
        </p>
      )}
      {createValue === undefined ? null : (
        <button
          aria-selected="false"
          className={rowClassName(activeRow === createValue)}
          disabled={disabled}
          id={optionId(createValue)}
          onClick={() => create(createValue)}
          onClickCapture={focusSearchFirst}
          onMouseDown={(event) => event.preventDefault()}
          role="option"
          type="button"
        >
          <span aria-hidden="true" className="w-4 shrink-0 text-center">
            +
          </span>
          {createLabel(createValue)}
        </button>
      )}
    </div>
  );
  const clearPress = heldPress(selected.length === 0, () => {
    // Clear keeps active the option it finds active, which it shows whole once the
    // host's pick holds nothing (`awaiting`).
    if (activeRow !== undefined) setActiveValue(activeRow);
    awaiting.current = { cleared: true };
    if (props.mode !== "single") props.onChange([]);
  });
  const clearWords =
    selected.length === 0
      ? `No ${label.toLocaleLowerCase()} picked`
      : `Clear ${label.toLocaleLowerCase()}`;
  const foot =
    props.mode === "single" || !drawsFoot ? null : inline ? (
      // Today's foot as a quiet row on the choices' grid, not a filled button (the panels
      // design, 4.4).
      <div
        className={atPageHeight ? "any-pointer-coarse:grid any-pointer-coarse:min-h-11" : undefined}
        ref={footRef}
      >
        <button
          className={`${FIELD_CHOICE} ${atPageHeight ? "ds-control any-pointer-coarse:self-center" : ""} ${textMutedOnSurfaceMuted}`}
          disabled={disabled}
          {...clearPress}
          onClickCapture={selected.length === 0 ? undefined : focusSearchFirst}
          onMouseDown={(event) => event.preventDefault()}
          type="button"
        >
          <span />
          {clearWords}
        </button>
      </div>
    ) : (
      <div
        className={`sticky bottom-0 border-t p-2 ${tooltips ? card : ON_PAGE.panel}`}
        ref={footRef}
      >
        <button
          className={`min-h-11 w-full rounded-lg px-3 py-2 text-sm font-medium ${tooltips ? `${surfaceMutedBg} ${textSecondaryOnSurface}` : ON_PAGE.clear}`}
          disabled={disabled}
          {...clearPress}
          onClickCapture={selected.length === 0 ? undefined : focusSearchFirst}
          onMouseDown={(event) => event.preventDefault()}
          type="button"
        >
          {clearWords}
        </button>
      </div>
    );
  const triggerFace = field ? (
    // A field row: the label, what the pick holds, and the chevron (`field-list.tsx`).
    <FieldRowFace
      label={label}
      mark={<ChevronIcon expanded={open} />}
      value={children ?? <FieldValue values={selected.map(labelOf)} />}
    />
  ) : chevron ? (
    // The text and the chevron in a flex box of their own, whatever display the trigger
    // gets: a block from its host's classes, or an inline-flex box from `styles.css` below
    // 1280 px where a pointer of the device is coarse. A flex box's own text ends in no
    // ellipsis (`TruncatedText`). The text takes the room the chevron leaves and ends in
    // an ellipsis where that is too little (a single pick's whole value is its `title`,
    // unless its host passes its own). The chevron stays whole at the trigger's end,
    // at the right edge of a trigger as wide as its box. Inside `NoTooltips` (the new
    // issue page) no `title` can give back what an
    // ellipsis cut, so the text wraps there instead and is read whole.
    <span className="flex min-w-0 grow items-center gap-1" id={single ? shownId : undefined}>
      {triggerAvatar}
      {tooltips ? (
        <TruncatedText
          className={`min-w-0 grow ${triggerTextClassName}`}
          title={triggerTitle ?? pickedLabel}
        >
          {triggerText}
        </TruncatedText>
      ) : (
        <span className={`min-w-0 grow [overflow-wrap:anywhere] ${triggerTextClassName}`}>
          {triggerText}
        </span>
      )}
      <ChevronIcon expanded={open} />
    </span>
  ) : single ? (
    <span className={triggerTextClassName === "" ? undefined : triggerTextClassName} id={shownId}>
      {triggerAvatar}
      {triggerText}
    </span>
  ) : (
    triggerText
  );

  return (
    <>
      {single ? (
        <span hidden id={nameId}>
          {triggerName}
        </span>
      ) : null}
      <button
        aria-controls={open ? panelId : undefined}
        aria-describedby={triggerDescribedBy}
        aria-disabled={ariaDisabled || undefined}
        aria-expanded={open}
        aria-haspopup="listbox"
        aria-label={single ? undefined : triggerAriaLabel}
        aria-labelledby={namedBy}
        className={field ? fieldRowClass(open) : trigger}
        data-control={control}
        data-field-row={field ? "" : undefined}
        {...marks?.trigger}
        disabled={disabled}
        onClick={() => {
          if (open) onOpenChange(false, "trigger");
          else onOpenChange(true);
        }}
        onFocus={(event) => {
          // The focus comes back from the list while the list is open and until its close has
          // run the effect above, which is while `wasOpen` holds.
          if (!wasOpen.current) onTriggerFocus?.(event.relatedTarget);
        }}
        onKeyDown={handleTriggerKeyDown}
        ref={triggerRef}
        type="button"
      >
        {triggerFace}
      </button>
      {!open ? null : inline ? (
        // The list in place, under its trigger and inside the host's panel, which grows downward
        // with it (`placement`).
        <div className="flex flex-col pb-1" data-field-choices="" id={panelId} ref={inlineRef}>
          {searchHead}
          {listbox}
          {errorLine}
          {foot}
        </div>
      ) : (
        <AnchoredPanel
          anchorRef={triggerRef}
          className={`max-h-72 w-64 max-w-[calc(100vw-1rem)] overflow-auto rounded-lg border shadow-lg ${panelHeight === undefined ? "" : "h-[var(--list-panel-height)] max-md:h-[var(--list-panel-phone-height)]"} ${tooltips ? `${card} ${borderDefault}` : ON_PAGE.panel}`}
          focusOnOpen={focusOnOpen}
          id={panelId}
          onDismiss={(how) => onOpenChange(false, how)}
          // A pointer tick in a multi-select scrolls nothing. Firefox otherwise follows the moved
          // option through native scroll anchoring. Arrow and Enter reveal use scrollTop directly.
          overflowAnchor={single ? undefined : "none"}
        >
          {searchHead}
          {listbox}
          {errorAtHead && searchable ? null : errorLine}
          {foot}
        </AnchoredPanel>
      )}
    </>
  );
}
