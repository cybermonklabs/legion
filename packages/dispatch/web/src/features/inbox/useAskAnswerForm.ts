import type {
  ApprovalReviewCorrectionInput,
  ApprovalReviewCorrectionResponse,
} from "@legion/contracts/dispatch-api-v2";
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

import {
  ApiError,
  answerAskRequest,
  api,
  correctApprovalReviewRequest,
  isSpecFormRefusal,
} from "../../api/client";
import { inboxKey, inboxThreadsKey, whoAmIQuery } from "../../api/queries";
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
import { beginNamedPress, type NamedPress, registerNamedWrite } from "../../lib/browser-timings";
import { TIMING_MARK } from "../../lib/timing-contract";
import { type DraftUpload, useDraftUpload } from "../artifacts/ArtifactUpload";
import { mayChangeAnswer } from "../ask-body/answer-change";
import { ASK_APPROVAL_WORDS, ASK_FORM_WORDS } from "../ask-body/ask-body-words";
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
import { ReferenceReadsHeld } from "../refs/reference-reads-held";
import { ownWords } from "../threads/quote-reply";
import { isApprovalReviewMoved } from "../writes/conflicts";
import { answerAskInput, keptAnswerPick, keptAnswerText } from "./answer-ask";
import { markAnswerChange, recordChangeEnd } from "./answer-changes";
import {
  type AnswerPick,
  type AnswerWords,
  answerDraft,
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
import {
  approvalCorrectionReviewsKey,
  approvalReviewsWereRejected,
  readApprovalCorrectionDocuments,
} from "./approval-answer-change";
import { askCommentRequest } from "./ask-comment";
import type { AskPress } from "./ask-writes";
import { clarificationSubject, keptClarificationText } from "./clarification-write";
import { REQUEST_CHANGES } from "./done";
import { emptyDraftRefusal } from "./draft-store";
import { drawnVersions } from "./held-press-words";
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
import { clearReplyDraft, useReplyDraftSelected } from "./reply-drafts";
import { type AskSubmitGuard, useAskSubmitGuard } from "./second-press";
import { useAskThreadRead } from "./useAskThreadRead";

interface UseAskAnswerFormOptions {
  ask: AskWithTrees;
  drawsRequest?: boolean;
  findingsSend?: string;
  getAskThread: (id: string) => Promise<AskRead>;
  initialThread?: AskRead;
  initialThreadUpdatedAt?: number;
  onAnswered?: AskAnswered;
  initiallyChanging?: boolean;
  takeInitialChangeFocus?: () => boolean;
  onChangeEnd?: () => void;
  readThread?: boolean;
  versionHeld?: boolean;
}

interface AnswerPress extends AskPress {
  readonly approvalCorrection?: ApprovalReviewCorrectionInput;
  readonly inboxSend: boolean;
  readonly review: boolean;
  readonly input: AnswerAskInput;
  readonly at: FormRefusalPress;
  readonly questionWords: string;
  timing?: NamedPress | undefined;
}

function changesAnswer({ input }: AnswerPress): boolean {
  return input.expected_answer_at !== undefined;
}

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
  readonly answerRefusal: string | null;
  readonly answerOut: boolean;
  readonly canChangeAnswer: boolean;
  readonly cancelChanging: () => void;
  readonly clearChoice: () => void;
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
  readonly questionBackRefusal: string | null;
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
  readonly submitGuard: AskSubmitGuard;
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
  drawsRequest = false,
  findingsSend,
  getAskThread,
  initialThread,
  initialThreadUpdatedAt,
  initiallyChanging = false,
  onAnswered,
  onChangeEnd,
  readThread = true,
  takeInitialChangeFocus,
  versionHeld = false,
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
  const approvalReviewsKey = approvalCorrectionReviewsKey(ask.id);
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
  const threadQuery = useAskThreadRead({
    ask,
    enabled: readThread,
    getAskThread,
    initialThread,
    initialThreadUpdatedAt,
  });
  const threadAsk = threadQuery.data?.ask;
  const readsThread = askChanged && !drawsRequest;
  const displayedAsk =
    threadAsk !== undefined && (readsThread || threadAsk.state !== "open") ? threadAsk : ask;
  const submitGuard = useAskSubmitGuard(
    ask.id,
    false,
    versionHeld ? undefined : displayedAsk.edited_at,
    drawnVersions(displayedAsk.approval)
  );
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
  const changeMark = useRef<symbol | null>(null);
  const endChange = (press: WritePress) => {
    const mark = changeMark.current;
    if (mark === null) return;
    recordChangeEnd(ask.id, press);
    markAnswerChange(ask.id, mark, false);
  };
  const handleAnswerRefusal = ({
    error,
    targetAsk,
    at,
    isCurrent,
    fromKept,
    press,
  }: {
    readonly error: Error;
    readonly targetAsk: Ask;
    readonly at: FormRefusalPress;
    readonly isCurrent: boolean;
    readonly fromKept: boolean;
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
      void queryClient.invalidateQueries({ queryKey: inboxKey });
      settlePress(at);
    }
    if (isApprovalReviewMoved(error)) {
      settlePress(at);
      if (isCurrent) setKeptRefusal({ askId: targetAsk.id, error });
      return true;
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
  function refreshApprovalReviews(updated: Ask) {
    for (const document of updated.approval?.documents ?? []) {
      void queryClient.invalidateQueries({ queryKey: ["artifact-reviews", document.artifact_id] });
    }
  }
  const mutation = useOutstandingAnswerWrite<
    AskWithTrees | ApprovalReviewCorrectionResponse,
    AnswerPress
  >(AskAnswerWritesContext, ask.id, {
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
    onKeptSuccess: (written, write, body) => {
      const updatedAsk = written !== null && "ask" in written ? written.ask : written;
      if (written !== null && "ask" in written) refreshApprovalReviews(written.ask);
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
      void queryClient.invalidateQueries({ queryKey: ["ask-thread", ask.id] });
      void queryClient.invalidateQueries({ queryKey: ["me", "answers"] });
      void queryClient.invalidateQueries({ queryKey: inboxThreadsKey });
      void invalidateOwnerReads(queryClient, ask);
    },
    request: (press: AnswerPress) =>
      press.approvalCorrection === undefined
        ? answerAskRequest(press.ask.id, press.input)
        : correctApprovalReviewRequest(press.ask.id, press.approvalCorrection),
    write: (press: AnswerPress, bounds) => {
      if (press.timing !== undefined) {
        registerNamedWrite(bounds.key, press.timing);
        delete press.timing;
      }
      return press.approvalCorrection === undefined
        ? api.answerAsk(press.ask.id, press.input, bounds)
        : api.correctApprovalReview(press.ask.id, press.approvalCorrection, bounds);
    },
    subject: (press: AnswerPress) => answerSubject(press.ask.id),
    removesRow: (press) => !changesAnswer(press) && !press.inboxSend,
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
    onSuccess: (written, press, focus) => {
      setFormRefusal(requestRefusalKey(press.ask.id), undefined);
      settlePress(press.at);
      const changed = changesAnswer(press);
      const writtenAsk = written !== null && "ask" in written ? written.ask : written;
      if (written !== null && "ask" in written) refreshApprovalReviews(written.ask);
      const updatedAsk =
        writtenAsk === null
          ? null
          : { ...writtenAsk, question_document: press.ask.question_document };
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
                  ask: {
                    ...updatedAsk,
                    question_document:
                      updatedAsk.question_document === undefined
                        ? current.ask.question_document
                        : updatedAsk.question_document,
                  },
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
        askSendReadKey(press.review ? "review" : "answer", press.ask.id),
        readInboxAfterSend(queryClient),
        focus
      );
      if (!changed) {
        if (inboxHost === null) onAnswered?.(press.ask.id);
        else if (press.review) {
          inboxHost.onAskSendHandedOn(press);
          onAnswered?.(press.ask.id);
        } else inboxHost.onAskSendLanded(press, readBack);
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
      const held = (drawnFor(press) ? words.read() : answerDraft(press.ask.id)).trim();
      if (held === "" || held === press.text.trim()) {
        resetLandedAnswer(press.ask.id);
        setAnswerTextOf(press.ask.id, "");
        if (drawnFor(press)) {
          setQuestionChoice(false);
          setBackLanded(true);
        }
      }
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
  const openApproval = displayedAsk.kind === "approval" && displayedAsk.state === "open";
  const strandedReply = useReplyDraftSelected(ask.id, (draft) =>
    openApproval && !draft.writtenSettled ? draft.text : ""
  );
  useLayoutEffect(() => {
    if (strandedReply.trim() === "" || !clearReplyDraft(ask.id, strandedReply)) return;
    setAnswerDraft(ask.id, (current) =>
      current.trim() === "" ? strandedReply : `${current}\n\n${strandedReply}`
    );
  }, [ask.id, strandedReply]);
  useEffect(() => {
    if (formRefusal === undefined || !takeFormRefusalReason(formRefusalKey)) return;
    const reason = formRefusal.changesReason ?? "";
    setAnswerText((note) => withRefusalReason(reason, note));
  }, [formRefusal, formRefusalKey, setAnswerText]);
  const recordedAsk = justAnswered ?? (displayedAsk.state === "open" ? null : displayedAsk);
  const canChangeAnswer = recordedAsk !== null && mayChangeAnswer(recordedAsk, viewer);
  const approvalReviews = useQuery({
    enabled: changing && canChangeAnswer && recordedAsk?.kind === "approval",
    queryFn: async () => {
      const documents = await readApprovalCorrectionDocuments(displayedAsk);
      if (
        approvalReviewsWereRejected(
          queryClient,
          displayedAsk.id,
          documents.map(({ expected_review_id }) => expected_review_id)
        )
      ) {
        throw new Error(ASK_FORM_WORDS.approval_reviews_moved);
      }
      return documents;
    },
    queryKey: [...approvalReviewsKey, recordedAsk?.answer?.at, displayedAsk.edited_at],
    staleTime: 0,
    retry: false,
  });
  const startChanging = (takeFocus?: () => boolean) => {
    if (!canChangeAnswer || recordedAsk?.answer === null || recordedAsk === null) return;
    changeFocus.current = takeFocus;
    const current = recordedAsk.answer;
    const realSelected = (current.selected ?? []).filter((label) =>
      (recordedAsk.options ?? []).some((option) => option.label === label)
    );
    replacing.current = current;
    mutation.reset();
    setKeptRefusal(null);
    setChangePick({
      held: false,
      other: realSelected.length === 0 && current.text !== null && current.text !== "",
      selected: realSelected,
    });
    changeWords.set(current.text ?? "");
    setQuestionChoice(false);
    setChanging(true);
  };
  const cancelChanging = () => {
    replacing.current = undefined;
    endChange(pressOfWrite());
    mutation.reset();
    setChanging(false);
    setCancelled(true);
    submitGuard.cancelled();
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
  const answerHeld = mutation.variables?.ask.id === ask.id && answerPending;
  const answerAttempt = useContext(AskAnswerWritesContext)?.of(ask.id).order;
  const attemptOutAtAttach = useRef<number | undefined>(undefined);
  useLayoutEffect(() => {
    if (!inInbox) attemptOutAtAttach.current = answerHeld ? answerAttempt : undefined;
  }, [answerAttempt, answerHeld, inInbox]);
  const outAtAttach = attemptOutAtAttach.current;
  const sawAnswerBegin =
    outAtAttach === undefined || (answerAttempt !== undefined && answerAttempt !== outAtAttach);
  useHeldThroughAnswer(inInbox && answerHeld, sawAnswerBegin ? undefined : null);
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
  const correctingApproval = isApproval && changing;
  let reviewRefusal = null;
  if (correctingApproval) {
    if (keptRefusal?.askId === ask.id && isApprovalReviewMoved(keptRefusal.error)) {
      reviewRefusal = ASK_FORM_WORDS.approval_reviews_moved;
    } else if (!approvalReviews.isSuccess || approvalReviews.fetchStatus !== "idle") {
      reviewRefusal = approvalReviews.error?.message ?? ASK_FORM_WORDS.approval_reviews_loading;
    }
  }
  const refused = isApproval ? ASK_APPROVAL_WORDS.refused : ASK_FORM_WORDS.refused;
  const questionBackRefusal = holdsFailedQuestionBack
    ? refused.question_back
    : holdsDraftQuestionBack
      ? refused.question_back_no_retry
      : null;
  const answerRefusal =
    questionBackRefusal ??
    reviewRefusal ??
    submitHint ??
    (canAnswer ? null : ASK_FORM_WORDS.refused.answer);
  const answerPlaceholder = reasonRequired
    ? ASK_FORM_WORDS.placeholder.why
    : isApproval && selected.includes("Approve")
      ? ASK_FORM_WORDS.placeholder.note
      : selected.length > 0
        ? ASK_FORM_WORDS.placeholder.add_note
        : ASK_FORM_WORDS.placeholder.own_words;
  const sendAnswer = (text: string, event?: Event, offerClarification = false) => {
    if (answerRefusal !== null) return;
    const answerSelection = isApproval || hasOptions ? selected : [];
    const previous = replacing.current;
    const input = answerAskInput(displayedAsk, answerSelection, text, previous);
    if (previous !== undefined) {
      const previousText = previous.text?.trim() ? previous.text : undefined;
      const previousOptions = new Set(previous.selected ?? []);
      if (
        input.text === previousText &&
        new Set(answerSelection).size === previousOptions.size &&
        answerSelection.every((label) => previousOptions.has(label))
      ) {
        cancelChanging();
        return;
      }
    }
    let approvalCorrection: ApprovalReviewCorrectionInput | undefined;
    if (correctingApproval) {
      const documents = approvalReviews.data;
      const choice = answerSelection[0];
      if (
        previous === undefined ||
        documents === undefined ||
        (choice !== "Approve" && choice !== REQUEST_CHANGES)
      ) {
        return;
      }
      approvalCorrection = {
        documents,
        expected_answer_at: previous.at,
        expected_edited_at: displayedAsk.edited_at,
        ...(input.text === undefined ? {} : { reason: input.text }),
        state: choice === "Approve" ? "approved" : "changes_requested",
      };
    }
    if (
      offerClarification &&
      !isApproval &&
      !hasOptions &&
      isQuestionShapedAnswer(ownWords(text).trim())
    ) {
      choiceFocus.grant();
      setQuestionChoice(true);
      return;
    }
    submitGuard.guard("answer", () => {
      setKeptRefusal(null);
      setFormRefusal(formRefusalKey, undefined);
      mutation.mutate({
        ...(approvalCorrection === undefined ? {} : { approvalCorrection }),
        ask,
        at: pressOn(refusalSurface, formRefusalVersionsOf(displayedAsk), formPlaceAtPress()),
        inboxSend: inInbox,
        input,
        questionWords: question.line(),
        review: inInbox && reasonRequired,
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

  const clearChoice = () => {
    submitGuard.cancelled();
    setQuestionChoice(false);
    setSelected([]);
    setOtherSelected(false);
    if (mutation.error !== null && mutation.variables !== undefined) mutation.reset();
    setKeptRefusal(null);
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
    sendAnswer(words.read(), press, true);
  };
  const sendClarification = () => {
    if (clarificationRefusal !== null) return;
    const text = words.read();
    submitGuard.guard("ask back", () => {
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
  const waitsForRead = !tooltips;
  const landedWrite = Math.max(
    !inInbox && mutation.isSuccess ? mutation.submittedAt : 0,
    clarification.isSuccess ? clarification.submittedAt : 0
  );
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
  const refusing = isSubmitting || awaitingRead;
  const formNow = {
    answerRefusal,
    choice: questionChoice,
    clarificationRefusal,
    questionBackRefusal,
  };
  const [heldForm, setHeldForm] = useState<typeof formNow | null>(null);
  const held = refusing ? (heldForm ?? formNow) : null;
  if (held !== heldForm) setHeldForm(held);
  const shown = held ?? formNow;
  if (questionChoice && backLanded) setBackLanded(false);
  const askedBack = useRef(false);
  askedBack.current = !shown.choice && backLanded;
  const findingsChoice =
    findingsSend === undefined || reasonRequired
      ? findingsSend
      : ASK_APPROVAL_WORDS.request_changes;
  const pressFailure =
    mutation.error === null || mutation.variables === undefined || isSpecFormRefusal(mutation.error)
      ? null
      : answerFailure({ error: mutation.error, method: mutation.method }, findingsChoice);
  const keptFailure =
    keptRefusal !== null && keptRefusal.askId === ask.id
      ? answerFailure({ error: keptRefusal.error, method: undefined }, findingsChoice)
      : null;
  const keptAnswer = mutation.kept;
  const answerMutation =
    keptAnswer === undefined
      ? mutation
      : {
          ...mutation,
          kept: {
            ...keptAnswer,
            retry: () =>
              submitGuard.press("answer", () => {
                keptRetryPress.current =
                  pressOn(refusalSurface, formRefusalVersionsOf(displayedAsk), formPlaceAtPress(), {
                    id: keptAnswer.id,
                    queryClient,
                  }).handOff ?? null;
                keptAnswer.retry();
              }),
          },
        };

  const keptQuestionBack = clarification.kept;

  return {
    answerFailure:
      pressFailure ??
      (formRefusal === undefined
        ? null
        : answerFailure({ error: formRefusal, method: undefined }, findingsChoice)) ??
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
    clarification:
      keptQuestionBack === undefined
        ? clarification
        : {
            ...clarification,
            kept: {
              ...keptQuestionBack,
              retry: () => submitGuard.press("ask back", keptQuestionBack.retry),
            },
          },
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
    questionBackRefusal: shown.questionBackRefusal,
    questionLabel: question.line,
    questionReads: question.reads,
    reasonFieldShownBefore,
    reasonRequired,
    requiresReason,
    refusing,
    selectRealOption,
    clearChoice,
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
