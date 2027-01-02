import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { issueCommentsQuery, issueMessagesQuery } from "../../api/queries";
import type { MessageRead } from "../../api/types";
import { usePageIssueQuery } from "../../hooks/usePageIssueQuery";
import { newestAttempt } from "../agents/exchange-delivery";
import type { ReplyTarget } from "../conversation/composer-model";
import { deliveryMode } from "../conversation/delivery";
import { MentionComposer } from "../conversation/MentionComposer";
import type { HistoryTurn } from "./history-model";

function threadDelivery(read: MessageRead): ReplyTarget["thread"] {
  const { target } = read.message;
  if (target === null || target === undefined) return undefined;
  const last = newestAttempt([read.message, ...(read.replies ?? [])]);
  return { delivery: deliveryMode(last?.delivery ?? "") ?? "steer", target };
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
  const onMessage = root.kind === "message";
  const closed = useQuery({ ...usePageIssueQuery(issueKey), enabled: false }).data?.closed_at;
  const message = useQuery({
    ...issueMessagesQuery(issueKey),
    enabled: onMessage,
    staleTime: Number.POSITIVE_INFINITY,
  }).data?.find((thread) => thread.message.id === root.id);
  const comment = useQuery({
    ...issueCommentsQuery(issueKey),
    enabled: !onMessage,
    staleTime: Number.POSITIVE_INFINITY,
  }).data?.find((one) => one.id === root.id);
  const parent = onMessage ? message?.message : comment;
  const thread = message === undefined ? undefined : threadDelivery(message);
  return (
    <div className="mt-1 ml-3" data-history-reply-box={root.id}>
      <MentionComposer
        autoFocus
        box="inbox-thread-reply"
        closed={closed !== undefined && closed !== null}
        inline
        {...(onMessage ? {} : { kind: "comment" as const })}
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
