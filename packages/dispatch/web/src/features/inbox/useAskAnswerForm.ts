import { type UseQueryResult, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type Dispatch,
  type FormEvent,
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
import {
  askSendReadKey,
  useInboxAskForm,
  useInboxSendHold,
} from "../../components/list-pane/own-send-landing";
import { useFocusGrant } from "../../components/reader-acts";
import { useTooltips } from "../../components/tooltips";
import { resetTextareaHistory } from "../../hooks/textarea-history";
import { beginNamedPress, type NamedPress, registerNamedWrite } from "../../lib/browser-timings";
import { ownWords } from "../../lib/own-words";
import { appendToDraft, appendUploadText } from "../../lib/textarea-edit";
import { TIMING_MARK } from "../../lib/timing-contract";
import { type DraftUpload, useDraftUploadWithCounter } from "../artifacts/ArtifactUpload";
import type { AnswerTakeBackControl } from "../ask-body/AskAnswerResult";
import { mayChangeAnswer } from "../ask-body/answer-change";
import { ASK_APPROVAL_WORDS, ASK_FORM_WORDS } from "../ask-body/ask-body-words";
import type { AskAnswered } from "../ask-body/ask-writes";
import {
  type MentionFieldHandle,
  type SharedDraft,
  sharedDraftKey,
} from "../conversation/MentionField";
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
import type { PlainHeadlineReads } from "../refs/plain-text";
import { ReferenceReadsHeld } from "../refs/reference-reads-held";
import { DRAFT_KEPT_UNITS, emptyDraftRefusal } from "../writes/draft-store";
import type { WriteFailure } from "../writes/keyed-write";
import { useReadWait } from "../writes/read-hold";
import {
  type AskSubmitGuard,
  readAfterRefusal,
  useAskSubmitGuard,
  useRefusedVersion,
} from "../writes/second-press";
import { takeAwayRefused } from "../writes/useKeyedWrite";
import { useWrites } from "../writes/write-store";
import {
  answerAskInput,
  answersThisQuestion,
  firstAnswerOrNoWords,
  keptAnswerPick,
  keptAnswerText,
  standsAsSent,
  versionItNamed,
} from "./answer-ask";
import { markAnswerChange, recordChangeEnd } from "./answer-changes";
import {
  type AnswerPick,
  type AnswerWords,
  answerDraft,
  clearAnswerDraft,
  clearAnswerReply,
  dropAnswerDraft,
  markAnswerReply,
  NO_PICK,
  setAnswerDraft,
  setAnswerPick,
  useAnswerDraft,
  useAnswerPick,
  useAnswerReply,
} from "./answer-drafts";
import {
  answerFailure,
  approvalFindingsFailure,
  QUESTION_CHANGED,
  withRefusalReason,
} from "./answer-failure";
import { formPlaceAtPress } from "./answer-form-press";
import { askCommentRequest } from "./ask-comment";
import type { AskPress } from "./ask-writes";
import { clarificationSubject, keptClarificationText } from "./clarification-write";
import { settleDraftUpload, startDraftUploads, useDraftUploads } from "./draft-uploads";
import { drawnVersions } from "./held-press-words";
import { readInboxAfterSend } from "./inbox-read-back";
import {
  AskAnswerWritesContext,
  AskClarificationWritesContext,
  type OutstandingAnswerWrite,
  useOutstandingAnswerWrite,
} from "./outstanding-answers";
import { invalidateOwnerReads, ownerListKeys } from "./owner-reads";
import { useQuestionLabel } from "./question-label";
import { isQuestionShapedAnswer } from "./question-shaped-answer";
import { clearReplyDraft, useReplyDraftSelected } from "./reply-drafts";
import { answerTakenBack, useTakeBackAnswer } from "./take-back-answer";
import { threadWithAsk, useAskThreadRead } from "./useAskThreadRead";
import { editedAfter, heldForVersion, type VersionsRead } from "./version-hold";

interface UseAskAnswerFormOptions {
  ask: AskWithTrees;
  findingsSend?: string;
  getAskThread: (id: string) => Promise<AskRead>;
  initialThread?: AskRead;
  initialThreadUpdatedAt?: number;
  listedThread?: AskRead;
  onAnswered?: AskAnswered;
  initiallyChanging?: boolean;
  takeInitialChangeFocus?: () => boolean;
  onChangeEnd?: (focus: boolean) => void;
  readThread?: boolean;
  versionsRead?: VersionsRead | undefined;
}

interface AnswerPress extends AskPress {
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
  readonly answerNow: (press?: Event) => void;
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
  readonly replied: { readonly current: boolean };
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
  readonly askReplyOut: boolean;
  readonly questionLabel: () => string;
  readonly questionReads: PlainHeadlineReads;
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
  readonly takeBack: AnswerTakeBackControl | undefined;
  readonly takeBackFailure: string | null;
  readonly takeChangeFocus: () => boolean;
  readonly takeChoiceFocus: () => boolean;
  readonly takeFormRefusalFocus: (root: Element | null, restoreDisabled: boolean) => boolean;
  readonly takeTakenBackFocus: () => boolean;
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

function withAnswerTakenBack(
  answers: AskAnswerWithTrees[],
  taken: AskAnswerWithTrees | undefined
): AskAnswerWithTrees[] {
  if (taken === undefined) return answers;
  const read = answers.find((answer) => answer.at === taken.at);
  if (read?.withdrawn_at != null) return answers;
  if (read !== undefined) {
    return answers.map((answer) =>
      answer === read ? { ...read, withdrawn_at: taken.withdrawn_at } : answer
    );
  }
  const later = answers.findIndex((answer) => editedAfter(answer.at, taken.at));
  return later < 0
    ? [...answers, taken]
    : [...answers.slice(0, later), taken, ...answers.slice(later)];
}

function lastTakenBackWords(answers: readonly AskAnswer[]): string {
  let last: AskAnswer | undefined;
  for (const answer of answers) {
    if (answer.withdrawn_at == null) continue;
    if (last === undefined || editedAfter(answer.at, last.at)) last = answer;
  }
  return (last?.text ?? "").trim();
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
  findingsSend,
  getAskThread,
  initialThread,
  initialThreadUpdatedAt,
  initiallyChanging = false,
  listedThread,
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

  const [askChanged, setAskChanged] = useState(false);
  const [changing, setChanging] = useState(false);
  const [cancelled, setCancelled] = useState(false);
  const [backLanded, setBackLanded] = useState(false);
  const changeFocus = useRef<(() => boolean) | undefined>(undefined);
  const changeEndFocus = useRef(true);
  const takeChangeFocus = useCallback(() => {
    const take = changeFocus.current;
    changeFocus.current = undefined;
    return take?.() ?? false;
  }, []);
  const choiceFocus = useFocusGrant();
  const draftWords = useAnswerDraft(ask.id);
  const draftAskReply = useAnswerReply(ask.id);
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
    listedThread,
  });
  const threadAsk = threadQuery.data?.ask;
  const [takeBackAck, setTakeBackAck] = useState<{ id: string; taken: AskAnswerWithTrees }>();
  const takenBack = takeBackAck?.id === ask.id ? takeBackAck.taken : undefined;
  const takenBackAt = takenBack?.at;
  const answers = withAnswerTakenBack(threadQuery.data?.answers ?? [], takenBack);
  const propTakenBack = answerTakenBack(ask.answer, answers, takenBackAt);
  const drawnAsk =
    threadAsk !== undefined &&
    (threadAsk.state !== "open" || editedAfter(threadAsk.edited_at, ask.edited_at) || propTakenBack)
      ? threadAsk
      : ask;
  const displayedAsk: AskWithTrees =
    drawnAsk.state === "answered" && answerTakenBack(drawnAsk.answer, answers, takenBackAt)
      ? { ...drawnAsk, answer: null, state: "open" }
      : drawnAsk;
  const refusedVersion = useRefusedVersion(ask.id);
  const versionHold =
    refusedVersion !== undefined && refusedVersion === displayedAsk.edited_at
      ? QUESTION_CHANGED
      : heldForVersion(displayedAsk.approval, versionsRead);
  const versions = formRefusalVersionsOf(displayedAsk);
  const submitGuard = useAskSubmitGuard(
    ask.id,
    false,
    versionHold === null ? displayedAsk.edited_at : undefined,
    drawnVersions(displayedAsk.approval)
  );
  const edits = threadQuery.data?.edits ?? [];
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
  const readAgain = (askId: string, { code }: ApiError, sent: string | null) => {
    if (code === "ASK_EDITED") readAfterRefusal(queryClient, askId, sent);
    else void queryClient.invalidateQueries({ queryKey: ["ask-thread", askId] });
  };
  const readAgainAfter = (error: Error, press: AnswerPress, focus: WritePress): void => {
    if (!asksToReadAgain(error)) return;
    settlePress(press.at);
    readAgain(press.ask.id, error, press.input.expected_edited_at ?? null);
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
  const mutation = useOutstandingAnswerWrite(AskAnswerWritesContext, ask.id, {
    drawnFor: answerSubject(ask.id),
    label: (press: AnswerPress) => `Answer to “${press.questionWords}”`,
    made: ASK_FORM_WORDS.stopped.answer_done,
    about: (press) => press.at.versions,
    versions,
    onKeptRefusal: (error, row) => {
      showKeptRefusal({
        client: queryClient,
        error,
        key: formRefusalKey,
        row,
        surface: refusalSurface,
        versions,
      });
      if (!asksToReadAgain(error)) return;
      const body = writes.requestOf(row)?.body;
      if (error.code === "ASK_EDITED" && answersThisQuestion(body, displayedAsk))
        setAskChanged(true);
      if (writes.once(row, "for its refusal")) {
        readAgain(ask.id, error, versionItNamed(body, displayedAsk));
      }
    },
    onKeptSuccess: (updatedAsk, write, { body }) => {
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
    takesRow: (press) => !changesAnswer(press),
    refreshesUnanswered: (press) => press.inboxSend,
    onPress: (press) => {
      if (!press.inboxSend) return;
      if (!changesAnswer(press)) inboxHost?.onAskSendStart(press, true);
    },
    onError: (error, press, _before, focus) => {
      if (press.inboxSend) inboxHost?.onAskSendRefused(press);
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
      const updatedAsk =
        written === null ? null : { ...written, question_document: press.ask.question_document };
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
                  ...threadWithAsk(current, updatedAsk),
                  answers: [...(current.answers ?? []), changedAnswer],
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
    label: (press: ClarificationPress) => `Reply on “${press.questionWords}”`,
    made: ASK_FORM_WORDS.stopped.clarification_done,
    onKeptSuccess: (comment, _write, { body }) => {
      const sentText = comment?.body ?? keptClarificationText(body);
      if (sentText !== undefined) {
        clearAnswerReply(ask.id, sentText);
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
  const readWait = useReadWait();
  const emptyRefusal = useWordsFact(words, emptyDraftRefusal);
  const boxHoldsWords = emptyRefusal === null;
  const clarificationRefusal = emptyRefusal ?? readWait;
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
  const localAnswerWithdrawn = answerTakenBack(justAnswered?.answer ?? null, answers, takenBackAt);
  const localAnswerReplaced =
    justAnswered !== null &&
    editedAfter(displayedAsk.answer?.at ?? null, justAnswered.answer?.at ?? null);
  useLayoutEffect(() => {
    if (!localAnswerWithdrawn && !localAnswerReplaced) return;
    setJustAnswered(null);
    if (localAnswerWithdrawn) {
      setLandedOn(undefined);
      setAnswerPick(ask.id, NO_PICK);
    }
  }, [ask.id, localAnswerReplaced, localAnswerWithdrawn]);
  const visibleLocalAnswer = localAnswerWithdrawn || localAnswerReplaced ? null : justAnswered;
  const recordedAsk = visibleLocalAnswer ?? (displayedAsk.state === "open" ? null : displayedAsk);
  const canChangeAnswer = recordedAsk !== null && mayChangeAnswer(recordedAsk, viewer);
  const takenBackFocus = useRef(false);
  const takeTakenBackFocus = useCallback(() => {
    const owed = takenBackFocus.current;
    takenBackFocus.current = false;
    return owed;
  }, []);
  const keepChangeWords = (from: AskAnswer) => {
    const typed = changeWords.read();
    if (typed.trim() === "") return;
    const before = (from.text ?? "").trim();
    setAnswerDraft(ask.id, (note) =>
      note.trim() === "" || note.trim() === before || note.trim() === typed.trim()
        ? typed
        : withStrandedReply(note, typed)
    );
  };
  const {
    control: takeBack,
    failure: takeBackFailure,
    pending: takingBack,
  } = useTakeBackAnswer({
    answer: canChangeAnswer ? (recordedAsk?.answer ?? null) : null,
    answers,
    ask: recordedAsk ?? displayedAsk,
    onTakenBack: ({ answer: taken, ask: from }, focus, withdrawn) => {
      setAnswerPick(from.id, NO_PICK);
      const text = taken.text ?? "";
      if (text.trim() !== "") {
        setAnswerDraft(from.id, (note) =>
          note.trim() === text.trim() ? note : withStrandedReply(note, text)
        );
      }
      if (from.id !== ask.id) return;
      if (replacing.current?.at === taken.at) {
        replacing.current = undefined;
        changeFocus.current = undefined;
        keepChangeWords(taken);
        endChange(null);
        changeEndFocus.current = focus;
        setChanging(false);
      }
      takenBackFocus.current = focus;
      setTakeBackAck({ id: from.id, taken: withdrawn });
      justAnsweredByReader.current = false;
      setJustAnswered(null);
      setLandedOn(undefined);
      mutation.reset();
    },
  });
  const changedAnswer = changing ? replacing.current : undefined;
  const changedAnswerTakenBack =
    changedAnswer !== undefined && answerTakenBack(changedAnswer, answers, takenBackAt);
  useLayoutEffect(() => {
    if (!changedAnswerTakenBack) return;
    const gone = replacing.current;
    if (gone === undefined) return;
    replacing.current = undefined;
    changeFocus.current = undefined;
    keepChangeWords(gone);
    endChange(null);
    mutation.reset();
    const form = answerFieldRef.current?.textarea()?.form;
    changeEndFocus.current = form?.contains(document.activeElement) === true;
    setChanging(false);
  });
  const startChanging = (takeFocus?: () => boolean) => {
    if (
      !canChangeAnswer ||
      recordedAsk?.answer === null ||
      recordedAsk === null ||
      takeBack?.pending === true
    ) {
      return;
    }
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
    else onChangeEnd?.(true);
  });
  const changeWasOpen = useRef(false);
  useEffect(() => {
    if (changing) {
      changeWasOpen.current = true;
    } else if (changeWasOpen.current) {
      changeWasOpen.current = false;
      const focus = changeEndFocus.current;
      changeEndFocus.current = true;
      onChangeEnd?.(focus);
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
  const askReplyOut = clarification.isPending || clarification.keptPending;
  const isSubmitting = answerPending || mutation.keptPending || askReplyOut || takingBack;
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
  const failedAskReply =
    clarification.kept !== undefined
      ? keptClarificationText(clarification.kept.body)
      : clarification.error !== null && clarification.variables?.ask.id === ask.id
        ? clarification.variables.text
        : undefined;
  const holdsFailedAskReply = useWordsFact(
    words,
    (text) =>
      draftAskReply !== "" &&
      failedAskReply !== undefined &&
      failedAskReply.trim() !== "" &&
      text.trim() === failedAskReply.trim()
  );
  const holdsDraftAskReply = useWordsFact(
    words,
    (text) =>
      draftAskReply !== undefined && draftAskReply !== "" && text.trim() === draftAskReply.trim()
  );
  const refused = isApproval ? ASK_APPROVAL_WORDS.refused : ASK_FORM_WORDS.refused;
  const askReplyRefusal = holdsFailedAskReply
    ? refused.reply
    : holdsDraftAskReply
      ? refused.reply_no_retry
      : null;
  const answerRefusal =
    versionHold ??
    askReplyRefusal ??
    submitHint ??
    (canAnswer
      ? null
      : hasOptions && !otherSelected && selected.length === 0
        ? ASK_FORM_WORDS.answer_refused.no_pick
        : ASK_FORM_WORDS.answer_refused.no_words) ??
    readWait;
  const answerPlaceholder = reasonRequired
    ? ASK_FORM_WORDS.placeholder.why
    : !changing
      ? ASK_FORM_WORDS.placeholder.reply_or_answer
      : selected.length > 0
        ? ASK_FORM_WORDS.placeholder.add_note
        : ASK_FORM_WORDS.placeholder.own_words;
  const sendAnswer = (text: string, event?: Event) => {
    if (answerRefusal !== null) return;
    submitGuard.guard("answer", () => {
      setFormRefusal(formRefusalKey, undefined);
      const answerSelection = isApproval || hasOptions ? selected : [];
      mutation.mutate({
        ask,
        at: pressOn(refusalSurface, versions, formPlaceAtPress()),
        inboxSend: inInbox,
        input: answerAskInput(displayedAsk, answerSelection, text, replacing.current),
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
      if (otherSelected && words.read() === "") {
        resetTextareaHistory(answerFieldRef.current?.textarea() ?? null, "");
      }
      setOtherSelected(!otherSelected);
      return;
    }
    setSelected([]);
    setOtherSelected(true);
  };

  const answerNow = (press?: Event) => {
    if (answerRefusal !== null) return;
    const text = words.read();
    if (!isApproval && !hasOptions && isQuestionShapedAnswer(ownWords(text).trim())) {
      choiceFocus.grant();
      setQuestionChoice(true);
      return;
    }
    sendAnswer(text, press);
  };
  const submit = (event: FormEvent<HTMLFormElement>, press?: Event) => {
    event.preventDefault();
    answerNow(press);
  };
  const sendClarification = () => {
    if (clarificationRefusal !== null) return;
    const text = words.read();
    submitGuard.guard("ask reply", () => {
      markAnswerReply(ask.id, text);
      clarification.mutate({ ask, questionWords: question.line(), text });
    });
  };
  const discardClarification = () => {
    const kept = clarification.kept;
    if (kept === undefined) return;
    const text = keptClarificationText(kept.body);
    if (text !== undefined) clearAnswerReply(ask.id, text);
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
  const takenBackWords = lastTakenBackWords(answers);
  const holdsOnlyTakenBack = (text: string) =>
    takenBackWords !== "" && text.trim() === takenBackWords;
  const unsentAnswer = useWordsFact(words, (text) =>
    completed !== null &&
    (justAnswered === null || text.trim() !== answeredText.trim()) &&
    !holdsOnlyTakenBack(text)
      ? text
      : ""
  );
  const closedOnTakenBack = useWordsFact(
    words,
    (text) => completed !== null && !changing && holdsOnlyTakenBack(text)
  );
  useEffect(() => {
    if (!closedOnTakenBack) return;
    if (clearAnswerDraft(ask.id, takenBackWords)) {
      resetTextareaHistory(sharedDraftKey({ askId: ask.id, store: "answer" }), "");
    }
  }, [ask.id, closedOnTakenBack, takenBackWords]);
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
    approveRefusal: versionHold ?? askReplyRefusal,
    choice: questionChoice,
    clarificationRefusal,
    versionHold,
  };
  const [heldForm, setHeldForm] = useState<typeof formNow | null>(null);
  const held = refusing ? (heldForm ?? formNow) : null;
  if (held !== heldForm) setHeldForm(held);
  const shown = held ?? formNow;
  if (questionChoice && backLanded) setBackLanded(false);
  const replied = useRef(false);
  replied.current = !shown.choice && backLanded;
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

  const keptAskReply = clarification.kept;
  const retryAskReply = keptAskReply?.retry;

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
    answerNow,
    answerOut,
    answerPlaceholder,
    answerRefusal: shown.answerRefusal,
    approveRefusal: shown.approveRefusal,
    answers,
    askChanged,
    replied,
    canChangeAnswer,
    cancelChanging,
    changing,
    choiceShown: shown.choice,
    clarification:
      keptAskReply === undefined || retryAskReply === undefined
        ? clarification
        : {
            ...clarification,
            kept: {
              ...keptAskReply,
              retry: () => submitGuard.press("ask reply", retryAskReply),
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
    askReplyOut,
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
    takeBack,
    takeBackFailure,
    takeChangeFocus,
    takeChoiceFocus: choiceFocus.take,
    takeFormRefusalFocus: takeRefusalFocus,
    takeTakenBackFocus,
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
