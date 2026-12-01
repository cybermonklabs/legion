import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import type { UseQueryResult } from "@tanstack/react-query";
import { useQueryClient } from "@tanstack/react-query";
import { type FormEvent, type ReactNode, useCallback, useId, useState } from "react";
import { createPortal } from "react-dom";

import { type ArtifactOwner, api, type WriteBounds } from "../../api/client";
import type {
  Ask,
  AskRead,
  Comment,
  CommentWithTrees,
  CreateCommentInput,
  OpenAskOwner,
} from "../../api/types";
import { dsGhostControl, OrderIcon } from "../../components/design-controls";
import { QueryError } from "../../components/QueryError";
import { useTooltips } from "../../components/tooltips";
import { submitOnModifiedEnter } from "../../hooks/submitOnModifiedEnter";
import { useSending } from "../../hooks/useSending";
import { enabledCardHoverBorder, textPrimaryOnSurface, unreadDotBg } from "../../theme/classes";
import {
  borderDefault,
  borderStrong,
  linkHoverText,
  linkText,
  pageInkText,
  pageLineBorder,
  pageQuietText,
  textMutedOnSurface,
  textSecondaryOnCanvas,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { appendToDraft, DraftUploadStatus, useDraftUpload } from "../artifacts/ArtifactUpload";
import { AskAvatar } from "../ask-body/ask-agent";
import { MentionField } from "../conversation/MentionField";
import { AgentName } from "../refs/AgentName";
import { PostBody } from "../refs/PostBody";
import { EditedMark } from "../refs/PostMarks";
import { postDeletion } from "../refs/post-marks";
import { Timestamp } from "../refs/Timestamp";
import { textSourceOf } from "../refs/text-references";
import type { DwellRef } from "../shell/useDwell";
import { EarlierReplies } from "../threads/EarlierReplies";
import { threadLayout } from "../threads/thread-layout";
import { THREAD_ORDER_LABELS, type ThreadOrder } from "../threads/thread-order";
import { stoppedNote, useKeyedWrite } from "../writes/useKeyedWrite";
import type { AskPress } from "./outstanding-answers";
import { askArtifactId } from "./owner-reads";
import { useQuestionLabel } from "./question-label";
import { clearReplyDraft, setReplyDraft, useReplyDraft } from "./reply-drafts";
import { ThreadOn } from "./ThreadOn";
import { UnsentText } from "./UnsentText";

export type CreateReply = (
  issueKey: string,
  input: CreateCommentInput,
  bounds: WriteBounds
) => Promise<Comment>;

const createReply: CreateReply = (issueKey, input, bounds) =>
  api.createComment(issueKey, input, bounds);

function AskReply({
  comment,
  current = false,
  markRef,
  threadOn,
  unread = false,
}: {
  comment: CommentWithTrees;
  current?: boolean;
  markRef?: DwellRef;
  /** What the thread is on, which this reply's head names after its author (`ThreadOn`). */
  threadOn?: OpenAskOwner | null;
  /** Whether the reader has not read this reply, which its byline marks with the blue dot (the
   *  design's Part 2, 9.2 row 8; CR-4). */
  unread?: boolean;
}): ReactNode {
  return (
    // No fill and no indent around a reply: the thread is a run of bylines on the card's own
    // ground, each reply under the one before it in time order (CR-4).
    <li
      aria-current={current ? "true" : undefined}
      className="text-sm"
      data-reply=""
      data-reply-unread={unread ? "" : undefined}
      ref={markRef}
    >
      {/* Its author's avatar, the unread mark, its author and its age above its words (the
          design's Part 2, 9.2 row 8). The "·" stands in one unbreakable run with the spaces
          beside it, so a byline that wraps never starts or ends a line with one (the design's
          Part 5, 22.3). */}
      <p className={`flex min-h-7 min-w-0 items-center gap-2 text-xs ${textMutedOnSurface}`}>
        <AskAvatar actor={comment.author} />
        {unread ? (
          <span
            aria-label="Unread"
            className={`size-2 shrink-0 rounded-full ${unreadDotBg}`}
            role="img"
          />
        ) : null}
        <span className="min-w-0">
          <AgentName actor={comment.author} inline />
          <ThreadOn owner={threadOn} />
          <span className="whitespace-nowrap"> · </span>
          <Timestamp at={comment.created_at} />
          <EditedMark at={comment.edited_at} deleted={postDeletion(comment)} />
        </span>
      </p>
      <div className={`mt-1 ${textPrimaryOnSurface}`}>
        <PostBody
          deleted={postDeletion(comment)}
          markdown={comment.body}
          source={textSourceOf("comment", comment.id, comment.issue_key)}
          surface="ask-thread-reply"
          tree={comment.body_tree}
        />
      </div>
    </li>
  );
}

/** One press of a reply: the ask it is of (`AskPress`), the text it posts, and its question as
 *  the label names it (`questionWords`). */
interface ReplyPress extends AskPress {
  readonly questionWords: string;
  readonly text: string;
}

/** AskCard owns the `["ask-thread", ask.id]` query, initializing it from an Inbox row when
 *  available; every card renders the shared thread without a duplicate read. */
export type AskThreadQuery = UseQueryResult<AskRead, Error>;

/**
 * Whether an ask's thread takes a reply through the reply composer: every ask that is no longer
 * open, whether it was answered or resolved (resolved, retracted, declined or withdrawn alike),
 * since the conversation under a question goes on after the question is settled. An open ask has
 * no reply composer: its card's one composer answers it or asks back.
 */
export function takesReply(ask: Pick<Ask, "state">): boolean {
  return ask.state !== "open";
}

/**
 * The text of a reply the reader was writing under a settled ask that has since opened again (a
 * withdrawn ask whose issue was reopened, a retracted question a document's settlement restored),
 * or `""` when there is none. An open ask draws no reply composer (`takesReply`), so without this
 * the draft would sit in `reply-drafts.ts` with nothing showing it: the thread draws it read-only
 * where the composer stood (`UnsentReply`), as the card draws an answer whose question closed
 * under it (`unsentAnswer` in `useAskAnswerForm.ts`). The draft stays the ask's, so the composer
 * picks it up again if the ask is settled once more.
 */
export function useUnsentReply(ask: Pick<Ask, "id" | "state">): string {
  const [draft] = useReplyDraft(ask.id);
  return takesReply(ask) || draft.trim() === "" ? "" : draft;
}

/** What the unsent reply's box says, on today's pages and inside `NoTooltips` alike. */
const UNSENT_REPLY_WHY =
  "This question opened again before you sent your reply, so it was not sent. Your text is here to copy.";

/**
 * Each colour the unsent box draws inside `NoTooltips`, the new issue page's: its rule the
 * page's, what happened to the reader's text in the quiet grey, and that text in the ink. They
 * stand in a table, as `AskCard`'s do, because `theme/text-on-background.test.ts` reads a class
 * only where it names an export of `theme/classes.ts` or `theme/shell-classes.ts`, and the issue
 * page's shared controls test (`shared-controls.tooltips.test.tsx`) pairs each entry here with the
 * page's grounds.
 */
const ON_PAGE = {
  ink: pageInkText,
  quiet: pageQuietText,
  rule: pageLineBorder,
} as const;

/** Text the reader wrote that no form will send any more, read-only and copyable where its box
 *  stood: the thread's unsent reply (`UnsentReply`) and the card's unsent answer (`AskCard`).
 *  `main`'s `UnsentText` outside `NoTooltips`, the same box in the page's colours inside. */
export function UnsentBox({
  className,
  testId,
  text,
  why,
}: {
  /** The caller's own spacing around the box. */
  className?: string;
  testId: string;
  text: string;
  why: string;
}): ReactNode {
  const tooltips = useTooltips();
  if (tooltips) {
    return <UnsentText className={className} testId={testId} text={text} why={why} />;
  }
  // Inside `NoTooltips` the box is drawn in the page's colours, which `UnsentText` does not take,
  // and the reader's own words are a value, which breaks anywhere.
  return (
    <div
      className={`rounded-xl border p-3 ${ON_PAGE.rule} ${className ?? ""}`}
      data-testid={testId}
    >
      <p className={`text-xs ${ON_PAGE.quiet}`}>{why}</p>
      <p
        className={`mt-1 max-w-full text-sm whitespace-pre-wrap [overflow-wrap:anywhere] ${ON_PAGE.ink}`}
      >
        {text}
      </p>
    </div>
  );
}

/** `useUnsentReply`'s text, read-only and copyable, in the reply composer's place. */
export function UnsentReply({ className, text }: { className?: string; text: string }): ReactNode {
  return (
    <UnsentBox className={className} testId="ask-unsent-reply" text={text} why={UNSENT_REPLY_WHY} />
  );
}

/**
 * The reply form under an ask that is no longer open (`takesReply`). It posts to the ask's issue,
 * or to its document for a project-document ask, then invalidates the shared thread so the reply
 * shows first. Its draft is the ask's (`reply-drafts.ts`), and its send is the ask's too: while
 * any composer's reply to this ask is out, every composer for it, including one mounted since,
 * shows the draft disabled. A file pasted or dropped into the field uploads to `uploadOwner` and
 * its text joins the draft.
 */
export function AskReplyComposer({
  ask,
  createReply: reply = createReply,
  sendInto,
  uploadOwner,
}: {
  ask: Ask;
  createReply?: CreateReply;
  /** Where the send stands when the thread places it: the element under the whole thread, so
   *  that the box keeps its place next to the newest reply in either order (`AskThread`,
   *  c-fixes row 12). Without one it stands under the box, in the form, as it always did. */
  sendInto?: HTMLElement | null;
  /** Where a file pasted or dropped into the reply goes: the ask's issue, or its document's
   *  project. Without one the field takes a paste as text. */
  uploadOwner?: ArtifactOwner;
}): ReactNode {
  const queryClient = useQueryClient();
  // The form's own id, which its send names wherever the thread stands it.
  const formId = useId();
  const [body, setBody] = useReplyDraft(ask.id);
  // Keyed by the ask, so the send outlives the composer that started it and any composer for the
  // ask sees it in flight.
  const mutationKey = ["ask-reply", ask.id];
  const { sending } = useSending(mutationKey);
  // A file's text joins the draft of the ask it was pasted or dropped under, which its press
  // carries (`useDraftUpload`): a host may draw this composer for another ask before it lands.
  const upload = useDraftUpload((text: string, askId: string) =>
    setReplyDraft(askId, (current) => appendToDraft(current, text))
  );
  const uploading = upload.pending > 0;
  const question = useQuestionLabel(ask);
  // The form shows a refused reply itself, with Retry, under the draft it kept. Each press
  // carries the ask it replies to, as an answer's does (`useAskAnswerForm`): where it posts, and
  // the draft and the thread its landing clears and reads again, are that ask's, whichever ask a
  // host draws this composer for by then.
  const submit = useKeyedWrite({
    method: "POST",
    write: (press: ReplyPress, bounds) => {
      if (press.ask.issue_key === null) {
        return api.createArtifactComment(
          askArtifactId(press.ask),
          { ask_id: press.ask.id, body: press.text },
          bounds
        );
      }
      return reply(press.ask.issue_key, { ask_id: press.ask.id, body: press.text }, bounds);
    },
    inline: true,
    // The question goes in as its plain-text projection, the words the card draws: the reading
    // list's `write-label` (`DISPATCH_READING_SURFACES`) says why. Each press carries the line as
    // it reads at the press, while the composer is drawn for that ask, so a Retry made once a host
    // has drawn the composer for the next one names the question it answers.
    label: (press: ReplyPress) => `Reply on “${press.questionWords}”`,
    mutationKey,
    onSuccess: (_comment, press) => {
      clearReplyDraft(press.ask.id, press.text);
      void queryClient.invalidateQueries({ queryKey: ["ask-thread", press.ask.id] });
    },
  });

  const submitReply = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    const text = body.trim();
    // A reply sent while a picture is still uploading would go without it.
    if (text === "" || sending || uploading) {
      return;
    }
    submit.mutate({ ask, questionWords: question.line(), text });
  };

  // The send, which stands under the box or, where the thread places it, under the whole thread:
  // it names the form it sends, so a press reaches this form from either place.
  const send = (
    <>
      {/* Where the thread stands the send (`sendInto`), it keeps the right end of the box's one
          line, with what the reply reaches at its left; where it stands under the box, it stays
          at the line's start as it always did (CR-8). */}
      <button
        className={`ds-control inline-flex h-7 items-center rounded-md border px-3 text-sm font-medium max-md:h-9 ${sendInto === undefined ? "self-start" : "ml-auto"} ${borderStrong} ${textSecondaryOnSurface} ${enabledCardHoverBorder} disabled:cursor-not-allowed disabled:opacity-50`}
        disabled={body.trim() === "" || sending || uploading}
        form={formId}
        type="submit"
      >
        {sending ? "Replying…" : "Reply"}
      </button>
      {submit.isError ? (
        <div className="basis-full">
          <QueryError
            message={stoppedNote(submit, "your reply", "posted") ?? "Could not post your reply."}
            onRetry={submit.retry}
            retrying={submit.isPending}
          />
        </div>
      ) : null}
    </>
  );
  return (
    <form className="flex flex-col gap-2" id={formId} onSubmit={submitReply}>
      {question.reads}
      <MentionField
        body={body}
        disabled={sending}
        issueKey={ask.issue_key ?? undefined}
        label="Reply"
        // The label is the field's name alone: a line of words over the box would stand between
        // it and the newest reply it is drawn next to (c-fixes row 12).
        labelClassName={`block text-sm font-medium ${textSecondaryOnCanvas}`}
        labelHidden
        onChange={(change) => setBody(change.body)}
        onDrop={
          uploadOwner === undefined ? undefined : (event) => upload.drop(event, uploadOwner, ask.id)
        }
        onKeyDown={(event) => submitOnModifiedEnter(event, { disabled: uploading })}
        onPaste={
          uploadOwner === undefined
            ? undefined
            : (event) => upload.paste(event, uploadOwner, ask.id)
        }
        writing={dispatchWritingBox("ask-thread-reply", "comment")}
      />
      <DraftUploadStatus upload={upload} />
      {sendInto === undefined || sendInto === null ? send : createPortal(send, sendInto)}
    </form>
  );
}

export interface AskThreadProps {
  ask: Ask;
  /** The shared ask-thread query AskCard owns; this component never requests thread data itself. */
  thread: AskThreadQuery;
  /** The box an open question is answered in, which the card hands the thread so that it stands
   *  next to the newest reply with nothing between them: over the replies in Newest first, under
   *  them in Oldest first, where a settled ask's own reply composer stands
   *  (dispatch://INFRA-6758, c-fixes row 12). A host that hands none draws the box itself. */
  answerBox?: ReactNode;
  /** The controls that send what the box holds (Answer, Ask back and Decline, or an approval's
   *  own two), which stand under the whole thread, so nothing of the card's stands between the
   *  box and the newest reply in either order (c-fixes row 12). */
  answerControls?: ReactNode;
  createReply?: CreateReply;
  /** What a settled ask's reply reaches, which stands at the left of the reply box's own line,
   *  with the send at its right (`AskRecipients`, CR-8): the card hands it, and a thread that
   *  draws no composer of its own draws none. */
  recipients?: ReactNode;
  /** False where the caller renders the reply composer itself: a collapsed thread
   *  (Conversation, decision blocks) puts it after its own Write a reply control. */
  showComposer?: boolean;
  /** A thread inside an open ask card inherits the card's compact flow. */
  embedded?: boolean;
  /** Where a file pasted or dropped into the reply goes (`AskReplyComposer`). */
  uploadOwner?: ArtifactOwner;
  /** The shared thread read mark for the ask (`AskCard`, `useMarkThreadRead`), placed on the
   *  newest reply's own element when that reply is the newest write the card shows. */
  markNewest?: DwellRef;
  /** The reply a deep link named, which only the Conversation passes: that reply carries
   *  `aria-current`, and the fold over the older replies opens when it is one of them. */
  currentReplyId?: string;
  /** Whether the card's host pins what answers the ask at the foot of its column, in view while
   *  the document the card holds scrolls above it (the design's Part 4, 9.6 row 4): with no
   *  reply the box and the controls stand there, and with replies the jump to them does, until
   *  the discussion is on screen. The Inbox's reading column passes it for a card that holds a
   *  document; every other host and every card without one draws them where they stand. */
  pinAnswer?: boolean;
  /** The order the thread reads in: the reader's own choice, which the card holds
   *  (`threads/thread-order.ts`). */
  order: ThreadOrder;
  /** Changes the reader's thread order. Given, the thread draws its head: "N replies", then the
   *  order control, which sets the one preference every thread reads (dispatch://INFRA-6758; the
   *  design's Part 2, 9.2 row 8). */
  onOrderChange?: (next: ThreadOrder) => void;
  /** The ids of the replies the reader has not read (`unreadWrites` in
   *  `threads/thread-layout.ts`): an unread reply is never folded away. */
  unread?: ReadonlySet<string>;
  /** What the thread is on, which each reply's head names (`ThreadOn`): the Inbox's alone. */
  threadOn?: OpenAskOwner | null;
}

/**
 * The reply thread under a question: every comment that replies directly to the ask
 * (Comment.ask_id) plus their own reply chains, in the reader's thread order, with the replies
 * outside the newest two folded behind **Show N earlier replies** (`threads/thread-layout.ts`,
 * drawn by `threads/EarlierReplies.tsx`, the fold control the Inbox's thread body shares).
 * An answered or resolved ask keeps a plain reply composer, next to the newest message
 * (`composerFirst`), and `takesReply` says which asks do; an open ask reserves its single
 * composer for answering or asking back, and draws a reply the reader had not sent before it
 * opened again read-only in the composer's place (`useUnsentReply`).
 */
export function AskThread({
  ask,
  thread,
  answerBox,
  answerControls,
  createReply: reply = createReply,
  recipients,
  showComposer = true,
  embedded = false,
  uploadOwner,
  markNewest,
  currentReplyId,
  pinAnswer = false,
  order,
  onOrderChange,
  unread,
  threadOn,
}: AskThreadProps): ReactNode {
  const replies = thread.data?.replies ?? [];
  const [showAllReplies, setShowAllReplies] = useState<boolean>();
  const { composerFirst, folded, foldedUnread, shown } = threadLayout({
    collapse: true,
    order,
    replies,
    unread,
  });
  const newestReply = replies.at(-1);
  // A link to a reply the fold holds seeds the control open, so the reply it names is on screen
  // rather than behind a control the reader must find. Seeding, not overriding: once the reader
  // uses the control, their choice wins.
  const showAll = showAllReplies ?? folded.some((comment) => comment.id === currentReplyId);

  const replyList =
    shown.length === 0 ? null : (
      <ul className="space-y-4">
        {shown.map((comment) => (
          <AskReply
            comment={comment}
            current={comment.id === currentReplyId}
            key={comment.id}
            markRef={comment === newestReply ? markNewest : undefined}
            threadOn={threadOn}
            unread={unread?.has(comment.id) ?? false}
          />
        ))}
      </ul>
    );
  // The fold and what it holds are one block, drawn furthest from the newest message: under the
  // question in Oldest first, at the foot of the thread in Newest first.
  const fold = (
    <EarlierReplies
      count={folded.length}
      onToggle={() => setShowAllReplies(!showAll)}
      open={showAll}
      replies={(id) => (
        <ul className="space-y-4" id={id}>
          {folded.map((comment) => (
            <AskReply
              comment={comment}
              current={comment.id === currentReplyId}
              key={comment.id}
              threadOn={threadOn}
              unread={unread?.has(comment.id) ?? false}
            />
          ))}
        </ul>
      )}
      unread={foldedUnread}
    />
  );
  const unsentReply = useUnsentReply(ask);
  // The foot under the whole thread, which holds what sends the box: the card's own controls
  // where it hands them, else the reply composer's send, which this thread stands there through
  // `sendInto` (c-fixes row 12). The box keeps the slot the order gives the newest message, so
  // nothing stands between the two in either order.
  const [sendFoot, setSendFoot] = useState<HTMLDivElement | null>(null);
  const ownComposer = answerBox === undefined && showComposer && takesReply(ask);
  // Whether the discussion is on screen, which the jump the host pins at the foot goes by
  // (`pinAnswer`): its own watch, since what it reads is one element's place in the column and
  // not how long a message has been read (`shell/useDwell.ts`). A browser with no observer
  // leaves it unseen, and the jump stands while the host pins one, which reaches the thread
  // either way.
  const [threadOnScreen, setThreadOnScreen] = useState(false);
  const watchThread = useCallback((element: HTMLElement | null) => {
    if (element === null || typeof IntersectionObserver === "undefined") return undefined;
    const watching = new IntersectionObserver((entries) => {
      setThreadOnScreen(entries.some((entry) => entry.isIntersecting));
    });
    watching.observe(element);
    return () => watching.disconnect();
  }, []);
  // The box in the slot the order gives the newest message: the card's answer box where the
  // card hands one (an open question), else the thread's own reply composer, which a settled
  // ask takes. A reply the reader had not sent when the ask opened again stands read-only
  // beside it, on the far side of the box from the replies, so the box keeps its place next to
  // the newest one (`useUnsentReply`; c-fixes row 12).
  const unsent = unsentReply === "" ? null : <UnsentReply text={unsentReply} />;
  const composer =
    answerBox === undefined ? (
      !showComposer ? null : takesReply(ask) ? (
        <AskReplyComposer
          ask={ask}
          createReply={reply}
          sendInto={sendFoot}
          uploadOwner={uploadOwner}
        />
      ) : (
        unsent
      )
    ) : composerFirst ? (
      <>
        {unsent}
        {answerBox}
      </>
    ) : (
      <>
        {answerBox}
        {unsent}
      </>
    );
  // What the host pins at the foot of its column (`pinAnswer`): with no reply the box and the
  // controls, which have nothing to stand under, and with replies the jump to them, which goes
  // once the discussion is on screen (the design's Part 4, 9.6 row 4). The pinned block takes
  // the card's whole width, under a hairline, so a document scrolling above it is never read as
  // part of it.
  const pinned = pinAnswer && (answerBox !== undefined || answerControls !== undefined);
  // The foot of the box: for an open question the card's own line of controls, and for a
  // settled one the reply box's own line - what the reply reaches at its left and the send the
  // composer stands here at its right, so a settled ask draws one box with one line under it,
  // as an open ask's does (CR-8).
  const answerFoot =
    answerControls === undefined && !ownComposer ? null : ownComposer ? (
      <div
        className={`flex flex-wrap items-center gap-2 ${pinned && replies.length === 0 ? "" : "mt-3"}`}
        ref={setSendFoot}
      >
        {recipients}
      </div>
    ) : (
      <div
        className={pinned && replies.length === 0 ? "space-y-3" : "mt-3 space-y-3"}
        ref={setSendFoot}
      >
        {answerControls}
      </div>
    );
  // The bar's rule and ground run the whole width of the card, past the padding the card gives
  // its body, while the bar's own box stays inside that padding: a box that reached past it
  // drew its content past its own box, which Part 5, 21.2 refuses and the card's audit reads
  // (it measured 16 px at the card's `px-4` and 12 px at its `px-3`). A `::before` paints
  // outside without widening anything, so the ground spans the card and the words of the bar
  // start where every other line of the body does. Its colours are written out because
  // Tailwind reads the class from the source, so `pageHairBorder` and `pagePaneBg` cannot be
  // handed to the pseudo through a variable.
  const pinnedBlock = (children: ReactNode) => (
    <div
      className="sticky bottom-0 z-10 mt-3 space-y-3 py-3 before:absolute before:inset-y-0 before:-right-4 before:-left-4 before:-z-10 before:border-page-hair before:border-t before:bg-page-pane before:content-[''] max-md:before:-right-3 max-md:before:-left-3"
      data-ask-pinned-answer=""
    >
      {children}
    </div>
  );
  const threadSection = (
    <section
      aria-label="Replies"
      className={embedded ? "mt-4 space-y-3" : `mt-4 space-y-3 border-t pt-4 ${borderDefault}`}
      data-testid={`thread-${ask.id}`}
      ref={pinned ? watchThread : undefined}
    >
      {onOrderChange === undefined || replies.length === 0 ? null : (
        // The order control stands beside "N replies", not at the far end of the head: at
        // 3840 px the two stood 2,282 px apart (CR-9).
        <div className="flex flex-wrap items-center gap-2" data-thread-head="">
          <span className={`text-xs font-semibold ${pageQuietText}`}>
            {replies.length === 1 ? "1 reply" : `${replies.length} replies`}
          </span>
          <button
            aria-label={`Thread order: ${THREAD_ORDER_LABELS[order]}`}
            className={`${dsGhostControl} ${pageQuietText}`}
            data-thread-order={order}
            onClick={() => onOrderChange(order === "oldest" ? "newest" : "oldest")}
            type="button"
          >
            <OrderIcon />
            {THREAD_ORDER_LABELS[order]}
          </button>
        </div>
      )}
      {/* Three slots, so a change of order moves the ends and leaves the replies where they
          are: the box the reader writes in sits next to the newest message, the fold over the
          earlier replies furthest from it. */}
      {pinned && replies.length === 0 ? null : composerFirst ? composer : fold}
      {replyList}
      {pinned && replies.length === 0 ? null : composerFirst ? fold : composer}
    </section>
  );
  if (pinned && replies.length === 0) {
    return (
      <>
        {threadSection}
        {pinnedBlock(
          <>
            {composer}
            {answerFoot}
          </>
        )}
      </>
    );
  }
  return (
    <>
      {threadSection}
      {answerFoot}
      {pinned && !threadOnScreen
        ? pinnedBlock(
            <button
              className={`ds-control inline-flex h-7 items-center text-sm font-medium max-md:h-9 ${linkText} ${linkHoverText}`}
              data-ask-answer-jump=""
              onClick={() => sendFoot?.scrollIntoView({ block: "end" })}
              type="button"
            >
              {`${replies.length === 1 ? "1 reply" : `${replies.length} replies`}, then the answer`}
            </button>
          )
        : null}
    </>
  );
}
