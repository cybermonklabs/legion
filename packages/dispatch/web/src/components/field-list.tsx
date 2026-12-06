import { type KeyboardEvent, type ReactNode, useLayoutEffect, useRef, useState } from "react";

import { surfaceMutedHoverBg, textPrimaryOnSurfaceMuted } from "../theme/classes";
import {
  borderDefault,
  borderStrong,
  borderTransparent,
  focusVisibleRing,
  linkText,
  primaryButtonBg,
  surfaceMutedBg,
  textMutedOnSurface,
  textMutedOnSurfaceMuted,
} from "../theme/shell-classes";

/**
 * The field list: one column of rows, each a field's label and its value on named tracks, which
 * the Inbox's **Filter** panel, its **View** menu and the phone's options sheet draw (the panels
 * design, dispatch://INFRA-6758/artifact/panels-design-md, 4.2). A row is 12 px of inset, the
 * label track (88 px, which holds the longest label of either panel, "Thread order"), 8 px, the
 * value track (140 px), 8 px, the mark track (16 px, the chevron or a ×) and 12 px of inset: 284
 * px, the panel's own width inside its 4 px inset and 1 px edge (`PanelTrigger`'s `fields`). A
 * row is 28 px tall with a fine pointer and 36 px with a coarse one, the bar's own heights
 * (`bar-control`, `styles.css`), whatever its words.
 *
 * A field's choices stand under its row on one grid of their own: a 20 px mark column on the
 * content edge, 8 px, the words, then a count on the right edge. The search line, a note, an
 * error and the field's Clear stand on the same grid, so their words start where the choices'
 * words start.
 */

/** The three tracks of a field row: label, value and mark, 8 px apart. */
const FIELD_TRACKS = "grid grid-cols-[88px_140px_16px] items-center gap-x-2";

/** What every row of the list shares: the bar's height (`bar-control`), the content edge 16 px
 *  from the panel's (12 px inside the panel's 4 px inset), the hover fill on a 6 px radius, and
 *  the keyboard's ring. Rows never shrink when the panel is cut: its box scrolls instead.
 *  Shrinking changes the content height that AnchoredPanel uses to decide whether to cut it. */
const ROW = `bar-control w-full shrink-0 rounded-md px-3 text-left outline-none focus-visible:ring-2 ${focusVisibleRing}`;

/** A field row's class: the label, value and mark tracks, filled while its choices are open, as a
 *  hovered row is. `data-field-row` on the row is what the panel's arrows walk. */
export function fieldRowClass(open: boolean): string {
  return `${ROW} ${FIELD_TRACKS} ${surfaceMutedHoverBg} ${open ? surfaceMutedBg : ""}`;
}

/** A row of the list that is no field: a held section's row, which takes no press. */
export const FIELD_STILL_ROW = `bar-control w-full shrink-0 ${FIELD_TRACKS} px-3`;

/** One choice of an open field: the mark column on the content edge, the words 28 px in, and a
 *  count on the right edge. */
export const FIELD_CHOICE = `${ROW} grid grid-cols-[20px_minmax(0,1fr)_auto] items-center gap-x-2 text-sm ${surfaceMutedHoverBg}`;

/** A line under a field's choices on their grid - a note, an empty or a failed list - whose words
 *  start where the choices' words start. */
export const FIELD_NOTE = "grid grid-cols-[20px_minmax(0,1fr)] gap-x-2 px-3 py-1 text-sm";

/** The words a row says while its field holds nothing: any value goes. */
const FIELD_ANY = "Any";

/** A line under a field's choices (`FIELD_NOTE`): an empty mark track, then its words. */
export function FieldNote({
  children,
  className,
}: {
  children: ReactNode;
  className: string;
}): ReactNode {
  return (
    <p className={`${FIELD_NOTE} ${className}`}>
      <span />
      {children}
    </p>
  );
}

/**
 * A field row's face: the label on its track (12 px, Part 3's field label), the value on its own
 * (`FieldValue`, or any node a host gives), and the mark, drawn hidden from a screen reader,
 * which hears the row's own name.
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

/**
 * A group's heading (the panels design, 4.2): 12 px, weight 600, sentence case, on a 28 px line of
 * its own with its words 4 px above its foot, under a 1 px rule that splits it from the group
 * before it (`rule`). A label and a heading share the meta size: the heading is told apart by its
 * weight, its own line and the rule over it.
 */
function FieldHeading({
  children,
  id,
  rule,
}: {
  children: ReactNode;
  id?: string;
  rule: boolean;
}): ReactNode {
  return (
    <div
      className={`flex h-7 items-end px-3 pb-1 text-xs font-semibold ${textMutedOnSurface} ${
        rule ? `mt-1 border-t ${borderDefault}` : ""
      }`}
      id={id}
    >
      {children}
    </div>
  );
}

/** A group of the list under its heading: a `fieldset` named by the heading, so a reader hears
 *  the rows' group and a row finds each group by its name. `min-w-0` takes off a fieldset's own
 *  floor at its content's width, so a row's value still ends in its ellipsis. */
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
      <FieldHeading id={id} rule={rule}>
        {heading}
      </FieldHeading>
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
        checked ? `${borderTransparent} ${primaryButtonBg}` : borderStrong
      }`}
    >
      {checked ? "✓" : ""}
    </span>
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
 * The list's Up and Down (the panels design, 7): from a row to the next or the one before it,
 * and Home and End to the first and the last, all through the rows of the list the key was
 * pressed in (`root`). A key pressed anywhere but on a row is left to what holds it: an open
 * field's choices walk their own list (`MultiSelect`, `DisplayFields`).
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
