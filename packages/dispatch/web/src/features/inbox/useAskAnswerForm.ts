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
import { compareTimestamps } from "../../lib/timestamps";
import { TIMING_MARK } from "../../lib/timing-contract";
import { type DraftUpload, useDraftUploadWithCounter } from "../artifacts/ArtifactUpload";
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
  keptOfVersions,
  pressOfKeptRetry,
  pressOn,
  refusedForOlderVersion,
  requestRefusalKey,
  requestVersions,
  setFormRefusal,
  settlePress,
  showFormRefusal,
  showKeptRefusal,
  takeFormFindings,
  takeFormRefusalFocus,
  useFormRefusal,
  useFormRefusalFocusOwed,
  useRefusalSurface,
} from "../doc/form-refusals";
import { ReferenceReadsHeld } from "../refs/reference-reads-held";
import { ownWords } from "../threads/quote-reply";
import { isApprovalReviewMoved } from "../writes/conflicts";
import type { WriteFailure } from "../writes/keyed-write";
import { takeAwayRefused } from "../writes/useKeyedWrite";
import { useWrites } from "../writes/write-store";
import {
  answerAskInput,
  answersThisQuestion,
  firstAnswerOrNoWords,
  keptAnswerPick,
  keptAnswerText,
  standsAsSent,
} from "./answer-ask";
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
import {
  answerFailure,
  approvalFindingsFailure,
  QUESTION_CHANGED,
  withRefusalReason,
} from "./answer-failure";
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
import { DRAFT_KEPT_UNITS, emptyDraftRefusal } from "./draft-store";
import { settleDraftUpload, startDraftUploads, useDraftUploads } from "./draft-uploads";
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
import { heldForVersion, type VersionsRead } from "./version-hold";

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
  versionsRead?: VersionsRead | undefined;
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

const READ_AGAIN_REFUSALS: ReadonlySet<string | undefined> = new Set([
  "ASK_ANSWER_CHANGED",
  "ASK_APPROVAL_REVIEW",
  "ASK_EDITED",
  "NOT_ANSWERER",
]);

function asksToReadAgain(error: Error): error is ApiError {
  return error instanceof ApiError && READ_AGAIN_REFUSALS.has(error.code);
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
  readonly answerFailure: WriteFailure | null;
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
  readonly approveRefusal: string | null;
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
  readonly submitGuard: AskSubmitGuard;
  readonly takeChangeFocus: () => boolean;
  readonly takeChoiceFocus: () => boolean;
  readonly takeFormRefusalFocus: (root: Element | null, restoreDisabled: boolean) => boolean;
  readonly toggleOther: () => void;
  readonly threadQuery: UseQueryResult<AskRead, Error>;
  readonly unsettled: string | undefined;
  readonly unsentAfterAnswer: boolean;
  readonly unsentAnswer: string;
  readonly upload: DraftUpload<string>;
  readonly versionHold: string | null;
  readonly versionHeldNow: boolean;
  readonly words: AnswerWords;
}

export function answerSubject(askId: string): string {
  return `answer:${askId}`;
}

function withStrandedReply(note: string, reply: string): string {
  return note.trim() === "" ? reply : `${note}\n\n${reply}`;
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
  versionsRead,
}: UseAskAnswerFormOptions): AskAnswerForm {
  const queryClient = useQueryClient();
  const writes = useWrites();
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
  const [movedRead, setMovedRead] = useState<"reading" | "read" | "missed">("read");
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
  const refusalFocusOwed = useFormRefusalFocusOwed(formRefusalKey);
  const takeRefusalFocus = useCallback(
    (root: Element | null, restoreDisabled: boolean) =>
      refusalFocusOwed &&
      takeFormRefusalFocus(formRefusalKey, refusalSurface, root, {
        kind: "answerForm",
        restoreDisabled,
      }),
    [formRefusalKey, refusalFocusOwed, refusalSurface]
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
  const threadBehind =
    threadAsk !== undefined &&
    ask.edited_at !== null &&
    (threadAsk.edited_at === null || compareTimestamps(ask.edited_at, threadAsk.edited_at) > 0);
  const displayedAsk =
    threadAsk !== undefined && ((readsThread && !threadBehind) || threadAsk.state !== "open")
      ? threadAsk
      : ask;
  const askedNow =
    askChanged && movedRead !== "missed" && !threadBehind
      ? (threadAsk ?? displayedAsk)
      : displayedAsk;
  const versionHold =
    movedRead === "reading"
      ? QUESTION_CHANGED
      : (heldForVersion(askedNow.approval, versionsRead) ??
        heldForVersion(ask.approval, versionsRead));
  const versions = formRefusalVersionsOf(displayedAsk);
  const submitGuard = useAskSubmitGuard(
    ask.id,
    false,
    versionHold === null ? displayedAsk.edited_at : undefined,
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
  const holdsOnlySent = (press: AskPress, sent: string) => {
    const held = (drawnFor(press) ? words.read() : answerDraft(press.ask.id)).trim();
    return held === "" || held === sent.trim();
  };
  const question = useQuestionLabel(ask);
  const changeMark = useRef<symbol | null>(null);
  const endChange = (press: WritePress) => {
    const mark = changeMark.current;
    if (mark === null) return;
    recordChangeEnd(ask.id, press);
    markAnswerChange(ask.id, mark, false);
  };
  const readAgain = (askId: string, { code }: ApiError, holdsAnswer: boolean) => {
    const asked = Date.now();
    const threadKey = ["ask-thread", askId];
    const threadRead = queryClient
      .invalidateQueries({ queryKey: threadKey })
      .then(() => (queryClient.getQueryState(threadKey)?.dataUpdatedAt ?? 0) >= asked);
    if (code !== "ASK_EDITED") return;
    const listRead = queryClient.invalidateQueries({ queryKey: inboxKey }).then(() => {
      const lists = queryClient.getQueryCache().findAll({ queryKey: inboxKey });
      if (lists.some(({ state }) => state.errorUpdatedAt >= asked)) return "missed";
      return lists.some(({ state }) => state.dataUpdatedAt >= asked) ? "read" : "none";
    });
    if (!holdsAnswer) return;
    setMovedRead("reading");
    const readAfter = (next: "read" | "missed") =>
      setMovedRead((now) => (now === "reading" || next === "missed" ? next : now));
    void threadRead.then((landed) => landed && readAfter("read"));
    void listRead.then((list) => list !== "none" && readAfter(list));
    void Promise.all([threadRead, listRead]).then(
      ([landed, list]) => !landed && list === "none" && readAfter("missed")
    );
  };
  const readAgainAfter = (error: Error, press: AnswerPress, focus: WritePress): void => {
    if (!asksToReadAgain(error)) return;
    settlePress(press.at);
    readAgain(press.ask.id, error, press.ask.id === ask.id);
    if (press.ask.id !== ask.id) return;
    if (error.code === "ASK_EDITED") {
      setAskChanged(true);
      setPick((current) => ({
        ...current,
        held: current.held || ownWords(words.read()).trim() !== "",
      }));
      return;
    }
    endChange(focus);
    replacing.current = undefined;
    setJustAnswered(null);
    setChanging(false);
  };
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
    about: (press) => press.at.versions,
    versions,
    onKeptRefusal: (error, row) => {
      if (isApprovalReviewMoved(error)) {
        const about = writes.picked({ id: row })[0]?.about;
        settlePress(pressOfKeptRetry(queryClient, row, refusalSurface, about));
        setKeptRefusal({ askId: ask.id, error });
        return;
      }
      showKeptRefusal({
        client: queryClient,
        error,
        key: formRefusalKey,
        row,
        surface: refusalSurface,
        versions,
      });
      if (!asksToReadAgain(error)) return;
      const answersThis = answersThisQuestion(writes.requestOf(row)?.body, displayedAsk);
      if (error.code === "ASK_EDITED" && answersThis) setAskChanged(true);
      if (writes.once(row, "for its refusal")) readAgain(ask.id, error, answersThis);
    },
    onKeptSuccess: (written, write, { body }) => {
      const updatedAsk = written !== null && "ask" in written ? written.ask : written;
      if (written !== null && "ask" in written) refreshApprovalReviews(written.ask);
      const at = pressOfKeptRetry(queryClient, write.id, refusalSurface, write.about);
      justAnsweredByReader.current = at.byReader;
      settlePress(at);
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
    replacesRefused: firstAnswerOrNoWords,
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
      if (isApprovalReviewMoved(error)) {
        settlePress(press.at);
        if (press.ask.id === ask.id) setKeptRefusal({ askId: ask.id, error });
        return;
      }
      const key = requestRefusalKey(press.ask.id);
      const shown = { key: formRefusalKey, versions };
      if (showFormRefusal(queryClient, key, error, press.at, shown, press.input)) return;
      readAgainAfter(error, press, focus);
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
      if (holdsOnlySent(press, press.input.text ?? "")) {
        resetLandedAnswer(press.ask.id);
        setAnswerTextOf(press.ask.id, "");
        if (!drawnFor(press) && !changed) dropAnswerDraft(press.ask.id);
      }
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
    onKeptSuccess: (comment, _write, { body }) => {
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
      if (holdsOnlySent(press, press.text)) {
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

  const formRefusal = useFormRefusal(formRefusalKey, versions);
  useLayoutEffect(() => {
    if (formRefusal === undefined) return;
    const findings = takeFormFindings(queryClient, formRefusalKey);
    if (findings === undefined) return;
    if (findings.sent !== undefined && !standsAsSent(words.read(), pick, findings.sent)) return;
    const reason = formRefusal.changesReason ?? "";
    setAnswerText((note) => withRefusalReason(reason, note));
    setPick((current) => ({ ...current, held: false, selected: ["Request changes"] }));
  }, [formRefusal, formRefusalKey, pick, queryClient, setAnswerText, setPick, words]);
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
  const keptAnswerRow = mutation.kept?.id ?? mutation.keptPendingId;
  useLayoutEffect(() => {
    if (keptAnswerRow === undefined || !writes.once(keptAnswerRow, "for its body")) return;
    const kept = keptAnswerPick(keptAnswerBody);
    if (kept === undefined) return;
    const offered = new Set((offeredOptions ?? []).map((option) => option.label));
    const seed = { ...kept, selected: kept.selected.filter((label) => offered.has(label)) };
    setAnswerPick(ask.id, (current) => {
      if (current.other || current.selected.length > 0) return current;
      if (current.held && !seed.other && seed.selected.length === 0) return current;
      return seed;
    });
  }, [ask.id, keptAnswerBody, keptAnswerRow, offeredOptions, writes]);
  const openApproval = displayedAsk.kind === "approval" && displayedAsk.state === "open";
  const strandedReply = useReplyDraftSelected(ask.id, (draft) =>
    openApproval && !draft.writtenSettled ? draft.text : ""
  );
  const strandedReplyKept = useWordsFact(
    draftWords,
    (note) => withStrandedReply(note, strandedReply).length <= DRAFT_KEPT_UNITS
  );
  useLayoutEffect(() => {
    if (strandedReply.trim() === "" || !strandedReplyKept) return;
    if (!clearReplyDraft(ask.id, strandedReply)) return;
    setAnswerDraft(ask.id, (current) => withStrandedReply(current, strandedReply));
  }, [ask.id, strandedReply, strandedReplyKept]);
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
    versionHold ??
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
      setFormRefusal(formRefusalKey, undefined);
      mutation.mutate({
        ...(approvalCorrection === undefined ? {} : { approvalCorrection }),
        ask,
        at: pressOn(refusalSurface, versions, formPlaceAtPress()),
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
    takeAwayRefused(writes, answerSubject(ask.id), undefined, firstAnswerOrNoWords);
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
  const answeredText = justAnswered?.answer?.text ?? "";
  const unsentAnswer = useWordsFact(words, (text) =>
    completed !== null && (justAnswered === null || text.trim() !== answeredText.trim()) ? text : ""
  );
  const reasonFieldShownBefore = useRef(false);
  const upload = useDraftUploadWithCounter<string>({
    add: (count, askId) => startDraftUploads(`answer:${askId}`, count),
    pending: useDraftUploads(`answer:${ask.id}`),
    settle: (text, askId) => {
      if (text !== undefined) {
        const field = askId === ask.id ? (answerFieldRef.current?.textarea() ?? null) : null;
        appendUploadText(field, words.read(), text, () => {
          setAnswerTextOf(askId, (current) => appendToDraft(current, text));
          if (askId === ask.id) setQuestionChoice(false);
        });
      }
      settleDraftUpload(`answer:${askId}`);
    },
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
    approveRefusal: versionHold ?? questionBackRefusal,
    choice: questionChoice,
    clarificationRefusal,
    versionHold,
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
    mutation.error === null ||
    mutation.variables === undefined ||
    (isSpecFormRefusal(mutation.error) && !refusedForOlderVersion(mutation.error))
      ? null
      : answerFailure({
          asksChanges: false,
          closed: completed !== null,
          error: mutation.error,
          method: mutation.method,
        });
  const keptAnswer = keptOfVersions(mutation.kept, versions);
  const retryKept = keptAnswer?.retry;
  const answerMutation =
    keptAnswer === undefined || retryKept === undefined
      ? { ...mutation, kept: keptAnswer }
      : {
          ...mutation,
          kept: {
            ...keptAnswer,
            retry: () =>
              submitGuard.press("answer", () => {
                keptRetryPress.current =
                  pressOn(refusalSurface, versions, formPlaceAtPress(), {
                    id: keptAnswer.id,
                    queryClient,
                  }).handOff ?? null;
                retryKept();
              }),
          },
        };

  const keptQuestionBack = clarification.kept;
  const retryQuestionBack = keptQuestionBack?.retry;

  return {
    answerFailure:
      pressFailure ??
      (formRefusal === undefined
        ? null
        : findingsChoice !== undefined
          ? approvalFindingsFailure(formRefusal, findingsChoice)
          : answerFailure({
              asksChanges: selected.includes("Request changes"),
              error: formRefusal,
              method: undefined,
            })),
    answerFieldRef,
    answerOut,
    answerPlaceholder,
    answerRefusal: shown.answerRefusal,
    approveRefusal: shown.approveRefusal,
    answers,
    askChanged,
    askedBack,
    canChangeAnswer,
    cancelChanging,
    changing,
    choiceShown: shown.choice,
    clarification:
      keptQuestionBack === undefined || retryQuestionBack === undefined
        ? clarification
        : {
            ...clarification,
            kept: {
              ...keptQuestionBack,
              retry: () => submitGuard.press("ask back", retryQuestionBack),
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
    unsentAfterAnswer:
      completed?.answer != null && (justAnswered !== null || completed.answer.user === viewer),
    unsentAnswer,
    upload,
    versionHold: shown.versionHold,
    versionHeldNow: versionHold !== null,
    words,
  };
}
