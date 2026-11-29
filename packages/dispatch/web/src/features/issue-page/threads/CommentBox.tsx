import { type MutationKey, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useEffect, useMemo, useRef, useState } from "react";

import { myRepliesKey } from "../../../api/queries";
import { invalidateWaitingForPaused } from "../../../api/query-client";
import { useListReadBound } from "../../../api/read-bound";
import type { Actor } from "../../../api/types";
import type { ReplyParent, ReplyTarget } from "../../conversation/composer-model";
import { MentionComposer } from "../../conversation/MentionComposer";
import { useReachedAgents } from "../../dashboard/ThreadItem";
import { DetailsErrorLine } from "../details-error";
import { STATE_LINES } from "../page-words";

/** Nothing to do where the composer would close: a box of Threads goes by its host's state. */
const noClose = (): void => {};

/** The post a box answers, as the record holds it now. */
interface AnsweredPost extends ReplyParent {
  readonly id: string;
  readonly author: Actor;
  readonly ask_id?: string | null;
}
/**
 * A box of Threads that writes a comment (dispatch://INFRA-5704/spec#b-r-mentions, R9, R11): the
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
  closed,
  issueKey,
  onLeave,
  parent,
  parentKind,
  sendKey,
}: {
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
  const { agents, reach } = useReachedAgents();
  const owner = useMemo(() => ({ issueKey, kind: "issue" as const }), [issueKey]);
  const replyTo = useMemo<ReplyTarget>(
    () => ({ actor: parent.author, excerpt: "", id: parent.id, parentKind }),
    [parent.author, parent.id, parentKind]
  );
  return (
    <fieldset
      className="m-0 min-w-0 border-0 p-0"
      onFocus={reach}
      onPointerEnter={reach}
      onTouchStart={reach}
    >
      <MentionComposer
        agentNames="cache"
        agents={agents}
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
          if (parentKind === "ask" || (parent.ask_id ?? null) !== null)
            void queryClient.invalidateQueries({ queryKey: ["asks", issueKey] });
          void queryClient.invalidateQueries({ queryKey: myRepliesKey });
          onLeave?.();
        }}
        owner={owner}
        palette="page"
        replyParent={parent}
        replyTo={replyTo}
        standing={onLeave === undefined}
      />
    </fieldset>
  );
}

/**
 * The reader's own comment opened to edit (R9): a `MentionComposer` over its words, in the new
 * page's palette (`palette="page"`) as `CommentBox`'s, which saves them with
 * `PATCH /api/v1/comments/{id}` (`saveCommentEdit`, the composer's own), as part L's edit line
 * does (`IssueComposer.tsx`'s `EditLine`), under this part's own box id (`threads-comment-edit` in
 * `DISPATCH_WRITING_BOXES`). Once the save lands, the issue's comment reads (and, for a comment
 * inside an ask thread, its ask reads) are read again, which Threads' pages stand under, and the
 * box holds Save through them until they settle and the box goes, or until the request deadline
 * (`REQUEST_DEADLINE_MS`) has passed since the save landed. Past it the box says, in the place
 * of the comment's words, why the read has not settled, with a Retry that reads the comments
 * again and never saves again, and goes once that read settles.
 */
export function CommentEditBox({
  body,
  id,
  inAsk = false,
  issueKey,
  onLeave,
}: {
  readonly body: string;
  readonly id: string;
  /** Whether the comment stands inside an ask thread, whose pages are under `["asks", issueKey]`. */
  readonly inAsk?: boolean;
  readonly issueKey: string;
  /** The box goes: the save landed and the reads after it settled, or the reader closed it. */
  readonly onLeave: () => void;
}): ReactNode {
  const queryClient = useQueryClient();
  const owner = useMemo(() => ({ issueKey, kind: "issue" as const }), [issueKey]);
  const edit = useMemo(() => ({ body, id }), [body, id]);
  const mutationKey = useMemo(() => ["threads-comment-edit", id], [id]);
  // Every write of a comment reads the issue's comments again under that read's one hold, said
  // on the row whose write made it alone (`useListReadBound`): here the comment this box edits.
  const [unsettledOf, holdThroughComments, readAgain, retrying] = useListReadBound([
    "comments",
    issueKey,
  ]);
  const unsettled = unsettledOf(id);
  // Whether the bound ended the hold after the save (`holdAfterSave`) before the reads after it
  // settled: the box then says why in the comment's place, and goes once they settle - by the
  // line's Retry, or the network back. Reads that settled within the bound make the box go in the
  // task the hold answers in (`readSettled`), as the save's landing did before it was held, so the
  // composer never leaves the page with the focus in it before the box has gone.
  const [saved, setSaved] = useState(false);
  const readSettled = useRef(false);
  useEffect(() => {
    if (saved && unsettled === undefined) onLeave();
  }, [onLeave, saved, unsettled]);
  if (saved) {
    return unsettled === undefined ? null : (
      <DetailsErrorLine
        message={`${STATE_LINES.comments_unreadable} ${unsettled}.`}
        onRetry={readAgain}
        retrying={retrying}
      />
    );
  }
  return (
    <MentionComposer
      box="threads-comment-edit"
      edit={edit}
      // The save is the composer's own, the write alone, so the send's deadline counts nothing
      // past its landing. The box holds Save from there through the reads, each waiting on a
      // fetch the network has paused, under the one bound of the comments' hold.
      holdAfterSave={(comment, press) => {
        readSettled.current = false;
        const read = Promise.all([
          invalidateWaitingForPaused(queryClient, ["comments", issueKey]),
          inAsk ? invalidateWaitingForPaused(queryClient, ["asks", issueKey]) : undefined,
        ]);
        // Heard before the hold hears it, so it is known by the time the hold answers.
        const settled = () => {
          readSettled.current = true;
        };
        read.then(settled, settled);
        return holdThroughComments(comment, read, press);
      }}
      kind="comment"
      mutationKey={mutationKey}
      onClose={onLeave}
      onSent={() => {
        if (readSettled.current) onLeave();
        else setSaved(true);
      }}
      owner={owner}
      palette="page"
    />
  );
}
