import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { type MutationKey, useQuery } from "@tanstack/react-query";
import {
  Component,
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";

import type { WriteBounds } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import type { AskRewriteAnswer } from "../../api/types";
import { ARM_ON_PRESS, firstFocusableIn } from "../../components/focus-place";
import { heldPress } from "../../components/held-press";
import { UrgencyWord } from "../../components/list/urgency";
import { askUrgency } from "../../components/list/urgency-words";
import { QueryError } from "../../components/QueryError";
import { RefusableButton } from "../../components/RefusableButton";
import { Dot, KindBullet } from "../../components/RowMarks";
import { useTooltips } from "../../components/tooltips";
import { TIMING_ACTION } from "../../lib/timing-contract";
import { usePressCapture } from "../../lib/usePressCapture";
import {
  askQuestionProse,
  bgTransparent,
  growingField,
  inlineWarningText,
  pageKindBullet,
  pageKindTag,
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
  primaryButtonBg,
  primaryButtonEnabledHoverBg,
  secondaryButton,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import type { AgentNames } from "../conversation/CachedAuthor";
import { MentionField } from "../conversation/MentionField";
import { type AskAnswerActions, AskAnswerArea } from "../inbox/AskAnswerArea";
import { askDocumentProject, askUploadOwner, UnsentBox } from "../inbox/AskThread";
import { clarificationFailure } from "../inbox/answer-failure";
import { focusAnswerField } from "../inbox/answer-place";
import type { OwnedAsk } from "../inbox/ask-name";
import { originalOption } from "../inbox/ask-rewrite";
import { askTurnHolder } from "../inbox/ask-turn";
import { useBlockQuestion } from "../inbox/block-question";
import { ASK_OPTION_KEYS, OptionDigitsContext } from "../inbox/option-digits";
import { RewriteBadge } from "../inbox/RewriteBadge";
import { handOffFocus, useAnswerFormFocus } from "../inbox/useAnswerFormFocus";
import { type AskAnswerForm, useAnswerWords } from "../inbox/useAskAnswerForm";
import { REF_PICKER_ASK_ANSWER_WORDS } from "../refs/ref-picker";
import type { DocumentOwner } from "../refs/routes";
import { askTextSource } from "../refs/text-references";
import { useMediaQuery } from "../shell/useDialog";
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
import {
  ASK_APPROVAL_WORDS,
  ASK_CARD_WORDS,
  ASK_FORM_WORDS,
  ASK_LINE_WORDS,
} from "./ask-body-words";
import { type AskPalette, type AskTextRenderer, ownPart, type TextMarks } from "./ask-text";
import { BlockQuestionSlot, useBlockQuestionPlacement } from "./block-question";
import { EarlierApproval } from "./EarlierApproval";
import { QuestionScroll } from "./question-scroll";
import { BlockInstructionsSlot, RewriteInstructionsBox } from "./RewriteInstructionsBox";
import { type AnswerQuote, useAnswerQuote } from "./useAnswerQuote";
import { useAskCardMenu } from "./useAskCardMenu";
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

type DecisionQuestionProps = {
  readonly slot: HTMLElement | null;
  readonly children: ReactNode;
};

class DecisionQuestion extends Component<DecisionQuestionProps, object, HTMLElement | null> {
  private readonly scroll = new QuestionScroll();

  getSnapshotBeforeUpdate({ slot }: DecisionQuestionProps): HTMLElement | null {
    const frame = slot?.parentElement;
    if (
      this.props.slot !== null ||
      !frame?.isConnected ||
      slot?.querySelector("[data-ask-question]") == null
    ) {
      return null;
    }
    this.scroll.capture(frame);
    return frame;
  }

  componentDidUpdate(
    _props: DecisionQuestionProps,
    _state: object,
    frame?: HTMLElement | null
  ): void {
    if (frame == null) return;
    if (frame.isConnected) this.scroll.restore();
    else this.scroll.release();
  }

  componentWillUnmount(): void {
    this.scroll.release();
  }

  render(): ReactNode {
    return this.props.children;
  }
}

type AnswerRefusalName = "answer" | "anyway" | "askBack";

const OUTLINE_FIELD = `block w-full resize-none p-0 text-page-ink outline-none placeholder:text-page-quiet forced-colors:outline-1 forced-colors:outline-solid ${bgTransparent}`;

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

export interface AskBodyProps {
  agentNames: AgentNames;
  answerFirst?: boolean;
  artifactSlug?: string;
  ask: OwnedAsk;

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
  answerFirst = false,
  artifactSlug,
  ask,

  documentLink,
  form,
  frame,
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
    answers,
    askChanged,
    askedBack,
    canChangeAnswer,
    cancelChanging,
    changing,
    choiceShown,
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
  const outline = frame === "outline";
  const inBlock = frame !== "card";
  const optionDigits = useContext(OptionDigitsContext);
  const showOptionDigits = optionDigits?.kind === "row" || optionDigits?.askId === displayedAsk.id;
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
  }, [answerFieldRef, reasonRequired, reasonFieldShownBefore]);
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
  const [askerOpen, setAskerOpen] = useState(false);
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
  const optionsBox = useGrowingBox(!inBlock && drafting, drafting);
  const decisionQuestion =
    questionSlot === null ||
    (placement.wording === undefined && placement.savedQuestion === undefined)
      ? null
      : createPortal(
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
        );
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
    ) : (
      <div className="flex gap-2">
        {menu.splitButton({
          onRefusedPress: menu.asksBack ? refusedPress.askBack : refusedPress.answer,
          reasonId: menu.asksBack ? reasonId.askBack : reasonId.answer,
          size: outline ? "small" : "regular",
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
          actions={answerActions}
          draft={answerText}
          field={(props) => (
            <MentionField
              {...props}
              askAnswer={true}
              className={outline ? undefined : `font-normal ${growingField}`}
              fieldRef={answerFieldRef}
              held={refusing}
              issueKey={displayedAsk.issue_key ?? undefined}
              label={
                menu.asksBack
                  ? ASK_FORM_WORDS.placeholder.ask_back
                  : reasonRequired
                    ? ASK_FORM_WORDS.reason_required
                    : isApproval
                      ? answerPlaceholder
                      : ASK_FORM_WORDS.your_answer
              }
              labelHidden={menu.asksBack || !reasonRequired}
              look={outline ? OUTLINE_FIELD : undefined}
              onKeyDown={props.onKeyDown}
              pickerFloats={outline}
              pickerWords={REF_PICKER_ASK_ANSWER_WORDS}
              placeholder={menu.asksBack ? ASK_FORM_WORDS.placeholder.ask_back : answerPlaceholder}
              project={askDocumentProject(displayedAsk, askOwner)}
              rows={outline ? 1 : props.rows}
              sharedDraft={sharedDraft}
              writing={dispatchWritingBox("ask-answer", "ask-answer")}
            />
          )}
          keySends={choiceShown ? undefined : menu.asksBack ? "askBack" : "answer"}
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

  if (completed !== null) {
    return (
      <>
        {frame === "outline" ? null : (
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
            owner={askOwner}
            palette={palette}
            quoteRef={quote?.record}
            renderText={renderText}
          />
        )}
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
        className={outline ? "min-w-0" : "min-w-0 space-y-2"}
        ref={optionsRef}
        {...(inInbox ? ARM_ON_PRESS : undefined)}
        {...marks?.authorText}
      >
        <legend className="sr-only" {...marks?.pageChrome}>
          {ASK_FORM_WORDS.options}
        </legend>
        {(displayedAsk.options ?? []).map((option, index) => (
          <AskChoiceRow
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
            showHotkey={showOptionDigits}
            showHotkeyOnFocus={optionDigits?.kind === "row"}
            source={source}
          />
        ))}
        {isApproval ? null : (
          <AskChoiceRow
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
            showHotkey={showOptionDigits}
            showHotkeyOnFocus={optionDigits?.kind === "row"}
            source={source}
          />
        )}
      </fieldset>
    );
  const answerForm = (
    <form
      {...(inInbox ? ARM_ON_PRESS : undefined)}
      className={outline ? "mt-1 space-y-1" : "mt-3 space-y-3"}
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
        if (refusing) {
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
  const threadBlock =
    thread === undefined ? null : (
      <div
        className={`${outline ? "mt-1" : "mt-3"} [&:not(:has(:not(:empty)))]:hidden`}
        data-ask-answer-thread=""
        key="thread"
      >
        {thread}
      </div>
    );
  const questionClass = `text-[15px] leading-relaxed font-medium ${tooltips ? `${textPrimaryOnSurface} ${askQuestionProse}` : `${ON_PAGE.ink} ${ON_PAGE.prose}`}`;
  const headerWords = (
    <>
      {ruleLine}
      {boxSlot === null ? instructionsBox : null}
      {inBlock ? (
        questionSlot !== null || ownWording === undefined ? null : (
          <div className={`min-w-0 basis-full ${questionClass}`} data-ask-question="">
            {renderText({
              markdown: ownWording,
              source,
              surface: "ask-card-question",
              tree: originalTree,
            })}
          </div>
        )
      ) : (
        <div
          aria-busy={drafting || undefined}
          aria-live="polite"
          className={`min-w-0 basis-full ${questionClass}`}
          data-ask-card-words=""
          data-ask-question=""
          data-ask-wording={ownWording === undefined ? "saved" : "shown"}
          ref={questionBox}
        >
          <div className="flow-root">
            {renderText({
              markdown: ownWording ?? blockQuestion ?? displayedAsk.question,
              source,
              surface: "ask-card-question",
              tree:
                originalTree ??
                (ownWording === undefined && blockQuestion === undefined
                  ? displayedAsk.question_tree
                  : undefined),
            })}
          </div>
        </div>
      )}
    </>
  );
  const rest = (
    <>
      {outline ? (
        headerWords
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
          {headerWords}
        </AskHeader>
      )}
      {boxSlot === null || instructionsBox === null ? null : createPortal(instructionsBox, boxSlot)}
      {isApproval && documentLink ? (
        <p className={`mt-1 text-sm ${tooltips ? `${linkText} ${linkHoverText}` : ON_PAGE.link}`}>
          <AskApprovalLink ask={displayedAsk} marks={marks} />
        </p>
      ) : null}
      {}
      {displayedAsk.approval === undefined ? null : (
        <EarlierApproval
          agentNames={agentNames}
          approval={displayedAsk.approval}
          marks={marks}
          palette={palette}
        />
      )}
      {options === null ? null : (
        <div className={outline ? "mt-1" : "mt-3"} ref={optionsBox}>
          {options}
        </div>
      )}
      {}
      <div className="contents" data-ask-turn-region="">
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
      {askChanged ? (
        <p
          className={`mt-3 text-sm font-medium ${tooltips ? inlineWarningText : ON_PAGE.warning}`}
          {...marks?.pageChrome}
        >
          {ASK_FORM_WORDS.changed}
        </p>
      ) : null}
      {}
      {answerFirst ? [answerForm, threadBlock] : [threadBlock, answerForm]}
      {menu.overlays}
    </>
  );

  const controls = (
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
        <div className="flex gap-x-2 @max-[15rem]/ask-body:gap-x-1 @max-[15rem]/ask-body:[&>[data-ask-bullet]]:w-2">
          <KindBullet colour={pageKindBullet.question} mark="data-ask-bullet" />
          <div className="min-w-0 flex-1">{rest}</div>
        </div>
      )}
    </div>
  );
  return (
    <>
      {inBlock ? (
        <DecisionQuestion key={displayedAsk.id} slot={questionSlot}>
          {decisionQuestion}
        </DecisionQuestion>
      ) : null}
      {controls}
    </>
  );
}
