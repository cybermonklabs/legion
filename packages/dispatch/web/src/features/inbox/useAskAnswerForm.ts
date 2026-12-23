import { type UseQueryResult, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type Dispatch,
  type FormEvent,
  type ReactNode,
  type RefObject,
  type SetStateAction,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";

import { ApiError, answerAskRequest, api, isSpecFormRefusal } from "../../api/client";
import { inboxThreadsKey, whoAmIQuery } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import { holdReadThrough, readWithinBound } from "../../api/read-bound";
import type {
  AnswerAskInput,
  Ask,
  AskAnswer,
  AskAnswerWithTrees,
  AskEditWithTrees,
  AskRead,
  AskWithTrees,
} from "../../api/types";
import { pressOfWrite, pressWriteOut, type WritePress } from "../../components/focus-place";
import { useHeldThroughAnswer } from "../../components/held-press";
import { useFocusGrant } from "../../components/reader-acts";
import { useTooltips } from "../../components/tooltips";
import { type SubmitGuard, useSubmitGuard } from "../../hooks/useSubmitGuard";
import { beginNamedPress, type NamedPress, registerNamedWrite } from "../../lib/browser-timings";
import { TIMING_MARK } from "../../lib/timing-contract";
import { type DraftUpload, useDraftUpload } from "../artifacts/ArtifactUpload";
import { ASK_FORM_WORDS } from "../ask-body/ask-body-words";
import type { AskAnswered } from "../ask-body/ask-writes";
import {
  type MentionFieldHandle,
  type SharedDraft,
  sharedDraftKey,
} from "../conversation/MentionField";
import { appendToDraft, appendUploadText } from "../conversation/textarea-edit";
import { resetTextareaHistory } from "../conversation/textarea-history";
import {
  type FormRefusalPress,
  pressOfKeptRetry,
  pressOn,
  requestRefusalKey,
  requestVersions,
  setFormRefusal,
  settlePress,
  takeFormRefusalFocus,
  takeFormRefusalReason,
  useFormRefusal,
  useRefusalSurface,
} from "../doc/form-refusals";
import { isViewer } from "../refs/actor";
import { ReferenceReadsHeld } from "../refs/reference-reads-held";
import { ownWords } from "../threads/quote-reply";
import { answerAskInput, keptAnswerPick, keptAnswerText } from "./answer-ask";
import { markAnswerChange, recordChangeEnd } from "./answer-changes";
import {
  type AnswerPick,
  type AnswerWords,
  clearAnswerDraft,
  clearAnswerQuestionBack,
  dropAnswerDraft,
  markAnswerQuestionBack,
  NO_PICK,
  setAnswerDraft,
  setAnswerPick,
  useAnswerDraft,
  useAnswerPick,
  useAnswerQuestionBack,
} from "./answer-drafts";
import { type AskAnswerFailure, answerFailure, withRefusalReason } from "./answer-failure";
import { formPlaceAtPress } from "./answer-form-press";
import { askCommentRequest } from "./ask-comment";
import type { AskPress } from "./ask-writes";
import { clarificationSubject, keptClarificationText } from "./clarification-write";
import { emptyDraftRefusal } from "./draft-store";
import { readInboxAfterSend } from "./inbox-read-back";
import {
  AskAnswerWritesContext,
  AskClarificationWritesContext,
  type OutstandingAnswerWrite,
  useOutstandingAnswerWrite,
} from "./outstanding-answers";
import { askSendReadKey, useInboxAskForm, useInboxSendHold } from "./own-send-landing";
import { invalidateOwnerReads, ownerListKeys } from "./owner-reads";
import { useQuestionLabel } from "./question-label";
import { isQuestionShapedAnswer } from "./question-shaped-answer";
import { useAskThreadRead } from "./useAskThreadRead";

interface UseAskAnswerFormOptions {
  ask: AskWithTrees;
  getAskThread: (id: string) => Promise<AskRead>;
  initialThread?: AskRead;
  initialThreadUpdatedAt?: number;
  onAnswered?: AskAnswered;
  initiallyChanging?: boolean;
  takeInitialChangeFocus?: () => boolean;
  onChangeEnd?: () => void;
  readThread?: boolean;
}

interface AnswerPress extends AskPress {
  readonly inboxSend: boolean;
  readonly input: AnswerAskInput;
  readonly at: FormRefusalPress;
  readonly questionWords: string;
  timing?: NamedPress | undefined;
}

function changesAnswer({ input }: AnswerPress): boolean {
  return input.expected_answer_at !== undefined;
}

/** The press a kept Retry's landing or refusal hands on: the press the reader made the Retry
 *  under, while they have not moved away from it since (`FormRefusalPress.byReader`). */
function readerHandOff(at: FormRefusalPress): WritePress {
  return at.byReader ? (at.handOff ?? null) : null;
}

export function formRefusalVersionsOf(ask: Ask): string | undefined {
  return ask.approval === undefined
    ? undefined
    : requestVersions(ask.approval.documents, {
        artifact_id: ask.approval.artifact_id,
        version: ask.approval.version,
      });
}

interface ClarificationPress extends AskPress {
  readonly questionWords: string;
  readonly text: string;
}

export interface AskAnswerForm {
  readonly answerFailure: AskAnswerFailure | null;
  readonly answerFieldRef: RefObject<MentionFieldHandle | null>;
  readonly answerPlaceholder: string;
  readonly answers: AskAnswerWithTrees[];
  readonly askChanged: boolean;
  /** Why Answer (Save answer) refuses the draft, or null if it can send. The form keeps the
   *  reason it had when the write started until it releases its controls (`refusing`). */
  readonly answerRefusal: string | null;
  readonly answerOut: boolean;
  readonly canChangeAnswer: boolean;
  readonly cancelChanging: () => void;
  readonly changing: boolean;
  readonly choiceShown: boolean;
  readonly clarification: OutstandingAnswerWrite<ClarificationPress>;
  readonly clarificationRefusal: string | null;
  readonly discardClarification: () => void;
  readonly askedBack: { readonly current: boolean };
  readonly closedByReader: { readonly current: boolean };
  readonly completed: AskWithTrees | null;
  readonly displayedAsk: AskWithTrees;
  readonly edits: AskEditWithTrees[];
  readonly formRefusal: ApiError | null;
  readonly inInbox: boolean;
  readonly onFormAttached: (form: HTMLFormElement) => void;
  readonly isApproval: boolean;
  readonly mutation: OutstandingAnswerWrite<AnswerPress>;
  readonly otherSelected: boolean;
  readonly pickHeld: boolean;
  readonly questionBackOut: boolean;
  readonly questionLabel: () => string;
  readonly questionReads: ReactNode;
  readonly reasonFieldShownBefore: { current: boolean };
  readonly reasonRequired: boolean;
  readonly requiresReason: (label: string) => boolean;
  readonly refusing: boolean;
  readonly selectRealOption: (label: string) => void;
  readonly selected: readonly string[];
  readonly sendAnswer: (text: string, event?: Event) => void;
  readonly sendClarification: () => void;
  readonly setQuestionChoice: Dispatch<SetStateAction<boolean>>;
  readonly sharedDraft: SharedDraft | undefined;
  readonly startChanging: () => void;
  readonly submit: (event: FormEvent<HTMLFormElement>, press?: Event) => void;
  readonly submitGuard: SubmitGuard;
  readonly takeChangeFocus: () => boolean;
  readonly takeChoiceFocus: () => boolean;
  readonly takeFormRefusalFocus: (root: Element | null, restoreDisabled: boolean) => boolean;
  readonly toggleOther: () => void;
  readonly threadQuery: UseQueryResult<AskRead, Error>;
  readonly unsettled: string | undefined;
  readonly unsentAnswer: string;
  readonly upload: DraftUpload<string>;
  readonly words: AnswerWords;
}

function answerSubject(askId: string): string {
  return `answer:${askId}`;
}

export function useAnswerWords(words: AnswerWords): string {
  return useSyncExternalStore(words.subscribe, words.read);
}

function useWordsFact<T extends boolean | string | null>(
  words: AnswerWords,
  select: (text: string) => T
): T {
  return useSyncExternalStore(words.subscribe, () => select(words.read()));
}

function changeAnswerWords(): AnswerWords {
  let text = "";
  const listeners = new Set<() => void>();
  return {
    read: () => text,
    set: (next) => {
      const value = typeof next === "function" ? next(text) : next;
      if (value === text) return;
      text = value;
      for (const listener of [...listeners]) listener();
    },
    subscribe: (listener) => {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
  };
}

export function useAskAnswerForm({
  ask,
  getAskThread,
  initialThread,
  initialThreadUpdatedAt,
  initiallyChanging = false,
  onAnswered,
  onChangeEnd,
  readThread = true,
  takeInitialChangeFocus,
}: UseAskAnswerFormOptions): AskAnswerForm {
  const queryClient = useQueryClient();
  const { host: inboxHost, inInbox, onAttach: onFormAttached } = useInboxAskForm();
  const inboxHold = useInboxSendHold(AskAnswerWritesContext, "answer", ask.id);
  const viewer = useQuery({
    ...whoAmIQuery(),
    subscribed: !useContext(ReferenceReadsHeld),
  }).data?.login;
  const [questionChoice, setQuestionChoice] = useState(false);
  const [justAnswered, setJustAnswered] = useState<Ask | null>(null);
  const [landedOn, setLandedOn] = useState<string | undefined>(undefined);
  useEffect(() => {
    if (landedOn === undefined) return;
    return () => {
      dropAnswerDraft(landedOn, "");
    };
  }, [landedOn]);
  const justAnsweredByReader = useRef(false);
  const [keptRefusal, setKeptRefusal] = useState<{
    readonly askId: string;
    readonly error: Error;
  } | null>(null);
  const [askChanged, setAskChanged] = useState(false);
  const [changing, setChanging] = useState(false);
  const [cancelled, setCancelled] = useState(false);
  const [backLanded, setBackLanded] = useState(false);
  const changeFocus = useRef<(() => boolean) | undefined>(undefined);
  const takeChangeFocus = useCallback(() => {
    const take = changeFocus.current;
    changeFocus.current = undefined;
    return take?.() ?? false;
  }, []);
  const choiceFocus = useFocusGrant();
  const draftWords = useAnswerDraft(ask.id);
  const draftQuestionBack = useAnswerQuestionBack(ask.id);
  const [changeWords] = useState(changeAnswerWords);
  const words = changing ? changeWords : draftWords;
  const setAnswerText = words.set;
  const [draftPick, setDraftPick] = useAnswerPick(ask.id);
  const [changePick, setChangePick] = useState<AnswerPick>(NO_PICK);
  const pick = changing ? changePick : draftPick;
  const setPick = changing ? setChangePick : setDraftPick;
  const selected = pick.selected;
  const otherSelected = pick.other;
  const setSelected = (next: SetStateAction<readonly string[]>) =>
    setPick((current) => ({
      held: false,
      other: current.other,
      selected: typeof next === "function" ? next(current.selected) : next,
    }));
  const setOtherSelected = (other: boolean) =>
    setPick((current) => ({ ...current, held: false, other }));
  const inboxReadsAfterAnswer = inboxHold?.pending === true && !inboxHold.writing;
  const pickHeld =
    (pick.held || landedOn === ask.id || inboxReadsAfterAnswer) &&
    selected.length === 0 &&
    !otherSelected;
  const replacing = useRef<AskAnswer | undefined>(undefined);
  const formRefusalKey = requestRefusalKey(ask.id);
  const refusalSurface = useRefusalSurface();
  const takeRefusalFocus = useCallback(
    (root: Element | null, restoreDisabled: boolean) =>
      takeFormRefusalFocus(formRefusalKey, refusalSurface, root, {
        kind: "answerForm",
        restoreDisabled,
      }),
    [formRefusalKey, refusalSurface]
  );
  const initialChangeConsumed = useRef(false);
  const submitGuard = useSubmitGuard();
  const threadQuery = useAskThreadRead({
    ask,
    enabled: readThread,
    getAskThread,
    initialThread,
    initialThreadUpdatedAt,
  });
  const edits = threadQuery.data?.edits ?? [];
  const answers = threadQuery.data?.answers ?? [];
  const drawnFor = (press: AskPress) => press.ask.id === ask.id;
  const setAnswerTextOf = (askId: string, next: SetStateAction<string>) => {
    if (askId === ask.id) setAnswerText(next);
    else setAnswerDraft(askId, next);
  };
  const answerFieldRef = useRef<MentionFieldHandle | null>(null);
  const resetLandedAnswer = (askId: string) =>
    resetTextareaHistory(
      askId === ask.id && changing
        ? (answerFieldRef.current?.textarea() ?? null)
        : sharedDraftKey({ askId, store: "answer" }),
      ""
    );
  const question = useQuestionLabel(ask);
  /** The open change's own mark in `answer-changes.ts`, set while the change is open. */
  const changeMark = useRef<symbol | null>(null);
  // The reader's own act ends the open change - Cancel, their Save that landed, a refusal of that
  // Save that closes the form, or a kept Retry of it that did either - with that act's own press
  // (`recordChangeEnd`), and lets go of the change's mark at once: a row the Inbox kept only for
  // the change goes in the commit that takes the form away, not a commit later in the effect's
  // cleanup, so the Inbox reads the row as gone in the commit that loses the focus.
  const endChange = (press: WritePress) => {
    const mark = changeMark.current;
    if (mark === null) return;
    recordChangeEnd(ask.id, press);
    markAnswerChange(ask.id, mark, false);
  };
  // A refusal of an answer, whichever press it answers: the card's own (`onError`), or a kept
  // Retry's refusal this card is chosen to receive (`onKeptError`, `KeptRetryHold`).
  // Dispatch refuses either for the same reasons, and the card answers the same way. It answers
  // whether the refusal is kept for the request, which outlives the card (`setFormRefusal`), so an
  // Inbox holds nothing of a kept answer's refusal of the form a second time (`onKeptError`).
  const handleAnswerRefusal = ({
    error,
    targetAsk,
    at,
    isCurrent,
    fromKept,
    press,
  }: {
    readonly error: Error;
    /** The ask the answer was to. */
    readonly targetAsk: Ask;
    /** The press a refusal of the form gives its focus back to. */
    readonly at: FormRefusalPress;
    /** Whether the form is drawn for `targetAsk` now. */
    readonly isCurrent: boolean;
    /** Whether no press of this form made the answer, so the card keeps the refusal to say
     *  (`keptRefusal`): it is no error of the form's own write. */
    readonly fromKept: boolean;
    /** The press the refused write began under: the reader's own act that a refusal closing the
     *  form ends the change by. */
    readonly press: WritePress;
  }): boolean => {
    if (error instanceof ApiError && error.code === "ASK_EDITED") {
      if (isCurrent) {
        setAskChanged(true);
        setPick((current) => ({
          ...current,
          held: current.held || ownWords(words.read()).trim() !== "",
        }));
      }
      void queryClient.invalidateQueries({ queryKey: ["ask-thread", targetAsk.id] });
      settlePress(at);
    }
    if (
      error instanceof ApiError &&
      (error.code === "ASK_ANSWER_CHANGED" ||
        error.code === "NOT_ANSWERER" ||
        error.code === "ASK_APPROVAL_REVIEW")
    ) {
      void queryClient.invalidateQueries({ queryKey: ["ask-thread", targetAsk.id] });
      settlePress(at);
      if (isCurrent) {
        endChange(press);
        replacing.current = undefined;
        setJustAnswered(null);
        setChanging(false);
      }
    }
    if (isSpecFormRefusal(error)) {
      const reason = error.changesReason ?? "";
      setAnswerTextOf(targetAsk.id, (note) => withRefusalReason(reason, note));
      setFormRefusal(requestRefusalKey(targetAsk.id), { error, press: at });
      return true;
    }
    if (fromKept) {
      settlePress(at);
      setKeptRefusal({ askId: targetAsk.id, error });
    }
    return false;
  };
  const keptPressOf = (id: number) =>
    pressOfKeptRetry(queryClient, id, refusalSurface, formRefusalVersionsOf(displayedAsk));
  const mutation = useOutstandingAnswerWrite(AskAnswerWritesContext, ask.id, {
    drawnFor: answerSubject(ask.id),
    label: (press: AnswerPress) => `Answer to “${press.questionWords}”`,
    made: ASK_FORM_WORDS.stopped.answer_done,
    onKeptError: (error, write) => {
      const at = keptPressOf(write.id);
      return handleAnswerRefusal({
        error,
        targetAsk: ask,
        at,
        isCurrent: true,
        fromKept: true,
        press: readerHandOff(at),
      });
    },
    onKeptSuccess: (updatedAsk, write, body) => {
      const at = keptPressOf(write.id);
      justAnsweredByReader.current = at.byReader;
      settlePress(at);
      setKeptRefusal(null);
      setFormRefusal(requestRefusalKey(ask.id), undefined);
      replacing.current = undefined;
      endChange(readerHandOff(at));
      setChanging(false);
      setJustAnswered(updatedAsk);
      const sentText = updatedAsk === null ? keptAnswerText(body) : (updatedAsk.answer?.text ?? "");
      if (sentText !== undefined && dropAnswerDraft(ask.id, sentText)) {
        resetTextareaHistory(sharedDraftKey({ askId: ask.id, store: "answer" }), "");
      }
      onAnswered?.(ask.id);
      // The reads that draw the landing: the Inbox's, which takes the row away, its thread reads,
      // whose dismissed list the answer moves the ask's thread to, and Done's answers.
      void queryClient.invalidateQueries({ queryKey: ["ask-thread", ask.id] });
      void queryClient.invalidateQueries({ queryKey: ["me", "answers"] });
      void queryClient.invalidateQueries({ queryKey: inboxThreadsKey });
      void invalidateOwnerReads(queryClient, ask);
    },
    request: (press: AnswerPress) => answerAskRequest(press.ask.id, press.input),
    write: (press: AnswerPress, bounds) => {
      if (press.timing !== undefined) {
        registerNamedWrite(bounds.key, press.timing);
        delete press.timing;
      }
      return api.answerAsk(press.ask.id, press.input, bounds);
    },
    subject: (press: AnswerPress) => answerSubject(press.ask.id),
    removesRow: (press) => !changesAnswer(press) && !press.inboxSend,
    // A change of a recorded answer leaves the row where it is (`OutstandingAnswerWrites.pressOf`).
    takesRow: (press) => !changesAnswer(press),
    refreshesUnanswered: (press) => press.inboxSend,
    onPress: (press) => {
      if (!press.inboxSend) return;
      if (!changesAnswer(press)) inboxHost?.onAskSendStart(press, true);
    },
    onError: (error, press, _before, focus) => {
      if (press.inboxSend) inboxHost?.onAskSendRefused(press);
      handleAnswerRefusal({
        error,
        targetAsk: press.ask,
        at: press.at,
        isCurrent: drawnFor(press),
        fromKept: false,
        press: focus,
      });
    },
    onSettled: () => {
      submitGuard.release();
    },
    onSuccess: (updatedAsk, press, focus) => {
      setFormRefusal(requestRefusalKey(press.ask.id), undefined);
      settlePress(press.at);
      const changed = changesAnswer(press);
      if (drawnFor(press)) {
        justAnsweredByReader.current = true;
        replacing.current = undefined;
        endChange(focus);
        setChanging(false);
        setJustAnswered(updatedAsk);
        if (!changed) setLandedOn(press.ask.id);
      }
      resetLandedAnswer(press.ask.id);
      setAnswerTextOf(press.ask.id, "");
      if (!drawnFor(press) && !changed) dropAnswerDraft(press.ask.id);
      if (changed || updatedAsk === null) {
        if (updatedAsk?.answer != null) {
          const changedAnswer = updatedAsk.answer;
          replaceQueryData<AskRead>(queryClient, ["ask-thread", press.ask.id], (current) =>
            current === undefined
              ? undefined
              : {
                  ...current,
                  answers: [...(current.answers ?? []), changedAnswer],
                  ask: updatedAsk,
                }
          );
        }
      }
      if (!press.inboxSend) {
        if (changed || updatedAsk === null) {
          void queryClient.invalidateQueries({ queryKey: ["ask-thread", press.ask.id] });
          void queryClient.invalidateQueries({ queryKey: ["me", "answers"] });
        }
        if (!changed) onAnswered?.(press.ask.id);
        void invalidateOwnerReads(queryClient, press.ask);
        return;
      }
      const keys = ownerListKeys(press.ask);
      const blockDocument = press.ask.block_artifact?.id;
      if (press.ask.issue_key !== null && blockDocument !== undefined) {
        keys.push(["artifact", blockDocument]);
      }
      if (changed || updatedAsk === null) {
        keys.push(["ask-thread", press.ask.id], ["me", "answers"]);
      }
      for (const queryKey of keys) void queryClient.invalidateQueries({ queryKey });
      const readBack = holdReadThrough(
        queryClient,
        askSendReadKey("answer", press.ask.id),
        readInboxAfterSend(queryClient),
        focus
      );
      if (!changed) {
        if (inboxHost === null) onAnswered?.(press.ask.id);
        else inboxHost.onAskSendLanded(press, readBack);
      }
    },
  });
  const clarification = useOutstandingAnswerWrite(AskClarificationWritesContext, ask.id, {
    drawnFor: clarificationSubject(ask.id),
    label: (press: ClarificationPress) => `Question back on “${press.questionWords}”`,
    made: ASK_FORM_WORDS.stopped.clarification_done,
    onKeptSuccess: (comment, _write, body) => {
      const sentText = comment?.body ?? keptClarificationText(body);
      if (sentText !== undefined) {
        clearAnswerQuestionBack(ask.id, sentText);
        if (clearAnswerDraft(ask.id, sentText)) {
          resetTextareaHistory(sharedDraftKey({ askId: ask.id, store: "answer" }), "");
        }
      }
      setQuestionChoice(false);
      void queryClient.invalidateQueries({ queryKey: ["ask-thread", ask.id] });
      void invalidateOwnerReads(queryClient, ask);
    },
    removesRow: () => false,
    onSettled: () => {
      submitGuard.release();
    },
    onSuccess: (_comment, press, focus) => {
      resetLandedAnswer(press.ask.id);
      setAnswerTextOf(press.ask.id, "");
      if (drawnFor(press)) {
        setQuestionChoice(false);
        setBackLanded(true);
      }
      // A clarification hands the turn to the asker: every surface that renders this ask from
      // its owner's list (a decision block reads `["asks", key]`) must see the new `waiting_on`,
      // not just the Inbox. The press the question back began under stays the reader's through
      // those reads, which take its row away, while the form is free for an answer meanwhile.
      const drawn = pressWriteOut(focus);
      void readWithinBound(
        Promise.all([
          queryClient.invalidateQueries({ queryKey: ["ask-thread", press.ask.id] }),
          invalidateOwnerReads(queryClient, press.ask),
        ])
      ).then(drawn);
    },
    request: (press: ClarificationPress) => askCommentRequest(press.ask, press.text),
    subject: (press: ClarificationPress) => clarificationSubject(press.ask.id),
  });

  const threadAsk = threadQuery.data?.ask;
  const displayedAsk =
    threadAsk !== undefined && (askChanged || threadAsk.state !== "open") ? threadAsk : ask;
  const formRefusal = useFormRefusal(formRefusalKey, formRefusalVersionsOf(displayedAsk));
  const pickedFor = useRef<ApiError | undefined>(undefined);
  useLayoutEffect(() => {
    if (formRefusal === pickedFor.current) return;
    pickedFor.current = formRefusal;
    if (formRefusal !== undefined) {
      setPick((current) => ({ ...current, held: false, selected: ["Request changes"] }));
    }
  }, [formRefusal, setPick]);
  const offeredOptions = displayedAsk.options;
  const takesSeveral = displayedAsk.multiple;
  const clarificationRefusal = useWordsFact(words, emptyDraftRefusal);
  const boxHoldsWords = clarificationRefusal === null;
  useLayoutEffect(() => {
    if (offeredOptions == null || offeredOptions.length === 0) return;
    const offered = new Set(offeredOptions.map((option) => option.label));
    setPick((current) => {
      const stillOffered = current.selected.filter((label) => offered.has(label));
      const kept = takesSeveral ? stillOffered : stillOffered.slice(0, 1);
      if (kept.length === current.selected.length) return current;
      const held = current.held || (kept.length === 0 && !current.other && boxHoldsWords);
      return { ...current, held, selected: kept };
    });
  }, [boxHoldsWords, offeredOptions, setPick, takesSeveral]);
  const keptAnswerBody = mutation.kept?.body ?? mutation.keptPendingRequest?.body;
  const seededFrom = useRef<unknown>(undefined);
  useLayoutEffect(() => {
    if (keptAnswerBody === undefined || keptAnswerBody === seededFrom.current) return;
    seededFrom.current = keptAnswerBody;
    const kept = keptAnswerPick(keptAnswerBody);
    if (kept === undefined) return;
    const offered = new Set((offeredOptions ?? []).map((option) => option.label));
    const seed = { ...kept, selected: kept.selected.filter((label) => offered.has(label)) };
    setAnswerPick(ask.id, (current) => {
      if (current.other || current.selected.length > 0) return current;
      if (current.held && !seed.other && seed.selected.length === 0) return current;
      return seed;
    });
  }, [ask.id, keptAnswerBody, offeredOptions]);
  useEffect(() => {
    if (formRefusal === undefined || !takeFormRefusalReason(formRefusalKey)) return;
    const reason = formRefusal.changesReason ?? "";
    setAnswerText((note) => withRefusalReason(reason, note));
  }, [formRefusal, formRefusalKey, setAnswerText]);
  const recordedAsk = justAnswered ?? (displayedAsk.state === "open" ? null : displayedAsk);
  const canChangeAnswer =
    recordedAsk !== null &&
    recordedAsk.kind !== "approval" &&
    recordedAsk.state === "answered" &&
    recordedAsk.answer !== null &&
    isViewer({ id: recordedAsk.answer.user, kind: "user" }, viewer);
  const startChanging = (takeFocus?: () => boolean) => {
    if (!canChangeAnswer || recordedAsk?.answer === null || recordedAsk === null) return;
    changeFocus.current = takeFocus;
    const current = recordedAsk.answer;
    const realSelected = (current.selected ?? []).filter((label) =>
      (recordedAsk.options ?? []).some((option) => option.label === label)
    );
    replacing.current = current;
    mutation.reset();
    setChangePick({
      held: false,
      other: realSelected.length === 0 && current.text !== null && current.text !== "",
      selected: realSelected,
    });
    changeWords.set(current.text ?? "");
    setQuestionChoice(false);
    setChanging(true);
  };
  // Cancelling leaves the recorded answer where it was recorded: the box's words fall back to the
  // draft that stood before the change, which is empty on a card the reader only read. The change
  // ends by Cancel's own press (`endChange`).
  const cancelChanging = () => {
    replacing.current = undefined;
    endChange(pressOfWrite());
    mutation.reset();
    setChanging(false);
    setCancelled(true);
  };
  useEffect(() => {
    if (!initiallyChanging || initialChangeConsumed.current) return;
    if (viewer === undefined || recordedAsk === null) return;
    initialChangeConsumed.current = true;
    if (canChangeAnswer) startChanging(takeInitialChangeFocus);
    else onChangeEnd?.();
  });
  const changeWasOpen = useRef(false);
  useEffect(() => {
    if (changing) {
      changeWasOpen.current = true;
    } else if (changeWasOpen.current) {
      changeWasOpen.current = false;
      onChangeEnd?.();
    }
  });
  useEffect(() => {
    if (!changing) return;
    const form = Symbol(ask.id);
    changeMark.current = form;
    markAnswerChange(ask.id, form, true);
    return () => {
      markAnswerChange(ask.id, form, false);
      if (changeMark.current === form) changeMark.current = null;
    };
  }, [ask.id, changing]);
  const hasOptions = (displayedAsk.options ?? []).length > 0;
  const isApproval = displayedAsk.kind === "approval";
  const answerPending = inboxHold?.pending ?? mutation.isPending;
  const answerWriting = inboxHold?.writing ?? mutation.isPending;
  // The hold keeps the hand-off of the press live as long, so a form that leaves with its row
  // hands the focus on as the press's doing (`causedByReader`). A form drawn again attaches to
  // the Inbox a commit after its first draw (`inInbox`), so the attempt already out then would
  // look like one that began there: while it is the newest attempt, the form holds no press, as a
  // control first drawn while its write is out holds none (`useHeldThroughAnswer`). A later
  // attempt, a Retry among them, is one the form saw begin, so it holds the press that began it.
  const answerHeld = mutation.variables?.ask.id === ask.id && answerPending;
  // The newest attempt of the Inbox's answer of the ask, by its order, which a Retry renews.
  const answerAttempt = useContext(AskAnswerWritesContext)?.of(ask.id).order;
  // Recorded at each commit before the form attaches, and kept from then on.
  const attemptOutAtAttach = useRef<number | undefined>(undefined);
  useLayoutEffect(() => {
    if (!inInbox) attemptOutAtAttach.current = answerHeld ? answerAttempt : undefined;
  }, [answerAttempt, answerHeld, inInbox]);
  const outAtAttach = attemptOutAtAttach.current;
  const sawAnswerBegin =
    outAtAttach === undefined || (answerAttempt !== undefined && answerAttempt !== outAtAttach);
  useHeldThroughAnswer(inInbox && answerHeld, sawAnswerBegin ? undefined : null);
  // A kept answer's Retry stays drawn and held only while its write is out again (`AskBody`): the
  // note leaves as the write lands, so this hold keeps the Retry's press live until the write and
  // its commit are drawn, where the change it ends is the reader's (`endChange`).
  const keptRetryPress = useRef<WritePress>(null);
  useHeldThroughAnswer(mutation.keptPending, keptRetryPress.current);
  const answerOut = answerWriting || mutation.keptPending;
  const questionBackOut = clarification.isPending || clarification.keptPending;
  const isSubmitting = answerPending || mutation.keptPending || questionBackOut;
  const requiresReason = (label: string): boolean => isApproval && label === "Request changes";
  const reasonRequiredFor = selected.find(requiresReason);
  const reasonRequired = reasonRequiredFor !== undefined;
  function canSubmitAnswer(): boolean {
    if (isApproval) {
      return selected.length > 0 && (!reasonRequired || boxHoldsWords);
    }
    if (!hasOptions) {
      return boxHoldsWords;
    }
    if (otherSelected) {
      return boxHoldsWords;
    }
    return selected.length > 0;
  }
  const canAnswer = canSubmitAnswer();
  const submitHint =
    reasonRequired && !boxHoldsWords
      ? `${ASK_FORM_WORDS.reason_hint} ${reasonRequiredFor}`
      : undefined;
  const failedQuestionBack =
    clarification.kept !== undefined
      ? keptClarificationText(clarification.kept.body)
      : clarification.error !== null && clarification.variables?.ask.id === ask.id
        ? clarification.variables.text
        : undefined;
  const holdsFailedQuestionBack = useWordsFact(
    words,
    (text) =>
      draftQuestionBack !== "" &&
      failedQuestionBack !== undefined &&
      failedQuestionBack.trim() !== "" &&
      text.trim() === failedQuestionBack.trim()
  );
  const holdsDraftQuestionBack = useWordsFact(
    words,
    (text) =>
      draftQuestionBack !== undefined &&
      draftQuestionBack !== "" &&
      text.trim() === draftQuestionBack.trim()
  );
  const answerRefusal = holdsFailedQuestionBack
    ? ASK_FORM_WORDS.refused.question_back
    : holdsDraftQuestionBack
      ? ASK_FORM_WORDS.refused.question_back_no_retry
      : (submitHint ?? (canAnswer ? null : ASK_FORM_WORDS.refused.answer));
  const answerPlaceholder = reasonRequired
    ? ASK_FORM_WORDS.placeholder.why
    : isApproval && selected.includes("Approve")
      ? ASK_FORM_WORDS.placeholder.note
      : selected.length > 0
        ? ASK_FORM_WORDS.placeholder.add_note
        : ASK_FORM_WORDS.placeholder.own_words;
  const sendAnswer = (text: string, event?: Event) => {
    if (answerRefusal !== null) return;
    submitGuard.guard(() => {
      setKeptRefusal(null);
      setFormRefusal(formRefusalKey, undefined);
      const answerSelection = isApproval || hasOptions ? selected : [];
      mutation.mutate({
        ask,
        at: pressOn(refusalSurface, formRefusalVersionsOf(displayedAsk), formPlaceAtPress()),
        inboxSend: inInbox,
        input: answerAskInput(displayedAsk, answerSelection, text, replacing.current),
        questionWords: question.line(),
        timing: beginNamedPress(TIMING_MARK.askAnswer, event, displayedAsk.issue_key),
      });
    });
  };

  const selectRealOption = (label: string) => {
    setQuestionChoice(false);
    if (displayedAsk.multiple) {
      setSelected((current) =>
        current.includes(label)
          ? current.filter((currentLabel) => currentLabel !== label)
          : [...current, label]
      );
      return;
    }
    setSelected([label]);
    setOtherSelected(false);
  };

  const toggleOther = () => {
    setQuestionChoice(false);
    if (displayedAsk.multiple) {
      const other = !otherSelected;
      if (!other) resetTextareaHistory(answerFieldRef.current?.textarea() ?? null, "");
      setOtherSelected(other);
      if (!other) setAnswerText("");
      return;
    }
    setSelected([]);
    setOtherSelected(true);
  };

  const submit = (event: FormEvent<HTMLFormElement>, press?: Event) => {
    event.preventDefault();
    if (answerRefusal !== null) return;
    const text = words.read();
    if (!isApproval && !hasOptions && isQuestionShapedAnswer(ownWords(text).trim())) {
      choiceFocus.grant();
      setQuestionChoice(true);
      return;
    }
    sendAnswer(text, press);
  };
  const sendClarification = () => {
    if (clarificationRefusal !== null) return;
    const text = words.read();
    submitGuard.guard(() => {
      markAnswerQuestionBack(ask.id, text);
      clarification.mutate({ ask, questionWords: question.line(), text });
    });
  };
  const discardClarification = () => {
    const kept = clarification.kept;
    if (kept === undefined) return;
    const text = keptClarificationText(kept.body);
    if (text !== undefined) clearAnswerQuestionBack(ask.id, text);
    kept.discard();
  };
  const completed = changing || inboxHold?.pending === true ? null : recordedAsk;
  if (completed === null && cancelled) setCancelled(false);
  const ownAnswer = !inInbox && justAnswered === null && mutation.variables?.ask.id === ask.id;
  const answerReadAgain = ownAnswer && mutation.isSuccess;
  const closedByReader = useRef(false);
  closedByReader.current =
    completed !== null &&
    ((justAnswered !== null && justAnsweredByReader.current) ||
      cancelled ||
      answerReadAgain ||
      (ownAnswer && mutation.isPending));
  const { reset: spendAnswer } = mutation;
  useEffect(() => {
    if (completed !== null && answerReadAgain) spendAnswer();
  }, [answerReadAgain, completed, spendAnswer]);
  const unsentAnswer = useWordsFact(words, (text) =>
    completed !== null && justAnswered === null ? text : ""
  );
  const reasonFieldShownBefore = useRef(false);
  const upload = useDraftUpload((text: string, askId: string) => {
    const field = askId === ask.id ? (answerFieldRef.current?.textarea() ?? null) : null;
    appendUploadText(field, words.read(), text, () => {
      setAnswerTextOf(askId, (current) => appendToDraft(current, text));
      if (askId === ask.id) setQuestionChoice(false);
    });
  });
  const tooltips = useTooltips();
  // Hold the form on both surfaces while a write is out. Inside NoTooltips also wait for
  // the newer thread read if the write started one. Until it arrives, stale options could
  // send a second answer. A failed read releases the hold too. While held, the buttons
  // keep their pre-write refusal reasons and the question-shaped choice stays drawn, so
  // clearing the draft cannot remove the focused control before the hand-off.
  const waitsForRead = !tooltips;
  const landedWrite = Math.max(
    !inInbox && mutation.isSuccess ? mutation.submittedAt : 0,
    clarification.isSuccess ? clarification.submittedAt : 0
  );
  // The landing is recorded while rendering, React's pattern for state derived from a change: an
  // effect would let one render between the landing and the record reach the screen, and a press
  // then would be taken. `readAfter` is when the thread read on the page at the landing was made;
  // the form waits for a newer one while the thread is being read inside `NoTooltips`.
  // Outside, there is no read to wait for, so nothing is recorded.
  const [landing, setLanding] = useState<{ readAfter: number | null; write: number }>({
    readAfter: null,
    write: landedWrite,
  });
  const landedNow = landedWrite > landing.write;
  let readAfter = landedNow ? threadQuery.dataUpdatedAt : landing.readAfter;
  const awaitingRead =
    waitsForRead &&
    readAfter !== null &&
    threadQuery.isFetching &&
    threadQuery.dataUpdatedAt <= readAfter;
  if (!awaitingRead) readAfter = null;
  if (waitsForRead && (landedNow || readAfter !== landing.readAfter)) {
    setLanding({ readAfter, write: Math.max(landedWrite, landing.write) });
  }
  // Every held control and each way to submit reads the same refusal.
  const refusing = isSubmitting || awaitingRead;
  const formNow = { answerRefusal, choice: questionChoice, clarificationRefusal };
  const [heldForm, setHeldForm] = useState<typeof formNow | null>(null);
  const held = refusing ? (heldForm ?? formNow) : null;
  if (held !== heldForm) setHeldForm(held);
  const shown = held ?? formNow;
  if (questionChoice && backLanded) setBackLanded(false);
  const askedBack = useRef(false);
  askedBack.current = !shown.choice && backLanded;
  const pressFailure =
    mutation.error === null || isSpecFormRefusal(mutation.error)
      ? null
      : answerFailure({ error: mutation.error, method: mutation.method });
  const keptFailure =
    keptRefusal !== null && keptRefusal.askId === ask.id
      ? answerFailure({ error: keptRefusal.error, method: undefined })
      : null;
  const keptAnswer = mutation.kept;
  const answerMutation =
    keptAnswer === undefined
      ? mutation
      : {
          ...mutation,
          kept: {
            ...keptAnswer,
            retry: () => {
              keptRetryPress.current =
                pressOn(refusalSurface, formRefusalVersionsOf(displayedAsk), formPlaceAtPress(), {
                  id: keptAnswer.id,
                  queryClient,
                }).handOff ?? null;
              keptAnswer.retry();
            },
          },
        };

  return {
    answerFailure:
      pressFailure ??
      (formRefusal === undefined
        ? null
        : answerFailure({ error: formRefusal, method: undefined })) ??
      (keptFailure === null ? null : { ...keptFailure, retryable: false }),
    answerFieldRef,
    answerOut,
    answerPlaceholder,
    answerRefusal: shown.answerRefusal,
    answers,
    askChanged,
    askedBack,
    canChangeAnswer,
    cancelChanging,
    changing,
    choiceShown: shown.choice,
    clarification,
    clarificationRefusal: shown.clarificationRefusal,
    closedByReader,
    completed,
    discardClarification,
    displayedAsk,
    edits,
    formRefusal: formRefusal ?? null,
    inInbox,
    isApproval,
    mutation: answerMutation,
    onFormAttached,
    otherSelected,
    pickHeld,
    questionBackOut,
    questionLabel: question.line,
    questionReads: question.reads,
    reasonFieldShownBefore,
    reasonRequired,
    requiresReason,
    refusing,
    selectRealOption,
    selected,
    sendAnswer,
    sendClarification,
    setQuestionChoice,
    sharedDraft: changing ? undefined : { askId: ask.id, store: "answer" },
    startChanging: () => startChanging(() => true),
    submitGuard,
    submit,
    takeChangeFocus,
    takeChoiceFocus: choiceFocus.take,
    takeFormRefusalFocus: takeRefusalFocus,
    toggleOther,
    threadQuery,
    unsettled: inInbox ? inboxHold?.unsettled : undefined,
    unsentAnswer,
    upload,
    words,
  };
}
