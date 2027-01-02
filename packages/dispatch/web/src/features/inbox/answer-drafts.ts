import { type Dispatch, type SetStateAction, useCallback, useMemo } from "react";

import { type DraftKind, draftStore } from "../writes/draft-store";

export interface AnswerPick {
  readonly held: boolean;
  readonly other: boolean;
  readonly selected: readonly string[];
}

interface AnswerDraft extends AnswerPick {
  readonly text: string;
  readonly reply: string | undefined;
  readonly restored?: string | undefined;
}

export const NO_PICK: AnswerPick = { held: false, other: false, selected: [] };

const EMPTY_ANSWER_DRAFT: AnswerDraft = { ...NO_PICK, reply: undefined, text: "" };

export interface AnswerWords {
  readonly read: () => string;
  readonly set: Dispatch<SetStateAction<string>>;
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

const ANSWER_DRAFTS: DraftKind<AnswerDraft> = {
  empty: EMPTY_ANSWER_DRAFT,
  fields: (draft) => {
    const pick = {
      held: draft.held,
      other: draft.other,
      selected: draft.selected,
      ...(draft.restored === undefined ? {} : { restored: draft.restored }),
    };
    return draft.reply === undefined ? pick : { ...pick, reply: draft.reply };
  },
  isEmpty: (draft) => draft.text === "" && !draft.other && draft.selected.length === 0,
  kept: (draft) => draft.text,
  parse: (text, entry) => ({
    held:
      entry.held === true ||
      (text !== "" && entry.other === undefined && entry.selected === undefined),
    other: entry.other === true,
    reply:
      typeof entry.reply === "string"
        ? entry.reply
        : typeof entry.questionBack === "string"
          ? entry.questionBack
          : undefined,
    restored: typeof entry.restored === "string" ? entry.restored : undefined,
    selected: Array.isArray(entry.selected)
      ? entry.selected.filter((label): label is string => typeof label === "string")
      : [],
    text,
  }),
  same: (left, right) =>
    left.text === right.text &&
    left.reply === right.reply &&
    left.restored === right.restored &&
    samePick(left, right),
};

const store = draftStore("answer", ANSWER_DRAFTS);

function nextOf<T>(next: SetStateAction<T>, current: T): T {
  return typeof next === "function" ? (next as (value: T) => T)(current) : next;
}

export function answerDraft(askId: string): string {
  return store.read(askId).text;
}

function withText(current: AnswerDraft, next: SetStateAction<string>): AnswerDraft {
  const text = nextOf(next, current.text);
  if (text === current.text) return current;
  const reply = text.trim() === (current.reply ?? current.text).trim() ? current.reply : "";
  return {
    ...current,
    held: current.held && text.trim() === current.text.trim(),
    reply,
    restored: text.trim() === current.restored?.trim() ? current.restored : undefined,
    text,
  };
}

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

export function setAnswerDraft(askId: string, next: SetStateAction<string>): void {
  store.set(askId, (current) => withText(current, next));
}

export function setAnswerPick(askId: string, next: SetStateAction<AnswerPick>): void {
  store.set(askId, (current) => {
    const pick = nextOf<AnswerPick>(next, current);
    return { ...current, held: pick.held, other: pick.other, selected: pick.selected };
  });
}

export function useAnswerReply(askId: string): string | undefined {
  return store.useSelected(askId, (draft) => draft.reply);
}

/** The words a take-back put back in the box, while the box still holds only them. */
export function useTakenBackWords(askId: string): string | undefined {
  return store.useSelected(askId, (draft) => draft.restored);
}

/** Notes that the box holds an answer's words because that answer was taken back. */
export function markTakenBackWords(askId: string, words: string): void {
  store.set(askId, (current) =>
    current.text.trim() === words.trim() && words.trim() !== ""
      ? { ...current, restored: words }
      : current
  );
}

/** The box's words with other words set under them, or the other words alone in an empty box. */
export function withStrandedReply(note: string, reply: string): string {
  return note.trim() === "" ? reply : `${note}\n\n${reply}`;
}

/** Opens an ask again for the person who took back its answer: no option picked, the answer's words back in the box. */
export function putBackTakenWords(askId: string, words: string | null): void {
  setAnswerPick(askId, NO_PICK);
  const text = words ?? "";
  if (text.trim() === "") return;
  setAnswerDraft(askId, (note) =>
    note.trim() === text.trim() ? note : withStrandedReply(note, text)
  );
  markTakenBackWords(askId, text);
}

export function markAnswerReply(askId: string, words: string): void {
  store.set(askId, (current) => (current.text === words ? { ...current, reply: words } : current));
}

export function clearAnswerReply(askId: string, sent: string, login?: string): void {
  const clear = (current: AnswerDraft): AnswerDraft =>
    current.reply?.trim() === sent.trim() ? { ...current, reply: "" } : current;
  if (login === undefined) store.set(askId, clear);
  else store.updateKept(login, askId, clear);
}

export function clearAnswerDraft(askId: string, sent: string, login?: string): boolean {
  let cleared = false;
  const clear = (current: AnswerDraft): AnswerDraft => {
    if (current.text.trim() !== sent.trim()) return current;
    cleared = true;
    return { ...current, held: false, restored: undefined, text: "" };
  };
  if (login === undefined) store.set(askId, clear);
  else store.updateKept(login, askId, clear);
  return cleared;
}

export function dropAnswerDraft(askId: string, sent?: string): boolean {
  if (sent !== undefined && store.read(askId).text.trim() !== sent.trim()) return false;
  store.set(askId, EMPTY_ANSWER_DRAFT);
  return true;
}

export const answerDraftsSignedIn = store.signedIn;

export const answerDraftsSignedOut = store.signedOut;

export const reloadAnswerDrafts = store.reload;

export const resetAnswerDrafts = store.reset;
