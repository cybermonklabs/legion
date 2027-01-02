import type { MyReplyRow } from "@legion/contracts";
import type { ComponentProps, ReactNode } from "react";
import { ShortRowFrame, type ShortRowPart } from "../../components/list/InboxRowFrame";
import { QueryError } from "../../components/QueryError";
import { textMutedOnCanvas } from "../../theme/classes";
import { AgentName } from "../refs/AgentName";
import { CopyRefButton } from "../refs/CopyRefButton";
import { MarkdownPreview } from "../refs/MarkdownPreview";
import { EMPTY_CUT } from "../refs/task-comments";
import { keptNote } from "../writes/useKeyedWrite";
import { ThreadOwnerLine } from "./AskOwnerLink";
import { REPLY_WORDS, replyRefusal, replySubject } from "./AskThread";
import type { AskOrdinal } from "./ask-name";
import { type HeldRefusal, useHeldRefusalOf, useInboxWrites } from "./ask-writes";
import { CheckInMark } from "./check-ins/CheckInMark";
import { CheckInStandingChips } from "./check-ins/CheckInStandingChips";
import { checkInFromYou, checkInReportLine } from "./check-ins/report-line";
import { DismissControl } from "./DismissControl";
import {
  drawnThreadGate,
  type InboxListRow,
  rowApprovalGate,
  rowId,
  rowLastActivityAt,
  rowPriority,
  rowStatus,
  rowType,
  rowUrgency,
  threadReferenceRoute,
} from "./list-row";
import { ThreadMarkCheckbox } from "./MarkCheckbox";
import { AskReplyWritesContext } from "./outstanding-answers";
import { RowApprovalMark, RowKindIcon } from "./RowMarks";
import type { InboxSection } from "./sections";
import { ThreadTitle, UnreadDot } from "./ThreadTitle";

/** What every row layout is given: the row, where it sits, and the reader's marks on it. */
export interface InboxRowProps {
  /** The band this row is drawn under, for the fold and the held-row rule. */
  group: string;
  /** Whether the reader has marked this row for a bulk action. */
  marked: boolean;
  /** Marks or unmarks this row, by its own `rowId`; `x` and the row's own checkbox are the two
   *  ways in. A shift-click on that checkbox takes the range from the anchor to
   *  this row (`useInboxSelection`'s `markRange`). */
  onMark: (id: string, range: boolean) => void;
  /** Set on the held row - one the server dropped or moved to another band that stays where
   *  the reader last saw it while they are still on it; called when their focus or pointer
   *  leaves it. */
  onRelease?: () => void;
  /** This ask's place among its owner's rows, when the owner has more than one listed. */
  ordinal: AskOrdinal | undefined;
  row: InboxListRow;
  section: InboxSection;
}

/** What a short row adds to every row layout's props: on the Inbox page the row is selectable,
 *  and the one the reading column shows is drawn as selected. */
export interface ShortRowProps {
  /** The reader's pick of this row: beside the reading column it selects the row, and below
   *  that width it opens the row's reading view in place of the list. */
  onSelect: (id: string, event?: Event) => void;
  /** Whether the row is drawn on a phone, where it shows who wrote, what it is about and its
   *  text (`ShortRowFrame`). */
  phone: boolean;
  /** Whether this is the row the reading column is showing. */
  selected: boolean;
}

/** What a short row says of a write the column made for its row - an answer, a decline, a
 *  question back, a reply: why it was refused, or that the reader stopped it (`refusal`), as an
 *  `alert`; else the ending of a kept write of the row, read from its row in the store (`held`),
 *  in the words of the card's own kept write (`keptNote`), as the row's one `alert` where the
 *  Inbox announces a refused Retry there (`HeldRefusal.alert`) and as plain text otherwise; else
 *  that it is out (`out`); else nothing. */
export function RowWriteNote({
  held,
  out,
  refusal,
}: {
  held?: { readonly alert: HeldRefusal["alert"]; readonly note: string } | undefined;
  out: string | undefined;
  refusal: string | undefined;
}): ReactNode {
  const message = refusal ?? held?.note;
  if (message !== undefined) {
    return (
      <div className="pl-6">
        <QueryError alert={refusal !== undefined || held?.alert === true} message={message} />
      </div>
    );
  }
  return out === undefined ? null : <p className={`pl-6 text-xs ${textMutedOnCanvas}`}>{out}</p>;
}

export function shortRowMarks(
  row: InboxListRow
): Pick<ComponentProps<typeof ShortRowFrame>, "at" | "id" | "priority" | "status" | "urgency"> {
  return {
    at: rowLastActivityAt(row),
    id: rowId(row),
    priority: rowPriority(row),
    status: rowStatus(row),
    urgency: rowUrgency(row),
  };
}

export function shortRowMark(
  row: InboxListRow,
  part: ShortRowPart,
  withinIssue?: string
): ReactNode {
  if (part === "approval") {
    const checked =
      row.kind === "thread" && row.thread.check_in !== undefined && row.thread.kind === "comment"
        ? row.thread
        : undefined;
    return (
      <>
        {checked?.issue === undefined ? null : (
          <CheckInStandingChips
            closed={checked.issue_status === "done"}
            fromYou={checkInFromYou(checked)}
            issueKey={checked.issue.key}
            threadId={checked.thread_id}
          />
        )}
        <CheckInMark checkIn={row.kind === "thread" ? row.thread.check_in : undefined} />
        <RowApprovalMark
          gate={row.kind === "thread" ? drawnThreadGate(row.thread) : rowApprovalGate(row)}
          tooltip={withinIssue === undefined}
        />
      </>
    );
  }
  return part === "kind" ? <RowKindIcon type={rowType(row)} /> : null;
}

/** A Reply or an Agent row on the Inbox page: the thread's subject as a link to the
 *  thread itself, when it was last written in, whose it is, and - in the Actions group - its
 *  Copy reference and the **Dismiss** that takes it out of the list, drawn while the reader's
 *  hand is on the row, always on the selected one, and always where no pointer hovers. On a
 *  phone a Reply row names who replied under them: the thread's words are its subject, line
 *  one. An Agent row's owner already names the session that answered. */
export function ThreadShortRow({
  group: groupKey,
  marked = false,
  onMark,
  onRelease,
  onSelect,
  phone,
  row,
  section,
  selected,
  thread,
  titleOpensRow,
  withinIssue,
}: Omit<InboxRowProps, "marked" | "onMark"> &
  Partial<Pick<InboxRowProps, "marked" | "onMark">> &
  ShortRowProps & {
    thread: MyReplyRow;
    /** Below 1280 px a plain click on the title opens the row in place, as a click anywhere
     *  else on the row does; a modified or middle click still follows the link. */
    titleOpensRow: boolean;
    withinIssue?: string;
  }): ReactNode {
  const reference = threadReferenceRoute(thread);
  const inIssue = withinIssue !== undefined && thread.issue?.key === withinIssue;
  const copy = (className?: string) =>
    reference === undefined ? null : <CopyRefButton className={className} route={reference} />;
  // The column draws an ask's thread with the ask's card, whose reply the Inbox holds by ask
  // (`AskReplyWritesContext`): it can be out or failed while the column shows another row. The
  // row then says it is out, or why it failed; the Retry is the card's, once the column shows the
  // thread again. It says too how a kept reply ended, read from its row in the store. The row is
  // the one alert only when a Retry of the composer was refused and no composer is drawn for the
  // subject (`HeldRefusal.alert`).
  // A remounted composer may announce instead. Later row and composer displays are plain text.
  const report = checkInReportLine(thread);
  const marks = shortRowMarks(row);
  const replies = useInboxWrites(AskReplyWritesContext);
  const reply = replies.of(thread.thread_id);
  const replyRefused = useHeldRefusalOf(replies, replySubject(thread.thread_id));
  const after = (
    <>
      {selected || thread.kind !== "ask" ? null : (
        <RowWriteNote
          held={
            replyRefused && {
              alert: replyRefused.alert,
              note: keptNote(replyRefused, REPLY_WORDS.what, REPLY_WORDS.made),
            }
          }
          out={reply.isPending ? "Replying…" : undefined}
          refusal={reply.error === null ? undefined : replyRefusal(reply)}
        />
      )}
    </>
  );
  return (
    <ShortRowFrame
      age="relative"
      {...marks}
      // A check-in row's age is that of the agent's message whose words and name it shows.
      at={report?.at ?? marks.at}
      context={!inIssue}
      group={groupKey}
      onRelease={onRelease}
      onSelect={onSelect}
      section={section}
      selected={selected}
    >
      {(part) => {
        switch (part) {
          case "actions":
            // A check-in row on a phone keeps a question row's form; its pane holds the Dismiss.
            return phone && report !== undefined ? null : (
              <>
                {copy("max-md:-mr-2 max-md:-ml-2")}
                <DismissControl shown={selected} thread={thread} />
              </>
            );
          case "after":
            return after;
          case "check":
            return onMark === undefined ? null : (
              <ThreadMarkCheckbox
                marked={marked}
                onMark={onMark}
                pressLabel
                row={row}
                thread={thread}
              />
            );
          case "end":
            return inIssue ? copy() : null;
          case "owner":
            return (
              <ThreadOwnerLine
                className={`truncate text-sm ${textMutedOnCanvas}`}
                sizedByKey
                thread={thread}
              />
            );
          case "text":
            // On a phone a check-in row reads as a question's does: who reports over the report.
            return phone && report !== undefined ? (
              <div data-inbox-check-in-report="">
                <MarkdownPreview
                  fullTitle={report.line}
                  lines={2}
                  linkLook="text"
                  markdown={report.line}
                  surface="inbox-thread-title"
                  taskComments={EMPTY_CUT}
                />
              </div>
            ) : phone && thread.kind !== "agent" ? (
              <p className="truncate">
                <AgentName actor={thread.reply.author} className="font-semibold" kind="static" />{" "}
                replied
              </p>
            ) : null;
          case "title": {
            if (phone && report !== undefined) {
              return (
                <>
                  <AgentName
                    actor={report.author}
                    className="min-w-0 grow truncate text-sm font-semibold"
                    kind="static"
                  />
                  {thread.unread ? <UnreadDot /> : null}
                </>
              );
            }
            return (
              <ThreadTitle
                className="min-w-0 grow truncate text-sm"
                href={thread.ref}
                onOpen={
                  titleOpensRow || report !== undefined
                    ? (event) => onSelect(rowId(row), event)
                    : undefined
                }
                report={report}
                thread={thread}
              />
            );
          }
          default:
            return shortRowMark(row, part, withinIssue);
        }
      }}
    </ShortRowFrame>
  );
}
