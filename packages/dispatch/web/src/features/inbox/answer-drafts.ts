import { type Dispatch, type SetStateAction, useCallback, useMemo } from "react";

import { onDiscardByReader } from "../writes/discard-write";
import { type DraftKind, draftStore } from "../writes/draft-store";
import { watchWriteStores } from "../writes/write-store";
import { clarificationOf } from "./clarification-write";

export interface AnswerPick {
  readonly held: boolean;
  readonly other: boolean;
  readonly selected: readonly string[];
}

interface AnswerDraft extends AnswerPick {
  readonly text: string;
  readonly questionBack: string | undefined;
}

export const NO_PICK: AnswerPick = { held: false, other: false, selected: [] };

const EMPTY_ANSWER_DRAFT: AnswerDraft = { ...NO_PICK, questionBack: undefined, text: "" };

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
  const questionBack =
    text.trim() === (current.questionBack ?? current.text).trim() ? current.questionBack : "";
  return {
    ...current,
    held: current.held && text.trim() === current.text.trim(),
    questionBack,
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

export function useAnswerQuestionBack(askId: string): string | undefined {
  return store.useSelected(askId, (draft) => draft.questionBack);
}

export function markAnswerQuestionBack(askId: string, words: string): void {
  store.set(askId, (current) =>
    current.text === words ? { ...current, questionBack: words } : current
  );
}

export function clearAnswerQuestionBack(askId: string, sent: string, login?: string): void {
  const clear = (current: AnswerDraft): AnswerDraft =>
    current.questionBack?.trim() === sent.trim() ? { ...current, questionBack: "" } : current;
  if (login === undefined) store.set(askId, clear);
  else store.updateKept(login, askId, clear);
}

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

export function dropAnswerDraft(askId: string, sent?: string): boolean {
  if (sent !== undefined && store.read(askId).text.trim() !== sent.trim()) return false;
  store.set(askId, EMPTY_ANSWER_DRAFT);
  return true;
}

export const answerDraftsSignedIn = store.signedIn;

export const answerDraftsSignedOut = store.signedOut;

export const reloadAnswerDrafts = store.reload;

export const resetAnswerDrafts = store.reset;

watchWriteStores((writes) => {
  writes.onOutcome((outcome) => {
    if (outcome.kind !== "landed") return;
    const sent = clarificationOf(outcome.write, outcome.request?.body);
    if (sent === undefined) return;
    clearAnswerQuestionBack(sent.askId, sent.words, outcome.write.login);
    clearAnswerDraft(sent.askId, sent.words, outcome.write.login);
  });
});

onDiscardByReader((row, request) => {
  const sent = clarificationOf(row, request?.body);
  if (sent !== undefined) clearAnswerQuestionBack(sent.askId, sent.words, row.login);
});
