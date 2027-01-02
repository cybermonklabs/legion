import type { RefObject } from "react";
import { ROW_OWNER_SELECTOR } from "../../components/list-pane/row-pane-keys";
import type { ListMarks } from "../../components/MultiSelect";
import type { SelectionOverflow } from "../../components/SelectionBar";
import { type KeyBinding, takesText } from "../../hooks/keymap";
import { outsideAskCard } from "./ask-card";
import { askCardActions } from "./ask-card-keys";
import { DONE_AGREE_SELECTOR, DONE_CHANGE_SELECTOR } from "./DoneControls";
import type { DismissedWindowHandle } from "./dismissed-window";
import type { InboxListPane } from "./inbox-list-pane";
import { type InboxListRow, rowId } from "./list-row";
import { ROW_SNOOZE_SELECTOR } from "./SnoozeControl";
import { isSnoozed } from "./snooze";
import { dismissRow, type InboxDismissRow, offersMute } from "./useInboxDismiss";
import type { InboxSelection } from "./useInboxSelection";

const BULK_PICKER_ATTRIBUTE = "data-inbox-bulk-snooze";
export const BULK_PICKER_MARKS: ListMarks = { trigger: { [BULK_PICKER_ATTRIBUTE]: "" } };
/** The bulk bar's snooze picker, its list's trigger: `h` hands it focus and Escape takes it back
 *  to the list. */
export const BULK_PICKER_SELECTOR = `[${BULK_PICKER_ATTRIBUTE}]`;

/** The Done control `selector` names on the row the keys act on: the row the column or the
 *  reading view shows, else the focused row; null where it draws none. */
function doneControlInHand(list: InboxListPane, selector: string): HTMLElement | null {
  const row = list.keysOnShownRow ? list.selectedRow() : list.focusedRow();
  return row?.querySelector<HTMLElement>(selector) ?? null;
}

/** Below 1280 px with no row open, whether the focused short row is a question its view's head
 *  draws a Snooze for: one the reader has not snoozed already. */
function focusedAskToSnooze(list: InboxListPane): boolean {
  const row = list.handRow();
  return row?.kind === "ask" && !isSnoozed(row.ask);
}

/** The row `x` marks, by its own `rowId`: asks and threads alike, since the bulk bar now offers
 *  each kind its own press. An answered ask of Done is marked only while it carries its
 *  dismissed thread, which the bar's Move to Inbox can take: nothing else acts on it. */
function markableRow(list: InboxListPane): string | undefined {
  const row = list.handRow();
  if (row === undefined) return undefined;
  return row.kind === "answered" && row.answered.thread === undefined ? undefined : rowId(row);
}

export function ownPage(list: InboxListPane): string | undefined {
  const owner = list.inHand(ROW_OWNER_SELECTOR);
  const row = list.handRow();
  if (owner === null) {
    return row?.kind === "answered" ? row.answered.entries[0].ref : undefined;
  }
  return list.mode === "list" && row?.kind !== "ask" && owner instanceof HTMLAnchorElement
    ? owner.href
    : undefined;
}

export function inboxKeys(
  list: InboxListPane,
  {
    barOpen,
    byId,
    canDismiss,
    dismissedWindow,
    done,
    onCompose,
    phoneOverflow,
    pickerOrigin,
    selection,
  }: {
    readonly barOpen: boolean;
    readonly byId: ReadonlyMap<string, InboxListRow>;
    readonly canDismiss: (row: InboxDismissRow) => boolean;
    readonly dismissedWindow: RefObject<DismissedWindowHandle | null>;
    readonly done: boolean;
    readonly onCompose: () => void;
    readonly phoneOverflow: RefObject<SelectionOverflow | null>;
    readonly pickerOrigin: RefObject<string | null>;
    readonly selection: InboxSelection;
  }
): KeyBinding[] {
  const {
    barRef: bulkBarRef,
    barShown: bulkBarShown,
    clearSelection,
    markRange,
    onMark,
    selectedAsks,
    snoozing: bulkSnoozing,
  } = selection;
  /** Shift changes a column's range immediately after selection; list mode waits for focus. */
  const moveInRange = (delta: 1 | -1, event: Event) => {
    const at = list.keysOnShownRow
      ? list.selectedNow.current
      : (dismissedWindow.current?.focusTarget() ?? list.focusedRow()?.dataset.inboxRow);
    list.move(delta, event, (id) => {
      if (id !== at && byId.has(id)) markRange(id, false);
    });
  };
  /** The row `e` dismisses: the thread row in hand, as the route names it - its id and what the
   *  page drew in it. An Ask or an Approval row has no Dismiss at all (`dismissRow`). */
  const dismissableRow = (): InboxDismissRow | undefined => {
    const target = list.handRow();
    const row = target === undefined ? undefined : dismissRow(target);
    return row !== undefined && canDismiss(row) ? row : undefined;
  };
  const mutableRow = (): InboxDismissRow | undefined => {
    const target = list.handRow();
    return target?.kind === "thread" && offersMute(target.thread) ? dismissableRow() : undefined;
  };
  // The bar is reached through its own ref, which holds wherever the header draws it.
  const bulkPicker = () => bulkBarRef.current?.querySelector<HTMLElement>(BULK_PICKER_SELECTOR);

  const { keys, mode } = list;
  /** What the keys act on, for the bindings' labels: the row the column is showing, or the row
   *  holding the focus. */
  const acted = list.keysOnShownRow ? "selected" : "focused";
  return [
    keys.next,
    keys.previous,
    keys.arrows,
    ...keys.scroll,
    keys.openRow,
    keys.openOption,
    keys.reply,
    keys.open,
    keys.copyRef,
    {
      // A message to one or more agents, from the page and from the drawer alike. In a text field
      // the key types the letter, as every single-key binding does. The card in hand keeps its
      // own `n`, Decline to answer: on the page its keys stand in the `ask` scope above this one,
      // and in the drawer, where both stand in the dialog's scope, this one stands down for it.
      effect: "moves the reader",
      id: "compose",
      keys: "n",
      label: "Write a message to one or more agents",
      run: () => onCompose(),
      when: () =>
        list.cardScope === "ask" || askCardActions(list.cardHand())?.decline === undefined,
    },
    keys.back,
    keys.leaveReading,
    keys.readPane,
    {
      // Marking walks the list with the row in hand, as `j`/`k` do, so it is no palette row. It
      // ticks the row where the focus already is.
      effect: "moves nothing",
      id: "select",
      keys: "x",
      label: `Select or deselect the ${acted} row`,
      palette: false,
      run: () => {
        const id = markableRow(list);
        if (id === undefined) return;
        // From a control of the phone's bars, the bar's coming or going is the reader's own act
        // there (`armPhoneBarKey`).
        list.armPhoneBarKey();
        onMark(id);
      },
      when: () => markableRow(list) !== undefined,
    },
    {
      // The range from the anchor to the row in hand, as a shift-click on its checkbox takes it.
      // It walks the list with the row in hand as `x` does, so it is no palette row either.
      effect: "moves nothing",
      id: "select-range",
      keys: "Shift+X",
      label: `Select or deselect the rows from the last one marked or unmarked without Shift to the ${acted} row`,
      palette: false,
      run: () => {
        const id = markableRow(list);
        if (id === undefined) return;
        // As `x` arms from a control of the phone's bars (`armPhoneBarKey`).
        list.armPhoneBarKey();
        markRange(id, true);
      },
      when: () => markableRow(list) !== undefined,
    },
    {
      effect: "moves the reader",
      id: "next-in-range",
      keys: "Shift+J",
      label: "Next row, taking the range to it",
      palette: false,
      run: (event) => moveInRange(1, event),
      when: () => markableRow(list) !== undefined,
    },
    {
      effect: "moves the reader",
      id: "previous-in-range",
      keys: "Shift+K",
      label: "Previous row, taking the range to it",
      palette: false,
      run: (event) => moveInRange(-1, event),
      when: () => markableRow(list) !== undefined,
    },
    {
      // The row goes, and the selection and the column with it to the next row.
      effect: "moves the reader",
      id: "dismiss",
      keys: "e",
      // The row goes out of the Inbox, and in Done back into it; the selection then moves to the
      // next row, as it does after a snooze. An Ask or an Approval row has no Dismiss, so the key
      // does nothing on one.
      label: done ? `Move the ${acted} thread back to the Inbox` : `Dismiss the ${acted} thread`,
      run: (event) => {
        const named = dismissableRow();
        if (named === undefined) return;
        // From the column, the thread's going is the reader's own loss there (`armPaneKey`).
        list.armPaneKey();
        list.dismissThread(named, event.target);
      },
      // Not from inside an ask the reader is answering, the rule `h` holds to: the card's own
      // controls are not the list's, and a typed `e` belongs to whatever holds the focus.
      when: () => dismissableRow() !== undefined && (!list.keysOnShownRow || outsideAskCard()),
    },
    {
      effect: done ? "moves nothing" : "moves the reader",
      id: "mute",
      keys: "m",
      label: `Mute the ${acted} thread`,
      run: (event) => {
        const named = mutableRow();
        if (named === undefined) return;
        if (!done) list.armPaneKey();
        list.dismissThread(named, done ? undefined : event.target, true);
      },
      when: () => mutableRow() !== undefined && (!list.keysOnShownRow || outsideAskCard()),
    },
    {
      // Done's Agree on the row the keys act on (R3): one key marks the answer, and the same key
      // takes the mark off.
      effect: "moves nothing",
      id: "agree",
      keys: "a",
      label: `Agree with the ${acted} row's answer, or take the mark off`,
      run: () => doneControlInHand(list, DONE_AGREE_SELECTOR)?.click(),
      when: () => doneControlInHand(list, DONE_AGREE_SELECTOR) !== null && outsideAskCard(),
    },
    {
      // Done's Change answer on the row the keys act on (R4): the card's change form opens.
      effect: "moves the reader",
      id: "change-answer",
      keys: "r",
      label: `Change the ${acted} row's answer`,
      run: () => doneControlInHand(list, DONE_CHANGE_SELECTOR)?.click(),
      when: () => doneControlInHand(list, DONE_CHANGE_SELECTOR) !== null && outsideAskCard(),
    },
    {
      effect: "moves the reader",
      id: "snooze",
      keys: "h",
      // One key for both: with rows marked it is the whole selection, otherwise the row in hand.
      label: "Snooze the focused ask, or every selected ask",
      run: (event) => {
        if (selectedAsks.length > 0) {
          if (list.phoneReading) {
            phoneOverflow.current?.focus(BULK_PICKER_SELECTOR);
          } else {
            bulkPicker()?.focus();
          }
          return;
        }
        if (mode === "list") {
          list.openFocused({ kind: "snooze" }, event);
          return;
        }
        // The selected short row carries no Snooze of its own: the card in the reading column
        // has one in its head band, for the row it is showing.
        const snooze = list.inHand(ROW_SNOOZE_SELECTOR);
        snooze?.focus();
      },
      // The selection's key works from wherever marking leaves the reader - a row, the checkbox
      // they just ticked, the bar - but not from inside an ask they are answering: an option
      // radio takes no typed text, so the registry passes the key through, and the card's own
      // controls are not the list's. The issue page withholds its writing keys the same way.
      // Inside the column that rule covers the lone Snooze too, the card there being the
      // column's own.
      when: () =>
        (selectedAsks.length > 0 && outsideAskCard()) ||
        (mode === "list" && focusedAskToSnooze(list)) ||
        (list.inHand(ROW_SNOOZE_SELECTOR) !== null && (!list.keysOnShownRow || outsideAskCard())),
    },
    {
      // Plain keys otherwise belong to the open panel, not the Inbox behind it.
      effect: "moves the reader",
      id: "snooze-in-selection-actions",
      inEditable: true,
      keys: "h",
      label: "Snooze every selected ask",
      palette: false,
      run: () => phoneOverflow.current?.focus(BULK_PICKER_SELECTOR),
      when: () => {
        const focus = document.activeElement;
        return (
          list.phoneReading &&
          selectedAsks.length > 0 &&
          focus !== null &&
          !takesText(focus) &&
          phoneOverflow.current?.contains(focus) === true
        );
      },
    },
    {
      effect: "moves the reader",
      id: "back-from-bulk",
      inEditable: true,
      keys: "Escape",
      label: "Back to the list from the bulk snooze picker",
      run: () => {
        // In the reading view the view's scroller, where the bar's actions came from. Else the
        // row `h` was pressed on, else the first row, passing over every row the bar's own
        // Snooze write is over while that write is pending (`bulkSnoozing`, which the bar empties
        // once the write settles, a refusal or a stop included). The list keeps such a row in its
        // band only until the write lands, and its move into a folded Snoozed then is no press's
        // doing (`causedByReader`), so a focus put on it would fall to the body. With no drawn
        // row left that the bar's write is not taking away, the bar itself is the level out: it
        // holds the count and the way to clear it.
        (mode === "reading"
          ? (list.paneScroller() ?? bulkBarRef.current)
          : ([list.listedRow(pickerOrigin.current), ...list.rows()].find(
              (row) => row !== null && !bulkSnoozing.has(row.dataset.inboxRow ?? "")
            ) ?? bulkBarRef.current)
        )?.focus();
      },
      when: () => document.activeElement?.matches(BULK_PICKER_SELECTOR) === true,
    },
    {
      // The bar goes with the selection, and the focus with it where the reader stood in it.
      effect: "moves the reader",
      id: "clear-selection",
      keys: "Escape",
      // Escape is one level out, and the selection is the outermost thing a row press made:
      // `back` takes the reader off the row first, and this clears what they marked. It is
      // offered exactly while the bar's Clear is, a pick in flight and a refusal the reader has
      // since unticked the rows of included - the keyboard that raised them dismisses them. Not a
      // palette row: in the palette Escape closes the palette, so the row would name a key that
      // does something else there.
      label: "Clear the selection",
      palette: false,
      run: clearSelection,
      // A popover of the bar's takes Escape first: one press closes it, and dropping what the
      // reader marked at the same time would be two undos for one key. So does every step
      // nearer the reader - `back` from anywhere in a row or the column - so one press never
      // both leaves where the reader is and drops what they marked.
      when: () => !list.backApplies() && list.focusedRow() === null && bulkBarShown && !barOpen,
    },
    keys.search,
    keys.leaveSearch,
  ];
}
