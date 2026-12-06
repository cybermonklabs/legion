import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { type ReactNode, useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";

import type { DeclineAskInput, WriteBounds } from "../../api/client";
import type { Ask, AskOptionWithTrees } from "../../api/types";
import { dsControlBox, dsGhostControlStart } from "../../components/design-controls";
import { firstFocusableIn } from "../../components/focus-place";
import { QueryError } from "../../components/QueryError";
import { RefusableButton, refusableLook } from "../../components/RefusableButton";
import { Dot, KindBullet } from "../../components/RowMarks";
import { TruncatedText } from "../../components/TruncatedText";
import { useTooltips } from "../../components/tooltips";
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
import type { OwnedAsk } from "../inbox/ask-name";
import { askTurnHolder } from "../inbox/ask-turn";
import { askUrgency } from "../inbox/ask-urgency";
import { handOffFocus, useAnswerFormFocus } from "../inbox/useAnswerFormFocus";
import { type AskAnswerForm, clarificationFailure } from "../inbox/useAskAnswerForm";
import { AgentName, useAgentText } from "../refs/AgentName";
import type { PictureRuns } from "../refs/DispatchPicture";
import { REF_PICKER_ASK_ANSWER_WORDS } from "../refs/ref-picker";
import type { DocumentOwner } from "../refs/routes";
import { Timestamp } from "../refs/Timestamp";
import { textSourceOf } from "../refs/text-references";
import type { DwellRef } from "../shell/useDwell";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { AskAnchorHeader } from "./AskAnchorLink";
import { AskApprovalLink } from "./AskApprovalLink";
import { AskBlockLink } from "./AskBlockLink";
import { AskCompletionCard, type AskFrame, OrphanedAnchorNotice } from "./AskCompletionCard";
import { AskHandOn } from "./AskHandOn";
import { AskChoiceRow } from "./AskOptionRow";
import { AskAgent, AskAvatar } from "./ask-agent";
import {
  ASK_APPROVAL_WORDS,
  ASK_CARD_WORDS,
  ASK_FORM_WORDS,
  ASK_LINE_WORDS,
} from "./ask-body-words";
import {
  type AskPalette,
  type AskTextRenderer,
  authored,
  ownPart,
  ownWords,
  type TextMarks,
} from "./ask-text";
import { DeclineControl } from "./DeclineControl";
import { EarlierApproval } from "./EarlierApproval";

/**
 * Each colour the body's own elements draw inside `NoTooltips`, the new issue page's, by the
 * role `main`'s colour has: the question is the ink, what a reader acts on the muted grey, what
 * qualifies it the quiet grey, a link the ink, and a question that changed under the reader the
 * page's warning, its waiting orange; Cancel is its header control's rule and muted words, and
 * Ask back instead and Approve take `RefusableButton`'s `card` look (`refusableLook`). What the
 * body's children draw is theirs: the answer box and the sends that refuse with a reason
 * (`inbox/AskAnswerArea.tsx`, `MentionField`, `RefusableButton`), the options, the earlier
 * approval, the anchor, Decline to answer and the record in the palette the host hands them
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
  muted: pageMutedText,
  quiet: pageQuietText,
  warning: pageStateText.waiting,
} as const;

/** The names the body's sends know their refusals by, which the answer area is typed over: a
 *  misspelling is then a type error rather than a button whose on-screen reason goes missing
 *  (`inbox/AskAnswerArea.tsx`). */
type AnswerRefusalName = "answer" | "anyway" | "askBack";

export interface AskBodyProps {
  /** How the body names agents (`ask-agent.tsx`): `live` on today's surfaces and in the Inbox. */
  agentNames: AgentNames;
  /** The document whose earlier version an orphaned anchor's "View original text" opens. */
  artifactSlug?: string;
  /** The ask as the caller holds it. An Inbox row's carries its document and its issue's
   *  assignee, which no read of the ask does; what the body draws is the form's fresher
   *  `displayedAsk`. */
  ask: OwnedAsk;
  /** A session asker's name as a control of the caller's: the card's toggle of its copy
   *  handles. Without it the name is the agent alone. */
  askerControl?: (name: ReactNode) => ReactNode;
  decline: (id: string, input: DeclineAskInput, bounds: WriteBounds) => Promise<Ask>;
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
  /** How a run of pictures in the question stands, open or settled (`AskText`'s `pictureRuns`):
   *  each under the last where unset, as every surface draws it, or `side-by-side`, in rows,
   *  which the card hands for Threads' opened record (`AskCardProps.pictureRuns`,
   *  dispatch://INFRA-6935, content O2). */
  pictureRuns?: PictureRuns;
  /** The caller's renderer of every text of the ask the body draws (R17, `AskText`): the
   *  question, the options' labels and descriptions, and in the record the answer, the earlier
   *  answers, the reason a question was closed and the question's earlier wordings. */
  renderText: AskTextRenderer;
  /** Whether the body draws the ask's urgency word ("Blocking", "High") beside its kind on the
   *  first line, where an urgency so high carries one (R17). Off, it draws none: the card's
   *  notch says it. */
  urgencyWord: boolean;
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
  /** The card's thread, which the body draws under the question and its options, with the
   *  answer box standing in it next to the newest reply and the controls that send it under the
   *  whole thread: the card hands the thread, and the body hands it back the box to place and
   *  those controls (dispatch://INFRA-6758, c-fixes row 12; the owner's finding of
   *  2026-11-30 15:58Z). Without it the box and its controls stand in the body's own flow, as
   *  every surface that draws no thread draws them. */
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
 * An open ask is root R34's row, as the new issue page draws a question's (`NodeRow.tsx`): a
 * bullet in the question's colour, then its first line - the kind, who asked and when - on a
 * line of its own (`firstLine`), the question's words under it at the body's whole width, and
 * under the words everything else the body draws. In a document's ask block the block's frame
 * draws the question and its kind, so the body draws neither, and no bullet; its first line
 * keeps who asked and when, at the right end of its row. The answer box always stands in place
 * under the options.
 *
 * It sends no request of its own: it draws from the ask its caller hands it and the form
 * (`useAskAnswerForm`), and a control reads only when the reader presses it or reaches for it
 * (Show diff, Hand on). The caller draws what its surface alone draws - the card's frame, notch
 * and recipients, its copy handles, the edit history, the references and the thread - above the
 * body or below it, never between its parts.
 */
export function AskBody({
  agentNames,
  approvalAwaits = true,
  approvalState,
  artifactSlug,
  ask,
  askerControl,
  decline,
  documentLink,
  documentPanel,
  form,
  framed = false,
  frame,
  markRecord,
  marks,
  onAnswered,
  owner,
  palette = "main",
  pictureRuns,
  questionTestId,
  recipients,
  record,
  renderText,
  threadWithBox,
  urgencyWord,
}: AskBodyProps): ReactNode {
  // Every state the body draws is the form's, which lives as long as the form does: the card
  // draws one body for the form and another for its record, and each draws what the one before it
  // left. The body holds nothing of its own but its handles on the elements it draws.
  const {
    answerFailure,
    answerFieldId,
    answerPlaceholder,
    answerRefusal,
    answers,
    answerText,
    answerWith,
    askChanged,
    canChangeAnswer,
    cancelChanging,
    changing,
    choiceShown,
    clarification,
    clarificationRefusal,
    clearSelection,
    completed,
    displayedAsk,
    edits,
    formRefusal,
    isApproval,
    mutation,
    otherSelected,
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
  // the form (`useAnswerFormFocus`).
  const [formRef, trackForm] = useAnswerFormFocus({
    formRefusal,
    pending: mutation.isPending,
    reasonRequired,
    takeFormRefusalFocus,
  });
  // The change form takes the press's focus once, after its controls enter the page: its first
  // control wherever it stands, which in the card is the option the answer was recorded on,
  // since the card draws its options outside the form's element (`firstControlOf`).
  useLayoutEffect(() => {
    const node = formRef.current;
    if (changing && node !== null && takeChangeFocus()) {
      firstControlOf(node)?.focus();
    }
  }, [changing, formRef, takeChangeFocus]);
  const tooltips = useTooltips();
  // Ask back instead takes the focus as it is drawn, once: its callback is stable across renders,
  // as the form's callback ref (`useAnswerFormFocus`) is, so a re-render cannot take the focus
  // back from Answer with it anyway while its answer is out, or from another card of the same ask
  // whose box edits the shared draft. The choice leaves the page, and the button with it, once the
  // form stops refusing after the clarification lands; a focus the button still holds then goes
  // where the form's own hand-off puts it, not to the body.
  const focusAskBackInstead = useCallback(
    (button: HTMLButtonElement | null) => {
      if (button === null) return undefined;
      button.focus();
      return () => {
        const form = formRef.current;
        if (form !== null && document.activeElement === button) handOffFocus(form);
      };
    },
    [formRef]
  );
  // The form the options belong to where the card draws them outside its element (`optionList`),
  // so Enter in an option still answers the ask.
  const answerFormId = `${answerFieldId}-form`;
  // The right end of the box's own line of controls, where the sends stand: the card stands
  // that line under the whole thread, away from the box (`answerControls`, c-fixes row 12),
  // and the sends are drawn inside the answer area, which holds the refusal each one says
  // (`AskAnswerArea`), so the area draws them into this element.
  const [sendsInto, setSendsInto] = useState<HTMLDivElement | null>(null);
  const agentText = useAgentText();
  // The asker as its name's tooltip: a block ask the server indexed with no pending author has
  // an empty label and reads as "asked". A session's tooltip also carries its full id, since
  // the innermost title is the one a browser shows, and an untitled session's name is the short
  // form `session:<8>…` that sessions started in the same minute share.
  const sessionAuthor = displayedAsk.author.kind === "session" ? displayedAsk.author : undefined;
  const askerTitle =
    displayedAsk.author.id === ""
      ? ASK_LINE_WORDS.asked
      : sessionAuthor === undefined
        ? agentText.label(displayedAsk.author)
        : `${agentText.label(sessionAuthor)} · ${sessionAuthor.id}`;
  // The asker's name, cut with its tooltip where one is drawn, and never cut to nothing: the
  // first line holds the kind and the time beside it. A name never breaks inside itself:
  // "Legion architect · INFRA-1196" is no place for a line to end after "INFRA-"
  // (dispatch://INFRA-6758). In a narrow body, where each part of that line takes a line of its
  // own before it gives up width (`firstLine`), the name and the time wrap apart, and only a name
  // wider than the whole line is cut, its whole text in the tooltip. Inside `NoTooltips`, where
  // no tooltip gives back what an ellipsis cut, it is cut all the same and the whole name stays
  // in the chip's own text, which is what a screen reader reads out: an agent's name is a title
  // holding an issue key, and wrapped inside the chip it broke in the middle of a word and of
  // the key (c-fixes row 25, INFRA-6757's acceptance).
  const askerName = (name: ReactNode) => (
    <TruncatedText className="min-w-8" title={tooltips ? askerTitle : undefined}>
      {name}
    </TruncatedText>
  );
  const urgency = askUrgency(displayedAsk.urgency);
  // The urgency word a caller asked for stands beside the kind, where the card's notch would say
  // it: for an ask so urgent it carries one.
  const urgencyText =
    urgencyWord && (urgency === "blocking" || urgency === "high")
      ? ASK_LINE_WORDS.urgency[urgency]
      : undefined;
  const turnHolder = askTurnHolder(displayedAsk, (threadQuery.data?.replies ?? []).at(-1));
  // The card's line of whose turn it is: after an ask-back the agent it waits on, in words, then
  // the person it is asked of as the control that hands it on; otherwise that control alone,
  // "Waiting on ‹you or a person›" (`AskHandOn`'s `framed`).
  const framedTurn =
    framed && displayedAsk.state === "open" ? (
      <AskHandOn
        ask={displayedAsk}
        assignee={ask.issue?.assignee ?? null}
        framed
        marks={marks}
        waitingOnAgent={
          turnHolder === null || turnHolder === "you" ? undefined : (
            <span
              // One line, cut with an ellipsis: an agent's name is a title that holds an issue
              // key, and wrapped it broke inside a word and inside the key (c-fixes row 25). A
              // box that clips holds its name's own link whole: under a finger that link takes
              // the vertical padding of its hit box (`styles.css`), which stands past a chip of
              // one line, and a link inside a sentence is exempt from that target (WCAG 2.5.8),
              // so inside this chip it takes the line's own height (c-fixes row 21, which reads
              // what each card cuts).
              className="min-w-0 truncate leading-6"
              data-one-line-name=""
              data-testid={`turn-${displayedAsk.id}`}
            >
              {`${ASK_LINE_WORDS.waiting_on} `}
              <AskAgent
                actor={turnHolder}
                agentNames={agentNames}
                inline
                marks={marks}
                // The card's word for a session with no title, in place of its short id
                // (`AgentName`). It is the word wherever a session is drawn, not the framed
                // card's alone: "A session with no title is never named by its id … The same
                // rule names a session everywhere" (the design's Part 2, 9.2 row 4, root R22;
                // step 9's review, fix 25).
                unnamedAs={ASK_CARD_WORDS.unnamed_agent}
              />
            </span>
          )
        }
      />
    ) : null;

  // Inside `NoTooltips` the actions are the page's: filled with the ink (`refusableLook`'s
  // `card`), or its header control's rule and muted words (`ON_PAGE`).
  const secondaryLook = tooltips
    ? `${borderDefault} ${textSecondaryOnSurface} ${cardHoverBorder}`
    : ON_PAGE.action;
  const answerLabel = changing ? ASK_FORM_WORDS.save_answer : ASK_FORM_WORDS.answer;
  /** What Answer says while it is busy: this body's own send, or an upload the draft is waiting
   *  on, which keeps the label while the picture lands. */
  const answerBusy = mutation.isPending
    ? changing
      ? ASK_FORM_WORDS.saving
      : ASK_FORM_WORDS.answering
    : uploading
      ? answerLabel
      : undefined;
  // What sends what the box holds, at the right end of the box's one line of controls: Ask
  // back, then Answer, the one filled control, at the far right (CR-8; critic v7's fault 2).
  // Each `RefusableButton` refuses the draft as it stands with its reason, as its accessible
  // description and, once the reader presses it or its Ctrl/Cmd+Enter, on a line under the box.
  // Every one of them is held while the form refuses (`held={refusing}`), and its own send in
  // flight and an upload the draft is waiting on hold it by `busy`. Each names the form it
  // sends, since the card stands them under the whole thread, outside the form the box is in
  // (`threadWithBox`, c-fixes row 12). Ask back instead is the exception its own comment names.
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
            mutation.isPending
              ? ASK_FORM_WORDS.answering
              : uploading
                ? ASK_FORM_WORDS.answer_anyway
                : undefined
          }
          form={answerFormId}
          held={refusing}
          look="card-secondary"
          onPress={() => sendAnswer(answerText)}
          onRefusedPress={refusedPress.anyway}
          refusal={answerRefusal}
          refusalShownBy={reasonId.anyway}
          wordsMark={marks?.pageChrome}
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
          {clarification.isPending ? ASK_FORM_WORDS.sending : ASK_FORM_WORDS.ask_back_instead}
        </button>
      </fieldset>
    ) : (
      <div className="flex items-center gap-2">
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
        ) : (
          <RefusableButton
            busy={
              clarification.isPending
                ? ASK_FORM_WORDS.sending
                : uploading
                  ? ASK_FORM_WORDS.ask_back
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
            {ASK_FORM_WORDS.ask_back}
          </RefusableButton>
        )}
        <RefusableButton
          busy={answerBusy}
          form={answerFormId}
          held={refusing}
          look="card"
          onRefusedPress={refusedPress.answer}
          refusal={answerRefusal}
          refusalShownBy={reasonId.answer}
          type="submit"
          wordsMark={marks?.pageChrome}
        >
          {answerLabel}
        </RefusableButton>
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
          busy={mutation.isPending ? ASK_FORM_WORDS.sending : undefined}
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
      </div>
    ) : (
      <div className="flex flex-wrap items-center gap-2">
        {/* The note box's third send, quiet and first in the row, with Approve the one filled
            control at its end: it posts what the box holds as a plain reply on the request and
            approves nothing, through the write a question back makes
            (`useAskAnswerForm`'s `clarification`, the same `postAskComment` the reply box under
            a settled ask sends). The open request draws one box (the accepted root R37), and
            before this send a reader with a question about the request could only approve or
            ask for changes to say it (step 9's review, fix 6; INFRA-6758's architect,
            2026-12-03). It refuses an empty box with its reason, as the sends beside it do. */}
        <RefusableButton
          busy={
            clarification.isPending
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
              {mutation.isPending ? ASK_APPROVAL_WORDS.approving : optionWords(option)}
            </button>
          )
        )}
      </div>
    );

  // The ask card's source line, a byline (the design's Part 2, 9.2 row 4; CR-4): the asker's
  // avatar at the card's content edge, their name with its live state, then "· asked ‹age›", on
  // one line of the one control height above the question, the open question's and a settled
  // record's alike. No other dot stands on it: the card's kind bullet is the head's work now
  // (`framed` below). The name stands on one line of its own and is cut with an ellipsis where
  // it does not fit, so it breaks neither inside a word nor inside the issue key a role's title
  // carries, and the "·" after it stands in one unbreakable run with the words on both sides of
  // it, so no line of it starts or ends with one (Part 5, 22.3). An ask with no author says
  // "asked" alone, with no avatar beside it.
  const sourceLine = (
    <div
      // The gap after the 20 px avatar is the named indent's 8 px, so the asker's name starts
      // on the same column as the kind's word in the head above it and as each reply's words
      // below it (the design's Part 5, 21.2 rule 1; the triage's item 33, which read the name
      // 4 px left of the kind's word).
      className={`flex min-h-7 min-w-0 items-center gap-2 text-xs ${tooltips ? textMutedOnSurface : ON_PAGE.quiet}`}
      data-ask-byline=""
    >
      {displayedAsk.author.id === "" ? null : (
        <AskAvatar actor={displayedAsk.author} tone={tooltips ? "main" : "page"} />
      )}
      {/* The words of the byline stand in one run inside it, so the line a reader - and a row
          that measures it - takes as the first line is the byline itself, which starts at the
          card's content edge where the avatar does. The run keeps one line at every width (the
          design's Part 2, 9.2 row 4: "one line above it for who asked, for whom and when"):
          the name gives up width, on that line, cut with an ellipsis, and the time, which may
          not shrink below its words (`min-w-fit`), stands beside it whole. A run that wrapped
          put "·" at the start of a line, which no line of the card may start on (Part 5,
          22.3), and broke the time into two lines ("just now" in the Dashboard's card at
          390 px). An agent's name is a session title of about sixty characters holding an
          issue key, and wrapped at its spaces it read as two names on a phone (c-fixes row 25,
          INFRA-6757's acceptance). The whole name stays in the chip's text, which is what a
          screen reader reads out. */}
      {/* The run draws the spaces its own words hold: a flex item drops the white space at its
          edges, which glued the line into "INFRA-1196· asked6 hours ago" (step 9's review,
          fix 2). `whitespace-pre` keeps them, so each space is the one the words read with and
          costs the line no more than it (a gap of its own cost the name its last letters in
          the Dashboard's card at 390 px, `ask-body-today.e2e.ts`'s name row). */}
      <span className="inline-flex min-w-0 items-baseline">
        {displayedAsk.author.id === "" ? null : (
          // `data-byline-name`: the asker's name is the link to its live view, which takes the
          // 44 px press square under a finger (`styles.css`).
          <span
            className="min-w-0 truncate leading-6 font-medium"
            data-byline-name=""
            data-one-line-name=""
          >
            <AskAgent
              actor={displayedAsk.author}
              agentNames={agentNames}
              inline
              markAfterName
              marks={marks}
              oneLine
              unnamedAs={ASK_CARD_WORDS.unnamed_agent}
            />
          </span>
        )}
        {/* The dot and "asked" are the page speaking, and the run holds nothing of an
            author's, so the mark stands on the run itself (R21; `ask-text.tsx`'s `ownPart`
            says why a dot takes no mark of its own). */}
        <span className="whitespace-pre" {...marks?.pageChrome}>
          {displayedAsk.author.id === "" ? null : " · "}
          {`${ASK_LINE_WORDS.asked} `}
        </span>
        <Timestamp at={displayedAsk.created_at} className="min-w-fit" />
      </span>
    </div>
  );
  // What the card holds under the question in either state: the record and the document.
  const held = (
    <>
      {record === undefined ? null : <div className="mt-4">{record}</div>}
      {documentPanel === undefined ? null : <div className="mt-4">{documentPanel}</div>}
    </>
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
          marks={marks}
          onChangeAnswer={canChangeAnswer && record === undefined ? startChanging : undefined}
          palette={palette}
          pictureRuns={pictureRuns}
          renderText={renderText}
          sourceLine={framed ? sourceLine : undefined}
        />
        {unsentAnswer === "" ? null : (
          <UnsentBox
            className="mt-3"
            testId="ask-unsent-answer"
            text={unsentAnswer}
            why={ASK_CARD_WORDS.unsent_answer}
          />
        )}
        {answerFailure === null ? null : (
          <QueryError
            message={
              // This branch offers no Retry: the question has closed, so an answer the reader
              // stopped is said with what the body shows in place of its form.
              mutation.error instanceof SendStoppedError
                ? stoppedWriteNote(
                    ASK_FORM_WORDS.stopped.answer,
                    ASK_FORM_WORDS.stopped.answer_done,
                    {
                      anew: ASK_FORM_WORDS.stopped.closed,
                    }
                  )
                : answerFailure.message
            }
          />
        )}
        {/* The document the card holds stands under the record as it stands under an open
            question (the design's Part 2, 9.6 row 3): a decision block's ask keeps its document
            on the screen once it is answered, which is where its Reply thread reads it
            (`inbox/ThreadPane.tsx`). */}
        {held}
      </>
    );
  }

  // Who asked: a session's name as the caller's control where the caller hands one (the card's
  // toggle of its copy handles), else the agent alone. The asker's control keeps its name and
  // opens what the caller folds behind it; the component's live link sits beside it, outside the
  // control. `whitespace-pre` keeps the space before an attribution suffix, which a flex item
  // would drop, and keeps the name on one line, which `askerName` cuts with an ellipsis where
  // it does not fit (c-fixes row 25).
  const asker =
    sessionAuthor === undefined || askerControl === undefined ? (
      askerName(
        displayedAsk.author.id === "" ? (
          ownWords(marks, ASK_LINE_WORDS.asked)
        ) : (
          <AskAgent actor={displayedAsk.author} agentNames={agentNames} marks={marks} />
        )
      )
    ) : agentNames === "live" ? (
      <AgentName
        actor={sessionAuthor}
        className="flex min-w-0 items-center whitespace-pre"
        control={(name) => askerControl(askerName(name))}
        kind="control"
      />
    ) : (
      askerControl(askerName(authored(marks, agentText.label(sessionAuthor))))
    );
  // The first line: an approval request's mark and the urgency word a caller asked for beside the
  // kind, the kind in its colour (the new page's tag, `NodeRow.tsx`'s `RowMargin`), then who asked
  // and when. Above an open ask's words it stands on a line of its own, from the words' left edge
  // beside the bullet, so the words take the body's whole width at every width of the body
  // (dispatch://INFRA-6757/spec#b-r-source-line): beside the words it took up to three quarters
  // of the row and left the words the left half of the Inbox's card. Outside `NoTooltips` it is
  // one line, and the asker's name is what gives up width, cut with its tooltip; inside it no
  // title gives back what an ellipsis cut, and a name and an instant are values, which wrap. In a
  // body narrower than 32rem - the comments margin at its default 384 px, the Inbox's drawer, a
  // phone - each of its parts moves to a line of its own before it gives up width, the time
  // included: it moves under the asker's name rather than break the name (`askerName`). The rule
  // reads the body's own box (`@container/ask-body` on its root), never the window's. In a wider
  // body who asked and when keep one line: outside `NoTooltips` the time is held whole and the
  // asker's name gives up the width the time needs; inside, the time is a value that breaks
  // anywhere as the name does. Each word of the body's on it, and each
  // dot between two parts, carries the mark of the body's words on its own element
  // (`AskBodyProps.marks`); the line itself carries none.
  //
  // In a document's ask block the block's frame draws the question and its kind, so the line
  // holds who asked and when alone, at the right end of a row of its own, as before: up to three
  // quarters of the row, and under nothing in a body narrower than 32rem.
  const dot = ownPart(marks, <Dot />);
  const firstLine = framed ? (
    sourceLine
  ) : (
    <div
      className={`flex min-w-0 items-center gap-x-1.5 text-xs leading-6 @max-[32rem]/ask-body:flex-wrap ${inBlock ? "max-w-[75%] justify-end @max-[32rem]/ask-body:max-w-full @max-[32rem]/ask-body:basis-full @max-[32rem]/ask-body:justify-start" : ""} ${tooltips ? `${inBlock ? "shrink-0 " : ""}whitespace-nowrap ${textMutedOnSurface}` : `flex-wrap ${ON_PAGE.quiet}`}`}
    >
      {inBlock ? null : (
        <>
          {isApproval ? (
            <>
              <span className="shrink-0 font-semibold" {...marks?.pageChrome}>
                {ASK_APPROVAL_WORDS.requested}
              </span>
              {dot}
            </>
          ) : null}
          {urgencyText === undefined ? null : (
            <>
              <span className="shrink-0 font-semibold" {...marks?.pageChrome}>
                {urgencyText}
              </span>
              {dot}
            </>
          )}
          {/* The kind's word is the ask's own: an approval request's is "Approval requested",
              which stands at the head of this line, so "question" never stands beside it
              (c-fixes row 13; PreviewSmoke read "Approval requested · High · question" on
              Dashboard, dispatch://INFRA-1196/artifact/smoke-dashboard-kind-twice-1440-png). */}
          {isApproval ? null : (
            <>
              <span
                className={`shrink-0 font-semibold ${pageKindTag.question}`}
                {...marks?.pageChrome}
              >
                {ASK_LINE_WORDS.kind}
              </span>
              {dot}
            </>
          )}
        </>
      )}
      <span className="flex min-w-0 items-center gap-x-1.5 @max-[32rem]/ask-body:flex-wrap">
        {asker}
        {dot}
        <Timestamp at={displayedAsk.created_at} className={tooltips ? "shrink-0" : undefined} />
      </span>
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
            option={option}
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
  // "Reaches N" and Decline stood up to 1,806 px from Ask back and Answer. In the card the line
  // stands under the whole thread, so nothing of the body's stands between the box and the
  // newest reply the box is drawn next to in either thread order (c-fixes row 12); every other
  // surface draws it under the box, in the form, as it always stood.
  const answerControls = (
    <>
      {/* 12 px between the lines, not 8: a control is 36 px under a finger and its press square
          44 px, so two lines 8 px apart have their squares share a pixel, and a press at that
          pixel goes to whichever is drawn over the other (the audit's pairwise check in
          `e2e/header-ask-card.e2e.ts`; step 9's review). The gap along the line stays 8 px. */}
      <div
        className="flex flex-wrap items-center gap-x-2 gap-y-3 @min-[80rem]/ask-body:justify-end"
        data-ask-box-controls=""
      >
        {recipients}
        {/* The person's way out of a question they will not answer. An approval request draws
            none: it is answered with Approve or Request changes. */}
        {displayedAsk.state === "open" && displayedAsk.kind === "question" ? (
          <DeclineControl
            ask={displayedAsk}
            decline={decline}
            marks={marks}
            onDeclined={onAnswered}
            palette={palette}
          />
        ) : null}
        <div
          className="ml-auto flex items-center gap-2 @min-[80rem]/ask-body:ml-0"
          ref={setSendsInto}
        />
      </div>
      {answerFailure === null ? null : (
        <QueryError
          message={answerFailure.message}
          onRetry={answerFailure.retryable ? () => submitGuard.retryLast(mutation) : undefined}
          retrying={mutation.isPending}
        />
      )}
      {clarification.error === null ? null : (
        <QueryError
          message={clarificationFailure(clarification)}
          onRetry={() => submitGuard.retryLast(clarification)}
          retrying={clarification.isPending}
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
   *  The sends stand at the right end of the box's own line of controls, which the card stands
   *  under the whole thread (`answerControls`), so the area draws them into that line
   *  (`sendsInto`), as the reply box stands its Reply there (`AskThread`'s `sendInto`). */
  const answerArea = (
    <AskAnswerArea<AnswerRefusalName, string>
      actions={(state) => {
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
          label={
            reasonRequired
              ? ASK_FORM_WORDS.reason_required
              : isApproval
                ? ASK_FORM_WORDS.reason_label
                : ASK_FORM_WORDS.your_answer
          }
          labelHidden={!reasonRequired}
          pickerWords={REF_PICKER_ASK_ANSWER_WORDS}
          placeholder={answerPlaceholder}
          project={askDocumentProject(displayedAsk, askOwner)}
          writing={dispatchWritingBox("ask-answer", "ask-answer")}
        />
      )}
      // Ctrl/Cmd+Enter submits the form, which is Answer's (Save answer's) send.
      keySends="answer"
      onDraftChange={(text) => {
        setAnswerText(text);
        setQuestionChoice(false);
      }}
      readOnly={refusedWhileOut === true}
      reasonMark={marks?.pageChrome}
      // Every name the body's sends know, whichever pair is drawn: a reason that is null shows
      // no line, so the ones the other pair uses cost the body nothing. An approval in the card
      // sends the same write under its own word, "Reply" (`approvalActions`), so it draws that
      // send's refusal of an empty box under the one name the body knows it by.
      refusals={
        choiceShown
          ? { answer: null, anyway: answerRefusal, askBack: null }
          : {
              answer: answerRefusal,
              anyway: null,
              askBack: changing ? null : clarificationRefusal,
            }
      }
      // An approval's reason, which its pick asked for, stands under the box while it holds.
      shownAtOnce={reasonRequired ? ["answer"] : []}
      upload={upload}
      uploadDraft={ask.id}
      uploadOwner={uploadOwner}
    />
  );
  // The box the reader answers in: in a thread it is the box alone, which the thread stands next
  // to its newest reply (`threadWithBox`), and everywhere else the box with its controls under
  // it. Each send names the form (`form={answerFormId}`), so a press sends it from either place.
  const answerBox = (
    <form
      // In the thread the box stands next to the newest reply, with the thread's own step
      // between them and no margin of its own (c-fixes row 12). The form carries the mark of a
      // value, so it breaks anywhere and stays inside its line, as every value the page draws
      // does (R21).
      className={`max-w-full [overflow-wrap:anywhere] ${threadWithBox === undefined ? "mt-3 space-y-3" : "space-y-3"}`}
      id={answerFormId}
      // While the body refuses a submit sends nothing: inside `NoTooltips` a press of Answer,
      // or Enter in an option, still reaches it then (`refusing`).
      onSubmit={(event) => {
        if (refusing) event.preventDefault();
        else submit(event);
      }}
      ref={trackForm}
      {...marks?.authorText}
    >
      {framed ? null : optionList}
      {answerArea}
      {threadWithBox === undefined ? answerControls : null}
    </form>
  );
  const rest = (
    <>
      {inBlock ? (
        // The block's byline stands on the content edge, where every other line of the card
        // starts, never pushed to the right end: right-aligned it read as a signature apart
        // from the question (`doc-block-ask-linux1622-1440x900.png`; the design's Part 5, 21.2
        // rules 1 and 5). It follows the block's question, which is the document's own text.
        <div className="flex flex-wrap items-start justify-start gap-x-3">{firstLine}</div>
      ) : (
        <>
          {firstLine}
          {/* The question: 14/20 px in the ink, the one size, weight and colour it is drawn in
              in every state, settled as well as open (`AskCompletionCard`'s
              `RECORD_QUESTION`; CR-2). Its words are the asker's, so inside `NoTooltips` they
              carry the page's mark of a value (R21). */}
          <div
            className={`min-w-0 text-sm leading-5 [overflow-wrap:anywhere] ${tooltips ? textPrimaryOnSurface : ON_PAGE.ink}`}
            data-ask-question=""
            data-testid={questionTestId}
            {...marks?.authorText}
          >
            {renderText({
              markdown: displayedAsk.question,
              pictureRuns,
              source,
              surface: "ask-card-question",
              tree: displayedAsk.question_tree,
            })}
          </div>
        </>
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
          follows. */}
      {approvalState === undefined ? null : <div className="mt-2">{approvalState}</div>}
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
      {/* Whose turn it is, the one part of the ask's provenance a reader acts on, on its own line
          under the question. An agent's name is what gives up width: one line, cut with an
          ellipsis, inside `NoTooltips` as well as outside it, since a name wrapped inside its
          chip broke inside a word and inside an issue key (c-fixes row 25). The card draws it
          under its thread instead (`framedTurn`). */}
      {framed || turnHolder === null ? null : (
        <p className={`mt-1.5 flex min-w-0 text-xs${tooltips ? " whitespace-nowrap" : ""}`}>
          <span
            className={`${turnHolder === "you" ? "shrink-0" : "min-w-0 truncate"} font-semibold ${tooltips ? textSecondaryOnSurface : ON_PAGE.muted}`}
            data-testid={`turn-${displayedAsk.id}`}
            {...marks?.pageChrome}
          >
            {`${ASK_LINE_WORDS.waiting_on} `}
            {turnHolder === "you" ? (
              ASK_LINE_WORDS.you
            ) : (
              <AskAgent actor={turnHolder} agentNames={agentNames} inline marks={marks} />
            )}
          </span>
        </p>
      )}
      {/* Whose question it is now, and the one control that hands it to somebody else. An
          ask that is not open waits on nobody, so it has none: a body whose ask is answered,
          resolved or withdrawn draws its record instead, and the one case that reaches here
          is a reader changing the answer of a closed ask. The ask is the fresher read and
          the issue is the caller's own: only an Inbox row carries one, and the ask reads
          do not. */}
      {!framed && displayedAsk.state === "open" ? (
        <AskHandOn ask={displayedAsk} assignee={ask.issue?.assignee ?? null} marks={marks} />
      ) : null}
      {askChanged ? (
        <p
          className={`mt-3 text-sm font-medium ${tooltips ? inlineWarningText : ON_PAGE.warning}`}
          {...marks?.pageChrome}
        >
          {ASK_FORM_WORDS.changed}
        </p>
      ) : null}
      {/* The card's order, top to bottom: the question, its options, the document the card
          holds where it holds one, then the thread with the answer box standing next to its
          newest reply - under the replies in Oldest first, over them in Newest first - and the
          controls that send it under the whole thread (c-fixes row 12, the owner's finding of
          2026-11-30 15:58Z, which replaces rows 8 and 10 of the design's Part 4, 9.2). Whose
          turn it is stands over the thread, so nothing of the body's stands between the box and
          that reply. An approval in the card draws no option list: Approve and the request for
          changes are its options, with its note box (`approvalActions`). Every other surface
          draws the options at the head of the form, as it always did. */}
      {framed && !isApproval && optionList !== null ? (
        <div className="mt-3">{optionList}</div>
      ) : null}
      {held}
      {framedTurn}
      {/* The thread stands at the card's own level, with its own space above it, so what it
          pins at the foot of the column (`inbox/AskThread.tsx`'s `pinAnswer`) sticks over the
          whole card and not over the thread's own box alone. */}
      {threadWithBox === undefined ? answerBox : threadWithBox(answerBox, answerControls)}
    </>
  );

  // The root is the size container the first line reads (`firstLine`). Every caller draws it
  // as a block as wide as the box it gives the body, so the inline-size containment a container
  // takes - its own content no longer widens it - takes no width from the body.
  return (
    <div className="@container/ask-body" data-ask-answering="" data-ask-body="">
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
