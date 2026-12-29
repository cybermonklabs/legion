import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";
import { useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useContext } from "react";

import { api } from "../../api/client";
import { myRepliesKey } from "../../api/queries";
import type { MyReplyRow, UserAgentState } from "../../api/types";
import { heldPress } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { QueryError } from "../../components/QueryError";
import { textMutedOnCanvas } from "../../theme/classes";
import { linkHoverText, linkText } from "../../theme/shell-classes";
import { storeAgentState } from "../agents/unread";
import { WorkspaceLink } from "../refs/WorkspaceLink";
import type { ThreadHeadProps } from "../threads/ThreadHead";
import { stoppedNote, useKeyedWrite } from "../writes/useKeyedWrite";
import { ASK_CARD_FRAME } from "./AskCard";
import { DismissControl } from "./DismissControl";
import { rowApprovalGate } from "./list-row";
import { ApprovalLines } from "./ReadingPaneHead";
import { RowsLeftContext } from "./rows-left";
import { FramedThread, ThreadBody } from "./ThreadBody";
import { ThreadPaneHead } from "./ThreadPaneHead";
import { ThreadTitle } from "./ThreadTitle";
import { dismissThreadRow } from "./useInboxDismiss";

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

export function ThreadCardControls({
  headed = false,
  thread,
}: {
  headed?: boolean;
  thread: MyReplyRow;
}): ReactNode {
  const queryClient = useQueryClient();
  const left = useContext(RowsLeftContext).has(dismissThreadRow(thread).id);
  const markRead = useKeyedWrite<UserAgentState | undefined, MyReplyRow>({
    label: () => "Thread marked read",
    method: "PUT",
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
        {headed ? null : <CardOpenLink to={thread.ref} />}
        {left ? null : (
          <button
            className={`min-h-11 font-medium refused:cursor-not-allowed refused:opacity-50 ${linkText} ${linkHoverText}`}
            {...heldPress(markRead.isPending, () => markRead.mutate(thread))}
            type="button"
          >
            {markRead.isPending ? "Marking read…" : "Mark read"}
          </button>
        )}
        {headed ? null : <DismissControl shown thread={thread} />}
      </div>
      {markRead.isError ? (
        <div className="mt-2">
          {}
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

export function ThreadRowCard({
  mark,
  thread,
}: {
  mark?: ThreadHeadProps["mark"];
  thread: MyReplyRow;
}): ReactNode {
  return (
    <article className={ASK_CARD_FRAME} data-inbox-thread-card="">
      <ThreadPaneHead mark={mark} thread={thread} />
      <div className="px-4 pt-3 pb-4 max-md:px-3">
        <div className="flex min-w-0 items-baseline gap-2">
          <ThreadTitle className="min-w-0 grow truncate text-sm" thread={thread} />
          <span className={`shrink-0 text-xs ${textMutedOnCanvas}`}>
            <Timestamp at={thread.reply.created_at} />
          </span>
        </div>
        <ApprovalLines gate={rowApprovalGate({ kind: "thread", thread })} />
        <FramedThread value={true}>
          <ThreadBody askFrame="inset" quote thread={thread} />
        </FramedThread>
        <ThreadCardControls headed thread={thread} />
      </div>
    </article>
  );
}
