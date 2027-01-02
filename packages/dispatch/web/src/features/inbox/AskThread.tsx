import type { Ask, AskRead, Comment, CommentWithTrees, OpenAskOwner } from "@legion/contracts";
import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import {
  hashKey,
  type MutationKey,
  type UseQueryResult,
  useQueryClient,
} from "@tanstack/react-query";
import { memo, type ReactNode, useContext, useRef, useState } from "react";
import { type ArtifactOwner, apiErrorMessage, type WriteMethod } from "../../api/client";
import { usePageRead } from "../../api/page-error";
import { askThreadQuery } from "../../api/queries";
import { holdReadThrough } from "../../api/read-bound";
import { ARM_ON_PRESS } from "../../components/focus-place";
import { useHeldThroughAnswer } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { PageError } from "../../components/PageError";
import { QueryError } from "../../components/QueryError";
import { RefreshFailed } from "../../components/RefreshFailed";
import { RefusableButton } from "../../components/RefusableButton";
import { useTooltips } from "../../components/tooltips";
import { resetTextareaHistory } from "../../hooks/textarea-history";
import { useSending } from "../../hooks/useSending";
import { appendToDraft, appendUploadText } from "../../lib/textarea-edit";
import { textPrimaryOnSurface, textPrimaryOnSurfaceMuted } from "../../theme/classes";
import {
  borderDefault,
  pageInkText,
  pageLineBorder,
  pageQuietText,
  surfaceMutedBg,
  textMutedOnSurface,
  textMutedOnSurfaceMuted,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { useDraftUploadWithCounter } from "../artifacts/ArtifactUpload";
import {
  HeldFoot,
  HeldFootBox,
  ReplySent,
  usePaneHoldsFoot,
  useReplySent,
} from "../ask-body/held-foot";
import {
  MentionField,
  type MentionFieldHandle,
  sharedDraftKey,
} from "../conversation/MentionField";
import { AgentName, Avatar } from "../refs/AgentName";
import { CopyRefButton } from "../refs/CopyRefButton";
import { PostBody } from "../refs/PostBody";
import { EditedMark } from "../refs/PostMarks";
import { postDeletion } from "../refs/post-marks";
import { type DocumentOwner, itemRoute } from "../refs/routes";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import type { DwellRef } from "../shell/useDwell";
import { EarlierReplies } from "../threads/EarlierReplies";
import { FootConversation } from "../threads/FootConversation";
import { useInHeldFoot } from "../threads/held-foot-context";
import {
  type QuoteRef,
  useFieldTextarea,
  useQuoteIntake,
  useQuotePlacement,
} from "../threads/quote-reply";
import { RepliesHead } from "../threads/RepliesHead";
import { useSteadyThreadLayout } from "../threads/thread-layout";
import { type ThreadOrder, useThreadOrder } from "../threads/thread-order";
import { emptyDraftRefusal } from "../writes/draft-store";
import { KeptWriteNotice } from "../writes/KeptWriteNotice";
import { retryCanHelp, stoppedNote } from "../writes/keyed-write";
import { useReadWait } from "../writes/read-hold";
import { useAskSubmitGuard, useHeldPress } from "../writes/second-press";
import { keptNote, useKeyedWrite } from "../writes/useKeyedWrite";
import { REPLY_SEND_WORDS } from "../writes/write-words";
import { AskAnswerArea, AskAnswerNotes } from "./AskAnswerArea";
import { AskReaches } from "./AskRecipients";
import { askCommentRequest } from "./ask-comment";
import type { AskPress } from "./ask-writes";
import { settleDraftUpload, startDraftUploads, useDraftUploads } from "./draft-uploads";
import { heldPressWords } from "./held-press-words";
import { INBOX_NOT_REFRESHED, readInboxAfterSend } from "./inbox-read-back";
import {
  AskReplyWritesContext,
  type OutstandingAnswerWrite,
  type OutstandingAnswerWriteOptions,
  useInboxAnswerWrite,
} from "./outstanding-answers";
import { askSendReadKey, useInboxAskForm, useInboxSendHold } from "./own-send-forms";
import { useQuestionLabel } from "./question-label";
import {
  clearReplyDraft,
  replyDraft,
  setReplyDraft,
  useReplyDraft,
  useReplyDraftSelected,
} from "./reply-drafts";
import { useSendFormRef } from "./send-form-landing";
import { threadMentionFailures } from "./ThreadMentionFailures";
import { ThreadOn } from "./ThreadOn";
import { UnreadDot } from "./UnreadDot";
import { UnsentText } from "./UnsentText";

const AskReply = memo(function AskReply({
  askId,
  comment,
  current = false,
  framed = false,
  markRef,
  owner,
  replies,
  threadOn,
  unread = false,
}: {
  askId: string;
  comment: CommentWithTrees;
  current?: boolean;
  framed?: boolean;
  markRef?: DwellRef;
  owner?: DocumentOwner;
  replies: readonly CommentWithTrees[];
  threadOn?: OpenAskOwner | null;
  unread?: boolean;
}): ReactNode {
  const reference = itemRoute("comment", comment, owner);
  const tooltips = useTooltips();
  const words = (
    <PostBody
      taskComments={WHOLE_TEXT}
      deleted={postDeletion(comment)}
      markdown={comment.body}
      source={textSourceOf(
        "comment",
        comment.id,
        comment.issue_key,
        comment.question_document,
        comment.author.kind
      )}
      surface="ask-thread-reply"
      tree={comment.body_tree}
      wholeText
    />
  );
  const failures = threadMentionFailures(comment, {
    reads: [askThreadQuery(askId).queryKey],
    thread: replies,
  });
  if (framed) {
    return (
      <li
        aria-current={current ? "true" : undefined}
        className="grid grid-cols-[1.25rem_minmax(0,1fr)] gap-x-2 text-sm"
        data-reply=""
        data-reply-unread={unread ? "" : undefined}
        ref={markRef}
      >
        <p
          className={`col-span-2 flex min-h-7 min-w-0 items-center gap-2 text-xs ${tooltips ? textMutedOnSurface : pageQuietText}`}
          data-quote-skip=""
        >
          <Avatar actor={comment.author} size="small" />
          <span className="min-w-0 whitespace-nowrap [&_a]:whitespace-normal" data-reply-byline="">
            <AgentName actor={comment.author} inline />
            <ThreadOn owner={threadOn} /> · <Timestamp at={comment.created_at} />
            <EditedMark at={comment.edited_at} deleted={postDeletion(comment)} />
          </span>
          {unread ? <UnreadDot /> : null}
          {reference === undefined ? null : <CopyRefButton className="ml-auto" route={reference} />}
        </p>
        <div className={`col-start-2 mt-1 ${tooltips ? textPrimaryOnSurface : pageInkText}`}>
          {words}
          {failures}
        </div>
      </li>
    );
  }
  return (
    <li
      aria-current={current ? "true" : undefined}
      className={`rounded-lg p-2 text-sm ${surfaceMutedBg}`}
      data-reply=""
      ref={markRef}
    >
      <div className={textPrimaryOnSurfaceMuted}>{words}</div>
      {failures}
      <p className={`mt-1 flex flex-wrap items-center gap-x-2 text-xs ${textMutedOnSurfaceMuted}`}>
        {}
        <span>
          <AgentName actor={comment.author} inline />
          <ThreadOn owner={threadOn} /> · <Timestamp at={comment.created_at} />
          <EditedMark at={comment.edited_at} deleted={postDeletion(comment)} />
        </span>
        {}
        {reference === undefined ? null : <CopyRefButton route={reference} />}
      </p>
    </li>
  );
});

interface ReplyPress extends AskPress {
  readonly inboxSend: boolean;
  readonly questionWords: string;
  readonly text: string;
}

interface ReplyUploadDraft {
  readonly askId: string;
  readonly settled: boolean;
}

export type AskThreadQuery = UseQueryResult<AskRead, Error>;

export function askDocumentProject(
  ask: Pick<Ask, "anchor_artifact">,
  documentOwner: DocumentOwner | undefined
): string | undefined {
  return (documentOwner ?? ask.anchor_artifact)?.project;
}

export function askUploadOwner(
  ask: Pick<Ask, "anchor_artifact" | "issue_key">,
  documentOwner: DocumentOwner | undefined
): ArtifactOwner | undefined {
  if (ask.issue_key !== null) return { issue: ask.issue_key };
  const project = askDocumentProject(ask, documentOwner);
  return project === undefined ? undefined : { project };
}

export function takesReply(ask: Pick<Ask, "state">): boolean {
  return ask.state !== "open";
}

export function useUnsentReply(ask: Pick<Ask, "id" | "state">): string {
  const settled = takesReply(ask);
  return useReplyDraftSelected(ask.id, (draft) =>
    settled || !draft.writtenSettled || draft.text.trim() === "" ? "" : draft.text
  );
}

const UNSENT_REPLY_WHY =
  "This question opened again before you sent your reply, so it was not sent. Your text is here to copy.";

export const REPLY_WORDS = {
  ...REPLY_SEND_WORDS,
  failed: "Could not post your reply.",
} as const;

export function replySubject(askId: string): string {
  return `reply:${askId}`;
}

const ON_PAGE = {
  ink: pageInkText,
  quiet: pageQuietText,
  rule: pageLineBorder,
} as const;

export function UnsentBox({
  className,
  testId,
  text,
  why,
}: {
  className?: string;
  testId: string;
  text: string;
  why: string;
}): ReactNode {
  const tooltips = useTooltips();
  if (tooltips) {
    return <UnsentText className={className} testId={testId} text={text} why={why} />;
  }
  return (
    <div
      className={`rounded-lg border p-3 ${ON_PAGE.rule} ${className ?? ""}`}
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

export function UnsentReply({ className, text }: { className?: string; text: string }): ReactNode {
  return (
    <div className={className} data-ask-unsent-reply="">
      <UnsentBox testId="ask-unsent-reply" text={text} why={UNSENT_REPLY_WHY} />
    </div>
  );
}

export function replyRefusal(reply: {
  readonly error: unknown;
  readonly method: WriteMethod | undefined;
}): string {
  return (
    stoppedNote(reply, REPLY_WORDS.what, REPLY_WORDS.made) ??
    apiErrorMessage(reply.error, REPLY_WORDS.failed)
  );
}

export function AskReplyComposer({
  ask,
  onSent,
  quoteKey,
  reaches,
  takeQuoteFocus,
  uploadOwner,
}: {
  ask: Ask;
  onSent?: (() => void) | undefined;
  quoteKey?: MutationKey;
  reaches?: { readonly thread: AskRead | undefined };
  takeQuoteFocus?: () => boolean;
  uploadOwner?: ArtifactOwner;
}): ReactNode {
  const queryClient = useQueryClient();
  const { host: inboxHost, inInbox, onAttach } = useInboxAskForm();
  const [, trackForm] = useSendFormRef({ onAttach });
  const tooltips = useTooltips();
  const settled = takesReply(ask);
  const [draft, setDraft] = useReplyDraft(ask.id, settled);
  const fieldHandle = useRef<MentionFieldHandle | null>(null);
  const upload = useDraftUploadWithCounter<ReplyUploadDraft>({
    add: (count, { askId }) => startDraftUploads(`reply:${askId}`, count),
    pending: useDraftUploads(`reply:${ask.id}`),
    settle: (text, { askId, settled: pastedSettled }) => {
      if (text !== undefined) {
        const field = askId === ask.id ? (fieldHandle.current?.textarea() ?? null) : null;
        appendUploadText(field, draft.text, text, () =>
          setReplyDraft(askId, (current) => ({
            text: appendToDraft(current.text, text),
            writtenSettled: pastedSettled,
          }))
        );
      }
      settleDraftUpload(`reply:${askId}`);
    },
  });
  const uploading = upload.pending > 0;
  const question = useQuestionLabel(ask);
  const mutationKey = ["ask-reply", ask.id];
  const { sending: ownSending, sendingNow } = useSending(mutationKey);
  const placeQuote = useQuotePlacement(
    useFieldTextarea(fieldHandle),
    draft.text,
    undefined,
    takeQuoteFocus
  );
  const quoteName = quoteKey === undefined ? undefined : hashKey(quoteKey);
  useQuoteIntake(quoteName, (blocks) => placeQuote(blocks, setDraft));
  const landReply = (press: ReplyPress) => {
    if (clearReplyDraft(press.ask.id, press.text)) {
      resetTextareaHistory(sharedDraftKey({ askId: press.ask.id, store: "reply" }), "");
    }
    if (replyDraft(press.ask.id) === "") onSent?.();
    void queryClient.invalidateQueries({ queryKey: ["ask-thread", press.ask.id] });
  };
  const options: OutstandingAnswerWriteOptions<Comment, ReplyPress> = {
    drawnFor: replySubject(ask.id),
    label: (press) => `Reply on “${press.questionWords}”`,
    made: REPLY_WORDS.made,
    onKeptSuccess: (comment, _write, { pressedHere }) => {
      if (comment !== null && clearReplyDraft(ask.id, comment.body)) {
        resetTextareaHistory(sharedDraftKey({ askId: ask.id, store: "reply" }), "");
      }
      if (pressedHere && replyDraft(ask.id) === "") onSent?.();
      void queryClient.invalidateQueries({ queryKey: ["ask-thread", ask.id] });
    },
    refreshesUnanswered: (press) => press.inboxSend,
    removesRow: () => false,
    request: (press) => askCommentRequest(press.ask, press.text),
    subject: (press) => replySubject(press.ask.id),
    onPress: (press) => {
      if (!press.inboxSend) return;
      inboxHost?.onAskSendStart(press, false);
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
    },
  };
  const inboxWrites = useContext(AskReplyWritesContext);
  const own = useKeyedWrite({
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
  const inboxHold = useInboxSendHold(AskReplyWritesContext, "reply", ask.id);
  const sending = ownSending || inboxHold?.pending === true || submit.keptPending;
  const writing = ownSending || inboxHold?.writing === true || submit.keptPending;
  const held = useHeldThroughAnswer(sending);
  const replyHeld = () => held || sendingNow();
  const { press } = useAskSubmitGuard(ask.id);
  const heldPress = heldPressWords(useHeldPress(ask.id), {
    changes: false,
    documents: [],
    kind: ask.kind === "approval" ? "request" : "question",
  });
  const unsettled = inInbox ? inboxHold?.unsettled : undefined;
  const readWait = useReadWait();
  const refusal = emptyDraftRefusal(draft.text) ?? readWait;
  const inFoot = useInHeldFoot();
  const replySent = useReplySent(draft.text, submit.isSuccess ? submit.submittedAt : 0, inFoot);

  const sendReply = () => {
    if (refusal !== null || replyHeld() || uploading) return;
    press("reply", () =>
      submit.mutate({
        ask,
        inboxSend: inInbox,
        questionWords: question.line(),
        text: draft.text,
      })
    );
  };

  const retryKept = submit.kept?.retry;

  return (
    <form
      {...(inInbox ? ARM_ON_PRESS : undefined)}
      className="flex flex-col gap-2"
      onSubmit={(event) => {
        event.preventDefault();
        sendReply();
      }}
      ref={trackForm}
    >
      {question.reads}
      <AskAnswerArea
        draft={draft.text}
        heldPress={heldPress}
        keySends="reply"
        onDraftChange={setDraft}
        readOnly={held}
        refusals={{ reply: refusal }}
        upload={upload}
        uploadDraft={{ askId: ask.id, settled }}
        uploadOwner={uploadOwner}
      >
        {({ field, notes, reasonId, refusedPress }) => {
          const reply = (
            <RefusableButton
              busy={writing ? "Replying…" : uploading ? "Reply" : undefined}
              className={reaches === undefined ? "self-start" : "ml-auto"}
              held={held}
              look={inFoot ? "card-action" : "secondary-compact"}
              onRefusedPress={refusedPress.reply}
              refusal={refusal}
              refusalShownBy={reasonId.reply}
              type="submit"
            >
              Reply
            </RefusableButton>
          );
          const sent = replySent ? <ReplySent className={textSecondaryOnCanvas} /> : null;
          return (
            <>
              <MentionField
                {...field}
                held={held}
                fieldRef={fieldHandle}
                issueKey={ask.issue_key ?? undefined}
                label="Reply"
                labelClassName={
                  tooltips ? `block text-sm font-medium ${textSecondaryOnCanvas}` : undefined
                }
                labelHidden={inFoot}
                onDrop={(event) => {
                  if (replyHeld()) event.preventDefault();
                  else field.onDrop?.(event);
                }}
                onPaste={(event) => {
                  if (replyHeld()) event.preventDefault();
                  else field.onPaste?.(event);
                }}
                placeholder={inFoot ? "Reply" : undefined}
                start={inFoot ? "line" : field.start}
                sharedDraft={{ askId: ask.id, store: "reply" }}
                writing={dispatchWritingBox("ask-thread-reply", "comment")}
              />
              <AskAnswerNotes {...notes} />
              {reaches === undefined ? (
                <>
                  {reply}
                  {sent}
                </>
              ) : (
                <div
                  className="flex flex-wrap items-center gap-x-2 gap-y-3"
                  data-ask-box-controls=""
                >
                  <AskReaches ask={ask} thread={reaches.thread} />
                  {sent}
                  {reply}
                </div>
              )}
            </>
          );
        }}
      </AskAnswerArea>
      {unsettled !== undefined ? (
        <QueryError message={`${INBOX_NOT_REFRESHED} ${unsettled}.`} />
      ) : null}
      {submit.error === null ? (
        submit.kept === undefined ? null : (
          <KeptWriteNotice
            alert={submit.kept.alert}
            message={keptNote(submit.kept, REPLY_WORDS.what, REPLY_WORDS.made)}
            onDiscard={submit.kept.discard}
            onRetry={retryKept && (() => press("reply", retryKept))}
          />
        )
      ) : (
        <QueryError
          message={replyRefusal(submit)}
          onRetry={
            retryCanHelp(submit.error)
              ? () => {
                  if (!replyHeld()) press("reply", submit.retry);
                }
              : undefined
          }
          retrying={sending}
        />
      )}
    </form>
  );
}

export const AFTER_RULED_THREAD =
  "before:hidden before:border-t before:border-line before:pb-4 [:is([data-ask-thread-ruled],:has(>[data-ask-thread-ruled]))+&]:before:block";

export interface AskThreadProps {
  ask: Ask;
  thread: AskThreadQuery;
  showComposer?: boolean;
  embedded?: boolean;
  uploadOwner?: ArtifactOwner;
  markNewest?: DwellRef;
  currentReplyId?: string;
  owner?: DocumentOwner;
  order: ThreadOrder;
  quote?: { readonly key: MutationKey; readonly ref: QuoteRef };
  unread?: ReadonlySet<string>;
  framed?: boolean;
  saysItsRead?: boolean;
  threadOn?: OpenAskOwner | null;
}

export function AskThread({
  ask,
  thread,
  showComposer = true,
  embedded = false,
  uploadOwner,
  markNewest,
  currentReplyId,
  owner,
  order,
  quote,
  unread,
  saysItsRead = false,
  threadOn,
  framed = false,
}: AskThreadProps): ReactNode {
  const [, setOrder] = useThreadOrder();
  const held = usePaneHoldsFoot() && framed;
  const inFoot = useInHeldFoot();
  const read = usePageRead(askThreadQuery(ask.id).queryKey, thread);
  const replaced = saysItsRead && read.replaced;
  const replies = replaced ? [] : (thread.data?.replies ?? []);
  const [showAllReplies, setShowAllReplies] = useState<boolean>();
  const { composerFirst, folded, shown } = useSteadyThreadLayout(held, ask.id, {
    collapse: true,
    order,
    replies,
    unread,
  });
  const newestReply = replies.at(-1);
  const showAll = showAllReplies ?? folded.some((comment) => comment.id === currentReplyId);

  const replyList =
    shown.length === 0 ? null : (
      <ul className={framed ? "space-y-4" : "space-y-2"}>
        {shown.map((comment) => (
          <AskReply
            askId={ask.id}
            comment={comment}
            current={comment.id === currentReplyId}
            framed={framed}
            key={comment.id}
            markRef={comment === newestReply ? markNewest : undefined}
            owner={owner}
            replies={replies}
            threadOn={threadOn}
            unread={unread?.has(comment.id) === true}
          />
        ))}
      </ul>
    );
  const fold = (
    <EarlierReplies
      count={folded.length}
      framed={framed}
      onToggle={() => setShowAllReplies(!showAll)}
      open={showAll}
    >
      {(id) => (
        <ul className={framed ? "space-y-4" : "space-y-2"} id={id}>
          {folded.map((comment) => (
            <AskReply
              askId={ask.id}
              comment={comment}
              current={comment.id === currentReplyId}
              framed={framed}
              key={comment.id}
              owner={owner}
              replies={replies}
              threadOn={threadOn}
              unread={unread?.has(comment.id) === true}
            />
          ))}
        </ul>
      )}
    </EarlierReplies>
  );
  const unsentReply = useUnsentReply(ask);
  const composer = !showComposer ? null : takesReply(ask) ? (
    <AskReplyComposer
      ask={ask}
      quoteKey={quote?.key}
      reaches={framed ? { thread: thread.data } : undefined}
      uploadOwner={uploadOwner}
    />
  ) : unsentReply === "" ? null : (
    <UnsentReply text={unsentReply} />
  );

  const readLine = (className?: string) =>
    replaced ? (
      <div className={className}>
        <PageError error={read.error} message="Could not load the replies." reads={[read]} />
      </div>
    ) : saysItsRead ? (
      <RefreshFailed className={className} reads={[read]} what="the replies" />
    ) : null;

  if (held) {
    const conversation = (
      <section
        aria-label="Replies"
        data-ask-thread=""
        data-testid={`thread-${ask.id}`}
        ref={quote?.ref}
      >
        {readLine("px-4 pt-3 max-md:px-3")}
        {newestReply === undefined ? null : (
          <FootConversation
            count={replies.length}
            key={ask.id}
            newest={{
              author: newestReply.author,
              body: newestReply.body,
              created_at: newestReply.created_at,
              deleted: postDeletion(newestReply),
              id: newestReply.id,
              tree: newestReply.body_tree,
            }}
            order={order}
            threadId={ask.id}
            unread={unread?.has(newestReply.id) === true}
          >
            {composerFirst ? replyList : fold}
            {composerFirst ? fold : replyList}
          </FootConversation>
        )}
        {inFoot ? composer : null}
      </section>
    );
    return inFoot ? (
      conversation
    ) : (
      <HeldFoot held>
        {conversation}
        <HeldFootBox>{composer}</HeldFootBox>
      </HeldFoot>
    );
  }
  const bare = replies.length === 0 && composer === null;
  const ruled = !((embedded && !framed) || bare);

  return (
    <section
      aria-label="Replies"
      className={ruled ? `mt-4 space-y-3 border-t pt-4 ${borderDefault}` : "space-y-3"}
      data-ask-thread=""
      data-ask-thread-ruled={ruled ? "" : undefined}
      data-testid={`thread-${ask.id}`}
      ref={quote?.ref}
    >
      {framed ? (
        <RepliesHead count={replies.length} onOrderChange={setOrder} order={order} />
      ) : null}
      {readLine()}
      {composerFirst ? composer : fold}
      {replyList}
      {composerFirst ? fold : composer}
    </section>
  );
}
