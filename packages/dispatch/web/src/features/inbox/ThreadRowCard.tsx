import type { MyReplyRow, UserAgentState } from "@legion/contracts";
import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";
import { Button } from "@legion/design/ui";
import { useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useContext } from "react";
import { api } from "../../api/client";
import { myRepliesKey } from "../../api/queries";
import { heldPress } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { QueryError } from "../../components/QueryError";
import { textMutedOnCanvas } from "../../theme/classes";
import { storeAgentState } from "../agents/unread";
import type { ThreadHeadProps } from "../threads/ThreadHead";
import { writeFailure } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { ASK_CARD_FRAME } from "./AskCard";
import { CheckInMark } from "./check-ins/CheckInMark";
import { rowApprovalGate } from "./list-row";
import { ApprovalLines } from "./ReadingPaneHead";
import { RowsLeftContext } from "./rows-left";
import { FramedThread, ThreadBody } from "./ThreadBody";
import { ThreadPaneHead } from "./ThreadPaneHead";
import { ThreadTitle } from "./ThreadTitle";
import { dismissThreadRow } from "./useInboxDismiss";

function ThreadCardControls({ thread }: { thread: MyReplyRow }): ReactNode {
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
  const failure =
    markRead.error === null
      ? undefined
      : writeFailure(markRead, "this thread's read mark", "saved", markRead.error.message);
  return (
    <>
      <div className="mt-2 flex flex-wrap items-center gap-4 text-sm">
        {left ? null : (
          <span className="inline-flex xl:any-pointer-coarse:my-3">
            <Button
              onClick={heldPress(markRead.isPending, () => markRead.mutate(thread)).onClick}
              pending={markRead.isPending}
              variant="link"
            >
              {markRead.isPending ? "Marking read…" : "Mark read"}
            </Button>
          </span>
        )}
      </div>
      {failure === undefined ? null : (
        <div className="mt-2">
          {}
          <QueryError
            message={failure.message}
            onRetry={failure.retryable ? markRead.retry : undefined}
          />
        </div>
      )}
    </>
  );
}

export function ThreadRowCard({
  children,
  mark,
  thread,
}: {
  children?: ReactNode;
  mark?: ThreadHeadProps["mark"];
  thread: MyReplyRow;
}): ReactNode {
  return (
    <article className={ASK_CARD_FRAME} data-inbox-thread-card="">
      <ThreadPaneHead mark={mark} thread={thread} />
      <div className="px-4 pt-3 pb-4 max-md:px-3">
        <div className="flex min-w-0 items-baseline gap-2">
          <ThreadTitle className="min-w-0 grow truncate text-sm" thread={thread} />
          <CheckInMark checkIn={thread.check_in} />
          <span className={`shrink-0 text-xs ${textMutedOnCanvas}`}>
            <Timestamp at={thread.reply.created_at} />
          </span>
        </div>
        <ApprovalLines gate={rowApprovalGate({ kind: "thread", thread })} />
        <FramedThread value={true}>
          <ThreadBody askFrame="inset" quote thread={thread} />
        </FramedThread>
        {children}
        <ThreadCardControls thread={thread} />
      </div>
    </article>
  );
}
