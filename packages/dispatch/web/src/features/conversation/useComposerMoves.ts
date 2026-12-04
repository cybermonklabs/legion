import { type ReactNode, type RefObject, useState } from "react";

import type { AskOptionDraft } from "./composer-draft";
import { hasUnsavedInput } from "./composer-model";
import type { SentDraft } from "./send-request";

interface ComposerMovesInput extends SentDraft {
  readonly askOptions: readonly AskOptionDraft[];
  readonly confirmingDiscard: boolean;
  readonly formRef: RefObject<HTMLFormElement | null>;
  readonly hasOffer: () => boolean;
  readonly keepNothing: () => void;
  readonly lastFocusedFieldRef: RefObject<HTMLElement | null>;
  readonly onCancelReply: ((draft: SentDraft) => void) | undefined;
  readonly onClose: () => void;
  readonly outline: { readonly target?: ReactNode; readonly end: () => void } | undefined;
  readonly setConfirmingDiscard: (confirming: boolean) => void;
}

export function useComposerMoves({
  askOptions,
  body,
  confirmingDiscard,
  formRef,
  hasOffer,
  keepNothing,
  lastFocusedFieldRef,
  onCancelReply,
  onClose,
  outline,
  replacement,
  setConfirmingDiscard,
}: ComposerMovesInput) {
  /** How many times the reader has ended the reply here (Cancel reply, or Escape): a move of the
   *  address with the composer's own control, which the draft goes with (`ownMoves`). */
  const [cancels, setCancels] = useState(0);
  /** Ends the reply, handing the host the draft as the field holds it. The draft stays where it
   *  is kept - the field, the unsent draft under the send name, the held send - so nothing the
   *  reader wrote goes with no word: the host moves the reader, and an own move carries the
   *  draft's send with it (`ownMoves`). */
  const cancelReply = () => {
    keepNothing();
    setCancels((count) => count + 1);
    onCancelReply?.({ body, replacement });
  };
  /** The issue page's line ends its target - the target line's control, and Escape - with its
   *  host's `end`, which is the line's Cancel reply: a move of the address with the composer's own
   *  control, counted as Cancel reply is, so the draft and its refusal go with it. With no target
   *  shown there is no address to move, so nothing is counted and nothing is carried onto the
   *  address the line already writes to. The line stays mounted, so nothing is handed over and
   *  nothing kept away. */
  const endTarget = () => {
    if (outline?.target !== undefined) setCancels((count) => count + 1);
    outline?.end();
  };
  /** An anchored composer's Close, and Escape once no suggestion list, picker or reply takes it:
   *  over a draft the reader has not sent - typed, handed back by a refusal, or offered beside the
   *  field (`offered`) - it raises `Discard draft?` rather than dropping what they wrote with
   *  nothing said, and it closes at once over an empty field with nothing offered. */
  const closeOrAsk = () => {
    if ((!hasUnsavedInput(body, replacement, askOptions) && !hasOffer()) || confirmingDiscard) {
      onClose();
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
  readonly keepNothing: () => void;
  readonly clearDraft: () => void;
  readonly discardSend: () => void;
  readonly dropChanged: () => void;
  readonly dropOffered: () => void;
  readonly dismissDiscardPrompt: () => void;
  readonly onClose: () => void;
}

/** Discard drops the field's draft, its refusal, an edit waiting beside a newer body, and an
 *  offered draft. No send is out when it is offered: Send closes the prompt and Escape raises
 *  none while sending. `keepNothing` prevents an unmount without a commit of the empty field
 *  from keeping the discarded draft. */
export function createDiscard({
  keepNothing,
  clearDraft,
  discardSend,
  dropChanged,
  dropOffered,
  dismissDiscardPrompt,
  onClose,
}: DiscardInput): () => void {
  return function discard() {
    keepNothing();
    clearDraft();
    discardSend();
    dropChanged();
    dropOffered();
    dismissDiscardPrompt();
    onClose();
  };
}
