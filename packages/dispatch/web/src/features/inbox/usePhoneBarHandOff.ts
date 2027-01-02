import { type RefObject, useEffect } from "react";
import { PHONE_READING_STRIP } from "../../components/list-pane/useListFocus";
import { armAtRowMarks } from "../../lib/arm-hand-off";
import { focusLost } from "../../lib/focus-loss";
import { firstFocusableIn } from "../../lib/focusable";
import { pressMadeIn } from "../../lib/reader-press";
import type { InboxListPane } from "./inbox-list-pane";
import type { InboxSelection } from "./useInboxSelection";

export function usePhoneBarHandOff({
  barByReader,
  barRef,
  barShown,
  handle,
  phoneItemControlsHost,
}: Pick<InboxSelection, "barByReader" | "barRef" | "barShown"> & {
  readonly handle: RefObject<InboxListPane | null>;
  readonly phoneItemControlsHost: HTMLElement | null;
}): (list: InboxListPane) => void {
  // A press on a row's mark arms the phone's hand-off between its bars (below) while that hand-off
  // has a control of those bars noted (`phoneBarFocus`), as the selection bar arms one while it is
  // drawn (`SelectionBar`): with no bar drawn yet, nothing else arms for the mark whose tick brings
  // the bar, and a click that moves no focus, as a script's does, leaves the focus on the list's
  // own bar, which the bar's coming hides. A press that focuses the mark first has dropped the
  // note (`followFocus`), so it arms nothing here. Heard on the document (`armAtRowMarks`), before
  // the row's own handler marks the row. What it accepts reads refs alone, so it binds once on
  // mount.
  useEffect(
    () =>
      armAtRowMarks((mark) => {
        const list = handle.current;
        return (
          list !== null &&
          list.phoneBarFocus.current !== null &&
          list.refs.region.current?.contains(mark) === true
        );
      }),
    [handle]
  );
  // The phone's hand-off between its bars (`phoneBarFocus`). On a phone the selection bar stands
  // in the reading strip's place, and in the list's own bar's, while rows are marked: its coming
  // takes away the strip's control that held the focus, or hides the list bar's, and its going
  // takes away the item control it held, each with no focus event, so the note made before the
  // commit is read after it. Where that coming or going is the reader's own act - a change of the
  // marks of theirs made the bar stand as it now does (`barByReader`), and a press or a key of
  // theirs made in this Inbox is still armed (`pressMadeIn`, read of the bar or strip the control
  // stood in, which may have gone with it, and of the Inbox's region) - the focus goes,
  // with no scroll, to the same item control in the bar or the strip that came, else to the
  // reading view's own stop (`paneScroller`), else to the bar's first control, and only where no
  // other control has taken the focus in the meantime. The reader's acts that bring the bar or
  // take it away arm so: their `x` or Shift+X on the noted control (`armPhoneBarKey`), a press on
  // a row's mark (above), and Clear selection or a bar action whose write empties the selection,
  // which arm at the bar's root (`SelectionBar`). Escape from a control of the bar over the
  // reading view leaves the view (`leave-reading`) and keeps the marks, so it drops the note rather
  // than taking the bar away. A coming or going the reader did not cause - a refetch, or another
  // session's change, that takes the marked rows out of the list, whatever press of theirs is live,
  // such as a Reply still out - leaves the focus where the loss left it, on the body, and nothing
  // scrolls, as `components/focus-place.ts` answers every such loss. The note is dropped once the
  // page is no longer the phone's, or the reading view shows another row.
  const handPhoneBar = (list: InboxListPane) => {
    const { phoneBarFocus } = list;
    const held = phoneBarFocus.current;
    if (held === null) return;
    const stillFocused = document.activeElement === held.element;
    if (!list.phonePage || held.row !== list.refs.pane.current?.dataset.inboxReadingRow) {
      phoneBarFocus.current = null;
      return;
    }
    if (held.selected === barShown) {
      if (!stillFocused) phoneBarFocus.current = null;
      return;
    }
    if (!stillFocused && !focusLost()) {
      phoneBarFocus.current = null;
      return;
    }
    const region = list.refs.region.current;
    if (!barByReader() || (!pressMadeIn(held.place) && (region === null || !pressMadeIn(region)))) {
      phoneBarFocus.current = null;
      return;
    }
    const bar = barRef.current;
    const destination = barShown ? bar : list.refs.pane.current?.querySelector(PHONE_READING_STRIP);
    const match =
      held.matchingControl === undefined
        ? null
        : destination?.querySelector<HTMLElement>(held.matchingControl);
    // The item buttons appear in the commit after the bar supplies their portal host.
    if (
      barShown &&
      list.phoneReading &&
      match == null &&
      held.matchingControl !== undefined &&
      phoneItemControlsHost === null
    ) {
      return;
    }
    phoneBarFocus.current = null;
    const target =
      match ??
      (list.phoneReading
        ? list.paneScroller()
        : bar === null
          ? null
          : firstFocusableIn(bar, () => true));
    target?.focus({ preventScroll: true });
  };
  return handPhoneBar;
}
