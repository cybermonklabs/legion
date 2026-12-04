import { type ReactNode, useEffect, useId, useRef } from "react";

import { inputMethodKey } from "../hooks/inputMethodKey";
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
  /** How many rows the choice stands for, drawn at the row's end and read with its words as its
   *  name ("Failed 12"); none where the choice counts nothing. */
  readonly count?: number;
  /** What the choice draws right after its words, in a look of the host's own, and reads with
   *  them as its name: the new issue page's view chooser draws each view's count as its view row
   *  does ("Verification 3"); none where the choice draws its words alone. */
  readonly detail?: ReactNode;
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
  /** Told a press on the choice that is already taken, which changes nothing and so tells
   *  `onChange` nothing: a menu whose choices are places hears that the reader pressed the place
   *  they are in. Off, such a press does nothing. */
  readonly onChosenPress?: (value: string) => void;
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
  /** Whether the menu is one pick that a choice ends, as a menu button's menu is: it opens with
   *  the focus on the choice that is taken, Enter on a choice presses it, as Space on the taken
   *  one does, and a choice, a press on the choice that is taken or a press on the trigger closes
   *  it with the focus back on the trigger (`PanelTrigger`'s close, and its
   *  `pressClosesToTrigger`). Off, it opens on its first control, a choice leaves it open, and
   *  Enter on a choice does nothing, as on any radio. */
  readonly closeOnChoice?: boolean;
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
  /** Whether Down and Up on the closed trigger open the menu (`PanelTrigger`). */
  readonly openOnArrow?: boolean;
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
   *  statement rests on" wrapped in 16rem, and its view chooser). */
  readonly widens?: boolean;
}

/** One of a section's choices: a radio, so the browser reads the section as one pick and the
 *  arrow keys walk it. The whole row is the label, which gives it its target, 44 px tall unless
 *  the host's `optionClassName` gives another height. */
function Choice({
  chosen,
  close,
  count,
  detail,
  glyph,
  group,
  height,
  label,
  onChoose,
  onChosenPress,
  value,
}: {
  chosen: boolean;
  /** The panel's close where a choice ends the menu (`closeOnChoice`), else undefined. */
  close: (() => void) | undefined;
  count: number | undefined;
  detail: ReactNode;
  glyph: ReactNode;
  /** The radio group this choice belongs to. */
  group: string;
  /** The row's height classes. */
  height: string;
  label: string;
  onChoose: (value: string) => void;
  onChosenPress: ((value: string) => void) | undefined;
  value: string;
}): ReactNode {
  const radio = useRef<HTMLInputElement>(null);
  // A menu a choice ends opens on the choice that is taken. This effect runs before the panel's
  // own, which finds the focus inside the panel then and leaves it there.
  const opensHere = close !== undefined && chosen;
  useEffect(() => {
    if (opensHere) radio.current?.focus();
  }, [opensHere]);
  // A press on the radio that is checked changes nothing, so the browser sends no change: its
  // click says the reader pressed it, and where a choice ends the menu so do Enter and Space on it.
  const pressChosen = () => {
    onChosenPress?.(value);
    close?.();
  };
  const choose = () => {
    onChoose(value);
    close?.();
  };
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
        onChange={choose}
        onClick={chosen ? pressChosen : undefined}
        // Where a choice ends the menu, Enter on a choice is a press on it, as Enter on a menu
        // button's item is: a radio takes no Enter of its own. Space on the taken one is a press
        // on it too: a checked radio takes Space as no change, and of the engines only Firefox
        // sends its click, so the handler prevents the key's default, no click follows in any
        // engine, and the press is told here once. Space on another choice is the browser's own
        // check, whose change chooses it. Elsewhere Enter does nothing here, as on any radio. An
        // input method's Enter or Space is the method's (`inputMethodKey`).
        onKeyDown={
          close === undefined
            ? undefined
            : (event) => {
                if (inputMethodKey(event)) return;
                if (event.key === "Enter") {
                  event.preventDefault();
                  if (chosen) pressChosen();
                  else choose();
                } else if (event.key === " " && chosen) {
                  event.preventDefault();
                  pressChosen();
                }
              }
        }
        ref={radio}
        type="radio"
        value={value}
      />
      {glyph === undefined ? null : (
        <span aria-hidden="true" className="inline-flex shrink-0">
          {glyph}
        </span>
      )}
      {label}
      {detail === undefined ? null : <> {detail}</>}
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
 * usually sets the banding next. A menu of one pick whose choices are places - the new issue
 * page's view chooser, where a choice is a move to another view - closes on a choice instead
 * (`closeOnChoice`), so the reader sees the view they chose.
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
  closeOnChoice = false,
  head,
  label,
  lengthens = false,
  onOpenChange,
  open,
  openOnArrow,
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
      openOnArrow={openOnArrow}
      panelLabel={label}
      pressClosesToTrigger={closeOnChoice}
      size={size}
      triggerClassName={triggerClassName}
      widens={widens}
    >
      {(close) => (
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
                  close={closeOnChoice ? close : undefined}
                  count={option.count}
                  detail={option.detail}
                  glyph={option.glyph}
                  group={`${id}-${section.id}`}
                  height={optionClassName}
                  key={option.value}
                  label={option.label}
                  onChoose={section.onChange}
                  onChosenPress={section.onChosenPress}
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
