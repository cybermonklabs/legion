import type { Actor } from "@legion/contracts";
import { type MutationKey, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";
import { myRepliesKey } from "../../../api/queries";
import type { ReplyParent, ReplyTarget } from "../../conversation/composer-model";
import { MentionComposer } from "../../conversation/MentionComposer";

const noClose = (): void => {};

interface AnsweredPost extends ReplyParent {
  readonly id: string;
  readonly author: Actor;
  readonly ask_id?: string | null;
}
export function CommentBox({
  closed,
  issueKey,
  onLeave,
  parent,
  parentKind,
  sendKey,
  thread,
}: {
  readonly closed: boolean;
  readonly issueKey: string;
  readonly onLeave?: (byReader: boolean) => void;
  readonly parent: AnsweredPost;
  readonly parentKind: "ask" | "comment";
  readonly sendKey: MutationKey;
  readonly thread?: ReplyTarget["thread"];
}): ReactNode {
  const queryClient = useQueryClient();
  const owner = useMemo(() => ({ issueKey, kind: "issue" as const }), [issueKey]);
  const threadTarget = thread?.target;
  const threadDelivery = thread?.delivery;
  const replyTo = useMemo<ReplyTarget>(
    () => ({
      actor: parent.author,
      excerpt: "",
      id: parent.id,
      parentKind,
      ...(threadTarget === undefined || threadDelivery === undefined
        ? {}
        : { thread: { delivery: threadDelivery, target: threadTarget } }),
    }),
    [parent.author, parent.id, parentKind, threadDelivery, threadTarget]
  );
  return (
    <MentionComposer
      agentNames="cache"
      box="threads-reply"
      closed={closed}
      inline
      mutationKey={sendKey}
      onCancelReply={() => onLeave?.(true)}
      onClose={noClose}
      onSent={() => {
        void queryClient.invalidateQueries({ queryKey: ["comments", issueKey] });
        if (parentKind === "ask" || (parent.ask_id ?? null) !== null)
          void queryClient.invalidateQueries({ queryKey: ["asks", issueKey] });
        void queryClient.invalidateQueries({ queryKey: myRepliesKey });
        onLeave?.(false);
      }}
      owner={owner}
      palette="page"
      replyParent={parent}
      replyTo={replyTo}
      standing={onLeave === undefined}
    />
  );
}
