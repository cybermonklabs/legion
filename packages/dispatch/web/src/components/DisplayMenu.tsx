import { type ReactNode, useEffect, useId, useRef } from "react";

import { inputMethodKey } from "../hooks/inputMethodKey";
import { selectedCardBg, textMutedOnCanvas } from "../theme/classes";
import {
  focusVisibleRing,
  textSecondaryOnCanvas,
  textSecondaryOnSurface,
} from "../theme/shell-classes";
import { CONTROL, type ControlSize } from "./control-names";
import { PanelTrigger, type PanelTriggerAppearance } from "./PanelTrigger";

/** One of a section's mutually exclusive choices, as the menu names it. */
export interface DisplayMenuOption {
  /** What the choice draws after its words and reads with them as its name ("Verification 3 ·
   *  1 failing"): more than a number, as a count with its noun and a flag in a colour of its
   *  own; none where the choice draws its words alone. */
  readonly detail?: ReactNode;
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
  /** How the trigger is drawn (`PanelTriggerAppearance`): in the control bar's look where the bar
   *  draws the menu - quiet, and its glyph alone below 640 px of the bar's width, its label still
   *  its name - and in **More**'s item's look where **More** holds it (`role`). A menu outside
   *  any bar is given none and keeps `PanelTrigger`'s own look. */
  readonly appearance?: PanelTriggerAppearance;
  /** Whether the menu is one pick that a choice ends, as a menu button's menu is: it opens with
   *  the focus on the choice that is taken, Enter on a choice presses it, as Space on the taken
   *  one does, and a choice, a press on the choice that is taken or a press on the trigger closes
   *  it with the focus back on the trigger (`PanelTrigger`'s close, and its
   *  `pressClosesToTrigger`). Off, it opens on its first control, a choice leaves it open, and
   *  Enter on a choice does nothing, as on any radio. */
  readonly closeOnChoice?: boolean;
  /** For a caller keeping a test id that a browser row already names, written on the trigger. */
  readonly "data-testid"?: string;
  /** Where a choice puts the reader as a menu a choice ends closes (`closeOnChoice`), for a host
   *  whose work goes on elsewhere: the command bar's mode menu puts the cursor back in the
   *  conversation's box. The menu first closes with the focus on the trigger, as every such
   *  choice closes it, and then calls this, which moves the focus or leaves it there. Escape,
   *  Tab and a press on the trigger still close the menu on the trigger. */
  readonly focusAfterChoice?: () => void;
  /** The panel's name and the trigger's text where the trigger draws its label: **View** in the
   *  Inbox and **Group by** on the Issues tab. */
  readonly label: string;
  readonly onOpenChange: (open: boolean) => void;
  /** The host owns it, so a page keeps one panel open at a time. */
  readonly open: boolean;
  /** Whether Down and Up on the closed trigger open the menu (`PanelTrigger`). */
  readonly openOnArrow?: boolean;
  /** The height of a choice's row in place of the menu's own 44 px, for a page that draws its
   *  list lines at heights of its own (the new issue page's `pageListLine`). */
  readonly optionClassName?: string;
  /** The row around the trigger that the menu stands clear of too, for a trigger in a taller row
   *  (`PanelTrigger`'s `placeClearOf`). */
  readonly placeClearOf?: () => Element | null;
  /** `menuitem` where a menu holds the display menu as one of its items: the control bar's
   *  **More** below 640 px of the bar's width on the Inbox (`MoreMenu`), which draws it in its
   *  own item's look (`appearance`). */
  readonly role?: "menuitem";
  readonly sections: readonly DisplayMenuSection[];
  readonly size?: ControlSize;
  /** What the trigger draws in place of `label`, as an icon beside its words. */
  readonly trigger?: ReactNode;
  /** The host's trigger class when the menu is not given a bar or menu-item appearance. */
  readonly triggerClassName?: string;
  /** The words the trigger shows on hover, which name neither it nor the menu (`PanelTrigger`'s
   *  `hint`). */
  readonly triggerHint?: string;
}

/** One of a section's choices: a radio, so the browser reads the section as one pick and the
 *  arrow keys walk it. The whole row is the label, which gives it its target, 44 px tall unless
 *  the host's `optionClassName` gives another height. */
function Choice({
  chosen,
  close,
  detail,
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
  detail: ReactNode;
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
      {label}
      {detail === undefined ? null : <> {detail}</>}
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
 * usually sets the banding next. A menu of one pick - the new issue page's view chooser, where a
 * choice is a move to another view, and the command bar's mode menu - closes on a choice instead
 * (`closeOnChoice`), so the reader sees what they chose.
 *
 * A section's value is a plain `string` because a menu holds sections of different value types at
 * once - the Inbox's sort, its banding and its thread order are three unrelated unions - and one
 * type parameter cannot stand for all of them. The caller, which knows each section's own type,
 * narrows the value it is handed back.
 */
export function DisplayMenu({
  appearance,
  closeOnChoice = false,
  "data-testid": testId,
  focusAfterChoice,
  label,
  onOpenChange,
  open,
  openOnArrow,
  optionClassName = "min-h-11",
  placeClearOf,
  role,
  sections,
  size,
  trigger,
  triggerClassName,
  triggerHint,
}: DisplayMenuProps): ReactNode {
  const id = useId();
  const triggerAppearance: PanelTriggerAppearance | undefined =
    appearance ??
    (triggerClassName === undefined ? undefined : { className: triggerClassName, kind: "class" });
  return (
    <PanelTrigger
      align={role === undefined ? "left" : "right"}
      appearance={triggerAppearance}
      control={CONTROL.displayMenu}
      data-testid={testId}
      handOffOnPress={!closeOnChoice}
      hint={triggerHint}
      label={trigger ?? label}
      onOpenChange={onOpenChange}
      open={open}
      openOnArrow={openOnArrow}
      panelLabel={label}
      placeClearOf={placeClearOf}
      pressClosesToTrigger={closeOnChoice}
      role={role}
      size={size}
    >
      {(close) => {
        // A choice that ends the menu closes it on the trigger, and then puts the reader where the
        // host goes on, where it names a place (`focusAfterChoice`).
        const closeChosen = () => {
          close();
          focusAfterChoice?.();
        };
        return sections.map((section) => (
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
                close={closeOnChoice ? closeChosen : undefined}
                detail={option.detail}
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
        ));
      }}
    </PanelTrigger>
  );
}
