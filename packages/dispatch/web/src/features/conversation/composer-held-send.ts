import type { KeyboardEvent, SyntheticEvent } from "react";

import { heldFromBrowser, MOVING_KEYS } from "./held-composer";
import type { HeldSend } from "./held-sends";
import type { SentRequest } from "./send-request";
import type { ComposerSend } from "./useComposerSend";

export function heldThroughAnswer(
  heldSend: boolean,
  sending: boolean,
  held: HeldSend | undefined
): boolean {
  return heldSend && sending && held?.status !== "late";
}

interface HeldSendInput {
  readonly clearDraft: () => void;
  readonly inline: boolean;
  readonly onClose: () => void;
  readonly onSent: (answer: unknown) => void;
  readonly outgoing: ComposerSend;
  readonly outlined: boolean;
  readonly sending: boolean;
}

export function createHeldSend({
  clearDraft,
  inline,
  onClose,
  onSent,
  outgoing,
  outlined,
  sending,
}: HeldSendInput) {
  const landed = ({ edit: sentEdit }: SentRequest, answer: unknown) => {
    clearDraft();
    onSent(answer);
    if (!inline && sentEdit === undefined && !outlined) onClose();
  };
  const stopHeldComposerInput = (event: SyntheticEvent) => {
    if (!sending && !outgoing.sendingNow()) return;
    event.preventDefault();
    event.stopPropagation();
  };
  const stopHeldComposerKey = (event: KeyboardEvent) => {
    if (MOVING_KEYS[event.key] === true || (!sending && !outgoing.sendingNow())) return;
    event.stopPropagation();
    if (heldFromBrowser(event)) event.preventDefault();
  };

  const heldFieldset = {
    "aria-disabled": sending || undefined,
    onChangeCapture: stopHeldComposerInput,
    onClickCapture: stopHeldComposerInput,
    onDropCapture: stopHeldComposerInput,
    onInputCapture: stopHeldComposerInput,
    onKeyDownCapture: stopHeldComposerKey,
    onPasteCapture: stopHeldComposerInput,
  };
  return { heldFieldset, landed };
}
