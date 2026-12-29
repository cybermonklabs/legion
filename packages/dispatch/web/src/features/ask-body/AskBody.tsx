import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { type MutationKey, useQuery } from "@tanstack/react-query";
import {
  type ComponentProps,
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { createPortal } from "react-dom";

import type { WriteBounds } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import type { Ask, AskRewriteAnswer } from "../../api/types";
import { DeclineIcon, dsGhostControl } from "../../components/design-controls";
import { ARM_ON_PRESS, firstFocusableIn } from "../../components/focus-place";
import { heldPress } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { UrgencyWord } from "../../components/list/urgency";
import { askUrgency } from "../../components/list/urgency-words";
import { QueryError } from "../../components/QueryError";
import { RefusableButton, refusableLook } from "../../components/RefusableButton";
import { Dot, KindBullet } from "../../components/RowMarks";
import { useTooltips } from "../../components/tooltips";
import { TIMING_ACTION } from "../../lib/timing-contract";
import { usePressCapture } from "../../lib/usePressCapture";
import {
  askQuestionProse,
  growingField,
  inlineWarningText,
  pageKindBullet,
  pageKindTag,
  pageStateText,
  primaryButtonDisabled,
  textPrimaryOnSurface,
} from "../../theme/classes";
import {
  badgeBlocking,
  card,
  linkHoverText,
  linkText,
  pageInkFill,
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
  primaryButtonBg,
  primaryButtonEnabledHoverBg,
  secondaryButton,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import type { AgentNames } from "../conversation/CachedAuthor";
import { MentionField } from "../conversation/MentionField";
import {
  type AskBlockSlots,
  type HostedAsk,
  HostedAskBlock,
  TYPED_BLOCK_TYPE_ATTRIBUTE,
} from "../doc/typed-block-drawing";
import { type AskAnswerActions, AskAnswerArea } from "../inbox/AskAnswerArea";
import { AskRecipients } from "../inbox/AskRecipients";
import { askDocumentProject, askUploadOwner, UnsentBox } from "../inbox/AskThread";
import { useAnswerDraft } from "../inbox/answer-drafts";
import { clarificationFailure } from "../inbox/answer-failure";
import { focusAnswerField } from "../inbox/answer-place";
import type { OwnedAsk } from "../inbox/ask-name";
import { originalOption } from "../inbox/ask-rewrite";
import { askTurnHolder } from "../inbox/ask-turn";
import { useBlockQuestion } from "../inbox/block-question";
import { ASK_OPTION_KEYS } from "../inbox/option-digits";
import { RewriteBadge, RewriteBadgeSizes } from "../inbox/RewriteBadge";
import { isIndefinite } from "../inbox/snooze";
import { handOffFocus, useAnswerFormFocus } from "../inbox/useAnswerFormFocus";
import { type AskAnswerForm, useAnswerWords } from "../inbox/useAskAnswerForm";
import { AgentName } from "../refs/AgentName";
import { REF_PICKER_ASK_ANSWER_WORDS } from "../refs/ref-picker";
import type { DocumentOwner } from "../refs/routes";
import { askTextSource } from "../refs/text-references";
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
import { AskHeader } from "./AskHeader";
import { AskChoiceRow } from "./AskOptionRow";
import { AskTurnLine } from "./AskTurnLine";
import { AskAgent, AskAvatar, BYLINE_NAME } from "./ask-agent";
import {
  ASK_APPROVAL_WORDS,
  ASK_CARD_WORDS,
  ASK_FORM_WORDS,
  ASK_LINE_WORDS,
  ASK_MENU_WORDS,
} from "./ask-body-words";
import { type AskPalette, type AskTextRenderer, ownPart, type TextMarks } from "./ask-text";
import { EarlierApproval } from "./EarlierApproval";
import { HeldFoot, ReplySent, useReplySent } from "./held-foot";
import { BlockInstructionsSlot, RewriteInstructionsBox } from "./RewriteInstructionsBox";
import { type AnswerQuote, useAnswerQuote } from "./useAnswerQuote";
import { useAskCardMenu } from "./useAskCardMenu";
import { useAskCardScope } from "./useAskCardScope";
import { useAskRewrite } from "./useAskRewrite";

const ON_PAGE = {
  action: `${pageLineBorder} ${pageMutedText}`,
  filled: `${pageInkFill} refused:cursor-not-allowed refused:bg-page-hair refused:text-page-muted`,
  ink: pageInkText,
  link: pageInkText,
  prose:
    "[&_p]:my-0 [&_p+p]:mt-2 [&_p:not(:first-child)]:text-sm [&_p:not(:first-child)]:leading-6 [&_p:not(:first-child)]:font-normal [&_p:not(:first-child)]:text-page-muted",
  warning: pageStateText.waiting,
} as const;

type AnswerRefusalName = "answer" | "anyway" | "askBack";

export function answerTakesQuote(form: AskAnswerForm, frame: AskFrame): boolean {
  return (
    form.completed === null &&
    form.displayedAsk.state !== "resolved" &&
    frame !== "block" &&
    !form.answerOut &&
    !form.questionBackOut
  );
}

function AnswerBox({
  children,
  quote,
}: {
  children: (text: string) => ReactNode;
  quote: Omit<AnswerQuote, "text">;
}): ReactNode {
  const text = useAnswerWords(quote.form.words);
  useAnswerQuote({ ...quote, text });
  return children(text);
}

const BYLINE_BADGE_BOX = "ml-1 flex h-(--byline-box) shrink-0 items-center";

function BylineWriteStatus({ status }: { status: AskBodyStatusLine }): ReactNode {
  const [open, setOpen] = useState(false);
  const description = useId();
  if (status.state === "pending" || status.state === "rewriting") {
    return (
      <span
        aria-label={status.message ?? (status.state === "pending" ? "Pending" : "Rewriting")}
        className="min-w-0 truncate"
        role="status"
        title={status.message}
      >
        {status.message ?? (status.state === "pending" ? "Pending…" : "Rewriting…")}
      </span>
    );
  }
  if (status.state === "failed") {
    const reason = status.message ?? "The write failed.";
    return (
      <span className="relative">
        <button
          aria-describedby={description}
          aria-expanded={open}
          className={`rounded-full border px-2 py-px text-xs leading-4 font-medium ${badgeBlocking.bg} ${badgeBlocking.text}`}
          onClick={() => setOpen(!open)}
          title={reason}
          type="button"
        >
          Write failed
        </button>
        <span
          aria-live="polite"
          className={
            open
              ? `absolute top-full right-0 z-50 block w-64 rounded-lg border p-3 whitespace-normal shadow-lg ${card}`
              : "sr-only"
          }
          id={description}
        >
          {reason}
          {open && status.onRetry !== undefined ? (
            <button className="ml-2 font-medium underline" onClick={status.onRetry} type="button">
              Retry
            </button>
          ) : null}
        </span>
      </span>
    );
  }
  if (status.onToggle === undefined) {
    return <span>{status.state === "original" ? "Original" : "Rewritten"}</span>;
  }
  return (
    <RewriteBadge
      onToggle={status.onToggle}
      rewrite={{ state: "rewritten" }}
      showingOriginal={status.state === "original"}
      toggleKey="w"
    />
  );
}

function AskByline({
  agentNames,
  author,
  at,
  marks,
  rewrite,
  status,
}: {
  agentNames: AgentNames;
  author: Ask["author"];
  at: string;
  marks?: TextMarks;
  rewrite?: ComponentProps<typeof RewriteBadge>;
  status?: AskBodyStatusLine;
}): ReactNode {
  const tooltips = useTooltips();
  const named =
    agentNames === "live" ? (
      <AgentName
        actor={author}
        className={`${BYLINE_NAME} ${tooltips ? "[&_a]:no-underline" : ""}`}
        inline
      />
    ) : (
      <AskAgent actor={author} agentNames={agentNames} inline marks={marks} />
    );
  return (
    <div
      className={`@container/ask-body grid min-h-(--byline-box) min-w-0 items-start gap-x-[8px] text-xs [--byline-box:1.75rem] max-md:[--byline-box:2.25rem] touch-floor:[--byline-box:44px] ${author.id === "" ? "grid-cols-1" : "grid-cols-[20px_minmax(0,1fr)]"} ${tooltips ? textSecondaryOnSurface : pageQuietText}`}
      data-ask-byline=""
      data-quote-skip=""
    >
      {author.id === "" ? null : (
        <span className="flex h-(--byline-box) items-center">
          <AskAvatar actor={author} />
        </span>
      )}
      <span
        className="flex min-h-(--byline-box) min-w-0 items-center gap-x-2 whitespace-nowrap @max-[24rem]/ask-body:gap-x-1"
        data-byline-line=""
      >
        {author.id === "" ? null : (
          <span className="flex min-w-0 items-center font-medium" data-byline-name="">
            {named}
          </span>
        )}
        <span
          className="grid shrink-0 items-center gap-x-2 *:col-start-1 *:row-start-1 md:flex @max-[24rem]/ask-body:gap-x-1"
          data-byline-when=""
        >
          <span className="flex items-center gap-x-2 max-md:[[data-byline-when]:has([data-byline-badge]:not(:empty))_&]:invisible @max-[24rem]/ask-body:gap-x-1">
            <span data-byline-asked="" {...marks?.pageChrome}>
              {author.id === "" ? null : (
                <span aria-hidden="true" className="mr-2 @max-[24rem]/ask-body:mr-1">
                  ·
                </span>
              )}
              {ASK_LINE_WORDS.asked}
            </span>
            <span data-byline-time="" {...marks?.authorText}>
              <Timestamp at={at} shortUnder={tooltips ? "ask-body" : undefined} />
            </span>
          </span>
          {status === undefined && rewrite === undefined ? null : (
            <span className="relative grid w-max" data-byline-badge-room="">
              <RewriteBadgeSizes box={BYLINE_BADGE_BOX} />
              <span
                className={`${BYLINE_BADGE_BOX} absolute inset-0 min-w-0 empty:hidden max-md:ml-0`}
                data-byline-badge=""
              >
                {status !== undefined ? (
                  <BylineWriteStatus status={status} />
                ) : rewrite === undefined ? null : (
                  <RewriteBadge {...rewrite} />
                )}
              </span>
            </span>
          )}
        </span>
      </span>
    </div>
  );
}

export interface AskBodyProps {
  agentNames: AgentNames;
  answerFirst?: boolean;
  artifactSlug?: string;
  ask: OwnedAsk;
  blockEnd?: ReactNode;
  bylineIn?: HTMLElement | null;
  approvalState?: ReactNode;
  approvalAwaits?: boolean;
  documentPanel?: ReactNode;
  documents?: ReactNode;
  approvalFoot?: (note: () => string) => ReactNode;
  holdsFoot?: boolean;
  framed?: boolean;
  questionTestId?: string;
  snoozedUntil?: string | null;
  statusLine?: AskBodyStatusLine;
  who?: { author: Ask["author"] };
  time?: { createdAt: string };

  documentLink: boolean;
  form: AskAnswerForm;
  frame: AskFrame;
  markRecord?: DwellRef;
  marks?: TextMarks;
  onAnswered?: (id: string) => void;
  owner?: DocumentOwner;
  palette?: AskPalette;
  quote?: { readonly answer: MutationKey; readonly record: QuoteRef };
  renderText: AskTextRenderer;
  rewrite: (id: string, bounds: WriteBounds, instructions?: string) => Promise<AskRewriteAnswer>;
  kindWords: boolean;
  showHighUrgency?: boolean;
  thread?: ReactNode;
}

export interface AskBodyStatusLine {
  state: "rewriting" | "rewritten" | "original" | "failed" | "pending";
  message?: string;
  onToggle?: () => void;
  onRetry?: () => void;
}

export function AskBody({
  agentNames,
  approvalAwaits = true,
  approvalState,
  answerFirst = false,
  artifactSlug,
  ask,
  blockEnd,
  bylineIn,
  documentPanel,
  documents,
  approvalFoot,
  holdsFoot = false,

  documentLink,
  form,
  frame,
  framed = false,
  kindWords,
  showHighUrgency = false,
  markRecord,
  marks,
  onAnswered,
  owner,
  palette = "main",
  quote,
  renderText,
  questionTestId,
  rewrite,
  snoozedUntil,
  statusLine,
  thread,
  time,
  who,
}: AskBodyProps): ReactNode {
  const {
    answerFailure,
    answerFieldRef,
    answerOut,
    answerPlaceholder,
    answerRefusal,
    answers,
    askChanged,
    askedBack,
    canChangeAnswer,
    cancelChanging,
    changing,
    choiceShown,
    clearChoice,
    clarification,
    clarificationRefusal,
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
    refusing,
    selectRealOption,
    changesRefusal,
    selected,
    sendAnswer,
    sendClarification,
    setQuestionChoice,
    sharedDraft,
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
    words,
  } = form;
  const answerWords = useAnswerDraft(displayedAsk.id);
  const replySent = useReplySent(
    useSyncExternalStore(answerWords.subscribe, answerWords.read),
    clarification.isSuccess ? clarification.submittedAt : 0,
    framed && holdsFoot
  );
  const boxPlaceholder =
    approvalFoot !== undefined && !reasonRequired
      ? ASK_FORM_WORDS.placeholder.note
      : answerPlaceholder;
  const blockId = displayedAsk.block_id;
  const inPlace = documentPanel !== undefined;
  const inBlock = frame === "block" || inPlace;
  const retriedNote = useRef<typeof mutation.kept>(undefined);
  useLayoutEffect(() => {
    if (mutation.kept !== undefined || !mutation.keptPending) retriedNote.current = undefined;
  });
  const keptAnswer = mutation.kept ?? (mutation.keptPending ? retriedNote.current : undefined);
  const source = askTextSource(displayedAsk);
  const askOwner = ask.document ?? owner;
  const uploadOwner = askUploadOwner(displayedAsk, askOwner);
  const uploading = upload.pending > 0;
  const askBackRefusedRef = useRef<(() => void) | undefined>(undefined);
  const answerPress = usePressCapture();
  const focusReasonOnShow = useRef(false);
  const focusOtherOnPick = useRef(false);
  useLayoutEffect(() => {
    if (!focusOtherOnPick.current) return;
    focusOtherOnPick.current = false;
    if (otherSelected) focusAnswerField(answerFieldRef.current?.textarea());
  });
  useEffect(() => {
    if (reasonRequired === reasonFieldShownBefore.current) return;
    reasonFieldShownBefore.current = reasonRequired;
    if (reasonRequired && focusReasonOnShow.current) {
      answerFieldRef.current?.textarea()?.focus();
    }
    focusReasonOnShow.current = false;
  }, [reasonRequired, reasonFieldShownBefore]);
  const optionsRef = useRef<HTMLFieldSetElement>(null);
  const formId = useId();
  const [formRef, trackForm] = useAnswerFormFocus({
    closedByReader,
    formRefusal,
    onFormAttached,
    pending: answerOut,
    takeFormRefusalFocus,
  });
  useLayoutEffect(() => {
    const node = formRef.current;
    if (changing && node !== null && takeChangeFocus()) {
      const options = optionsRef.current;
      const firstChoice = options === null ? null : firstFocusableIn(options, () => true);
      (firstChoice ?? firstFocusableIn(node, () => true))?.focus();
    }
  }, [changing, formRef, takeChangeFocus]);
  const tooltips = useTooltips();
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
  const urgency = askUrgency(displayedAsk.urgency);
  const drawsUrgencyWord =
    urgency === "high" ? kindWords || showHighUrgency : urgency === "blocking" && kindWords;
  const turnHolder = askTurnHolder(displayedAsk, (threadQuery.data?.replies ?? []).at(-1));
  const viewer = useQuery(whoAmIQuery()).data?.login;
  const [root, setRoot] = useState<HTMLDivElement | null>(null);
  const [blockSlots, setBlockSlots] = useState<AskBlockSlots | undefined>(undefined);
  const hostedAsk = useMemo<HostedAsk | null>(
    () => (inPlace && typeof blockId === "string" ? { blockId, onSlots: setBlockSlots } : null),
    [blockId, inPlace]
  );
  const placed = inPlace ? blockSlots : undefined;
  const [askerOpen, setAskerOpen] = useState(false);
  const rewriting = useAskRewrite({
    ask: displayedAsk,
    block: inBlock
      ? ((placed?.footer ?? root)?.closest(`[${TYPED_BLOCK_TYPE_ATTRIBUTE}="ask"]`) ?? null)
      : null,
    isApproval,
    questionLabel,
    rewrite,
    root,
  });
  const { draft, original } = rewriting;
  const boxSlot = useContext(BlockInstructionsSlot);
  const instructionsBox =
    rewriting.instructions === undefined ? null : (
      <RewriteInstructionsBox
        onClose={rewriting.instructions.close}
        onSend={rewriting.instructions.send}
        onTextChange={rewriting.instructions.setText}
        returnFocus={() => root?.querySelector<HTMLElement>("[data-ask-menu-button]")?.focus()}
        running={rewriting.instructions.running}
        selectAll={rewriting.instructions.selectAll}
        text={rewriting.instructions.text}
      />
    );
  const shownRewrite = rewriting.badge.rewrite;
  const ruleLine =
    isApproval ||
    rewriting.running ||
    shownRewrite?.instructions === undefined ||
    shownRewrite.reason === undefined ||
    (shownRewrite.state !== "failed" && shownRewrite.state !== "rewritten") ? null : (
      <p
        aria-hidden="true"
        className={`min-w-0 basis-full text-xs xl:hidden ${tooltips ? textSecondaryOnSurface : pageMutedText}`}
        data-ask-rewrite-rule=""
      >
        {shownRewrite.reason}
      </p>
    );
  const ownWording = draft ?? original?.body;
  const blockQuestion = useBlockQuestion(inBlock ? {} : displayedAsk);
  const menu = useAskCardMenu({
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
  const keyRoot = useAskCardScope(root, menu.actions, inInbox);

  const filledLook = tooltips
    ? `${primaryButtonBg} ${primaryButtonEnabledHoverBg} ${primaryButtonDisabled}`
    : ON_PAGE.filled;
  const answerBusy =
    refusing && answerOut
      ? ASK_FORM_WORDS.saving
      : uploading
        ? ASK_FORM_WORDS.save_answer
        : undefined;
  const answerActions = ({
    reasonId,
    refusedPress,
  }: AskAnswerActions<AnswerRefusalName>): ReactNode => {
    askBackRefusedRef.current = refusedPress.askBack;
    return choiceShown ? (
      <fieldset aria-label={ASK_FORM_WORDS.question_shaped} className="flex gap-2">
        <button
          {...heldPress(refusing, sendClarification)}
          className={`min-h-11 rounded-lg px-3 py-2 text-sm font-semibold ${filledLook}`}
          disabled={uploading}
          ref={focusAskBackInstead}
          type="button"
          {...marks?.pageChrome}
        >
          {questionBackOut ? ASK_FORM_WORDS.sending : ASK_FORM_WORDS.ask_back_instead}
        </button>
        <RefusableButton
          busy={
            refusing && answerOut
              ? ASK_FORM_WORDS.answering
              : uploading
                ? ASK_FORM_WORDS.answer_anyway
                : undefined
          }
          held={refusing}
          look="secondary"
          onPress={() => sendAnswer(words.read(), answerPress.take())}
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
      </fieldset>
    ) : changing ? (
      <div className="flex gap-2">
        <RefusableButton
          busy={answerBusy}
          className="min-h-11"
          held={refusing}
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
          {ASK_FORM_WORDS.save_answer}
        </RefusableButton>
        <button
          {...heldPress(refusing, cancelChanging)}
          className={
            tooltips
              ? secondaryButton
              : `min-h-11 rounded-lg border px-3 py-2 text-sm font-medium ${ON_PAGE.action}`
          }
          type="button"
          {...marks?.pageChrome}
        >
          {ASK_FORM_WORDS.cancel}
        </button>
      </div>
    ) : framed ? (
      <div className="flex flex-wrap items-center gap-x-2 gap-y-3" data-ask-box-controls="">
        <AskRecipients
          askId={displayedAsk.id}
          claimant={threadQuery.data?.claimant ?? null}
          disclosure
          followers={threadQuery.data?.followers ?? []}
          owner={displayedAsk}
          route={threadQuery.data?.route ?? null}
          routeHolder={threadQuery.data?.route_holder ?? null}
          routeStatus={threadQuery.data?.route_status ?? null}
        />
        {approvalFoot !== undefined || menu.openDecline === undefined ? null : (
          <button
            aria-label={ASK_MENU_WORDS.decline}
            className={`${dsGhostControl} ${tooltips ? textPrimaryOnSurface : ON_PAGE.ink}`}
            data-ask-decline=""
            onClick={menu.openDecline}
            title={tooltips ? ASK_MENU_WORDS.decline : undefined}
            type="button"
            {...marks?.pageChrome}
          >
            <DeclineIcon className="hidden max-md:block" />
            <span className="max-md:hidden">{ASK_MENU_WORDS.decline}</span>
          </button>
        )}
        {replySent ? (
          <ReplySent className={tooltips ? textSecondaryOnSurface : pageMutedText} />
        ) : null}
        <div className="ml-auto flex flex-wrap items-center gap-2">
          {approvalFoot !== undefined && reasonRequired ? (
            <>
              <button
                aria-disabled={refusing || undefined}
                className={refusableLook("card-secondary", tooltips)}
                data-ask-approval-cancel=""
                onClick={() => {
                  if (!refusing) clearChoice();
                }}
                type="button"
                {...marks?.pageChrome}
              >
                {ASK_FORM_WORDS.cancel}
              </button>
              <RefusableButton
                busy={refusing && answerOut ? ASK_FORM_WORDS.sending : undefined}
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
              {menu.splitButton({ look: "card", menuOnly: true })}
            </>
          ) : approvalFoot !== undefined ? (
            <>
              <RefusableButton
                busy={
                  questionBackOut
                    ? ASK_APPROVAL_WORDS.replying
                    : uploading
                      ? ASK_APPROVAL_WORDS.reply
                      : undefined
                }
                held={refusing}
                look="card-secondary"
                onPress={() => sendClarification()}
                onRefusedPress={refusedPress.askBack}
                refusal={clarificationRefusal}
                refusalShownBy={reasonId.askBack}
                wordsMark={marks?.pageChrome}
              >
                {ASK_APPROVAL_WORDS.reply}
              </RefusableButton>
              {menu.splitButton({ look: "card", menuOnly: true })}
              {approvalFoot(words.read)}
              {!(displayedAsk.options ?? []).some((option) =>
                requiresReason(option.label)
              ) ? null : (
                <RefusableButton
                  held={refusing}
                  look="card-secondary"
                  onPress={() => {
                    const label = (displayedAsk.options ?? []).find((option) =>
                      requiresReason(option.label)
                    )?.label;
                    if (label === undefined) return;
                    focusReasonOnShow.current = true;
                    selectRealOption(label);
                  }}
                  refusal={changesRefusal}
                  wordsMark={{ ...marks?.pageChrome, "data-ask-request-changes": "" }}
                >
                  {ASK_APPROVAL_WORDS.request_changes}
                </RefusableButton>
              )}
            </>
          ) : (
            menu.splitButton({
              look: "card",
              onRefusedPress: menu.asksBack ? refusedPress.askBack : refusedPress.answer,
              reasonId: menu.asksBack ? reasonId.askBack : reasonId.answer,
            })
          )}
        </div>
      </div>
    ) : (
      <div className="flex gap-2">
        {menu.splitButton({
          onRefusedPress: menu.asksBack ? refusedPress.askBack : refusedPress.answer,
          reasonId: menu.asksBack ? reasonId.askBack : reasonId.answer,
        })}
      </div>
    );
  };
  const answerArea = (
    <AnswerBox
      quote={{
        actionsRef: menu.actionsRef,
        answerFieldRef,
        define: menu.define,
        form,
        name: quote?.answer,
        root,
        takesAnswer: answerTakesQuote(form, frame),
      }}
    >
      {(answerText) => (
        <AskAnswerArea
          actions={
            framed && isApproval && !approvalAwaits && !menu.asksBack ? () => null : answerActions
          }
          draft={answerText}
          field={(props) => (
            <MentionField
              {...props}
              askAnswer={true}
              className={`font-normal ${framed && holdsFoot ? "" : growingField}`}
              fieldRef={answerFieldRef}
              held={refusing}
              inline={framed && holdsFoot}
              issueKey={displayedAsk.issue_key ?? undefined}
              label={
                menu.asksBack && approvalFoot === undefined
                  ? ASK_FORM_WORDS.placeholder.ask_back
                  : reasonRequired
                    ? ASK_FORM_WORDS.reason_required
                    : isApproval
                      ? boxPlaceholder
                      : ASK_FORM_WORDS.your_answer
              }
              labelHidden={(menu.asksBack && approvalFoot === undefined) || !reasonRequired}
              onKeyDown={props.onKeyDown}
              pickerWords={REF_PICKER_ASK_ANSWER_WORDS}
              placeholder={
                menu.asksBack && approvalFoot === undefined
                  ? ASK_FORM_WORDS.placeholder.ask_back
                  : boxPlaceholder
              }
              project={askDocumentProject(displayedAsk, askOwner)}
              rows={framed && holdsFoot ? 1 : props.rows}
              sharedDraft={sharedDraft}
              writing={dispatchWritingBox("ask-answer", "ask-answer")}
            />
          )}
          keySends={
            choiceShown || (framed && isApproval && !approvalAwaits && !menu.asksBack)
              ? undefined
              : menu.asksBack
                ? "askBack"
                : "answer"
          }
          onDraftChange={(text) => {
            words.set(text);
            setQuestionChoice(false);
          }}
          readOnly={refusing}
          reasonMark={marks?.pageChrome}
          refusals={
            choiceShown
              ? { answer: null, anyway: answerRefusal, askBack: null }
              : changing
                ? { answer: answerRefusal, anyway: null, askBack: null }
                : {
                    answer: menu.asksBack ? null : answerRefusal,
                    anyway: null,
                    askBack: clarificationRefusal,
                  }
          }
          shownAtOnce={reasonRequired && !menu.asksBack ? ["answer"] : []}
          upload={upload}
          uploadDraft={ask.id}
          uploadOwner={uploadOwner}
        />
      )}
    </AnswerBox>
  );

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

  const sourceLine = framed ? (
    <AskByline
      agentNames={agentNames}
      at={time?.createdAt ?? displayedAsk.created_at}
      author={who?.author ?? displayedAsk.author}
      marks={marks}
      rewrite={isApproval ? undefined : rewriting.badge}
      status={statusLine}
    />
  ) : null;
  const byline =
    bylineIn === undefined
      ? sourceLine
      : bylineIn === null
        ? null
        : createPortal(sourceLine, bylineIn);
  const snoozeLine =
    framed && snoozedUntil != null ? (
      <div
        className={`h-5 text-xs md:hidden ${tooltips ? textSecondaryOnSurface : pageMutedText}`}
        data-ask-snooze-room=""
      >
        <span data-ask-snoozed="" role="status">
          {isIndefinite(snoozedUntil) ? (
            "Snoozed until you clear it"
          ) : (
            <>
              Snoozed: back <Timestamp at={snoozedUntil} />
            </>
          )}
        </span>
      </div>
    ) : null;
  const threadBlock =
    thread === undefined ? null : (
      <div
        className="mt-3 [&:not(:has(:not(:empty)))]:hidden"
        data-ask-answer-thread=""
        key="thread"
      >
        {thread}
      </div>
    );
  const inDocument = (block: ReactNode, foot: ReactNode, answering: boolean) => (
    <div
      className="@container/ask-body"
      data-ask-answering={answering ? "" : undefined}
      data-ask-body=""
      ref={answering ? setRoot : undefined}
      tabIndex={answering && root !== null && keyRoot === root ? -1 : undefined}
    >
      {snoozeLine}
      <HostedAskBlock value={hostedAsk}>
        <div data-ask-documents="">{documentPanel}</div>
      </HostedAskBlock>
      {placed === undefined ? null : createPortal(byline, placed.header)}
      {placed === undefined ? null : createPortal(block, placed.footer)}
      {foot}
    </div>
  );
  if (completed !== null) {
    const record = (
      <>
        <AskCompletionCard
          agentNames={agentNames}
          answers={answers}
          approvalState={approvalState}
          artifactSlug={artifactSlug}
          ask={completed}
          documentLink={documentLink}
          edits={edits}
          frame={inPlace ? "block" : frame}
          framed={framed}
          markRef={markRecord}
          onChangeAnswer={canChangeAnswer ? startChanging : undefined}
          owner={askOwner}
          palette={palette}
          questionTestId={questionTestId}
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
        {answerFailure !== null ? (
          <QueryError
            message={
              mutation.error instanceof SendStoppedError
                ? stoppedWriteNote(
                    ASK_FORM_WORDS.stopped.answer,
                    ASK_FORM_WORDS.stopped.answer_done,
                    {
                      anew: ASK_FORM_WORDS.stopped.closed,
                      stopped: mutation.error,
                    }
                  )
                : answerFailure.message
            }
          />
        ) : mutation.kept === undefined ? null : (
          <KeptWriteNotice
            alert={mutation.kept.alert}
            className="mt-3"
            message={stoppedWriteNote(
              ASK_FORM_WORDS.stopped.answer,
              ASK_FORM_WORDS.stopped.answer_done,
              {
                anew: ASK_FORM_WORDS.stopped.closed,
                stopped: mutation.kept.refusal,
              }
            )}
            onDiscard={mutation.kept.discard}
          />
        )}
        {keptClarification === null ? null : <div className="mt-3">{keptClarification}</div>}
      </>
    );
    if (inPlace) {
      return inDocument(
        <>
          {record}
          {threadBlock}
          {blockEnd}
        </>,
        null,
        false
      );
    }
    return (
      <>
        {snoozeLine}
        {byline}
        {record}
      </>
    );
  }

  const dot = ownPart(marks, <Dot />);
  const lead = inBlock ? null : (
    <>
      {isApproval && kindWords ? (
        <>
          <span className="shrink-0 font-semibold" {...marks?.pageChrome}>
            {ASK_APPROVAL_WORDS.requested}
          </span>
          {dot}
        </>
      ) : null}
      {!drawsUrgencyWord ? null : (
        <>
          <UrgencyWord urgency={urgency} {...marks?.pageChrome} />
          {dot}
        </>
      )}
      <span className={`shrink-0 font-semibold ${pageKindTag.question}`} {...marks?.pageChrome}>
        {ASK_LINE_WORDS.kind}
      </span>
    </>
  );
  const badge = isApproval ? null : <RewriteBadge {...rewriting.badge} />;
  const options =
    (displayedAsk.options ?? []).length === 0 ? null : (
      <fieldset
        aria-disabled={refusing || undefined}
        className="mt-3 min-w-0 space-y-2"
        ref={optionsRef}
        {...(inInbox ? ARM_ON_PRESS : undefined)}
        {...marks?.authorText}
      >
        <legend className="sr-only" {...marks?.pageChrome}>
          {ASK_FORM_WORDS.options}
        </legend>
        {(displayedAsk.options ?? []).map((option, index) => (
          <AskChoiceRow
            bare={framed}
            checked={selected.includes(option.label)}
            form={formId}
            held={refusing || (changesRefusal !== null && requiresReason(option.label))}
            hotkey={ASK_OPTION_KEYS[index]}
            key={option.label}
            multiple={displayedAsk.multiple}
            name={`ask-${displayedAsk.id}`}
            onChange={() => {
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
            bare={framed}
            checked={otherSelected}
            form={formId}
            held={refusing}
            hotkey={ASK_OPTION_KEYS[displayedAsk.options?.length ?? 0]}
            multiple={displayedAsk.multiple}
            name={`ask-${displayedAsk.id}`}
            onChange={() => {
              focusOtherOnPick.current = !displayedAsk.multiple || !otherSelected;
              toggleOther();
            }}
            onReselect={() => focusAnswerField(answerFieldRef.current?.textarea())}
            option={{ label: ASK_FORM_WORDS.other }}
            other
            palette={palette}
            renderText={renderText}
            source={source}
          />
        )}
      </fieldset>
    );
  const answerForm = (
    <form
      {...(inInbox ? ARM_ON_PRESS : undefined)}
      className={framed && holdsFoot ? "space-y-3" : "mt-3 space-y-3"}
      data-ask-answer-at={displayedAsk.answer?.at}
      data-ask-answer-form={displayedAsk.id}
      id={formId}
      key="answer"
      onClickCapture={(event) => {
        if (inInbox) ARM_ON_PRESS.onClickCapture(event);
        answerPress.onClickCapture(event);
      }}
      onKeyDownCapture={(event) => {
        if (inInbox) ARM_ON_PRESS.onKeyDownCapture(event);
        answerPress.onKeyDownCapture(event);
      }}
      onSubmit={(event) => {
        const press = answerPress.take(event);
        if (refusing || (framed && isApproval && !approvalAwaits && !menu.asksBack)) {
          event.preventDefault();
        } else if (menu.asksBack) {
          event.preventDefault();
          sendClarification();
        } else {
          submit(event, press);
        }
      }}
      ref={trackForm}
      {...marks?.authorText}
    >
      {answerArea}
      {mutation.late === undefined ? null : (
        <LateStatus
          live={mutation.late.live}
          marks={marks?.pageChrome}
          onStop={mutation.stop}
          stopping={mutation.late.stopping}
          text={ASK_FORM_WORDS.stopped.answer_late}
          tone={tooltips ? textSecondaryOnSurface : pageMutedText}
        />
      )}
      {answerFailure !== null ? (
        <QueryError
          message={answerFailure.message}
          onRetry={answerFailure.retryable ? () => submitGuard.retryLast(mutation) : undefined}
          retrying={answerOut}
        />
      ) : keptAnswer === undefined ? null : (
        <KeptWriteNotice
          alert={keptAnswer.alert}
          message={keptNote(
            keptAnswer,
            ASK_FORM_WORDS.stopped.answer,
            ASK_FORM_WORDS.stopped.answer_done
          )}
          onDiscard={keptAnswer.discard}
          onRetry={() => {
            retriedNote.current = keptAnswer;
            keptAnswer.retry();
          }}
          retrying={mutation.kept === undefined}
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
    </form>
  );
  const heldForm = framed ? (
    <HeldFoot held={holdsFoot} key="answer">
      {answerForm}
    </HeldFoot>
  ) : (
    answerForm
  );
  const questionClass = framed
    ? `text-sm leading-5 ${tooltips ? textPrimaryOnSurface : ON_PAGE.ink}`
    : `text-[15px] leading-relaxed font-medium ${tooltips ? `${textPrimaryOnSurface} ${askQuestionProse}` : `${ON_PAGE.ink} ${ON_PAGE.prose}`}`;
  const question =
    inBlock && ownWording === undefined ? null : (
      <div
        className={`min-w-0 basis-full ${questionClass}`}
        data-ask-card-words={inBlock ? undefined : ""}
        data-ask-header={framed && !inBlock ? "" : undefined}
        data-ask-question=""
        data-testid={questionTestId}
      >
        {renderText({
          markdown: ownWording ?? blockQuestion ?? displayedAsk.question,
          source,
          surface: "ask-card-question",
          tree:
            ownWording === undefined && blockQuestion === undefined && !inBlock
              ? displayedAsk.question_tree
              : undefined,
        })}
      </div>
    );
  const about = (
    <>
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
      displayedAsk.block_id == null ||
      displayedAsk.block_artifact === undefined ? null : (
        <p
          className={`mt-2 text-sm ${tooltips ? `${linkText} ${linkHoverText}` : ON_PAGE.link}`}
          {...marks?.pageChrome}
        >
          <AskBlockLink ask={displayedAsk} />
        </p>
      )}
    </>
  );
  const turnLast = framed && holdsFoot;
  const turnRegion = (
    <div className="contents" data-ask-turn-region="" key="turn">
      <AskTurnLine
        agentNames={agentNames}
        ask={displayedAsk}
        handOn={menu.handOn}
        marks={marks}
        turnHolder={turnHolder}
        viewer={viewer}
      />
    </div>
  );
  const framedTop = (
    <>
      {ruleLine}
      {boxSlot === null ? instructionsBox : null}
      {question}
      <div className="mt-3 empty:hidden" data-ask-about="">
        {about}
      </div>
    </>
  );
  const approvalParts = (
    <>
      {boxSlot === null || instructionsBox === null ? null : createPortal(instructionsBox, boxSlot)}
      {isApproval && documentLink ? (
        <p className={`mt-1 text-sm ${tooltips ? `${linkText} ${linkHoverText}` : ON_PAGE.link}`}>
          <AskApprovalLink ask={displayedAsk} marks={marks} />
        </p>
      ) : null}
      {approvalState === undefined ? null : (
        <div className="mt-2" data-quote-skip="">
          {approvalState}
        </div>
      )}
      {displayedAsk.approval === undefined ? null : (
        <EarlierApproval
          agentNames={agentNames}
          approval={displayedAsk.approval}
          marks={marks}
          palette={palette}
        />
      )}
      {approvalFoot === undefined ? options : null}
    </>
  );
  const changedLine = askChanged ? (
    <p
      className={`mt-3 text-sm font-medium ${tooltips ? inlineWarningText : ON_PAGE.warning}`}
      {...marks?.pageChrome}
    >
      {ASK_FORM_WORDS.changed}
    </p>
  ) : null;
  if (inPlace) {
    return inDocument(
      <>
        {framedTop}
        {approvalParts}
        {changedLine}
        {threadBlock}
        {turnRegion}
        {holdsFoot ? null : heldForm}
        {blockEnd}
      </>,
      <>
        {holdsFoot ? heldForm : null}
        {menu.overlays}
      </>,
      true
    );
  }
  const rest = (
    <>
      {framed ? (
        <>
          {snoozeLine}
          {byline}
          {framedTop}
        </>
      ) : (
        <AskHeader
          agentNames={agentNames}
          ask={displayedAsk}
          badge={badge}
          control={(name) => (
            <AskAsker
              ask={displayedAsk}
              label={name}
              onOpenChange={setAskerOpen}
              open={askerOpen}
              thread={threadQuery.data}
            />
          )}
          leading={lead}
          marks={marks}
          owner={askOwner}
          place="card"
        >
          {ruleLine}
          {boxSlot === null ? instructionsBox : null}
          {question}
        </AskHeader>
      )}
      {approvalParts}
      {turnLast ? null : turnRegion}
      {changedLine}
      {documents !== undefined
        ? [
            threadBlock,
            <div className="mt-4 min-w-0" data-ask-documents="" key="documents">
              {documents}
            </div>,
            turnLast ? turnRegion : null,
            heldForm,
          ]
        : answerFirst && !turnLast
          ? [heldForm, threadBlock]
          : [threadBlock, turnLast ? turnRegion : null, heldForm]}
      {menu.overlays}
    </>
  );

  return (
    <div
      className="@container/ask-body"
      data-ask-answering=""
      data-ask-body=""
      ref={setRoot}
      tabIndex={root !== null && keyRoot === root ? -1 : undefined}
    >
      {framed ? null : about}
      {inBlock || framed ? (
        rest
      ) : (
        <div className="flex gap-x-2 @max-[15rem]/ask-body:gap-x-1 @max-[15rem]/ask-body:[&>[data-ask-bullet]]:w-2">
          <KindBullet colour={pageKindBullet.question} mark="data-ask-bullet" />
          <div className="min-w-0 flex-1">{rest}</div>
        </div>
      )}
    </div>
  );
}
