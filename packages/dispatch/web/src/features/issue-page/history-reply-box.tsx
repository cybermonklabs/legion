import type { Comment } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { issueCommentsQuery } from "../../api/queries";
import { usePageIssueQuery } from "../../hooks/usePageIssueQuery";
import { agentThreadOf, type ReplyTarget } from "../conversation/composer-model";
import { MentionComposer } from "../conversation/MentionComposer";
import type { HistoryTurn } from "./history-model";

function threadOf(comments: readonly Comment[], id: string): ReplyTarget["thread"] {
  const comment = comments.find((one) => one.id === id);
  if (comment === undefined || comment.ask_id !== null) return undefined;
  const head = comments.find((one) => one.id === (comment.reply_to ?? comment.id));
  if (head === undefined) return undefined;
  return agentThreadOf(head, [head, ...comments.filter((one) => one.reply_to === head.id)]);
}

function createdId(answer: unknown): string | undefined {
  if (typeof answer !== "object" || answer === null || !("id" in answer)) return undefined;
  return typeof answer.id === "string" ? answer.id : undefined;
}

export function HistoryReplyBox({
  issueKey,
  onClose,
  onSent,
  root,
}: {
  readonly issueKey: string;
  readonly onClose: (byReader: boolean) => void;
  readonly onSent: (reply: string | undefined) => void;
  readonly root: HistoryTurn;
}): ReactNode {
  const closed = useQuery({ ...usePageIssueQuery(issueKey), enabled: false }).data?.closed_at;
  const comments = useQuery({
    ...issueCommentsQuery(issueKey),
    staleTime: Number.POSITIVE_INFINITY,
  }).data;
  const parent = comments?.find((one) => one.id === root.id);
  const thread = comments === undefined ? undefined : threadOf(comments, root.id);
  return (
    <div className="mt-1 ml-3" data-history-reply-box={root.id}>
      <MentionComposer
        autoFocus
        box="inbox-thread-reply"
        closed={closed !== undefined && closed !== null}
        inline
        kind="comment"
        mutationKey={["history-reply", issueKey, root.id]}
        onCancelReply={() => onClose(true)}
        onClose={onClose}
        onSent={(answer) => onSent(createdId(answer))}
        owner={{ issueKey, kind: "issue" }}
        readPending={parent === undefined}
        replyParent={parent}
        replyTo={{
          actor: root.author,
          excerpt: "",
          id: root.id,
          parentKind: root.kind,
          questionDocument: root.questionDocument,
          ...(thread === undefined ? {} : { thread }),
        }}
      />
    </div>
  );
}
