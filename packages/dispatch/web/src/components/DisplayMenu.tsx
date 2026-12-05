import { type KeyboardEvent, type ReactNode, useEffect, useId, useRef, useState } from "react";

import { inputMethodKey } from "../hooks/inputMethodKey";
import { hasFocusVisibleRing, selectedCardBg, textMutedOnCanvas } from "../theme/classes";
import {
  focusVisibleRing,
  textMutedOnSurfaceMuted,
  textSecondaryOnCanvas,
  textSecondaryOnSurface,
} from "../theme/shell-classes";
import { CONTROL, type ControlSize } from "./control-names";
import { ChevronIcon } from "./DisclosureToggle";
import {
  FIELD_CHOICE,
  FIELD_NOTE,
  FIELD_STILL_ROW,
  FieldGroup,
  FieldMark,
  FieldRowFace,
  FieldValue,
  fieldRowClass,
  walkFieldList,
} from "./field-list";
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
  /** The heading of the group the section stands in, in the fields layout (`DisplayMenuProps`'s
   *  `layout`): **List** over the Inbox's sort and grouping, **Threads** over its thread order.
   *  The sections after it under the same heading stand in the same group. */
  readonly group?: string;
  /** A section the page holds at one value, in the fields layout: its row shows `value` with no
   *  chevron and takes no press, and `reason` stands under it, once under every held row that
   *  gives the same reason (Primer: a held row says why). The Inbox's Done holds its sort and its
   *  grouping (the panels design, 5). */
  readonly held?: { readonly reason: string; readonly value: string };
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
  /** The panel's name and the trigger's text where the trigger draws its label: **View** in the
   *  Inbox and **Group by** on the Issues tab. */
  readonly label: string;
  /** How the panel lays its sections out: `list`, the default, one `fieldset` per section with
   *  every choice shown under its heading; or `fields`, a field list (`field-list.tsx`; the
   *  panels design, 5): each section a row naming its choice, which opens the section's choices
   *  under it, one at a time, its groups under their headings (`group`), in a frame as wide as
   *  the rows (`PanelTrigger`'s `fields`) that stands under the trigger's right edge. */
  readonly layout?: "fields" | "list";
  readonly onOpenChange: (open: boolean) => void;
  /** The host owns it, so a page keeps one panel open at a time. */
  readonly open: boolean;
  /** Whether Down and Up on the closed trigger open the menu (`PanelTrigger`). */
  readonly openOnArrow?: boolean;
  /** The height of a choice's row in place of the menu's own 44 px, for a page that draws its
   *  list lines at heights of its own (the new issue page's `pageListLine`). */
  readonly optionClassName?: string;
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

/** One choice of an open section in the fields layout: a radio the row's words label, drawn as a
 *  check row (the panels design, 5) - the check in the selected blue at the start of the mark
 *  column on the chosen one, nothing on the others - so the browser still reads the section as
 *  one pick. Its arrows walk the section's choices without choosing one, and Enter or Space
 *  chooses (`choose`): a choice is one press, never a move of the focus. */
function FieldChoice({
  chosen,
  choose,
  detail,
  group,
  label,
  value,
}: {
  chosen: boolean;
  /** Takes this choice, or tells the section the taken one was pressed again, and closes it. */
  choose: (value: string) => void;
  detail: ReactNode;
  group: string;
  label: string;
  value: string;
}): ReactNode {
  const walk = (event: KeyboardEvent<HTMLInputElement>) => {
    if (inputMethodKey(event)) return;
    if (event.key === "Enter" || (event.key === " " && chosen)) {
      event.preventDefault();
      choose(value);
      return;
    }
    if (event.key !== "ArrowDown" && event.key !== "ArrowUp") return;
    // The browser's own arrows would check the next radio, which here would choose it.
    event.preventDefault();
    const radios = Array.from(
      event.currentTarget.closest("fieldset")?.querySelectorAll("input") ?? []
    );
    const at = radios.indexOf(event.currentTarget);
    radios[at + (event.key === "ArrowDown" ? 1 : -1)]?.focus();
  };
  return (
    <label
      className={`${FIELD_CHOICE} cursor-pointer has-focus-visible:ring-2 ${hasFocusVisibleRing}`}
    >
      <input
        checked={chosen}
        className="sr-only"
        name={group}
        onChange={() => choose(value)}
        onClick={chosen ? () => choose(value) : undefined}
        onKeyDown={walk}
        type="radio"
        value={value}
      />
      <FieldMark checked={chosen} multiple={false} />
      <span className="truncate">{label}</span>
      <span className={`text-xs tabular-nums ${textMutedOnSurfaceMuted}`}>{detail}</span>
    </label>
  );
}

/**
 * The sections of a display menu as a field list (the panels design, 5): the View panel's
 * content, and the same rows in the phone's options sheet, which draws them in place of the View
 * trigger (`ControlRow`'s `phone`). Each section is a row - its label, the label of its taken
 * choice, and the chevron - and a press on it, or Enter, Space or Right, opens its choices under
 * it in a `fieldset` named for it and closes any other: one section open at a time, the focus on
 * its taken choice. A choice applies at once, closes its section and puts the focus back on its
 * row; the panel stays open. Left or Escape in an open section closes it the same way. A held
 * section (`held`) shows its value with no chevron, takes no press, and its reason stands under
 * it. Sections under one `group` stand in a `group` named by its heading, a rule between groups.
 */
export function DisplayFields({
  rule = false,
  sections,
}: {
  /** Whether the first group's heading stands under a rule too, as it does where the list
   *  follows other rows: the phone's sheet, after its Filter group. */
  rule?: boolean;
  sections: readonly DisplayMenuSection[];
}): ReactNode {
  const id = useId();
  const root = useRef<HTMLDivElement>(null);
  const [openSection, setOpenSection] = useState<string | undefined>(undefined);
  const rows = useRef(new Map<string, HTMLButtonElement>());
  // The taken choice of the section a row just opened takes the focus, as a menu button's list
  // opens on its taken item.
  const opened = useRef<string | undefined>(undefined);
  useEffect(() => {
    const section = opened.current;
    opened.current = undefined;
    if (section === undefined || section !== openSection) return;
    const choices = root.current?.querySelector(`[data-field-section="${section}"]`);
    (
      choices?.querySelector<HTMLInputElement>("input:checked") ??
      choices?.querySelector<HTMLInputElement>("input")
    )?.focus();
  }, [openSection]);
  const closeTo = (section: string) => {
    setOpenSection(undefined);
    rows.current.get(section)?.focus();
  };
  // Escape in an open section closes the section alone, with the focus back on its row, and the
  // panel stays open (the panels design, 7): heard on the window's capture, before the panel's own
  // Escape on the document's (`AnchoredPanel`), and stopped there. Escape on a row is the
  // panel's, which it closes. An input method's Escape is the method's (`inputMethodKey`).
  // biome-ignore lint/correctness/useExhaustiveDependencies: `closeTo` reads refs and a state setter alone; the open section is what this answers.
  useEffect(() => {
    if (openSection === undefined) return;
    const closeOnEscape = (event: globalThis.KeyboardEvent) => {
      if (event.key !== "Escape" || inputMethodKey(event)) return;
      const target = event.target;
      const choices = root.current?.querySelector(`[data-field-section="${openSection}"]`);
      if (!(target instanceof Node) || choices?.contains(target) !== true) return;
      event.preventDefault();
      event.stopPropagation();
      closeTo(openSection);
    };
    window.addEventListener("keydown", closeOnEscape, true);
    return () => window.removeEventListener("keydown", closeOnEscape, true);
  }, [openSection]);
  // The sections in runs under one heading each, in their order.
  const groups: { heading: string | undefined; sections: DisplayMenuSection[] }[] = [];
  for (const section of sections) {
    const last = groups.at(-1);
    if (last !== undefined && last.heading === section.group) last.sections.push(section);
    else groups.push({ heading: section.group, sections: [section] });
  }
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the handler only moves the focus between the rows the list already holds (`walkFieldList`), so the list needs no role of its own.
    <div className="flex flex-col" onKeyDown={(event) => walkFieldList(event, root.current)} ref={root}>
      {groups.map((group, index) => (
        <FieldGroup
          heading={group.heading}
          id={`${id}-group-${index}`}
          key={group.sections[0]?.id ?? index}
          rule={rule || index > 0}
        >
          {group.sections.map((section, at) => {
            const reason = section.held?.reason;
            // The reason stands once, under the last held row that gives it.
            const reasonHere =
              reason !== undefined && group.sections[at + 1]?.held?.reason !== reason;
            if (section.held !== undefined) {
              return (
                <div key={section.id}>
                  <div className={FIELD_STILL_ROW} data-field-held="">
                    <FieldRowFace
                      label={section.label ?? ""}
                      mark={null}
                      value={<FieldValue values={[section.held.value]} />}
                    />
                  </div>
                  {reasonHere ? (
                    <p className={`${FIELD_NOTE} ${textMutedOnSurfaceMuted}`}>
                      <span />
                      {reason}
                    </p>
                  ) : null}
                </div>
              );
            }
            const open = openSection === section.id;
            const choicesId = `${id}-${section.id}-choices`;
            const taken = section.options.find((option) => option.value === section.value);
            const choose = (value: string) => {
              if (value === section.value) section.onChosenPress?.(value);
              else section.onChange(value);
              closeTo(section.id);
            };
            return (
              <div key={section.id}>
                <button
                  aria-controls={open ? choicesId : undefined}
                  aria-expanded={open}
                  className={fieldRowClass(open)}
                  data-field-row=""
                  onClick={() => {
                    if (!open) opened.current = section.id;
                    setOpenSection(open ? undefined : section.id);
                  }}
                  onKeyDown={(event) => {
                    if (event.key !== "ArrowRight" || open) return;
                    event.preventDefault();
                    opened.current = section.id;
                    setOpenSection(section.id);
                  }}
                  ref={(row) => {
                    if (row === null) rows.current.delete(section.id);
                    else rows.current.set(section.id, row);
                  }}
                  type="button"
                >
                  <FieldRowFace
                    label={section.label ?? ""}
                    mark={<ChevronIcon expanded={open} />}
                    value={<FieldValue values={taken === undefined ? [] : [taken.label]} />}
                  />
                </button>
                {open ? (
                  // biome-ignore lint/a11y/noStaticElementInteractions: the handler only closes the section on Left, which the radios inside it take no action on (their own arrows are Up and Down), so the group needs no role beyond its own.
                  <fieldset
                    aria-label={section.label}
                    className="flex flex-col pb-1"
                    data-field-section={section.id}
                    id={choicesId}
                    onKeyDown={(event) => {
                      if (inputMethodKey(event)) return;
                      if (event.key !== "ArrowLeft") return;
                      event.preventDefault();
                      event.stopPropagation();
                      closeTo(section.id);
                    }}
                  >
                    {section.options.map((option) => (
                      <FieldChoice
                        choose={choose}
                        chosen={option.value === section.value}
                        detail={option.detail}
                        group={`${id}-${section.id}`}
                        key={option.value}
                        label={option.label}
                        value={option.value}
                      />
                    ))}
                  </fieldset>
                ) : null}
              </div>
            );
          })}
        </FieldGroup>
      ))}
    </div>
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
 */
export function DisplayMenu({
  appearance,
  closeOnChoice = false,
  label,
  layout = "list",
  onOpenChange,
  open,
  openOnArrow,
  optionClassName = "min-h-11",
  role,
  sections,
  size,
  trigger,
  triggerClassName,
}: DisplayMenuProps): ReactNode {
  const id = useId();
  const triggerAppearance: PanelTriggerAppearance | undefined =
    appearance ??
    (triggerClassName === undefined ? undefined : { className: triggerClassName, kind: "class" });
  const fields = layout === "fields";
  return (
    <PanelTrigger
      // A field list stands under the trigger's right edge, under the button that opened it.
      align={role === undefined && !fields ? "left" : "right"}
      appearance={triggerAppearance}
      control={CONTROL.displayMenu}
      fields={fields}
      label={trigger ?? label}
      onOpenChange={onOpenChange}
      open={open}
      openOnArrow={openOnArrow}
      panelLabel={label}
      pressClosesToTrigger={closeOnChoice}
      role={role}
      size={size}
    >
      {(close) =>
        fields ? (
          <DisplayFields sections={sections} />
        ) : (
          sections.map((section) => (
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
          ))
        )
      }
    </PanelTrigger>
  );
}
