import { type ReactNode, useId } from "react";

import { selectedCardBg, textMutedOnCanvas, textMutedOnSelectedCard } from "../theme/classes";
import {
  focusVisibleRing,
  textSecondaryOnCanvas,
  textSecondaryOnSurface,
} from "../theme/shell-classes";
import { CONTROL, type ControlSize } from "./control-names";
import { PanelTrigger } from "./PanelTrigger";

/** One of a section's mutually exclusive choices, as the menu names it. */
export interface DisplayMenuOption {
  /** How many rows the choice stands for, drawn after its words and read with them as its name
   *  ("Failed 12"); none where the choice counts nothing. */
  readonly count?: number;
  /** A shape drawn before its words that repeats what they say (a state's), hidden from
   *  assistive technology since the words already name the choice. */
  readonly glyph?: ReactNode;
  readonly label: string;
  readonly value: string;
}

/** One pick the menu offers: a heading and the choices under it. */
export interface DisplayMenuSection {
  /** Tells this section's radios apart from the next section's, and is the React `key` of the
   *  section's `fieldset`; never read by anything else. */
  readonly id: string;
  /** The section's heading; a section with none - a lone choice that stands for every other,
   *  as "All" does - draws no `legend`. */
  readonly label?: string;
  readonly onChange: (value: string) => void;
  readonly options: readonly DisplayMenuOption[];
  /** Which option is taken. A value naming no option leaves the section with none checked. */
  readonly value: string;
}

export interface DisplayMenuProps {
  /** Which side of the trigger the panel lines up with (`PanelTrigger`). */
  readonly align?: "left" | "right";
  /** The trigger's accessible name where what it draws says no words, as an icon does; drawn as
   *  no tooltip. */
  readonly ariaLabel?: string;
  /** What the panel draws above its sections, as a page's filter draws its words box. */
  readonly head?: ReactNode;
  /** The panel's name, and the trigger's text where it draws nothing else (`trigger`): the
   *  Inbox's menu is **View**. */
  readonly label: string;
  /** Whether the panel takes the height its choices need, cut only to the room down to the
   *  window's foot, rather than stop at 20rem (`PanelTrigger`): the new issue page's Filter menu. */
  readonly lengthens?: boolean;
  readonly onOpenChange: (open: boolean) => void;
  /** The host owns it, so a page keeps one panel open at a time. */
  readonly open: boolean;
  /** The height of a choice's row in place of the menu's own 44 px, for a page that draws its
   *  list lines at heights of its own (the new issue page's `pageListLine`). */
  readonly optionClassName?: string;
  readonly sections: readonly DisplayMenuSection[];
  readonly size?: ControlSize;
  /** What the trigger draws in place of `label`, as an icon beside its words. */
  readonly trigger?: ReactNode;
  /** For a trigger with a look of its own (`PanelTrigger`). */
  readonly triggerClassName?: string;
  /** Whether the panel widens to its widest choice, each choice one line, from the frame's own
   *  16rem up to the window's width (`PanelTrigger`): for a page whose list lines are one line
   *  each (the new issue page's Filter menu, whose Decisions part "Agent decisions that no
   *  statement rests on" wrapped in 16rem). */
  readonly widens?: boolean;
}

/** One of a section's choices: a radio, so the browser reads the section as one pick and the
 *  arrow keys walk it. The whole row is the label, which is what gives it its 44 px target. */
function Choice({
  chosen,
  count,
  glyph,
  group,
  height,
  label,
  onChoose,
  value,
}: {
  chosen: boolean;
  count: number | undefined;
  glyph: ReactNode;
  /** The radio group this choice belongs to. */
  group: string;
  /** The row's height classes. */
  height: string;
  label: string;
  onChoose: (value: string) => void;
  value: string;
}): ReactNode {
  return (
    <label
      className={`flex ${height} w-full cursor-pointer items-center gap-2 rounded px-2 text-left text-sm ${
        chosen ? `font-semibold ${selectedCardBg} ${textSecondaryOnSurface}` : textSecondaryOnCanvas
      }`}
    >
      <input
        checked={chosen}
        className={`size-4 shrink-0 outline-none focus-visible:ring-2 ${focusVisibleRing}`}
        name={group}
        onChange={() => onChoose(value)}
        type="radio"
        value={value}
      />
      {glyph === undefined ? null : (
        <span aria-hidden="true" className="inline-flex shrink-0">
          {glyph}
        </span>
      )}
      {label}
      {/* The count keeps one shade on the row's resting surface and on its chosen fill
          (`classes.ts`'s stronger muted shade, which clears AA on both). */}
      {count === undefined ? null : (
        <>
          {" "}
          <span className={`ml-auto shrink-0 text-xs font-medium ${textMutedOnSelectedCard}`}>
            {count}
          </span>
        </>
      )}
    </label>
  );
}

/**
 * The one display menu: the button that opens a page's list settings - how the list is ordered,
 * how it is banded, which of its lists is showing - and the panel holding them, one `fieldset`
 * with a `legend` per pick so the browser reads each section as one choice rather than as a
 * handful of loose controls.
 *
 * It is one `PanelTrigger` under its own name, so the display menu is dismissed, placed and named
 * by the rules every other panel in Dispatch follows, and a row finds it by `data-control` rather
 * than by a hook of one page's own. A choice leaves the panel open: a reader setting the order
 * usually sets the banding next.
 *
 * A section's value is a plain `string` because a menu holds sections of different value types at
 * once - the Inbox's sort, its banding and its thread order are three unrelated unions - and one
 * type parameter cannot stand for all of them. The caller, which knows each section's own type,
 * narrows the value it is handed back.
 *
 * A page's filter draws its narrowing in the same menu (the new issue page's Filter control):
 * the words box above the sections (`head`), each choice's count and shape beside its words, a
 * lone choice with no heading that stands for the rest ("All"), and its own trigger and row
 * heights, each a prop of this one menu rather than a menu of its own.
 */
export function DisplayMenu({
  align,
  ariaLabel,
  head,
  label,
  lengthens = false,
  onOpenChange,
  open,
  optionClassName = "min-h-11",
  sections,
  size,
  trigger,
  triggerClassName,
  widens = false,
}: DisplayMenuProps): ReactNode {
  const id = useId();
  return (
    <PanelTrigger
      align={align}
      ariaLabel={ariaLabel}
      control={CONTROL.displayMenu}
      label={trigger ?? label}
      lengthens={lengthens}
      onOpenChange={onOpenChange}
      open={open}
      panelLabel={label}
      size={size}
      triggerClassName={triggerClassName}
      widens={widens}
    >
      {() => (
        <>
          {head}
          {sections.map((section) => (
            <fieldset className="py-1" key={section.id}>
              {section.label === undefined ? null : (
                <legend
                  className={`px-2 pb-1 text-xs font-semibold tracking-wide uppercase ${textMutedOnCanvas}`}
                >
                  {section.label}
                </legend>
              )}
              {section.options.map((option) => (
                <Choice
                  chosen={option.value === section.value}
                  count={option.count}
                  glyph={option.glyph}
                  group={`${id}-${section.id}`}
                  height={optionClassName}
                  key={option.value}
                  label={option.label}
                  onChoose={section.onChange}
                  value={option.value}
                />
              ))}
            </fieldset>
          ))}
        </>
      )}
    </PanelTrigger>
  );
}
