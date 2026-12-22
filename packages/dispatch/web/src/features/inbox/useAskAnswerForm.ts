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
  /** Data the Inbox response already hydrated for this card's first render. */
  initialThread?: AskRead;
  /** Timestamp of the Inbox snapshot that supplied initialThread. */
  initialThreadUpdatedAt?: number;
  /** Called once the server has recorded the reader's answer from this card. */
  onAnswered?: AskAnswered;
  /** Opens the form for an answer the viewer may change, instead of its completion record. */
  initiallyChanging?: boolean;
  /** Whether the press that opened this card still gives its focus to the initial change. */
  takeInitialChangeFocus?: () => boolean;
  /** Told each time a change of the answer is over: the change form closed - saved, cancelled,
   *  or shut by a refusal - or, under `initiallyChanging`, the form never opened, because the
   *  answer was no longer the viewer's to change by the time the card knew it. */
  onChangeEnd?: () => void;
  /** Whether the form reads the ask's thread (`GET /api/v1/asks/{id}`), which the card's thread,
   *  its recipients and its edit history draw, and which tells the form the ask changed or
   *  closed under the reader. Default `true`. `AskCard` turns it on only while the card stands on
   *  screen or near it (`useQueriesOnScreen`), and a card out of sight keeps the thread it holds; a
   *  caller that draws no thread and sends no such read turns it off, and the form then draws
   *  from the ask it is handed and the answers it records. */
  readThread?: boolean;
}

/** One press of the answer: the ask it is of (`AskPress`), what it sends, its question as the
 *  label names it (`questionWords`), and where and for which version it was pressed, which a
 *  refusal of the form gives its focus back to (`pressOn`). */
interface AnswerPress extends AskPress {
  readonly inboxSend: boolean;
  readonly input: AnswerAskInput;
  readonly at: FormRefusalPress;
  readonly questionWords: string;
  timing?: NamedPress | undefined;
}

/** Whether a press changes an answer the server has already recorded, which its input names by
 *  that answer's time (`answerAskInput`). */
function changesAnswer({ input }: AnswerPress): boolean {
  return input.expected_answer_at !== undefined;
}

/** The press a kept Retry's landing or refusal hands on: the press the reader made the Retry
 *  under, while they have not moved away from it since (`FormRefusalPress.byReader`). */
function readerHandOff(at: FormRefusalPress): WritePress {
  return at.byReader ? (at.handOff ?? null) : null;
}

/** The versions a press of an answer to `ask` judges: each document the request names, at the
 *  version the request names (`requestVersions`). */
export function formRefusalVersionsOf(ask: Ask): string | undefined {
  return ask.approval === undefined
    ? undefined
    : requestVersions(ask.approval.documents, {
        artifact_id: ask.approval.artifact_id,
        version: ask.approval.version,
      });
}

/** One press of a question back: the ask it is of (`AskPress`), the text it posts, and its
 *  question as the label names it (`questionWords`). The text is frozen with the press, a
 *  mention the reader picked in it included. */
interface ClarificationPress extends AskPress {
  readonly questionWords: string;
  readonly text: string;
}

/** An ask's form, as `useAskAnswerForm` answers it: the state the ask body draws, and the read of
 *  the ask's thread that its card draws the thread, the recipients and the edit history from.
 *  Every state of the form lives as long as the form does, so a body drawn again for it - its
 *  form after its record, or its record after its form - draws what the one before it drew. */
export interface AskAnswerForm {
  readonly answerFailure: AskAnswerFailure | null;
  /** The mounted answer box of this form, cleared by MentionField when the body unmounts. */
  readonly answerFieldRef: RefObject<MentionFieldHandle | null>;
  readonly answerPlaceholder: string;
  /** Every real answer, oldest first, from the thread read. */
  readonly answers: AskAnswerWithTrees[];
  readonly askChanged: boolean;
  /** Why Answer (Save answer) refuses the draft, or null if it can send. The form keeps the
   *  reason it had when the write started until it releases its controls (`refusing`). */
  readonly answerRefusal: string | null;
  /** Whether an answer of this ask is out: the server write itself, not the Inbox's read after
   *  it, or a kept answer of the ask made again. Answer says "Answering…" ("Saving…") while it
   *  is, and the answer box takes no Quote reply. */
  readonly answerOut: boolean;
  readonly canChangeAnswer: boolean;
  readonly cancelChanging: () => void;
  readonly changing: boolean;
  /** Whether the choice a question-shaped answer offers is drawn, read as `answerRefusal` is. */
  readonly choiceShown: boolean;
  readonly clarification: OutstandingAnswerWrite<ClarificationPress>;
  /** Why Ask back refuses the draft as it stands: it posts what the box holds, and the box is
   *  empty. Read as `answerRefusal` is. */
  readonly clarificationRefusal: string | null;
  /** Discards a kept question back and releases its draft's hold. */
  readonly discardClarification: () => void;
  /** Whether the question back this card sent has landed and taken the choice a question-shaped
   *  answer offers away in the render last drawn, so Ask back instead leaves under the reader's
   *  own press. Held in a ref written at each render of the form's host, as `closedByReader` is,
   *  for that button's hand-off (`AskBody`'s `focusAskBackInstead`); the module doc of
   *  `components/focus-place.ts` states the rule. */
  readonly askedBack: { readonly current: boolean };
  /** Whether the reader's own act closes the form in the render last drawn: this card recorded
   *  their answer (`completed` is the ask it answered, or, for an answer that landed with no
   *  answer to give, the ask as read again after it), or they cancelled a change. Held in a ref
   *  written at each render of the form's host, which outlives a body the card draws anew for
   *  the record, so the form's going reads the render that takes it away. The form's own hand-off
   *  keeps such a close's landing (`useAnswerFormFocus`); the module doc of
   *  `components/focus-place.ts` states the rule. */
  readonly closedByReader: { readonly current: boolean };
  /** The settled ask whose record stands in place of the form, or null while the form is drawn. */
  readonly completed: AskWithTrees | null;
  /** The ask the form is drawn for: the thread read's once the question changed or the ask
   *  closed under the reader, else the one its caller handed. */
  readonly displayedAsk: AskWithTrees;
  readonly edits: AskEditWithTrees[];
  /** Dispatch's refusal of this form's Approve for the form of The Spec, kept for the ask. */
  readonly formRefusal: ApiError | null;
  readonly inInbox: boolean;
  readonly onFormAttached: (form: HTMLFormElement) => void;
  readonly isApproval: boolean;
  readonly mutation: OutstandingAnswerWrite<AnswerPress>;
  readonly otherSelected: boolean;
  /** Whether the action holds at Answer, never an implicit Ask back, while nothing is picked. It
   *  does so for words whose pick is not known (`AnswerPick.held`) - after an edit of the question
   *  dropped the reader's pick, or on a draft a build that kept no pick kept - until the reader
   *  picks or edits; and, whatever the reader writes, on an ask whose own answer landed: on the
   *  ask this form's answer landed on (`landedOn`) until the card leaves, and on any card of the
   *  ask until the Inbox adopts its read after that answer (`useInboxSendHold`). */
  readonly pickHeld: boolean;
  /** Whether a question back of this ask is out: the form's own, or a kept one made again. Ask
   *  back says "Sending…" while it is, and the answer box takes no Quote reply. */
  readonly questionBackOut: boolean;
  /** The question's plain-text projection as a write's label names it (`useQuestionLabel`),
   *  read at the press: the ask body's Rewrite carries it, as the form's own writes do. */
  readonly questionLabel: () => string;
  /** Reads the names of the references the question's projection holds, for the labels of this
   *  form's writes; the card mounts it wherever it draws. */
  readonly questionReads: ReactNode;
  /** Whether the answer box stood for a reason the option picked needs at the body's last
   *  commit, so the box takes the focus as it comes to stand for one, and not again when a body
   *  is drawn again for the form. */
  readonly reasonFieldShownBefore: { current: boolean };
  readonly reasonRequired: boolean;
  /** Whether picking the option of this label makes the answer box stand for a reason. */
  readonly requiresReason: (label: string) => boolean;
  /** Whether the form refuses a press: a write of it is out, or, inside `NoTooltips`, the read of
   *  the thread after its landing is not yet drawn. */
  readonly refusing: boolean;
  readonly selectRealOption: (label: string) => void;
  readonly selected: readonly string[];
  readonly sendAnswer: (text: string, event?: Event) => void;
  readonly sendClarification: () => void;
  readonly setQuestionChoice: Dispatch<SetStateAction<boolean>>;
  /** The ask's answer draft, which every other answer box of the ask mounted beside this one
   *  shows too (`useAnswerDraft(ask.id)`); none while the reader changes a recorded answer, whose
   *  text is this form's own. */
  readonly sharedDraft: SharedDraft | undefined;
  readonly startChanging: () => void;
  readonly submit: (event: FormEvent<HTMLFormElement>, press?: Event) => void;
  readonly submitGuard: SubmitGuard;
  /** Whether the press that opened the change gives its focus to the newly drawn form. */
  readonly takeChangeFocus: () => boolean;
  /** Whether Ask back instead takes the focus as it is drawn (`AskBody`'s `focusAskBackInstead`):
   *  true once for the reader's own submit that offered the choice, and false once that landing
   *  is spent or the reader acted again (`useFocusGrant`), so the choice the form keeps, drawn
   *  again later - the ask closed and reopened elsewhere - takes none. The module doc of
   *  `components/focus-place.ts` states the rule. */
  readonly takeChoiceFocus: () => boolean;
  /** Whether the press that the kept refusal answers gives its focus to this form, whose root is
   *  the one given: true once, and only for this form or a form drawn in its place. */
  readonly takeFormRefusalFocus: (root: Element | null, restoreDisabled: boolean) => boolean;
  readonly toggleOther: () => void;
  readonly threadQuery: UseQueryResult<AskRead, Error>;
  readonly unsettled: string | undefined;
  readonly unsentAnswer: string;
  /** The files pasted or dropped into the answer box, each uploaded and its text added to the
   *  answer of the ask it was pasted under. */
  readonly upload: DraftUpload<string>;
  /** The words in the form's box: the ask's draft (`useAnswerDraft`), or a change's own words
   *  while the reader changes a recorded answer (`changeAnswerWords`). A press reads them, and
   *  the box alone draws them (`useAnswerWords`), so a keystroke draws the box and its sends and
   *  not the card around them: the form draws only the facts of them it decides by
   *  (`useWordsFact`), which a keystroke rarely changes. */
  readonly words: AnswerWords;
}

/** The subject an answer to the ask `askId` is of (`WriteSpec.subject`), which the form drawn
 *  for that ask takes a kept one up by. */
function answerSubject(askId: string): string {
  return `answer:${askId}`;
}

/** The words a form's box holds (`AskAnswerForm.words`), for the box that draws them: the one part
 *  of the card a keystroke draws again. */
export function useAnswerWords(words: AnswerWords): string {
  return useSyncExternalStore(words.subscribe, words.read);
}

/** What `select` reads of the words a form's box holds, compared by value: the form draws again
 *  when it changes, and not at each keystroke. */
function useWordsFact<T extends boolean | string | null>(
  words: AnswerWords,
  select: (text: string) => T
): T {
  return useSyncExternalStore(words.subscribe, () => select(words.read()));
}

/** The words of a change of a recorded answer (`AnswerWords`), held as the ask's draft words are
 *  but by the form alone: an answer the server has recorded is not unsent text, so no other card
 *  reads them and the tab keeps none of them. */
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
  // Inside an Inbox the Inbox holds the answer by ask (`AskAnswerWritesContext`): every card of
  // the ask reads that one write, through the read of the Inbox after an Inbox Send too
  // (`useInboxSendHold`).
  const inboxHold = useInboxSendHold(AskAnswerWritesContext, "answer", ask.id);
  // A card far off the screen in a long list (`ReferenceReadsHeld`) reads who is signed in as the
  // cache holds it, without following the read.
  const viewer = useQuery({
    ...whoAmIQuery(),
    subscribed: !useContext(ReferenceReadsHeld),
  }).data?.login;
  const [questionChoice, setQuestionChoice] = useState(false);
  const [justAnswered, setJustAnswered] = useState<Ask | null>(null);
  // The ask this form's own answer landed on. The answer is no unsent draft, but the card the
  // Inbox keeps drawn while its read after the answer is out still reads Answer from the pick
  // beside the cleared words; when the card leaves, the draft and pick go only if the box is still
  // empty after trimming. Non-whitespace words typed after the landing stay in the tab with that
  // pick. Until then the action stays Answer over no pick, never an offer to ask back. A card drawn
  // anew for the ask before the Inbox adopts that read - the reader went to another row and came
  // back - has no such note, and holds on the Inbox's own hold on the ask, which outlives the card
  // (`pickHeld`).
  const [landedOn, setLandedOn] = useState<string | undefined>(undefined);
  useEffect(() => {
    if (landedOn === undefined) return;
    return () => {
      dropAnswerDraft(landedOn, "");
    };
  }, [landedOn]);
  // A resumed or sibling write can supply the record without granting this form a close landing.
  const justAnsweredByReader = useRef(false);
  const [keptRefusal, setKeptRefusal] = useState<{
    readonly askId: string;
    readonly error: Error;
  } | null>(null);
  const [askChanged, setAskChanged] = useState(false);
  const [changing, setChanging] = useState(false);
  // Whether the reader's Cancel closed the change form (`closedByReader`).
  const [cancelled, setCancelled] = useState(false);
  // Whether the question back this card sent has landed (`askedBack`).
  const [backLanded, setBackLanded] = useState(false);
  // The form lives across the record being replaced by a new body, so it keeps the press's
  // focus until the new body has its controls.
  const changeFocus = useRef<(() => boolean) | undefined>(undefined);
  const takeChangeFocus = useCallback(() => {
    const take = changeFocus.current;
    changeFocus.current = undefined;
    return take?.() ?? false;
  }, []);
  // The one landing the reader's submit grants Ask back instead (`takeChoiceFocus`).
  const choiceFocus = useFocusGrant();
  // The reader's unsent answer - what they typed, a mention picked in it included - which
  // outlives this form: the ask's own Inbox row can leave under it (withdrawn, resolved, or
  // answered by somebody else), and the reading column then keeps the question with this text
  // under it rather than taking both off the screen.
  const draftWords = useAnswerDraft(ask.id);
  const draftQuestionBack = useAnswerQuestionBack(ask.id);
  // The words of a recorded answer the reader is changing. They are this form's own and never the
  // shared draft: an answer the server has recorded is not unsent text, so a change they cancel
  // or walk away from leaves nothing behind for another card to show them as one
  // (`unsentAnswer`). While the change is under way the form says so, and no more
  // (`answer-changes.ts`), so the reading column keeps the row the change is in.
  // Cancelling is what puts the draft that stood before the change back in the box.
  const [changeWords] = useState(changeAnswerWords);
  const words = changing ? changeWords : draftWords;
  const setAnswerText = words.set;
  // The reader's pick, beside their words in the same draft (`useAnswerPick`): a card drawn again
  // for the ask draws both, so its action answers and never sends the words as a question back.
  // A change of a recorded answer picks in this form's own state, as its text is.
  const [draftPick, setDraftPick] = useAnswerPick(ask.id);
  const [changePick, setChangePick] = useState<AnswerPick>(NO_PICK);
  const pick = changing ? changePick : draftPick;
  const setPick = changing ? setChangePick : setDraftPick;
  const selected = pick.selected;
  const otherSelected = pick.other;
  // A pick the reader makes is theirs, which lets a held pick go.
  const setSelected = (next: SetStateAction<readonly string[]>) =>
    setPick((current) => ({
      held: false,
      other: current.other,
      selected: typeof next === "function" ? next(current.selected) : next,
    }));
  const setOtherSelected = (other: boolean) =>
    setPick((current) => ({ ...current, held: false, other }));
  // The Inbox's own hold on the ask once its answer landed and until the Inbox adopts its read
  // after the answer: pending, with the write itself no longer out.
  const inboxReadsAfterAnswer = inboxHold?.pending === true && !inboxHold.writing;
  const pickHeld =
    (pick.held || landedOn === ask.id || inboxReadsAfterAnswer) &&
    selected.length === 0 &&
    !otherSelected;
  const replacing = useRef<AskAnswer | undefined>(undefined);
  // A refusal of Approve for the form of The Spec belongs to the request, not to this card
  // (`doc/form-refusals.ts`): its document's header and each card of the request read it under one
  // key, and a host that draws the card again while the answer is out reads it back. It holds the
  // press it answers, with this card and the versions, which each press carries (`AnswerPress.at`),
  // so the focus goes back to this card and to no other place of the request. The key is the
  // request's own, which the header of each document the request names reads too.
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
  // The ask's thread, as every view of it on the page reads it (`useAskThreadRead`).
  const threadQuery = useAskThreadRead({
    ask,
    enabled: readThread,
    getAskThread,
    initialThread,
    initialThreadUpdatedAt,
  });
  const edits = threadQuery.data?.edits ?? [];
  const answers = threadQuery.data?.answers ?? [];
  // What a press does to the card goes to the press's own ask. Its callbacks run with the newest
  // render's values (`useKeyedWrite`), and a host may draw this form for one ask after another,
  // so the state they set - the answer the card shows, the form it closes, the choice it clears -
  // is set only while the form is drawn for the press's ask (`drawnFor`), and never on the ask
  // the card shows by then; the reads they refresh are the press's ask's either way. Text a press
  // addresses to its ask is this form's own while the form is drawn for that ask, and that ask's
  // draft once a host has drawn the form for another (`setAnswerDraft`), so the text a landing
  // clears, or an upload adds, is the press's ask's and never the one the card shows.
  const drawnFor = (press: AskPress) => press.ask.id === ask.id;
  const setAnswerTextOf = (askId: string, next: SetStateAction<string>) => {
    if (askId === ask.id) setAnswerText(next);
    else setAnswerDraft(askId, next);
  };
  const answerFieldRef = useRef<MentionFieldHandle | null>(null);
  /** Starts afresh the history of the answer text a landing of `askId`'s empties, as
   *  `setAnswerTextOf` picks it: the change form's own box while this form changes a recorded
   *  answer of that ask, else the ask's shared draft, in whichever box shows it. */
  const resetLandedAnswer = (askId: string) =>
    resetTextareaHistory(
      askId === ask.id && changing
        ? (answerFieldRef.current?.textarea() ?? null)
        : sharedDraftKey({ askId, store: "answer" }),
      ""
    );
  // The question as the labels of this form's two writes read it: its plain-text projection,
  // the words the card draws (`useQuestionLabel`). A label is its press's ask's, so each press
  // carries the line as it reads at the press, while the form is drawn for that ask: a Retry
  // made once a host has drawn the form for the next one names the question it answers.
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
    // The two refusals below, which the same answer meets again however often it is sent, keep
    // no form refusal, so each ends the watch of the press (`settlePress`), which nothing reads
    // after it. A failure a retry may pass keeps the watch, since the retry sends this press
    // again.
    if (error instanceof ApiError && error.code === "ASK_EDITED") {
      // The question changed under the answer: the card reads the ask afresh, and the pick's trim
      // to the options the re-read question offers decides what of a pick stays (below). Words in
      // the box are the reader's answer. Where the re-read question offers options and nothing is
      // picked - an edit can give a question that offered none its first options - they hold the
      // action at Answer, refused, until the reader picks or writes again, so the edit never sends
      // their answer as a question back in one press.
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
      // Each refusal meets the same change again, so the form it was sent from closes and the
      // card shows the thread's current answer, not one this card recorded earlier.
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
      // Dispatch refused the approval and wrote the reason a request for changes sends to the
      // author: the card picks Request changes with that reason (below, from the kept refusal),
      // and one more press sends it. The reason goes in the request's draft of the press's ask
      // before the refusal shows, so Answer is ready for the focus that the press owes. The kept
      // refusal of the form says it, so a kept answer's keeps no refusal of its own beside it.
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
  // The card says why an answer was refused, in the ask's own words, beside the draft it holds;
  // the shell's indicator shows the answer only while it is out. The row's removal from the
  // Inbox and its restore on a refusal are the decline's too, and are written once, beside the
  // Inbox's own hold on the row while the write is out (`outstanding-answers.ts`). Each press
  // carries the ask it answers: `retry()` runs the newest render's `request` and callbacks with
  // the press's own values (`useKeyedWrite`), and a host may draw this card for one ask after
  // another, so a Retry sends the stopped answer to its own ask under its key, and its landing
  // reads that ask again.
  const mutation = useOutstandingAnswerWrite(AskAnswerWritesContext, ask.id, {
    drawnFor: answerSubject(ask.id),
    // A write's label is one line the Writes indicator reads as text, so it holds the question's
    // plain-text projection: the reading list's `write-label` (`DISPATCH_READING_SURFACES`).
    label: (press: AnswerPress) => `Answer to “${press.questionWords}”`,
    made: ASK_FORM_WORDS.stopped.answer_done,
    // This card, when chosen under `KeptRetryHold`, receives a kept Retry's refusal for the ask and
    // versions it draws now, and handles it as a refusal of its own press. The Retry's captured
    // press survives a remount; the refusal starts no new focus watch.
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
      // The words the kept answer carried - Dispatch's record of them, else the request it was
      // kept as - and the pick beside them leave the draft only while the box still holds them:
      // words the reader typed there while its Retry was out are theirs, and stay.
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
    // The attempt that makes `request` registers the press under the write's key for its timing.
    write: (press: AnswerPress, bounds) => {
      if (press.timing !== undefined) {
        registerNamedWrite(bounds.key, press.timing);
        delete press.timing;
      }
      return api.answerAsk(press.ask.id, press.input, bounds);
    },
    subject: (press: AnswerPress) => answerSubject(press.ask.id),
    // A change to an answer the server has already recorded leaves the Inbox alone: the ask has
    // no open row there to take out. An Inbox Send leaves its row for the read of the Inbox after
    // it, since Dispatch dismisses the thread for its writer as it records the answer.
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
        // Answered either way; with no answer to give, the card reads the ask afresh instead of
        // showing the one Dispatch would have handed back.
        setJustAnswered(updatedAsk);
        if (!changed) setLandedOn(press.ask.id);
      }
      // The text is the recorded answer now, not an unsent draft: a later card for this ask
      // starts empty, and nothing offers to copy what the server already took. The pick goes with
      // the card (`landedOn`), not at once: the card the Inbox keeps drawn while its read after the
      // answer is out still reads Answer. Where this form draws another ask by now, no card of it
      // draws the answered one, and its draft goes, pick and all, once its words are gone.
      resetLandedAnswer(press.ask.id);
      setAnswerTextOf(press.ask.id, "");
      if (!drawnFor(press) && !changed) dropAnswerDraft(press.ask.id);
      if (changed || updatedAsk === null) {
        if (updatedAsk?.answer != null) {
          const changedAnswer = updatedAsk.answer;
          // Over any read of the thread still out, which was asked before the change and would
          // put back the answer it replaced (`replaceQueryData`).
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
      // An answer on an issue document can also change the decision block's stored content.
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
  // A question back carries its ask as an answer does, for the same reason, and inside an Inbox
  // the Inbox holds it by ask as it holds the answer, so its refusal outlives this card. It
  // leaves the ask's row in the Inbox's read: the turn it hands the asker is read afresh. It is
  // the ask's (`clarification:<ask id>`), so a card drawn for the ask after a reload takes up one
  // the reload ended without Dispatch's verdict (`kept`), with Retry under its own key.
  const clarification = useOutstandingAnswerWrite(AskClarificationWritesContext, ask.id, {
    drawnFor: clarificationSubject(ask.id),
    // The same line of the Writes indicator: `write-label` again (see above).
    label: (press: ClarificationPress) => `Question back on “${press.questionWords}”`,
    made: ASK_FORM_WORDS.stopped.clarification_done,
    // A kept question back that lands from its Retry here does what a press's own landing does,
    // but the box lets its words go only while it still holds them: words the reader typed there
    // while its Retry was out are theirs, and stay.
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
    // The clarification is a comment, so a session the reader mentioned in its words is
    // delivered it; the words are frozen with the press. It is made from its request alone, so
    // the store keeps it from the press and a reload before it went out still holds it.
    request: (press: ClarificationPress) => askCommentRequest(press.ask, press.text),
    subject: (press: ClarificationPress) => clarificationSubject(press.ask.id),
  });

  // The thread read is the truth once the question changed under the draft, and once the ask
  // was answered or resolved elsewhere while this card still holds its open row (an Inbox row
  // kept in place while the reader is on it): the card then shows the recorded outcome.
  const threadAsk = threadQuery.data?.ask;
  const displayedAsk =
    threadAsk !== undefined && (askChanged || threadAsk.state !== "open") ? threadAsk : ask;
  const formRefusal = useFormRefusal(formRefusalKey, formRefusalVersionsOf(displayedAsk));
  // The kept refusal picks Request changes, in this card and in a card drawn after it, once for
  // each refusal. The pick is the ask's draft, a store other cards read, so it is written after
  // the render and before the paint: the option is never unpicked for a frame.
  const pickedFor = useRef<ApiError | undefined>(undefined);
  useLayoutEffect(() => {
    if (formRefusal === pickedFor.current) return;
    pickedFor.current = formRefusal;
    if (formRefusal !== undefined) {
      setPick((current) => ({ ...current, held: false, selected: ["Request changes"] }));
    }
  }, [formRefusal, setPick]);
  // The pick keeps only the options the question as drawn offers, as a change of a recorded answer
  // does (`startChanging`), and at most one on an ask that takes one: whenever those options
  // change, not only after a refused edit, since a draft picked before an edit the reader never
  // sent comes back to a card drawn for the edited question. Where the trim leaves nothing and the
  // box holds the reader's words, the action holds, as after a refused edit (`held`).
  const offeredOptions = displayedAsk.options;
  const takesSeveral = displayedAsk.multiple;
  // What the reader wrote in the box, which every check of it reads: their own lines, without a
  // quote's (`> ` lines, Quote reply's), which are the asker's words. A box holding a quote alone
  // holds no answer, no reason and no question back; what is sent is the whole box, quote and all.
  // Ask back refuses such a box (`emptyDraftRefusal`), the one rule for every send of what a box
  // holds. Each check is a fact of the words (`useWordsFact`), never the words themselves.
  const clarificationRefusal = useWordsFact(words, emptyDraftRefusal);
  const boxHoldsWords = clarificationRefusal === null;
  useLayoutEffect(() => {
    // A read of the ask that carries no options at all says nothing about what it offers - a
    // thread read drawn while the card's own read is out, say - so the pick stands.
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
  // A kept answer's pick is the reader's, as its words are, and its Retry sends it again. Where
  // the ask's draft holds no pick (it went with another tab, say), the request the answer was kept
  // as gives it back, once for each such request this card takes up: one that ended without
  // Dispatch's verdict, one whose Retry Dispatch refused, or one that is out again - a reload's or
  // Pending changes' Retry - which Dispatch may then refuse. It gives back only the options the
  // question as drawn still offers: where an edit dropped them and the draft is held for that, the
  // hold stays. A pick the draft holds is the reader's newer one, and stays.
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
  // The kept refusal puts its reason before the note in the request's draft, once for each
  // refusal, also when the press was in the document's header or in another card.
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
    // `changing` is still false this render, so the recorded pick and text go straight to the
    // form's own state rather than through `setPick` and `setAnswerText` into the shared draft.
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
  // No dependency list on purpose: it runs after every render until the viewer and the recorded
  // answer have both resolved, then once (the ref is the guard), so `mode="change"` opens the form
  // as soon as the card knows the viewer may change the answer, and tells its host the change is
  // over where it may not.
  useEffect(() => {
    if (!initiallyChanging || initialChangeConsumed.current) return;
    if (viewer === undefined || recordedAsk === null) return;
    initialChangeConsumed.current = true;
    if (canChangeAnswer) startChanging(takeInitialChangeFocus);
    else onChangeEnd?.();
  });
  // A change is over once the form it opened closes, however it closed. No dependency list on
  // purpose, as above: the ref holds whether a change was open at the last commit.
  const changeWasOpen = useRef(false);
  useEffect(() => {
    if (changing) {
      changeWasOpen.current = true;
    } else if (changeWasOpen.current) {
      changeWasOpen.current = false;
      onChangeEnd?.();
    }
  });
  // An open change is writing under way, whatever its words or pick hold: back at the recorded
  // words, or with only another option picked, the reader is still in it, and the focus may be in
  // it. The Inbox keeps the ask's row for it after the row leaves its list (`answer-changes.ts`).
  // Only that fact leaves the form: the words stay its own. A change sent, cancelled or unmounted
  // is over.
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
  // Answer is held as the Inbox holds its answer (`useInboxSendHold`), and says "Answering…" only
  // while the write itself is out; outside an Inbox, while the form's own write is out.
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
  // Holds the form while its own press or any kept answer/question back of this ask is out, so a
  // press then never sends the same words a second time under a new key.
  const isSubmitting = answerPending || mutation.keptPending || questionBackOut;
  // The server rejects Request changes without text; the form says so instead of leaving the
  // submit button silently dead.
  const requiresReason = (label: string): boolean => isApproval && label === "Request changes";
  const reasonRequiredFor = selected.find(requiresReason);
  const reasonRequired = reasonRequiredFor !== undefined;
  // The four submit rules: an approval needs a choice (and a reason when the choice demands
  // one); free text needs text; "Other" needs text; options need a choice. With no option picked
  // on an ask that offers options, the box holds a question back, which the card's action sends
  // instead (`useAskCardMenu`'s `asksBack`).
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
  // The words of a question back that did not go out as far as this card knows: one Dispatch
  // refused or the reader stopped (`clarification.error`), or one a reload kept (`kept`). While
  // the box still holds them they are a question, not an answer, whatever is picked: Answer
  // refuses them, so neither a press nor Ctrl+Enter sends them as the answer and closes the ask.
  // Retry landing empties the box, Discard lets the kept one go, and an edit of the words makes
  // them the reader's again.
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
  /** Why Answer refuses the draft as it stands, or null while it would take it. */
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
      // Each press is answered on its own: the refusal of the last one goes with it.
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
      // The pick and the words are one draft, so the two writes go one after the other, never
      // one inside the other's updater. Clearing Other replaces the whole draft, even when the
      // box is already empty.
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
    // The buttons swallow their own refused clicks, but Ctrl/Cmd+Enter in the field submits the
    // form without passing through one, so the form owes the same refusal.
    if (answerRefusal !== null) return;
    // An answer to an ask with no options is the box's text, so one that reads as a question
    // asks whether it is one: Ask back instead, or Answer with it anyway. An ask that offers
    // options asks back from its own action while none is picked, and needs no such step.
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
  // A form drawn again - a change begun, an ask reopened elsewhere - is closed by nobody yet:
  // React's pattern for state derived from a change, so no later close reads a spent Cancel.
  if (completed === null && cancelled) setCancelled(false);
  // This card's own answer to the ask while the card holds no answer of Dispatch's for it: one
  // that landed with none to give (`409 KEY_COMMITTED`), which the card reads the ask again for,
  // or one still out. The record a read draws in the form's place then is that answer's doing, as
  // a hold through the answer counts it in an Inbox (`useHeldThroughAnswer`). The read can come
  // before the write is done: a landing with no answer refreshes every read as it lands
  // (`write-store.ts`), while the write still counts as out.
  const ownAnswer = !inInbox && justAnswered === null && mutation.variables?.ask.id === ask.id;
  const answerReadAgain = ownAnswer && mutation.isSuccess;
  const closedByReader = useRef(false);
  closedByReader.current =
    completed !== null &&
    ((justAnswered !== null && justAnsweredByReader.current) ||
      cancelled ||
      answerReadAgain ||
      (ownAnswer && mutation.isPending));
  // Once that record is drawn, the answer's write is spent, as a Cancel is: a form drawn again -
  // the ask reopened elsewhere - is closed by nobody yet.
  const { reset: spendAnswer } = mutation;
  useEffect(() => {
    if (completed !== null && answerReadAgain) spendAnswer();
  }, [answerReadAgain, completed, spendAnswer]);
  // What the reader typed and no form will ever send: the question closed under them - withdrawn,
  // resolved, or answered by somebody else - while their answer was still a draft. The card keeps
  // it where they can read and copy it, since the box it was in has gone. Their own answer is not
  // this: it left as a draft the moment the server recorded it.
  const unsentAnswer = useWordsFact(words, (text) =>
    completed !== null && justAnswered === null ? text : ""
  );
  const reasonFieldShownBefore = useRef(false);
  // A file's text joins the answer of the ask it was pasted or dropped under, which its press
  // carries (`useDraftUpload`, `setAnswerTextOf`); only text added to the field on screen puts its
  // question choice away.
  const upload = useDraftUpload((text: string, askId: string) => {
    // The box takes the text as a native edit only while it shows the upload's draft, read as
    // it stands at the landing.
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
  // The newest write of the form that has landed, by when it was sent: 0 while none has.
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
  // What a refused control is drawn from, recorded while rendering as the landing is, in the
  // first render that refuses: the press, before the landing empties the box.
  const formNow = { answerRefusal, choice: questionChoice, clarificationRefusal };
  const [heldForm, setHeldForm] = useState<typeof formNow | null>(null);
  const held = refusing ? (heldForm ?? formNow) : null;
  if (held !== heldForm) setHeldForm(held);
  // What the refusing controls are drawn from: the press as the refusal found it while it
  // refuses, else the form now.
  const shown = held ?? formNow;
  // A choice offered again has had no question back land under it yet: React's pattern for state
  // derived from a change, so a later removal of Ask back instead reads no spent landing. The
  // choice a refusing form still draws from the press (`held`) is no new offer.
  if (questionChoice && backLanded) setBackLanded(false);
  const askedBack = useRef(false);
  askedBack.current = !shown.choice && backLanded;
  // A refusal for the form is the request's that the press was of (`onError` keeps it there), so
  // the card shows it from what is kept for the request it shows, never from the write's last
  // error: a host may draw the card for another request while the answer is out, and that
  // request was not refused. Every other failure is the press's, with its Retry.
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
