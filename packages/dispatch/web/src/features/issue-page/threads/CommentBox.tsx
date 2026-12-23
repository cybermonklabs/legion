import { type MutationKey, type QueryClient, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";

import { readAfterOwnEdit } from "../../../api/corrected-post";
import { myRepliesKey } from "../../../api/queries";
import type { Actor } from "../../../api/types";
import type { ReplyParent, ReplyTarget } from "../../conversation/composer-model";
import { MentionComposer } from "../../conversation/MentionComposer";

/** Nothing to do where the composer would close: a box of Threads goes by its host's state. */
const noClose = (): void => {};

/** The post a box answers, as the record holds it now. */
interface AnsweredPost extends ReplyParent {
  readonly id: string;
  readonly author: Actor;
  readonly ask_id?: string | null;
}

/** Refresh both the issue's pages and the card's own independently cached thread. */
function readAskAgain(
  queryClient: QueryClient,
  issueKey: string,
  askId: string | undefined
): Promise<unknown> {
  return Promise.all([
    queryClient.invalidateQueries({ queryKey: ["asks", issueKey] }),
    askId === undefined
      ? undefined
      : queryClient.invalidateQueries({ queryKey: ["ask-thread", askId] }),
  ]);
}
/**
 * A box of Threads that writes a comment: the
 * box at the foot of a comment thread or of a settled ask, and the box a reply control opens under
 * a comment. It is a `MentionComposer` with the `@` picker, as Dashboard's thread item mounts one
 * (`ThreadItem.tsx`), in the new page's palette (`palette="page"`) as that item draws it on the
 * new page, under this part's own box id (`threads-reply` in `DISPATCH_WRITING_BOXES`), so `@`
 * offers the parties the picker offers on `main` and the agent picked is stored in the comment's
 * mentions. A reply to a comment names it (`reply_to`), which the server stores as its thread's
 * head with the comment it answers (`answers`), and on a settled ask it names the ask (`ask_id`).
 *
 * Its send name is the box's own, so a draft typed in a box that goes - another entry's Reply,
 * Cancel reply, Escape - is kept under it, and the box that opens there again shows it. The box
 * at the foot is the record's standing reply, which nothing ends.
 */
export function CommentBox({
  askId,
  closed,
  issueKey,
  onLeave,
  parent,
  parentKind,
  sendKey,
}: {
  readonly askId?: string;
  /** The issue is closed, which takes a comment all the same; the composer says so itself. */
  readonly closed: boolean;
  readonly issueKey: string;
  /** The reader ends the reply with Cancel reply or Escape. The box at the foot takes none: it is
   *  the record's standing reply. */
  readonly onLeave?: () => void;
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
      onCancelReply={onLeave}
      onClose={noClose}
      onSent={() => {
        // Threads' pages stand under these prefixes, so the record draws the
        // reply where it was sent; the reader's own write moves their unread threads too.
        void queryClient.invalidateQueries({ queryKey: ["comments", issueKey] });
        if (askId !== undefined || parentKind === "ask" || (parent.ask_id ?? null) !== null)
          void readAskAgain(queryClient, issueKey, askId);
        void queryClient.invalidateQueries({ queryKey: myRepliesKey });
        onLeave?.();
      }}
      owner={owner}
      palette="page"
      replyParent={parent}
      replyTo={replyTo}
      standing={onLeave === undefined}
    />
  );
}

/**
 * The reader's own comment opened to edit (R9): a `MentionComposer` over its words, in the new
 * page's palette (`palette="page"`) as `CommentBox`'s, which saves them with
 * `PUT /api/v2/comments/{id}/body` held to the body its editor read (`commentEditRequest`), as
 * part L's edit line does (`IssueComposer.tsx`'s `EditLine`), under this part's own box id
 * (`threads-comment-edit` in `DISPATCH_WRITING_BOXES`). Once the save lands, the issue's comment
 * reads (and, for a comment inside an ask thread, its ask reads) are read again, which Threads'
 * pages stand under, and the box goes.
 */
export function CommentEditBox({
  askId,
  body,
  id,
  inAsk = false,
  issueKey,
  onLeave,
}: {
  readonly askId?: string;
  readonly body: string;
  readonly id: string;
  /** Whether the comment stands inside an ask thread, whose pages are under `["asks", issueKey]`. */
  readonly inAsk?: boolean;
  readonly issueKey: string;
  /** The box goes: the save landed, or the reader closed it. */
  readonly onLeave: () => void;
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
      onSent={onLeave}
      owner={owner}
      palette="page"
      saveEdit={async (comment, save) => {
        const saved = await save();
        await readAfterOwnEdit(queryClient, ["comments", issueKey], comment);
        if (inAsk || askId !== undefined) await readAskAgain(queryClient, issueKey, askId);
        return saved;
      }}
    />
  );
}
