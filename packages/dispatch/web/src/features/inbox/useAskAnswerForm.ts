import { type UseQueryResult, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type Dispatch,
  type FormEvent,
  type ReactNode,
  type SetStateAction,
  useCallback,
  useContext,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { ApiError, answerAskRequest, api, isSpecFormRefusal } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import { holdReadThrough } from "../../api/read-bound";
import type {
  AnswerAskInput,
  Artifact,
  Ask,
  AskAnswer,
  AskAnswerWithTrees,
  AskEditWithTrees,
  AskRead,
  AskWithTrees,
} from "../../api/types";
import { useHeldThroughAnswer } from "../../components/held-press";
import { useFocusGrant } from "../../components/reader-acts";
import { useTooltips } from "../../components/tooltips";
import { type SubmitGuard, useSubmitGuard } from "../../hooks/useSubmitGuard";
import { beginNamedPress, type NamedPress, registerNamedWrite } from "../../lib/browser-timings";
import { TIMING_MARK } from "../../lib/timing-contract";
import { appendToDraft, type DraftUpload, useDraftUpload } from "../artifacts/ArtifactUpload";
import { ASK_APPROVAL_WORDS, ASK_FORM_WORDS } from "../ask-body/ask-body-words";
import type { AskAnswered } from "../ask-body/ask-writes";
import {
  approvalDocuments,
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
import { reviewReadKeys } from "../doc/review-reads";
import { isViewer } from "../refs/actor";
import { ReferenceReadsHeld } from "../refs/reference-reads-held";
import { ownWords } from "../threads/quote-reply";
import { answerAskInput, keptAnswerPick, keptAnswerText } from "./answer-ask";
import {
  type AnswerPick,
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
import { REQUEST_CHANGES } from "./ask-approval-answer";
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
import { invalidateAnsweredAskReads, invalidateOwnerReads, ownerListKeys } from "./owner-reads";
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
  /** The options the form opens with picked, by their labels: a host that let the reader pick
   *  one before it drew the form hands them on, so the pick is not lost when the form opens
   *  (the new issue page's row, `issue-page/AskRowCard.tsx`). None by default. */
  initiallySelected?: readonly string[];
  /** Called once the server has recorded the reader's answer from this card. */
  onAnswered?: AskAnswered;
  /** Called each time a change form the card opened closes, saved, cancelled or refused. */
  onChangeClosed?: () => void;
  /** Opens the form for an answer the viewer may change, instead of its completion record. */
  initiallyChanging?: boolean;
  /** Whether the press that opened this card still gives its focus to the initial change. */
  takeInitialChangeFocus?: () => boolean;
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
  /** The id this form's box and the form itself are named by, one per card: two cards of the
   *  same ask, drawn at once by a responsive change, never collide (`ask-body/AskBody.tsx`). */
  readonly answerFieldId: string;
  readonly answerPlaceholder: string;
  /** Every real answer, oldest first, from the thread read. */
  readonly answers: AskAnswerWithTrees[];
  readonly answerText: string;
  /** Sends the answer as the labels named, whatever is selected: the card's approval answers
   *  with the press itself (`ask-body/AskBody.tsx`). */
  readonly answerWith: (labels: readonly string[], text: string) => void;
  /** Puts every choice away, so the box is a note again: the approval's Cancel. */
  readonly clearSelection: () => void;
  readonly askChanged: boolean;
  /** Why Answer (Save answer) refuses the draft as it stands, or null while it would take it:
   *  an approval whose choice demands a reason says so, and the rest is a draft nothing can send.
   *  Read from the form as a refusal found it while the form refuses
   *  (`refusedWhileOut`). */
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
  /** The refusal of every control of the form, as `true` for its `aria-disabled`; undefined
   *  while the form refuses nothing. */
  readonly refusedWhileOut: true | undefined;
  /** Whether the form refuses a press: a write of it is out, or, inside `NoTooltips`, the read of
   *  the thread after its landing is not yet drawn. */
  readonly refusing: boolean;
  readonly selectRealOption: (label: string) => void;
  readonly selected: readonly string[];
  readonly sendAnswer: (text: string, event?: Event) => void;
  readonly sendClarification: () => void;
  readonly setAnswerText: Dispatch<SetStateAction<string>>;
  readonly setQuestionChoice: Dispatch<SetStateAction<boolean>>;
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
  readonly takeFormRefusalFocus: (root: Element | null) => boolean;
  readonly toggleOther: () => void;
  readonly threadQuery: UseQueryResult<AskRead, Error>;
  readonly unsettled: string | undefined;
  readonly unsentAnswer: string;
  /** The files pasted or dropped into the answer box, each uploaded and its text added to the
   *  answer of the ask it was pasted under. */
  readonly upload: DraftUpload<string>;
}

/** The subject an answer to the ask `askId` is of (`WriteSpec.subject`), which the form drawn
 *  for that ask takes a kept one up by. An approval request's Approve is an answer too: one the
 *  reading column kept under its own `approval:<ask id>` before the card answered requests there
 *  is read back under this subject (`writes/write-storage.ts`'s `load`). */
function answerSubject(askId: string): string {
  return `answer:${askId}`;
}

export function useAskAnswerForm({
  ask,
  getAskThread,
  initialThread,
  initialThreadUpdatedAt,
  initiallyChanging = false,
  initiallySelected,
  onAnswered,
  onChangeClosed,
  readThread = true,
  takeInitialChangeFocus,
}: UseAskAnswerFormOptions): AskAnswerForm {
  const queryClient = useQueryClient();
  // Each card owns its answer field label, including briefly overlapping responsive cards.
  const answerFieldId = `${useId()}-answer`;
  const { host: inboxHost, inInbox, onAttach: onFormAttached } = useInboxAskForm();
  // The Inbox holds the answer by ask through the read after its Send.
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
    return () => dropAnswerDraft(landedOn, "");
  }, [landedOn]);
  // A resumed or sibling write can supply the record without granting this form a close landing.
  const justAnsweredByReader = useRef(false);
  const [keptRefusal, setKeptRefusal] = useState<{
    readonly askId: string;
    readonly error: Error;
  } | null>(null);
  const [askChanged, setAskChanged] = useState(false);
  const [changing, setChanging] = useState(false);
  // The host hears each close of a change form (`onChangeClosed`): every way it closes sets
  // `changing` back, so the close is heard here, once, rather than at each of them.
  const wasChanging = useRef(false);
  useEffect(() => {
    if (wasChanging.current && !changing) onChangeClosed?.();
    wasChanging.current = changing;
  }, [changing, onChangeClosed]);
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
  const [draftAnswer, setDraftAnswer] = useAnswerDraft(ask.id);
  const draftQuestionBack = useAnswerQuestionBack(ask.id);
  // The text of a recorded answer the reader is changing. It is this form's own and never the
  // shared draft: an answer the server has recorded is not unsent text, so a change they cancel
  // or walk away from leaves nothing behind for another card to show them as one
  // (`unsentAnswer`) or for the reading column to hold the question by (`pane-selection.ts`,
  // `paneAsk`).
  // Cancelling is what puts the draft that stood before the change back in the box.
  const [changeAnswer, setChangeAnswer] = useState("");
  const answerText = changing ? changeAnswer : draftAnswer;
  const setAnswerText = changing ? setChangeAnswer : setDraftAnswer;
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
  // The picks the host opened the form with, taken once: later renders leave the reader's own
  // picks alone. The pick is the ask's draft, a store other cards read, so it is written after the
  // render and before the paint, as the kept refusal's pick is (below).
  const initialPickTaken = useRef(false);
  useLayoutEffect(() => {
    if (initialPickTaken.current) return;
    initialPickTaken.current = true;
    if (initiallySelected === undefined || initiallySelected.length === 0) return;
    setDraftPick({ held: false, other: false, selected: [...initiallySelected] });
  }, [initiallySelected, setDraftPick]);
  const replacing = useRef<AskAnswer | undefined>(undefined);
  // A refusal of Approve for the form of The Spec belongs to the request, not to this card
  // (`doc/form-refusals.ts`): its document's header and each card of the request read it under one
  // key, and a host that draws the card again while the answer is out reads it back. It holds the
  // press it answers, with this card and the versions, which each press carries (`AnswerPress.at`),
  // so the focus goes back to this card and to no other place of the request. The key is the
  // request's own, which the header of each document the request names reads too.
  const formRefusalKey = requestRefusalKey(ask.id);
  const refusalSurface = useRefusalSurface("card");
  const takeRefusalFocus = useCallback(
    (root: Element | null) => takeFormRefusalFocus(formRefusalKey, refusalSurface, root),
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
  // The question as the labels of this form's two writes read it: its plain-text projection,
  // the words the card draws (`useQuestionLabel`). A label is its press's ask's, so each press
  // carries the line as it reads at the press, while the form is drawn for that ask: a Retry
  // made once a host has drawn the form for the next one names the question it answers.
  const question = useQuestionLabel(ask);
  // A refusal of an answer, whichever press it answers: the card's own (`onError`), or a kept
  // Retry's refusal this card is chosen to receive (`onKeptError`, `KeptRetryHold`).
  // Dispatch refuses either for the same reasons, and
  // the card answers the same way. `targetAsk` is the ask the answer was to, `at` the press a
  // refusal of the form gives its focus back to, `isCurrent` whether the form is drawn for that
  // ask now, and `fromKept` whether no press of this form made it, so the card keeps the refusal
  // to say (`keptRefusal`): it is no error of the form's own write. It answers whether the
  // refusal is kept for the request, which outlives the card (`setFormRefusal`), so an Inbox
  // holds nothing of a kept answer's refusal of the form a second time (`onKeptError`).
  const handleAnswerRefusal = (
    error: Error,
    targetAsk: Ask,
    at: FormRefusalPress,
    isCurrent: boolean,
    fromKept: boolean
  ): boolean => {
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
          held: current.held || ownWords(answerText).trim() !== "",
        }));
      }
      void queryClient.invalidateQueries({ queryKey: ["ask-thread", targetAsk.id] });
      // A document of an approval request has a version the reader was not shown: read each
      // one again, so the card offers the request at the versions it names now.
      for (const { artifact_id: id } of approvalDocuments(targetAsk.approval)) {
        void queryClient.invalidateQueries({ queryKey: ["artifact", id] });
      }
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
    // What the write does once it lands, which Pending changes says it may have done: an
    // approval request's answer is recorded, as the request's own Approve said it.
    made:
      ask.kind === "approval"
        ? ASK_APPROVAL_WORDS.stopped.done
        : ASK_FORM_WORDS.stopped.answer_done,
    // This card, when chosen under `KeptRetryHold`, receives a kept Retry's refusal for the ask and
    // versions it draws now, and handles it as a refusal of its own press. The Retry's captured
    // press survives a remount; the refusal starts no new focus watch.
    onKeptError: (error, write) =>
      handleAnswerRefusal(error, ask, keptPressOf(write.id), true, true),
    onKeptSuccess: (updatedAsk, write, body) => {
      const at = keptPressOf(write.id);
      justAnsweredByReader.current = at.byReader;
      settlePress(at);
      setKeptRefusal(null);
      setFormRefusal(requestRefusalKey(ask.id), undefined);
      replacing.current = undefined;
      setChanging(false);
      setJustAnswered(updatedAsk);
      // The words the kept answer carried - Dispatch's record of them, else the request it was
      // kept as - and the pick beside them leave the draft only while the box still holds them:
      // words the reader typed there while its Retry was out are theirs, and stay.
      const sentText = updatedAsk === null ? keptAnswerText(body) : (updatedAsk.answer?.text ?? "");
      if (sentText !== undefined) dropAnswerDraft(ask.id, sentText);
      void queryClient.invalidateQueries({ queryKey: ["ask-thread", ask.id] });
      void queryClient.invalidateQueries({ queryKey: ["me", "answers"] });
      onAnswered?.(ask.id);
      // A kept approval that lands has reviewed every document its request names, as a press's
      // own landing has: their reads go stale with the owner's (`invalidateAnsweredAskReads`).
      invalidateAnsweredAskReads(queryClient, ask);
    },
    request: (press: AnswerPress) => answerAskRequest(press.ask.id, press.input),
    scope: ask.kind === "approval" ? "request-approval" : undefined,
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
    refreshesUnanswered: (press) => press.inboxSend,
    onPress: (press) => {
      if (!press.inboxSend) return;
      if (!changesAnswer(press)) inboxHost?.onAskSendStart(press);
    },
    onError: (error, press) => {
      if (press.inboxSend) inboxHost?.onAskSendRefused(press);
      handleAnswerRefusal(error, press.ask, press.at, drawnFor(press), false);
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
        invalidateAnsweredAskReads(queryClient, press.ask);
        return;
      }
      const keys = ownerListKeys(press.ask);
      for (const { artifact_id: id } of approvalDocuments(press.ask.approval)) {
        const document = queryClient.getQueryData<Artifact>(["artifact", id]);
        keys.push(
          ...(document === undefined
            ? [
                ["artifact", id],
                ["artifact-reviews", id],
              ]
            : reviewReadKeys(document))
        );
      }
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
      return readBack;
    },
  });
  // A question back carries its ask as an answer does, for the same reason, and inside an Inbox
  // the Inbox holds it by ask as it holds the answer, so its refusal outlives this card. It
  // leaves the ask's row in the Inbox's read: the turn it hands the asker is read afresh. It is
  // the ask's (`clarification:<ask id>`), so a card drawn for the ask after a reload takes up one
  // the reload ended without Dispatch's verdict (`kept`), with Retry under its own key.
  const clarification = useOutstandingAnswerWrite(AskClarificationWritesContext, ask.id, {
    drawnFor: clarificationSubject(ask.id),
    // The same line of the Writes indicator: `write-label` again (see above). An approval's
    // note box sends this write as its quiet "Reply", so the line says what the reader pressed.
    label: (press: ClarificationPress) =>
      `${press.ask.kind === "approval" ? "Reply" : "Question back"} on “${press.questionWords}”`,
    made: ASK_FORM_WORDS.stopped.clarification_done,
    // A kept question back that lands from its Retry here does what a press's own landing does,
    // but the box lets its words go only while it still holds them: words the reader typed there
    // while its Retry was out are theirs, and stay.
    onKeptSuccess: (comment, _write, body) => {
      const sentText = comment?.body ?? keptClarificationText(body);
      if (sentText !== undefined) {
        clearAnswerQuestionBack(ask.id, sentText);
        clearAnswerDraft(ask.id, sentText);
      }
      setQuestionChoice(false);
      void queryClient.invalidateQueries({ queryKey: ["ask-thread", ask.id] });
      invalidateOwnerReads(queryClient, ask);
    },
    removesRow: () => false,
    onSettled: () => {
      submitGuard.release();
    },
    onSuccess: (_comment, press) => {
      setAnswerTextOf(press.ask.id, "");
      if (drawnFor(press)) {
        setQuestionChoice(false);
        setBackLanded(true);
      }
      void queryClient.invalidateQueries({ queryKey: ["ask-thread", press.ask.id] });
      // A clarification hands the turn to the asker: every surface that renders this ask from
      // its owner's list (a decision block reads `["asks", key]`) must see the new `waiting_on`,
      // not just the Inbox.
      invalidateOwnerReads(queryClient, press.ask);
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
      setPick((current) => ({ ...current, held: false, selected: [REQUEST_CHANGES] }));
    }
  }, [formRefusal, setPick]);
  // The pick keeps only the options the question as drawn offers, as a change of a recorded answer
  // does (`startChanging`), and at most one on an ask that takes one: whenever those options
  // change, not only after a refused edit, since a draft picked before an edit the reader never
  // sent comes back to a card drawn for the edited question. Where the trim leaves nothing and the
  // box holds the reader's words, the action holds, as after a refused edit (`held`).
  const offeredOptions = displayedAsk.options;
  const takesSeveral = displayedAsk.multiple;
  const boxHoldsWords = ownWords(answerText).trim() !== "";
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
    setChangeAnswer(current.text ?? "");
    setQuestionChoice(false);
    setChanging(true);
  };
  // Cancelling leaves the recorded answer where it was recorded: `answerText` falls back to the
  // draft that stood before the change, which is empty on a card the reader only read.
  const cancelChanging = () => {
    replacing.current = undefined;
    mutation.reset();
    setChanging(false);
    setCancelled(true);
  };
  // No dependency list on purpose: it runs after every render until the viewer and the recorded
  // answer have both resolved, then once (the ref is the guard), so `mode="change"` opens the form
  // as soon as the card knows the viewer may change the answer.
  useEffect(() => {
    if (!initiallyChanging || initialChangeConsumed.current) return;
    if (viewer === undefined || recordedAsk === null) return;
    initialChangeConsumed.current = true;
    if (canChangeAnswer) startChanging(takeInitialChangeFocus);
  });
  const hasOptions = (displayedAsk.options ?? []).length > 0;
  const isApproval = displayedAsk.kind === "approval";
  // Answer is held as the Inbox holds its answer (`useInboxSendHold`), and says "Answering…" only
  // while the write itself is out; outside an Inbox, while the form's own write is out.
  const answerPending = inboxHold?.pending ?? mutation.isPending;
  const answerWriting = inboxHold?.writing ?? mutation.isPending;
  // The hold keeps the hand-off of the press live as long, so a form that leaves with its row
  // hands the focus on as the press's doing (`causedByReader`).
  useHeldThroughAnswer(inInbox && mutation.variables?.ask.id === ask.id && answerPending);
  const answerOut = answerWriting || mutation.keptPending;
  const questionBackOut = clarification.isPending || clarification.keptPending;
  // Holds the form while its own press or any kept answer/question back of this ask is out, so a
  // press then never sends the same words a second time under a new key.
  const isSubmitting = answerPending || mutation.keptPending || questionBackOut;
  // What the reader wrote in the box, which every check of it reads: their own lines, without a
  // quote's (`> ` lines, Quote reply's), which are the asker's words. A box holding a quote alone
  // holds no answer, no reason and no question back; what is sent is the whole box, quote and all.
  const trimmedAnswer = ownWords(answerText).trim();
  // The server rejects Request changes without text; the form says so instead of leaving the
  // submit button silently dead.
  const requiresReason = (label: string): boolean => isApproval && label === REQUEST_CHANGES;
  const reasonRequired = selected.some(requiresReason);
  // The four submit rules: an approval needs a choice (and a reason when the choice demands
  // one); free text needs text; "Other" needs text; options need a choice. With no option picked
  // on an ask that offers options, the box holds a question back, which the card's action sends
  // instead (`useAskCardMenu`'s `asksBack`).
  function canSubmitAnswer(): boolean {
    if (isApproval) {
      return selected.length > 0 && (!reasonRequired || trimmedAnswer !== "");
    }
    if (!hasOptions) {
      return trimmedAnswer !== "";
    }
    if (otherSelected) {
      return trimmedAnswer !== "";
    }
    return selected.length > 0;
  }
  const canAnswer = canSubmitAnswer();
  const submitHint =
    reasonRequired && trimmedAnswer === "" ? ASK_FORM_WORDS.reason_hint : undefined;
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
  const holdsFailedQuestionBack =
    draftQuestionBack !== "" &&
    failedQuestionBack !== undefined &&
    failedQuestionBack.trim() !== "" &&
    answerText.trim() === failedQuestionBack.trim();
  const holdsDraftQuestionBack =
    draftQuestionBack !== undefined &&
    draftQuestionBack !== "" &&
    answerText.trim() === draftQuestionBack.trim();
  /** Why Answer refuses the draft as it stands, or null while it would take it. An approval
   *  whose choice demands a reason keeps its own words; the rest is a draft nothing can send. */
  const answerRefusal = holdsFailedQuestionBack
    ? ASK_FORM_WORDS.refused.question_back
    : holdsDraftQuestionBack
      ? ASK_FORM_WORDS.refused.question_back_no_retry
      : (submitHint ?? (canAnswer ? null : ASK_FORM_WORDS.refused.answer));
  /** Why Ask back refuses it: it posts what the box holds, and the box is empty. */
  const clarificationRefusal = emptyDraftRefusal(answerText);
  const answerPlaceholder = reasonRequired
    ? ASK_FORM_WORDS.placeholder.why
    : // An approval is answered by Approve or by a request for changes, never in words alone, so
      // its box takes a note before a choice is made as well as after Approve is picked.
      isApproval
      ? ASK_FORM_WORDS.placeholder.note
      : selected.length > 0
        ? ASK_FORM_WORDS.placeholder.add_note
        : ASK_FORM_WORDS.placeholder.own_words;
  /** Sends the labels named by the press, independently of the form's current selection. */
  const answerWith = (labels: readonly string[], text: string, event?: Event) => {
    if (isSubmitting) return;
    submitGuard.guard(() => {
      // Each press is answered on its own: the refusal of the last one goes with it.
      setKeptRefusal(null);
      setFormRefusal(formRefusalKey, undefined);
      mutation.mutate({
        ask,
        at: pressOn(
          refusalSurface,
          formRefusalVersionsOf(displayedAsk),
          formPlaceAtPress(document.getElementById(`${answerFieldId}-form`))
        ),
        inboxSend: inInbox,
        input: answerAskInput(displayedAsk, [...labels], text, replacing.current),
        questionWords: question.line(),
        timing: beginNamedPress(TIMING_MARK.askAnswer, event, displayedAsk.issue_key),
      });
    });
  };
  const sendAnswer = (text: string, event?: Event) => {
    if (answerRefusal !== null) return;
    answerWith(isApproval || hasOptions ? selected : [], text, event);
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

  /** Puts every choice away: the card's approval takes back a Request changes it picked
   *  (Cancel), so the box is a note again. */
  const clearSelection = () => {
    setQuestionChoice(false);
    setSelected([]);
    setOtherSelected(false);
  };

  const toggleOther = () => {
    setQuestionChoice(false);
    if (displayedAsk.multiple) {
      // The pick and the words are one draft, so the two writes go one after the other, never
      // one inside the other's updater.
      const other = !otherSelected;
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
    if (!isApproval && !hasOptions && isQuestionShapedAnswer(trimmedAnswer)) {
      choiceFocus.grant();
      setQuestionChoice(true);
      return;
    }
    sendAnswer(answerText, press);
  };
  const sendClarification = () => {
    if (clarificationRefusal !== null) return;
    const text = answerText.trim();
    submitGuard.guard(() => {
      markAnswerQuestionBack(ask.id, answerText);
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
  const unsentAnswer = completed !== null && justAnswered === null ? answerText : "";
  const reasonFieldShownBefore = useRef(false);
  // A file's text joins the answer of the ask it was pasted or dropped under, which its press
  // carries (`useDraftUpload`, `setAnswerTextOf`); only text added to the field on screen puts its
  // question choice away.
  const upload = useDraftUpload((text: string, askId: string) => {
    setAnswerTextOf(askId, (current) => appendToDraft(current, text));
    if (askId === ask.id) setQuestionChoice(false);
  });
  const tooltips = useTooltips();
  // The form refuses itself from the press of an answer or a clarification until that write is
  // done with: while it is out, and inside `NoTooltips`, once it lands, until a read of the ask's
  // thread newer than the landing is drawn as well (`awaitingRead`). Until then the form on that
  // page is stale: after an answer that landed with no body to show, its options are still
  // picked, and Answer would send a second answer. A landing that starts no read of the thread
  // ends the refusal as it lands (a first answer that comes back with its body, whose record
  // replaces the form at once), and so does a read that fails, so the form never stays refused.
  // Outside `NoTooltips` the refusal ends as the write is done with. Each control it refuses - the
  // answer box, Answer (Save answer), Ask back, Ask back instead, Answer with it anyway, the
  // Cancel of a change, and the options with Other - is `aria-disabled` in place of `disabled` on
  // every page: the box is `readOnly`, and the options are refused by their group. `disabled`
  // drops the focus to the body in a browser; this way the control the reader pressed keeps it.
  // A press of any of them does nothing then, and neither does Ctrl+Enter, a paste or a drop in
  // the box, or the form's submit. Each is drawn from the form as it stood when the refusal began
  // (`held`): the landing empties the box and closes the choice a question-shaped answer offers,
  // and the control that would leave the page or say a new refusal with that - Ask back, its text
  // gone, or Ask back instead - stays on the page, refused as it was pressed. So the ask body's
  // hand-off of the focus moves none while the form refuses, and nothing holding the focus
  // leaves. The one move of the focus comes as the refusal ends: the form's hand-off, or Ask back
  // instead's, as it leaves the page; a focus the reader moved out of the form meanwhile stays
  // where they put it. An upload still out still disables a send, and a refusal of the draft
  // (`answerRefusal`, `clarificationRefusal`) refuses it with its reason.
  const waitsForRead = !tooltips;
  // The newest write of the form that has landed, by when it was sent: 0 while none has.
  const landedWrite = Math.max(
    !inInbox && mutation.isSuccess ? mutation.submittedAt : 0,
    clarification.isSuccess ? clarification.submittedAt : 0
  );
  // The landing is recorded while rendering, React's pattern for state derived from a change: an
  // effect would let one render between the landing and the record reach the screen, and a press
  // then would be taken. `readAfter` is when the thread read on the page at the landing was made;
  // the form waits for a newer one while the thread is being read. Outside `NoTooltips` nothing
  // waits, so nothing is recorded and the form renders as on `main`.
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
  // The one flag every refusal of the form reads.
  const refusing = isSubmitting || awaitingRead;
  const refusedWhileOut = refusing || undefined;
  // What a refused control is drawn from, recorded while rendering as the landing is, in the
  // first render that refuses: the press, before the landing empties the box.
  const formNow = { answerRefusal, choice: questionChoice, clarificationRefusal };
  const [heldForm, setHeldForm] = useState<typeof formNow | null>(null);
  const held = refusedWhileOut ? (heldForm ?? formNow) : null;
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
  // request was not refused. Every other failure is the press's, with its Retry - and only
  // where the press is this surface's own kind, which is what its variables say: a press of
  // another scope in the same store is another surface's to report (#6908's narrowing,
  // `outstanding-answers.ts`).
  const pressFailure =
    mutation.error === null || mutation.variables === undefined || isSpecFormRefusal(mutation.error)
      ? null
      : answerFailure({ approval: isApproval, error: mutation.error, method: mutation.method });
  const keptFailure =
    keptRefusal !== null && keptRefusal.askId === ask.id
      ? answerFailure({ approval: isApproval, error: keptRefusal.error, method: undefined })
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
              pressOn(
                refusalSurface,
                formRefusalVersionsOf(displayedAsk),
                formPlaceAtPress(document.getElementById(`${answerFieldId}-form`)),
                { id: keptAnswer.id, queryClient }
              );
              keptAnswer.retry();
            },
          },
        };

  return {
    answerFailure:
      pressFailure ??
      (formRefusal === undefined
        ? null
        : answerFailure({ approval: isApproval, error: formRefusal, method: undefined })) ??
      (keptFailure === null ? null : { ...keptFailure, retryable: false }),
    answerFieldId,
    answerOut,
    answerPlaceholder,
    answerRefusal: shown.answerRefusal,
    answers,
    answerText,
    answerWith,
    askChanged,
    askedBack,
    canChangeAnswer,
    cancelChanging,
    changing,
    choiceShown: shown.choice,
    clarification,
    clarificationRefusal: shown.clarificationRefusal,
    clearSelection,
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
    refusedWhileOut,
    refusing,
    selectRealOption,
    selected,
    sendAnswer,
    sendClarification,
    setAnswerText,
    setQuestionChoice,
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
  };
}
