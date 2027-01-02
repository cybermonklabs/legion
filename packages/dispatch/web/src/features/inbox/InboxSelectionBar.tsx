import { IconButton } from "@legion/design/ui";
import type { ReactNode, RefObject } from "react";
import { type ControlSize, controlPadding } from "../../components/control-names";
import type { ListMarks } from "../../components/MultiSelect";
import { focusListStop, SelectionBar, type SelectionOverflow } from "../../components/SelectionBar";
import {
  secondaryButtonBorder,
  secondaryButtonHoverBorder,
  secondaryButtonText,
} from "../../theme/shell-classes";
import type { InboxListPane } from "./inbox-list-pane";
import { PhoneBackButton } from "./phone-controls";
import { SnoozePick } from "./SnoozeControl";
import type { InboxSelection } from "./useInboxSelection";

/** The size the Inbox draws its selection bar at, the comfortable one: the one value the bar
 *  takes (`SelectionBar`'s `size`) and its actions' chrome reads, so the two cannot drift apart. */
const BAR_SIZE: ControlSize = "comfortable";

/** The chrome of the selection bar's actions - **Select all**, **Clear selection** and the
 *  thread's **Dismiss** - in the recipe of the size the bar is drawn at (`BAR_SIZE`). */
const BAR_CONTROL_CLASS = `shrink-0 rounded-lg text-sm font-medium ${controlPadding[BAR_SIZE]} ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder}`;

/** The property the Inbox's selection bar publishes its band under (`SelectionBar`'s
 *  `roomProperty`), on the page and in the drawer alike, and the one the list reads for the room
 *  after its last row (the list section's `pb-[var(--inbox-selection-bar-top,0px)]`). It is the
 *  Inbox's own rather than the bar's default, which the project List reads
 *  (`SELECTION_BAR_TOP_PROPERTY`): the drawer opened over the List covers the List's bar, so its
 *  list keeps no room for that bar, and the List keeps none for the drawer's. */
const INBOX_SELECTION_BAR_TOP_PROPERTY = "--inbox-selection-bar-top";

const BULK_PICKER_ATTRIBUTE = "data-inbox-bulk-snooze";
const BULK_PICKER_MARKS: ListMarks = { trigger: { [BULK_PICKER_ATTRIBUTE]: "" } };
/** The bulk bar's snooze picker, its list's trigger: `h` hands it focus and Escape takes it back
 *  to the list. */
export const BULK_PICKER_SELECTOR = `[${BULK_PICKER_ATTRIBUTE}]`;

// What a screen reader hears of the selection, a range's included: the count, in words of its
// own rather than the bar's "N selected", from a region the page draws before the first mark,
// so the first change is heard. `sr-only`, so it moves no pixel.
function spokenCountOf({ barShown, selectedAsks, selectedThreads }: InboxSelection): number {
  return barShown ? selectedAsks.length + selectedThreads.length : 0;
}

export function InboxSelectionCount({ selection }: { selection: InboxSelection }): ReactNode {
  const spokenCount = spokenCountOf(selection);
  return (
    <p className="sr-only" data-inbox-selection-count="" role="status">
      {spokenCount === 0 ? null : `${spokenCount} ${spokenCount === 1 ? "row" : "rows"} selected`}
    </p>
  );
}

export function InboxSelectionBar({
  barAction,
  done,
  handle,
  list,
  phoneOverflow,
  pickerOrigin,
  selection,
  setPhoneItemControlsHost,
  snoozeHeld,
}: {
  readonly barAction: RefObject<"dismiss" | "snooze" | null>;
  readonly done: boolean;
  readonly handle: RefObject<InboxListPane | null>;
  readonly list: InboxListPane;
  readonly phoneOverflow: RefObject<SelectionOverflow | null>;
  readonly pickerOrigin: RefObject<string | null>;
  readonly selection: InboxSelection;
  readonly setPhoneItemControlsHost: (host: HTMLSpanElement | null) => void;
  readonly snoozeHeld: boolean;
}): ReactNode {
  const {
    allRows,
    barRef: bulkBarRef,
    barShown: bulkBarShown,
    clearSelection,
    dismissPick,
    marked,
    selectAll,
    selectedAsks,
    selectedThreads,
    snoozePick,
    snoozeRefusal,
    snoozing: bulkSnoozing,
  } = selection;

  // The bar outlives an empty list: a pick that empties this view leaves its write in the air,
  // and the refusal that comes back has to land somewhere the reader can see. The phone uses
  // the existing 44 px slot; elsewhere the bar is drawn over the list. It stays mounted, with no
  // count and no state while not shown, so its focus hand-off runs even when the bar goes.
  const dismissLabel = done ? "Move to Inbox" : "Dismiss";
  const selectedCount = selectedAsks.length + selectedThreads.length;
  // In flight the count is the press's. While Snoozed is folded the optimistic moment has taken
  // its rows out of the rows the selection counts as drawn (`drawnIds`), though the list keeps
  // each where the reader saw it until the write lands. Under the Blocked on you narrowing it
  // has taken them out of the list. Settled, the count is what a second press would act on: the
  // rows still marked. Said here rather than left to the bar's own count so the bar still stands
  // over an emptied selection, which is where a refusal of that press lands.
  let barState: string | undefined;
  if (!bulkBarShown) barState = undefined;
  else if (bulkSnoozing.size !== 0) barState = `Snoozing ${bulkSnoozing.size}…`;
  else if (allRows) barState = "Every row selected";
  else barState = `${selectedCount} selected`;
  // The bar's Snooze and Dismiss, drawn in the bar's line, or, on a phone over an opened item,
  // in its More selection actions (`draw` then takes the panel's `close`).
  //
  // The picker stays while its own write is out. While Snoozed is folded, the optimistic moment
  // takes every marked ask out of the asks the selection counts (`selectedAsks`), and under the
  // Blocked on you narrowing out of the list. A picker unmounted under the reader's hand drops
  // their focus. One pick at a time: a second while the first is in the air re-sends every id,
  // and its answer can settle after the live one's and overwrite what the reader was told. It is
  // held by `aria-disabled` rather than `disabled` because the browser takes focus off a control
  // that disables itself under it - dropping the reader on the document mid-write, with no Escape
  // to leave and no way back to the bar. The focus arriving on it records the row it came from,
  // for Escape to go back to; the list handing the focus back to it records nothing, so the row
  // outlives a pick (`onTriggerFocus`).
  const snoozeAction =
    selectedAsks.length === 0 && bulkSnoozing.size === 0
      ? undefined
      : {
          id: "snooze",
          draw: (close?: () => void) => (
            <SnoozePick
              badge="Snooze"
              held={snoozeHeld}
              label="Snooze selected asks"
              marks={BULK_PICKER_MARKS}
              onPick={(until) => {
                close?.();
                // The reader is handed on to the item after the last of the asks once Dispatch
                // has taken them: the write's settling lands the hand-off (`settleBarSnooze`).
                barAction.current = "snooze";
                handle.current?.snoozeFromBar(selectedAsks, () => void snoozePick(until));
              }}
              onTriggerFocus={(from) => {
                pickerOrigin.current = handle.current?.rowAround(from)?.dataset.inboxRow ?? null;
              }}
            />
          ),
        };
  const dismissAction =
    selectedThreads.length === 0
      ? undefined
      : {
          id: "dismiss",
          draw: (close?: () => void) => (
            <button
              aria-label={`${dismissLabel} selected threads`}
              className={BAR_CONTROL_CLASS}
              data-inbox-bulk-dismiss=""
              // The reader is handed on to the item after the threads at once, and the bar's own
              // landing gives that item's row the focus once they have gone (`returnFocus`).
              onClick={() => {
                close?.();
                barAction.current = "dismiss";
                handle.current?.dismissFromBar(
                  selectedThreads.map(({ id }) => id),
                  dismissPick
                );
              }}
              type="button"
            >
              {dismissLabel}
            </button>
          ),
        };
  const barControls = (
    <>
      {list.phoneReading ? null : snoozeAction?.draw()}
      {list.phoneReading ? null : dismissAction?.draw()}
      {list.phonePage || allRows ? null : (
        <button
          className={BAR_CONTROL_CLASS}
          data-inbox-select-all=""
          onClick={selectAll}
          type="button"
        >
          Select all
        </button>
      )}
      {list.phonePage ? (
        <IconButton icon="close" label="Clear selection" onClick={clearSelection} />
      ) : (
        <button className={BAR_CONTROL_CLASS} onClick={clearSelection} type="button">
          Clear selection
        </button>
      )}
    </>
  );
  return (
    <SelectionBar
      barRef={bulkBarRef}
      count={spokenCountOf(selection)}
      label="Selected rows"
      // The rows the reader's selection holds, as the page draws them: each marked row of the
      // list, and the reading view while the row it shows is marked, which draws no
      // mark of its own. A control the bar's running action holds in one of them is its press's.
      marked={() =>
        [...marked].flatMap((id) =>
          [list.listedRow(id), list.readingView(id)].filter(
            (element): element is HTMLElement => element !== null
          )
        )
      }
      notice={snoozeRefusal}
      phone={
        list.phonePage
          ? {
              lead: list.phoneReading,
              overflowAction: allRows ? undefined : { label: "Select all", run: selectAll },
              overflowActions: list.phoneReading
                ? [snoozeAction, dismissAction].flatMap((action) => action?.id ?? [])
                : undefined,
              overflowRef: list.phoneReading ? phoneOverflow : undefined,
            }
          : undefined
      }
      // The bar gone with the focus, or the control in it that held the focus: the target a press
      // of the bar hands the reader on to, which the pane's hand-off gives up to the bar's own
      // (`paneSelection.takeHandOff`), so one landing runs per press. That landing waits, with no
      // scroll, while the rows the press takes away still stand above the row (`landAtPlace`): a
      // scroll to the row where it stands below them would carry the view past the place the
      // reader saw once they go. Then the row takes the focus, and is shown whole by the least
      // scroll once the foot's pass has given the list the room the bar took. A target not drawn
      // yet - the empty message of a press that empties the view, drawn once its rows have gone -
      // takes it once the list draws it, and the list's own stop (`barStop`) holds it until then.
      // Else the hand-off above lands by its own rule, and the list's own stop (`barStop`) is the
      // last place the focus can go.
      returnFocus={() =>
        list.landAtPlace.land(list.takeHandOff()) ? null : focusListStop(list.ownStop())
      }
      // The Inbox's own property, which its list reads for its end room: never the List's.
      roomProperty={INBOX_SELECTION_BAR_TOP_PROPERTY}
      // The reading view for the open row, which no row marker names: a control the
      // bar's Snooze holds in its head counts as the bar's press, as a marked row's does.
      rows={list.landAtPlace.rows}
      size={BAR_SIZE}
      state={barState}
    >
      {(place) => {
        if (place.at === "line") return barControls;
        if (place.at === "overflow") {
          return [snoozeAction, dismissAction]
            .find((action) => action?.id === place.id)
            ?.draw(place.close);
        }
        return (
          // Square corners make the whole 44×44 px box a touch target.
          <div className="flex shrink-0 items-center [&_button]:rounded-none">
            <PhoneBackButton onBack={list.close} />
            <span className="flex shrink-0 items-center" ref={setPhoneItemControlsHost} />
          </div>
        );
      }}
    </SelectionBar>
  );
}
