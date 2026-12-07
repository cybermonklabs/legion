import type { KeyboardEvent, SyntheticEvent } from "react";

import { heldFromBrowser, MOVING_KEYS } from "./held-composer";
import type { HeldSend } from "./held-sends";
import type { SentRequest } from "./send-request";

/** Whether Send keeps the form's focus hand-off (`MentionComposerProps.heldSend`): while its
 *  send waits for an answer, until it becomes late, which releases the hand-off but not the
 *  draft. */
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
  readonly outlined: boolean;
  /** Whether the composer holds its draft, as of the last render: while a send is out, while a
   *  press of Send waits to go (`useWaitingSend`), whose draft must not change under it either,
   *  and for an Inbox reply through the read after it lands (`ComposerSend.readHeld`). */
  readonly sending: boolean;
  /** Whether a send is out or a press of Send waits, now, from Send's own task on, before React
   *  has rendered it. */
  readonly sendingNow: () => boolean;
}

/** What a send of the composer's does to it: the draft it clears once the send lands, and the
 *  hold on its fields while the send is out, or while a press of Send waits to go. */
export function createHeldSend({
  clearDraft,
  inline,
  onClose,
  onSent,
  outlined,
  sending,
  sendingNow,
}: HeldSendInput) {
  /** A send the server took, while this composer is mounted: the store has refreshed what it
   *  wrote. The draft is the composer's own, so it clears to what the channel it addresses now
   *  seeds. The host receives Dispatch's answer. The issue page's line stays where it is, and
   *  its host moves the focus to what was sent, so it is not closed. */
  const landed = ({ edit: sentEdit }: SentRequest, answer: unknown) => {
    clearDraft();
    onSent(answer);
    if (!inline && sentEdit === undefined && !outlined) onClose();
  };
  /** Capture blocks any click, input, change, paste or drop from Send's own task on, before React
   *  draws the held fieldset, and through an Inbox reply's read. The key handler lets focus and
   *  caret movement through. It blocks the browser's action only for keys the composer acts on or
   *  keys that would type. */
  const stopHeldComposerInput = (event: SyntheticEvent) => {
    if (!sending && !sendingNow()) return;
    event.preventDefault();
    event.stopPropagation();
  };
  const stopHeldComposerKey = (event: KeyboardEvent) => {
    if (MOVING_KEYS[event.key] === true || (!sending && !sendingNow())) return;
    event.stopPropagation();
    if (heldFromBrowser(event)) event.preventDefault();
  };

  // The fieldset is held, never disabled: capture refuses input while each field stays read-only.
  // Disabling the fieldset would move focus from its control to the page.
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
