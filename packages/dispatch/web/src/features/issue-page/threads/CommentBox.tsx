import { type MutationKey, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useMemo, useState } from "react";

import { myRepliesKey } from "../../../api/queries";
import type { Actor } from "../../../api/types";
import { ASK_FORM_WORDS } from "../../ask-body/ask-body-words";
import type { ReplyParent, ReplyTarget } from "../../conversation/composer-model";
import { composerNameOf } from "../../conversation/composer-names";
import {
  type CardReplyLook,
  type HostDraft,
  MentionComposer,
} from "../../conversation/MentionComposer";
import { deliveryPlan, saveCommentEdit } from "../../conversation/send-request";
import { useUnsentDrafts } from "../../conversation/unsent-drafts";
import { useReachedAgents } from "../../dashboard/ThreadItem";
import { partyMention } from "../../refs/party-mention";
import { type DraftParties, draftParties } from "../../refs/party-references";
import { ANSWER_LINES, CONTROL_LABELS, THREADS_WORDS } from "../page-words";
import { POINTER_HEIGHT, THREADS_CONTROL } from "./thread-controls";

/** A reply box's look in the card's words, its send at Threads' control height
 *  (`POINTER_HEIGHT`): the card's own box is 36 px below 768 px alone, and a coarse pointer takes
 *  36 px at every width. Its Cancel reply, and a refused send's Retry and Discard draft, are
 *  Threads' own control (`THREADS_CONTROL`), its 14 px words at that height. */
const CARD_REPLY: CardReplyLook = {
  controlClassName: THREADS_CONTROL,
  empty: ASK_FORM_WORDS.refused.empty,
  keySends: THREADS_WORDS.box.key_sends,
  refused: ANSWER_LINES.threads_reply_not_sent,
  send: CONTROL_LABELS.reply,
  sendClassName: POINTER_HEIGHT,
  sending: THREADS_WORDS.box.replying,
};

/** The foot box keeps its reply address but needs no visual chip (content BOX-4). */
const STANDING_REPLY: CardReplyLook = { ...CARD_REPLY, showReplyQuote: false };

/** New thread's post box in the card's look (content NEW-17, NEW-19, BOX-3): its field named
 *  "Post", its send "Send" at Threads' control height, "Sending…" while the send is out, and New
 *  thread's refusal, its Retry and Discard draft Threads' own control. */
const POST_LOOK: CardReplyLook = {
  controlClassName: THREADS_CONTROL,
  empty: ASK_FORM_WORDS.refused.empty,
  field: THREADS_WORDS.post_box,
  keySends: THREADS_WORDS.box.key_sends,
  refused: ANSWER_LINES.threads_message_not_sent,
  send: CONTROL_LABELS.send,
  sendClassName: POINTER_HEIGHT,
  sending: ANSWER_LINES.sending,
};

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
 * box at the foot of a comment thread, and the box a reply control opens under a comment. It is a
 * `MentionComposer` with the `@` picker, as Dashboard's thread item mounts one (`ThreadItem.tsx`),
 * in the new page's palette (`palette="page"`) as that item draws it on the new page, under this
 * part's own box id (`threads-reply` in `DISPATCH_WRITING_BOXES`), so `@` offers the parties the
 * picker offers on `main` and the agent picked is stored in the comment's mentions. A reply to a
 * comment names it (`reply_to`), which the server stores as its thread's head with the comment it
 * answers (`answers`). An ask's own thread is the ask card's (`AskCard`), which draws its own box.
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
  sendKey,
}: {
  /** The issue is closed, which takes a comment all the same; the composer says so itself. */
  readonly closed: boolean;
  readonly issueKey: string;
  /** The reader ends the reply with Cancel reply or Escape. The box at the foot takes none: it is
   *  the record's standing reply. */
  readonly onLeave?: () => void;
  readonly parent: AnsweredPost;
  readonly sendKey: MutationKey;
}): ReactNode {
  const queryClient = useQueryClient();
  const { agents, reach } = useReachedAgents();
  const owner = useMemo(() => ({ issueKey, kind: "issue" as const }), [issueKey]);
  const replyTo = useMemo<ReplyTarget>(
    () => ({ actor: parent.author, excerpt: "", id: parent.id, parentKind: "comment" }),
    [parent.author, parent.id]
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
        cardReply={onLeave === undefined ? STANDING_REPLY : CARD_REPLY}
        closed={closed}
        inline
        mutationKey={sendKey}
        onCancelReply={onLeave}
        onClose={noClose}
        onSent={() => {
          // Threads' pages stand under these prefixes, so the record draws the
          // reply where it was sent; the reader's own write moves their unread threads too.
          void queryClient.invalidateQueries({ queryKey: ["comments", issueKey] });
          // A comment inside an ask's thread stands in the ask's pages too.
          if ((parent.ask_id ?? null) !== null)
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

/** The agent a post names (content NEW-3): its address, a role or a session, and the name its
 *  mention is written with. */
export interface PostMention {
  readonly target: string;
  readonly title: string;
}

/**
 * What a post sends of the words the reader wrote (`HostDraft.prepareComment`): the words with
 * the chosen agent's mention in a paragraph of its own before them, so the server stores the agent
 * in the comment's mentions and tells it (content NEW-18), unless the words name it already. A
 * delivery command the reader typed (`/btw`, `/aside`) stays at the start, as the Inbox's compose
 * dialog keeps it (`issueCommentDraft`). Words that are empty, or a command alone, are refused, so
 * Send waits for words (content NEW-17).
 */
function postComment(
  draft: string,
  mention: PostMention | undefined
): { body: string; parties: DraftParties; refusal: string | null } {
  const prose = deliveryPlan(draft, "steer").body;
  const written = draftParties(prose);
  if (prose.trim() === "") return { body: draft, parties: written, refusal: POST_LOOK.empty };
  const link =
    mention === undefined || written.targets.includes(mention.target)
      ? undefined
      : partyMention(mention.target, mention.title);
  if (link === undefined) return { body: draft, parties: written, refusal: null };
  const comment = `${link}\n\n${prose}`;
  return {
    body: draft.slice(0, draft.length - prose.length) + comment,
    parties: draftParties(comment),
    refusal: null,
  };
}

/** The id of the comment Dispatch's answer to a send names, or undefined where it named none. */
function writtenId(answer: unknown): string | undefined {
  return typeof answer === "object" &&
    answer !== null &&
    "id" in answer &&
    typeof answer.id === "string"
    ? answer.id
    : undefined;
}

/**
 * New thread's box in post mode (content NEW-3, NEW-17 to NEW-19, BOX-6): a comment on the issue,
 * written with the `@` picker as every comment box of Threads is (`threads-reply` in
 * `DISPATCH_WRITING_BOXES`), in the card's look with the field named "Post". The agent New
 * thread's chooser picked is no word of the field: the send puts its mention before the words
 * (`postComment`), so a pick changed while the reader writes changes whom the post names and
 * leaves the words as they are. A post may name no agent.
 *
 * The box keeps its words itself (`HostDraft`), under its send name in the reader's unsent drafts,
 * as New thread's message box keeps its own, so they stay when New thread closes and opens again;
 * Discard starts the field again empty. Once the post lands, Threads' comment pages are read again
 * and `onSent` takes the new thread's id, which the view opens.
 */
export function PostBox({
  issueKey,
  mention,
  onSent,
  sendKey,
}: {
  readonly issueKey: string;
  /** The agent the post names, absent while the chooser holds none. */
  readonly mention: PostMention | undefined;
  readonly onSent: (id: string) => void;
  readonly sendKey: MutationKey;
}): ReactNode {
  const queryClient = useQueryClient();
  const { agents, reach } = useReachedAgents();
  const unsent = useUnsentDrafts();
  const name = composerNameOf(sendKey);
  // Counted up by Discard, which starts the composer again with an empty field.
  const [discards, setDiscards] = useState(0);
  const owner = useMemo(() => ({ issueKey, kind: "issue" as const }), [issueKey]);
  const hostDraft: HostDraft = {
    onChange: (body) => unsent.write(name, body === "" ? undefined : { body, replacement: "" }),
    onDiscard: () => {
      unsent.write(name, undefined);
      setDiscards((count) => count + 1);
    },
    prepareComment: (draft) => postComment(draft, mention),
    starting: unsent.read(name)?.body ?? "",
  };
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
        cardReply={POST_LOOK}
        hostDraft={hostDraft}
        inline
        key={discards}
        mutationKey={sendKey}
        onClose={noClose}
        onSent={(answer) => {
          // Threads' pages stand under these prefixes, so the list holds the new thread; the
          // reader's own write moves their unread threads too.
          void queryClient.invalidateQueries({ queryKey: ["comments", issueKey] });
          void queryClient.invalidateQueries({ queryKey: myRepliesKey });
          const id = writtenId(answer);
          if (id !== undefined) onSent(id);
        }}
        owner={owner}
        palette="page"
      />
    </fieldset>
  );
}

/**
 * The reader's own comment opened to edit (R9): a `MentionComposer` over its words, in the new
 * page's palette (`palette="page"`) as `CommentBox`'s, which saves them with
 * `PATCH /api/v1/comments/{id}` (`saveCommentEdit`), as part L's edit line does
 * (`IssueComposer.tsx`'s `EditLine`), under this part's own box id (`threads-comment-edit` in
 * `DISPATCH_WRITING_BOXES`). Once the save lands, the issue's comment reads (and, for a comment
 * inside an ask thread, its ask reads) are read again, which Threads' pages stand under, and the
 * box goes.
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
      saveEdit={async (comment, words, carried, bounds) => {
        const saved = await saveCommentEdit(comment, words, carried, bounds);
        await queryClient.invalidateQueries({ queryKey: ["comments", issueKey] });
        if (inAsk) await queryClient.invalidateQueries({ queryKey: ["asks", issueKey] });
        return saved;
      }}
    />
  );
}
