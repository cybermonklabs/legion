import type { ReactNode, Ref } from "react";
import { QueryError } from "../../components/QueryError";
import { textMutedOnCanvas } from "../../theme/classes";
import { dangerText } from "../../theme/shell-classes";
import type { InboxShow } from "../refs/routes";
import { KeptNoteNotice } from "../writes/KeptWriteNotice";
import { DONE_WORDS } from "./done-words";
import { ROW_LEFT_WORDS, RowLeftEnds } from "./InboxRows";
import type { InboxListPane } from "./inbox-list-pane";
import { type InboxListRow, rowId } from "./list-row";
import { NO_ROWS_LEFT } from "./rows-left";
import type { InboxDismiss } from "./useInboxDismiss";
import type { InboxThreadRows } from "./useInboxThreadRows";

// A row the column or the reading view keeps for the reader's writing after it left their
// view - a thread whose reply is under way, a question whose answer they have typed, open
// or closed - is no row of the view's any more: the page says it left, and the row draws no
// control that needs it listed; so for a card of the drawer the hand holds after its row left
// (`cardsLeft`). A question their own answer or decline is taking out, still out
// (`ownSend.held`), leaves by their own act. A row a Reply of theirs is still out on is kept
// by that Send alone, and a Reply takes no row, so a row gone from the view meanwhile left by
// another write: the page says that too (`ownSend.replyOut`).
function subjectLeft(
  { keptForWriting, own, subject }: InboxListPane,
  inInbox: (id: string) => boolean
): boolean {
  return (
    subject !== undefined &&
    !inInbox(rowId(subject)) &&
    ((keptForWriting() && !(subject.kind === "ask" && own.held(subject))) ||
      own.replyOut(rowId(subject)))
  );
}

export function rowsLeft(
  list: InboxListPane,
  inInbox: (id: string) => boolean
): ReadonlySet<string> {
  return list.subject !== undefined && subjectLeft(list, inInbox)
    ? new Set([...(list.cardsLeft ?? NO_ROWS_LEFT), rowId(list.subject)])
    : (list.cardsLeft ?? NO_ROWS_LEFT);
}

// An answered row whose dismissed thread moved out of or into Done changes its id (`rowId`)
// while its ask stays listed under the other one: the row draws no control for the id it
// left, but the ask has not left the view, so the page says nothing left.
export function someLeft(
  list: InboxListPane,
  inInbox: (id: string) => boolean,
  rows: readonly InboxListRow[]
): boolean {
  const { subject } = list;
  const askStillListed =
    subject?.kind === "answered" &&
    rows.some((row) => row.kind === "answered" && row.answered.id === subject.answered.id);
  return subjectLeft(list, inInbox) && !askStillListed;
}

// What the reader's own writes left to say: a dismiss the server refused - the rows are back
// where they were, and the page says so here, because the control that sent it was on a row
// this write had already taken off the page - a dismiss of this view a reload ended without
// Dispatch's verdict, said here for the same reason, with Retry and Discard, and that a row
// they were reading left the view they are in. A sibling of the header rather than part of it,
// so the reading view below the split width, which hides the header with the list, still shows both
// where the reader is: a Dismiss pressed in the view's head is refused there. The selection bar
// stands over the list on its own (`SelectionBar`), so `h` with rows marked reaches its Snooze
// from the view as well.
export function InboxNotices({
  columns,
  dismissWrite,
  left,
  readLeft,
  rowLeft,
  setRowLeft,
  show,
  threads,
}: {
  readonly columns: boolean;
  readonly dismissWrite: InboxDismiss;
  readonly left: boolean;
  readonly readLeft: Ref<HTMLDivElement>;
  readonly rowLeft: boolean;
  readonly setRowLeft: (left: boolean) => void;
  readonly show: InboxShow;
  readonly threads: InboxThreadRows;
}): ReactNode {
  return (
    <>
      {dismissWrite.refusal === undefined ? null : (
        <p className={`text-sm ${dangerText}`} data-inbox-dismiss-refused="" role="alert">
          {dismissWrite.refusal}
        </p>
      )}
      {threads.answersError === undefined ? null : (
        <div data-done-answers-failed="" ref={readLeft}>
          <QueryError
            {...threads.answersRetry}
            message={`${DONE_WORDS.answersFailed} ${threads.answersError.message}`}
          />
        </div>
      )}
      {threads.dismissedError === undefined ? null : (
        <div data-done-dismissed-failed="" ref={readLeft}>
          <QueryError
            {...threads.dismissedRetry}
            message={`${DONE_WORDS.dismissedFailed} ${threads.dismissedError.message}`}
          />
        </div>
      )}
      {/* A refused read of the Agree marks holds every Agree it leaves unknown
          (`DoneMarks.known`), and this line says why. */}
      {threads.marks.error === undefined ? null : (
        <div data-done-marks-failed="" ref={readLeft}>
          <QueryError
            {...threads.marksRetry}
            message={`${DONE_WORDS.marksFailed} ${threads.marks.error.message}`}
          />
        </div>
      )}
      {dismissWrite.kept === undefined ? null : (
        <KeptNoteNotice data-inbox-dismiss-kept="" kept={dismissWrite.kept} />
      )}
      {/* Always mounted, and empty while there is nothing to say, so a screen reader hears the
          line as it appears; empty, it takes no room. */}
      <p
        className={`text-sm empty:sr-only ${textMutedOnCanvas}`}
        data-inbox-row-left=""
        role="status"
      >
        {left ? ROW_LEFT_WORDS[show] : null}
      </p>
      <RowLeftEnds columns={columns} rowLeft={rowLeft} setRowLeft={setRowLeft} />
    </>
  );
}
