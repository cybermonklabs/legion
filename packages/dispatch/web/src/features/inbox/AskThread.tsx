import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import type { MutationKey, UseQueryResult } from "@tanstack/react-query";
import { hashKey, useQueryClient } from "@tanstack/react-query";
import {
  type ReactNode,
  type RefObject,
  startTransition,
  useCallback,
  useContext,
  useEffect,
  useRef,
  useState,
} from "react";
import { flushSync } from "react-dom";

import type { ArtifactOwner, WriteMethod } from "../../api/client";
import { holdReadThrough } from "../../api/read-bound";
import type { Ask, AskRead, Comment, CommentWithTrees, OpenAskOwner } from "../../api/types";
import { ARM_ON_PRESS } from "../../components/focus-place";
import { useHeldThroughAnswer } from "../../components/held-press";
import { QueryError } from "../../components/QueryError";
import { RefusableButton } from "../../components/RefusableButton";
import { useTooltips } from "../../components/tooltips";
import { useSending } from "../../hooks/useSending";
import { INBOX_OPEN_LATER_ATTRIBUTE } from "../../lib/timing-contract";
import { textPrimaryOnSurfaceMuted } from "../../theme/classes";
import {
  borderDefault,
  pageInkText,
  pageLineBorder,
  pageQuietText,
  surfaceMutedBg,
  textMutedOnSurfaceMuted,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { appendToDraft, useDraftUpload } from "../artifacts/ArtifactUpload";
import { MentionField, type MentionFieldHandle } from "../conversation/MentionField";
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
import { UnsentText } from "./UnsentText";

/** How many of a thread's shown replies its first draw holds past the top of the drawn order, and
 *  past the reply a link names: more than two tall panes show, so the first screen and the next
 *  are replies, not the place of the ones still to draw. */
const FIRST_DRAWN_REPLIES = 40;
/** How many more each later frame draws, so no frame lays out hundreds of replies at once. */
const LATER_REPLIES_PER_FRAME = 40;
/** The keys that move a view, select or find, beside any key with Control, Meta or Alt held:
 *  each draws every reply before the browser acts on it. A key that only moves the selection to
 *  another row (`j`, `k`) draws nothing more: the thread is about to go. */
const VIEW_KEYS = new Set([
  " ",
  "ArrowDown",
  "ArrowUp",
  "End",
  "Home",
  "PageDown",
  "PageUp",
  "Tab",
]);
/** The scrollers a thread's replies stand in: the Inbox's reading column and a margin sheet. A
 *  thread elsewhere scrolls with the page. */
const THREAD_SCROLLERS = "[data-inbox-pane-scroller], [data-margin-sheet]";

/**
 * The replies of `shown` drawn so far. A thread of hundreds of replies, read whole, draws the
 * first `FIRST_DRAWN_REPLIES` of them (more where a link names a later one), paints its first
 * screen, and draws the rest `LATER_REPLIES_PER_FRAME` a frame after, below every reply already
 * drawn, so nothing the reader sees moves. `later` holds the place of the replies still to draw.
 * Until all are drawn, every one is drawn at once, in the same task and before the browser acts
 * on it, by: a press, a wheel or a touch in the scroller that holds that place, which the
 * listeners take as cancellable so the browser waits for them rather than scrolling first; a key
 * of `VIEW_KEYS`; a scroll that brings that place within two screens; and `finish`. New data of
 * the thread (`dataAt`) is drawn whole at once too, so no update waits on the staging.
 */
function useStagedReplies<Reply extends { readonly id: string }>(
  shown: readonly Reply[],
  current: string | undefined,
  key: string,
  dataAt: number,
  later: RefObject<HTMLElement | null>
): { readonly drawn: readonly Reply[]; readonly finish: () => void } {
  const target = shown.findIndex((reply) => reply.id === current);
  const first = target < 0 ? FIRST_DRAWN_REPLIES : target + 1 + FIRST_DRAWN_REPLIES;
  // `at` is when the answer the staging draws came, null until the thread holds a reply.
  const [stage, setStage] = useState<{
    readonly key: string;
    readonly at: number | null;
    readonly count: number;
  }>({ at: null, count: first, key });
  if (stage.key !== key) setStage({ at: null, count: first, key });
  // The staging is of the answer the thread first draws: a later answer is drawn whole.
  if (stage.key === key && stage.at === null && shown.length > 0) {
    setStage({ ...stage, at: dataAt });
  }
  const count =
    stage.key === key && stage.at !== null && stage.at !== dataAt
      ? Number.POSITIVE_INFINITY
      : Math.max(stage.count, first);
  const staged = count < shown.length;
  const drawAll = useCallback(() => {
    flushSync(() => setStage((prior) => ({ ...prior, count: Number.POSITIVE_INFINITY })));
  }, []);
  useEffect(() => {
    if (!staged) return;
    const scroller: HTMLElement | Window =
      later.current?.closest<HTMLElement>(THREAD_SCROLLERS) ?? window;
    const pressed = () => drawAll();
    const keyed = (event: KeyboardEvent) => {
      if (VIEW_KEYS.has(event.key) || event.ctrlKey || event.metaKey || event.altKey) drawAll();
    };
    const scrolled = () => {
      const place = later.current?.getBoundingClientRect();
      if (place !== undefined && place.top < 2 * window.innerHeight) drawAll();
    };
    const taking = { capture: true, passive: false } as const;
    for (const type of ["pointerdown", "touchstart", "wheel"] as const) {
      scroller.addEventListener(type, pressed, taking);
    }
    window.addEventListener("keydown", keyed, taking);
    scroller.addEventListener("scroll", scrolled, { passive: true });
    const frame = requestAnimationFrame(() =>
      startTransition(() =>
        setStage((prior) =>
          prior.key === key ? { ...prior, count: prior.count + LATER_REPLIES_PER_FRAME } : prior
        )
      )
    );
    return () => {
      for (const type of ["pointerdown", "touchstart", "wheel"] as const) {
        scroller.removeEventListener(type, pressed, taking);
      }
      window.removeEventListener("keydown", keyed, taking);
      scroller.removeEventListener("scroll", scrolled);
      cancelAnimationFrame(frame);
    };
  }, [count, drawAll, key, later, staged]);
  return { drawn: staged ? shown.slice(0, count) : shown, finish: drawAll };
}

function AskReply({
  comment,
  current = false,
  markRef,
  owner,
  threadOn,
}: {
  comment: CommentWithTrees;
  current?: boolean;
  markRef?: DwellRef;
  /** The project document that owns a reply with no issue, so the reply can name its own
   *  `dispatch://` reference (`itemRoute`). */
  owner?: DocumentOwner;
  threadOn?: OpenAskOwner | null;
}): ReactNode {
  const reference = itemRoute("comment", comment, owner);
  return (
    // A thread can hold hundreds of replies: the browser lays out and paints only those near the
    // screen, each at the height it last drew (`contain-intrinsic-size: auto`).
    <li
      aria-current={current ? "true" : undefined}
      className={`rounded-lg p-2 text-sm [contain-intrinsic-size:auto_4rem] [content-visibility:auto] ${surfaceMutedBg}`}
      data-inbox-ask-reply={comment.id}
      data-reply=""
      ref={markRef}
    >
      <div className={textPrimaryOnSurfaceMuted}>
        <PostBody
          deleted={postDeletion(comment)}
          markdown={comment.body}
          source={textSourceOf("comment", comment.id, comment.issue_key)}
          surface="ask-thread-reply"
          tree={comment.body_tree}
          wholeText
        />
      </div>
      <p
        className={`mt-1 flex flex-wrap items-center gap-x-1.5 text-xs ${textMutedOnSurfaceMuted}`}
      >
        {/* The byline is one run of text, spaced and wrapped as text rather than as the row's flex
            items, as `ThreadBody.tsx`'s turn heads draw it. */}
        <span>
          <AgentName actor={comment.author} inline />
          <ThreadOn owner={threadOn} /> · <Timestamp at={comment.created_at} />
          <EditedMark at={comment.edited_at} deleted={postDeletion(comment)} />
        </span>
        {/* A reply is a node like any other, so it carries the one copy control for its own
            reference (`dispatch://<KEY>/comment/<id>`), as a margin thread's comments do. */}
        {reference === undefined ? null : <CopyRefButton route={reference} />}
      </p>
    </li>
  );
}

/** One press of a reply: the ask it is of (`AskPress`), the text it posts, and its question as
 *  the label names it (`questionWords`). The text is frozen with the press, a mention the reader
 *  picked in it included. */
interface ReplyPress extends AskPress {
  readonly inboxSend: boolean;
  readonly questionWords: string;
  readonly text: string;
}

/** The draft a file pasted or dropped into a reply joins: the ask's (`reply-drafts.ts`), with
 *  whether the ask took a reply as a settled ask at the paste, which the text it adds records
 *  (`writtenSettled`). */
interface ReplyUploadDraft {
  readonly askId: string;
  readonly settled: boolean;
}

/** AskCard owns the `["ask-thread", ask.id]` query, initializing it from an Inbox row when
 *  available; every card renders the shared thread without a duplicate read. */
export type AskThreadQuery = UseQueryResult<AskRead, Error>;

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
 * Only a draft the reader last wrote while the ask was settled is one (`writtenSettled`). A draft
 * written while the ask was open was written in a host that replies while the ask is open
 * (`repliesWhileOpen`): it is a reply in progress, which that host's box holds and sends, not a
 * send that failed, so this is `""` for it, and any composer picks it up once the ask settles.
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
 * The reply box under an ask that is no longer open (`takesReply`), and under an open one whose
 * host replies while it is open (`AskThread`'s `repliesWhileOpen`), which is the same answer
 * area as the open card's (`AskAnswerArea.tsx`): the Conversation tab's field and `@` picker,
 * with Reply as the one button it sends by. It posts to the ask's issue, or to its document for
 * a project-document ask, then invalidates the shared thread so the reply shows first. A picked
 * session's reference is in the comment body, which the server reads for delivery. The draft
 * belongs to the ask (`reply-drafts.ts`). Each edit records whether the ask was settled when
 * the reader wrote it. A thread with no composer shows an unsent reply only if the reader
 * typed it under a settled ask (`useUnsentReply`). Its send is the ask's too: while any
 * composer's reply to this ask is out, every composer for it, including one mounted since, holds
 * the draft. A file pasted or dropped into the field uploads to `uploadOwner` and its text joins
 * the draft.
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
  quoteKey,
  takeQuoteFocus,
  uploadOwner,
}: {
  ask: Ask;
  /** The name a Quote reply on the ask's record or its replies hands this box its words under
   *  (`quoteInto` in `threads/quote-reply.ts`): the card's own, so the box beside the words takes
   *  them where the page draws the ask twice. */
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
  const settled = takesReply(ask);
  const [draft, setDraft] = useReplyDraft(ask.id, settled);
  // The uploads behind the reply, held by the composer rather than by the box it writes in, as
  // the ask card holds its answer's (`AskCard.tsx`): the send is this composer's, so what holds
  // the send is too. A file's text joins the draft of the ask it was pasted or dropped under,
  // which its press carries (`useDraftUpload`): a host may draw this composer for another ask
  // before it lands.
  const upload = useDraftUpload(
    (text: string, { askId, settled: pastedSettled }: ReplyUploadDraft) =>
      setReplyDraft(askId, (current) => ({
        text: appendToDraft(current.text, text),
        writtenSettled: pastedSettled,
      }))
  );
  const uploading = upload.pending > 0;
  const question = useQuestionLabel(ask);
  // Keyed by the ask, so the form's own send outlives the composer that started it and any
  // composer for the ask sees it in flight.
  const mutationKey = ["ask-reply", ask.id];
  const ownSending = useSending(mutationKey).sending;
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

  return (
    <form
      {...(inInbox ? ARM_ON_PRESS : undefined)}
      className="flex flex-col gap-2"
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
        actions={({ reasonId, refusedPress }) => (
          <RefusableButton
            busy={writing ? "Replying…" : uploading ? "Reply" : undefined}
            className="self-start"
            held={held}
            look="secondary-compact"
            onRefusedPress={refusedPress.reply}
            refusal={refusal}
            refusalShownBy={reasonId.reply}
            type="submit"
          >
            Reply
          </RefusableButton>
        )}
        draft={draft.text}
        field={(props) => (
          <MentionField
            {...props}
            held={held}
            fieldRef={fieldHandle}
            issueKey={ask.issue_key ?? undefined}
            label="Reply"
            labelClassName={
              tooltips ? `block text-sm font-medium ${textSecondaryOnCanvas}` : undefined
            }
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
      {submit.error === null ? (
        submit.kept === undefined ? null : (
          <KeptWriteNotice
            alert={submit.kept.alert}
            message={keptNote(submit.kept, REPLY_WORDS.what, REPLY_WORDS.made)}
            onDiscard={submit.kept.discard}
            onRetry={submit.kept.retry}
          />
        )
      ) : (
        <QueryError message={replyRefusal(submit)} onRetry={submit.retry} retrying={sending} />
      )}
    </form>
  );
}

export interface AskThreadProps {
  ask: Ask;
  /** The read of the ask's thread its host holds (`useAskThreadRead`); this component never
   *  requests thread data itself. */
  thread: AskThreadQuery;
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
  /** The project document that owns an ask with no issue, so each reply can name its own
   *  `dispatch://` reference (`AskReply`, `itemRoute`). */
  owner?: DocumentOwner;
  /** The order the thread reads in: the reader's own choice, which the card holds
   *  (`threads/thread-order.ts`). */
  order: ThreadOrder;
  /** An ask's thread as a text of Quote reply (`AskCard`): `ref` records the thread's replies as
   *  words a reader may quote, and `key` names the reply box an answered or resolved ask's quote
   *  goes to. */
  quote?: { readonly key: MutationKey; readonly ref: QuoteRef };
  /** The ids of the replies the reader has not read (`unreadWrites` in
   *  `threads/thread-layout.ts`): an unread reply is never folded away. */
  unread?: ReadonlySet<string>;
  /** Whether the reply composer stands under an open ask too, where the host answers the ask with
   *  controls of its own and draws no answer area to ask back in: a reply is then the one way
   *  into the thread (the Inbox reading pane's approval request, `ApprovalExchange`). A reply
   *  typed here while the ask is open is one the reader is still writing, which no other thread
   *  for the ask reads as unsent (`useUnsentReply`). */
  repliesWhileOpen?: boolean;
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
 * composer for answering or asking back, and draws a reply the reader typed while it was settled
 * and had not sent before it opened again read-only in the composer's place (`useUnsentReply`) -
 * unless its host answers it elsewhere and draws no such composer (`repliesWhileOpen`), which
 * keeps the reply composer here. A reply typed in that host while the ask is open is drawn by no
 * other thread for the ask until the ask settles, when its composer picks it up.
 */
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
  repliesWhileOpen = false,
  threadOn,
}: AskThreadProps): ReactNode {
  const replies = thread.data?.replies ?? [];
  const [showAllReplies, setShowAllReplies] = useState<boolean>();
  const { composerFirst, folded, shown } = threadLayout({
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
  const later = useRef<HTMLDivElement>(null);
  const { drawn, finish } = useStagedReplies(
    shown,
    currentReplyId,
    ask.id,
    thread.dataUpdatedAt,
    later
  );

  const replyList =
    shown.length === 0 ? null : (
      <>
        <ul className="space-y-2">
          {drawn.map((comment) => (
            <AskReply
              comment={comment}
              current={comment.id === currentReplyId}
              key={comment.id}
              markRef={comment === newestReply ? markNewest : undefined}
              owner={owner}
              threadOn={threadOn}
            />
          ))}
        </ul>
        {drawn.length === shown.length ? null : (
          <div
            {...{ [INBOX_OPEN_LATER_ATTRIBUTE]: "" }}
            ref={later}
            style={{ height: `${(shown.length - drawn.length) * 4}rem` }}
          />
        )}
      </>
    );
  // The fold and what it holds are one block, drawn furthest from the newest message: under the
  // question in Oldest first, at the foot of the thread in Newest first.
  const fold = (
    <EarlierReplies
      count={folded.length}
      onToggle={() => {
        finish();
        setShowAllReplies(!showAll);
      }}
      open={showAll}
      replies={(id) => (
        <ul className="space-y-2" id={id}>
          {folded.map((comment) => (
            <AskReply
              comment={comment}
              current={comment.id === currentReplyId}
              key={comment.id}
              owner={owner}
              threadOn={threadOn}
            />
          ))}
        </ul>
      )}
    />
  );
  const unsentReply = useUnsentReply(ask);
  const composer = !showComposer ? null : repliesWhileOpen || takesReply(ask) ? (
    <AskReplyComposer ask={ask} quoteKey={quote?.key} uploadOwner={uploadOwner} />
  ) : unsentReply === "" ? null : (
    <UnsentReply text={unsentReply} />
  );

  return (
    <section
      aria-label="Replies"
      className={embedded ? "space-y-3" : `mt-4 space-y-3 border-t pt-4 ${borderDefault}`}
      // The handle the browser rows find the ask's thread by (`e2e/ask-card-quote.e2e.ts`).
      data-ask-thread=""
      data-testid={`thread-${ask.id}`}
      ref={quote?.ref}
    >
      {/* Three slots, so a change of order moves the ends and leaves the replies where they
          are: the box the reader writes in sits next to the newest message, the fold over the
          earlier replies furthest from it. */}
      {composerFirst ? composer : fold}
      {replyList}
      {composerFirst ? fold : composer}
    </section>
  );
}
