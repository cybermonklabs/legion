import {
  type ButtonHTMLAttributes,
  type InputHTMLAttributes,
  type KeyboardEvent,
  type ReactNode,
  type Ref,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import {
  focusBorder,
  pageFailedText,
  pageHairBorder,
  pageInkBorder,
  pageMarkBg,
  pagePaperBg,
  pageRowHoverBg,
  selectedCardBg,
  surfaceMutedHoverBg,
  textPrimaryOnSurfaceMuted,
  textSecondaryOnSurfaceMuted,
} from "../theme/classes";
import {
  borderDefault,
  borderStrong,
  borderTransparent,
  card,
  dangerText,
  focusVisibleRing,
  linkText,
  pageInkFill,
  pageInkText,
  pageMutedText,
  pageQuietText,
  primaryButtonBg,
  surfaceMutedBg,
  textMutedOnSurface,
  textMutedOnSurfaceMuted,
} from "../theme/shell-classes";
import { TruncatedText } from "./TruncatedText";
import { useTooltips } from "./tooltips";

/**
 * The field list: one column of rows on one grid, which the shared list (`MultiSelect`) draws
 * its open list in, and the Inbox's **Filter** panel, its **View** menu and the phone's options
 * sheet draw their fields in (the panels design, 4.2). A field row is 12 px of inset, the label
 * track (88 px, which holds the longest label, "Thread order"), 8 px, the value track (140 px),
 * 8 px, the mark track (16 px, the chevron or a ×) and 12 px of inset: 284 px, the panel's own
 * width inside its 4 px inset and 1 px edge (`PanelTrigger`'s `fields`). Every row stands on the
 * design language's one control height (`field-control`, `styles.css`): at least 28 px with a fine
 * pointer and 36 px with a coarse one, growing where a choice's words wrap, with a 44 px press
 * square under a finger.
 *
 * A list's choices stand on one grid of their own: a 20 px mark column on the content edge, 8 px,
 * the words, then a count on the right edge. The search line, a note, an error, Retry and Clear
 * stand on the same grid, so their words start where the choices' words start.
 */

/**
 * The colours the list draws inside `NoTooltips`, the new issue page's: its ink with the mark
 * grey under the pointer and on the active choice, its quiet words for an empty list, its failed
 * red for a refusal, its hairline rule, and its muted words for a count and for Clear. They stand
 * in this table, not beside the app's own classes, because `theme/text-on-background.test.ts`
 * pairs each text class with the nearest ground of the same file across both branches of a
 * ternary.
 */
const ON_PAGE = {
  active: `${pageMarkBg} ring-1 ring-page-ink ring-inset`,
  checked: `${pageInkBorder} ${pageInkFill}`,
  choice: `${pageInkText} ${pageRowHoverBg}`,
  failure: pageFailedText,
  muted: pageMutedText,
  panel: `${pageHairBorder} ${pagePaperBg}`,
  quiet: pageQuietText,
  search: `${pageHairBorder} ${pageInkText} placeholder:text-page-quiet`,
} as const;

/** The three tracks of a field row: label, value and mark, 8 px apart. */
const FIELD_TRACKS = "grid grid-cols-[88px_140px_16px] items-center gap-x-2";

/** What every row of the list shares: the one control height as a floor (`field-control`), the
 *  content edge 16 px from the panel's (12 px inside the panel's 4 px inset), a 6 px radius, and
 *  the keyboard's ring. */
const ROW = `field-control w-full rounded-md px-3 text-left outline-none focus-visible:ring-2 ${focusVisibleRing}`;

/** A field row's class: the label, value and mark tracks, filled while its choices are open, as a
 *  hovered row is. `data-field-row` on the row is what the panel's arrows walk. A field row stands
 *  in its panel's flex column and never shrinks when the panel is cut: the panel scrolls instead,
 *  and a row that shrank would change the content height `AnchoredPanel` reads to decide whether
 *  to cut the panel. A choice stands in its listbox's block, where nothing shrinks it, so its
 *  words may wrap inside `NoTooltips`. */
export function fieldRowClass(open: boolean): string {
  return `${ROW} shrink-0 ${FIELD_TRACKS} ${surfaceMutedHoverBg} ${open ? surfaceMutedBg : ""}`;
}

/** A row of the list that is no field: a held section's row, which takes no press. */
export const FIELD_STILL_ROW = `field-control w-full shrink-0 ${FIELD_TRACKS} px-3`;

/** The shape of one choice: the mark column on the content edge, the words 28 px in, and a count
 *  on the right edge. */
const FIELD_CHOICE_SHAPE = `${ROW} grid grid-cols-[20px_minmax(0,1fr)_auto] items-center gap-x-2 text-sm`;

/** One choice of an open list, with the hover fill of the app's own surfaces. */
export const FIELD_CHOICE = `${FIELD_CHOICE_SHAPE} ${surfaceMutedHoverBg}`;

/** A line on the choices' grid - a note, an empty or a failed list - whose words start where the
 *  choices' words start. */
export const FIELD_NOTE = "grid grid-cols-[20px_minmax(0,1fr)] gap-x-2 px-3 py-1 text-sm";

/** The words a row says while its field holds nothing: any value goes. */
const FIELD_ANY = "Any";

/** A line on the choices' grid (`FIELD_NOTE`): an empty mark track, then its words. A list's
 *  failure is announced as it appears (`role="alert"`) and named by its `id`. */
export function FieldNote({
  children,
  className,
  id,
  role,
}: {
  children: ReactNode;
  className: string;
  id?: string;
  role?: "alert";
}): ReactNode {
  return (
    <p className={`${FIELD_NOTE} ${className}`} id={id} role={role}>
      <span />
      {children}
    </p>
  );
}

/** The line an empty list draws in place of its choices, in the quiet colour. */
export function FieldEmpty({ children }: { children: ReactNode }): ReactNode {
  const tooltips = useTooltips();
  return (
    <FieldNote className={tooltips ? textMutedOnSurface : ON_PAGE.quiet}>{children}</FieldNote>
  );
}

/**
 * A field row's face: the label on its track (12 px, Part 3's field label), the value on its own
 * (`FieldValue`, or any node a host gives), and the mark, hidden from a screen reader, which
 * hears the row's own name.
 */
export function FieldRowFace({
  label,
  mark,
  value,
}: {
  label: string;
  mark: ReactNode;
  value: ReactNode;
}): ReactNode {
  return (
    <>
      <span className={`truncate text-xs ${textMutedOnSurfaceMuted}`}>{label}</span>
      {value}
      <span aria-hidden="true" className="flex size-4 items-center justify-center">
        {mark}
      </span>
    </>
  );
}

/**
 * The value a field row shows (the panels design, 4.3): the chosen values joined by ", " while
 * they fit the 140 px track whole, else the first and "+N", else a count with its noun ("3
 * people"), and never a value cut inside a word; the whole list is its tooltip. Nothing chosen
 * reads `empty` in the quiet colour, "Any" where the host names nothing else. The track is read
 * as drawn: a form that runs past it gives way to the next one, in the commit that drew it,
 * before it paints. A box laid out nowhere (a test DOM) keeps the whole list.
 */
export function FieldValue({
  empty = FIELD_ANY,
  noun,
  values,
}: {
  empty?: string;
  /** The count's noun, singular and plural ("person", "people"); a value with none keeps "+N". */
  noun?: readonly [string, string];
  values: readonly string[];
}): ReactNode {
  const whole = values.join(", ");
  const forms = [whole];
  if (values.length > 1) forms.push(`${values[0]} +${values.length - 1}`);
  if (values.length > 1 && noun !== undefined) forms.push(`${values.length} ${noun[1]}`);
  const [state, setState] = useState({ form: 0, whole });
  if (state.whole !== whole) setState({ form: 0, whole });
  const form = state.whole === whole ? Math.min(state.form, forms.length - 1) : 0;
  const box = useRef<HTMLSpanElement>(null);
  useLayoutEffect(() => {
    const span = box.current;
    if (span === null || form >= forms.length - 1) return;
    if (span.scrollWidth > span.clientWidth + 0.5) setState({ form: form + 1, whole });
  });
  if (values.length === 0) {
    return <span className={`truncate text-sm ${textMutedOnSurfaceMuted}`}>{empty}</span>;
  }
  return (
    <span
      className={`truncate text-sm font-medium ${textPrimaryOnSurfaceMuted}`}
      data-field-value=""
      ref={box}
      title={whole}
    >
      {forms[form]}
    </span>
  );
}

/** A group of the list under its heading (the panels design, 4.2): a `fieldset` named by the
 *  heading, so a reader hears the rows' group. The heading is 12 px, weight 600, on a 28 px line
 *  of its own with its words 4 px above its foot, under a 1 px rule that splits it from the group
 *  before it (`rule`). `min-w-0` takes off a fieldset's own floor at its content's width, so a
 *  row's value still ends in its ellipsis. */
export function FieldGroup({
  children,
  heading,
  id,
  rule,
}: {
  children: ReactNode;
  heading: string | undefined;
  id: string;
  rule: boolean;
}): ReactNode {
  if (heading === undefined) return <div className="flex flex-col">{children}</div>;
  return (
    <fieldset aria-labelledby={id} className="flex min-w-0 flex-col">
      <div
        className={`flex h-7 items-end px-3 pb-1 text-xs font-semibold ${textMutedOnSurface} ${
          rule ? `mt-1 border-t ${borderDefault}` : ""
        }`}
        id={id}
      >
        {heading}
      </div>
      {children}
    </fieldset>
  );
}

/**
 * The mark of one choice: a multi-pick's 16 px checkbox, ticked by its fill in the selected blue
 * (Part 5, rule 7: blue for the selected item, its one mark), or a single pick's check in that
 * blue on the chosen one and nothing on the others.
 */
export function FieldMark({
  checked,
  multiple,
}: {
  checked: boolean;
  multiple: boolean;
}): ReactNode {
  const tooltips = useTooltips();
  if (!multiple) {
    return (
      <span aria-hidden="true" className={`size-4 text-center leading-4 ${linkText}`}>
        {checked ? "✓" : ""}
      </span>
    );
  }
  return (
    <span
      aria-hidden="true"
      className={`grid size-4 place-items-center rounded border text-xs leading-none ${
        checked
          ? tooltips
            ? `${borderTransparent} ${primaryButtonBg}`
            : ON_PAGE.checked
          : tooltips
            ? borderStrong
            : pageHairBorder
      }`}
    >
      {checked ? "✓" : ""}
    </span>
  );
}

/**
 * One choice of an open list (`FIELD_CHOICE`): its mark, its words, and its count, a `button`
 * with the props the list gives it (its role, its id, its press). Its words end in an ellipsis
 * with their whole text as the tooltip; inside `NoTooltips`, where no tooltip gives back what an
 * ellipsis cut, they wrap and are read whole. A held choice, one no pick takes, draws its words
 * in the quiet colour. The choice the keys mark active (`active`, which Enter takes) is drawn
 * apart from the one under the pointer, which only fills: the selected card's blue ground, or
 * inside `NoTooltips` the page's mark grey inside an ink rule, so a reader who sees two rows
 * marked knows which one Enter takes.
 */
export function FieldChoice({
  active,
  detail,
  held = false,
  mark,
  words,
  ...button
}: ButtonHTMLAttributes<HTMLButtonElement> & {
  active: boolean;
  detail?: string;
  held?: boolean;
  mark: ReactNode;
  words: ReactNode;
}): ReactNode {
  const tooltips = useTooltips();
  const colours = tooltips
    ? `${held ? textMutedOnSurface : textSecondaryOnSurfaceMuted} ${surfaceMutedHoverBg} ${active ? selectedCardBg : ""}`
    : `${held ? ON_PAGE.quiet : ON_PAGE.choice} ${active ? ON_PAGE.active : ""}`;
  return (
    <button {...button} className={`${FIELD_CHOICE_SHAPE} ${colours}`} type="button">
      {mark}
      {typeof words !== "string" ? (
        <span className="min-w-0">{words}</span>
      ) : tooltips ? (
        <TruncatedText className="min-w-0" title={words}>
          {words}
        </TruncatedText>
      ) : (
        <span className="min-w-0 [overflow-wrap:anywhere]">{words}</span>
      )}
      <span
        className={`text-xs tabular-nums ${tooltips ? textMutedOnSurfaceMuted : ON_PAGE.muted}`}
      >
        {detail}
      </span>
    </button>
  );
}

/** A magnifier, the search line's mark, 16 px, hidden from assistive technology. */
function SearchMark(): ReactNode {
  const tooltips = useTooltips();
  return (
    <svg
      aria-hidden="true"
      className={`mx-auto size-4 ${tooltips ? textMutedOnSurfaceMuted : ON_PAGE.muted}`}
      fill="none"
      stroke="currentColor"
      strokeLinecap="round"
      strokeWidth={1.5}
      viewBox="0 0 16 16"
    >
      <circle cx={7} cy={7} r={4.25} />
      <path d="m10.25 10.25 3 3" />
    </svg>
  );
}

/**
 * The list's search line on the choices' grid: the magnifier in the mark column and the text box
 * over a rule in the words column (the panels design, 4.4), at the bar's height (`bar-control`).
 * The line is the box's `label`, so a press anywhere on it, the magnifier's included, lands in the
 * box, and under a finger its square (`field-search`, `styles.css`) reaches up to 44 px. In a
 * popover it sticks to the top of the list's box, on the panel's ground, so the choices scroll
 * under it.
 */
export function FieldSearch({
  headRef,
  input,
  inputRef,
  sticky,
}: {
  headRef: Ref<HTMLLabelElement>;
  input: InputHTMLAttributes<HTMLInputElement>;
  inputRef: Ref<HTMLInputElement>;
  sticky: boolean;
}): ReactNode {
  const tooltips = useTooltips();
  return (
    <label
      className={`field-search ${FIELD_NOTE} items-center py-0 ${sticky ? `sticky top-0 z-10 ${tooltips ? card : ON_PAGE.panel}` : "relative"}`}
      ref={headRef}
    >
      <SearchMark />
      <input
        {...input}
        className={`bar-control block w-full border-b text-sm outline-none ${focusBorder} ${tooltips ? borderStrong : ON_PAGE.search}`}
        ref={inputRef}
      />
    </label>
  );
}

/** A refusal of the list's read or of a pick, on the choices' grid in the danger colour, with a
 *  quiet Retry under it where the host offers one. A Retry that clears the refusal takes its own
 *  button off the page, so the host hands the focus on at the press (`onRetryCapture`), as Clear
 *  and the Create row do, and Escape still reaches the list. */
export function FieldFailure({
  id,
  message,
  onRetry,
  onRetryCapture,
}: {
  id: string;
  message: string;
  onRetry: (() => void) | undefined;
  onRetryCapture?: (event: { readonly currentTarget: EventTarget }) => void;
}): ReactNode {
  const tooltips = useTooltips();
  return (
    <>
      <FieldNote className={tooltips ? dangerText : ON_PAGE.failure} id={id} role="alert">
        {message}
      </FieldNote>
      {onRetry === undefined ? null : (
        <button
          className={`${FIELD_CHOICE} ${linkText}`}
          onClick={onRetry}
          onClickCapture={onRetryCapture}
          type="button"
        >
          <span />
          Retry
        </button>
      )}
    </>
  );
}

/**
 * A multi-pick's Clear, a quiet row on the choices' grid under a rule (the panels design, 4.4);
 * in a popover it sticks to the foot of the list's box, on the panel's ground, over the panel's
 * 4 px inset (`-bottom-1`), and takes that inset as its own bottom padding in place of the
 * panel's (`pb-1`, `-mb-1`). It takes 4 px above its button as it takes 4 px under it (`pt-1`):
 * a sticky box paints its rows in a stacking context of its own, so the `-z-1` that puts another
 * row's press square under its neighbours does not reach past the foot. With a finger the
 * button's 44 px square (`field-control`) stands inside its own foot, never over the choice above
 * it nor outside the box that clips it. The button takes the props the list gives it (its held
 * press).
 */
export function FieldClear({
  footRef,
  sticky,
  words,
  ...button
}: ButtonHTMLAttributes<HTMLButtonElement> & {
  footRef: Ref<HTMLDivElement>;
  sticky: boolean;
  words: string;
}): ReactNode {
  const tooltips = useTooltips();
  return (
    <div
      className={`border-t ${tooltips ? borderDefault : pageHairBorder} ${sticky ? `sticky -bottom-1 -mb-1 pt-1 pb-1 ${tooltips ? card : ON_PAGE.panel}` : ""}`}
      ref={footRef}
    >
      <button
        {...button}
        className={`${FIELD_CHOICE_SHAPE} ${tooltips ? `${textMutedOnSurfaceMuted} ${surfaceMutedHoverBg}` : ON_PAGE.choice}`}
        type="button"
      >
        <span />
        {words}
      </button>
    </div>
  );
}

/**
 * A quiet row at a list's foot, under a rule (the panels design, 4.3): **Clear filters** in the
 * Filter panel and the phone's sheet. The words stand on the content edge, as a row's label does.
 */
export function FieldFoot({
  children,
  label,
  onPress,
}: {
  children: ReactNode;
  /** The row's accessible name where its words are not the whole of it. */
  label?: string;
  onPress: () => void;
}): ReactNode {
  return (
    <div className={`mt-1 border-t pt-1 ${borderDefault}`}>
      <button
        aria-label={label}
        className={`${ROW} flex items-center text-sm ${textMutedOnSurfaceMuted} ${surfaceMutedHoverBg}`}
        data-field-row=""
        onClick={onPress}
        type="button"
      >
        {children}
      </button>
    </div>
  );
}

/** What the arrows walk in a field list: its rows, in the order the list draws them. */
const WALKED = "[data-field-row]";

/** How far each key the list walks steps: one row down or up, or to its first or last row. */
const WALK_STEPS: Readonly<Record<string, number | "first" | "last">> = {
  ArrowDown: 1,
  ArrowUp: -1,
  End: "last",
  Home: "first",
};

/**
 * The list's Up and Down (the panels design, 7): from a row to the next or the one before it, and
 * Home and End to the first and the last, all through the rows of the list the key was pressed in
 * (`root`). A key pressed anywhere but on a row is left to what holds it: an open field's choices
 * walk their own list (`MultiSelect`).
 */
export function walkFieldList(event: KeyboardEvent<HTMLElement>, root: HTMLElement | null): void {
  if (root === null || event.defaultPrevented) return;
  const { key, target } = event;
  const step = WALK_STEPS[key];
  if (step === undefined) return;
  if (!(target instanceof HTMLElement) || !target.matches(WALKED)) return;
  const rows = Array.from(root.querySelectorAll<HTMLElement>(WALKED)).filter(
    (row) => !row.closest("[hidden]")
  );
  const at = rows.indexOf(target);
  if (at === -1) return;
  let next: HTMLElement | undefined;
  if (step === "first") next = rows[0];
  else if (step === "last") next = rows.at(-1);
  else next = rows[at + step];
  if (next === undefined) return;
  event.preventDefault();
  next.focus();
}
