import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { type MutationKey, useQuery } from "@tanstack/react-query";
import { type ReactNode, useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";

import type { WriteBounds } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import type { AskOptionWithTrees, AskRewriteAnswer } from "../../api/types";
import { dsControlBox, dsGhostControlStart } from "../../components/design-controls";
import { ARM_ON_PRESS, firstFocusableIn, landWhole } from "../../components/focus-place";
import { QueryError } from "../../components/QueryError";
import { RefusableButton, refusableLook } from "../../components/RefusableButton";
import { Dot, KindBullet } from "../../components/RowMarks";
import { useTooltips } from "../../components/tooltips";
import { TIMING_ACTION } from "../../lib/timing-contract";
import { usePressCapture } from "../../lib/usePressCapture";
import {
  cardHoverBorder,
  growingField,
  inlineWarningText,
  pageKindBullet,
  pageKindTag,
  pageStateText,
  textPrimaryOnSurface,
} from "../../theme/classes";
import {
  borderDefault,
  linkHoverText,
  linkText,
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import type { AgentNames } from "../conversation/CachedAuthor";
import { MentionField, type MentionFieldHandle } from "../conversation/MentionField";
import { type AskAnswerActions, AskAnswerArea } from "../inbox/AskAnswerArea";
import { askDocumentProject, askUploadOwner, UnsentBox } from "../inbox/AskThread";
import { clarificationFailure } from "../inbox/answer-failure";
import type { OwnedAsk } from "../inbox/ask-name";
import { originalOption } from "../inbox/ask-rewrite";
import { askTurnHolder } from "../inbox/ask-turn";
import { useBlockQuestion } from "../inbox/block-question";
import { RewriteBadge, RewriteBadgeSizes } from "../inbox/RewriteBadge";
import { handOffFocus, useAnswerFormFocus } from "../inbox/useAnswerFormFocus";
import type { AskAnswerForm } from "../inbox/useAskAnswerForm";
import { AgentName } from "../refs/AgentName";
import { REF_PICKER_ASK_ANSWER_WORDS } from "../refs/ref-picker";
import { relativeTimeLabel } from "../refs/relative-time";
import type { DocumentOwner } from "../refs/routes";
import { Timestamp, useRelativeTimeTick } from "../refs/Timestamp";
import { textSourceOf } from "../refs/text-references";
import type { DwellRef } from "../shell/useDwell";
import type { QuoteRef } from "../threads/quote-reply";
import { KeptWriteNotice } from "../writes/KeptWriteNotice";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { LateStatus } from "../writes/LateStatus";
import { keptNote } from "../writes/useKeyedWrite";
import { AskAnchorHeader } from "./AskAnchorLink";
import { AskApprovalLink } from "./AskApprovalLink";
import { AskAsker } from "./AskAsker";
import { AskBlockLink } from "./AskBlockLink";
import { AskCompletionCard, type AskFrame, OrphanedAnchorNotice } from "./AskCompletionCard";
import { AskChoiceRow } from "./AskOptionRow";
import { AskTurnLine } from "./AskTurnLine";
import { AskAgent, AskAvatar } from "./ask-agent";
import {
  ASK_APPROVAL_WORDS,
  ASK_CARD_WORDS,
  ASK_FORM_WORDS,
  ASK_LINE_WORDS,
  ASK_SHARED_WORDS,
} from "./ask-body-words";
import { type AskPalette, type AskTextRenderer, ownPart, type TextMarks } from "./ask-text";
import { useCardLineFit } from "./card-line-fit";
import { EarlierApproval } from "./EarlierApproval";
import { useAnswerQuote } from "./useAnswerQuote";
import { useAskCardMenu } from "./useAskCardMenu";
import { useAskCardScope } from "./useAskCardScope";
import { useAskRewrite } from "./useAskRewrite";

/**
 * Each colour the body's own elements draw inside `NoTooltips`, the new issue page's, by the
 * role `main`'s colour has: the question is the ink, what a reader acts on the muted grey, what
 * qualifies it the quiet grey, a link the ink, and a question that changed under the reader the
 * page's warning, its waiting orange. Sends use the card's shared control look; the options,
 * anchor, Decline dialog and settled record use the palette the host hands them.
 * (`AskBodyProps.palette`), the unsent answer's box (`UnsentBox`) in its own, and the card's
 * frame is the card's own (`inbox/AskCard.tsx`).
 *
 * They stand in this table, not beside `main`'s classes, because `theme/text-on-background.test.ts`
 * pairs each text class with the nearest enclosing ground of the same file across both branches
 * of a ternary: a page colour written beside `main`'s would pair `main`'s words with the page's
 * paper and the page's words with `main`'s card. Each pair here is one `theme/classes.ts`
 * registers for the page.
 */
const ON_PAGE = {
  action: `${pageLineBorder} ${pageMutedText}`,
  ink: pageInkText,
  link: pageInkText,
  quiet: pageQuietText,
  warning: pageStateText.waiting,
} as const;

/** The names the body's sends know their refusals by, which the answer area is typed over: a
 *  misspelling is then a type error rather than a button whose on-screen reason goes missing
 *  (`inbox/AskAnswerArea.tsx`). */
type AnswerRefusalName = "answer" | "anyway" | "askBack";

/** Whether the form's answer box takes a Quote reply: an open question's, and
 *  an answered one's while the reader changes the answer, while neither its answer nor its
 *  question back is out (`answerOut`, `questionBackOut`). A decision block's, like every other
 *  text inside a document, takes none. The body's own question and options quote into it, and so
 *  do the replies of the thread its caller hands it (`AskBodyProps.quote`, `AskBodyProps.thread`).
 */
export function answerTakesQuote(form: AskAnswerForm, frame: AskFrame): boolean {
  return (
    form.completed === null &&
    form.displayedAsk.state !== "resolved" &&
    frame !== "block" &&
    !form.answerOut &&
    !form.questionBackOut
  );
}

/** The card alone shortens its age below 32rem; Timestamp's global API stays unchanged. */
function BylineTime({ at, marks }: { at: string; marks?: TextMarks }): ReactNode {
  const tooltips = useTooltips();
  useRelativeTimeTick();
  const date = new Date(at);
  const now = Date.now();
  const long = relativeTimeLabel(date, now) ?? at;
  return (
    <time dateTime={at} title={tooltips ? date.toLocaleString() : undefined} {...marks?.authorText}>
      {tooltips ? (
        <>
          <span className="@max-[32rem]/ask-body:hidden" data-time-form="long">
            {long}
          </span>
          <span className="@min-[32rem]/ask-body:hidden" data-time-form="short">
            {relativeTimeLabel(date, now, "short") ?? at}
          </span>
        </>
      ) : (
        <span data-time-form="long">{long}</span>
      )}
    </time>
  );
}

const BYLINE_BADGE_BOX = "ml-1 flex h-(--byline-box) shrink-0 items-center";

export interface AskBodyProps {
  /** How the body names agents (`ask-agent.tsx`): `live` on today's surfaces and in the Inbox. */
  agentNames: AgentNames;
  /** The document whose earlier version an orphaned anchor's "View original text" opens. */
  artifactSlug?: string;
  /** The ask as the caller holds it. An Inbox row's carries its document and its issue's
   *  assignee, which no read of the ask does; what the body draws is the form's fresher
   *  `displayedAsk`. */
  ask: OwnedAsk;
  /** Inside a decision block (`frame` `block`), the element the byline stands in: the block draws
   *  it in its own header, above the question its editor holds between that header and this
   *  body (`doc/AskBlockCard.tsx`), since the first line holds the asker and the time above the
   *  question (root R42; c-fixes row 13). `null` while the block has not drawn that element yet,
   *  when the body draws no byline. Left out, the byline is the body's own first line. */
  bylineIn?: HTMLElement | null;
  /** Whether an approval ask's label also links its document and version
   *  (`AskCardProps.documentLink`). */
  documentLink: boolean;
  /** The ask's form, `useAskAnswerForm`'s answer: every state the body draws is its own. */
  form: AskAnswerForm;
  /** `block`: the body sits inside its decision block, which draws the question and the kind
   *  (`AskCardProps.frame`). */
  frame: AskFrame;
  /** The caller's thread read mark, placed on an answered record when its answer is the newest
   *  write the caller shows (`AskCompletionCard`). */
  markRecord?: DwellRef;
  /** The two marks of a host that divides its own words from an author's (`TextMarks`): with
   *  them each element of the open body that holds the body's own words - a label, a line, a
   *  control, the dot between two parts of a line - wears the mark of those words, which are the
   *  issue page's declared ones (`ask-body-words.ts`), and each value inside one - who asked,
   *  who it waits on, the document, a version, a date - the mark of a value, as the caller's
   *  renderer marks the ask's own texts. The mark stands on each such element and never on a
   *  box that holds several: a reader of the page takes each marked element's words whole, with
   *  its values taken out, and two controls in one marked box read as one word ("Answer" and
   *  "Ask back" as "answerask"). The shared answer box and a refusal under it are the box's and
   *  the server's words, so the form that holds them wears the mark of a value, and the options'
   *  name and each action in it the body's again. Dashboard hands them;
   *  no other host does, so every other surface draws the elements it always drew, with no mark. */
  marks?: TextMarks;
  /** Called once the server has recorded the reader's decline (`DeclineControl`). */
  onAnswered?: (id: string) => void;
  /** The project document that owns an ask whose read lacks `document`
   *  (`AskCardProps.owner`), where a file pasted into the answer goes. */
  owner?: DocumentOwner;
  /** The palette the body's children and its settled record draw in (`AskPalette`): the
   *  options, the earlier approval, the anchor's link and quote, Decline to answer and its
   *  dialog, and the record. The body's own elements take the page's colours inside
   *  `NoTooltips` whatever the host hands (`ON_PAGE`), so today's Dashboard, which is drawn
   *  there, keeps `main`'s children while the new page's Dashboard and Threads' opened record
   *  (`issue-page/threads/ThreadRecord.tsx`) hand `page` and draw
   *  every element of the body in the page's colours (dispatch://INFRA-3940 R13). The other
   *  hosts hand none, so every other surface draws the elements it always drew. */
  palette?: AskPalette;
  /** Where the caller's texts quote to (`threads/quote-reply.ts`): `answer` names the body's
   *  answer box, which takes a quote handed
   *  under that name (`quoteInto`) - of a reply in the open ask's thread the caller hands the body
   *  (`thread`) - as it takes one of its own question and options; `record` is the settled record
   *  as a text of Quote reply, which the caller says a quote of goes into its thread's reply box.
   *  Without it the question and options still quote into the answer box, and the record quotes
   *  nowhere. */
  quote?: { readonly answer: MutationKey; readonly record: QuoteRef };
  /** The caller's renderer of every text of the ask the body draws (R17, `AskText`): the
   *  question, the options' labels and descriptions, and in the record the answer, the earlier
   *  answers, the reason a question was closed and the question's earlier wordings. */
  renderText: AskTextRenderer;
  /** The approval's state, drawn under the question and over the approval it follows
   *  (`inbox/AskCard.tsx`'s `approvalState`; the design's Part 2, 9.6 row 2). */
  approvalState?: ReactNode;
  /** Whether a document of an approval request still waits on the reader's review. The card
   *  answers the request with its own Approve and request for changes only while one does:
   *  once none waits, the state beside the question carries those controls
   *  (`inbox/ApprovalRequestReview.tsx`'s `ApprovalState`), and two pairs of the same controls
   *  would stand on the one card. A host that says nothing leaves the card answering, since
   *  nothing else on its surface does. */
  approvalAwaits?: boolean;
  /** The document the card holds inside it, which the body draws between the question's
   *  options and the thread: an approval's panel, and a block ask's document opened at its
   *  block (`inbox/AskCard.tsx`'s `documentPanel`; the design's Part 2, 9.6 row 3). */
  documentPanel?: ReactNode;
  /** The test id the host puts on the question's own words: the Inbox's reading column marks an
   *  approval request's question `pane-approval-question`, the landmark its rows and `main`'s
   *  read the request by. No other host marks one. */
  questionTestId?: string;
  /** Done's record of the reader's answers and replies on the ask (`inbox/DoneRecord.tsx`; the
   *  panels design, 6.5), which the body draws between the question and the thread in every
   *  state, where a held document stands. With it the body draws neither its own Change answer
   *  nor its earlier answers' fold: the record holds both, so no control stands twice. */
  record?: ReactNode;
  /** The card's thread, drawn under the question and its options. The body hands it the answer
   *  box and its controls as one group: before the replies in Newest first, after them in
   *  Oldest first. Without it the box and controls stay in the body's own flow. */
  threadWithBox?: (box: ReactNode, controls: ReactNode) => ReactNode;
  /** What the answer reaches, which stands at the left of the box's one line of controls
   *  (`answerControls`; CR-8): the card's "Reaches N" (`inbox/AskRecipients.tsx`), which only
   *  the card knows, since the sessions it names are the thread read's. Without it the line
   *  holds the way out and what sends the box alone, as every surface that lists no recipients
   *  draws it. */
  recipients?: ReactNode;
  /** The ask card draws the body (`inbox/AskCard.tsx`): its head names the kind, the urgency
   *  and a settled ask's state, so the first line is the card's byline - the asker's avatar,
   *  their name, then "asked ‹age›" - the question's options stand under the question and
   *  above the thread, the words start at the card's content edge with no bullet beside them,
   *  and whose turn it is stands over the thread, naming the person it is asked of once, as the
   *  control that hands it on (the design's Part 2, 9.2 rows 4 and 9; c-fixes rows 12 and 14;
   *  CR-4). A session with no title is named "An agent" there, its whole id the name's tooltip. */
  framed?: boolean;
  /** Rewrite's write, shared by the card's menu and its key. */
  rewrite: (id: string, bounds: WriteBounds) => Promise<AskRewriteAnswer>;
  /** The kind and urgency words where no frame head names them. */
  kindWords: boolean;
}

/** The first control the focus can reach among those a form owns, wherever they stand: inside
 *  its element, and outside it naming it (`form="…"`), as the ask card's options and the
 *  controls that send its box do. Those stand inside the body's own root (`data-ask-answering`),
 *  the sends portalled into its line of controls among them, so only that root is searched.
 *  Each list is in tree order, so the earlier of their first controls is the form's own first
 *  one - the option a change opens on, as it was when the options stood inside the form. */
function firstControlOf(form: HTMLFormElement): HTMLElement | undefined {
  const inside = firstFocusableIn(form, () => true);
  const named =
    form.id === ""
      ? undefined
      : firstFocusableIn(
          form.closest<HTMLElement>("[data-ask-answering]") ?? form.ownerDocument.body,
          (control) => control.getAttribute("form") === form.id
        );
  if (inside === undefined || named === undefined) return inside ?? named;
  return (named.compareDocumentPosition(inside) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0
    ? named
    : inside;
}

/**
 * The ask body (dispatch://INFRA-5702/spec#b-r-ask-body): an ask's question, options and answer
 * parts, which every surface draws an ask with, and the settled record in their place once the
 * ask is settled. Its root carries `data-ask-body`; a record carries it inside the element its
 * test id names (`AskCompletionCard`). The root that draws the ask to answer carries
 * `data-ask-answering` too, and a record's root does not: a page's single keys stay off an
 * ask's answering controls where no card stands around them, and keep working on a record's
 * (`inbox/ask-card.ts`).
 *
 * The reviewed card draws its question and options above its thread, with the answer box next
 * to the newest reply and its controls below the thread. Rewrite, Define and Quote reply act on
 * those same texts and that same box; moving them never changes which ask a press belongs to.
 * The split button's action is Ask back on an ask that offers options while none is picked,
 * else Answer, and the line's own Ask back stands beside it only while the action answers. Its
 * menu offers Ask back where the action answers, Rewrite, Hand this question to…, Decline to
 * answer and Define selected words, which the card's keys press too (`inbox/ask-card-keys.ts`,
 * `ask-body/useAskCardMenu.tsx`).
 *
 * It sends no request of its own until the reader presses or reaches for a control (Rewrite,
 * Define, Show diff, Hand this question to…, the asker's popover), but the read of a decision
 * block's question where the body draws it outside its block (`useBlockQuestion`): it draws from
 * the ask its caller hands it and the form (`useAskAnswerForm`). The caller draws what its
 * surface alone draws - the card's frame and notch, the edit history and the references - above
 * the body or below it, never between its parts. The one thing of the caller's the body draws
 * among its own parts is the thread of an ask that takes an answer (`threadWithBox`): the
 * question is that thread's root, and the answer box stands beside its newest reply.
 */
export function AskBody({
  agentNames,
  approvalAwaits = true,
  approvalState,
  artifactSlug,
  ask,
  bylineIn,
  documentLink,
  documentPanel,
  form,
  framed = false,
  frame,
  kindWords,
  markRecord,
  marks,
  onAnswered,
  owner,
  palette = "main",
  questionTestId,
  recipients,
  record,
  quote,
  renderText,
  threadWithBox,
  rewrite,
}: AskBodyProps): ReactNode {
  // Every state the body draws is the form's, which lives as long as the form does: the card
  // draws one body for the form and another for its record, and each draws what the one before it
  // left. The body holds nothing of its own but its handles on the elements it draws.
  const {
    answerFailure,
    answerFieldId,
    answerOut,
    answerPlaceholder,
    answerRefusal,
    answers,
    answerText,
    answerWith,
    askChanged,
    askedBack,
    canChangeAnswer,
    cancelChanging,
    changing,
    choiceShown,
    clarification,
    clarificationRefusal,
    clearSelection,
    closedByReader,
    completed,
    discardClarification,
    displayedAsk,
    edits,
    formRefusal,
    inInbox,
    isApproval,
    mutation,
    onFormAttached,
    otherSelected,
    questionBackOut,
    questionLabel,
    reasonFieldShownBefore,
    reasonRequired,
    requiresReason,
    refusedWhileOut,
    refusing,
    selectRealOption,
    selected,
    sendAnswer,
    sendClarification,
    setAnswerText,
    setQuestionChoice,
    startChanging,
    submit,
    takeChangeFocus,
    takeChoiceFocus,
    takeFormRefusalFocus,
    toggleOther,
    submitGuard,
    threadQuery,
    unsentAnswer,
    upload,
  } = form;
  const inBlock = frame === "block";
  // Where a `#id` in the ask's own text resolves: the document the server scopes this ask to -
  // the one its block is on, the one it is anchored to, else its issue's spec (`refs.ScopeOf`).
  const source = textSourceOf("ask", displayedAsk.id, displayedAsk.issue_key);
  // The document the ask was asked on: the Inbox row's `document`, else the caller's `owner`.
  const askOwner = ask.document ?? owner;
  const uploadOwner = askUploadOwner(displayedAsk, askOwner);
  const uploading = upload.pending > 0;
  const answerFieldRef = useRef<MentionFieldHandle | null>(null);
  // The form the options and portalled sends belong to where the card draws them outside its
  // element, so Enter in an option and timing capture both resolve to this ask's form alone.
  const answerFormId = `${answerFieldId}-form`;
  const answerPress = usePressCapture(true, answerFormId);
  // `b` has no button to describe why Ask back refuses what the box holds, so it says it under the
  // box through the area's own refusal press, which the area hands this body each render.
  const askBackRefusedRef = useRef<(() => void) | undefined>(undefined);
  // Picking Request changes moves the person straight to the field the server insists on. The
  // form keeps whether the field stood for a reason at the last commit
  // (`reasonFieldShownBefore`), so the field takes the focus as it comes to, and a body drawn
  // again for the form - after its record - moves none. Only the person's own pick moves the
  // focus, so the intent is recorded as the option is picked: a refusal of the form also picks
  // Request changes, in each card of the ask, and leaves the focus where the person pressed
  // (`useAnswerFormFocus`).
  const focusReasonOnShow = useRef(false);
  useEffect(() => {
    if (reasonRequired === reasonFieldShownBefore.current) return;
    reasonFieldShownBefore.current = reasonRequired;
    if (reasonRequired && focusReasonOnShow.current) {
      answerFieldRef.current?.textarea()?.focus();
    }
    focusReasonOnShow.current = false;
  }, [reasonRequired, reasonFieldShownBefore]);
  // Where the focus goes as the form changes under it: off a vanishing form or a control that
  // disables itself under the reader's focus, and back to the pressed control after a refusal of
  // the form (`useAnswerFormFocus`). A close of the reader's own keeps its landing
  // (`closedByReader`); the module doc of `components/focus-place.ts` states the rule.
  const [formRef, trackForm] = useAnswerFormFocus({
    closedByReader,
    formRefusal,
    onFormAttached,
    pending: refusing,
    reasonRequired,
    takeFormRefusalFocus,
  });
  // The change form takes the press's focus once, after its controls enter the page: its first
  // control wherever it stands, which in the card is the option the answer was recorded on,
  // since the card draws its options outside the form's element (`firstControlOf`). Show it
  // whole through the page's recorded scroll (`landWhole`), not the engine's focus scroll.
  useLayoutEffect(() => {
    const node = formRef.current;
    if (changing && node !== null && takeChangeFocus()) {
      const first = firstControlOf(node);
      if (first !== undefined) landWhole(first);
    }
  }, [changing, formRef, takeChangeFocus]);
  const tooltips = useTooltips();
  // Ask back instead takes the focus as it is drawn, once, for the reader's own submit that
  // offered the choice (`takeChoiceFocus`): the choice the form keeps, drawn again later - the ask
  // closed and reopened elsewhere, whether or not the reader acted meanwhile - takes none. React
  // attaches this ref twice to the same button under StrictMode, the same draw, which takes no
  // second landing (`focusedChoice`). Its callback is stable across renders, as the form's
  // callback ref (`useAnswerFormFocus`) is, so a re-render cannot take the focus back from Answer
  // with it anyway while its answer is out, or from another card of the same ask whose box edits
  // the shared draft. The choice leaves the page, and the button with it, once the form stops
  // refusing after the clarification lands; a focus the button still holds then goes where the
  // form's own hand-off puts it (`handOffFocus`), with the landing of the reader's own act where
  // their question back took the button away (`askedBack`); the module doc of
  // `components/focus-place.ts` states the rule.
  const focusedChoice = useRef<HTMLButtonElement | null>(null);
  const focusAskBackInstead = useCallback(
    (button: HTMLButtonElement | null) => {
      if (button === null) return undefined;
      if (focusedChoice.current === button || takeChoiceFocus()) {
        focusedChoice.current = button;
        button.focus();
      }
      return () => {
        const form = formRef.current;
        if (form !== null && document.activeElement === button) {
          handOffFocus(form, askedBack.current);
        }
      };
    },
    [askedBack, formRef, takeChoiceFocus]
  );
  // The sends occupy the right end of the box's controls line (`answerControls`). The card
  // moves that line with the box. The answer area owns each send's refusal and draws the sends
  // into this element, outside their form but still associated with it.
  const [sendsInto, setSendsInto] = useState<HTMLDivElement | null>(null);
  const urgencyText =
    kindWords && (displayedAsk.urgency === "blocking" || displayedAsk.urgency === "high")
      ? ASK_SHARED_WORDS.urgency[displayedAsk.urgency]
      : undefined;
  const turnHolder = askTurnHolder(displayedAsk, (threadQuery.data?.replies ?? []).at(-1));
  const viewer = useQuery(whoAmIQuery()).data?.login;
  const [root, setRoot] = useState<HTMLDivElement | null>(null);
  const [askerOpen, setAskerOpen] = useState(false);
  const rewriting = useAskRewrite({
    ask: displayedAsk,
    inBlock,
    isApproval,
    questionLabel,
    rewrite,
    root,
  });
  const { original } = rewriting;
  const blockQuestion = useBlockQuestion(inBlock ? {} : displayedAsk);
  const menu = useAskCardMenu({
    // The card answers an approval request with its own Approve, Request changes and Reply
    // (`approvalActions`): its box is the note Approve sends, and no action of it asks back.
    approvalControls: framed && isApproval,
    askBackRefused: () => askBackRefusedRef.current?.(),
    assignee: ask.issue?.assignee ?? null,
    form,
    formRef,
    marks,
    onDeclined: onAnswered,
    palette,
    rewriting,
    root,
    uploading,
  });
  // Whether the action sends what the box holds as a question back, which names the box and
  // routes its submit (`useAskCardMenu`'s `asksBack`).
  const { asksBack } = menu;
  // The question, options and replies all quote into this body's answer box.
  useAnswerQuote({
    actionsRef: menu.actionsRef,
    answerFieldRef,
    define: menu.define,
    form,
    name: quote?.answer,
    root,
    takesAnswer: answerTakesQuote(form, frame),
  });
  const keyRoot = useAskCardScope(root, menu.actions, inInbox);

  const secondaryLook = tooltips
    ? `${borderDefault} ${textSecondaryOnSurface} ${cardHoverBorder}`
    : ON_PAGE.action;
  const answerLabel = changing ? ASK_FORM_WORDS.save_answer : ASK_FORM_WORDS.answer;
  const answerBusy =
    refusing && answerOut
      ? changing
        ? ASK_FORM_WORDS.saving
        : ASK_FORM_WORDS.answering
      : uploading
        ? answerLabel
        : undefined;
  // Sends belong to the same form even where the thread places them outside its element.
  const questionSends = ({
    reasonId,
    refusedPress,
  }: AskAnswerActions<AnswerRefusalName>): ReactNode =>
    choiceShown ? (
      // The pair a question-shaped answer offers is two more sends of this body. Answer with it
      // anyway is held as its siblings are: while its own send is out it says "Answering…"
      // (`busy`), and a write of another send of the form, or a picture the draft is still
      // taking, keeps its label standing and takes the press away. Ask back instead is the body's
      // own button, which a picture still uploading disables; a write of the form holds it with
      // the focus kept (`aria-disabled`), on every page.
      <fieldset aria-label={ASK_FORM_WORDS.question_shaped} className="flex items-center gap-2">
        <RefusableButton
          busy={
            refusing && answerOut
              ? ASK_FORM_WORDS.answering
              : uploading
                ? ASK_FORM_WORDS.answer_anyway
                : undefined
          }
          form={answerFormId}
          held={refusing}
          look="card-secondary"
          onPress={() => sendAnswer(answerText, answerPress.take())}
          onRefusedPress={refusedPress.anyway}
          refusal={answerRefusal}
          refusalShownBy={reasonId.anyway}
          wordsMark={{
            ...marks?.pageChrome,
            "data-dd-action-name": TIMING_ACTION.askAnswer,
            "data-timing-submit": "",
          }}
        >
          {ASK_FORM_WORDS.answer_anyway}
        </RefusableButton>
        <button
          aria-disabled={(refusedWhileOut === true && !uploading) || undefined}
          className={refusableLook("card", tooltips)}
          disabled={uploading}
          form={answerFormId}
          onClick={() => {
            if (!refusing) sendClarification();
          }}
          ref={focusAskBackInstead}
          type="button"
          {...marks?.pageChrome}
        >
          {questionBackOut ? ASK_FORM_WORDS.sending : ASK_FORM_WORDS.ask_back_instead}
        </button>
      </fieldset>
    ) : (
      <div className="flex items-center gap-2">
        {/* While the action is Ask back (`asksBack`) the line draws no second one. The line's own
            Ask back sends beside Answer and leaves the action as it was (`useAskCardMenu`'s
            `sendAskBack`), so it stays drawn, with the focus its press gave it, while its
            question back is out. */}
        {changing ? (
          <button
            aria-disabled={refusedWhileOut}
            className={`${dsControlBox} border font-medium ${secondaryLook}`}
            form={answerFormId}
            onClick={() => {
              if (!refusing) cancelChanging();
            }}
            type="button"
            {...marks?.pageChrome}
          >
            {ASK_FORM_WORDS.cancel}
          </button>
        ) : asksBack ? null : (
          <RefusableButton
            busy={
              questionBackOut
                ? ASK_FORM_WORDS.sending
                : uploading
                  ? ASK_FORM_WORDS.ask_back
                  : undefined
            }
            form={answerFormId}
            held={refusing}
            look="card-secondary"
            onPress={menu.sendAskBack}
            onRefusedPress={refusedPress.askBack}
            refusal={clarificationRefusal}
            refusalShownBy={reasonId.askBack}
            wordsMark={marks?.pageChrome}
          >
            {ASK_FORM_WORDS.ask_back}
          </RefusableButton>
        )}
        {changing ? (
          <RefusableButton
            busy={answerBusy}
            form={answerFormId}
            held={refusing}
            look="card"
            onRefusedPress={refusedPress.answer}
            refusal={answerRefusal}
            refusalShownBy={reasonId.answer}
            type="submit"
            wordsMark={{
              ...marks?.pageChrome,
              "data-dd-action-name": TIMING_ACTION.askAnswer,
              "data-timing-submit": "",
            }}
          >
            {answerLabel}
          </RefusableButton>
        ) : (
          menu.splitButton({
            form: answerFormId,
            look: "card",
            onRefusedPress: asksBack ? refusedPress.askBack : refusedPress.answer,
            reasonId: asksBack ? reasonId.askBack : reasonId.answer,
          })
        )}
      </div>
    );

  /** One option's words, drawn through the caller's renderer on the reading list's option row
   *  (R17), as an option row draws them (`AskOptionRow`'s `OptionText`): an option's label is a
   *  stored text, so no surface draws it as its characters. */
  const optionWords = (option: AskOptionWithTrees): ReactNode =>
    renderText({
      markdown: option.label,
      source,
      surface: "ask-option-text",
      tree: option.label_tree,
      variant: "inline",
    });

  // The card answers an approval request with its own two controls and no Answer button (the
  // design's Part 2, 9.2 row 10d): the box above them takes a note, Approve sends the approval
  // with it, and Request changes turns the box into the reason the request carries, with Send
  // request for changes and Cancel in their place. Each is the ask's own option, so a request
  // whose options Dispatch words differently draws those words.
  const approvalActions = ({
    reasonId,
    refusedPress,
  }: AskAnswerActions<AnswerRefusalName>): ReactNode =>
    reasonRequired ? (
      <div className="flex items-center gap-2">
        <button
          aria-disabled={refusedWhileOut}
          className={`${dsControlBox} border font-medium ${secondaryLook}`}
          form={answerFormId}
          onClick={() => {
            if (!refusing) clearSelection();
          }}
          type="button"
          {...marks?.pageChrome}
        >
          {ASK_FORM_WORDS.cancel}
        </button>
        {/* The form's own submit, as Answer is on a question: the refusal of a press gives the
            focus back to it (`useAnswerFormFocus`), Ctrl/⌘+Enter in the reason sends it, and
            while it refuses the reason it stands and says why, as its description and on the
            line under the box, which the pick that asks for the reason shows at once
            (`shownAtOnce`). */}
        <RefusableButton
          busy={refusing && answerOut ? ASK_FORM_WORDS.sending : undefined}
          form={answerFormId}
          held={refusing}
          look="card"
          onRefusedPress={refusedPress.answer}
          refusal={answerRefusal}
          refusalShownBy={reasonId.answer}
          type="submit"
          wordsMark={marks?.pageChrome}
        >
          {ASK_APPROVAL_WORDS.send_changes}
        </RefusableButton>
        {menu.splitButton({ form: answerFormId, look: "card", menuOnly: true })}
      </div>
    ) : (
      <div className="flex flex-wrap items-center gap-2">
        {/* The note box's third send, quiet and first in the row, with Approve the one filled
            control at its end: it posts what the box holds as a plain reply on the request and
            approves nothing, through the write a question back makes
            (`useAskAnswerForm`'s `clarification`, the same `askCommentRequest` the reply box under
            a settled ask sends). The open request draws one box, and without this send a reader
            with a question about the request could only approve or ask for changes to say it. It
            refuses an empty box with its reason, as the sends beside it do. */}
        <RefusableButton
          busy={
            questionBackOut
              ? ASK_APPROVAL_WORDS.replying
              : uploading
                ? ASK_APPROVAL_WORDS.reply
                : undefined
          }
          form={answerFormId}
          held={refusing}
          look="card-secondary"
          onPress={sendClarification}
          onRefusedPress={refusedPress.askBack}
          refusal={clarificationRefusal}
          refusalShownBy={reasonId.askBack}
          wordsMark={marks?.pageChrome}
        >
          {ASK_APPROVAL_WORDS.reply}
        </RefusableButton>
        {menu.splitButton({ form: answerFormId, look: "card", menuOnly: true })}
        {/* An approval's control is the ask's own option, a stored text, so its words are drawn
            through the caller's renderer on the option row of the reading list, as an option row
            draws them (`AskOptionRow`'s `OptionText`). */}
        {(displayedAsk.options ?? []).map((option) =>
          requiresReason(option.label) ? (
            <button
              aria-disabled={refusedWhileOut}
              className={`${dsControlBox} border font-medium ${secondaryLook}`}
              // Each control sends this form's answer, so it names the form wherever the card
              // stands it: the focus a refused press owes comes back through it
              // (`useAnswerFormFocus`, c-fixes row 12).
              form={answerFormId}
              key={option.label}
              onClick={() => {
                if (refusing) return;
                // The card's own control picks the option, so it records the move to the reason
                // the pick asks for, as an option row does (`focusReasonOnShow`).
                focusReasonOnShow.current = true;
                selectRealOption(option.label);
              }}
              type="button"
              {...marks?.pageChrome}
            >
              {optionWords(option)}
            </button>
          ) : (
            <button
              aria-disabled={refusedWhileOut}
              className={refusableLook("card", tooltips)}
              form={answerFormId}
              key={option.label}
              onClick={() => {
                if (!refusing) answerWith([option.label], answerText);
              }}
              type="button"
              {...marks?.pageChrome}
            >
              {refusing && answerOut ? ASK_APPROVAL_WORDS.approving : optionWords(option)}
            </button>
          )
        )}
      </div>
    );

  // Groups: avatar, asker/session, asked word, then time and rewrite badge. The frame head keeps
  // kind and state; the same byline stands above the question, including in a hosted block.
  // A live session keeps its name, attribution and state mark inline, so the first name line
  // stays beside the avatar. The space before the mark collapses where the line wraps, so a
  // wrapped mark starts at the 28 px text indent. Its link's touch target takes no room in the row.
  // Where tooltips are drawn the name is in the link colour, and the byline takes off the
  // underline an inline name carries (`SessionAgentName`'s `inline`): the name is a link pressed
  // on its own, not one inside running prose (`styles.css`'s `[data-byline-name]`). Inside
  // `NoTooltips` the name is in the ink, where the underline is what says it is a link, so it
  // keeps it.
  const badge = isApproval ? null : <RewriteBadge {...rewriting.badge} />;
  const bylineFit = useCardLineFit({ badged: !isApproval });
  const sourceLine = (
    <div
      className={`@container/ask-body grid min-h-(--byline-box) min-w-0 items-start gap-x-[8px] text-xs [--byline-box:2.25rem] layout-md:[--byline-box:1.75rem] touch-floor:[--byline-box:44px] ${displayedAsk.author.id === "" ? "grid-cols-1" : "grid-cols-[20px_minmax(0,1fr)]"} ${tooltips ? textMutedOnSurface : ON_PAGE.quiet}`}
      data-ask-byline=""
      data-quote-skip=""
      ref={bylineFit.ref}
    >
      {displayedAsk.author.id === "" ? null : (
        <span className="flex h-(--byline-box) items-center [&>[data-ask-avatar]]:size-[20px]">
          <AskAvatar actor={displayedAsk.author} tone={tooltips ? "main" : "page"} />
        </span>
      )}
      <span
        className="relative min-w-0 [clip-path:inset(-64px_-64px_-64px_0px)]"
        data-byline-words=""
        ref={bylineFit.parts.asked}
      >
        <span
          className="flex min-w-0 flex-wrap items-start gap-x-2"
          ref={bylineFit.parts.line}
          data-byline-line=""
        >
          {displayedAsk.author.id === "" ? null : (
            <span
              className={`min-h-(--byline-box) min-w-0 max-w-full font-medium leading-(--byline-box) [overflow-wrap:normal] [&_[data-agent-name]]:[overflow-wrap:normal] [&_[data-agent-name]_a]:py-0! ${tooltips ? "[&_[data-agent-name]_a]:no-underline" : ""}`}
              data-ask-asker-name=""
              data-byline-name=""
              data-byline-asker=""
            >
              <AskAgent
                actor={displayedAsk.author}
                agentNames={agentNames}
                inline
                markAfterName
                marks={marks}
                unnamedAs={ASK_CARD_WORDS.unnamed_agent}
              />
            </span>
          )}
          <span
            className="relative inline-flex min-h-(--byline-box) shrink-0 items-center whitespace-nowrap"
            data-byline-asked=""
            {...marks?.pageChrome}
          >
            {/* The dot stands in the middle of the line's 8 px gap before "asked": its 4 px box
                runs from 6 px to 2 px left of the word, so it is as far from the name as from
                the word. */}
            {displayedAsk.author.id === "" ? null : (
              <span aria-hidden="true" className="absolute -left-1.5 w-1 text-center">
                ·
              </span>
            )}
            {ASK_LINE_WORDS.asked}
          </span>
          <span
            className={`flex min-h-(--byline-box) shrink-0 items-center ${bylineFit.split ? "basis-full" : ""}`}
            data-byline-time-badge=""
          >
            <span className="shrink-0 whitespace-nowrap" data-byline-time="">
              <BylineTime at={displayedAsk.created_at} marks={marks} />
            </span>
            {badge === null ? null : (
              <span className="grid *:col-start-1 *:row-start-1" data-byline-badge-room="">
                <RewriteBadgeSizes box={BYLINE_BADGE_BOX} ref={bylineFit.parts.sizes} />
                <span className={`${BYLINE_BADGE_BOX} empty:hidden`}>{badge}</span>
              </span>
            )}
          </span>
        </span>
        {badge === null ? null : (
          <span
            aria-hidden="true"
            className="pointer-events-none invisible absolute inset-x-0 top-0 h-0 overflow-hidden"
            inert
            ref={bylineFit.parts.strip}
          />
        )}
      </span>
    </div>
  );
  // Inside its decision block the byline stands in the block's own header, above the question
  // the editor holds there, and not under it at the head of this body (`bylineIn`).
  const byline =
    bylineIn === undefined
      ? sourceLine
      : bylineIn === null
        ? null
        : createPortal(sourceLine, bylineIn);
  // What the card holds under the question in either state: the record and the document.
  const held = (
    <>
      {record === undefined ? null : <div className="mt-4">{record}</div>}
      {documentPanel === undefined ? null : <div className="mt-4">{documentPanel}</div>}
    </>
  );

  // What the late and kept notes call the answer and what it does once it lands: an approval
  // request's in the request's own words, as the reading column's Approve said them before the
  // card answered requests (`ASK_APPROVAL_WORDS.stopped`), and every other ask's as an answer.
  const answerWords = isApproval
    ? {
        done: ASK_APPROVAL_WORDS.stopped.done,
        late: ASK_APPROVAL_WORDS.stopped.late,
        what: ASK_APPROVAL_WORDS.stopped.what,
      }
    : {
        done: ASK_FORM_WORDS.stopped.answer_done,
        late: ASK_FORM_WORDS.stopped.answer_late,
        what: ASK_FORM_WORDS.stopped.answer,
      };

  // A question back a reload ended without Dispatch's verdict, which the form takes up from
  // Pending changes while it is drawn for its ask (`clarification.kept`): not sent, or not
  // confirmed, with Retry under its own key and Discard. It is a comment on the ask, which the ask
  // takes whether or not it has closed since, so the record below the form offers the same.
  const keptClarification =
    clarification.kept === undefined ? null : (
      <KeptWriteNotice
        alert={clarification.kept.alert}
        message={keptNote(
          clarification.kept,
          ASK_FORM_WORDS.stopped.clarification,
          ASK_FORM_WORDS.stopped.clarification_done
        )}
        onDiscard={discardClarification}
        onRetry={clarification.kept.retry}
      />
    );

  if (completed !== null) {
    return (
      <>
        <AskCompletionCard
          agentNames={agentNames}
          answers={record === undefined ? answers : []}
          approvalState={approvalState}
          artifactSlug={artifactSlug}
          ask={completed}
          documentLink={documentLink}
          edits={edits}
          frame={frame}
          markRef={markRecord}
          onChangeAnswer={canChangeAnswer && record === undefined ? startChanging : undefined}
          palette={palette}
          quoteRef={quote?.record}
          renderText={renderText}
          sourceLine={framed ? byline : undefined}
        />
        {unsentAnswer === "" ? null : (
          <UnsentBox
            className="mt-3"
            testId="ask-unsent-answer"
            text={unsentAnswer}
            why={ASK_CARD_WORDS.unsent_answer}
          />
        )}
        {answerFailure !== null ? (
          <QueryError
            message={
              // This branch offers no Retry: the question has closed, so an answer the reader
              // stopped is said with what the body shows in place of its form.
              mutation.error instanceof SendStoppedError
                ? stoppedWriteNote(answerWords.what, answerWords.done, {
                    anew: ASK_FORM_WORDS.stopped.closed,
                    stopped: mutation.error,
                  })
                : answerFailure.message
            }
          />
        ) : mutation.kept === undefined ? null : (
          <KeptWriteNotice
            alert={mutation.kept.alert}
            className="mt-3"
            message={stoppedWriteNote(answerWords.what, answerWords.done, {
              anew: ASK_FORM_WORDS.stopped.closed,
              stopped: mutation.kept.refusal,
            })}
            onDiscard={mutation.kept.discard}
          />
        )}
        {keptClarification === null ? null : <div className="mt-3">{keptClarification}</div>}
        {/* The document the card holds stands under the record as it stands under an open
            question (the design's Part 2, 9.6 row 3): a decision block's ask keeps its document
            on the screen once it is answered, which is where its Reply thread reads it
            (`inbox/ThreadPane.tsx`). */}
        {held}
      </>
    );
  }

  const dot = ownPart(marks, <Dot />);
  const firstLine = framed ? (
    byline
  ) : (
    <div className="flex min-w-0 flex-wrap items-center gap-2 text-xs" data-quote-skip="">
      {inBlock ? null : (
        <span className={`font-semibold ${pageKindTag.question}`} {...marks?.pageChrome}>
          {isApproval && kindWords ? ASK_APPROVAL_WORDS.requested : ASK_LINE_WORDS.kind}
        </span>
      )}
      {urgencyText === undefined ? null : (
        <span className="font-semibold" {...marks?.pageChrome}>
          {urgencyText}
        </span>
      )}
      <AgentName
        actor={displayedAsk.author}
        className="flex min-w-0 items-center"
        control={(name) => (
          <AskAsker
            ask={displayedAsk}
            label={
              <span className="min-w-0 truncate" data-ask-asker-name="">
                {name}
              </span>
            }
            onOpenChange={setAskerOpen}
            open={askerOpen}
            thread={threadQuery.data}
          />
        )}
        kind="control"
      />
      {dot}
      <Timestamp at={displayedAsk.created_at} className="shrink-0" />
    </div>
  );
  // The question's options. In the card they stand under the question and over the thread, so
  // the reader reads the question, then what they may choose, then the exchange and the box they
  // answer in (c-fixes row 12); everywhere else they keep their place at the head of the form.
  // Inside `NoTooltips`, while the body refuses, they are refused by their group's
  // `aria-disabled`, which ARIA passes to each option in it: an option row puts no attribute of
  // its own on its input (`AskChoiceRow`). Out of the form's own element, each input names the
  // form it belongs to, so Enter in an option still answers.
  const optionList =
    (displayedAsk.options ?? []).length === 0 ? null : (
      <fieldset aria-disabled={refusedWhileOut} className="min-w-0 space-y-2" data-ask-options="">
        <legend className="sr-only" {...marks?.pageChrome}>
          {ASK_FORM_WORDS.options}
        </legend>
        {(displayedAsk.options ?? []).map((option) => (
          <AskChoiceRow
            checked={selected.includes(option.label)}
            form={framed ? answerFormId : undefined}
            hotkey
            key={option.label}
            multiple={displayedAsk.multiple}
            name={`ask-${displayedAsk.id}`}
            onChange={() => {
              if (refusing) return;
              focusReasonOnShow.current = requiresReason(option.label);
              selectRealOption(option.label);
            }}
            option={original === undefined ? option : originalOption(option, original)}
            palette={palette}
            renderText={renderText}
            source={source}
          />
        ))}
        {isApproval ? null : (
          <AskChoiceRow
            checked={otherSelected}
            form={framed ? answerFormId : undefined}
            multiple={displayedAsk.multiple}
            name={`ask-${displayedAsk.id}`}
            onChange={() => {
              if (!refusing) toggleOther();
            }}
            option={{ label: ASK_FORM_WORDS.other }}
            palette={palette}
            renderText={renderText}
            source={source}
          />
        )}
      </fieldset>
    );
  // The box's one line of controls (CR-8): at its left what the answer reaches ("Reaches N",
  // which the card hands in) and the way out of the question, Decline to answer; at its right
  // what sends it, Ask back and Answer, or an approval's own two (`approvalActions`). The
  // right-hand pair keeps the right end wherever the line wraps - on a phone Decline is its
  // mark alone, so the four hold one line (critic v7's fault 2) - and what the box says of
  // itself stands under the whole line. In a body 80 rem wide or wider (2560 and 3840 px) the
  // whole line stands together at its right end, Answer still last: at the line's two ends
  // "Reaches N" and Decline stood up to 1,806 px from Ask back and Answer. In the card this line
  // follows the box in either thread order, and the whole group stays beside the newest reply.
  // Every other surface draws the line under the box inside its form.
  const answerControls = (
    <>
      {/* 12 px between the lines, not 8: below 768 px a control is 36 px under a finger and its
          press square 44 px, so two lines 8 px apart have their squares share a pixel, and a
          press at that pixel goes to whichever is drawn over the other (the audit's pairwise
          check in `e2e/header-ask-card.e2e.ts`; step 9's review). From 768 px a control is 28 px
          at every pointer, so under a finger its square hangs 8 px past it on each side, and the
          lines stand 16 px apart: at 12 px the squares of Decline to answer and of Ask back on
          the line under it would overlap by 4 px (row 6, at 1024 px with touch). The gap along
          the line stays 8 px. */}
      <div
        className="flex flex-wrap items-center gap-x-2 gap-y-3 md:[@media(any-pointer:coarse)]:gap-y-4 @min-[80rem]/ask-body:justify-end"
        data-ask-box-controls=""
      >
        {recipients}
        {/* The person's way out of a question they will not answer. An approval request draws
            none: it is answered with Approve or Request changes. */}
        {menu.declineControl}
        <div
          className="ml-auto flex items-center gap-2 @min-[80rem]/ask-body:ml-0"
          ref={setSendsInto}
        />
      </div>
      {mutation.late === undefined ? null : (
        <LateStatus
          live={mutation.late.live}
          marks={marks?.pageChrome}
          onStop={mutation.stop}
          stopping={mutation.late.stopping}
          text={answerWords.late}
          tone={tooltips ? textSecondaryOnSurface : pageMutedText}
        />
      )}
      {answerFailure !== null ? (
        <QueryError
          message={answerFailure.message}
          onRetry={answerFailure.retryable ? () => submitGuard.retryLast(mutation) : undefined}
          retrying={answerOut}
        />
      ) : mutation.kept === undefined ? null : (
        <KeptWriteNotice
          alert={mutation.kept.alert}
          message={keptNote(mutation.kept, answerWords.what, answerWords.done)}
          onDiscard={mutation.kept.discard}
          onRetry={mutation.kept.retry}
        />
      )}
      {clarification.error === null ? (
        keptClarification
      ) : (
        <QueryError
          message={clarificationFailure(clarification)}
          onRetry={() => submitGuard.retryLast(clarification)}
          retrying={questionBackOut}
        />
      )}
    </>
  );
  /** The body's half of the ask's one answer area (`inbox/AskAnswerArea.tsx`, which the reply
   *  box under an answered ask mounts too): the draft and the field's paste, drop and keys are
   *  the area's, and the box and these sends are the body's, because Answer, Save answer and
   *  Ask back all post through `useAskAnswerForm` rather than as a comment of the box's own,
   *  and the box is the ask's one row of the writing list. While the body refuses, the box is
   *  `readOnly` in place of `disabled`, and takes no paste, drop or Ctrl+Enter. The Inbox's
   *  Enter puts the caret in the box by its `data-ask-answer` (`askAnswer`), as its 1 to 9 find
   *  an option by `data-ask-option` (`Inbox.tsx`). The box grows with its text up to half the
   *  window (`growingField`), so a reason that Dispatch wrote after a form refusal shows whole.
   *  The sends stand at the right end of the box's controls line (`answerControls`), which
   *  moves with the box. The area draws them into that line (`sendsInto`), as the reply box
   *  draws its Reply there (`AskThread`'s `sendInto`). */
  const answerArea = (
    <AskAnswerArea<AnswerRefusalName, string>
      actions={(state) => {
        askBackRefusedRef.current = state.refusedPress.askBack;
        const sends =
          framed && isApproval
            ? approvalAwaits
              ? approvalActions(state)
              : null
            : questionSends(state);
        return sendsInto === null ? sends : createPortal(sends, sendsInto);
      }}
      draft={answerText}
      field={(props) => (
        <MentionField
          {...props}
          askAnswer={true}
          className={`font-normal ${growingField}`}
          fieldRef={answerFieldRef}
          issueKey={displayedAsk.issue_key ?? undefined}
          // The box is named for what it holds now: a question back while the action asks one,
          // a reason while Request changes asks for one, an approval's note by its placeholder,
          // else the answer.
          label={
            asksBack
              ? ASK_FORM_WORDS.placeholder.ask_back
              : reasonRequired
                ? ASK_FORM_WORDS.reason_required
                : isApproval
                  ? answerPlaceholder
                  : ASK_FORM_WORDS.your_answer
          }
          labelHidden={asksBack || !reasonRequired}
          onKeyDown={props.onKeyDown}
          pickerWords={REF_PICKER_ASK_ANSWER_WORDS}
          placeholder={asksBack ? ASK_FORM_WORDS.placeholder.ask_back : answerPlaceholder}
          project={askDocumentProject(displayedAsk, askOwner)}
          writing={dispatchWritingBox("ask-answer", "ask-answer")}
        />
      )}
      // Ctrl/Cmd+Enter submits the form, which is Answer's (Save answer's) or Ask back's send.
      keySends={choiceShown ? undefined : asksBack ? "askBack" : "answer"}
      onDraftChange={(text) => {
        setAnswerText(text);
        setQuestionChoice(false);
      }}
      readOnly={refusedWhileOut === true}
      reasonMark={marks?.pageChrome}
      // Every name the body's sends know, whichever pair is drawn: a reason that is null shows
      // no line, so the ones the other pair uses cost the body nothing. An approval in the card
      // sends the same write under its own word, "Reply" (`approvalActions`), so it draws that
      // send's refusal of an empty box under the one name the body knows it by. `b` and the
      // menu's Ask back send a question back wherever the action reads Answer, so the box's Ask
      // back reason stands either way.
      refusals={{
        answer: choiceShown || asksBack ? null : answerRefusal,
        anyway: choiceShown ? answerRefusal : null,
        askBack: choiceShown || changing ? null : clarificationRefusal,
      }}
      // An approval's reason, which its pick asked for, stands under the box while it holds.
      shownAtOnce={reasonRequired && !asksBack ? ["answer"] : []}
      upload={upload}
      uploadDraft={ask.id}
      uploadOwner={uploadOwner}
    />
  );
  // The answer form holds the box alone where the thread places it with its controls
  // (`threadWithBox`), and holds both everywhere else. Each send names this form
  // (`form={answerFormId}`), so a press submits it from either place. `data-ask-answer-form` is
  // also how the reading column's answer keeper finds the form it holds still
  // (`answer-place.ts`).
  const answerBox = (
    <form
      // The thread supplies spacing around the box and its controls as a group, so this form
      // adds no outer margin there. Its value mark lets text break anywhere inside its line.
      className={`max-w-full [overflow-wrap:anywhere] ${threadWithBox === undefined ? "mt-3 space-y-3" : "space-y-3"}`}
      id={answerFormId}
      data-ask-answer-at={displayedAsk.answer?.at}
      data-ask-answer-form={displayedAsk.id}
      // While the body refuses a submit sends nothing: inside `NoTooltips` a press of Answer,
      // or Enter in an option, still reaches it then (`refusing`). Nor does one while a pasted
      // picture uploads: every send of this form waits for the upload, or the answer goes
      // without the picture, and Enter in an option asks for this submit itself
      // (`AskOptionRow`), past the card key's own wait for it. While the action asks a question
      // back (`asksBack`), the form's submit sends that question.
      onSubmit={(event) => {
        const press = answerPress.take(event);
        if (refusing || uploading) {
          event.preventDefault();
        } else if (asksBack) {
          event.preventDefault();
          sendClarification();
        } else {
          submit(event, press);
        }
      }}
      ref={trackForm}
      {...marks?.authorText}
    >
      {framed ? null : optionList}
      {answerArea}
      {threadWithBox === undefined ? answerControls : null}
    </form>
  );
  // Open and settled questions use the same reviewed text size.
  const questionClass = `text-sm leading-5 ${tooltips ? textPrimaryOnSurface : ON_PAGE.ink}`;
  const rest = (
    <>
      {firstLine}
      {framed ? null : badge}
      {/* `data-ask-header` is how the reading column's answer keeper finds the question, whose
          change moves the place the keeper holds the answer at rather than the column
          (`answer-place.ts`). A decision block's card is never held, so it draws none. */}
      {inBlock && original === undefined ? null : (
        <div
          className={`min-w-0 ${questionClass} [overflow-wrap:anywhere]`}
          data-ask-card-words=""
          data-ask-header={inBlock ? undefined : ""}
          data-ask-question=""
          data-testid={questionTestId}
          {...marks?.authorText}
        >
          {renderText({
            markdown: original?.body ?? blockQuestion ?? displayedAsk.question,
            source,
            surface: "ask-card-question",
            tree:
              original === undefined && blockQuestion === undefined
                ? displayedAsk.question_tree
                : undefined,
          })}
        </div>
      )}
      {/* What the question is about - the document it is anchored in with the passage it
          quotes, the notice where that passage is gone, and the document a block ask stands in
          - stands under the question, not over the byline (the design's Part 2, 9.2 orders 4,
          5 and 6; the accepted root R37; step 9's review, fix 3). The group takes the space
          over it and draws nothing, not even that space, for an ask that is about no
          document. */}
      <div className="mt-3 empty:hidden" data-ask-about="">
        <AskAnchorHeader
          ask={displayedAsk}
          inBlock={inBlock}
          marks={marks}
          palette={palette}
          quoteSpacing="roomy"
          tone="surface"
        />
        <OrphanedAnchorNotice
          artifactSlug={artifactSlug}
          ask={displayedAsk}
          marks={marks}
          palette={palette}
        />
        {inBlock ||
        displayedAsk.block_id === undefined ||
        displayedAsk.block_id === null ||
        displayedAsk.block_artifact === undefined ? null : (
          // "Open in document" is a control, the design language's ghost control in the ink,
          // starting its line at the card's content edge, where it stood as plain ink.
          <p {...marks?.pageChrome}>
            <AskBlockLink
              ask={displayedAsk}
              className={`${dsGhostControlStart} ${tooltips ? textPrimaryOnSurface : ON_PAGE.ink}`}
            />
          </p>
        )}
      </div>
      {/* The document the request covers, named under the question and over the state: the one
          line of the request's own heading that stands between them (row 26 reads the state
          against it). */}
      {isApproval && documentLink ? (
        <p
          className={`mt-1 text-sm ${tooltips ? `${linkText} ${linkHoverText}` : ON_PAGE.link}`}
          data-ask-approval-link=""
        >
          <AskApprovalLink ask={displayedAsk} marks={marks} />
        </p>
      ) : null}
      {/* The approval's state and what it covers, which the host reads (the design's Part 2,
          9.6 row 2): it stands under the question and over the approval this request
          follows. It is the host's chrome, not the question's words, so a quote of a drag
          across it leaves it out, as it leaves out the byline (`data-quote-skip`). */}
      {approvalState === undefined ? null : (
        <div className="mt-2" data-quote-skip="">
          {approvalState}
        </div>
      )}
      {/* A request to approve again names the approval it follows, under the question (the
          spec's own placement), with the diff from that version behind Show diff; a first
          request carries no earlier approval, and EarlierApproval renders nothing for it. */}
      {displayedAsk.approval === undefined ? null : (
        <EarlierApproval
          agentNames={agentNames}
          approval={displayedAsk.approval}
          marks={marks}
          palette={palette}
        />
      )}
      {askChanged ? (
        <p
          className={`mt-3 text-sm font-medium ${tooltips ? inlineWarningText : ON_PAGE.warning}`}
          {...marks?.pageChrome}
        >
          {ASK_FORM_WORDS.changed}
        </p>
      ) : null}
      {/* The card's order, top to bottom: the question, its options, the document where it
          holds one, then the thread. The answer box and its controls stay together: under the
          replies in Oldest first, over them in Newest first, beside the newest reply. Whose
          turn it is stays over the thread. An approval draws no option list: Approve and
          Request changes are its options, with their note box (`approvalActions`). Every
          other surface draws the options at the head of the form. */}
      {framed && !isApproval && optionList !== null ? (
        <div className="mt-3">{optionList}</div>
      ) : null}
      {held}
      {/* The wrapper draws no box; `data-ask-turn-region` is how the reading column's answer
          keeper finds the turn line, which a question back draws (`answer-place.ts`). */}
      <div className="contents" data-ask-turn-region="">
        <AskTurnLine
          agentNames={agentNames}
          ask={displayedAsk}
          handOn={menu.handOn}
          marks={marks}
          turnHolder={turnHolder}
          viewer={viewer}
        />
      </div>
      {/* The thread stands at the card's own level, with its own space above it, so what it
          pins at the foot of the column (`inbox/AskThread.tsx`'s `pinAnswer`) sticks over the
          whole card and not over the thread's own box alone. */}
      {threadWithBox === undefined ? answerBox : threadWithBox(answerBox, answerControls)}
      {menu.overlays}
    </>
  );

  // The root is the size container the first line reads (`firstLine`). Every caller draws it
  // as a block as wide as the box it gives the body, so the inline-size containment a container
  // takes - its own content no longer widens it - takes no width from the body. Where no card
  // stands around it (Dashboard's bodies), the root is the card in hand: a press on its own text
  // gives it the focus, as an `AskCard`'s article takes it, so its Enter acts
  // (`askCardLeadKeys`).
  return (
    <div
      className="@container/ask-body"
      data-ask-answering=""
      data-ask-body=""
      onClickCapture={(event) => {
        if (inInbox) ARM_ON_PRESS.onClickCapture(event);
        answerPress.onClickCapture(event);
      }}
      onKeyDownCapture={(event) => {
        if (inInbox) ARM_ON_PRESS.onKeyDownCapture(event);
        answerPress.onKeyDownCapture(event);
      }}
      ref={setRoot}
      tabIndex={root !== null && keyRoot === root ? -1 : undefined}
    >
      {inBlock ? (
        rest
      ) : framed ? (
        // In the card the words start at the card's own content edge, and nothing hangs in the
        // card's padding beside them: the byline's avatar is the mark of the first line, and
        // the kind stands in the card's head, so the card draws no blue bullet of its own
        // (CR-4; c-fixes row 14, the owner's finding of 2026-11-30 16:03Z; the design's
        // Part 5, 21.2 rule 1).
        <div className="min-w-0">{rest}</div>
      ) : (
        // The bullet hangs left of the question's words, and everything under them stands at
        // the words' left edge: an 18 px column, its 7 px dot centred on the first line.
        <div className="flex gap-x-2">
          <KindBullet colour={pageKindBullet.question} mark="data-ask-bullet" />
          <div className="min-w-0 flex-1">{rest}</div>
        </div>
      )}
    </div>
  );
}
