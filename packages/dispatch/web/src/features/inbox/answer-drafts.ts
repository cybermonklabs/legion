import { type Dispatch, type SetStateAction, useCallback, useMemo } from "react";

import { type DraftKind, draftStore } from "./draft-store";

/** What the reader picked on an ask and has not sent: its options, and whether Other is picked.
 *  Other carries the reader's own words, which are the draft's text. `held` marks words whose
 *  pick the card cannot know - an edit of the question dropped the option they went with, or a
 *  build that kept no pick kept the draft - so the card's action holds, refused, until the reader
 *  picks or edits again, and never sends those words in one press. */
export interface AnswerPick {
  readonly held: boolean;
  readonly other: boolean;
  readonly selected: readonly string[];
}

/** An ask's unsent answer: the words in its box, the pick beside them, and the words last sent as
 *  a question back, which remain a question until they land or the reader edits them. */
interface AnswerDraft extends AnswerPick {
  readonly text: string;
  readonly questionBack: string | undefined;
}

/** No pick: no option, not Other, and nothing held. */
export const NO_PICK: AnswerPick = { held: false, other: false, selected: [] };

const EMPTY_ANSWER_DRAFT: AnswerDraft = { ...NO_PICK, questionBack: undefined, text: "" };

/**
 * The words in one answer box, as its form holds them: read at a press, written by the box and
 * by the form's own writes, and drawn by the box alone (`useAnswerWords` in `useAskAnswerForm.ts`),
 * so a keystroke draws the box and its sends, never the card around them. The form draws only
 * facts of the words, which change far less often: whether the box holds any, or still holds a
 * question back (`useWordsFact`).
 */
export interface AnswerWords {
  readonly read: () => string;
  readonly set: Dispatch<SetStateAction<string>>;
  /** Calls `listener` whenever the words change, until the function it answers is called. */
  readonly subscribe: (listener: () => void) => () => void;
}

function samePick(left: AnswerPick, right: AnswerPick): boolean {
  return (
    left.held === right.held &&
    left.other === right.other &&
    left.selected.length === right.selected.length &&
    left.selected.every((label, at) => label === right.selected[at])
  );
}

/**
 * Answer drafts, to their store (`draftStore`): the tab keeps an answer's words as its entry's
 * text, as a store of text keeps them, and its pick as the entry's `held`, `other` and `selected`
 * fields beside them. A build whose answer store keeps text alone reads the words of an entry this
 * one kept and leaves the fields. An entry that build kept carries words and no pick fields, so
 * what the reader picked is not known: it reads as held. A draft with neither words nor a pick is
 * empty.
 */
const ANSWER_DRAFTS: DraftKind<AnswerDraft> = {
  empty: EMPTY_ANSWER_DRAFT,
  fields: (draft) => {
    const pick = { held: draft.held, other: draft.other, selected: draft.selected };
    return draft.questionBack === undefined ? pick : { ...pick, questionBack: draft.questionBack };
  },
  isEmpty: (draft) => draft.text === "" && !draft.other && draft.selected.length === 0,
  kept: (draft) => draft.text,
  parse: (text, entry) => ({
    held:
      entry.held === true ||
      (text !== "" && entry.other === undefined && entry.selected === undefined),
    other: entry.other === true,
    questionBack: typeof entry.questionBack === "string" ? entry.questionBack : undefined,
    selected: Array.isArray(entry.selected)
      ? entry.selected.filter((label): label is string => typeof label === "string")
      : [],
    text,
  }),
  same: (left, right) =>
    left.text === right.text && left.questionBack === right.questionBack && samePick(left, right),
};

/**
 * Unsent ask-answer drafts, by ask id, for the reason the reply drafts beside them live in one
 * (`reply-drafts.ts`): a draft belongs to the ask, not to the form showing it, so every card for
 * one ask reads and writes the same draft and a card that remounts picks it back up. The tab
 * keeps each for a reload of the page too, under `answer` (`draft-store.ts`).
 *
 * It outlives the ask's Inbox row, which is what the Inbox reads it for. A question the server
 * withdraws, resolves or answers elsewhere leaves the list at once, except where the reader had
 * typed an answer to it: the reading column then keeps that question - its closed state, with
 * their text under it - until they select another row (`pane-selection.ts`, `paneAsk`;
 * `AskCard.tsx`, `unsentAnswer`). An answer the server records drops the draft, since it is no
 * longer unsent.
 *
 * The draft is the text, a mention the reader picked in it included (a mention is a reference
 * written in the text, `features/conversation/MentionField.tsx`), and the pick beside it: a card
 * drawn again for the ask - another row and back, a reload, a second surface - draws both, so
 * its action answers with them and never sends the words as a question back.
 */
const store = draftStore("answer", ANSWER_DRAFTS);

function nextOf<T>(next: SetStateAction<T>, current: T): T {
  return typeof next === "function" ? (next as (value: T) => T)(current) : next;
}

/** What the reader has typed into the ask's answer box and not sent, read without subscribing to
 *  it: the Inbox asks at the commit that drops the row, not at every keystroke in the column. */
export function answerDraft(askId: string): string {
  return store.read(askId).text;
}

/** A real change of the words lets a held pick go; a question back and a held pick stay held while
 *  the words differ only in whitespace at their ends, which no landing of this store reads either
 *  (`clearAnswerDraft`). */
function withText(current: AnswerDraft, next: SetStateAction<string>): AnswerDraft {
  const text = nextOf(next, current.text);
  if (text === current.text) return current;
  // A legacy draft has no marker, but an outstanding write can still hold its words. Preserve
  // that state on whitespace-only edits too; a real edit releases either kind of hold.
  const questionBack =
    text.trim() === (current.questionBack ?? current.text).trim() ? current.questionBack : "";
  return {
    ...current,
    held: current.held && text.trim() === current.text.trim(),
    questionBack,
    text,
  };
}

/** The ask's draft words (`AnswerWords`), one source for each ask id. Taking them subscribes the
 *  caller to nothing: a component that draws them or a fact of them subscribes itself. */
export function useAnswerDraft(askId: string): AnswerWords {
  return useMemo(
    () => ({
      read: () => store.read(askId).text,
      set: (next: SetStateAction<string>) => setAnswerDraft(askId, next),
      subscribe: (listener: () => void) => store.subscribe(askId, listener),
    }),
    [askId]
  );
}

/** The ask's draft pick and its setter, beside its text (`useAnswerDraft`). The component draws
 *  again when the pick changes, not when the words beside it do: the pick is read as one value,
 *  its parts written out, and taken back apart only when that value changes. */
export function useAnswerPick(askId: string): [AnswerPick, Dispatch<SetStateAction<AnswerPick>>] {
  const written = store.useSelected(askId, (draft) =>
    JSON.stringify([draft.held, draft.other, draft.selected])
  );
  const pick = useMemo<AnswerPick>(() => {
    const [held, other, selected] = JSON.parse(written) as [boolean, boolean, string[]];
    return { held, other, selected };
  }, [written]);
  const write = useCallback(
    (next: SetStateAction<AnswerPick>) => setAnswerPick(askId, next),
    [askId]
  );
  return [pick, write];
}

/** Writes an ask's draft text by the ask's id, from outside every field for it: what a press of
 *  that ask's form addresses once a host draws the form for another ask (`useAskAnswerForm`). */
export function setAnswerDraft(askId: string, next: SetStateAction<string>): void {
  store.set(askId, (current) => withText(current, next));
}

/** Writes an ask's draft pick by the ask's id, from outside every field for it. */
export function setAnswerPick(askId: string, next: SetStateAction<AnswerPick>): void {
  store.set(askId, (current) => {
    const pick = nextOf<AnswerPick>(next, current);
    return { ...current, held: pick.held, other: pick.other, selected: pick.selected };
  });
}

/** The words sent as a question back, or undefined for a draft that predates the field. */
export function useAnswerQuestionBack(askId: string): string | undefined {
  return store.useSelected(askId, (draft) => draft.questionBack);
}

/** Records the question back at its press, but only if the draft still holds those words. */
export function markAnswerQuestionBack(askId: string, words: string): void {
  store.set(askId, (current) =>
    current.text === words ? { ...current, questionBack: words } : current
  );
}

/** Releases only the question back this landing or discard refers to, never a newer one. A
 *  sign-in page can name the owner before that person's draft has been taken up. */
export function clearAnswerQuestionBack(askId: string, sent: string, login?: string): void {
  const clear = (current: AnswerDraft): AnswerDraft =>
    current.questionBack?.trim() === sent.trim() ? { ...current, questionBack: "" } : current;
  if (login === undefined) store.set(askId, clear);
  else store.updateKept(login, askId, clear);
}

/** Lets an ask's words go once a write of them lands, only while its text is still the text sent:
 *  words the reader typed into the box since stay theirs (`clearReplyDraft`). The pick stays: a
 *  question back leaves the reader's answer half-made, and the card goes on offering it. A
 *  landing after a lapse can name the owner before their draft has been taken up. Says whether
 *  it let the words go. */
export function clearAnswerDraft(askId: string, sent: string, login?: string): boolean {
  let cleared = false;
  const clear = (current: AnswerDraft): AnswerDraft => {
    if (current.text.trim() !== sent.trim()) return current;
    cleared = true;
    return { ...current, held: false, text: "" };
  };
  if (login === undefined) store.set(askId, clear);
  else store.updateKept(login, askId, clear);
  return cleared;
}

/** Drops an ask's draft whole, its words and its pick: what an answer of the ask leaves behind.
 *  Given `sent`, only while the box still holds those words: words the reader typed there since
 *  are theirs, and stay with their pick. The form's unmount passes the box as `onSuccess` left
 *  it, `""`, so it drops only a box empty after trimming. Says whether it dropped the draft. */
export function dropAnswerDraft(askId: string, sent?: string): boolean {
  if (sent !== undefined && store.read(askId).text.trim() !== sent.trim()) return false;
  store.set(askId, EMPTY_ANSWER_DRAFT);
  return true;
}

/** Who is signed in now: another person's sign-in forgets every answer draft, since each is the
 *  person's who typed it (`DraftStore.signedIn`). */
export const answerDraftsSignedIn = store.signedIn;

/** The person whose sign-out landed: every answer draft of theirs is forgotten, in the page and
 *  in the tab, and none is taken until someone signs in (`DraftStore.signedOut`). */
export const answerDraftsSignedOut = store.signedOut;

/** What a reload of the page does to the answer drafts, for the draft matrix: the page forgets
 *  them, and the tab keeps them for the next sign-in (`DraftStore.reload`). */
export const reloadAnswerDrafts = store.reload;

/** Forgets every answer draft, for the unit-test preload. */
export const resetAnswerDrafts = store.reset;
