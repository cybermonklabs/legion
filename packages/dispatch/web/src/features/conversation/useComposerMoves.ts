import { type RefObject, useState } from "react";

import { type AskOptionDraft, type SeededMention, withoutOpeningSeeds } from "./composer-draft";
import { hasUnsavedInput } from "./composer-model";
import type { SentDraft } from "./send-request";

export interface DraftHost {
  readonly asking: "box" | "dialog" | null;
  readonly onAsk: (asking: boolean) => void;
  readonly onDiscard: () => void;
}

interface ComposerMovesInput extends SentDraft {
  readonly askOptions: readonly AskOptionDraft[];
  readonly confirmingDiscard: boolean;
  readonly formRef: RefObject<HTMLFormElement | null>;
  readonly hasOffer: () => boolean;
  readonly host: DraftHost | undefined;
  readonly hostSeedsRef: RefObject<readonly SeededMention[]>;
  readonly keepNothing: () => void;
  readonly lastFocusedFieldRef: RefObject<HTMLElement | null>;
  readonly onCancelReply: ((draft: SentDraft) => void) | undefined;
  readonly onClose: (byReader: boolean, emptyEscape?: boolean) => void;
  readonly outline: { readonly aimed: boolean; readonly end: () => void } | undefined;
  readonly savedBody: string | undefined;
  readonly sendingNow: () => boolean;
  readonly setConfirmingDiscard: (confirming: boolean) => void;
}

export function useComposerMoves({
  askOptions,
  body,
  confirmingDiscard,
  formRef,
  hasOffer,
  host,
  hostSeedsRef,
  keepNothing,
  lastFocusedFieldRef,
  onCancelReply,
  onClose,
  outline,
  replacement,
  savedBody,
  sendingNow,
  setConfirmingDiscard,
}: ComposerMovesInput) {
  const [cancels, setCancels] = useState(0);
  const cancelReply = () => {
    keepNothing();
    setCancels((count) => count + 1);
    onCancelReply?.({ body, replacement });
  };
  const endTarget = () => {
    if (outline?.aimed === true) setCancels((count) => count + 1);
    outline?.end();
  };
  const closeOrAsk = (trigger?: "escape") => {
    if (host !== undefined && sendingNow()) return;
    if (host !== undefined && host.asking !== null) {
      host.onDiscard();
      return;
    }
    const draft = host === undefined ? body : withoutOpeningSeeds(body, hostSeedsRef.current);
    const unsaved =
      savedBody === undefined
        ? hasUnsavedInput(draft, replacement, askOptions)
        : draft !== savedBody;
    if ((!unsaved && !hasOffer()) || confirmingDiscard) {
      if (trigger === "escape" && !confirmingDiscard) onClose(true, true);
      else onClose(true);
      return;
    }
    const active = document.activeElement;
    lastFocusedFieldRef.current =
      active instanceof HTMLElement && formRef.current?.contains(active) ? active : null;
    setConfirmingDiscard(true);
  };

  return { cancels, cancelReply, endTarget, closeOrAsk };
}

interface DiscardInput {
  readonly host: DraftHost | undefined;
  readonly keepNothing: () => void;
  readonly clearDraft: () => void;
  readonly discardSend: () => void;
  readonly dropChanged: () => void;
  readonly dropOffered: () => void;
  readonly dismissDiscardPrompt: () => void;
  readonly onClose: (byReader: boolean) => void;
  readonly sendingNow: () => boolean;
}

export function createDiscard({
  host,
  keepNothing,
  clearDraft,
  discardSend,
  dropChanged,
  dropOffered,
  dismissDiscardPrompt,
  onClose,
  sendingNow,
}: DiscardInput): () => void {
  return function discard() {
    if (host !== undefined) {
      if (!sendingNow()) host.onDiscard();
      return;
    }
    keepNothing();
    clearDraft();
    discardSend();
    dropChanged();
    dropOffered();
    dismissDiscardPrompt();
    onClose(true);
  };
}
