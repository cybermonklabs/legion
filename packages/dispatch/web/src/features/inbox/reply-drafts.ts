import { type Dispatch, type SetStateAction, useCallback } from "react";

import { type DraftKind, draftStore } from "../writes/draft-store";

export interface ReplyDraft {
  readonly text: string;
  readonly writtenSettled: boolean;
}

const EMPTY_REPLY_DRAFT: ReplyDraft = { text: "", writtenSettled: false };

export const REPLY_DRAFTS: DraftKind<ReplyDraft> = {
  empty: EMPTY_REPLY_DRAFT,
  fields: (draft) => ({ writtenSettled: draft.writtenSettled }),
  isEmpty: (draft) => draft.text === "",
  kept: (draft) => draft.text,
  parse: (text, entry) => ({ text, writtenSettled: entry.writtenSettled !== false }),
  same: (left, right) => left.text === right.text,
};

const store = draftStore("reply", REPLY_DRAFTS);

export function clearReplyDraft(askId: string, sent: string): boolean {
  if (store.read(askId).text.trim() !== sent.trim()) return false;
  store.set(askId, EMPTY_REPLY_DRAFT);
  return true;
}

export function replyDraft(askId: string): string {
  return store.read(askId).text;
}

export function useReplyDraft(
  askId: string,
  settled: boolean
): [ReplyDraft, Dispatch<SetStateAction<string>>] {
  const [draft, setDraft] = store.useDraft(askId);
  const write = useCallback(
    (next: SetStateAction<string>) =>
      setDraft((current) => ({
        text: typeof next === "function" ? next(current.text) : next,
        writtenSettled: settled,
      })),
    [setDraft, settled]
  );
  return [draft, write];
}

export const useReplyDraftSelected = store.useSelected;

export const setReplyDraft = store.set;

export const replyDraftsSignedIn = store.signedIn;

export const replyDraftsSignedOut = store.signedOut;

export const reloadReplyDrafts = store.reload;

export const resetReplyDrafts = store.reset;
