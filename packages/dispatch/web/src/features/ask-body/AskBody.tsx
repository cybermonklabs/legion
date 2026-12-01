import { dispatchWritingBox } from "@legion/contracts";
import { type MutationKey, useQuery } from "@tanstack/react-query";
import { type ReactNode, useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";

import type { ArtifactOwner, DeclineAskInput, WriteBounds } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import type { Ask, AskRewriteAnswer } from "../../api/types";
import { firstFocusableIn } from "../../components/focus-place";
import { QueryError } from "../../components/QueryError";
import { Dot, KindBullet } from "../../components/RowMarks";
import { useTooltips } from "../../components/tooltips";
import { submitOnModifiedEnter } from "../../hooks/submitOnModifiedEnter";
import {
  askQuestionProse,
  borderDefault,
  cardHoverBorder,
  focusBorder,
  growingField,
  inlineWarningText,
  linkHoverText,
  linkText,
  pageHairBorder,
  pageInkFill,
  pageInkText,
  pageKindBullet,
  pageKindTag,
  pageLineBorder,
  pageMutedText,
  pagePaperBg,
  pageQuietText,
  pageStateText,
  primaryButtonBg,
  primaryButtonDisabled,
  primaryButtonEnabledHoverBg,
  textMutedOnSurface,
  textPrimaryOnSurface,
  textSecondaryOnSurface,
} from "../../theme/classes";
import { DraftUploadStatus } from "../artifacts/ArtifactUpload";
import type { AgentNames } from "../conversation/CachedAuthor";
import { MentionField, type MentionFieldHandle } from "../conversation/MentionField";
import { UnsentBox } from "../inbox/AskThread";
import type { OwnedAsk } from "../inbox/ask-name";
import { originalOption } from "../inbox/ask-rewrite";
import { askTurnHolder } from "../inbox/ask-turn";
import { askUrgency } from "../inbox/ask-urgency";
import { useBlockQuestion } from "../inbox/block-question";
import { RewriteBadge } from "../inbox/RewriteBadge";
import { handOffFocus, useAnswerFormFocus } from "../inbox/useAnswerFormFocus";
import type { AskAnswerForm } from "../inbox/useAskAnswerForm";
import { REF_PICKER_ASK_ANSWER_WORDS } from "../refs/ref-picker";
import { Timestamp } from "../refs/Timestamp";
import { textSourceOf } from "../refs/text-references";
import type { DwellRef } from "../shell/useDwell";
import type { QuoteRef } from "../threads/quote-reply";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { stoppedNote } from "../writes/useKeyedWrite";
import { AskAnchorHeader } from "./AskAnchorLink";
import { AskApprovalLink } from "./AskApprovalLink";
import { AskAsker } from "./AskAsker";
import { AskBlockLink } from "./AskBlockLink";
import { AskCompletionCard, type AskFrame, OrphanedAnchorNotice } from "./AskCompletionCard";
import { AskChoiceRow } from "./AskOptionRow";
import { AskTurnLine } from "./AskTurnLine";
import {
  ASK_APPROVAL_WORDS,
  ASK_CARD_WORDS,
  ASK_FORM_WORDS,
  ASK_LINE_WORDS,
} from "./ask-body-words";
import { type AskPalette, type AskTextRenderer, ownPart, type TextMarks } from "./ask-text";
import { DeclineControl } from "./DeclineControl";
import { EarlierApproval } from "./EarlierApproval";
import { useAnswerQuote } from "./useAnswerQuote";
import { useAskCardMenu } from "./useAskCardMenu";
import { useAskCardScope } from "./useAskCardScope";
import { useAskRewrite } from "./useAskRewrite";

/**
 * Each colour the body's own elements draw inside `NoTooltips`, the new issue page's, by the
 * role `main`'s colour has: the question is the ink, what a reader acts on the muted grey, what
 * qualifies it the quiet grey, a link the ink, and a question that changed under the reader the
 * page's warning, its waiting orange; the answer box is the page's field, which keeps `main`'s
 * focus rule, the application's one focus indicator; Ask back instead is filled with the ink, as
 * the page's one filled control is, and the other actions are its header control's rule and
 * muted words. Who asked and its popover (`AskAsker`) and whose turn the ask is (`AskTurnLine`)
 * draw by the same rule from tables of their own. What the body's other children draw is
 * theirs: the split button, the options, the earlier approval, the anchor,
 * Decline to answer and the record in the palette the host hands them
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
  field: `${pageHairBorder} ${pagePaperBg} ${pageInkText} placeholder:text-page-quiet ${focusBorder}`,
  filled: `${pageInkFill} refused:cursor-not-allowed refused:bg-page-hair refused:text-page-muted`,
  ink: pageInkText,
  link: pageInkText,
  muted: pageMutedText,
  prose:
    "[&_p]:my-0 [&_p+p]:mt-2 [&_p:not(:first-child)]:text-sm [&_p:not(:first-child)]:leading-6 [&_p:not(:first-child)]:font-normal [&_p:not(:first-child)]:text-page-muted",
  quiet: pageQuietText,
  warning: pageStateText.waiting,
} as const;

/** The project of the document an ask was asked on: the Inbox row's `document`, else the
 *  caller's `owner`, else the document the ask is anchored to. */
function askDocumentProject(
  ask: OwnedAsk,
  displayedAsk: Ask,
  owner: { project: string; slug: string } | undefined
): string | undefined {
  return (ask.document ?? owner ?? displayedAsk.anchor_artifact)?.project;
}

/** Where a file pasted or dropped into the answer, or into a reply under the ask, goes: the
 *  ask's issue, or the project of the document it was asked on (`askDocumentProject`).
 *  `document` is the Inbox row's: the ask read carries no owner, so the fresher `displayedAsk`
 *  cannot name it. */
export function askUploadOwner(
  ask: OwnedAsk,
  displayedAsk: Ask,
  owner: { project: string; slug: string } | undefined
): ArtifactOwner | undefined {
  const documentProject = askDocumentProject(ask, displayedAsk, owner);
  return displayedAsk.issue_key !== null
    ? { issue: displayedAsk.issue_key }
    : documentProject === undefined
      ? undefined
      : { project: documentProject };
}

/** Whether the form's answer box takes a Quote reply (INFRA-3231's R7): an open question's, and
 *  an answered one's while the reader changes the answer, while neither its answer nor its
 *  question back is out. A decision block's, like every other text inside a document, takes
 *  none. The body's own question and options quote into it, and so do the texts its caller draws
 *  around it, its thread's replies (`AskBodyProps.quote`). */
export function answerTakesQuote(form: AskAnswerForm, frame: AskFrame): boolean {
  return (
    form.completed === null &&
    form.displayedAsk.state !== "resolved" &&
    frame !== "block" &&
    !form.mutation.isPending &&
    !form.clarification.isPending
  );
}

export interface AskBodyProps {
  /** How the body names agents (`ask-agent.tsx`): `live` on today's surfaces and in the Inbox. */
  agentNames: AgentNames;
  /** The document whose earlier version an orphaned anchor's "View original text" opens. */
  artifactSlug?: string;
  /** The ask as the caller holds it. An Inbox row's carries its document and its issue's
   *  assignee, which no read of the ask does; what the body draws is the form's fresher
   *  `displayedAsk`. */
  ask: OwnedAsk;
  decline: (id: string, input: DeclineAskInput, bounds: WriteBounds) => Promise<Ask>;
  /** Whether an approval ask's label also links its document and version
   *  (`AskCardProps.documentLink`). */
  documentLink: boolean;
  /** The ask's form, `useAskAnswerForm`'s answer: every state the body draws is its own. */
  form: AskAnswerForm;
  /** `block`: the body sits inside its decision block, which draws the question and the kind
   *  (`AskCardProps.frame`). */
  frame: AskFrame;
  /** What the caller draws at the end of the body's first line, after who asked and when: the
   *  card's copy of the ask's reference (`AskCard`). In a decision block's header it stands at the
   *  header's right end. */
  lineEnd?: ReactNode;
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
  owner?: { project: string; slug: string };
  /** The palette the body's children and its settled record draw in (`AskPalette`): the
   *  options, the earlier approval, the anchor's link and quote, Decline to answer and its
   *  dialog, and the record. The body's own elements take the page's colours inside
   *  `NoTooltips` whatever the host hands (`ON_PAGE`), so today's Dashboard, which is drawn
   *  there, keeps `main`'s children while the new page's Dashboard and Threads' opened record
   *  (`issue-page/threads/ThreadRecord.tsx`, through `DashboardAskBody`) hand `page` and draw
   *  every element of the body in the page's colours (dispatch://INFRA-3940 R13). The other
   *  hosts hand none, so every other surface draws the elements it always drew. */
  palette?: AskPalette;
  /** Where the caller's texts around the body quote to (INFRA-3231's R7,
   *  `threads/quote-reply.ts`): `answer` names the body's answer box, which takes a quote handed
   *  under that name (`quoteInto`) - of a reply in the open ask's thread the caller draws - as it
   *  takes one of its own question and options; `record` is the settled record as a text of Quote
   *  reply, which the caller says a quote of goes into its thread's reply box. Without it the
   *  question and options still quote into the answer box, and the record quotes nowhere. */
  quote?: { readonly answer: MutationKey; readonly record: QuoteRef };
  /** A decision block's header, where the body draws its first line - who asked, when, the
   *  rewrite's badge and, at the header's right end, `lineEnd` - above the document's text
   *  (`frame="block"`): null while the block has not mounted it yet. A block host that hands none
   *  gets the line in the body. */
  provenanceSlot?: HTMLElement | null;
  /** The caller's renderer of every text of the ask the body draws (R17, `AskText`): the
   *  question, the options' labels and descriptions, and in the record the answer, the earlier
   *  answers, the reason a question was closed and the question's earlier wordings. */
  renderText: AskTextRenderer;
  /** Rewrite's write (`ask-writes.ts`'s `rewriteAsk`): the card's menu and its `r` press it. */
  rewrite: (id: string, bounds: WriteBounds) => Promise<AskRewriteAnswer>;
  /** Whether the body draws, beside the ask's kind at the right end of the first line, the words
   *  a card leaves out (INFRA-3231's R7): the ask's urgency word ("Blocking", "High"), where an
   *  urgency so high carries one (R17), and an approval request's mark. Dashboard sets it, where
   *  no card stands around the body. Off, the body draws neither: the card's coloured edge keeps
   *  the urgency, its name says it to a screen reader, and an approval request's question begins
   *  "Approve" and names its document. */
  kindWords: boolean;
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
 * bullet in the question's colour, then the question's words, with the kind, who asked, when and
 * the rewrite's badge at the right end of their first line, or under the words in a body
 * narrower than 32rem (`firstLineEnd`), and under the words everything else the body draws. In
 * a document's ask block the block's frame draws the question and its kind, so the body draws
 * neither, and no bullet; its first line keeps who asked and when, in the block's header where
 * the block hands one (`provenanceSlot`). The answer box always stands in place under the
 * options, with the card's split button under it (INFRA-3231's R7): Answer, and a menu of the
 * card's other actions - Rewrite, Ask back, Hand this question to…, Decline to answer and Define
 * selected words - which the card's keys press too (`inbox/ask-card-keys.ts`). The asker's
 * name opens a popover of the session's copy handles and of every session the answer reaches
 * (`AskRecipients`).
 *
 * It sends no request of its own until the reader presses or reaches for a control (Rewrite,
 * Define, Show diff, Hand this question to…, the asker's popover), but the read of a decision
 * block's question where the body draws it outside its block (`useBlockQuestion`): it draws from
 * the ask its caller hands it and the form (`useAskAnswerForm`). The caller draws what its
 * surface alone draws - the card's frame and notch, the edit history, the references and the
 * thread - above the body or below it, never between its parts.
 */
export function AskBody({
  agentNames,
  artifactSlug,
  ask,
  decline,
  documentLink,
  form,
  frame,
  kindWords,
  lineEnd,
  markRecord,
  marks,
  onAnswered,
  owner,
  palette = "main",
  provenanceSlot,
  quote,
  renderText,
  rewrite,
}: AskBodyProps): ReactNode {
  // Every state the body draws is the form's, which lives as long as the form does: the card
  // draws one body for the form and another for its record, and each draws what the one before it
  // left. The body holds nothing of its own but its handles on the elements it draws.
  const {
    answerFailure,
    answerFieldId,
    answerPlaceholder,
    answers,
    answerText,
    askChanged,
    cannotAnswer,
    canChangeAnswer,
    cancelChanging,
    changing,
    choiceShown,
    clarification,
    completed,
    disabledWhileOut,
    displayedAsk,
    edits,
    formRefusal,
    isApproval,
    mutation,
    otherSelected,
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
    submitHint,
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
  const uploadOwner = askUploadOwner(ask, displayedAsk, owner);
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
    takeFormRefusalFocus,
  });
  // The change form takes the press's focus once, after its controls enter the page.
  useLayoutEffect(() => {
    const node = formRef.current;
    if (changing && node !== null && takeChangeFocus()) {
      firstFocusableIn(node, () => true)?.focus();
    }
  }, [changing, formRef, takeChangeFocus]);
  const tooltips = useTooltips();
  const holdsFocus = !tooltips;
  // Ask back instead takes the focus as it is drawn. Outside `NoTooltips` its callback is a new
  // one at each render, which focuses it again at each render, as on `main`. Inside it is this
  // one callback, stable across renders as the form's callback ref (`useAnswerFormFocus`) is,
  // which focuses it once: a focus taken at each render would move the reader's focus while a
  // write is out - from Answer with it anyway, say, whose answer is out. The choice leaves the
  // page, and the button with it, as the clarification lands outside `NoTooltips`, and inside
  // once the ask is read again after it; a focus the button still holds then goes where the
  // form's own hand-off puts it, not to the body.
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
  const submitHintId = `${answerFieldId}-hint`;
  const urgency = askUrgency(displayedAsk.urgency);
  // The urgency word a caller asked for stands beside the kind, where no card's coloured edge
  // keeps it: for an ask so urgent it carries one.
  const urgencyText =
    kindWords && (urgency === "blocking" || urgency === "high")
      ? ASK_LINE_WORDS.urgency[urgency]
      : undefined;
  const turnHolder = askTurnHolder(displayedAsk, (threadQuery.data?.replies ?? []).at(-1));
  const viewer = useQuery(whoAmIQuery()).data?.login;
  // The root while the body draws an ask to answer: the element the card's actions are kept by
  // (`registerAskCard`), inside the card around it where one stands, which its keys act in.
  const [root, setRoot] = useState<HTMLDivElement | null>(null);
  // The asker's chevron opens a popover: the session's handles and whom the answer reaches.
  const [askerOpen, setAskerOpen] = useState(false);
  // The reader's Rewrite, the rewrite the body shows, and which wording it shows.
  const rewriting = useAskRewrite({
    ask: displayedAsk,
    inBlock,
    isApproval,
    questionLabel,
    rewrite,
    root,
  });
  const { original } = rewriting;
  // A decision block's question as its document holds it, with the marks the ask's own plain
  // question leaves out; the body draws it wherever it is not the block itself.
  const blockQuestion = useBlockQuestion(inBlock ? {} : displayedAsk);
  // The split button, and the card's other actions behind its chevron and on the card's keys:
  // Rewrite, Ask back, Hand this question to, Decline to answer and Define.
  const menu = useAskCardMenu({
    answerFieldRef,
    assignee: ask.issue?.assignee ?? null,
    form,
    formRef,
    marks,
    rewriting,
    root,
    submitHintId,
    uploading,
  });
  // Quote reply into the answer box: of the question and the options, and of the texts the
  // caller draws around the body (`AskBodyProps.quote`).
  useAnswerQuote({
    actionsRef: menu.actionsRef,
    answerFieldRef,
    define: menu.define,
    form,
    name: quote?.answer,
    root,
    takesAnswer: answerTakesQuote(form, frame),
  });
  const keyRoot = useAskCardScope(root, menu.actions);

  // Inside `NoTooltips` the actions are the page's (`ON_PAGE`): filled with the ink, or its
  // header control's rule and muted words.
  const filledLook = tooltips
    ? `${primaryButtonBg} ${primaryButtonEnabledHoverBg} ${primaryButtonDisabled}`
    : ON_PAGE.filled;
  const secondaryLook = tooltips
    ? `${borderDefault} ${textSecondaryOnSurface} ${cardHoverBorder}`
    : ON_PAGE.action;
  const answerField = (
    <>
      {/* Inside `NoTooltips` the box is the page's (`ON_PAGE.field`), with its label in the page's
          words, and while the body refuses it is `readOnly` rather than
          `disabled`, and takes no Ctrl+Enter, paste or drop (`refusing`). Outside it is
          `disabled` while the write is out, as on `main`. The Inbox's Enter puts the caret in the
          box by its `data-ask-answer` (`askAnswer`), as its 1 to 9 find an option by
          `data-ask-option` (`Inbox.tsx`). It grows with its text up to half the window
          (`growingField`), so a reason that Dispatch wrote after a form refusal shows whole and
          Answer stays on the screen. */}
      <MentionField
        askAnswer={true}
        askingBack={menu.askingBack}
        body={answerText}
        className={`font-normal ${growingField}`}
        disabled={disabledWhileOut}
        fieldClassName={tooltips ? undefined : ON_PAGE.field}
        fieldRef={answerFieldRef}
        issueKey={displayedAsk.issue_key ?? undefined}
        label={
          reasonRequired
            ? ASK_FORM_WORDS.reason_required
            : isApproval
              ? ASK_FORM_WORDS.reason_label
              : ASK_FORM_WORDS.your_answer
        }
        labelClassName={tooltips ? undefined : `block text-sm font-medium ${ON_PAGE.muted}`}
        labelHidden={!reasonRequired}
        onChange={(change) => {
          setAnswerText(change.body);
          setQuestionChoice(false);
        }}
        onDrop={
          uploadOwner === undefined
            ? undefined
            : (event) => {
                if (!refusing) upload.drop(event, uploadOwner, ask.id);
              }
        }
        onKeyDown={(event) => {
          // Escape takes a box asking back to answering again (the card's `stop-asking-back`).
          if (event.key === "Escape" && menu.askingBack) {
            event.preventDefault();
            menu.stopAskingBack();
            return;
          }
          submitOnModifiedEnter(event, { disabled: uploading || refusing });
        }}
        onPaste={
          uploadOwner === undefined
            ? undefined
            : (event) => {
                if (!refusing) upload.paste(event, uploadOwner, ask.id);
              }
        }
        pickerWords={REF_PICKER_ASK_ANSWER_WORDS}
        placeholder={menu.askingBack ? ASK_FORM_WORDS.placeholder.ask_back : answerPlaceholder}
        project={askDocumentProject(ask, displayedAsk, owner)}
        readOnly={holdsFocus && refusing}
        rows={2}
        writing={dispatchWritingBox("ask-answer", "ask-answer")}
      />
      <DraftUploadStatus upload={upload} />
    </>
  );
  // A change of a recorded answer is saved with Save answer alone, as on the Answers page: a
  // Rewrite of an answered ask is refused, and the card's other actions are an open ask's. An
  // open ask's action is the split button's, Answer, or Ask back while the reader asks a
  // question back, whose menu holds every other action of the card.
  const submitButton = changing ? (
    <button
      // While nothing can be sent it is `disabled` alone, on both sides of `NoTooltips`; while the
      // body refuses, that is read from the form as the refusal found it (`held`).
      aria-disabled={cannotAnswer || uploading ? undefined : refusedWhileOut}
      aria-describedby={submitHint === undefined ? undefined : submitHintId}
      className={`min-h-11 rounded-lg px-3 py-2 text-sm font-semibold ${filledLook}`}
      disabled={cannotAnswer || disabledWhileOut || uploading}
      title={tooltips ? submitHint : undefined}
      type="submit"
      {...marks?.pageChrome}
    >
      {mutation.isPending ? ASK_FORM_WORDS.saving : ASK_FORM_WORDS.save_answer}
    </button>
  ) : (
    menu.splitButton
  );
  const submitHintNode =
    submitHint === undefined ? null : (
      <p
        className={`text-xs ${tooltips ? textMutedOnSurface : ON_PAGE.quiet}`}
        id={submitHintId}
        {...marks?.pageChrome}
      >
        {submitHint}
      </p>
    );
  const answerActions = choiceShown ? (
    <fieldset aria-label={ASK_FORM_WORDS.question_shaped} className="flex gap-2">
      <button
        aria-disabled={refusedWhileOut}
        className={`min-h-11 rounded-lg px-3 py-2 text-sm font-semibold ${filledLook}`}
        disabled={disabledWhileOut}
        onClick={() => {
          if (!refusing) sendClarification();
        }}
        ref={tooltips ? (node) => node?.focus() : focusAskBackInstead}
        type="button"
        {...marks?.pageChrome}
      >
        {clarification.isPending ? ASK_FORM_WORDS.sending : ASK_FORM_WORDS.ask_back_instead}
      </button>
      <button
        aria-disabled={refusedWhileOut}
        className={`min-h-11 rounded-lg border px-3 py-2 text-sm font-medium ${secondaryLook}`}
        disabled={disabledWhileOut}
        onClick={() => {
          if (!refusing) sendAnswer(answerText);
        }}
        type="button"
        {...marks?.pageChrome}
      >
        {ASK_FORM_WORDS.answer_anyway}
      </button>
    </fieldset>
  ) : (
    <div className="space-y-2">
      <div className="flex gap-2">
        {submitButton}
        {changing ? (
          <button
            aria-disabled={refusedWhileOut}
            className={`min-h-11 rounded-lg border px-3 py-2 text-sm font-medium ${secondaryLook}`}
            disabled={disabledWhileOut}
            onClick={() => {
              if (!refusing) cancelChanging();
            }}
            type="button"
            {...marks?.pageChrome}
          >
            {ASK_FORM_WORDS.cancel}
          </button>
        ) : null}
      </div>
      {submitHintNode}
    </div>
  );

  if (completed !== null) {
    return (
      <>
        <AskCompletionCard
          agentNames={agentNames}
          answers={answers}
          artifactSlug={artifactSlug}
          ask={completed}
          documentLink={documentLink}
          edits={edits}
          frame={frame}
          markRef={markRecord}
          onChangeAnswer={canChangeAnswer ? startChanging : undefined}
          palette={palette}
          quoteRef={quote?.record}
          renderText={renderText}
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
      </>
    );
  }

  // Who asked, and the popover its control opens (`AskAsker`), which the body keeps open or shut.
  const asker = (
    <AskAsker
      agentNames={agentNames}
      ask={displayedAsk}
      marks={marks}
      onOpenChange={setAskerOpen}
      open={askerOpen}
      thread={threadQuery.data}
    />
  );
  // What stands at the right end of the first line: an approval request's mark and the urgency
  // word a caller asked for beside the kind, the kind in its colour (the new page's tag,
  // `NodeRow.tsx`'s `RowMargin`), then who asked and when and what the caller ends the line with
  // (`lineEnd`). The rewrite's badge stands on a line of its own under that line, at its right,
  // so a badge takes no width from the words and none from the asker's name: a card with one
  // draws its words as wide as the same card without one. In a document's ask block the block's
  // frame draws the kind, so the line holds the rest alone, in the block's header where it hands
  // one (`provenanceSlot`), the badge after the time and `lineEnd` at the header's right end:
  // there the badge stays where it is when it swaps the wording in place, so it is pressed back
  // where it was pressed. Outside `NoTooltips` it is
  // one line, and the asker's name is what gives up width, cut with its tooltip; inside it no
  // title gives back what an ellipsis cut, and a name and an instant are values, which wrap. In a
  // body narrower than 32rem - the comments margin at its default 384 px, the Inbox's drawer, a
  // phone - the line stands under the words, in the same order from the left, and each of its
  // parts moves to a line of its own before it gives up width. The rule reads the body's own box
  // (`@container/ask-body` on its root), never the window's: at 1440 px the margin's body is
  // about 320 px wide, and beside the words there the line left them some 90 px, which broke a
  // word such as "troubleshooting" over two lines, and the asker's name a few letters. Beside the
  // words the line takes up to three quarters of the row, about 200 px for a kind, a short name
  // and a time, so a body of 32rem still leaves the words a column of some 270 px. Who asked and
  // when are one part, narrow and wide: the time never opens a line of its own. Outside
  // `NoTooltips` the time is held whole and the asker's name gives up the width the time needs
  // (`askerName` in `AskAsker.tsx` says how); inside, the time is a value that breaks anywhere
  // as the name does, and the part's one flex line keeps the two together. Each word of the
  // body's on it, and each dot between two parts, carries the mark of the body's words on its own
  // element (`AskBodyProps.marks`); the line itself carries none.
  const dot = ownPart(marks, <Dot />);
  const askedBy = (
    <span className="flex min-w-0 items-center gap-x-1.5">
      {asker}
      {dot}
      <Timestamp at={displayedAsk.created_at} className={tooltips ? "shrink-0" : undefined} />
    </span>
  );
  const badge = isApproval ? null : <RewriteBadge {...rewriting.badge} />;
  const inHeader = inBlock && provenanceSlot !== undefined;
  const firstLineEnd = inHeader ? (
    provenanceSlot === null ? null : (
      createPortal(
        <>
          <span aria-hidden="true">·</span>
          {askedBy}
          {badge}
          {lineEnd === undefined ? null : (
            <span className="ml-auto flex items-center">{lineEnd}</span>
          )}
        </>,
        provenanceSlot
      )
    )
  ) : (
    <div
      className={`flex min-w-0 max-w-[75%] flex-col items-end text-xs leading-6 @max-[32rem]/ask-body:max-w-full @max-[32rem]/ask-body:basis-full @max-[32rem]/ask-body:items-start ${tooltips ? `shrink-0 ${textMutedOnSurface}` : ON_PAGE.quiet}`}
      // The card's own chrome, between the question and the options in the page's order: a quote
      // of words a drag selects across it leaves it out (`threads/selection-markdown.ts`), and a
      // screen reader reads it as before.
      data-quote-skip=""
    >
      <div
        className={`flex min-w-0 max-w-full items-center justify-end gap-x-1.5 @max-[32rem]/ask-body:flex-wrap @max-[32rem]/ask-body:justify-start ${tooltips ? "whitespace-nowrap" : "flex-wrap"}`}
      >
        {inBlock ? null : (
          <>
            {isApproval && kindWords ? (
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
            <span
              className={`shrink-0 font-semibold ${pageKindTag.question}`}
              {...marks?.pageChrome}
            >
              {ASK_LINE_WORDS.kind}
            </span>
            {dot}
          </>
        )}
        {askedBy}
        {lineEnd}
      </div>
      {badge}
    </div>
  );
  // The question's first paragraph, the decision, in the card's question type, and every
  // paragraph after it a step down (`askQuestionProse`), so the decision reads first.
  const questionClass = `text-[15px] leading-relaxed font-medium ${tooltips ? `${textPrimaryOnSurface} ${askQuestionProse}` : `${ON_PAGE.ink} ${ON_PAGE.prose}`}`;
  const rest = (
    <>
      {inHeader ? (
        firstLineEnd
      ) : (
        <div className="flex items-start justify-end gap-x-3 @max-[32rem]/ask-body:flex-wrap @max-[32rem]/ask-body:justify-start">
          {inBlock ? null : (
            <div
              className={`min-w-0 flex-1 @max-[32rem]/ask-body:basis-full ${questionClass}`}
              data-ask-question=""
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
          {firstLineEnd}
        </div>
      )}
      {/* The agent's wording in a decision block stands in place of the document's text, which
          the block hides while it does (`data-ask-original`); the document still holds the
          rewrite. */}
      {inBlock && original !== undefined ? (
        <div className={questionClass} data-ask-question="">
          {renderText({
            markdown: original.body,
            source,
            surface: "ask-card-question",
            tree: undefined,
          })}
        </div>
      ) : null}
      {isApproval && documentLink ? (
        <p className={`mt-1 text-sm ${tooltips ? `${linkText} ${linkHoverText}` : ON_PAGE.link}`}>
          <AskApprovalLink ask={displayedAsk} marks={marks} />
        </p>
      ) : null}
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
      {/* Whose turn it is where it is not the reader's own, and who last handed the question on
          (`AskTurnLine`). */}
      <AskTurnLine
        agentNames={agentNames}
        ask={displayedAsk}
        handOn={menu.handOn}
        marks={marks}
        turnHolder={turnHolder}
        viewer={viewer}
      />
      {askChanged ? (
        <p
          className={`mt-3 text-sm font-medium ${tooltips ? inlineWarningText : ON_PAGE.warning}`}
          {...marks?.pageChrome}
        >
          {ASK_FORM_WORDS.changed}
        </p>
      ) : null}
      {/* The options, and under them the answer box, which always stands in place. */}
      <form
        className="mt-3 space-y-3"
        // While the body refuses a submit sends nothing: inside `NoTooltips` a press of Answer,
        // or Enter in an option, still reaches it then (`refusing`). While the reader asks a
        // question back, the form's submit sends that question.
        onSubmit={(event) => {
          if (refusing) {
            event.preventDefault();
          } else if (menu.askingBack) {
            event.preventDefault();
            sendClarification();
          } else {
            submit(event);
          }
        }}
        ref={trackForm}
        {...marks?.authorText}
      >
        {(displayedAsk.options ?? []).length === 0 ? null : (
          // Inside `NoTooltips`, while the body refuses, the options are refused by their group's
          // `aria-disabled`, which ARIA passes to each option in it: an option row puts no
          // attribute of its own on its input (`AskChoiceRow`).
          <fieldset aria-disabled={refusedWhileOut} className="min-w-0 space-y-2">
            <legend className="sr-only" {...marks?.pageChrome}>
              {ASK_FORM_WORDS.options}
            </legend>
            {(displayedAsk.options ?? []).map((option) => (
              <AskChoiceRow
                checked={selected.includes(option.label)}
                disabled={disabledWhileOut}
                hotkey
                key={option.label}
                multiple={displayedAsk.multiple}
                name={`ask-${displayedAsk.id}`}
                onChange={() => {
                  if (refusing) return;
                  focusReasonOnShow.current = requiresReason(option.label);
                  selectRealOption(option.label);
                }}
                // The original wording keeps each option's label, which a rewrite never changes,
                // with the description the agent wrote, or none (`originalOption`).
                option={original === undefined ? option : originalOption(option, original)}
                palette={palette}
                renderText={renderText}
                source={source}
              />
            ))}
            {isApproval ? null : (
              <AskChoiceRow
                checked={otherSelected}
                disabled={disabledWhileOut}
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
        )}
        {answerField}
        {answerActions}
        {answerFailure === null ? null : (
          <QueryError
            message={answerFailure.message}
            onRetry={answerFailure.retryable ? () => submitGuard.retryLast(mutation) : undefined}
            retrying={mutation.isPending}
          />
        )}
        {clarification.isError ? (
          <QueryError
            message={
              // A question back the reader stopped may have been sent, and Retry makes that very
              // press again (`retryLast`).
              stoppedNote(
                clarification,
                ASK_FORM_WORDS.stopped.clarification,
                ASK_FORM_WORDS.stopped.clarification_done
              ) ?? ASK_FORM_WORDS.clarification_failed
            }
            onRetry={() => submitGuard.retryLast(clarification)}
            retrying={clarification.isPending}
          />
        ) : null}
      </form>
      {/* The person's way out of a question they will not answer, which the menu and `n` open.
          An approval request has none: it is answered with Approve or Request changes. */}
      {displayedAsk.state === "open" && displayedAsk.kind === "question" ? (
        <DeclineControl
          ask={displayedAsk}
          decline={decline}
          marks={marks}
          onDeclined={onAnswered}
          onOpenChange={menu.setDeclineOpen}
          open={menu.declineOpen}
          palette={palette}
        />
      ) : null}
      {menu.overlays}
    </>
  );

  // The root is the size container the first line reads (`firstLineEnd`). Every caller draws it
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
      ref={setRoot}
      tabIndex={root !== null && keyRoot === root ? -1 : undefined}
    >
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
        <p
          className={`mt-2 text-sm ${tooltips ? `${linkText} ${linkHoverText}` : ON_PAGE.link}`}
          {...marks?.pageChrome}
        >
          <AskBlockLink ask={displayedAsk} />
        </p>
      )}
      {inBlock ? (
        rest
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
