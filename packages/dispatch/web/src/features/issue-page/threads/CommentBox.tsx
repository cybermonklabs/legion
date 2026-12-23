import { type MutationKey, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";

import { readAfterOwnEdit } from "../../../api/corrected-post";
import { myRepliesKey } from "../../../api/queries";
import type { Actor } from "../../../api/types";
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
}: {
  readonly closed: boolean;
  readonly issueKey: string;
  /** The box goes: the reader ended the reply with Cancel reply or Escape (`byReader`), or a send
   *  of theirs landed. The box at the foot takes none: it is the record's standing reply. */
  readonly onLeave?: (byReader: boolean) => void;
  readonly parent: AnsweredPost;
  readonly parentKind: "ask" | "comment";
  readonly sendKey: MutationKey;
}): ReactNode {
  const queryClient = useQueryClient();
  const owner = useMemo(() => ({ issueKey, kind: "issue" as const }), [issueKey]);
  const replyTo = useMemo<ReplyTarget>(
    () => ({ actor: parent.author, excerpt: "", id: parent.id, parentKind }),
    [parent.author, parent.id, parentKind]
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

export function CommentEditBox({
  body,
  id,
  inAsk = false,
  issueKey,
  onLeave,
}: {
  readonly body: string;
  readonly id: string;
  readonly inAsk?: boolean;
  readonly issueKey: string;
  /** The box goes: the reader closed it (`byReader`), or the save landed. */
  readonly onLeave: (byReader: boolean) => void;
}): ReactNode {
  const queryClient = useQueryClient();
  const owner = useMemo(() => ({ issueKey, kind: "issue" as const }), [issueKey]);
  const edit = useMemo(() => ({ body, id }), [body, id]);
  const mutationKey = useMemo(() => ["threads-comment-edit", id], [id]);
  return (
    <MentionComposer
      box="threads-comment-edit"
      edit={edit}
      kind="comment"
      mutationKey={mutationKey}
      onClose={onLeave}
      onSent={() => onLeave(false)}
      owner={owner}
      palette="page"
      saveEdit={async (comment, save) => {
        const saved = await save();
        await readAfterOwnEdit(queryClient, ["comments", issueKey], comment);
        if (inAsk) await queryClient.invalidateQueries({ queryKey: ["asks", issueKey] });
        return saved;
      }}
    />
  );
}
