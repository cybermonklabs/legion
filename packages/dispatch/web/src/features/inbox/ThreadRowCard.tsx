import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";
import { useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useContext } from "react";

import { api } from "../../api/client";
import { myRepliesKey } from "../../api/queries";
import type { MyReplyRow, UserAgentState } from "../../api/types";
import { heldPress } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { PriorityTag } from "../../components/list/priority";
import { QueryError } from "../../components/QueryError";
import { textMutedOnCanvas } from "../../theme/classes";
import { borderDefault, card, linkHoverText, linkText } from "../../theme/shell-classes";
import { storeAgentState } from "../agents/unread";
import { WorkspaceLink } from "../refs/WorkspaceLink";
import { stoppedNote, useKeyedWrite } from "../writes/useKeyedWrite";
import { AskMoreMenu } from "./AskFrameHead";
import { ThreadOwnerLine } from "./AskOwnerLink";
import { DismissControl } from "./DismissControl";
import { rowApprovalGate, rowPriority, rowType, threadReferenceRoute } from "./list-row";
import { RowApprovalMark, RowKindIcon } from "./RowMarks";
import { RowsLeftContext } from "./rows-left";
import { ThreadBody } from "./ThreadBody";
import { ThreadTitle } from "./ThreadTitle";
import { dismissThreadRow } from "./useInboxDismiss";

/** A card's **Open**: the page its row names, which `o` follows on the card
 *  (`data-inbox-owner`). */
export function CardOpenLink({ to }: { to: string }): ReactNode {
  return (
    <WorkspaceLink
      className={`font-medium ${linkText} ${linkHoverText}`}
      data-inbox-owner=""
      to={to}
    >
      Open
    </WorkspaceLink>
  );
}

/**
 * The three controls a thread row's card offers under its thread: **Open**, **Mark read**, and
 * the **Dismiss** that takes the row out of the Inbox - **Move to Inbox** in Done - which the
 * list it is drawn in provides (`DismissControl`). Mark read is held while its write is out
 * (`heldPress`). A thread's card draws them (`ThreadRowCard`), and so does Done's card of an
 * answered ask whose thread the reader dismissed (`AnsweredCard`). A card the list holds after
 * its row left the view (`RowsLeftContext`) draws Open alone.
 */
export function ThreadCardControls({ thread }: { thread: MyReplyRow }): ReactNode {
  const queryClient = useQueryClient();
  const left = useContext(RowsLeftContext).has(dismissThreadRow(thread).id);
  // The press carries the row as it stood when Mark read was pressed: its newest reply and its
  // unread ids move as replies arrive, and the Retry of a press the reader stopped marks what
  // that press marked.
  const markRead = useKeyedWrite<UserAgentState | undefined, MyReplyRow>({
    label: () => "Thread marked read",
    // Either mark is a `PUT`.
    method: "PUT",
    // An Agent row is read by id, as every read of one is: its session's own read mark covers
    // replies in the live conversation and in its other threads, which this press has not
    // shown. Every other row carries a thread mark, which this moves to its newest write.
    write: async (pressed, bounds) => {
      const read = inboxThreadRow(pressed);
      if (read.kind === "agent") {
        return api.putAgentState(read.session.id, { read_replies: read.unread_reply_ids }, bounds);
      }
      await api.markThreadRead(pressed.thread_id, pressed.reply.created_at, bounds);
      return undefined;
    },
    onSuccess: (state, pressed) => {
      const read = inboxThreadRow(pressed);
      if (state !== null && state !== undefined && read.kind === "agent") {
        storeAgentState(queryClient, read.session.id, state);
      }
      return queryClient.invalidateQueries({ queryKey: myRepliesKey });
    },
  });
  return (
    <>
      <div className="mt-2 flex flex-wrap items-center gap-4 text-sm">
        {/* The server's `ref` names the thread's root, never the reply: an anchored root
            redirects to its document, and a comment's thread opens as it lands. */}
        <CardOpenLink to={thread.ref} />
        {left ? null : (
          <button
            className={`min-h-11 font-medium ${linkText} ${linkHoverText}`}
            {...heldPress(markRead.isPending, () => markRead.mutate(thread))}
            type="button"
          >
            {markRead.isPending ? "Marking read…" : "Mark read"}
          </button>
        )}
        <DismissControl shown thread={thread} />
      </div>
      {markRead.isError ? (
        <div className="mt-2">
          {/* A mark the reader stopped may have been saved, and Retry makes it again (`retry`):
              the error's own words are a composer's, of a message. */}
          <QueryError
            message={
              stoppedNote(markRead, "this thread's read mark", "saved") ?? markRead.error.message
            }
            onRetry={markRead.retry}
          />
        </div>
      ) : null}
    </>
  );
}

/**
 * A Reply or an Agent row as a card: the layout below the reading pane's width, and the one the
 * drawer shows at every width.
 *
 * It draws the head - the kind icon, the title and the time of the last write, then the priority
 * tag and the whole issue key and title - then the thread itself, exactly as the reading pane
 * draws it and collapsed the same way (`ThreadBody`), and the three controls a thread row offers
 * (`ThreadCardControls`). A thread anchored in a document shows the text it is anchored to rather
 * than the document: a card is no place to open one.
 */
export function ThreadRowCard({ thread }: { thread: MyReplyRow }): ReactNode {
  const row = { kind: "thread", thread } as const;
  // An ask thread already has the ask's own More. Other threads copy their root here.
  const reference = thread.kind === "ask" ? undefined : threadReferenceRoute(thread);
  return (
    <div className={`rounded-xl border p-3 ${card} ${borderDefault}`} data-inbox-thread-card="">
      <div className="flex min-w-0 items-baseline gap-2">
        <RowKindIcon type={rowType(row)} />
        <ThreadTitle className="min-w-0 grow truncate text-sm" thread={thread} />
        <span className={`shrink-0 text-xs ${textMutedOnCanvas}`}>
          <Timestamp at={thread.reply.created_at} />
        </span>
        {reference === undefined ? null : (
          <AskMoreMenu
            label=""
            namesQuestion={false}
            openPage={undefined}
            reference={reference}
            sessionAuthor={undefined}
          />
        )}
      </div>
      <div className="mt-1 flex min-w-0 flex-wrap items-baseline gap-2">
        <RowApprovalMark gate={rowApprovalGate(row)} />
        <PriorityTag priority={rowPriority(row)} />
        <ThreadOwnerLine className={`truncate text-sm ${textMutedOnCanvas}`} thread={thread} />
      </div>
      <ThreadBody quote thread={thread} />
      <ThreadCardControls thread={thread} />
    </div>
  );
}
