import type { KeyboardEvent } from "react";

import { inputMethodKey } from "../../hooks/inputMethodKey";

/** What closes an editor of a sidebar row on Escape, wherever in it the press lands: the box,
 *  Save or Cancel - the parent's and the route's (`IssueHeaderForms`), and the Blocked by row's
 *  (`BlockedByControl`), whose `onCancel` holds the editor open while its save is out. The page's
 *  own Escape, which closes a phone's sheet through the key registry's dialog binding
 *  (`useDialog`), takes a press inside a field and passes over one already `defaultPrevented`
 *  (`keymap.ts`); unmarked, one Escape would close the editor and the sheet around it with it,
 *  so every press the editor takes is marked and goes no further.
 *
 *  The Escape that drops an input method's composition is no key of the reader's - it gives up
 *  the composition, not the edit - so it closes nothing. Safari sends it after its
 *  compositionend, with `isComposing` false and keyCode 229 (`inputMethodKey`): that press is
 *  marked all the same, so an enclosing Escape that passes over a press already taken leaves it
 *  alone too, as the key registry does with every input method's key. A press still composing
 *  is the input method's alone. */
export function closesOnEscape(onCancel: () => void) {
  return (event: KeyboardEvent<HTMLFormElement>) => {
    if (event.key !== "Escape") return;
    if (inputMethodKey(event)) {
      if (!event.nativeEvent.isComposing) event.preventDefault();
      return;
    }
    event.preventDefault();
    event.stopPropagation();
    onCancel();
  };
}
