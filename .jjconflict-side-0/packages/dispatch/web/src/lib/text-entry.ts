/** What a control does with the reader's keys, apart from the keyboard registry
 *  (`features/shell/keymap.ts`): a module that reads the reader's acts, such as the Inbox open's
 *  timing in `lib/`, which imports nothing from `features/`, reaches this from programs that have
 *  no Vite types, where `keymap.ts`'s `import.meta.env` does not check. */

/** The `<input>` types whose value is typed text alone, so that their `change` is the commit on
 *  blur of what the reader typed, which Chromium fires as an update takes the focused field away.
 *  `TEXT_INPUT_TYPES` holds these and the date and time types besides, since a digit typed in
 *  one of those edits its value too; but a date or time box fires its `change` at the reader's
 *  pick - in its picker, or with the key that completes the value - as a `<select>` or a
 *  checkbox does, and not on blur (`commitsOnBlur`). */
const COMMIT_ON_BLUR_TYPES: Record<string, true> = {
  email: true,
  number: true,
  password: true,
  search: true,
  tel: true,
  text: true,
  url: true,
};

/** The `<input>` types that take typed text: those whose value is typed text alone
 *  (`COMMIT_ON_BLUR_TYPES`), and the date and time types, whose value a digit typed edits.
 *  Everything else an input can be - checkbox, radio, the button family, file, range, color -
 *  takes no text, so a letter or digit pressed while one has focus on the page is a shortcut, not
 *  typing: ticking a checkbox with the pointer must not silence the page's keys.
 *  `HTMLInputElement.type` normalises a missing or unknown attribute to `text`. */
const TEXT_INPUT_TYPES: Record<string, true> = {
  ...COMMIT_ON_BLUR_TYPES,
  date: true,
  "datetime-local": true,
  month: true,
  time: true,
  week: true,
};

/** Whether `element` takes typed text: a content-editable element, an `<input>` of a text-entry
 *  type (`TEXT_INPUT_TYPES`), or a `<textarea>`. A key pressed on one is the control's own
 *  (`keymap.ts`'s `isEditableTarget`), and a character typed in one is no press of the reader's
 *  (`focus-place.ts`'s `isPress`), since it only edits the field. A walk-back that hands the
 *  focus on passes over every such control (`focus-place.ts`'s `walkBack`), since the reader's
 *  next key would go into it. A date or time box plays two parts: it takes the
 *  reader's keys, so a walk-back passes over it as over a text box, and its `change` and `input`
 *  are the reader's pick, so they count as a press (`isPress`), as a select's do. */
export function takesText(element: Element): boolean {
  if (element instanceof HTMLElement && element.isContentEditable) {
    return true;
  }
  // An `<input>` takes typed text only in the text-entry types; a checkbox, radio or button
  // takes none.
  if (element instanceof HTMLInputElement) {
    return TEXT_INPUT_TYPES[element.type] === true;
  }
  return element.tagName === "TEXTAREA";
}

/** Whether a `change` or an `input` on `element` is typing or its commit on blur, rather than the
 *  reader's pick: on an `<input>` whose value is typed text alone (`COMMIT_ON_BLUR_TYPES`), a
 *  `<textarea>`, or a content-editable element. Every other control fires both at the pick - a
 *  `<select>`, a checkbox, a radio, a file, range or color input, a date or time box - so a
 *  component's focus hand-off reads either as a press of the reader's (`focus-place.ts`'s
 *  `isPress`). An `<input>` of the button family or of type hidden fires neither; it is answered
 *  false, so one sent to it would read as a pick. */
export function commitsOnBlur(element: Element): boolean {
  if (element instanceof HTMLInputElement) {
    return COMMIT_ON_BLUR_TYPES[element.type] === true;
  }
  // Off an `<input>`, an element takes typed text (`takesText`) exactly where a `change` on it is
  // the commit on blur: a `<textarea>` or a content-editable element.
  return takesText(element);
}
