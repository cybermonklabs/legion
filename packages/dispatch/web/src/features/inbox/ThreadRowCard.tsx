import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";
import { useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useContext } from "react";

import { api } from "../../api/client";
import { myRepliesKey } from "../../api/queries";
import type { MyReplyRow, UserAgentState } from "../../api/types";
import { heldPress } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { PriorityControl } from "../../components/list/priority";
import { QueryError } from "../../components/QueryError";
import { textMutedOnCanvas } from "../../theme/classes";
import { borderDefault, card, linkHoverText, linkText } from "../../theme/shell-classes";
import { storeAgentState } from "../agents/unread";
import { issuePriority } from "../issue/issue-priority";
import { WorkspaceLink } from "../refs/WorkspaceLink";
import { stoppedNote, useKeyedWrite } from "../writes/useKeyedWrite";
import { ThreadOwnerLine } from "./AskOwnerLink";
import { DismissControl } from "./DismissControl";
import { rowApprovalGate, rowType } from "./list-row";
import { CardHeading } from "./reading-view-slots";
import { RowApprovalMark } from "./RowMarks";
import { RowsLeftContext } from "./rows-left";
import { ThreadBody } from "./ThreadBody";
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

export function ThreadCardControls({ thread }: { thread: MyReplyRow }): ReactNode {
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
        {}
        <CardOpenLink to={thread.ref} />
        {left ? null : (
          <button
            className={`min-h-11 font-medium refused:cursor-not-allowed refused:opacity-50 ${linkText} ${linkHoverText}`}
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

export function ThreadIssuePriority({ thread }: { thread: MyReplyRow }): ReactNode {
  const row = inboxThreadRow(thread);
  return row.kind === "agent" || row.issue === undefined ? null : (
    <PriorityControl issueKey={row.issue.key} priority={issuePriority(row)} />
  );
}

export function ThreadRowCard({ thread }: { thread: MyReplyRow }): ReactNode {
  const row = { kind: "thread", thread } as const;
  return (
    <div className={`rounded-xl border p-3 ${card} ${borderDefault}`} data-inbox-thread-card="">
      <header>
        <CardHeading
          kind={rowType(row)}
          owner={
            <ThreadOwnerLine
              cardTitle
              className={`truncate text-sm ${textMutedOnCanvas}`}
              thread={thread}
            />
          }
          priority={<ThreadIssuePriority thread={thread} />}
          status={thread.kind === "agent" ? undefined : thread.issue_status}
        />
        <div className="mt-1 flex min-w-0 items-baseline gap-2">
          <ThreadTitle className="min-w-0 grow truncate text-sm" thread={thread} />
          <span className={`shrink-0 text-xs ${textMutedOnCanvas}`}>
            <Timestamp at={thread.reply.created_at} />
          </span>
        </div>
        <RowApprovalMark gate={rowApprovalGate(row)} />
      </header>
      <ThreadBody quote thread={thread} />
      <ThreadCardControls thread={thread} />
    </div>
  );
}
