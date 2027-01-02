import type { Ask } from "@legion/contracts";
import type { AskRewriteAnswer } from "@legion/contracts/dispatch-api-v2";
import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { Icon, XL_CLEARANCE_FOR_28 } from "@legion/design/ui";
import { type MutationKey, useQuery } from "@tanstack/react-query";
import {
  type ComponentProps,
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { createPortal } from "react-dom";
import type { WriteBounds } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import { dsGhostControl } from "../../components/design-controls";
import { ARM_ON_PRESS } from "../../components/focus-place";
import { heldPress } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { askUrgency } from "../../components/list/urgency-words";
import {
  REQUEST_CHANGES_MARK,
  REQUEST_CHANGES_SELECTOR,
} from "../../components/list-pane/key-targets";
import { QueryError } from "../../components/QueryError";
import { RefusableButton, refusableLook } from "../../components/RefusableButton";
import { KindBullet } from "../../components/RowMarks";
import { useTooltips } from "../../components/tooltips";
import { useMediaQuery } from "../../hooks/useDialog";
import { TIMING_ACTION } from "../../lib/timing-contract";
import { usePressCapture } from "../../lib/usePressCapture";
import {
  askQuestionProse,
  inlineWarningText,
  lineBoxFlush,
  pageKindBullet,
  pageStateText,
  primaryButtonDisabled,
  textPrimaryOnSurface,
} from "../../theme/classes";
import {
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
import { approvalDocuments } from "../doc/approval-documents";
import type { AskBlockSlots } from "../doc/typed-block-drawing";
import { AskAnswerArea, AskAnswerNotes, type AskAnswerParts } from "../inbox/AskAnswerArea";
import { AskReaches } from "../inbox/AskRecipients";
import {
  AFTER_RULED_THREAD,
  askDocumentProject,
  askUploadOwner,
  UnsentBox,
} from "../inbox/AskThread";
import { useAnswerDraft } from "../inbox/answer-drafts";
import { clarificationFailure, keptAnswerNote } from "../inbox/answer-failure";
import { focusAnswerField, focusChangeForm } from "../inbox/answer-place";
import type { OwnedAsk } from "../inbox/ask-name";
import { originalOption } from "../inbox/ask-rewrite";
import { askTurnHolder } from "../inbox/ask-turn";
import { useBlockQuestion } from "../inbox/block-question";
import { heldPressWords } from "../inbox/held-press-words";
import { ASK_OPTION_KEYS } from "../inbox/option-digits";
import { RewriteBadge, RewriteBadgeSizes } from "../inbox/RewriteBadge";
import { ReadingViewSlotsContext } from "../inbox/reading-view-slots";
import { handOffFocus, useAnswerFormFocus } from "../inbox/useAnswerFormFocus";
import { type AskAnswerForm, useAnswerWords } from "../inbox/useAskAnswerForm";
import { AgentName, Avatar, useAgentText } from "../refs/AgentName";
import { REF_PICKER_ASK_ANSWER_WORDS } from "../refs/ref-picker";
import type { DocumentOwner } from "../refs/routes";
import { askTextSource } from "../refs/text-references";
import type { DwellRef } from "../shell/useDwell";
import type { QuoteRef } from "../threads/quote-reply";
import { KeptWriteNotice } from "../writes/KeptWriteNotice";
import { retryCanHelp } from "../writes/keyed-write";
import { LateStatus } from "../writes/LateStatus";
import { useHeldPress } from "../writes/second-press";
import { keptNote } from "../writes/useKeyedWrite";
import { AskAnchorHeader } from "./AskAnchorLink";
import { AskApprovalLink } from "./AskApprovalLink";
import { AskAsker } from "./AskAsker";
import { AskBlockLink } from "./AskBlockLink";
import { AskCompletionCard, type AskFrame, OrphanedAnchorNotice } from "./AskCompletionCard";
import { CardAskHeader } from "./AskHeader";
import { AskChoiceRow } from "./AskOptionRow";
import { AskTurnLine } from "./AskTurnLine";
import { AnswerActionsSlot } from "./answer-actions-slot";
import { AskAgent, BYLINE_NAME } from "./ask-agent";
import {
  ASK_APPROVAL_WORDS,
  ASK_CARD_WORDS,
  ASK_FORM_WORDS,
  ASK_LINE_WORDS,
  ASK_MENU_WORDS,
} from "./ask-body-words";
import type { AskPalette, AskTextRenderer, TextMarks } from "./ask-text";
import { BlockQuestionSlot, useBlockQuestionPlacement, useRecordWording } from "./block-question";
import { EarlierApproval } from "./EarlierApproval";
import { HeldFoot, HeldFootBox, ReplySent, usePaneHoldsFoot, useReplySent } from "./held-foot";
import { useQuestionHeading } from "./question-heading";
import { BlockInstructionsSlot, RewriteInstructionsBox } from "./RewriteInstructionsBox";
import { type AnswerQuote, useAnswerQuote } from "./useAnswerQuote";
import { AskMenuButton, AskMenuOverlays, useAskCardMenu } from "./useAskCardMenu";
import { useAskCardScope } from "./useAskCardScope";
import { useAskRewrite } from "./useAskRewrite";
import { useGrowingBox } from "./useGrowingBox";

const ON_PAGE = {
  action: `${pageLineBorder} ${pageMutedText}`,
  filled: `${pageInkFill} refused:cursor-not-allowed refused:bg-page-hair refused:text-page-muted`,
  ink: pageInkText,
  link: pageInkText,
  prose:
    "[&_p]:my-0 [&_p+p]:mt-2 [&_p:not(:first-child)]:text-sm [&_p:not(:first-child)]:leading-6 [&_p:not(:first-child)]:font-normal [&_p:not(:first-child)]:text-page-muted",
  warning: pageStateText.waiting,
} as const;

type AnswerRefusalName = "answer" | "anyway" | "approve" | "askBack";

export interface ApprovalFootPress {
  readonly held: boolean;
  readonly note: () => string;
  readonly onRefusedPress: () => void;
  readonly refusal: string | null;
  readonly refusalShownBy: string | undefined;
  readonly versionHeld: boolean;
}

const OUTLINE_FIELD = `min-w-0 text-page-ink ${lineBoxFlush} forced-colors:outline-1 forced-colors:outline-solid forced-colors:has-[textarea:focus-visible]:outline-none`;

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

const NAME_PRESS_DOWN =
  "any-pointer-coarse:[&_a]:relative any-pointer-coarse:[&_a]:-mb-2 any-pointer-coarse:[&_a]:pb-2!";

const BYLINE_BADGE_BOX = "ml-1 flex h-(--byline-box) shrink-0 items-center";

function AskByline({
  agentNames,
  author,
  at,
  marks,
  rewrite,
}: {
  agentNames: AgentNames;
  author: Ask["author"];
  at: string;
  marks?: TextMarks;
  rewrite?: ComponentProps<typeof RewriteBadge>;
}): ReactNode {
  const tooltips = useTooltips();
  const inReadingView = useContext(ReadingViewSlotsContext) !== null;
  const agentText = useAgentText(author);
  const askerTitle =
    author.kind === "session"
      ? `${agentText.label(author)} · ${author.id}`
      : agentText.label(author);
  const named =
    agentNames !== "live" ? (
      <span className="min-w-0 truncate">
        <AskAgent actor={author} agentNames={agentNames} inline marks={marks} />
      </span>
    ) : author.kind === "session" ? (
      <AgentName
        actor={author}
        className={`${BYLINE_NAME} [&>span:not([role=img])]:truncate touch-floor:[&_a]:leading-(--byline-box) ${inReadingView ? NAME_PRESS_DOWN : ""} ${tooltips ? "[&_a]:no-underline" : ""}`}
        inline
      />
    ) : (
      <AgentName actor={author} className="min-w-0 truncate" inline />
    );
  return (
    <div
      className={`${inReadingView ? "ds-press-down" : ""} @container/ask-body grid min-h-(--byline-box) min-w-0 items-start gap-x-2 text-xs [--byline-box:1.75rem] max-md:[--byline-box:2.25rem] max-md:first:-mt-2 touch-floor:[--byline-box:44px] ${author.id === "" ? "grid-cols-1" : "grid-cols-[1.25rem_minmax(0,1fr)]"} ${tooltips ? textSecondaryOnSurface : pageQuietText}`}
      data-ask-byline=""
      data-quote-skip=""
    >
      {author.id === "" ? null : (
        <span className="flex h-(--byline-box) items-center">
          <Avatar actor={author} size="small" />
        </span>
      )}
      <span
        className="flex min-h-(--byline-box) min-w-0 flex-wrap items-center gap-x-2 whitespace-nowrap @max-[24rem]/ask-body:gap-x-1"
        data-byline-line=""
      >
        <span
          className="contents touch-floor:flex touch-floor:min-w-0 touch-floor:max-w-full touch-floor:items-center touch-floor:gap-x-2 touch-floor:@max-[24rem]/ask-body:gap-x-1"
          data-byline-lead=""
        >
          <span className="flex min-w-0 max-w-max shrink grow basis-36 items-center gap-x-2 touch-floor:basis-auto @max-[24rem]/ask-body:gap-x-1">
            {author.id === "" ? null : (
              <span
                className="flex min-w-0 items-center font-medium"
                data-byline-name=""
                title={tooltips ? askerTitle : undefined}
              >
                {named}
              </span>
            )}
            <span className="shrink-0" data-byline-asked="" {...marks?.pageChrome}>
              {author.id === "" ? null : (
                <span aria-hidden="true" className="mr-2 @max-[24rem]/ask-body:mr-1">
                  ·
                </span>
              )}
              {ASK_LINE_WORDS.asked}
            </span>
          </span>
          <span className="shrink-0" data-byline-time="" {...marks?.authorText}>
            <Timestamp at={at} shortUnder={tooltips ? "ask-body" : undefined} />
          </span>
        </span>
        {rewrite === undefined ? null : (
          <span
            className="pointer-events-none relative grid w-max [&_button]:pointer-events-auto"
            data-byline-badge-room=""
          >
            <RewriteBadgeSizes box={BYLINE_BADGE_BOX} />
            <span
              className={`${BYLINE_BADGE_BOX} absolute inset-0 min-w-0 empty:hidden`}
              data-byline-badge=""
            >
              <RewriteBadge {...rewrite} reasonPanel />
            </span>
          </span>
        )}
      </span>
    </div>
  );
}

export interface AskBodyProps {
  agentNames: AgentNames;
  answerFirst?: boolean;
  artifactSlug?: string;
  ask: OwnedAsk;
  // biome-ignore lint/plugin/free-element-prop: the approval's state lines, which the Inbox draws from its own row and hands to the card
  approvalState?: ReactNode;
  approvalAwaits?: boolean;
  // biome-ignore lint/plugin/free-element-prop: the tabs, the version and the document of an approval, which the Inbox draws and the card places below the conversation
  documents?: ReactNode;
  // biome-ignore lint/plugin/free-element-prop: Approve and Request changes, which the Inbox draws and the card holds at its foot
  approvalFoot?: (foot: ApprovalFootPress) => ReactNode;
  // biome-ignore lint/plugin/free-element-prop: the card's own last lines (a stale read, the edit history, the references), which stand under the question wherever the body draws it
  blockEnd?: ReactNode;
  awaitsBlock?: boolean;
  blockSlots?: AskBlockSlots;
  holdsFoot?: boolean;
  framed?: boolean;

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

export function AskBody({
  agentNames,
  approvalAwaits = true,
  approvalState,
  answerFirst = false,
  artifactSlug,
  ask,
  documents,
  approvalFoot,
  blockEnd,
  awaitsBlock = false,
  blockSlots,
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
  rewrite,
  thread,
}: AskBodyProps): ReactNode {
  const {
    answerFailure,
    answerFieldRef,
    answerOut,
    answerPlaceholder,
    answerRefusal,
    approveRefusal,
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
    reasonRequired: changesPicked,
    requiresReason,
    refusing,
    selectRealOption,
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
    unsentAfterAnswer,
    unsentAnswer,
    upload,
    versionHeldNow,
    versionHold,
    words,
  } = form;
  const reasonRequired = changesPicked && approvalAwaits;
  const heldPressLine = heldPressWords(useHeldPress(displayedAsk.id), {
    changes: reasonRequired,
    documents: approvalDocuments(displayedAsk.approval),
    kind: isApproval ? "request" : "question",
  });
  const inFoot = framed && holdsFoot;
  const paneHoldsFoot = usePaneHoldsFoot();
  const footApart = inFoot && paneHoldsFoot;
  const answerWords = useAnswerDraft(displayedAsk.id);
  const replySent = useReplySent(
    useSyncExternalStore(answerWords.subscribe, answerWords.read),
    clarification.isSuccess ? clarification.submittedAt : 0,
    inFoot
  );
  const boxPlaceholder =
    approvalFoot !== undefined && !reasonRequired
      ? ASK_FORM_WORDS.placeholder.note
      : answerPlaceholder;
  const outline = frame === "outline";
  const section = blockSlots?.footer.closest<HTMLElement>('[data-proof-block-type="ask"]') ?? null;
  const inBlock = frame === "block" || outline || section !== null;
  const retriedNote = useRef<typeof mutation.kept>(undefined);
  useLayoutEffect(() => {
    if (mutation.kept !== undefined || !mutation.keptPending) retriedNote.current = undefined;
  });
  const keptAnswer = mutation.kept ?? (mutation.keptPending ? retriedNote.current : undefined);
  const retryAnswer = keptAnswer?.retry;
  const source = askTextSource(displayedAsk);
  const askOwner = ask.document ?? owner;
  const uploadOwner = askUploadOwner(displayedAsk, askOwner);
  const uploading = upload.pending > 0;
  const askBackRefusedRef = useRef<(() => void) | undefined>(undefined);
  const answerPress = usePressCapture();
  const focusReasonOnShow = useRef(false);
  const changesCancelledIn = useRef<HTMLElement | null>(null);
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
    const cancelledIn = changesCancelledIn.current;
    changesCancelledIn.current = null;
    if (!reasonRequired && cancelledIn !== null) {
      cancelledIn
        .querySelector<HTMLElement>(REQUEST_CHANGES_SELECTOR)
        ?.focus({ preventScroll: true });
    }
  }, [answerFieldRef, reasonRequired, reasonFieldShownBefore]);
  const formId = useId();
  const [formRef, trackForm] = useAnswerFormFocus({
    closedByReader,
    formRefusal,
    onFormAttached,
    pending: answerOut,
    sendDrawn: approvalFoot === undefined || reasonRequired,
    takeFormRefusalFocus,
  });
  useLayoutEffect(() => {
    const node = formRef.current;
    if (changing && node !== null && takeChangeFocus()) focusChangeForm(node);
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
  const [ownRoot, setOwnRoot] = useState<HTMLDivElement | null>(null);
  const answering = completed === null;
  const root = section === null ? ownRoot : answering ? section : null;
  const blockFooter = blockSlots?.footer;
  const blockParts =
    section === null || blockFooter === undefined
      ? undefined
      : () =>
          [
            section.querySelector(":scope > [data-dispatch-ask-question]"),
            section.querySelector(":scope > [data-proof-block-content]"),
            ...blockFooter.children,
          ].filter((part) => part !== null);
  const recordQuote = quote?.record;
  useLayoutEffect(() => {
    if (section === null || !answering) return undefined;
    section.setAttribute("data-ask-answering", "");
    return () => section.removeAttribute("data-ask-answering");
  }, [answering, section]);
  useLayoutEffect(() => {
    if (section === null || answering) return undefined;
    return recordQuote?.(section);
  }, [answering, recordQuote, section]);
  const rewriting = useAskRewrite({
    ask: displayedAsk,
    inBlock,
    isApproval,
    questionLabel,
    rewrite,
    root,
  });
  const { draft, original, shownRewrite } = rewriting;
  const boxSlot = useContext(BlockInstructionsSlot);
  const blockQuestionSlot = useContext(BlockQuestionSlot);
  const actionsSlot = useContext(AnswerActionsSlot);
  const instructionsBox =
    rewriting.instructions === undefined ? null : (
      <RewriteInstructionsBox
        onClose={rewriting.instructions.close}
        onSend={rewriting.instructions.send}
        onTextChange={rewriting.instructions.setText}
        returnFocus={() =>
          (
            formRef.current?.querySelector<HTMLElement>("[data-ask-menu-button]") ??
            root?.querySelector<HTMLElement>("[data-ask-menu-button]")
          )?.focus()
        }
        running={rewriting.instructions.running}
        selectAll={rewriting.instructions.selectAll}
        text={rewriting.instructions.text}
      />
    );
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
  const active = completed === null && displayedAsk.state === "open";
  const questionSlot = inBlock && active ? (blockQuestionSlot?.slot ?? null) : null;
  const originalTree =
    original === undefined ? undefined : displayedAsk.rewrite?.original.body_tree;
  const ownWording = original?.body ?? draft;
  const drafting = rewriting.running || rewriting.revealing;
  const questionBox = useGrowingBox(
    !inBlock && (drafting || draft !== undefined),
    !inBlock && ownWording !== undefined
  );
  const reducedMotion = useMediaQuery("(prefers-reduced-motion: reduce)");
  const growing = active && rewriting.running;
  const placement = useBlockQuestionPlacement({
    ask: displayedAsk,
    draft: rewriting.blockDraft,
    editor: questionSlot === null ? undefined : blockQuestionSlot?.editorQuestion,
    growing,
    original,
    reducedMotion,
    rewrite: shownRewrite,
    root,
    runAt: rewriting.runAt,
    slot: questionSlot,
  });
  const optionWording = original ?? placement.optionWording;
  const optionsBox = useGrowingBox(!inBlock && drafting, !inBlock && drafting);
  const hostedSlot = blockSlots === undefined ? null : (blockQuestionSlot?.slot ?? null);
  const recordWording = useRecordWording(
    hostedSlot === null ? undefined : blockQuestionSlot?.editorQuestion,
    displayedAsk.question
  );
  const decisionQuestion =
    questionSlot !== null &&
    (placement.wording !== undefined || placement.savedQuestion !== undefined)
      ? createPortal(
          <>
            {placement.wording === undefined ? null : (
              <div
                aria-busy={growing || undefined}
                aria-live="polite"
                data-ask-question=""
                data-ask-wording="shown"
                ref={placement.ref}
              >
                <div className="flow-root">
                  {renderText({
                    markdown: placement.wording,
                    source,
                    surface: "ask-card-question",
                    tree: originalTree,
                  })}
                </div>
              </div>
            )}
            {placement.savedQuestion === undefined ? null : (
              <div
                aria-live={placement.showSaved ? "polite" : undefined}
                data-ask-question={placement.showSaved ? "" : undefined}
                data-ask-saved-question=""
                data-ask-wording={
                  placement.showSaved ? (placement.saved ? "saved" : "shown") : undefined
                }
                hidden={!placement.showSaved}
                key={`${placement.savedQuestion.runAt}:${placement.savedQuestion.snapshot}`}
                ref={placement.showSaved ? placement.ref : undefined}
              >
                {renderText({
                  inheritBlockProse: true,
                  keepsPlace: false,
                  markdown: placement.savedQuestion.words,
                  onCurrentRendered: placement.onSavedRendered,
                  source,
                  surface: "ask-card-question",
                })}
              </div>
            )}
          </>,
          questionSlot,
          displayedAsk.id
        )
      : hostedSlot === null || recordWording === undefined
        ? null
        : createPortal(
            <div data-ask-question="" data-ask-wording="record">
              <div className="flow-root">
                {renderText({ markdown: recordWording, source, surface: "ask-card-question" })}
              </div>
            </div>,
            hostedSlot,
            displayedAsk.id
          );
  const blockQuestion = useBlockQuestion(inBlock ? {} : displayedAsk);
  const menu = useAskCardMenu({
    askBackRefused: () => askBackRefusedRef.current?.(),
    assignee: ask.issue?.assignee ?? null,
    footPick: approvalFoot === undefined ? undefined : reasonRequired,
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
  const askBackBox = menu.asksBack && approvalFoot === undefined;
  const answerClosed = framed && isApproval && !approvalAwaits && !menu.asksBack;
  const changesOption = approvalAwaits
    ? (displayedAsk.options ?? []).find((option) => requiresReason(option.label))
    : undefined;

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
  }: Pick<AskAnswerParts<AnswerRefusalName>, "reasonId" | "refusedPress">): ReactNode => {
    askBackRefusedRef.current = refusedPress.askBack;
    return choiceShown ? (
      <fieldset aria-label={ASK_FORM_WORDS.question_shaped} className="flex gap-2">
        <button
          {...heldPress(refusing, sendClarification)}
          className={`${outline ? "min-h-6 rounded-md px-2 text-xs" : "min-h-11 rounded-lg px-3 py-2 text-sm"} font-semibold ${filledLook}`}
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
          look={outline ? "secondary-small" : "secondary"}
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
      <div
        className={framed ? "flex flex-wrap items-center gap-x-2 gap-y-3" : "flex gap-2"}
        data-ask-box-controls={framed ? "" : undefined}
      >
        {framed ? <AskReaches ask={displayedAsk} thread={threadQuery.data} /> : null}
        <RefusableButton
          busy={answerBusy}
          className={framed ? "ml-auto min-h-11" : "min-h-11"}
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
      <div
        className={
          approvalFoot === undefined
            ? "flex flex-wrap items-center gap-x-2 gap-y-3"
            : "@container/ask-foot flex flex-wrap items-center gap-x-2 gap-y-3"
        }
        data-ask-box-controls=""
      >
        <AskReaches ask={displayedAsk} thread={threadQuery.data} />
        {approvalFoot !== undefined || menu.openDecline === undefined ? null : (
          // biome-ignore lint/plugin/native-control: Decline carries an icon below 768 px and its word above it; the design Button takes no className and only a string child, so it cannot draw this control unchanged
          <button
            aria-label={ASK_MENU_WORDS.decline}
            className={`${dsGhostControl} ${tooltips ? textPrimaryOnSurface : ON_PAGE.ink}`}
            data-ask-decline=""
            onClick={menu.openDecline}
            title={tooltips ? ASK_MENU_WORDS.decline : undefined}
            type="button"
            {...marks?.pageChrome}
          >
            <span className="hidden max-md:contents">
              <Icon name="decline" />
            </span>
            <span className="max-md:hidden">{ASK_MENU_WORDS.decline}</span>
          </button>
        )}
        {replySent ? (
          <ReplySent className={tooltips ? textSecondaryOnSurface : pageMutedText} />
        ) : null}
        <div
          className={`ml-auto flex flex-wrap items-center gap-2 @max-[30rem]/ask-foot:gap-1 @max-[30rem]/ask-foot:[&_button]:px-2 ${XL_CLEARANCE_FOR_28}`}
        >
          {approvalFoot !== undefined && reasonRequired ? (
            <>
              {/* biome-ignore lint/plugin/native-control: Cancel takes the card's secondary look (refusableLook card-secondary) beside Send request for changes; the design Button takes no className, so it cannot draw this look unchanged */}
              <button
                aria-disabled={refusing || undefined}
                className={refusableLook("card-secondary", tooltips)}
                data-ask-approval-cancel=""
                onClick={(event) => {
                  if (refusing) return;
                  changesCancelledIn.current = event.currentTarget.parentElement;
                  clearChoice();
                }}
                type="button"
                {...marks?.pageChrome}
              >
                {ASK_FORM_WORDS.cancel}
              </button>
              <RefusableButton
                busy={
                  refusing && answerOut
                    ? ASK_FORM_WORDS.sending
                    : uploading
                      ? ASK_APPROVAL_WORDS.send_changes
                      : undefined
                }
                held={refusing}
                look="card"
                onRefusedPress={refusedPress.answer}
                refusal={answerRefusal}
                refusalShownBy={reasonId.answer}
                type="submit"
                wordsMark={marks?.pageChrome}
              >
                {inFoot ? (
                  <>
                    {ASK_APPROVAL_WORDS.send_changes_short}
                    <span className="max-md:sr-only">{ASK_APPROVAL_WORDS.send_changes_rest}</span>
                  </>
                ) : (
                  ASK_APPROVAL_WORDS.send_changes
                )}
              </RefusableButton>
              <AskMenuButton look="card" menu={menu} menuOnly />
            </>
          ) : approvalFoot !== undefined ? (
            <>
              <RefusableButton
                busy={
                  inFoot
                    ? questionBackOut || uploading || undefined
                    : questionBackOut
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
                {inFoot ? (
                  <>
                    <span className="hidden max-md:contents">
                      <Icon name="reply" />
                    </span>
                    <span className="max-md:sr-only">
                      {questionBackOut ? ASK_APPROVAL_WORDS.replying : ASK_APPROVAL_WORDS.reply}
                    </span>
                  </>
                ) : (
                  ASK_APPROVAL_WORDS.reply
                )}
              </RefusableButton>
              <AskMenuButton look="card" menu={menu} menuOnly />
              {approvalFoot({
                held: questionBackOut || uploading,
                note: words.read,
                onRefusedPress: refusedPress.approve,
                refusal: approveRefusal,
                refusalShownBy: reasonId.approve,
                versionHeld: versionHeldNow,
              })}
              {changesOption === undefined ? null : (
                <RefusableButton
                  held={refusing}
                  look="card-secondary"
                  onPress={() => {
                    focusReasonOnShow.current = true;
                    selectRealOption(changesOption.label);
                  }}
                  onRefusedPress={refusedPress.approve}
                  refusal={versionHold}
                  refusalShownBy={reasonId.approve}
                  wordsMark={{ ...marks?.pageChrome, ...REQUEST_CHANGES_MARK }}
                >
                  {ASK_APPROVAL_WORDS.request_changes}
                </RefusableButton>
              )}
            </>
          ) : (
            <AskMenuButton
              look="card"
              menu={menu}
              onRefusedPress={menu.asksBack ? refusedPress.askBack : refusedPress.answer}
              reasonId={menu.asksBack ? reasonId.askBack : reasonId.answer}
            />
          )}
        </div>
      </div>
    ) : (
      <div className="flex gap-2">
        {/* The tree draws these buttons outside the form (AnswerActionsSlot), so the action names it. */}
        <AskMenuButton
          form={formId}
          menu={menu}
          onRefusedPress={menu.asksBack ? refusedPress.askBack : refusedPress.answer}
          reasonId={menu.asksBack ? reasonId.askBack : reasonId.answer}
          size={outline ? "small" : "regular"}
        />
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
        parts: blockParts,
        root,
        takesAnswer: answerTakesQuote(form, frame),
      }}
    >
      {(answerText) => (
        <AskAnswerArea
          draft={answerText}
          heldPress={heldPressLine}
          keySends={choiceShown || answerClosed ? undefined : menu.asksBack ? "askBack" : "answer"}
          onDraftChange={(text) => {
            words.set(text);
            setQuestionChoice(false);
          }}
          readOnly={refusing}
          reasonMark={marks?.pageChrome}
          refusals={
            choiceShown
              ? { answer: null, anyway: answerRefusal, approve: null, askBack: null }
              : changing
                ? { answer: answerRefusal, anyway: null, approve: null, askBack: null }
                : {
                    answer: menu.asksBack ? null : answerRefusal,
                    anyway: null,
                    approve: approvalFoot === undefined || reasonRequired ? null : approveRefusal,
                    askBack: clarificationRefusal,
                  }
          }
          shownAtOnce={
            reasonRequired && !menu.asksBack ? ["answer"] : versionHold === null ? [] : ["approve"]
          }
          upload={upload}
          uploadDraft={ask.id}
          uploadOwner={uploadOwner}
        >
          {({ field, notes, reasonId, refusedPress }: AskAnswerParts<AnswerRefusalName>) => (
            <>
              <MentionField
                {...field}
                askAnswer={true}
                fieldRef={answerFieldRef}
                held={refusing}
                issueKey={displayedAsk.issue_key ?? undefined}
                label={
                  askBackBox
                    ? ASK_FORM_WORDS.placeholder.ask_back
                    : reasonRequired
                      ? ASK_FORM_WORDS.reason_required
                      : isApproval
                        ? boxPlaceholder
                        : ASK_FORM_WORDS.your_answer
                }
                labelHidden={askBackBox || !reasonRequired}
                look={outline ? OUTLINE_FIELD : undefined}
                pickerFloats={outline}
                pickerWords={REF_PICKER_ASK_ANSWER_WORDS}
                placeholder={askBackBox ? ASK_FORM_WORDS.placeholder.ask_back : boxPlaceholder}
                project={askDocumentProject(displayedAsk, askOwner)}
                sharedDraft={sharedDraft}
                start={inFoot ? "line" : field.start}
                writing={dispatchWritingBox("ask-answer", "ask-answer")}
              />
              <AskAnswerNotes {...notes} />
              {answerClosed
                ? null
                : outline && !changing && actionsSlot !== null
                  ? createPortal(answerActions({ reasonId, refusedPress }), actionsSlot)
                  : answerActions({ reasonId, refusedPress })}
            </>
          )}
        </AskAnswerArea>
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

  const questionHeading = useQuestionHeading(displayedAsk.id);
  const byline = framed ? (
    <AskByline
      agentNames={agentNames}
      at={displayedAsk.created_at}
      author={displayedAsk.author}
      marks={marks}
      rewrite={isApproval || completed !== null ? undefined : rewriting.badge}
    />
  ) : null;
  const inQuestionBlock = (slots: AskBlockSlots, block: ReactNode, foot: ReactNode) => (
    <>
      {createPortal(
        <div className="@container/ask-body">
          {byline}
          {instructionsBox}
        </div>,
        slots.header
      )}
      {createPortal(
        <div className="@container/ask-body" data-ask-body={answering ? "" : undefined}>
          {block}
          {blockEnd}
        </div>,
        slots.footer
      )}
      {foot}
    </>
  );
  if (completed !== null) {
    const record = (
      <>
        {frame === "outline" ? null : (
          <AskCompletionCard
            agentNames={agentNames}
            answers={answers}
            approvalState={approvalState}
            artifactSlug={artifactSlug}
            ask={completed}
            documentLink={documentLink}
            edits={edits}
            frame={section === null ? frame : "block"}
            framed={framed}
            markRef={markRecord}
            onChangeAnswer={canChangeAnswer ? startChanging : undefined}
            owner={askOwner}
            palette={palette}
            quoteRef={section === null ? recordQuote : undefined}
            renderText={renderText}
          />
        )}
        {unsentAnswer === "" ? null : (
          <UnsentBox
            className="mt-3"
            testId="ask-unsent-answer"
            text={unsentAnswer}
            why={
              unsentAfterAnswer ? ASK_CARD_WORDS.unsent_after_answer : ASK_CARD_WORDS.unsent_answer
            }
          />
        )}
        {answerFailure !== null ? (
          <QueryError message={answerFailure.message} />
        ) : mutation.kept === undefined ? null : (
          <KeptWriteNotice
            alert={mutation.kept.alert}
            className="mt-3"
            message={keptAnswerNote(mutation.kept, true)}
            onDiscard={mutation.kept.discard}
          />
        )}
        {keptClarification === null ? null : <div className="mt-3">{keptClarification}</div>}
      </>
    );
    if (blockSlots !== undefined) {
      return (
        <>
          {decisionQuestion}
          {inQuestionBlock(blockSlots, record, thread)}
        </>
      );
    }
    return (
      <>
        {byline}
        {record}
        {thread}
        {documents === undefined ? null : (
          <div className={`mt-4 min-w-0 ${AFTER_RULED_THREAD}`} data-ask-documents="">
            {documents}
          </div>
        )}
      </>
    );
  }

  const options =
    (displayedAsk.options ?? []).length === 0 ? null : (
      <fieldset
        aria-disabled={refusing || undefined}
        className={outline ? "min-w-0" : "min-w-0 space-y-2"}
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
            held={refusing}
            hotkey={ASK_OPTION_KEYS[index]}
            key={option.label}
            multiple={displayedAsk.multiple}
            name={`ask-${displayedAsk.id}`}
            onChange={() => {
              focusReasonOnShow.current = requiresReason(option.label);
              selectRealOption(option.label);
            }}
            option={optionWording === undefined ? option : originalOption(option, optionWording)}
            palette={palette}
            quiet={outline}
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
            quiet={outline}
            renderText={renderText}
            source={source}
          />
        )}
      </fieldset>
    );
  const answerForm = (
    <form
      {...(inInbox ? ARM_ON_PRESS : undefined)}
      className={outline ? "mt-1 space-y-1" : inFoot ? "space-y-3" : "mt-3 space-y-3"}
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
      onKeyDown={(event) => {
        if (
          event.key !== "Escape" ||
          event.defaultPrevented ||
          event.nativeEvent.isComposing ||
          approvalFoot === undefined ||
          !reasonRequired
        ) {
          return;
        }
        const cancel = event.currentTarget.querySelector<HTMLElement>("[data-ask-approval-cancel]");
        if (cancel === null) return;
        event.preventDefault();
        cancel.click();
      }}
      onSubmit={(event) => {
        const press = answerPress.take(event);
        if (refusing || answerClosed || uploading) {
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
          onRetry={
            answerFailure.retryable ? () => submitGuard.retryLast("answer", mutation) : undefined
          }
          retrying={answerOut}
        />
      ) : keptAnswer === undefined ? null : (
        <KeptWriteNotice
          alert={keptAnswer.alert}
          message={keptAnswerNote(keptAnswer)}
          onDiscard={keptAnswer.discard}
          onRetry={
            retryAnswer &&
            (() => {
              retriedNote.current = keptAnswer;
              retryAnswer();
            })
          }
          retrying={mutation.kept === undefined}
        />
      )}
      {clarification.error === null ? (
        keptClarification
      ) : (
        <QueryError
          message={clarificationFailure(clarification)}
          onRetry={
            retryCanHelp(clarification.error)
              ? () => submitGuard.retryLast("ask back", clarification)
              : undefined
          }
          retrying={questionBackOut}
        />
      )}
    </form>
  );
  const footThread = inFoot ? thread : undefined;
  const heldForm = framed ? (
    <HeldFoot held={holdsFoot} key="answer" replySent={replySent}>
      {footThread}
      <HeldFootBox>{answerForm}</HeldFootBox>
    </HeldFoot>
  ) : (
    answerForm
  );
  const threadBlock =
    thread === undefined || footThread !== undefined ? null : (
      <div
        className={`${outline ? "mt-1" : "mt-3"} [&:not(:has(:not(:empty)))]:hidden`}
        data-ask-answer-thread=""
        key="thread"
      >
        {thread}
      </div>
    );
  const questionText = renderText({
    markdown: ownWording ?? blockQuestion ?? displayedAsk.question,
    pictures: framed ? "framed" : undefined,
    source,
    surface: "ask-card-question",
    tree:
      originalTree ??
      (ownWording === undefined && blockQuestion === undefined
        ? displayedAsk.question_tree
        : undefined),
  });
  const questionClass = framed
    ? `text-sm leading-5 touch-floor:leading-6 ${tooltips ? textPrimaryOnSurface : ON_PAGE.ink}`
    : `text-[15px] leading-relaxed font-medium ${tooltips ? `${textPrimaryOnSurface} ${askQuestionProse}` : `${ON_PAGE.ink} ${ON_PAGE.prose}`}`;
  const question =
    inBlock && (questionSlot !== null || ownWording === undefined) ? null : (
      <div
        aria-busy={(!inBlock && drafting) || undefined}
        aria-live={inBlock ? undefined : "polite"}
        className={`min-w-0 basis-full ${questionClass}`}
        data-ask-card-words={inBlock ? undefined : ""}
        data-ask-header={framed && !inBlock ? "" : undefined}
        data-ask-question=""
        data-ask-wording={inBlock ? undefined : ownWording === undefined ? "saved" : "shown"}
        ref={inBlock ? undefined : questionBox}
        {...questionHeading}
      >
        {inBlock ? questionText : <div className="flow-root">{questionText}</div>}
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
      {frame === "block" ||
      displayedAsk.block_id == null ||
      displayedAsk.block_artifact === undefined ? null : (
        <p
          className={`mt-2 text-sm ${tooltips ? `${linkText} ${linkHoverText}` : ON_PAGE.link}`}
          data-quote-skip=""
          {...marks?.pageChrome}
        >
          <AskBlockLink ask={displayedAsk} />
        </p>
      )}
    </>
  );
  const turnRegion = (
    <div className="contents" data-ask-turn-region="" key="turn">
      <AskTurnLine
        agentNames={agentNames}
        ask={displayedAsk}
        handOn={menu.handOn}
        marks={marks}
        quiet={outline}
        turnHolder={turnHolder}
        viewer={viewer}
      />
    </div>
  );
  const framedQuestion = (
    <>
      {question}
      <div className="mt-3 empty:hidden" data-ask-about="">
        {about}
      </div>
    </>
  );
  const choices = (
    <>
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
      {approvalFoot !== undefined ||
      options === null ||
      (framed && isApproval && !approvalAwaits) ? null : (
        <div className={outline ? "mt-1" : "mt-3"} ref={inBlock ? undefined : optionsBox}>
          {options}
        </div>
      )}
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
  const inlineForm = footApart ? null : heldForm;
  const foot =
    answerFirst && !inFoot
      ? [inlineForm, threadBlock]
      : [threadBlock, inFoot ? turnRegion : null, inlineForm];
  const rest = (
    <>
      {framed ? (
        <>
          {byline}
          {boxSlot === null ? instructionsBox : null}
          {framedQuestion}
        </>
      ) : outline ? (
        <>
          {ruleLine}
          {boxSlot === null ? instructionsBox : null}
          {question}
        </>
      ) : (
        <CardAskHeader
          Asker={AskAsker}
          agentNames={agentNames}
          ask={displayedAsk}
          lead={
            inBlock
              ? undefined
              : {
                  approval: isApproval && kindWords,
                  urgency: drawsUrgencyWord ? urgency : undefined,
                }
          }
          marks={marks}
          owner={askOwner}
          rewrite={isApproval ? undefined : rewriting.badge}
          thread={threadQuery.data}
        >
          {ruleLine}
          {boxSlot === null ? instructionsBox : null}
          {question}
        </CardAskHeader>
      )}
      {boxSlot === null || instructionsBox === null ? null : createPortal(instructionsBox, boxSlot)}
      {choices}
      {inFoot ? null : turnRegion}
      {changedLine}
      {documents !== undefined
        ? [
            threadBlock,
            <div
              className={`mt-4 min-w-0 ${AFTER_RULED_THREAD}`}
              data-ask-documents=""
              key="documents"
            >
              {documents}
            </div>,
            inFoot ? turnRegion : null,
            inlineForm,
          ]
        : foot}
      <AskMenuOverlays {...menu.overlays} />
    </>
  );

  const controls = (
    <div
      className="@container/ask-body"
      data-ask-answering=""
      data-ask-body=""
      ref={setOwnRoot}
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
  return (
    <>
      {decisionQuestion}
      {awaitsBlock
        ? null
        : blockSlots === undefined
          ? controls
          : inQuestionBlock(
              blockSlots,
              <>
                {framedQuestion}
                {choices}
                {inFoot ? null : turnRegion}
                {changedLine}
              </>,
              <>
                {foot}
                <AskMenuOverlays {...menu.overlays} />
              </>
            )}
      {footApart ? heldForm : null}
    </>
  );
}
