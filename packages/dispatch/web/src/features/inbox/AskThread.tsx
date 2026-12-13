import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import type { MutationKey, UseQueryResult } from "@tanstack/react-query";
import { hashKey, useQueryClient } from "@tanstack/react-query";
import { Fragment, type ReactNode, useCallback, useContext, useId, useRef, useState } from "react";
import { createPortal } from "react-dom";

import type { ArtifactOwner, WriteMethod } from "../../api/client";
import { holdReadThrough } from "../../api/read-bound";
import type { Ask, AskRead, Comment, CommentWithTrees, OpenAskOwner } from "../../api/types";
import { dsTextAction } from "../../components/design-controls";
import { ARM_ON_PRESS } from "../../components/focus-place";
import { useHeldThroughAnswer } from "../../components/held-press";
import { QueryError } from "../../components/QueryError";
import { RefusableButton } from "../../components/RefusableButton";
import { usePageWords, useTooltips } from "../../components/tooltips";
import { useSending } from "../../hooks/useSending";
import { textPrimaryOnSurface } from "../../theme/classes";
import {
  borderDefault,
  pageInkText,
  pageLineBorder,
  pageQuietText,
  textMutedOnSurface,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { appendToDraft, useDraftUpload } from "../artifacts/ArtifactUpload";
import { AskAvatar } from "../ask-body/ask-agent";
import { ASK_THREAD_WORDS, repliesCount } from "../ask-body/ask-body-words";
import { MentionField, type MentionFieldHandle } from "../conversation/MentionField";
import { placeInView } from "../doc/readers-place";
import { AgentName } from "../refs/AgentName";
import { CopyRefButton } from "../refs/CopyRefButton";
import { PostBody } from "../refs/PostBody";
import { EditedMark } from "../refs/PostMarks";
import { postDeletion } from "../refs/post-marks";
import { type DocumentOwner, itemRoute } from "../refs/routes";
import { Timestamp } from "../refs/Timestamp";
import { textSourceOf } from "../refs/text-references";
import type { DwellRef } from "../shell/useDwell";
import { EarlierReplies } from "../threads/EarlierReplies";
import {
  type QuoteRef,
  useFieldTextarea,
  useQuoteIntake,
  useQuotePlacement,
  withQuote,
} from "../threads/quote-reply";
import { ThreadHead } from "../threads/ThreadHead";
import { threadLayout } from "../threads/thread-layout";
import type { ThreadOrder } from "../threads/thread-order";
import { KeptWriteNotice } from "../writes/KeptWriteNotice";
import { keptNote, stoppedNote, useKeyedWrite } from "../writes/useKeyedWrite";
import { AskAnswerArea } from "./AskAnswerArea";
import { askCommentRequest } from "./ask-comment";
import type { AskPress } from "./ask-writes";
import { emptyDraftRefusal } from "./draft-store";
import { INBOX_NOT_REFRESHED, readInboxAfterSend } from "./inbox-read-back";
import {
  AskReplyWritesContext,
  type OutstandingAnswerWrite,
  type OutstandingAnswerWriteOptions,
  useInboxAnswerWrite,
} from "./outstanding-answers";
import {
  askSendReadKey,
  useInboxAskForm,
  useInboxSendHold,
  useSendFormRef,
} from "./own-send-landing";
import { useQuestionLabel } from "./question-label";
import { clearReplyDraft, setReplyDraft, useReplyDraft } from "./reply-drafts";
import { ThreadOn } from "./ThreadOn";
import { UnreadMark } from "./ThreadTitle";
import { UnsentText } from "./UnsentText";

/** What a host draws in a reply's body, under its byline (`AskReply`): handed the reply and its
 *  words as every host draws them, it answers what stands there in their place - the words with
 *  the host's own controls under them, or an editor over them. Threads' record of a question
 *  hands one (`issue-page/threads/ThreadRecord.tsx`), so its replies keep the record's own Reply
 *  and Edit; no other host hands one, and its replies draw their words alone. */
export type AskReplyBody = (comment: CommentWithTrees, words: ReactNode) => ReactNode;

function AskReply({
  comment,
  current = false,
  markRef,
  owner,
  replyBody,
  threadOn,
  unread = false,
}: {
  comment: CommentWithTrees;
  current?: boolean;
  markRef?: DwellRef;
  /** The project document that owns a reply with no issue, so the reply can name its own
   *  `dispatch://` reference (`itemRoute`). */
  owner?: DocumentOwner;
  /** What the host draws in the reply's body in place of its words alone (`AskReplyBody`). */
  replyBody?: AskReplyBody;
  /** What the thread is on, which this reply's head names after its author (`ThreadOn`). */
  threadOn?: OpenAskOwner | null;
  /** Whether the reader has not read this reply, which its byline marks with the blue dot (the
   *  design's Part 2, 9.2 row 8; CR-4). */
  unread?: boolean;
}): ReactNode {
  const reference = itemRoute("comment", comment, owner);
  // Inside `NoTooltips` a reply draws in the page's colours, as the rest of the card does
  // (`AskCard`'s palette): its byline quiet, its words the ink, its avatar the page's tile
  // (the design's Part 2, 9.2 row 8).
  const tooltips = useTooltips();
  // Inside `NoTooltips` every text carries one of the page's two marks (R21): a reply's words
  // are a value, and the "·" between its author and its time is the page's own, as the card's
  // byline draws it (`ask-body/AskBody.tsx`).
  const page = usePageWords();
  const words = (
    <PostBody
      deleted={postDeletion(comment)}
      markdown={comment.body}
      source={textSourceOf("comment", comment.id, comment.issue_key)}
      surface="ask-thread-reply"
      tree={comment.body_tree}
      wholeText
    />
  );
  return (
    // No fill and no indent around a reply: the thread is a run of bylines on the card's own
    // ground, each reply under the one before it in time order (CR-4). The reply is laid on
    // the named indent's own two columns - the 20 px mark, then 8 px, then the words - so its
    // byline and its words start on one line with the card's kind word and the asker's name,
    // and the indent is a column's width and a gap of the scale rather than 28 px of padding
    // (the design's Part 5, 21.2 rules 1 and 2; the triage's item 33).
    <li
      aria-current={current ? "true" : undefined}
      className="grid grid-cols-[1.25rem_minmax(0,1fr)] gap-x-2 text-sm"
      data-reply=""
      data-reply-unread={unread ? "" : undefined}
      ref={markRef}
    >
      {/* Its author's avatar, the unread mark, its author and its age above its words (the
          design's Part 2, 9.2 row 8). The byline wraps only between the words of the names it
          links - the author's, and what the thread is on - and holds the rest whole: the age,
          the "·" before it, " · edited" and the live mark after the name stand on the line of
          the name's last word. So no line of it starts or ends with "·" (the design's Part 5,
          22.3) and no age breaks inside itself, which on a phone drew "· 4 weeks ago" on a line
          of its own. No break stands before a space, so the "·" stays with the name. */}
      <p
        className={`col-span-2 flex min-h-7 min-w-0 items-center gap-2 text-xs ${tooltips ? textMutedOnSurface : ON_PAGE.quiet}`}
        data-quote-skip=""
      >
        <AskAvatar actor={comment.author} tone={tooltips ? "main" : "page"} />
        {unread ? <UnreadMark /> : null}
        <span className="min-w-0 whitespace-nowrap [&_a]:whitespace-normal" data-reply-byline="">
          <AgentName actor={comment.author} inline markAfterName />
          <ThreadOn owner={threadOn} />
          <span {...page?.pageChrome}>{" · "}</span>
          <Timestamp at={comment.created_at} />
          <EditedMark at={comment.edited_at} deleted={postDeletion(comment)} />
        </span>
        {/* A reply is a node like any other, so it carries the one copy control for its own
            reference to the reply, as a margin thread's comments do, at the design language's
            one control height, 36 px and 28 px from `layout-md`: the width of the frame it
            stands in, the body frame's on the issue page and the window's elsewhere, as every
            copy control's box switches (`copy-button-classes.ts`). Up to a thread 80 rem wide it
            stands at the end of the byline's line, away from the thread head's own controls, so
            no finger's target covers another's; in a wider thread (2560 and 3840 px) it stands
            beside the byline, which it stood up to 1,877 px away from at the line's end. */}
        {reference === undefined ? null : (
          <CopyRefButton
            className="ds-control ml-auto h-9 min-h-0! layout-md:h-7 @min-[80rem]/ask-thread:ml-0"
            route={reference}
          />
        )}
      </p>
      {/* The reply's words stand in the indent's second column, under its author's name and on
          the column the card's kind word and the asker's name stand on, while the reply itself
          keeps the content edge, where its avatar is (CR-4's "no indent and no fill"). A host
          that draws the reply's body (`replyBody`) draws it in that same column. */}
      <div
        className={`col-start-2 mt-1 ${tooltips ? textPrimaryOnSurface : ON_PAGE.ink}`}
        {...page?.authorText}
      >
        {replyBody === undefined ? words : replyBody(comment, words)}
      </div>
    </li>
  );
}

/** One press of a reply: the ask it is of (`AskPress`), the text it posts, and its question as
 *  the label names it (`questionWords`). The text is frozen with the press, a mention the
 *  reader picked in it included. */
interface ReplyPress extends AskPress {
  readonly inboxSend: boolean;
  readonly questionWords: string;
  readonly text: string;
}

/** AskCard owns the `["ask-thread", ask.id]` query, initializing it from an Inbox row when
 *  available; every card renders the shared thread without a duplicate read. */
export type AskThreadQuery = UseQueryResult<AskRead, Error>;

/** The draft a file pasted or dropped into a reply joins: the ask's (`reply-drafts.ts`), with
 *  whether the ask took a reply as a settled ask at the paste, which the text it adds records
 *  (`writtenSettled`). */
interface ReplyUploadDraft {
  readonly askId: string;
  readonly settled: boolean;
}

/** The project of the document an ask was asked on: `documentOwner`, the host's, else the
 *  document the ask is anchored to. */
export function askDocumentProject(
  ask: Pick<Ask, "anchor_artifact">,
  documentOwner: DocumentOwner | undefined
): string | undefined {
  return (documentOwner ?? ask.anchor_artifact)?.project;
}

/** Where a file pasted or dropped into an ask's answer, or into a reply under it, goes: the ask's
 *  issue, else the project of the document it was asked on (`documentOwner`, the host's, where
 *  the ask read carries none), else nowhere, and the box takes a paste as text. */
export function askUploadOwner(
  ask: Pick<Ask, "anchor_artifact" | "issue_key">,
  documentOwner: DocumentOwner | undefined
): ArtifactOwner | undefined {
  if (ask.issue_key !== null) return { issue: ask.issue_key };
  const project = askDocumentProject(ask, documentOwner);
  return project === undefined ? undefined : { project };
}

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
 *
 * Only a draft the reader last wrote while the ask was settled is one (`writtenSettled`): a
 * draft written under an open ask is a reply in progress in a host that replies while the ask is
 * open, not a send that failed.
 */
export function useUnsentReply(ask: Pick<Ask, "id" | "state">): string {
  const settled = takesReply(ask);
  const [draft] = useReplyDraft(ask.id, settled);
  return settled || !draft.writtenSettled || draft.text.trim() === "" ? "" : draft.text;
}

/** What the unsent reply's box says, on today's pages and inside `NoTooltips` alike. */
const UNSENT_REPLY_WHY =
  "This question opened again before you sent your reply, so it was not sent. Your text is here to copy.";

/** What the reply composer says of its write: Dispatch's refusal, and what a reply that ended
 *  without Dispatch's verdict is and what it does once it lands (`stoppedWriteNote`). */
const REPLY_WORDS = {
  failed: "Could not post your reply.",
  made: "posted",
  what: "your reply",
} as const;

/** The subject a reply to the ask `askId` is of (`WriteSpec.subject`), which the composer drawn
 *  for that ask takes a kept one up by. */
function replySubject(askId: string): string {
  return `reply:${askId}`;
}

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

/** `useUnsentReply`'s text, read-only and copyable, in the reply composer's place. Its words are
 *  the reader's, not the ask's, so Define is not offered over them (`data-ask-unsent-reply`,
 *  `useAskCardMenu`'s `NOT_THE_ASKS`). */
export function UnsentReply({ className, text }: { className?: string; text: string }): ReactNode {
  return (
    <div className={className} data-ask-unsent-reply="">
      <UnsentBox testId="ask-unsent-reply" text={text} why={UNSENT_REPLY_WHY} />
    </div>
  );
}

/** What the reply form says of a reply the reader stopped, or that Dispatch refused: a stopped one
 *  may have been posted, and Retry makes that very press again. The Inbox's row of the ask's
 *  thread says the same words of it (`ThreadShortRow`). */
export function replyRefusal(reply: {
  readonly error: unknown;
  readonly method: WriteMethod | undefined;
}): string {
  return stoppedNote(reply, REPLY_WORDS.what, REPLY_WORDS.made) ?? REPLY_WORDS.failed;
}

/**
 * The reply box under an ask that is no longer open (`takesReply`), which is the same answer
 * area as the open card's (`AskAnswerArea.tsx`): the Conversation tab's field and `@` picker,
 * with Reply as the one button it sends by, which says why it refuses an empty draft. It posts
 * to the ask's issue, or to its document for a project-document ask, then invalidates the shared
 * thread so the reply shows first. A picked session's reference is in the comment body, which
 * the server reads for delivery. Its draft is the ask's (`reply-drafts.ts`), and each edit
 * records whether the ask was settled when the reader wrote it, so a thread with no composer
 * shows an unsent reply only where the reader typed it under a settled ask (`useUnsentReply`).
 * Its send is the ask's too: while any composer's reply to this ask is out, every composer for
 * it, including one mounted since, holds the draft. A file pasted or dropped into the field
 * uploads to `uploadOwner` and its text joins the draft.
 *
 * Inside an Inbox the send is not the form's: the Inbox holds it, by ask, as it holds the card's
 * answer (`AskReplyWritesContext`), since the reading column's card goes whenever the reader
 * moves the selection. The send and its refusal outlive the form: the form drawn for the ask
 * again shows them, with Retry, and the row of the ask's thread says what the send is doing
 * (`ThreadShortRow`). Outside an Inbox the form makes its own send, named by its ask, which every
 * composer for the ask on the page reads (`useSending`).
 *
 * A reply a reload ended without Dispatch's verdict is the ask's as well (`reply:<ask id>`): the
 * composer drawn for that ask shows it while it is drawn, says that it was not sent or that
 * Dispatch has not confirmed it, and offers Retry under its own key and Discard
 * (`useKeyedWrite`'s `kept`, `useInboxAnswerWrite`). Pending changes shows the same write too,
 * with no alert of its own, and both act on it.
 *
 * Reply and the box are held while the send is out and through the commit after its answer
 * (`useHeldThroughAnswer`): by `aria-disabled`, never `disabled`, so the one the reader pressed or
 * typed Ctrl+Enter in keeps their focus through the hold. The box is read-only then: Ctrl+Enter in
 * it submits nothing, and a paste or a drop into it uploads nothing. Reply is held the same way
 * while an upload is still out, and while it has nothing to send - nothing typed, which is what a
 * landing that clears the draft leaves - it refuses with its reason (`RefusableButton`), so a
 * Reply the reader pressed keeps the focus as the draft empties. A press of a held or refused
 * Reply sends nothing, and neither does the form's own submit, whatever holds Reply. Inside an
 * Inbox, Reply is held as the Inbox holds its send (`useInboxSendHold`): through the read of the
 * Inbox after an Inbox Send too, whose rows the Inbox keeps until then (`useInboxOwnSend`), with
 * "Replying…" only while the send itself is out. A reply to the ask that a composer outside the
 * Inbox is sending holds it too, with "Replying…", as it holds every composer for the ask.
 */
export function AskReplyComposer({
  ask,
  sendInto,
  quoteKey,
  takeQuoteFocus,
  uploadOwner,
}: {
  ask: Ask;
  /** Where the thread puts the send, directly under its box. In Newest first the box and this
   *  line precede the replies; in Oldest first they follow them. Without a target the send
   *  stays inside the form, under the box. */
  sendInto?: HTMLElement | null;
  /** This card's own Quote reply intake, including a quote that opens its collapsed box. */
  quoteKey?: MutationKey;
  /** The collapsed disclosure's live quote landing, separate from the words it always takes. */
  takeQuoteFocus?: () => boolean;
  /** Where a file pasted or dropped into the reply goes: the ask's issue, or its document's
   *  project. Without one the field takes a paste as text. */
  uploadOwner?: ArtifactOwner;
}): ReactNode {
  const queryClient = useQueryClient();
  const { host: inboxHost, inInbox, onAttach } = useInboxAskForm();
  const [, trackForm] = useSendFormRef({ onAttach });
  const tooltips = useTooltips();
  // The form's own id, which its send names wherever the thread stands it.
  const formId = useId();
  const settled = takesReply(ask);
  const [draft, setDraft] = useReplyDraft(ask.id, settled);
  // Keyed by the ask, so the form's own send outlives the composer that started it and any
  // composer for the ask sees it in flight.
  const mutationKey = ["ask-reply", ask.id];
  const ownSending = useSending(mutationKey).sending;
  // A file's text joins the draft of the ask it was pasted or dropped under, which its press
  // carries (`useDraftUpload`): a host may draw this composer for another ask before it lands.
  const upload = useDraftUpload(
    (text: string, { askId, settled: pastedSettled }: ReplyUploadDraft) =>
      setReplyDraft(askId, (current) => ({
        text: appendToDraft(current.text, text),
        writtenSettled: pastedSettled,
      }))
  );
  const uploading = upload.pending > 0;
  const question = useQuestionLabel(ask);
  // A Quote reply's words go at the end of the draft, and the cursor waits on the empty line
  // under them once the field holds them (`useQuotePlacement`): one handed over while this box
  // is mounted wakes it, and one that opened the box (`AskThreadDisclosure`) is taken as it
  // mounts.
  const fieldHandle = useRef<MentionFieldHandle | null>(null);
  const placeQuote = useQuotePlacement(
    useFieldTextarea(fieldHandle),
    draft.text,
    undefined,
    takeQuoteFocus
  );
  const quoteName = quoteKey === undefined ? undefined : hashKey(quoteKey);
  useQuoteIntake(quoteName, (blocks) => {
    setDraft((current) => {
      const quoted = withQuote(current, blocks);
      if (quoted === null) return current;
      placeQuote(quoted);
      return quoted.text;
    });
  });
  // What a reply's landing clears and reads again, inside an Inbox and outside it: its draft, and
  // the ask's thread.
  const landReply = (press: ReplyPress) => {
    clearReplyDraft(press.ask.id, press.text);
    void queryClient.invalidateQueries({ queryKey: ["ask-thread", press.ask.id] });
  };
  // The form shows a refused reply itself, with Retry, under the draft it kept. Each press
  // carries the ask it replies to, as an answer's does (`useAskAnswerForm`): where it posts, and
  // the draft and the thread its landing clears and reads again, are that ask's, whichever ask a
  // host draws this composer for by then. A reply leaves the ask's row in the Inbox's read: an
  // Inbox Send's landing reads the Inbox again (`readInboxAfterSend`), and the Inbox keeps the
  // ask's rows until that read (`useInboxOwnSend`).
  const options: OutstandingAnswerWriteOptions<Comment, ReplyPress> = {
    drawnFor: replySubject(ask.id),
    // The question goes in as its plain-text projection, the words the card draws: the reading
    // list's `write-label` (`DISPATCH_READING_SURFACES`) says why. Each press carries the line as
    // it reads at the press, while the composer is drawn for that ask, so a Retry made once a host
    // has drawn the composer for the next one names the question it answers.
    label: (press) => `Reply on “${press.questionWords}”`,
    made: REPLY_WORDS.made,
    // A reply a reload kept lands from its Retry here: the draft it was sent from goes, as a
    // press's own landing lets it go, and the thread shows the reply.
    onKeptSuccess: (comment) => {
      if (comment !== null) clearReplyDraft(ask.id, comment.body);
      void queryClient.invalidateQueries({ queryKey: ["ask-thread", ask.id] });
    },
    refreshesUnanswered: (press) => press.inboxSend,
    removesRow: () => false,
    // Made from its request alone, so the store keeps it from the press and a reload before it
    // went out still holds it, to say it was not sent.
    request: (press) => askCommentRequest(press.ask, press.text),
    subject: (press) => replySubject(press.ask.id),
    onPress: (press) => {
      if (!press.inboxSend) return;
      inboxHost?.onAskSendStart(press);
    },
    onError: (_error, press) => {
      if (press.inboxSend) inboxHost?.onAskSendRefused(press);
    },
    onSuccess: (_comment, press, focus) => {
      landReply(press);
      if (!press.inboxSend) return;
      const readBack = holdReadThrough(
        queryClient,
        askSendReadKey("reply", press.ask.id),
        readInboxAfterSend(queryClient),
        focus
      );
      inboxHost?.onAskSendLanded(press, readBack);
      return readBack;
    },
  };
  const inboxWrites = useContext(AskReplyWritesContext);
  const own = useKeyedWrite({
    // Inside an Inbox the form's own send makes no press, so it reads nothing of the ask's
    // replies either: the Inbox's send is the one the form reads them beside.
    drawnFor: inboxWrites === undefined ? options.drawnFor : undefined,
    inline: true,
    label: options.label,
    made: options.made,
    mutationKey,
    onKeptSuccess: options.onKeptSuccess,
    onSuccess: (_comment, press) => landReply(press),
    request: options.request,
    subject: options.subject,
    target: () => undefined,
  });
  const inbox = useInboxAnswerWrite(inboxWrites, ask.id, options);
  const submit: OutstandingAnswerWrite<ReplyPress> = inbox ?? own;
  // A reply to the ask that a composer outside an Inbox is sending (`ownSending`) holds Reply,
  // inside an Inbox too; there the Inbox's own send holds it as the Inbox holds that send
  // (`useInboxSendHold`). A kept reply to this ask that is out holds it as well, with
  // "Replying…" (`keptPending`).
  const inboxHold = useInboxSendHold(AskReplyWritesContext, "reply", ask.id);
  const sending = ownSending || inboxHold?.pending === true || submit.keptPending;
  const writing = ownSending || inboxHold?.writing === true || submit.keptPending;
  const held = useHeldThroughAnswer(sending);
  const unsettled = inInbox ? inboxHold?.unsettled : undefined;
  /** Why Reply refuses the draft as it stands: it posts what the box holds. */
  const refusal = emptyDraftRefusal(draft.text);

  // The field's own Ctrl/Cmd+Enter stands down while a picture is still uploading and while the
  // send holds the box (`AskAnswerArea`), and Reply says the upload is what holds it, so neither
  // way in sends a reply the picture would miss, or a second reply while the first is out.
  const sendReply = () => {
    if (refusal !== null || held || uploading) return;
    submit.mutate({
      ask,
      inboxSend: inInbox,
      questionWords: question.line(),
      text: draft.text.trim(),
    });
  };

  // The send names its form, so a native submit reaches it from the thread's controls line too.
  const send = (reasonId: string | undefined, refusedPress: () => void) => (
    <div className="contents" {...(inInbox ? ARM_ON_PRESS : undefined)}>
      {/* Where the thread stands the send (`sendInto`), it keeps the right end of the box's one
          line, with what the reply reaches at its left, and in a foot 80 rem wide or wider
          (2560 and 3840 px) the two stand together at that end (`answerFoot`); where it
          stands under the box, it stays at the line's start as it always did (CR-8). */}
      {/* The card's one filled send: the thread's box stands under a settled ask alone
          (`takesReply`), where Reply is the act the card is for, and an outlined button
          standing alone among ghost controls is what the design forbids (the design's Part 5,
          22.2 fault 24 and 21.2 rule 3; the triage's item 28). */}
      <RefusableButton
        busy={writing ? "Replying…" : uploading ? "Reply" : undefined}
        className={sendInto === undefined ? "self-start" : "ml-auto @min-[80rem]/ask-foot:ml-0"}
        held={held}
        look="card"
        onRefusedPress={refusedPress}
        refusal={refusal}
        refusalShownBy={reasonId}
        form={formId}
        type="submit"
      >
        Reply
      </RefusableButton>
      {submit.error === null ? (
        submit.kept === undefined ? null : (
          <KeptWriteNotice
            alert={submit.kept.alert}
            className="basis-full"
            message={keptNote(submit.kept, REPLY_WORDS.what, REPLY_WORDS.made)}
            onDiscard={submit.kept.discard}
            onRetry={submit.kept.retry}
          />
        )
      ) : (
        <div className="basis-full">
          <QueryError message={replyRefusal(submit)} onRetry={submit.retry} retrying={sending} />
        </div>
      )}
    </div>
  );
  return (
    <form
      {...(inInbox ? ARM_ON_PRESS : undefined)}
      className="flex flex-col gap-2"
      id={formId}
      // Ctrl/Cmd+Enter submits the form without passing through the button that would have
      // swallowed a refused press, so the form owes the same refusal (`RefusableButton`).
      onSubmit={(event) => {
        event.preventDefault();
        sendReply();
      }}
      ref={trackForm}
    >
      {question.reads}
      <AskAnswerArea
        actions={({ reasonId, refusedPress }) => {
          const node = send(reasonId.reply, refusedPress.reply);
          return sendInto === undefined || sendInto === null ? node : createPortal(node, sendInto);
        }}
        draft={draft.text}
        field={(props) => (
          <MentionField
            {...props}
            held={held}
            fieldRef={fieldHandle}
            issueKey={ask.issue_key ?? undefined}
            label="Reply"
            // The label is the field's name alone: a line of words over the box would stand
            // between it and the newest reply it is drawn next to (c-fixes row 12).
            labelClassName={
              tooltips ? `block text-sm font-medium ${textSecondaryOnCanvas}` : undefined
            }
            labelHidden
            writing={dispatchWritingBox("ask-thread-reply", "comment")}
          />
        )}
        keySends="reply"
        onDraftChange={setDraft}
        readOnly={held}
        refusals={{ reply: refusal }}
        upload={upload}
        uploadDraft={{ askId: ask.id, settled }}
        uploadOwner={uploadOwner}
      />
      {unsettled !== undefined ? (
        <QueryError message={`${INBOX_NOT_REFRESHED} ${unsettled}.`} />
      ) : null}
    </form>
  );
}

export interface AskThreadProps {
  ask: Ask;
  /** The shared ask-thread query AskCard owns; this component never requests thread data itself. */
  thread: AskThreadQuery;
  /** The box an open question is answered in. The card hands it to the thread to place with its
   *  controls before the replies in Newest first, after them in Oldest first, where a settled
   *  ask's own reply composer stands. A host that hands none draws the box itself. */
  answerBox?: ReactNode;
  /** The controls that send what the box holds (Answer, Ask back and Decline, or an approval's
   *  own two). They stay directly under the box and move with it when the order changes. */
  answerControls?: ReactNode;
  /** What a settled ask's reply reaches, which stands at the left of the reply box's own line,
   *  with the send at its right (`AskRecipients`, CR-8): the card hands it, and a thread that
   *  draws no composer of its own draws none. */
  recipients?: ReactNode;
  /** False where the caller renders the reply composer itself: a collapsed thread
   *  (Conversation, decision blocks) puts it after its own Write a reply control. */
  showComposer?: boolean;
  /** Where a file pasted or dropped into the reply goes (`AskReplyComposer`). */
  uploadOwner?: ArtifactOwner;
  /** The shared thread read mark for the ask (`AskCard`, `useMarkThreadRead`), placed on the
   *  newest reply's own element when that reply is the newest write the card shows. */
  markNewest?: DwellRef;
  /** The reply a deep link named, which only the Conversation passes: that reply carries
   *  `aria-current`, and the fold over the older replies opens when it is one of them. */
  currentReplyId?: string;
  /** The project document that owns an ask with no issue, so each reply can name its own
   *  `dispatch://` reference (`AskReply`, `itemRoute`). */
  owner?: DocumentOwner;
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
   *  order control, which sets the one preference every thread reads (the
   *  design's Part 2, 9.2 row 8). */
  onOrderChange?: (next: ThreadOrder) => void;
  /** The thread's quote target and the reply box's intake key, private to this card. */
  quote?: { readonly key: MutationKey; readonly ref: QuoteRef };
  /** The ids of the replies the reader has not read (`unreadWrites` in
   *  `threads/thread-layout.ts`): an unread reply is never folded away. */
  unread?: ReadonlySet<string>;
  /** What the thread is on, which each reply's head names (`ThreadOn`): the Inbox's alone. */
  threadOn?: OpenAskOwner | null;
  /** What a host draws in each reply's body in place of its words alone (`AskReplyBody`):
   *  Threads' record of a question alone hands it. */
  replyBody?: AskReplyBody;
}

/**
 * The reply thread under a question: every comment that replies directly to the ask
 * (Comment.ask_id) plus their own reply chains, in the reader's thread order, with the replies
 * outside the newest two folded behind **Show N earlier replies** (`threads/thread-layout.ts`,
 * drawn by `threads/EarlierReplies.tsx`, the fold control the Inbox's thread body shares).
 * An answered or resolved ask keeps a plain reply composer, next to the newest message
 * (`composerFirst`), and `takesReply` says which asks do; an open ask reserves its single
 * composer for answering or asking back, and draws a reply the reader had not sent before it
 * opened again read-only in the composer's place (`useUnsentReply`). An open approval request
 * kept a reply box of its own beside the note its Approve carries, which drew the card two
 * empty boxes (the accepted root R37, "one box"; step 9's review, fix 6): it has one box now,
 * the note, as every other open ask has its answer.
 */
export function AskThread({
  ask,
  thread,
  answerBox,
  answerControls,
  recipients,
  showComposer = true,
  uploadOwner,
  markNewest,
  currentReplyId,
  owner,
  pinAnswer = false,
  order,
  onOrderChange,
  quote,
  unread,
  threadOn,
  replyBody,
}: AskThreadProps): ReactNode {
  const tooltips = useTooltips();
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

  // The replies the thread shows. `data-ask-answer-thread` is how the reading column's answer
  // keeper finds the replies it watches above the card's answer box (`answer-place.ts`), which
  // stands outside the list. While that box stands under the replies (Oldest first, not pinned
  // at the column's foot), the list is drawn with no reply in it too, hidden, so the keeper
  // finds it before the first reply arrives. The box always follows it there, so the hidden list
  // is never the thread's last element and changes none of the thread's spacing.
  const replyList =
    shown.length === 0 && (answerBox === undefined || composerFirst || pinAnswer) ? null : (
      <ul className="space-y-4" data-ask-answer-thread="" hidden={shown.length === 0}>
        {shown.map((comment) => (
          <AskReply
            comment={comment}
            current={comment.id === currentReplyId}
            key={comment.id}
            markRef={comment === newestReply ? markNewest : undefined}
            owner={owner}
            replyBody={replyBody}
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
              owner={owner}
              replyBody={replyBody}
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
  // The controls line stays under the box: the card's controls where it hands them, otherwise
  // the reply composer's send, drawn into this line through `sendInto`.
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
  // The box in the slot nearest the newest message: the card's answer box for an open question,
  // otherwise the thread's reply box for a settled ask. Its controls follow it in the same
  // group. An unsent reply stays on the group's far side from the replies (`useUnsentReply`).
  const unsent = unsentReply === "" ? null : <UnsentReply text={unsentReply} />;
  // One reply composer under a settled ask. An open ask uses its host's answer box instead.
  // With no host answer box, the send joins the thread's controls line through `sendInto`.
  const replyBox = !showComposer ? null : takesReply(ask) ? (
    <AskReplyComposer
      ask={ask}
      quoteKey={quote?.key}
      sendInto={answerBox === undefined ? sendFoot : undefined}
      uploadOwner={uploadOwner}
    />
  ) : null;
  // Where that box stands, a draft is a reply the reader is still writing rather than one no
  // form will send, so no unsent note stands beside it (`useUnsentReply`).
  const unsentBeside = replyBox === null ? unsent : null;
  // The host's answer box stays nearest the replies within the writing fields.
  const composer =
    answerBox === undefined ? (
      (replyBox ?? unsentBeside)
    ) : composerFirst ? (
      <>
        {unsentBeside}
        {replyBox}
        {answerBox}
      </>
    ) : (
      <>
        {answerBox}
        {replyBox}
        {unsentBeside}
      </>
    );
  // What the host pins at the foot of its column (`pinAnswer`): with no reply the box and the
  // controls, which have nothing to stand under, and with replies the jump to them, which goes
  // once the discussion is on screen (the design's Part 4, 9.6 row 4). The pinned block takes
  // the card's whole width, under a hairline, so a document scrolling above it is never read as
  // part of it.
  const pinned = pinAnswer && (answerBox !== undefined || answerControls !== undefined);
  // With no reply the pinned block holds the box and its controls whole, and the thread draws
  // neither.
  const pinsWhole = pinned && replies.length === 0;
  // The foot of the box: for an open question the card's own line of controls, and for a
  // settled one the reply box's own line - what the reply reaches at its left and the send the
  // composer stands here at its right, so a settled ask draws one box with one line under it,
  // as an open ask's does (CR-8). In a foot 80 rem wide or wider (2560 and 3840 px) the two
  // stand together at the line's end, as the open question's do (`AskBody`'s
  // `answerControls`): at its two ends they stood up to 2,100 px apart.
  const answerFoot =
    answerControls === undefined && !ownComposer ? null : ownComposer ? (
      <div
        className={`@container/ask-foot ${pinsWhole ? "" : "mt-3"}`}
        data-ask-composer-foot=""
        data-quote-skip=""
      >
        <div
          className="flex flex-wrap items-center gap-2 @min-[80rem]/ask-foot:justify-end"
          ref={setSendFoot}
        >
          {recipients}
        </div>
      </div>
    ) : (
      <div
        className={pinsWhole ? "space-y-3" : "mt-3 space-y-3"}
        data-ask-composer-foot=""
        data-quote-skip=""
        ref={setSendFoot}
      >
        {answerControls}
      </div>
    );
  // Keep one composer subtree when the order swaps the thread's ends. Oldest first retains
  // its controls after the section; Newest first puts them in the same slot as the box.
  const composerGroup = (
    <Fragment key="composer">
      {composer}
      {composerFirst ? answerFoot : null}
    </Fragment>
  );
  // The bar's rule and ground run the whole width of the card, past the padding the card gives
  // its body, while the bar's own box stays inside that padding: a box that reached past it
  // drew its content past its own box, which Part 5, 21.2 refuses and the card's audit reads
  // (it measured 16 px at the card's `px-4` and 12 px at its `px-3`). A `::before` paints
  // outside without moving anything, so the ground spans the card and the words of the bar
  // start where every other line of the body does. It reaches exactly the card's own padding,
  // which the card hands over as `--ask-card-pad` (`AskCard.tsx`): a ground that reached
  // farther would stand past the card and make the column it is in scroll sideways, as it did
  // by 4 px in the reading view's wider windows, whose body is `px-3` (c-fixes row 26 at
  // 1022 px). Its colours are written out because Tailwind reads the class from the source, so
  // `pageHairBorder` and `pagePaneBg` cannot be handed to the pseudo through a variable.
  const pinnedBlock = (children: ReactNode) => (
    <div
      className="sticky bottom-0 z-10 mt-3 space-y-3 py-3 before:absolute before:inset-y-0 before:right-[calc(var(--ask-card-pad,16px)*-1)] before:left-[calc(var(--ask-card-pad,16px)*-1)] before:-z-10 before:border-page-hair before:border-t before:bg-page-pane before:content-['']"
      data-ask-pinned-answer=""
    >
      {children}
    </div>
  );
  const threadRef = useCallback(
    (element: HTMLElement | null) => {
      const unwatch = pinned ? watchThread(element) : undefined;
      const unquote = quote?.ref(element);
      return () => {
        unwatch?.();
        unquote?.();
      };
    },
    [pinned, quote?.ref, watchThread]
  );
  // One rule between the question and its thread on every ask, open or settled, on the card's
  // content edges: an open ask drew none, so its thread ran on from its options. A thread whose
  // box and controls stand pinned at the column's foot holds nothing here, and the pinned block
  // draws its own rule. The section is the size container its replies' copy controls read
  // (`AskReply`).
  const threadSection = (
    <section
      aria-label="Replies"
      className={`@container/ask-thread mt-4 space-y-3 ${pinsWhole ? "" : `border-t pt-4 ${tooltips ? borderDefault : ON_PAGE.rule}`}`}
      // The handle the browser rows find the ask's thread by (`e2e/ask-card-quote.e2e.ts`).
      data-ask-thread=""
      data-testid={`thread-${ask.id}`}
      ref={threadRef}
    >
      {/* The one thread head every thread of the app draws (`threads/ThreadHead.tsx`): a reply
          thread and an agent message thread in the Inbox draw this same one (the design's Part
          2, 10.3 row 2). */}
      <ThreadHead count={replies.length} onOrderChange={onOrderChange} order={order} />
      {/* The composer group sits nearest the newest reply; the fold over earlier replies
          sits furthest from it. The thread and its unfolded state stay mounted. */}
      {pinsWhole ? null : composerFirst ? composerGroup : fold}
      {replyList}
      {pinsWhole ? null : composerFirst ? fold : composerGroup}
    </section>
  );
  if (pinsWhole) {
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
      {composerFirst ? null : answerFoot}
      {pinned && !threadOnScreen
        ? pinnedBlock(
            <button
              className={dsTextAction}
              data-ask-answer-jump=""
              // The reader's place moves through the one module that records it, so the
              // landing correction does not read this jump as the reader's own scroll.
              onClick={() => {
                if (sendFoot !== null) placeInView(sendFoot, { block: "end" });
              }}
              type="button"
            >
              {`${repliesCount(replies.length)}${ASK_THREAD_WORDS.then_the_answer}`}
            </button>
          )
        : null}
    </>
  );
}
